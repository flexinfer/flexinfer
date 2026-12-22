package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

const (
	finishChunk = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}],"usage":null}` + "\n\n"
	usageChunk  = `data: {"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":64}}` + "\n\n"
	textChunk   = `data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}` + "\n\n"
	doneChunk   = "data: [DONE]\n\n"
)

// captureJSONLogs redirects the default logger and returns a reader of the
// lines with the given event.
func captureJSONLogs(t *testing.T) func(event string) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func(event string) []map[string]any {
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil && m["event"] == event {
				out = append(out, m)
			}
		}
		return out
	}
}

func finishCount(model, reason, stream string) float64 {
	return testutil.ToFloat64(finishReasonsTotal.WithLabelValues(model, reason, stream))
}

func TestFinishReasonScanner(t *testing.T) {
	big := strings.Repeat("x", 2*streamUsageTailCap)
	tests := []struct {
		name, sse, want string
	}{
		{"with usage chunk", textChunk + finishChunk + usageChunk + doneChunk, "length"},
		{"without usage chunk", textChunk + finishChunk + doneChunk, "length"},
		{"cut before the finish", textChunk + textChunk, ""},
		{"cut inside the value", textChunk + `data: {"choices":[{"finish_reason":"sto`, ""},
		{"spaces around the colon", `data: {"choices": [{"finish_reason" : "stop"}]}` + "\n\n", "stop"},
		{"last non-null wins", finishChunk + `data: {"choices":[{"finish_reason":"stop"}]}` + "\n\n" + textChunk, "stop"},
		{"empty string is no reason", `data: {"choices":[{"finish_reason":""}]}` + "\n\n", ""},
		{"finish chunk above the tail cap", textChunk +
			`data: {"choices":[{"finish_reason":"tool_calls","delta":{"arguments":"` + big + `"}}]}` + "\n\n" + doneChunk, "tool_calls"},
		{"finish chunk followed by more than the tail cap", finishChunk + ": " + big + "\n\n" + usageChunk, "length"},
		{"generated text naming the field", `data: {"choices":[{"delta":{"content":"{\"finish_reason\":\"stop\"}"},"finish_reason":null}]}` + "\n\n", ""},
		{"value naming the field", `data: {"choices":[{"delta":{"content":"finish_reason"},"finish_reason":"stop"}]}` + "\n\n", "stop"},
		{"several choices use the first", `data: {"choices":[{"finish_reason":"stop"},{"finish_reason":"length"}]}` + "\n\n", "stop"},
		{"first choice still running", `data: {"choices":[{"finish_reason":null},{"finish_reason":"length"}]}` + "\n\n", ""},
		{"crlf framing", strings.ReplaceAll(textChunk+finishChunk, "\n", "\r\n"), "length"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var whole, split finishReasonScanner
			whole.scan([]byte(tc.sse))
			require.Equal(t, tc.want, whole.reason())
			for i := range len(tc.sse) {
				split.scan([]byte(tc.sse[i : i+1]))
			}
			require.Equal(t, tc.want, split.reason(), "one byte per read")
		})
	}
}

func TestFinishReasonScannerDoesNotAllocate(t *testing.T) {
	chunk := []byte(textChunk + finishChunk)
	var s finishReasonScanner
	require.Zero(t, testing.AllocsPerRun(100, func() { s.scan(chunk) }))
}

func TestFinishReasonLabelIsBounded(t *testing.T) {
	for _, known := range []string{"", "stop", "length", "tool_calls", "content_filter", "function_call"} {
		assert.Equal(t, known, finishReasonLabel(known))
	}
	for _, unknown := range []string{"abort", "STOP", "eos_token", strings.Repeat("a", 500)} {
		assert.Equal(t, "other", finishReasonLabel(unknown))
	}
}

// streamThrough runs an SSE body through logUpstreamUsage and drains it one
// byte at a time, as the reverse proxy would in small reads.
func streamThrough(t *testing.T, model, sse string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx := withRequestedModel(context.Background(), "workhorse")
	req = req.WithContext(withUsageLogCtx(ctx, &usageLogCtx{
		model: model, resolvedModel: model, path: "/v1/chat/completions",
		stream: true, requestID: "req-1", startedAt: time.Now(),
	}))
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(iotest.OneByteReader(strings.NewReader(sse))),
		Request:    req,
	}
	require.NoError(t, (&Proxy{}).logUpstreamUsage(resp))
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, sse, string(out), "stream must pass through unchanged")
	require.NoError(t, resp.Body.Close())
	require.NoError(t, resp.Body.Close(), "a second Close must not record again")
}

func TestStreamEndCountsAndLogsTheFinishReason(t *testing.T) {
	const model = "finish-stream-lane"
	tests := []struct {
		name, sse, reason, label string
		usage                    bool
	}{
		{"with usage", textChunk + finishChunk + usageChunk + doneChunk, "length", "length", true},
		{"without usage", textChunk + finishChunk + doneChunk, "length", "length", false},
		{"unknown reason", `data: {"choices":[{"finish_reason":"abort"}]}` + "\n\n" + doneChunk, "abort", "other", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureJSONLogs(t)
			before := finishCount(model, tc.label, "true")

			streamThrough(t, model, tc.sse)

			assert.Equal(t, before+1, finishCount(model, tc.label, "true"))
			usage := logs("request_usage")
			require.Len(t, usage, 1)
			assert.NotContains(t, usage[0], "finish_reason", "the header-time line is unchanged for streams")
			end := logs("request_stream_end")
			require.Len(t, end, 1)
			assert.Equal(t, "req-1", end[0]["request_id"])
			assert.Equal(t, "workhorse", end[0]["requested_model"])
			assert.Equal(t, model, end[0]["resolved_model"])
			assert.Equal(t, tc.reason, end[0]["finish_reason"])
			assert.NotContains(t, end[0], "finish_reason_missing")
			if tc.usage {
				assert.EqualValues(t, 120, end[0]["prompt_tokens"])
				assert.EqualValues(t, 64, end[0]["completion_tokens"])
			} else {
				assert.NotContains(t, end[0], "prompt_tokens")
				assert.NotContains(t, end[0], "completion_tokens")
			}
		})
	}
}

