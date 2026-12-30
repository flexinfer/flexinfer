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
)

// Overflow for a lane that is named directly.
//
// standby.go spreads a service label over its members by free seats. Most
// callers name a lane instead, and a named lane is served on that lane
// however full it is: the extra request waits in the engine's queue while a
// copy of the same weights on another card may sit idle. A Model annotated
// with
//
//	flexinfer.ai/overflow-to: <lane>[,<lane>...]
//
// hands a request to the first listed lane that can take it, but only while
// the Model itself is at its seats (laneSeats; for a background or batch
// request on a lane that enforces QoS classes, the seats that class may use).
// A Model that declares no seats is never full and never overflows. A Model
// whose lane breaker is open is treated as full whatever its seats: it would
// refuse the request, and a target may not.
//
// A target can take the request under the rules of class routing
// (class_route.go): it is Ready, its breaker is closed, it serves the path,
// its context window is at least the Model's own, and it has a free seat. A
// target that fails before the first response byte (any 5xx or 429) does not
// fail the request: the answer is held back and the Model serves it. A
// request is moved at most once.
//
// When the Model is full and no target can take the request, it is served on
// the Model as before. If a listed target is parked, an interactive request
// also stamps demand on it, one target at a time and throttled as a standby
// copy's is (standby.go). The controller's shared-GPU election decides
// whether that target runs, so a target whose gpu.priority is below its
// card's Ready leader never takes the card from it. Background and batch
// requests, and the proxy-internal background workload, never wake a target.
//
// A Model that also carries flexinfer.ai/overflow-warm-stay keeps a chat
// completion whose earlier turns it was sent lately, whatever its targets
// could do (warm_prefix.go).
//
// Every request class overflows. The proxy-internal background workload
// (jobs and prewarm), LoRA adapters and requests whose body the proxy did
// not buffer (anything but JSON) are never moved. Seats are counted in this
// proxy replica, and the check and the forward are not atomic.
//
// A Model that also sets flexinfer.ai/overflow-wait has the proxy hold a
// request that finds the Model and its targets full, and serve it on
// whichever has a free seat first (overflow_wait.go).
const annotationOverflowTo = "flexinfer.ai/overflow-to"

// headerOverflowRoute tells the caller how overflow routing treated a
// request that found its lane full:
//
//	<source>-><target>                     served on the target
//	<source>-><target>;fallback=<status>   the target failed before the first byte; the source served it
//	<source>;stayed=<reason>               no target could take it (reason is the first target's); the source served it
//	<source>;stayed=warm_prefix            the source has read enough of the conversation to keep it; no target was tried
//
// A request the proxy held for a free seat (overflow_wait.go) adds
// ";waited=<ms>" at the end of any of these. A held request the source
// served keeps stayed=<reason>, whether the source freed or the wait ran out.
const headerOverflowRoute = "X-FlexInfer-Overflow-Route"

// Outcomes of flexinfer_proxy_overflow_route_total.
const (
	overflowRouteRerouted = "rerouted"
	overflowRouteSkipped  = "skipped"
	overflowRouteFallback = "fallback"
	overflowRouteHeld     = "held"
)

