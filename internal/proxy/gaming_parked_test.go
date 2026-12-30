package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// gamingParkedLane is a shared-GPU lane as the scheduling overlay leaves it
// while session holds its node: queued, with the park attributed to the
// session.
func gamingParkedLane(name, session string) *aiv1alpha2.Model {
	return sharedLane(name, 500, aiv1alpha2.ModelPhaseIdle, &aiv1alpha2.SharedGroupStatus{
		GroupName: "xtx", State: "Queued", PreemptedBy: aiv1alpha2.PreemptedByGamingPrefix + session})
}

func TestParkedForGaming(t *testing.T) {
	lane := func(state, preemptedBy string) *aiv1alpha2.Model {
		return sharedLane("lane", 500, aiv1alpha2.ModelPhaseIdle,
			&aiv1alpha2.SharedGroupStatus{GroupName: "xtx", State: state, PreemptedBy: preemptedBy})
	}
	for _, tc := range []struct {
		name    string
		m       *aiv1alpha2.Model
		session string
		parked  bool
	}{
		{name: "nil Model"},
		{name: "no shared group", m: sharedLane("lane", 500, aiv1alpha2.ModelPhaseIdle, nil)},
		{name: "queued under a gaming session", m: lane("Queued", "gaming/evening"), session: "evening", parked: true},
		{name: "preempted by a gaming session", m: lane("Preempted", "gaming/evening"), session: "evening", parked: true},
		{name: "active again with a stale attribution", m: lane("Active", "gaming/evening")},
		{name: "behind a warm primary", m: lane("Queued", aiv1alpha2.PreemptedByPrimaryPrefix+"warm")},
		{name: "under a GPU lease", m: lane("Queued", "gpu-lease/train")},
		{name: "behind a Model whose name starts with gaming", m: lane("Queued", "gaming-lane")},
		{name: "ordinary preemption", m: lane("Queued", "creative")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session, parked := parkedForGaming(tc.m)
			assert.Equal(t, tc.parked, parked)
			assert.Equal(t, tc.session, session)
			assert.Equal(t, tc.parked, gamingParked(tc.m))
		})
	}
}

// A lane parked by a gaming session answers 503 model_parked at once: no
// queue, no demand stamp, no wait for the lane's cold-start timeout.
func TestGamingParkedLaneAnswersAtOnce(t *testing.T) {
	act := &touchCounter{}
	p := newGateTestProxy(t, act, gamingParkedLane("image", "evening"))
	p.queueTimeout = time.Hour
	before := testutil.ToFloat64(requestsTotal.WithLabelValues("image", "parked_gaming"))

	rec := serve(t, p, chatReq("image"), 10*time.Second)

	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	e := envelope(t, rec)
	assert.Equal(t, validation.CodeModelParked, e.Code)
	assert.Contains(t, e.Message, `leased for gaming (session "evening")`)
	assertRetryAfter(t, rec, e, retryAfterParked)
	assert.Nil(t, e.FlexInfer.RerouteTo, "a lane without an equivalent names none")
	assert.Zero(t, act.touches.Load(), "a gaming-parked lane is not stamped with demand")
	_, queued := p.queues.Load("image")
	assert.False(t, queued, "a gaming-parked lane gets no cold-start queue")
	assert.Equal(t, before+1, testutil.ToFloat64(requestsTotal.WithLabelValues("image", "parked_gaming")))
}

// A gaming-parked lane whose equivalent is not Ready is not held for it: the
// request is refused at once and the envelope names the equivalent.
func TestGamingParkedLaneWithAnEquivalentThatIsNotReadyAnswersAtOnce(t *testing.T) {
	home := queuedBehind(rerouteModel("home", 300, "", rerouteToTwin), "gaming/evening")
	f := newRerouteFixture(t, home, rerouteModel("twin", 900, aiv1alpha2.ModelPhaseLoading, nil))

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	e := envelope(t, rec)
	assert.Equal(t, validation.CodeModelParked, e.Code)
	require.NotNil(t, e.FlexInfer.RerouteTo)
	assert.Equal(t, "twin", *e.FlexInfer.RerouteTo)
	assert.Zero(t, f.twinHits.Load(), "an equivalent that is not Ready is never started from here")
	assert.Equal(t, 0, f.act.touches)
}

// The same lane queues as before under a park a gaming session did not make:
// only the gaming attribution takes the fast answer.
func TestGamingGateLeavesAGPULeaseParkToItsQueue(t *testing.T) {
	act := &touchCounter{}
	leased := sharedLane("image", 500, aiv1alpha2.ModelPhaseIdle, &aiv1alpha2.SharedGroupStatus{
		GroupName: "xtx", State: "Queued", PreemptedBy: "gpu-lease/train"})
	p := newGateTestProxy(t, act, leased)

	rec := serve(t, p, chatReq("image"), 10*time.Second)

	assert.NotEqual(t, validation.CodeModelParked, envelope(t, rec).Code, rec.Body.String())
	assert.Positive(t, act.touches.Load(), "the leased lane still takes its own cold-start path and stamps demand")
}

// A request that was already waiting on a lane when a gaming session took the
// node is released at the next check with the same answer, instead of being
// held to the cold-start timeout.
func TestGamingSessionReleasesARequestAlreadyQueued(t *testing.T) {
	warm := sharedLane("warm", 300, aiv1alpha2.ModelPhaseIdle,
		&aiv1alpha2.SharedGroupStatus{GroupName: "xtx", State: "Active"})
	p := newGateTestProxy(t, &touchCounter{}, warm)
	p.queueTimeout = time.Hour
	armed := make(chan time.Duration, 4)
	fire := make(chan time.Time)
	p.preemptedWaitTimer = func(d time.Duration) <-chan time.Time {
		armed <- d
		return fire
	}
	q := stalledQueue(p, "warm", 4)

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.handleRequest(rec, chatReq("warm"))
	}()
	select {
	case <-armed:
	case <-time.After(10 * time.Second):
		t.Fatal("the bound was not armed")
	}

	updateStatus(t, p, "warm", func(m *aiv1alpha2.Model) {
		m.Status.SharedGroup = &aiv1alpha2.SharedGroupStatus{
			GroupName: "xtx", State: "Queued", PreemptedBy: "gaming/evening"}
	})
	fire <- time.Now()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("request still held after a gaming session parked the lane")
	}
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	e := envelope(t, rec)
	assert.Equal(t, validation.CodeModelParked, e.Code)
	assert.Contains(t, e.Message, `leased for gaming (session "evening")`)
	assertRetryAfter(t, rec, e, retryAfterParked)
	assert.Empty(t, takeQueued(q), "the released request gave its queue slot back")
}