func TestStreamEndWithoutAFinishReasonIsMarkedAndNotCounted(t *testing.T) {
	const model = "finish-stream-cut-lane"
	logs := captureJSONLogs(t)

	streamThrough(t, model, textChunk)

	end := logs("request_stream_end")
	require.Len(t, end, 1)
	assert.Equal(t, true, end[0]["finish_reason_missing"])
	assert.Equal(t, "", end[0]["finish_reason"])
	for _, label := range []string{"stop", "length", "other", ""} {
		assert.Zero(t, finishCount(model, label, "true"))
	}
}

func TestNonStreamedCompletionCountsTheFinishReason(t *testing.T) {
	const model = "finish-nonstream-lane"
	before := finishCount(model, "stop", "false")
	logs := captureJSONLogs(t)
	for _, body := range []string{
		`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`{"choices":[{"finish_reason":null}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		// No resolved model: the label falls back to the requested one.
		req = req.WithContext(withUsageLogCtx(context.Background(), &usageLogCtx{
			model: model, path: "/v1/chat/completions", startedAt: time.Now(),
		}))
		require.NoError(t, (&Proxy{}).logUpstreamUsage(&http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}))
	}
	assert.Equal(t, before+1, finishCount(model, "stop", "false"))
	assert.Zero(t, finishCount(model, "other", "false"))
	assert.Empty(t, logs("request_stream_end"))
}

// requested_model is the caller's own name on both lines, while model and
// resolved_model keep naming the lane.
func TestRequestedModelIsLoggedAsTheCallerSentIt(t *testing.T) {
	check := func(t *testing.T, logs func(string) []map[string]any, requested, lane string) {
		t.Helper()
		for _, event := range []string{"request_start", "request_usage"} {
			lines := logs(event)
			require.Len(t, lines, 1, event)
			assert.Equal(t, requested, lines[0]["requested_model"], event)
			assert.Equal(t, lane, lines[0]["model"], event)
			assert.Equal(t, lane, lines[0]["resolved_model"], event)
		}
	}
	twoLanes := func(t *testing.T) *spillFixture {
		f := newSpillFixture(t,
			classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
			classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
		require.NoError(t, f.p.client.Create(context.Background(), &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name: "home", Namespace: f.p.namespace,
				Annotations: map[string]string{AnnotationServiceLabels: "workhorse"},
			},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 8000}}},
		}))
		return f
	}

	t.Run("plain", func(t *testing.T) {
		f := twoLanes(t)
		logs := captureJSONLogs(t)
		require.Equal(t, http.StatusOK, f.serve(t, chatReq("home")).Code)
		check(t, logs, "home", "home")
	})
	t.Run("label", func(t *testing.T) {
		f := twoLanes(t)
		logs := captureJSONLogs(t)
		require.Equal(t, http.StatusOK, f.serve(t, chatReq("workhorse")).Code)
		check(t, logs, "workhorse", "home")
	})
	t.Run("QoS suffix", func(t *testing.T) {
		f := twoLanes(t)
		logs := captureJSONLogs(t)
		require.Equal(t, http.StatusOK, f.serve(t, chatReq("home-background")).Code)
		check(t, logs, "home-background", "home")
	})
	t.Run("overflow by lane name", func(t *testing.T) {
		f := twoLanes(t)
		inFlight(f.p, "home", 2)
		logs := captureJSONLogs(t)
		rec := f.serve(t, chatReq("home"))
		require.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
		check(t, logs, "home", "twin")
	})
	t.Run("overflow by label", func(t *testing.T) {
		f := twoLanes(t)
		inFlight(f.p, "home", 2)
		logs := captureJSONLogs(t)
		rec := f.serve(t, chatReq("workhorse"))
		require.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
		check(t, logs, "workhorse", "twin")
	})
}

// A caller that hangs up mid-stream still gets its end line, through the real
// reverse proxy, once the aborted copy closes the body.
func TestStreamEndIsLoggedWhenTheCallerDisconnects(t *testing.T) {
	f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, textChunk)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	f.p.directLoadTargets.Store("home", upstream.URL)
	logs := captureJSONLogs(t)

	served := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served)
		f.p.handleRequest(w, r)
	}))
	t.Cleanup(front.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"home","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := front.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	_, err = io.ReadFull(resp.Body, make([]byte, len(textChunk)))
	require.NoError(t, err)
	cancel()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the proxy did not return after the caller left")
	}

	end := logs("request_stream_end")
	require.Len(t, end, 1)
	assert.Equal(t, true, end[0]["finish_reason_missing"])
	assert.Equal(t, "home", end[0]["resolved_model"])
	assert.NotEmpty(t, end[0]["request_id"])
}

func BenchmarkFinishReasonScanner(b *testing.B) {
	chunk := []byte(textChunk)
	b.SetBytes(int64(len(chunk)))
	var s finishReasonScanner
	for b.Loop() {
		s.scan(chunk)
	}
}
