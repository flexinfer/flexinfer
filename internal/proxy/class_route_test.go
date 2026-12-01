package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// classModel is rerouteModel with a context window and a seat count.
func classModel(name string, phase aiv1alpha2.ModelPhase, maxModelLen, seats int, ann map[string]string) *aiv1alpha2.Model {
	m := rerouteModel(name, 900, phase, ann)
	cfg := map[string]any{"servedModelName": name + "-served", "maxModelLen": maxModelLen, "maxNumSeqs": seats}
	raw, _ := json.Marshal(cfg)
	m.Spec.Config = &apiextensionsv1.JSON{Raw: raw}
	return m
}

// classFixture is the workhorse ("home", 64K, two seats) with the XTX lane
// ("twin", 128K, two seats) as its background-to lane, each served by its own
// upstream. twinStatus, when set, is the status twin answers with.
type classFixture struct {
	*rerouteFixture
	homeHits   atomic.Int32
	homeBodies atomic.Value
	twinStatus atomic.Int32
	twinCalls  atomic.Int32
}

var backgroundToTwin = map[string]string{annotationBackgroundTo: "twin"}

func newClassFixture(t *testing.T, home, twin *aiv1alpha2.Model) *classFixture {
	t.Helper()
	f := &classFixture{rerouteFixture: newRerouteFixture(t, home, twin)}
	homeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.homeHits.Add(1)
		b, _ := io.ReadAll(r.Body)
		f.homeBodies.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"home"}}]}`)
	}))
	t.Cleanup(homeSrv.Close)
	f.p.directLoadTargets.Store("home", homeSrv.URL)
	twinSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.twinCalls.Add(1)
		if s := int(f.twinStatus.Load()); s != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(s)
			_, _ = io.WriteString(w, `{"error":{"message":"twin says `+strconv.Itoa(s)+`"}}`)
			return
		}
		f.twinHits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.twinModel.Store(body["model"])
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"twin"}}]}`)
	}))
	t.Cleanup(twinSrv.Close)
	f.p.directLoadTargets.Store("twin", twinSrv.URL)
	return f
}

func classReq(model, class string) *http.Request {
	r := chatReq(model)
	if class != "" {
		r.Header.Set(headerQoS, class)
	}
	return r
}

func classCount(class, outcome, reason string) float64 {
	return testutil.ToFloat64(classRouteTotal.WithLabelValues(class, "home", "twin", outcome, reason))
}

