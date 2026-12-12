package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/benchmarkconfig"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

const (
	testSpeechLabel   = "orpheus-tts"
	testSpreadSegs    = 4
	testSpreadFrames  = 5
	testSpreadStandby = "orpheus-standby"
)

// spreadLane is one Orpheus copy of testSpeechLabel.
func spreadLane(name string, phase aiv1alpha2.ModelPhase, ann map[string]string) *aiv1alpha2.Model {
	m := speechLaneModel()
	m.Name = name
	m.Status.Phase = phase
	m.Annotations[annotationSpeechParallel] = "2"
	m.Annotations[annotationLaneSeats] = "1"
	for k, v := range ann {
		m.Annotations[k] = v
	}
	return m
}

// labelService puts a Model into testSpeechLabel's group.
func labelService(name string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "default",
		Annotations: map[string]string{AnnotationServiceLabels: testSpeechLabel},
	}}
}

// spreadInput is testSpreadSegs sentences, each its own segment.
func spreadInput() string {
	var b strings.Builder
	for i := 0; i < testSpreadSegs; i++ {
		fmt.Fprintf(&b, "Sentence %d %s. ", i, strings.TrimSpace(strings.Repeat("word ", 38)))
	}
	return strings.TrimSpace(b.String())
}

func spreadSegment(prompt string) int {
	var n int
	if i := strings.Index(prompt, "Sentence "); i >= 0 {
		_, _ = fmt.Sscanf(prompt[i:], "Sentence %d", &n)
	}
	return n
}

// laneLoad stands in for trackAndServe around the stub token lane: each token
// forward holds a connection on the lane its body names while it runs, and
// the test sees which lane generated each segment and the most segments a
// lane ever held at once.
type laneLoad struct {
	p *Proxy
	// fail answers a token forward to the lane with this status instead.
	fail map[string]int

	mu       sync.Mutex
	cur, max map[string]int
	bySeg    map[int][]string
}

func newLaneLoad(p *Proxy, stub *stubSpeechLanes) *laneLoad {
	l := &laneLoad{p: p, fail: map[string]int{}, cur: map[string]int{}, max: map[string]int{}, bySeg: map[int][]string{}}
	stub.framesFor = func(string) int { return testSpreadFrames }
	stub.firstCode = func(prompt string) int32 { return int32(spreadSegment(prompt) * testSpreadFrames) }
	// Keep the segments generating long enough to overlap.
	stub.beforeToken = func(string, int) { time.Sleep(2 * time.Millisecond) }
	p.speechDispatch = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathCompletions {
			stub.dispatch(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(stub.t, err)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Model  string `json:"model"`
			Prompt string `json:"prompt"`
		}
		require.NoError(stub.t, json.Unmarshal(body, &req))

		p.incrementConnections(req.Model)
		defer p.decrementConnections(req.Model)
		l.mu.Lock()
		l.cur[req.Model]++
		l.max[req.Model] = max(l.max[req.Model], l.cur[req.Model])
		seg := spreadSegment(req.Prompt)
		l.bySeg[seg] = append(l.bySeg[seg], req.Model)
		status := l.fail[req.Model]
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			l.cur[req.Model]--
			l.mu.Unlock()
		}()

		if status != 0 {
			stub.envelope(w, status, req.Model)
			return
		}
		stub.dispatch(w, r)
	}
	return l
}

func (l *laneLoad) lanesOf(seg int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.bySeg[seg]...)
}

func (l *laneLoad) usedLanes() map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	used := map[string]bool{}
	for _, lanes := range l.bySeg {
		for _, n := range lanes {
			used[n] = true
		}
	}
	return used
}

// spreadProxy is a speech proxy whose label group holds objs, with the
// least-loaded reservations on and the standby wake recorded.
func spreadProxy(t *testing.T, objs ...client.Object) (*Proxy, *stubSpeechLanes, *laneLoad, *wakeRecorder) {
	t.Helper()
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub, speechDecodeModel())
	setReservationLedger(t, p, time.Minute)
	for _, o := range objs {
		require.NoError(t, p.client.Create(context.Background(), o))
	}
	rec := &wakeRecorder{}
	p.standbyWake = rec.wake
	return p, stub, newLaneLoad(p, stub), rec
}

// speechDecodeModel keeps newSpeechTestProxy from creating its default lane.
func speechDecodeModel() *aiv1alpha2.Model {
	return &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: testDecodeLane, Namespace: "default"},
		Spec:       aiv1alpha2.ModelSpec{Backend: "snac", Source: "HF://x/snac"},
		Status:     aiv1alpha2.ModelStatus{Phase: aiv1alpha2.ModelPhaseReady},
	}
}

func speakLabel(t *testing.T, p *Proxy, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	input, err := json.Marshal(spreadInput())
	require.NoError(t, err)
	srv := httptest.NewRecorder()
	req := speechPOST(`{"model":"` + testSpeechLabel + `","input":` + string(input) + `,"response_format":"pcm"}`)
	for k, v := range header {
		req.Header[k] = v
	}
	p.handleAudioSpeech(srv, req)
	return srv
}

