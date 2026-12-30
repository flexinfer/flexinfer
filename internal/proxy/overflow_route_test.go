package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/benchmarkconfig"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// spillFixture serves each lane from its own upstream, which answers with
// the lane's name and records the body it was sent. status, when set for a
// lane, is what that lane answers instead.
type spillFixture struct {
	*rerouteFixture
	wakes *wakeRecorder

	mu     sync.Mutex
	hits   map[string]int
	bodies map[string]string
	status map[string]int
}

func newSpillFixture(t *testing.T, lanes ...*aiv1alpha2.Model) *spillFixture {
	t.Helper()
	objs := make([]client.Object, 0, len(lanes))
	for _, m := range lanes {
		objs = append(objs, m)
	}
	f := &spillFixture{
		rerouteFixture: newRerouteFixture(t, objs...),
		wakes:          &wakeRecorder{},
		hits:           map[string]int{},
		bodies:         map[string]string{},
		status:         map[string]int{},
	}
	f.p.standbyWake = f.wakes.wake
	for _, m := range lanes {
		name := m.Name
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			status := f.status[name]
			if status == 0 {
				f.hits[name]++
				f.bodies[name] = string(b)
			}
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":{"message":"`+name+` says `+strconv.Itoa(status)+`"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+name+`"}}]}`)
		}))
		t.Cleanup(srv.Close)
		f.p.directLoadTargets.Store(name, srv.URL)
	}
	return f
}

func (f *spillFixture) served(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[name]
}

func (f *spillFixture) body(t *testing.T, name string) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.bodies[name]), &body))
	return body
}

func overflowCount(target, outcome, reason string) float64 {
	return testutil.ToFloat64(overflowRouteTotal.WithLabelValues("home", target, outcome, reason))
}

func overflowTo(targets string) map[string]string {
	return map[string]string{annotationOverflowTo: targets}
}

// A full home lane (two seats, two in flight) with a Ready twin.
func fullHomeWithTwin(t *testing.T) *spillFixture {
	t.Helper()
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 2)
	return f
}

func TestOverflowRouteLeavesALaneWithAFreeSeatAlone(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 1)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, "home", rec.Header().Get(headerServedBy))
	assert.Zero(t, f.served("twin"))
}

func TestOverflowRouteServesAFullLaneOnItsTarget(t *testing.T) {
	for _, class := range []string{"", "interactive", "background", "batch"} {
		t.Run("class="+class, func(t *testing.T) {
			f := fullHomeWithTwin(t)
			before := overflowCount("twin", overflowRouteRerouted, "none")

			rec := f.serve(t, classReq("home", class))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"twin"`)
			assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
			assert.Equal(t, 1, f.served("twin"))
			assert.Zero(t, f.served("home"))
			assert.Equal(t, "twin-served", f.body(t, "twin")["model"], "the target gets its own served name")
			assert.Equal(t, before+1, overflowCount("twin", overflowRouteRerouted, "none"))
			assert.Zero(t, f.wakes.calls.Load())
		})
	}
}

func TestOverflowRouteWithoutTheAnnotationChangesNothing(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 5)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("twin"))
}

func TestOverflowRouteNeedsDeclaredSeatsOnTheSource(t *testing.T) {
	// No maxNumSeqs, parallel or lane-seats: the lane is never full.
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 0, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 9)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("twin"))
}

func TestOverflowRouteCountsLaneSeatsBeforeEngineSlots(t *testing.T) {
	// Four engine slots, but the operator says one request runs at full speed.
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 4, map[string]string{
			annotationOverflowTo: "twin", annotationLaneSeats: "1",
		}),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 1)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, 1, f.served("twin"))
}

