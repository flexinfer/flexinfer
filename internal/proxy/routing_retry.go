package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/flexinfer/flexinfer/internal/routing"
	"github.com/flexinfer/flexinfer/pkg/k8surl"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// Self-healing upstream forwarding.
//
// The proxy caches a per-model fast-path target in p.directLoadTargets
// ("http://<podIP>:<port>") for models served by the multi-subprocess runtime.
// That map is populated at startup (recoverDirectLoadTargets) and on activation
// (tryDirectRuntimeLoad) but was never invalidated and is not periodically
// refreshed. So when a runtime pod restarted (new pod IP / per-model port), the
// stale entry pinned a dead address and every request dialed it and 502'd until
// the proxy itself restarted or the model re-activated.
//
// forwardWithRetry closes that gap: on a connection-level (dial) failure it
// drops the stale direct-load target so subsequent requests re-resolve, and it
// retries the in-flight request once against a freshly resolved target. Retrying
// is safe because httputil.ReverseProxy only invokes its ErrorHandler for
// RoundTrip (pre-response) errors — at that point nothing has been written to
// the client, so the buffered request body can be replayed without corrupting a
// partially-sent response.
//
// A request drained from a cold-start queue gets a longer retry for a refused
// dial. The controller marks a Model Ready from the same pod readiness that
// puts the pod into the Service's EndpointSlice, and kube-proxy programs the
// ClusterIP after that, so the drain can reach the Service while the dial is
// still REJECTed. KT-FLEX 2026-11-03: the first request drained from a cold
// Wan 2.1 queue was refused on both attempts and got a 502; a request 150 ms
// later was served. Requests to a Ready lane keep the short retry.

const (
	defaultMaxForwardAttempts = 2
	upstreamRetryBackoff      = 50 * time.Millisecond
	maxForwardAttemptsCap     = 3
	// envMaxForwardAttempts tunes (or disables, with "1") the upstream retry.
	envMaxForwardAttempts = "FLEXINFER_PROXY_UPSTREAM_MAX_ATTEMPTS"

	// defaultColdStartDialWindow is how long a drained cold-start request
	// keeps retrying a refused dial, with the backoff doubling from
	// upstreamRetryBackoff to coldStartRetryBackoffCap.
	defaultColdStartDialWindow = 5 * time.Second
	coldStartRetryBackoffCap   = time.Second
)

type coldStartDrainCtxKey struct{}

// withColdStartDrain marks r as drained from a cold-start queue.
func withColdStartDrain(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), coldStartDrainCtxKey{}, true))
}

func isColdStartDrain(ctx context.Context) bool {
	drained, _ := ctx.Value(coldStartDrainCtxKey{}).(bool)
	return drained
}

// coldStartRetryBackoff is the wait after the (attempt+1)th refused dial of a
// drained cold-start request: 50 ms, 100 ms, 200 ms, ... up to 1 s.
func coldStartRetryBackoff(attempt int) time.Duration {
	wait := upstreamRetryBackoff
	for i := 0; i < attempt && wait < coldStartRetryBackoffCap; i++ {
		wait *= 2
	}
	return min(wait, coldStartRetryBackoffCap)
}

// forwardResult carries the upstream transport error (if any) from the
// ReverseProxy ErrorHandler back to forwardWithRetry. A non-nil err means the
// RoundTrip failed before any response byte was written to the client.
type forwardResult struct {
	err error
}

type forwardResultCtxKey struct{}

func withForwardResult(ctx context.Context, fr *forwardResult) context.Context {
	return context.WithValue(ctx, forwardResultCtxKey{}, fr)
}

func forwardResultFromContext(ctx context.Context) *forwardResult {
	fr, _ := ctx.Value(forwardResultCtxKey{}).(*forwardResult)
	return fr
}

// maxForwardAttempts returns the total number of forward attempts (>=1).
// Configurable via FLEXINFER_PROXY_UPSTREAM_MAX_ATTEMPTS, clamped to [1, 3].
// "1" disables retry (single attempt, the legacy behavior).
func maxForwardAttempts() int {
	v := os.Getenv(envMaxForwardAttempts)
	if v == "" {
		return defaultMaxForwardAttempts
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return defaultMaxForwardAttempts
	}
	if n > maxForwardAttemptsCap {
		return maxForwardAttemptsCap
	}
	return n
}

// classifyUpstreamErr reports whether an upstream forwarding error is a
// connection-establishment failure worth retrying against a fresh target, plus
// a short reason label for metrics. These are exactly the symptoms of a moved /
// restarting backend pod (stale fast-path target, rolling runtime).
func classifyUpstreamErr(err error) (reason string, retryable bool) {
	if err == nil {
		return "", false
	}
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "conn_refused", true
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "host_unreachable", true
	case errors.Is(err, syscall.ECONNRESET):
		return "conn_reset", true
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof", true
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return "timeout", true
	}
	return "other", false
}