func standbyCopy() *aiv1alpha2.Model {
	return spreadLane(testSpreadStandby, aiv1alpha2.ModelPhaseIdle, map[string]string{annotationStandbyFor: testSpeechLabel})
}

// With a standby on the label, the segments of one request are placed by
// free seats over both warm copies: neither copy ever holds more segments
// than its one seat, both are used, and the audio is the segments in input
// order.
func TestLaneSpeechSpreadsSegmentsOverLabelCopies(t *testing.T) {
	p, stub, load, rec := spreadProxy(t,
		spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-a"),
		spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
		standbyCopy(),
	)
	before := testutil.ToFloat64(labelGroupRouteDecisionsTotal.WithLabelValues(testSpeechLabel, "round-robin", elasticOutcomeSeat))

	res := speakLabel(t, p, nil).Result()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))

	require.Len(t, stub.prompts, testSpreadSegs, "one generation per segment, none repeated")
	assert.Equal(t, consecutive(1, testSpreadSegs*testSpreadFrames), frameCodes(t, body), "segments play in input order")
	assert.Equal(t, map[string]bool{"orpheus-a": true, "orpheus-b": true}, load.usedLanes())
	assert.Equal(t, 1, load.max["orpheus-a"], "a copy never holds more segments than its seats")
	assert.Equal(t, 1, load.max["orpheus-b"], "a copy never holds more segments than its seats")
	first := load.lanesOf(0)
	require.Len(t, first, 1)
	assert.Equal(t, first[0], res.Header.Get(headerSpeechModel), "the header names the lane of the first audio")
	assert.ElementsMatch(t, []string{"orpheus-a", "orpheus-b"}, strings.Split(res.Trailer.Get(trailerSpeechModels), ","))
	for _, sent := range stub.tokenBodies {
		assert.Equal(t, orpheusTemperature, sent["temperature"], "sampling does not depend on the lane")
		assert.Contains(t, sent["prompt"], "<|audio|>tara: Sentence ")
	}
	assert.Equal(t, before+float64(testSpreadSegs),
		testutil.ToFloat64(labelGroupRouteDecisionsTotal.WithLabelValues(testSpeechLabel, "round-robin", elasticOutcomeSeat)),
		"the request's pick plus one per later segment")
	assert.Zero(t, rec.calls.Load(), "a free seat anywhere wakes nothing")
}

// A label without a standby, and a lane named directly, keep every segment
// on the lane the request resolved to.
func TestLaneSpeechWithoutStandbyKeepsOneLane(t *testing.T) {
	for _, tc := range []struct{ name, model string }{
		{"label without a standby", testSpeechLabel},
		{"lane by name", "orpheus-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, stub, load, _ := spreadProxy(t,
				spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-a"),
				spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
			)
			input, err := json.Marshal(spreadInput())
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			p.handleAudioSpeech(rec, speechPOST(`{"model":"`+tc.model+`","input":`+string(input)+`,"response_format":"pcm"}`))

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, stub.prompts, testSpreadSegs)
			assert.Len(t, load.usedLanes(), 1, "every segment on one lane")
			lane := rec.Header().Get(headerSpeechModel)
			for _, sent := range stub.tokenBodies {
				assert.Equal(t, lane, sent["model"])
			}
			assert.Equal(t, consecutive(1, testSpreadSegs*testSpreadFrames), frameCodes(t, rec.Body.Bytes()))
		})
	}
}

// A copy whose voices or decode lane differ is not the same speech lane for
// this request and takes none of its segments.
func TestLaneSpeechSpreadSkipsADifferentSpeechLane(t *testing.T) {
	p, _, load, _ := spreadProxy(t,
		spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, map[string]string{constants.AnnotationRoutePriority: "100"}),
		labelService("orpheus-a"),
		spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, map[string]string{annotationSpeechVoices: "leo"}),
		labelService("orpheus-b"),
		standbyCopy(),
	)
	rec := speakLabel(t, p, nil)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]bool{"orpheus-a": true}, load.usedLanes(), "orpheus-b has no voice tara")
}

// A segment that finds the group's Ready members at their seats is still
// placed, and the parked standby gets demand; the proxy-internal background
// workload places it the same way and stamps nothing.
func TestLaneSpeechSaturatedSegmentWakesStandby(t *testing.T) {
	for _, background := range []bool{false, true} {
		t.Run(fmt.Sprintf("background=%v", background), func(t *testing.T) {
			p, stub, load, rec := spreadProxy(t,
				spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-a"),
				standbyCopy(),
			)
			header := http.Header{}
			if background {
				header.Set(benchmarkconfig.HeaderInternalWorkloadClass, benchmarkconfig.WorkloadClassBackground)
			}
			res := speakLabel(t, p, header)

			require.Equal(t, http.StatusOK, res.Code, res.Body.String())
			require.Len(t, stub.prompts, testSpreadSegs)
			assert.Equal(t, map[string]bool{"orpheus-a": true}, load.usedLanes())
			assert.Equal(t, 2, load.max["orpheus-a"], "the request's two parallel segments share the only Ready copy")
			if background {
				time.Sleep(20 * time.Millisecond)
				assert.Zero(t, rec.calls.Load(), "the background workload creates no demand")
				for _, h := range stub.headers {
					if h.Get("X-Request-ID") != "" {
						assert.Equal(t, benchmarkconfig.WorkloadClassBackground, h.Get(benchmarkconfig.HeaderInternalWorkloadClass),
							"the forwards still carry the workload class")
					}
				}
				return
			}
			rec.waitCalls(t, 1)
			assert.Equal(t, []string{testSpreadStandby}, rec.woken())
		})
	}
}

