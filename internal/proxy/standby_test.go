package proxy

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/benchmarkconfig"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// standbyLane is one Model of an elastic label group.
type standbyLane struct {
	name     string
	phase    aiv1alpha2.ModelPhase
	seats    string // flexinfer.ai/lane-seats, "" for undeclared
	priority string // flexinfer.ai/route-priority, "" for the default tier
	standby  string // flexinfer.ai/standby-for, "" for a plain member
	unstaged bool   // status.cache.ready=false
}

func (l standbyLane) model(ns string) *aiv1alpha2.Model {
	ann := map[string]string{}
	if l.seats != "" {
		ann[annotationLaneSeats] = l.seats
	}
	if l.priority != "" {
		ann[constants.AnnotationRoutePriority] = l.priority
	}
	if l.standby != "" {
		ann[annotationStandbyFor] = l.standby
	}
	m := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: l.name, Namespace: ns, Annotations: ann},
		Spec:       aiv1alpha2.ModelSpec{Backend: "llamacpp", Source: "HF://test/" + l.name},
		Status:     aiv1alpha2.ModelStatus{Phase: l.phase},
	}
	if l.unstaged {
		m.Status.Cache = &aiv1alpha2.CacheStatus{Ready: false}
	}
	return m
}

// wakeRecorder stands in for the activator's demand stamp.
type wakeRecorder struct {
	mu    sync.Mutex
	names []string
	err   error
	calls atomic.Int32
}

func (w *wakeRecorder) wake(_ context.Context, name string) error {
	w.calls.Add(1)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.names = append(w.names, name)
	return w.err
}

func (w *wakeRecorder) woken() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.names...)
}

// waitCalls waits for the off-path stamps to land.
func (w *wakeRecorder) waitCalls(t *testing.T, n int32) {
	t.Helper()
	require.Eventually(t, func() bool { return w.calls.Load() >= n }, 2*time.Second, 5*time.Millisecond)
}

// elasticProxy builds a least-loaded proxy holding lanes, with reservations
// off so load is exactly the in-flight count the test sets.
func elasticProxy(t *testing.T, lanes ...standbyLane) (*Proxy, *wakeRecorder) {
	t.Helper()
	p := setupTestProxyWithRouting(t)
	p.labelGroupRouting = labelGroupRoutingLeastLoaded
	setReservationLedger(t, p, 0)
	for _, l := range lanes {
		require.NoError(t, p.client.Create(context.Background(), l.model(p.namespace)))
	}
	rec := &wakeRecorder{}
	p.standbyWake = rec.wake
	return p, rec
}

// inFlight sets a lane's in-flight request count.
func inFlight(p *Proxy, name string, n int) {
	for i := 0; i < n; i++ {
		p.incrementConnections(name)
	}
}

// backdateStamp moves a standby's last demand stamp into the past.
func backdateStamp(p *Proxy, name string, age time.Duration) {
	p.standbyWakeStamp(name).Store(time.Now().Add(-age).UnixNano())
}

func pickLabel(p *Proxy, ctx context.Context, members ...string) string {
	r, _ := http.NewRequest(http.MethodPost, "/v1/completions", nil)
	return p.pickReadyMemberRouted(ctx, "orpheus-tts", members, r, nil)
}

func TestLaneSeats(t *testing.T) {
	withConfig := func(raw string, ann map[string]string) *aiv1alpha2.Model {
		m := &aiv1alpha2.Model{ObjectMeta: metav1.ObjectMeta{Name: "lane", Annotations: ann}}
		if raw != "" {
			m.Spec.Config = &apiextensionsv1.JSON{Raw: []byte(raw)}
		}
		return m
	}
	seats := map[string]string{annotationLaneSeats: "1"}

	assert.Equal(t, 0, laneSeats(nil))
	assert.Equal(t, 0, laneSeats(withConfig("", nil)), "undeclared")
	assert.Equal(t, 1, laneSeats(withConfig("", seats)))
	assert.Equal(t, 1, laneSeats(withConfig(`{"maxNumSeqs":4,"parallel":8}`, seats)), "the annotation wins")
	assert.Equal(t, 4, laneSeats(withConfig(`{"maxNumSeqs":4,"parallel":8}`, nil)), "vLLM seats")
	assert.Equal(t, 8, laneSeats(withConfig(`{"parallel":8}`, nil)), "llama.cpp slots")
	assert.Equal(t, 4, laneSeats(withConfig(`{"maxNumSeqs":4}`, map[string]string{annotationLaneSeats: "many"})),
		"an unparsable annotation falls back to the engine's count")
	assert.Equal(t, 0, laneSeats(withConfig("", map[string]string{annotationLaneSeats: "0"})))
}