// overflowTargets parses m's flexinfer.ai/overflow-to into lane names, in
// order, without m itself or repeats.
func (p *Proxy) overflowTargets(ctx context.Context, m *aiv1alpha2.Model) []string {
	var targets []string
	seen := map[string]bool{m.Name: true}
	for _, t := range strings.Split(m.Annotations[annotationOverflowTo], ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if p.resolver != nil {
			t = p.resolver.ResolveModelAlias(ctx, t)
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		targets = append(targets, t)
	}
	return targets
}

// classSeats is how many of m's seats a request of d's class may use: all of
// them, or, for a background or batch request on a lane that enforces
// classes, those left after the interactive reserve. Zero is undeclared.
func classSeats(m *aiv1alpha2.Model, d *qosDecision) int {
	if d != nil && (d.class == qosBackground || d.class == qosBatch) {
		if policy := qosLanePolicyFor(m); policy.gated() {
			return policy.backgroundSeats()
		}
	}
	return laneSeats(m)
}

// laneHasSeat reports whether m has a seat for one more request of d's
// class: this replica's load on m (laneLoad) is below the seats the class may
// use (classSeats). A lane that declares no seats always has one.
func (p *Proxy) laneHasSeat(m *aiv1alpha2.Model, d *qosDecision) bool {
	seats := classSeats(m, d)
	return seats <= 0 || p.laneLoad(m.Name) < int64(seats)
}

// routeOverflow serves a request for m on one of m's
// flexinfer.ai/overflow-to lanes when m is at its seats and that lane can
// take it. It reports whether the request was answered; false leaves it for
// m's normal path with r.Body restored.
func (p *Proxy) routeOverflow(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, body []byte, start time.Time) bool {
	if m.Annotations[annotationOverflowTo] == "" {
		return false
	}
	ctx := r.Context()
	// The body is replayed on m after a target failure, so it must be the
	// whole request. A request class routing already moved, or brought back
	// from a failed target, is not moved again.
	if len(body) == 0 || classRoutedFrom(ctx) != "" ||
		strings.Contains(w.Header().Get(headerClassRoute), ";fallback=") {
		return false
	}
	d := qosDecisionFrom(ctx)
	// A lane whose breaker is open serves nothing, so its free seats are no
	// reason to stay: the request goes to a target that can take it. With
	// none, m's normal path refuses it as before.
	unresponsive := p.laneBreakerOpen(m)
	if !unresponsive && p.laneHasSeat(m, d) {
		return false
	}
	// A lane that has already read most of this conversation keeps it
	// (flexinfer.ai/overflow-warm-stay, warm_prefix.go).
	if !unresponsive && p.staysForWarmPrefix(w, r, m, body) {
		return false
	}
	targets := p.overflowTargets(ctx, m)
	if len(targets) == 0 {
		return false
	}

	hasSeat := func(tm *aiv1alpha2.Model) bool { return p.laneHasSeat(tm, d) }
	var parked []string
	stayed := ""
	for _, target := range targets {
		reason, tm := p.detourStayReason(ctx, m, target, r.URL.Path, hasSeat)
		if reason == "" {
			return p.serveOverflow(w, r, m.Name, target, body, start)
		}
		overflowRouteTotal.WithLabelValues(m.Name, target, overflowRouteSkipped, reason).Inc()
		if stayed == "" {
			stayed = reason
		}
		if reason == classStayNotReady && tm != nil {
			parked = append(parked, target)
		}
	}
	w.Header().Set(headerOverflowRoute, m.Name+";stayed="+stayed)
	slog.Debug("overflow route: staying on source", "model", m.Name, "targets", targets, "reason", stayed)
	if len(parked) > 0 && (d == nil || d.class == qosInteractive) {
		p.wakeStandby(ctx, m.Name, parked)
	}
	return p.waitForOverflowSeat(w, r, m, targets, body, start)
}

// serveOverflow serves r on target and reports whether the caller has its
// answer; false means the target failed before the first byte and source
// serves the request.
func (p *Proxy) serveOverflow(w http.ResponseWriter, r *http.Request, source, target string, body []byte, start time.Time) bool {
	ctx := r.Context()
	slog.Info("overflow route",
		append([]any{
			"event", "overflow_route",
			"model", source,
			"target", target,
			"class", qosClassLabel(ctx),
			"path", r.URL.Path,
		}, callerIdentityFrom(r).logAttrs()...)...)

	cw := p.serveDetour(w, r, source, target, headerOverflowRoute, body, start)
	if !cw.captured() {
		overflowRouteTotal.WithLabelValues(source, target, overflowRouteRerouted, "none").Inc()
		return true
	}
	if ctx.Err() != nil {
		// The caller left; there is nobody to retry for.
		_ = cw.flushCaptured()
		overflowRouteTotal.WithLabelValues(source, target, overflowRouteFallback, "client_gone").Inc()
		return true
	}
	status := strconv.Itoa(cw.status)
	slog.Warn("overflow route: target failed before the first byte; serving on the source",
		append([]any{
			"event", "overflow_route_fallback",
			"model", source,
			"target", target,
			"status", cw.status,
		}, callerIdentityFrom(r).logAttrs()...)...)
	overflowRouteTotal.WithLabelValues(source, target, overflowRouteFallback, status).Inc()
	w.Header().Set(headerOverflowRoute, source+"->"+target+";fallback="+status+waitedSuffix(ctx))
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return false
}
