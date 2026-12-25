package autotune

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestProbeChatDecodeTPS_ReasoningDeltas streams a thinking lane: several
// reasoning-only deltas spaced by sleeps, one content delta, then usage. The
// decode window must open on the first reasoning delta, so tps is positive.
// Bounds are deliberately loose: the window is at least the sum of the sleeps,
// and a loaded runner only stretches it, which lowers tps.
func TestProbeChatDecodeTPS_ReasoningDeltas(t *testing.T) {
	const (
		reasoningDeltas = 3
		gap             = 25 * time.Millisecond
		usageTokens     = 40
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer does not support flushing")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", s)
			flusher.Flush()
		}
		for i := 0; i < reasoningDeltas; i++ {
			if i%2 == 0 {
				send(`{"choices":[{"delta":{"reasoning_content":"think"}}]}`)
			} else {
				send(`{"choices":[{"delta":{"reasoning":"think"}}]}`)
			}
			time.Sleep(gap)
		}
		send(`{"choices":[{"delta":{"content":"answer"}}]}`)
		send(fmt.Sprintf(`{"choices":[],"usage":{"completion_tokens":%d}}`, usageTokens))
		send("[DONE]")
	}))
	defer srv.Close()

	tps, err := probeChatDecodeTPS(context.Background(), srv.Client(), srv.URL, "m", "p", 64)
	if err != nil {
		t.Fatalf("probeChatDecodeTPS: %v", err)
	}
	if tps <= 0 {
		t.Fatalf("tps = %v, want > 0 for a lane that streams reasoning deltas", tps)
	}
	minWindow := (time.Duration(reasoningDeltas) * gap).Seconds()
	if upper := usageTokens / (minWindow * 0.5); tps > upper {
		t.Fatalf("tps = %v, want <= %v (window shorter than the server's sleeps)", tps, upper)
	}
}

func TestMedianFloat(t *testing.T) {
	cases := []struct {
		name string
		in   []float64
		want float64
	}{
		{"empty", nil, 0},
		{"odd", []float64{1, 2, 3}, 2},
		{"even", []float64{1, 2, 3, 4}, 2.5},
		{"unsorted", []float64{9, 1, 5, 3, 7}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]float64(nil), tc.in...)
			if got := medianFloat(tc.in); got != tc.want {
				t.Fatalf("medianFloat(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range in {
				if in[i] != tc.in[i] {
					t.Fatalf("medianFloat mutated its input: %v -> %v", in, tc.in)
				}
			}
		})
	}
}

func TestParseChatSSE(t *testing.T) {
	cases := []struct {
		name        string
		line        string
		wantContent string
		wantToken   bool
		wantUsage   int
		wantOK      bool
	}{
		{"content", `data: {"choices":[{"delta":{"content":"hi"}}]}`, "hi", true, 0, true},
		{"reasoning_content", `data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}`, "", true, 0, true},
		{"reasoning", `data: {"choices":[{"delta":{"reasoning":"hmm"}}]}`, "", true, 0, true},
		{"usage only", `data: {"choices":[],"usage":{"completion_tokens":17}}`, "", false, 17, true},
		{"done", "data: [DONE]", "", false, 0, false},
		{"non-data line", ": keep-alive", "", false, 0, false},
		{"bad json", "data: {not json", "", false, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content, token, usage, ok := parseChatSSE(tc.line + "\n")
			if content != tc.wantContent || token != tc.wantToken || usage != tc.wantUsage || ok != tc.wantOK {
				t.Fatalf("parseChatSSE(%q) = (%q, %v, %d, %v), want (%q, %v, %d, %v)",
					tc.line, content, token, usage, ok, tc.wantContent, tc.wantToken, tc.wantUsage, tc.wantOK)
			}
		})
	}
}