func TestStandbyLabels(t *testing.T) {
	m := &aiv1alpha2.Model{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{
		annotationStandbyFor: " orpheus-tts, ,asr ",
	}}}
	assert.Equal(t, []string{"orpheus-tts", "asr"}, standbyLabels(m))
	assert.Empty(t, standbyLabels(&aiv1alpha2.Model{}))
	assert.Empty(t, standbyLabels(nil))
}

// A label without a standby keeps the pick it always had, even when its
// members declare seats and are over them.
func TestPickElastic_LabelWithoutStandbyIsUnchanged(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "fast", phase: aiv1alpha2.ModelPhaseReady, seats: "1", priority: "100"},
		standbyLane{name: "slow", phase: aiv1alpha2.ModelPhaseReady, seats: "1"},
	)
	inFlight(p, "fast", 3)

	_, _, ok := p.pickElastic(context.Background(), "orpheus-tts", []string{"fast", "slow"})
	assert.False(t, ok)
	assert.Equal(t, "fast", pickLabel(p, context.Background(), "fast", "slow"),
		"route-priority still shadows the lower tier")
	assert.Zero(t, rec.calls.Load())
}

// The preferred tier serves while it has a free seat; the lower tier takes
// the overflow instead of being shadowed.
func TestPickElastic_SpillsToLowerTierWhenPreferredIsFull(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady, seats: "1", priority: "100"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseReady, seats: "1", standby: "orpheus-tts"},
	)
	ctx := context.Background()

	name, outcome, ok := p.pickElastic(ctx, "orpheus-tts", []string{"base", "copy"})
	require.True(t, ok)
	assert.Equal(t, "base", name)
	assert.Equal(t, elasticOutcomeSeat, outcome)

	inFlight(p, "base", 1)
	name, outcome, ok = p.pickElastic(ctx, "orpheus-tts", []string{"base", "copy"})
	require.True(t, ok)
	assert.Equal(t, "copy", name)
	assert.Equal(t, elasticOutcomeSpill, outcome)
	assert.Zero(t, rec.calls.Load(), "a free seat anywhere wakes nothing")
}

// Within one tier the free seats are shared least-loaded first.
func TestPickElastic_LeastLoadedAmongFreeSeats(t *testing.T) {
	p, _ := elasticProxy(t,
		standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseReady, seats: "4"},
		standbyLane{name: "b", phase: aiv1alpha2.ModelPhaseReady, seats: "4", standby: "orpheus-tts"},
	)
	inFlight(p, "a", 2)
	inFlight(p, "b", 1)

	name, outcome, ok := p.pickElastic(context.Background(), "orpheus-tts", []string{"a", "b"})
	require.True(t, ok)
	assert.Equal(t, "b", name)
	assert.Equal(t, elasticOutcomeSeat, outcome)
}

// A member that declares no seats is never full, so the group never
// saturates and no standby is woken.
func TestPickElastic_UndeclaredSeatsNeverSaturate(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts"},
	)
	inFlight(p, "base", 9)

	name, outcome, ok := p.pickElastic(context.Background(), "orpheus-tts", []string{"base"})
	require.True(t, ok)
	assert.Equal(t, "base", name)
	assert.Equal(t, elasticOutcomeSeat, outcome)
	assert.Zero(t, rec.calls.Load())
}

// With every Ready member full the request is still served and the parked
// standby gets one demand stamp, however many requests arrive in the burst.
func TestPickElastic_SaturatedWakesStandbyOnce(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady, seats: "1"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, seats: "1", standby: "orpheus-tts"},
	)
	inFlight(p, "base", 1)
	before := testutil.ToFloat64(standbyWakeTotal.WithLabelValues("orpheus-tts", "copy", standbyWakeThrottled))

	// The parked standby is not in the resolver's group: its Service carries
	// no active labels. The pick sees only the Ready base.
	for i := 0; i < 5; i++ {
		assert.Equal(t, "base", pickLabel(p, context.Background(), "base"))
	}
	rec.waitCalls(t, 1)
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, []string{"copy"}, rec.woken())
	assert.Equal(t, before+4,
		testutil.ToFloat64(standbyWakeTotal.WithLabelValues("orpheus-tts", "copy", standbyWakeThrottled)))
}

