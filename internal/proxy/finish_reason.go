package proxy

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
)

// finishReasonsTotal counts how successful completions ended, streamed or
// not. Completions whose finish reason never reached the proxy (the caller
// left first, or the engine sent none) are not counted, so the gap to
// completionsTotal for the same model and stream flag is their number.
var finishReasonsTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "flexinfer_proxy_completion_finish_reasons_total",
		Help: "Successful completions by resolved model, finish reason (stop, length, tool_calls, content_filter, function_call, other) and stream flag. Completions that reported no finish reason are not counted.",
	},
	[]string{"model", "finish_reason", "stream"},
)

// finishReasonLabel bounds an engine's finish_reason to a fixed label set. ""
// means no finish reason was reported and nothing should be counted.
func finishReasonLabel(reason string) string {
	switch reason {
	case "", "stop", "length", "tool_calls", "content_filter", "function_call":
		return reason
	default:
		return "other"
	}
}

func recordFinishReason(model, reason, stream string) {
	if label := finishReasonLabel(reason); label != "" {
		finishReasonsTotal.WithLabelValues(model, label, stream).Inc()
	}
}

const finishReasonKey = `"finish_reason"`

// finishReasonMaxLen is how much of a finish reason value is kept; a longer
// one is cut in the log and counted as "other".
const finishReasonMaxLen = 32

type finishScanState uint8

const (
	finishScanKey   finishScanState = iota // looking for finishReasonKey
	finishScanColon                        // key matched, expecting ':'
	finishScanStart                        // ':' seen, expecting the value
	finishScanValue                        // inside the string value
)

// finishReasonScanner finds the last non-empty choices[0].finish_reason of an
// SSE completion stream as its bytes pass, however the bytes are split into
// reads and however large a frame is. It keeps no frame, so a tool-call or
// reasoning delta larger than streamUsageTailCap cannot hide the reason, and it
// does not allocate until the reason is read.
//
// It matches the raw bytes `"finish_reason"` followed by a colon rather than
// parsing JSON. Generated text cannot fake that: quotes inside a JSON string
// are escaped, so a completion that talks about finish_reason never holds the
// key's closing quote and colon unescaped. Only the first finish_reason of a
// line counts, which is choices[0] in a frame that carries several choices.
type finishReasonScanner struct {
	state   finishScanState
	matched int  // bytes of finishReasonKey matched so far
	inLine  bool // this line's first finish_reason was already seen

	value    [finishReasonMaxLen]byte // value being read
	valueLen int
	last     [finishReasonMaxLen]byte // last complete non-empty value
	lastLen  int
}

func (s *finishReasonScanner) scan(p []byte) {
	for _, c := range p {
		if c == '\n' {
			s.state, s.matched, s.inLine = finishScanKey, 0, false
			continue
		}
		if s.inLine && s.state == finishScanKey {
			continue
		}
		switch s.state {
		case finishScanKey:
			s.matchKey(c)
		case finishScanColon:
			switch c {
			case ' ', '\t', '\r':
			case ':':
				s.state, s.inLine = finishScanStart, true
			default: // the text was a value, not a key
				s.state = finishScanKey
				s.matchKey(c)
			}
		case finishScanStart:
			switch c {
			case ' ', '\t', '\r':
			case '"':
				s.state, s.valueLen = finishScanValue, 0
			default: // null
				s.state = finishScanKey
			}
		case finishScanValue:
			if c != '"' {
				if s.valueLen < len(s.value) {
					s.value[s.valueLen] = c
					s.valueLen++
				}
				continue
			}
			if s.valueLen > 0 {
				s.last, s.lastLen = s.value, s.valueLen
			}
			s.state = finishScanKey
		}
	}
}

// matchKey advances the key match by one byte. The key holds a quote only at
// its ends, so after a mismatch the only possible new start is c itself.
func (s *finishReasonScanner) matchKey(c byte) {
	switch c {
	case finishReasonKey[s.matched]:
		s.matched++
		if s.matched == len(finishReasonKey) {
			s.state, s.matched = finishScanColon, 0
		}
	case '"':
		s.matched = 1
	default:
		s.matched = 0
	}
}

// reason returns the finish reason seen so far, or "".
func (s *finishReasonScanner) reason() string {
	return string(s.last[:s.lastLen])
}

// logStreamEnd writes the end-of-stream line of a streamed completion. The
// request_usage line is written when the response headers arrive, before any
// of this is known; request_id joins the two. A stream that ended without a
// finish reason (usually a caller that disconnected) is logged with
// finish_reason_missing=true.
func logStreamEnd(requestID, requestedModel, model, reason string, promptTokens, completionTokens int, usageOK bool) {
	args := []any{
		"event", "request_stream_end",
		"request_id", requestID,
		"requested_model", requestedModel,
		"resolved_model", model,
		"finish_reason", reason,
	}
	if reason == "" {
		args = append(args, "finish_reason_missing", true)
	}
	if usageOK {
		args = append(args, "prompt_tokens", promptTokens, "completion_tokens", completionTokens)
	}
	slog.Info("request stream end", args...)
}

// requestedModelKey carries the model name a caller sent. It lives in the
// request context because every reroute (overflow, class, context overflow,
// swap replay, cold-start queue) derives its context from the caller's, while
// the model name passed along is replaced by the lane that serves.
type requestedModelKey struct{}

func withRequestedModel(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, requestedModelKey{}, name)
}

// requestedModelFrom returns the model name as the caller sent it, before
// QoS-suffix, label, alias, LoRA or overflow resolution. It is "" for a
// request that bypassed handleRequest.
func requestedModelFrom(ctx context.Context) string {
	name, _ := ctx.Value(requestedModelKey{}).(string)
	return name
}
