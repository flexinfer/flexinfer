package proxy

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/modelmeta"
)

// Class routing across cards (E1 of the December round,
// .loom/local/flexinfer/10-research-gfx1100-gfx906-december-round-2026-12-01.md §6.2).
//
// KT-QOS showed that two seats in one engine cannot protect interactive
// turns. A Model annotated with flexinfer.ai/background-to names a lane with
// the same weights on another card. A background or batch request for the
// Model is served on that lane when the lane is Ready, its breaker is closed,
// it serves the request's path, its context window is at least the Model's
// own, and it has a seat; otherwise the request stays on the Model behind the
// Model's own seat gate (qos_gate.go), exactly as before.
//
// It reuses the reroute machinery of context_overflow.go and
// unavailable_reroute.go: the target's first-byte budget is loaded with
// prepareLane, the target is served once (its own background-to is never
// consulted), and X-FlexInfer-Class-Route tells the caller what happened.
//
// A target that fails before the first response byte (a 5xx or 429, which
// includes its breaker's 504, a drain's 503 and the 502 of a pod a render
// preempted) does not fail the request: the answer is held back, the request
// body is restored and the source lane serves it at once. Once the target has
// sent a 2xx or any byte the client has it, and nothing is retried.
//
// Interactive requests, the proxy-internal background workload (jobs and
// prewarm, which never create demand), LoRA adapters and anything but chat or
// text completions are never class-routed.
const annotationBackgroundTo = "flexinfer.ai/background-to"

// headerClassRoute tells the caller how class routing treated the request:
//
//	<source>-><target>                     served on the target
//	<source>-><target>;fallback=<status>   the target failed before the first byte; the source served it
//	<source>;stayed=<reason>               the target was skipped; the source served it
const headerClassRoute = "X-FlexInfer-Class-Route"

// headerServedBy names the lane (Model) that served the request, on every
// response serveProxy forwards.
const headerServedBy = "X-FlexInfer-Served-By"

// Outcomes and stay reasons, the outcome and reason labels of
// flexinfer_proxy_class_route_total.
const (
	classRouteRerouted = "rerouted"
	classRouteStayed   = "stayed"
	classRouteFallback = "fallback"

	classStayNotReady    = "target_not_ready"
	classStayMissing     = "target_missing"
	classStayBreakerOpen = "target_breaker_open"
	classStayNoSeat      = "target_no_seat"
	classStayWindow      = "target_window"
	classStayPath        = "target_path"
)

type classRoutedCtxKey struct{}

// withClassRouted marks a request as already class-routed from source, so
// the target never routes it again.
func withClassRouted(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, classRoutedCtxKey{}, source)
}

func classRoutedFrom(ctx context.Context) string {
	s, _ := ctx.Value(classRoutedCtxKey{}).(string)
	return s
}

// backgroundToTarget returns m's background lane, or "" when it names none
// (the default: no behaviour change) or names itself.
func (p *Proxy) backgroundToTarget(ctx context.Context, m *aiv1alpha2.Model) string {
	if m == nil {
		return ""
	}
	target := strings.TrimSpace(m.Annotations[annotationBackgroundTo])
	if target == "" {
		return ""
	}
	if p.resolver != nil {
		target = p.resolver.ResolveModelAlias(ctx, target)
	}
	if target == m.Name {
		return ""
	}
	return target
}

// classRouteEligible reports whether a request is one class routing may
// move: a background or batch chat or text completion for the Model itself
// (not a LoRA adapter), not yet class-routed, with its body in hand.
func classRouteEligible(r *http.Request, d *qosDecision, body []byte) bool {
	if d == nil || (d.class != qosBackground && d.class != qosBatch) {
		return false
	}
	if !isCompletionPath(r.URL.Path) || classRoutedFrom(r.Context()) != "" {
		return false
	}
	// The body is replayed on the source after a target failure, so it must
	// be the whole request: a JSON completion body that extractModelNameAndBody
	// read. A request whose body could not be buffered stays where it is.
	return len(body) > 0
}

// classTargetStayReason is why target cannot take the request now, or "".
// It never cold-starts the target: on a shared GPU that could preempt its
// leader, and a background request must not create demand on a parked lane.
func (p *Proxy) classTargetStayReason(ctx context.Context, src *aiv1alpha2.Model, target, path string) (string, *aiv1alpha2.Model) {
	return p.detourStayReason(ctx, src, target, path, func(tm *aiv1alpha2.Model) bool {
		return p.classTargetHasSeat(ctx, tm)
	})
}