// A saturated group serves on the member least over its seats.
func TestPickElastic_SaturatedPicksLeastExcess(t *testing.T) {
	p, _ := elasticProxy(t,
		standbyLane{name: "big", phase: aiv1alpha2.ModelPhaseReady, seats: "4"},
		standbyLane{name: "small", phase: aiv1alpha2.ModelPhaseReady, seats: "1", standby: "orpheus-tts"},
	)
	inFlight(p, "big", 4)   // at its seats
	inFlight(p, "small", 3) // two over

	name, outcome, ok := p.pickElastic(context.Background(), "orpheus-tts", []string{"big", "small"})
	require.True(t, ok)
	assert.Equal(t, "big", name)
	assert.Equal(t, elasticOutcomeSaturated, outcome)
}

// Jobs and prewarm never create demand on a standby.
func TestPickElastic_BackgroundWorkloadDoesNotWake(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady, seats: "1"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts"},
	)
	inFlight(p, "base", 1)

	assert.Equal(t, "base", pickLabel(p, withoutStandbyWake(context.Background()), "base"))
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, rec.calls.Load())
}

// With no Ready member the label cold-starts as it always did.
func TestPickElastic_NoReadyMemberFallsThrough(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseIdle, seats: "1"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts"},
	)
	_, _, ok := p.pickElastic(context.Background(), "orpheus-tts", []string{"base"})
	assert.False(t, ok)
	assert.Equal(t, "base", pickLabel(p, context.Background(), "base"))
	assert.Zero(t, rec.calls.Load())
}

func TestStandbyWakeTarget(t *testing.T) {
	ctx := context.Background()
	now := time.Now()

	t.Run("skips Ready, Failed and unstaged standbys", func(t *testing.T) {
		p, _ := elasticProxy(t,
			standbyLane{name: "a-ready", phase: aiv1alpha2.ModelPhaseReady, standby: "l"},
			standbyLane{name: "b-failed", phase: aiv1alpha2.ModelPhaseFailed, standby: "l"},
			standbyLane{name: "c-unstaged", phase: aiv1alpha2.ModelPhaseIdle, standby: "l", unstaged: true},
			standbyLane{name: "d-parked", phase: aiv1alpha2.ModelPhasePreempted, standby: "l"},
		)
		target, hold := p.standbyWakeTarget(ctx, []string{"a-ready", "b-failed", "c-unstaged", "d-parked"}, now)
		assert.Equal(t, "d-parked", target)
		assert.False(t, hold)
	})

	t.Run("none wakeable", func(t *testing.T) {
		p, _ := elasticProxy(t, standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseReady, standby: "l"})
		target, _ := p.standbyWakeTarget(ctx, []string{"a", "missing"}, now)
		assert.Empty(t, target)
	})

	t.Run("route-priority orders the standbys, then name", func(t *testing.T) {
		p, _ := elasticProxy(t,
			standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
			standbyLane{name: "b", phase: aiv1alpha2.ModelPhaseIdle, standby: "l", priority: "50"},
			standbyLane{name: "c", phase: aiv1alpha2.ModelPhaseIdle, standby: "l", priority: "50"},
		)
		target, _ := p.standbyWakeTarget(ctx, []string{"a", "b", "c"}, now)
		assert.Equal(t, "b", target)
	})

	t.Run("a just-stamped standby is waited for", func(t *testing.T) {
		p, _ := elasticProxy(t,
			standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
			standbyLane{name: "b", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
		)
		backdateStamp(p, "a", standbyStartGrace/2)
		target, hold := p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Equal(t, "a", target)
		assert.True(t, hold)
	})

	t.Run("a standby its card refused gives way to the next", func(t *testing.T) {
		p, _ := elasticProxy(t,
			standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
			standbyLane{name: "b", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
		)
		backdateStamp(p, "a", standbyStartGrace+time.Second)
		target, hold := p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Equal(t, "b", target)
		assert.False(t, hold)

		// Both refused: nothing more to stamp until a demand window lapses.
		backdateStamp(p, "b", standbyStartGrace+time.Second)
		target, _ = p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Empty(t, target)

		backdateStamp(p, "a", standbyDemandWindow+time.Second)
		target, hold = p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Equal(t, "a", target)
		assert.False(t, hold)
	})

	t.Run("a loading standby is the only target and is re-stamped on the interval", func(t *testing.T) {
		p, _ := elasticProxy(t,
			standbyLane{name: "a", phase: aiv1alpha2.ModelPhaseIdle, standby: "l"},
			standbyLane{name: "b", phase: aiv1alpha2.ModelPhaseLoading, standby: "l"},
		)
		backdateStamp(p, "b", standbyWakeInterval/2)
		target, hold := p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Equal(t, "b", target)
		assert.True(t, hold)

		backdateStamp(p, "b", standbyWakeInterval+time.Second)
		target, hold = p.standbyWakeTarget(ctx, []string{"a", "b"}, now)
		assert.Equal(t, "b", target)
		assert.False(t, hold)
	})
}

// A stamp that fails is retried by the next saturated request.
func TestWakeStandby_FailedStampIsRetried(t *testing.T) {
	p, rec := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady, seats: "1"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts"},
	)
	inFlight(p, "base", 1)
	rec.err = errors.New("api server away")

	pickLabel(p, context.Background(), "base")
	rec.waitCalls(t, 1)
	require.Eventually(t, func() bool { return p.standbyWakeStamp("copy").Load() == 0 },
		2*time.Second, 5*time.Millisecond)

	pickLabel(p, context.Background(), "base")
	rec.waitCalls(t, 2)
}