// resolveTargetURL picks the upstream target for a request. On the first attempt
// it honors strategy routing and the direct-load fast path. On retry
// (skipDirect=true) it bypasses both and goes straight to the Service DNS name,
// which load-balances across the model's Ready endpoints via kube-proxy — so a
// retry never re-selects the same dead pod that just failed.
//
// fromDirect reports that the returned target came from the direct-load cache,
// which is the only target class that can go stale without invalidation.
func (p *Proxy) resolveTargetURL(ctx context.Context, r *http.Request, resolvedModel string, port int32, bodyBytes []byte, skipDirect bool) (targetURL string, targetPod string, fromDirect bool) {
	if !skipDirect {
		strategy := p.getRoutingStrategy(ctx, resolvedModel)
		if strategy != routing.StrategyDefault && p.router != nil {
			decision := p.router.RouteWithDecision(resolvedModel, strategy, r, bodyBytes, p.getPodConnections)
			targetPod = decision.Target
			if targetPod != "" {
				targetURL = fmt.Sprintf("http://%s", targetPod)
			}
			p.recordRoutingObservability(resolvedModel, strategy, decision, targetPod)
		}
		if targetURL == "" {
			if dt, ok := p.directLoadTargets.Load(resolvedModel); ok {
				return dt, "", true
			}
		}
	}
	if targetURL == "" {
		targetURL = k8surl.ServiceURL(resolvedModel, p.namespace, port, true)
	}
	return targetURL, targetPod, false
}