// detourStayReason is the check class routing and overflow routing
// (overflow_route.go) share: why target cannot take a request for src now,
// or "". hasSeat is the caller's seat rule for the target.
func (p *Proxy) detourStayReason(ctx context.Context, src *aiv1alpha2.Model, target, path string, hasSeat func(*aiv1alpha2.Model) bool) (string, *aiv1alpha2.Model) {
	tm, err := p.getModel(ctx, target)
	if err != nil || tm == nil {
		return classStayMissing, nil
	}
	if tm.Status.Phase != aiv1alpha2.ModelPhaseReady {
		return classStayNotReady, tm
	}
	if !modelServesPath(tm, path) {
		return classStayPath, tm
	}
	// Anything that fits the source fits the target; a target with a smaller
	// (or undeclared) window could refuse a prompt the source would serve,
	// and the proxy does not count tokens to tell.
	srcWindow := modelmeta.ResolveTokenLimits(&src.Spec).ContextWindow
	tgtWindow := modelmeta.ResolveTokenLimits(&tm.Spec).ContextWindow
	if srcWindow > 0 && tgtWindow < srcWindow {
		return classStayWindow, tm
	}
	if !hasSeat(tm) {
		return classStayNoSeat, tm
	}
	if p.laneConfig.LaneBreakerThreshold > 0 {
		if open, _, _ := p.prepareLane(target, tm.Annotations); open {
			return classStayBreakerOpen, tm
		}
	} else {
		p.prepareLane(target, tm.Annotations)
	}
	return "", tm
}

// classTargetHasSeat reports whether the target has a seat for one more
// background request: this replica's in-flight requests on the target are
// below its seats (spec.config.maxNumSeqs), less the interactive reserve when
// the target enforces classes itself. A target that declares no seat count
// is taken to have one. The check and the forward are not atomic: two
// requests arriving together can both see the last seat, and the second then
// waits in the target engine's queue.
func (p *Proxy) classTargetHasSeat(ctx context.Context, tm *aiv1alpha2.Model) bool {
	policy := qosLanePolicyFor(tm)
	seats := tm.Spec.ConfigInt("maxNumSeqs", 0)
	if policy.gated() {
		seats = policy.backgroundSeats()
	}
	if seats <= 0 {
		return tm.Spec.ConfigInt("maxNumSeqs", 0) <= 0
	}
	return p.laneLoad(tm.Name) < int64(seats)
}

// routeByClass serves a background or batch request for m on m's
// flexinfer.ai/background-to lane when that lane can take it. It reports
// whether the request was answered; false leaves it for the source lane's
// normal path with r.Body restored.
func (p *Proxy) routeByClass(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, body []byte, start time.Time) bool {
	ctx := r.Context()
	d := qosDecisionFrom(ctx)
	if !classRouteEligible(r, d, body) {
		return false
	}
	target := p.backgroundToTarget(ctx, m)
	if target == "" {
		return false
	}
	class := string(d.class)
	reason, _ := p.classTargetStayReason(ctx, m, target, r.URL.Path)
	if reason != "" {
		classRouteTotal.WithLabelValues(class, m.Name, target, classRouteStayed, reason).Inc()
		w.Header().Set(headerClassRoute, m.Name+";stayed="+reason)
		slog.Debug("class route: staying on source", "model", m.Name, "target", target, "class", class, "reason", reason)
		return false
	}

	slog.Info("class route",
		append([]any{
			"event", "class_route",
			"model", m.Name,
			"target", target,
			"class", class,
			"path", r.URL.Path,
		}, callerIdentityFrom(r).logAttrs()...)...)

	cw := p.serveDetour(w, r, m.Name, target, headerClassRoute, body, start)

	if !cw.captured() {
		classRouteTotal.WithLabelValues(class, m.Name, target, classRouteRerouted, "none").Inc()
		return true
	}
	if ctx.Err() != nil {
		// The caller left; there is nobody to retry for.
		_ = cw.flushCaptured()
		classRouteTotal.WithLabelValues(class, m.Name, target, classRouteFallback, "client_gone").Inc()
		return true
	}
	status := strconv.Itoa(cw.status)
	slog.Warn("class route: target failed before the first byte; serving on the source",
		append([]any{
			"event", "class_route_fallback",
			"model", m.Name,
			"target", target,
			"class", class,
			"status", cw.status,
		}, callerIdentityFrom(r).logAttrs()...)...)
	classRouteTotal.WithLabelValues(class, m.Name, target, classRouteFallback, status).Inc()
	w.Header().Set(headerClassRoute, m.Name+"->"+target+";fallback="+status)
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return false
}

// serveDetour serves r once on target instead of source and returns the
// writer that holds back a failure source can still answer (classRouteHold).
// The request is marked as moved, so nothing routes it again, and header
// carries "<source>-><target>" on the target's response.
func (p *Proxy) serveDetour(w http.ResponseWriter, r *http.Request, source, target, header string, body []byte, start time.Time) *swapCaptureWriter {
	ctx := r.Context()
	tctx := withClassRouted(ctx, source)
	if d := qosDecisionFrom(ctx); d != nil {
		// The target's seat gate and metrics see the request under the target.
		td := *d
		td.lane = target
		tctx = withQoSDecision(tctx, &td)
	}
	tr := r.Clone(tctx)
	tr.Body = io.NopCloser(bytes.NewReader(body))
	tr.ContentLength = int64(len(body))

	cw := newSwapCaptureWriter(w)
	cw.hold = classRouteHold
	cw.Header().Set(header, source+"->"+target+waitedSuffix(ctx))
	p.trackAndServe(cw, tr, target, start)
	return cw
}

// classRouteHold holds back a target answer the source can still serve
// instead: any 5xx and 429.
func classRouteHold(status int) bool {
	return status >= http.StatusInternalServerError || status == http.StatusTooManyRequests
}