// The standby index follows the Model list within its TTL.
func TestStandbysFor_IndexRefresh(t *testing.T) {
	p, _ := elasticProxy(t,
		standbyLane{name: "copy-b", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts"},
		standbyLane{name: "copy-a", phase: aiv1alpha2.ModelPhaseIdle, standby: "orpheus-tts,asr"},
		standbyLane{name: "plain", phase: aiv1alpha2.ModelPhaseReady},
	)
	ctx := context.Background()
	assert.Equal(t, []string{"copy-a", "copy-b"}, p.standbysFor(ctx, "orpheus-tts"))
	assert.Equal(t, []string{"copy-a"}, p.standbysFor(ctx, "asr"))
	assert.Empty(t, p.standbysFor(ctx, "textgen"))

	late := standbyLane{name: "copy-c", phase: aiv1alpha2.ModelPhaseIdle, standby: "textgen"}
	require.NoError(t, p.client.Create(ctx, late.model(p.namespace)))
	assert.Empty(t, p.standbysFor(ctx, "textgen"), "served from the index inside its TTL")

	stale := *p.standbyIndex.Load()
	stale.at = time.Now().Add(-2 * standbyIndexTTL)
	p.standbyIndex.Store(&stale)
	assert.Equal(t, []string{"copy-c"}, p.standbysFor(ctx, "textgen"))
}

// End to end through handleRequest: a request for the label is served on the
// full base lane and stamps demand on the parked standby; the same request
// from the proxy-internal background workload is served and stamps nothing.
func TestHandleRequest_SaturatedLabelWakesStandby(t *testing.T) {
	base := rerouteModel("twin", 300, aiv1alpha2.ModelPhaseReady, map[string]string{annotationLaneSeats: "1"})
	standby := rerouteModel("copy", 250, aiv1alpha2.ModelPhaseIdle, map[string]string{annotationStandbyFor: "voice"})
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: "twin", Namespace: "default",
		Annotations: map[string]string{AnnotationServiceLabels: "voice"},
	}}
	f := newRerouteFixture(t, base, standby, svc)
	rec := &wakeRecorder{}
	f.p.standbyWake = rec.wake
	inFlight(f.p, "twin", 1)

	background := chatReq("voice")
	background.Header.Set(benchmarkconfig.HeaderInternalWorkloadClass, benchmarkconfig.WorkloadClassBackground)
	resp := f.serve(t, background)
	assert.Equal(t, http.StatusOK, resp.Code)
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, rec.calls.Load(), "a background request creates no demand")

	resp = f.serve(t, chatReq("voice"))
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, "twin", resp.Header().Get(headerServedBy))
	rec.waitCalls(t, 1)
	assert.Equal(t, []string{"copy"}, rec.woken())
	assert.EqualValues(t, 2, f.twinHits.Load())
}