// forwardWithRetry forwards the request to the resolved upstream, self-healing
// stale direct-load targets and retrying once on a dial-class failure.
//
//   - routeBody is the original request body used for routing decisions
//     (strategy routing keys on the original payload, before model rewriting).
//   - forwardBody is the final body sent upstream (after model-name rewrite +
//     max_tokens clamp). It is replayed on each attempt. Either may be nil.
func (p *Proxy) forwardWithRetry(w http.ResponseWriter, r *http.Request, modelName, resolvedModel string, port int32, routeBody, forwardBody []byte) {
	ctx := r.Context()
	var laneErr error
	var completed bool
	var firstByte bool
	enabled := p.laneConfig.LaneBreakerThreshold > 0
	if enabled {
		defer func() {
			aborted := recover()
			if aborted != nil {
				completed = false
				laneErr = io.ErrUnexpectedEOF
				if firstByte && ctx.Err() != nil {
					laneErr = nil
				}
			}
			p.recordLane(resolvedModel, completed, laneErr)
			if aborted != nil {
				panic(aborted)
			}
		}()
	}

	maxAttempts := maxForwardAttempts()
	if _, streamed := streamedBody(r); streamed {
		// A job's input streamed from the spool cannot be sent twice: the
		// first attempt consumes it. The job runner retries the job.
		maxAttempts = 1
	}
	// A drained cold-start request retries a refused dial until dialDeadline;
	// a single configured attempt still disables every retry.
	var dialDeadline time.Time
	if maxAttempts > 1 && isColdStartDrain(ctx) {
		window := p.coldStartDialWindow
		if window == 0 {
			window = defaultColdStartDialWindow
		}
		dialDeadline = time.Now().Add(window)
	}

	maxTokensForLog, streamForLog := parseRequestForUsageLog(forwardBody)
	constraintForLog := requestConstraint(r.URL.Path, forwardBody)
	startedAt := time.Now()
	caller := callerIdentityFrom(r)
	wantPrefix := prefixHitOptIn(r.Header.Get(headerWantPrefixHit))
	path := r.URL.Path
	var qosClass, qosSource, qosCaller string
	if d := qosDecisionFrom(ctx); d != nil {
		qosClass, qosSource, qosCaller = string(d.class), string(d.source), d.caller
	}

	for attempt := 0; ; attempt++ {
		targetURL, targetPod, fromDirect := p.resolveTargetURL(ctx, r, resolvedModel, port, routeBody, attempt > 0)

		// Replay the buffered body for this attempt.
		if len(forwardBody) > 0 {
			r.Body = io.NopCloser(bytes.NewReader(forwardBody))
			r.ContentLength = int64(len(forwardBody))
		}

		fr := &forwardResult{}
		areq := r.WithContext(withForwardResult(withUsageLogCtx(ctx, &usageLogCtx{
			model:         modelName,
			resolvedModel: resolvedModel,
			path:          path,
			maxTokens:     maxTokensForLog,
			stream:        streamForLog,
			userAgent:     caller.userAgent,
			requestID:     caller.requestID,
			startedAt:     startedAt,
			wantPrefixHit: wantPrefix,
			targetURL:     targetURL,
			qosClass:      qosClass,
			qosSource:     qosSource,
			caller:        qosCaller,
			constraint:    constraintForLog,
		}), fr))

		rp, ok := p.loadOrCreateProxy(targetURL)
		if !ok {
			validation.WriteInternalError(w, "Internal error routing request")
			return
		}

		// Release on normal returns and ReverseProxy's interrupted-stream panic.
		// Each attempt releases before retrying; the defer is a panic safeguard.
		releasePod := func() {}
		if targetPod != "" {
			p.incrementPodConnections(targetPod)
			released := false
			releasePod = func() {
				if !released {
					p.decrementPodConnections(targetPod)
					released = true
				}
			}
			defer releasePod()
		}
		if attempt > 0 {
			slog.Debug("retrying upstream after dial failure",
				"model", resolvedModel, "attempt", attempt, "target", targetURL)
		}
		expired := false
		if enabled {
			b := p.lane(resolvedModel)
			b.mu.Lock()
			budget := b.budget
			if budget == 0 {
				_, _, budget = p.laneDurations()
			}
			b.target = targetURL
			b.upstreamModel = resolvedModel
			// The probe path follows the request path for chat and embeddings
			// lanes; anything else keeps what prepareLane derived from the
			// Model's serve-paths (the health probe for images, audio, rerank).
			if path == "/v1/embeddings" {
				b.path = path
			} else if path == "/v1/chat/completions" || path == "/v1/completions" || b.path == "" {
				b.path = "/v1/chat/completions"
			}
			b.mu.Unlock()
			attemptCtx, cancel := context.WithCancel(areq.Context())
			timer := time.AfterFunc(budget, cancel)
			local := *rp
			base := local.Transport
			if base == nil {
				base = http.DefaultTransport
			}
			local.Transport = firstByteTransport{base: base, stop: timer.Stop, first: &firstByte}
			func() {
				defer cancel()
				defer timer.Stop()
				local.ServeHTTP(w, areq.WithContext(attemptCtx))
				expired = attemptCtx.Err() != nil
			}()
		} else {
			rp.ServeHTTP(w, areq)
		}
		releasePod()
		if expired && fr.err != nil {
			if ctx.Err() != nil {
				// The client left before the lane produced a byte and before
				// the lane's own first-byte budget ran out. That is the caller's
				// patience, not the lane's health: a 40-step render or a long
				// prefill is still working, so it does not count towards the
				// breaker. Only the budget timer, the lane's declared bound,
				// counts a silent upstream.
				laneErr = nil
				return
			}
			laneErr = fr.err
			p.writeLaneError(w, p.peekModel(ctx, resolvedModel), laneError{
				status:     http.StatusGatewayTimeout,
				errType:    upstreamErrorType,
				code:       validation.CodeLaneUnresponsive,
				message:    "upstream first byte budget exceeded",
				retryAfter: -1,
			})
			return
		}

		// fr.err is set only by the ReverseProxy ErrorHandler, which fires only
		// on a pre-response RoundTrip error. Nil => the response was forwarded
		// (success or a real upstream HTTP status) and was written to the client.
		if fr.err == nil {
			completed = true
			if attempt > 0 && !dialDeadline.IsZero() {
				slog.Info("cold-start forward reached the lane after refused dials",
					"model", resolvedModel, "attempts", attempt+1, "waited", time.Since(startedAt))
			}
			return
		}

		// A stale fast-path target can pin a dead pod indefinitely; drop it so
		// future requests (and our own retry) re-resolve via Service DNS.
		if fromDirect {
			p.directLoadTargets.Delete(resolvedModel)
			slog.Warn("invalidated stale direct-load target after upstream dial failure",
				"model", resolvedModel, "target", targetURL, "error", fr.err)
		}

		reason, retryable := classifyUpstreamErr(fr.err)
		if ctx.Err() != nil {
			// Client cancellation: see the first-byte branch above.
			return
		}
		if reason == "timeout" || reason == "conn_reset" || reason == "eof" {
			laneErr = fr.err
		}
		coldStartRefused := reason == "conn_refused" && time.Now().Before(dialDeadline)
		if !retryable || (attempt >= maxAttempts-1 && !coldStartRefused) {
			// Include caller identity so a failure pattern (e.g. a client that
			// times out and cancels every request) is attributable to a workload.
			slog.Warn("upstream forward failed",
				append([]any{
					"model", resolvedModel, "target", targetURL,
					"attempt", attempt, "retryable", retryable, "error", fr.err,
				}, caller.logAttrs()...)...)
			break
		}
		upstreamRetriesTotal.WithLabelValues(resolvedModel, reason).Inc()
		wait := upstreamRetryBackoff
		if coldStartRefused {
			wait = min(coldStartRetryBackoff(attempt), time.Until(dialDeadline))
		}
		select {
		case <-ctx.Done():
			// Client cancellation: see the first-byte branch above.
			return
		case <-time.After(wait):
		}
	}

	// All attempts failed at the transport layer; the ErrorHandler suppressed
	// its own write, so nothing has been sent to the client yet.
	p.writeLaneError(w, p.peekModel(ctx, resolvedModel), laneError{
		status:     http.StatusBadGateway,
		errType:    upstreamErrorType,
		code:       validation.CodeLaneUnresponsive,
		message:    "upstream unavailable",
		retryAfter: validation.DefaultRetryAfterSeconds,
	})
}