func TestOverflowRouteHoldsTheInteractiveReserveForBackgroundWork(t *testing.T) {
	// A lane that enforces classes keeps one of its two seats for
	// interactive turns: with one request in flight a background request is
	// out of seats and overflows, an interactive one is not.
	lanes := func() *spillFixture {
		f := newSpillFixture(t,
			classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, map[string]string{
				annotationOverflowTo: "twin", annotationQoS: "proxy",
			}),
			classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
		inFlight(f.p, "home", 1)
		return f
	}

	f := lanes()
	rec := f.serve(t, classReq("home", "background"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, 1, f.served("twin"))

	f = lanes()
	rec = f.serve(t, classReq("home", "interactive"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, 1, f.served("home"))
	assert.Zero(t, f.served("twin"))
}

func TestOverflowRouteStaysOnTheSourceWhenTheTargetCannotTakeIt(t *testing.T) {
	for name, tc := range map[string]struct {
		twin   *aiv1alpha2.Model
		setup  func(f *spillFixture)
		reason string
	}{
		"target loading": {
			twin:   classModel("twin", aiv1alpha2.ModelPhaseLoading, 131072, 2, nil),
			reason: classStayNotReady,
		},
		"target has no seat": {
			twin:   classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil),
			setup:  func(f *spillFixture) { inFlight(f.p, "twin", 2) },
			reason: classStayNoSeat,
		},
		"target window is smaller": {
			twin:   classModel("twin", aiv1alpha2.ModelPhaseReady, 32768, 2, nil),
			reason: classStayWindow,
		},
		"target does not serve the path": {
			twin:   classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, map[string]string{constants.AnnotationServePaths: "/v1/embeddings"}),
			reason: classStayPath,
		},
		"target breaker open": {
			twin: classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil),
			setup: func(f *spillFixture) {
				f.p.laneConfig.LaneBreakerThreshold = 1
				b := f.p.lane("twin")
				b.mu.Lock()
				b.open = true
				b.mu.Unlock()
			},
			reason: classStayBreakerOpen,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")), tc.twin)
			inFlight(f.p, "home", 2)
			if tc.setup != nil {
				tc.setup(f)
			}
			before := overflowCount("twin", overflowRouteSkipped, tc.reason)

			rec := f.serve(t, chatReq("home"))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"home"`)
			assert.Equal(t, "home;stayed="+tc.reason, rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, "home", rec.Header().Get(headerServedBy))
			assert.Zero(t, f.served("twin"), "the target is never called")
			assert.Equal(t, 0, f.act.touches, "the target is never cold-started by name")
			assert.Equal(t, before+1, overflowCount("twin", overflowRouteSkipped, tc.reason))
		})
	}
}

func TestOverflowRouteMissingTargetStays(t *testing.T) {
	f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("nowhere")))
	inFlight(f.p, "home", 2)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Equal(t, "home;stayed="+classStayMissing, rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.wakes.calls.Load())
}

func TestOverflowRouteTriesTargetsInOrder(t *testing.T) {
	// The list names home itself and twin twice; both are ignored.
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("home, twin ,twin,third")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil),
		classModel("third", aiv1alpha2.ModelPhaseReady, 65536, 2, nil))
	inFlight(f.p, "home", 2)
	inFlight(f.p, "twin", 1)
	before := overflowCount("twin", overflowRouteSkipped, classStayNoSeat)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->third", rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, 1, f.served("third"))
	assert.Zero(t, f.served("twin"))
	assert.Equal(t, before+1, overflowCount("twin", overflowRouteSkipped, classStayNoSeat), "twin is counted once")
}

func TestOverflowRouteFallsBackToTheSourceWhenTheTargetFailsBeforeTheFirstByte(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := fullHomeWithTwin(t)
			f.status["twin"] = status
			before := overflowCount("twin", overflowRouteFallback, strconv.Itoa(status))

			rec := f.serve(t, chatReq("home"))

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `{"choices":[{"message":{"content":"home"}}]}`, rec.Body.String(), "only the source's answer reaches the client")
			assert.Equal(t, "home->twin;fallback="+strconv.Itoa(status), rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, "home", rec.Header().Get(headerServedBy))
			assert.Equal(t, 1, f.served("home"))
			body := f.body(t, "home")
			assert.Equal(t, "home-served", body["model"], "the source gets the whole body under its own name")
			assert.NotEmpty(t, body["messages"])
			assert.Equal(t, before+1, overflowCount("twin", overflowRouteFallback, strconv.Itoa(status)))
		})
	}
}

func TestOverflowRoutePassesTheTargetsClientErrorsThrough(t *testing.T) {
	f := fullHomeWithTwin(t)
	f.status["twin"] = http.StatusBadRequest

	rec := f.serve(t, chatReq("home"))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "twin says 400")
	assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("home"))
}

func TestOverflowRouteNeverMovesTheInternalBackgroundWorkload(t *testing.T) {
	f := fullHomeWithTwin(t)
	req := chatReq("home")
	req.Header.Set(benchmarkconfig.HeaderInternalWorkloadClass, benchmarkconfig.WorkloadClassBackground)

	rec := f.serve(t, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("twin"))
}

func TestOverflowRouteIsSkippedAfterAClassRouteFallback(t *testing.T) {
	// home sends background work to twin, which fails; the request comes back
	// to home and is not sent on to third.
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, map[string]string{
			annotationBackgroundTo: "twin", annotationOverflowTo: "third",
		}),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil),
		classModel("third", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "home", 2)
	f.status["twin"] = http.StatusServiceUnavailable

	rec := f.serve(t, classReq("home", "background"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Equal(t, "home->twin;fallback=503", rec.Header().Get(headerClassRoute))
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("third"))
}

func TestOverflowRouteWakesAParkedTarget(t *testing.T) {
	parkedTwin := func() *aiv1alpha2.Model {
		return queuedBehind(classModel("twin", "", 131072, 2, nil), "qwen-image")
	}
	fixture := func() *spillFixture {
		f := newSpillFixture(t,
			classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")), parkedTwin())
		inFlight(f.p, "home", 2)
		return f
	}

	t.Run("an interactive request stamps demand once per burst", func(t *testing.T) {
		f := fixture()
		before := testutil.ToFloat64(standbyWakeTotal.WithLabelValues("home", "twin", standbyWakeThrottled))

		for i := 0; i < 3; i++ {
			rec := f.serve(t, chatReq("home"))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"home"`)
			assert.Equal(t, "home;stayed="+classStayNotReady, rec.Header().Get(headerOverflowRoute))
		}

		f.wakes.waitCalls(t, 1)
		time.Sleep(20 * time.Millisecond)
		assert.EqualValues(t, 1, f.wakes.calls.Load(), "one stamp for the burst")
		assert.Equal(t, []string{"twin"}, f.wakes.woken())
		assert.Equal(t, before+2, testutil.ToFloat64(standbyWakeTotal.WithLabelValues("home", "twin", standbyWakeThrottled)))
		assert.Equal(t, 0, f.act.touches, "the wake goes through the standby stamp only")
	})

	t.Run("background and batch requests create no demand", func(t *testing.T) {
		f := fixture()
		for _, class := range []string{"background", "batch"} {
			rec := f.serve(t, classReq("home", class))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "home;stayed="+classStayNotReady, rec.Header().Get(headerOverflowRoute))
		}
		time.Sleep(20 * time.Millisecond)
		assert.Zero(t, f.wakes.calls.Load())
	})

	t.Run("a lane with a free seat wakes nothing", func(t *testing.T) {
		f := newSpillFixture(t,
			classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")), parkedTwin())
		rec := f.serve(t, chatReq("home"))
		require.Equal(t, http.StatusOK, rec.Code)
		time.Sleep(20 * time.Millisecond)
		assert.Zero(t, f.wakes.calls.Load())
	})
}