// A copy that fails before a segment's first frame hands the segment to the
// other copy; nothing of the failed attempt reaches the caller. A refusal
// that another copy would answer the same way (a 4xx) is passed through.
func TestLaneSpeechSegmentRetriedOnAnotherCopy(t *testing.T) {
	preferA := map[string]string{constants.AnnotationRoutePriority: "100"}

	t.Run("5xx before the first frame", func(t *testing.T) {
		p, stub, load, _ := spreadProxy(t,
			spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, preferA), labelService("orpheus-a"),
			spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
			standbyCopy(),
		)
		load.fail["orpheus-a"] = http.StatusServiceUnavailable
		res := speakLabel(t, p, nil)

		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		assert.Equal(t, []string{"orpheus-a", "orpheus-b"}, load.lanesOf(0), "segment 0 went to the preferred copy, then the other")
		assert.Equal(t, "orpheus-b", res.Header().Get(headerSpeechModel))
		assert.Empty(t, res.Header().Get(headerActivation), "the failed copy's activation is not the one that served")
		assert.Equal(t, "orpheus-b", res.Result().Trailer.Get(trailerSpeechModels))
		assert.Equal(t, consecutive(1, testSpreadSegs*testSpreadFrames), frameCodes(t, res.Body.Bytes()))
		assert.Len(t, stub.prompts, testSpreadSegs, "the failed attempts generated nothing")
		var retried bool
		for _, h := range stub.headers {
			retried = retried || strings.HasSuffix(h.Get("X-Request-ID"), "-tts0r1")
		}
		assert.True(t, retried, "the second attempt carries its own step")
	})

	t.Run("every copy fails", func(t *testing.T) {
		p, _, load, _ := spreadProxy(t,
			spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, preferA), labelService("orpheus-a"),
			spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
			standbyCopy(),
		)
		load.fail["orpheus-a"] = http.StatusServiceUnavailable
		load.fail["orpheus-b"] = http.StatusBadGateway
		res := speakLabel(t, p, nil)

		assert.Equal(t, http.StatusBadGateway, res.Code, "the last copy's answer")
		assert.Contains(t, res.Body.String(), "orpheus-b")
		assert.Equal(t, []string{"orpheus-a", "orpheus-b"}, load.lanesOf(0), "one more attempt, not more")
	})

	t.Run("4xx is not retried", func(t *testing.T) {
		p, _, load, _ := spreadProxy(t,
			spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, preferA), labelService("orpheus-a"),
			spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
			standbyCopy(),
		)
		load.fail["orpheus-a"] = http.StatusBadRequest
		res := speakLabel(t, p, nil)

		assert.Equal(t, http.StatusBadRequest, res.Code)
		assert.Equal(t, []string{"orpheus-a"}, load.lanesOf(0))
	})

	t.Run("no retry without a standby", func(t *testing.T) {
		p, _, load, _ := spreadProxy(t,
			spreadLane("orpheus-a", aiv1alpha2.ModelPhaseReady, preferA), labelService("orpheus-a"),
			spreadLane("orpheus-b", aiv1alpha2.ModelPhaseReady, nil), labelService("orpheus-b"),
		)
		load.fail["orpheus-a"] = http.StatusServiceUnavailable
		res := speakLabel(t, p, nil)

		assert.Equal(t, http.StatusServiceUnavailable, res.Code, "passed through as before")
		assert.Equal(t, []string{"orpheus-a"}, load.lanesOf(0))
	})
}

// A seat-aware pick with a single free member reserves it, so the next pick
// of the same moment sees that member full before its connection starts.
func TestPickElastic_SingleFreeMemberIsReserved(t *testing.T) {
	p, _ := elasticProxy(t,
		standbyLane{name: "base", phase: aiv1alpha2.ModelPhaseReady, seats: "1"},
		standbyLane{name: "copy", phase: aiv1alpha2.ModelPhaseIdle, seats: "1", standby: "orpheus-tts"},
	)
	setReservationLedger(t, p, time.Minute)
	ctx := withoutStandbyWake(context.Background())

	name, outcome, ok := p.pickElastic(ctx, "orpheus-tts", []string{"base"})
	require.True(t, ok)
	assert.Equal(t, "base", name)
	assert.Equal(t, elasticOutcomeSeat, outcome)

	_, outcome, ok = p.pickElastic(ctx, "orpheus-tts", []string{"base"})
	require.True(t, ok)
	assert.Equal(t, elasticOutcomeSaturated, outcome, "the first pick holds the only seat")

	// The connections replace the reservations they were picked under.
	p.incrementConnections("base")
	p.incrementConnections("base")
	assert.Zero(t, p.reservations().pending("base"))
}