func TestClassRouteSendsBackgroundAndBatchToTheTargetLane(t *testing.T) {
	for _, class := range []string{"background", "batch"} {
		t.Run(class, func(t *testing.T) {
			f := newClassFixture(t,
				classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
				classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
			before := classCount(class, classRouteRerouted, "none")
			beforeDecisions := testutil.ToFloat64(qosDecisionsTotal.WithLabelValues(class, "twin", qosOutcomeUnenforced))

			rec := f.serve(t, classReq("home", class))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"twin"`)
			assert.Equal(t, "home->twin", rec.Header().Get(headerClassRoute))
			assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
			assert.EqualValues(t, 1, f.twinHits.Load())
			assert.EqualValues(t, 0, f.homeHits.Load())
			assert.Equal(t, "twin-served", f.twinModel.Load(), "the target gets its own served name")
			assert.Equal(t, before+1, classCount(class, classRouteRerouted, "none"))
			assert.Equal(t, beforeDecisions+1, testutil.ToFloat64(qosDecisionsTotal.WithLabelValues(class, "twin", qosOutcomeUnenforced)),
				"the class is counted under the lane that served it")
		})
	}
}

func TestClassRouteLeavesInteractiveOnTheSource(t *testing.T) {
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))

	for _, class := range []string{"", "interactive"} {
		rec := f.serve(t, classReq("home", class))
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"home"`)
		assert.Empty(t, rec.Header().Get(headerClassRoute))
		assert.Equal(t, "home", rec.Header().Get(headerServedBy))
	}
	assert.EqualValues(t, 0, f.twinCalls.Load())
}

func TestClassRouteWithoutTheAnnotationChangesNothing(t *testing.T) {
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	rec := f.serve(t, classReq("home", "background"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Empty(t, rec.Header().Get(headerClassRoute))
	assert.EqualValues(t, 0, f.twinCalls.Load())
}

func TestClassRouteStaysOnTheSourceWhenTheTargetCannotTakeIt(t *testing.T) {
	for name, tc := range map[string]struct {
		twin   *aiv1alpha2.Model
		setup  func(f *classFixture)
		reason string
	}{
		"target not ready": {
			twin:   classModel("twin", aiv1alpha2.ModelPhasePending, 131072, 2, nil),
			reason: classStayNotReady,
		},
		"target preempted": {
			twin:   queuedBehind(classModel("twin", "", 131072, 2, nil), "qwen-image"),
			reason: classStayNotReady,
		},
		"target has no seat": {
			twin: classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil),
			setup: func(f *classFixture) {
				f.p.incrementConnections("twin")
				f.p.incrementConnections("twin")
			},
			reason: classStayNoSeat,
		},
		"target keeps its interactive reserve": {
			twin: classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, map[string]string{annotationQoS: "proxy"}),
			setup: func(f *classFixture) {
				f.p.incrementConnections("twin")
			},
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
			setup: func(f *classFixture) {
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
			f := newClassFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin), tc.twin)
			if tc.setup != nil {
				tc.setup(f)
			}
			before := classCount("background", classRouteStayed, tc.reason)

			rec := f.serve(t, classReq("home", "background"))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"home"`)
			assert.Equal(t, "home;stayed="+tc.reason, rec.Header().Get(headerClassRoute))
			assert.EqualValues(t, 0, f.twinCalls.Load(), "the target is never called")
			assert.Equal(t, 0, f.act.touches, "the target is never cold-started")
			assert.Equal(t, before+1, classCount("background", classRouteStayed, tc.reason))
		})
	}
}

func TestClassRouteMissingTargetStays(t *testing.T) {
	home := classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, map[string]string{annotationBackgroundTo: "nowhere"})
	f := &classFixture{rerouteFixture: newRerouteFixture(t, home)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.homeHits.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	f.p.directLoadTargets.Store("home", srv.URL)
	rec := f.serve(t, classReq("home", "background"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home;stayed="+classStayMissing, rec.Header().Get(headerClassRoute))
	assert.EqualValues(t, 1, f.homeHits.Load())
}

// A target that fails before its first byte (a preempted pod, a drain, the
// breaker's budget) costs the background request nothing: the source serves
// the same body at once.
func TestClassRouteFallsBackToTheSourceWhenTheTargetFailsBeforeTheFirstByte(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusInternalServerError, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			f := newClassFixture(t,
				classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
				classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
			f.twinStatus.Store(int32(status))
			before := classCount("background", classRouteFallback, strconv.Itoa(status))

			rec := f.serve(t, classReq("home", "background"))

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `{"choices":[{"message":{"content":"home"}}]}`, rec.Body.String(), "only the source's answer reaches the client")
			assert.Equal(t, "home->twin;fallback="+strconv.Itoa(status), rec.Header().Get(headerClassRoute))
			assert.Equal(t, "home", rec.Header().Get(headerServedBy))
			assert.GreaterOrEqual(t, f.twinCalls.Load(), int32(1))
			assert.EqualValues(t, 1, f.homeHits.Load())
			var body map[string]any
			require.NoError(t, json.Unmarshal([]byte(f.homeBodies.Load().(string)), &body))
			assert.Equal(t, "home-served", body["model"], "the source gets the whole body under its own name")
			assert.NotEmpty(t, body["messages"])
			assert.Equal(t, before+1, classCount("background", classRouteFallback, strconv.Itoa(status)))
		})
	}
}

func TestClassRouteFallsBackWhenTheTargetDiesBeforeTheFirstByte(t *testing.T) {
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	// The twin's pod goes away mid-request: the connection closes with no
	// response at all.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.twinCalls.Add(1)
		hj, ok := w.(http.Hijacker)
		require.True(t, ok)
		conn, _, err := hj.Hijack()
		require.NoError(t, err)
		_ = conn.Close()
	}))
	t.Cleanup(dead.Close)
	f.p.directLoadTargets.Store("twin", dead.URL)

	rec := f.serve(t, classReq("home", "background"))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"home"`)
	assert.Contains(t, rec.Header().Get(headerClassRoute), "home->twin;fallback=5")
	assert.EqualValues(t, 1, f.homeHits.Load())
}

func TestClassRoutePassesTheTargetsClientErrorsThrough(t *testing.T) {
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	f.twinStatus.Store(http.StatusBadRequest)

	rec := f.serve(t, classReq("home", "background"))

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerClassRoute))
	assert.EqualValues(t, 0, f.homeHits.Load(), "a request error is the caller's, not the lane's")
}

func TestClassRouteNeverRoutesTwice(t *testing.T) {
	// twin names home as its own background lane; a request routed to twin
	// is served there, not bounced back.
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, map[string]string{annotationBackgroundTo: "home"}))
	rec := f.serve(t, classReq("home", "background"))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerClassRoute))
	assert.EqualValues(t, 1, f.twinHits.Load())
	assert.EqualValues(t, 0, f.homeHits.Load())
}