func TestOverflowRouteUsesAReadyTargetBeforeWakingAParkedOne(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin,third")),
		queuedBehind(classModel("twin", "", 131072, 2, nil), "qwen-image"),
		classModel("third", aiv1alpha2.ModelPhaseReady, 65536, 2, nil))
	inFlight(f.p, "home", 2)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->third", rec.Header().Get(headerOverflowRoute))
	time.Sleep(20 * time.Millisecond)
	assert.Zero(t, f.wakes.calls.Load(), "a request that found a seat creates no demand")
}

func TestLaneHasSeat(t *testing.T) {
	f := newSpillFixture(t)
	gated := classModel("gated", aiv1alpha2.ModelPhaseReady, 65536, 4, map[string]string{annotationQoS: "proxy", annotationQoSReserve: "2"})
	plain := classModel("plain", aiv1alpha2.ModelPhaseReady, 65536, 2, nil)
	undeclared := classModel("undeclared", aiv1alpha2.ModelPhaseReady, 65536, 0, nil)
	interactive := &qosDecision{class: qosInteractive}
	background := &qosDecision{class: qosBackground}

	inFlight(f.p, "gated", 2)
	assert.True(t, f.p.laneHasSeat(gated, interactive), "two of four seats in use")
	assert.True(t, f.p.laneHasSeat(gated, nil))
	assert.False(t, f.p.laneHasSeat(gated, background), "the other two are the interactive reserve")
	assert.False(t, f.p.laneHasSeat(gated, &qosDecision{class: qosBatch}))

	inFlight(f.p, "plain", 2)
	assert.False(t, f.p.laneHasSeat(plain, interactive))
	assert.False(t, f.p.laneHasSeat(plain, background))

	inFlight(f.p, "undeclared", 50)
	assert.True(t, f.p.laneHasSeat(undeclared, interactive), "a lane that declares no seats always has one")
}

// An open breaker on the source is no reason to refuse a request its target
// can serve, whether or not the source has a free seat.
func TestOverflowRouteServesOnTheTargetWhenTheSourceBreakerIsOpen(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	openBreaker(f.p, "home")
	before := overflowCount("twin", overflowRouteRerouted, "none")

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
	assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
	assert.Zero(t, f.served("home"))
	assert.Equal(t, before+1, overflowCount("twin", overflowRouteRerouted, "none"))
}

// With no target able to take it, the request is refused as before.
func TestOverflowRouteRefusesWhenTheSourceBreakerIsOpenAndTheTargetIsFull(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	inFlight(f.p, "twin", 2)
	openBreaker(f.p, "home")

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "lane_unresponsive")
	assert.Zero(t, f.served("home"))
	assert.Zero(t, f.served("twin"))
}
