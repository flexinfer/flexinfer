package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

// First free seat for a lane that overflows.
//
// Overflow routing (overflow_route.go) decides once, on arrival. When the
// lane and its targets are all full the request is forwarded to the lane and
// waits in that engine's queue, where nothing can move it to a target that
// frees first. A Model annotated flexinfer.ai/overflow-wait: "<duration>"
// has the proxy hold such a request instead, before anything is written to
// the caller, and serve it on whichever of those lanes has a free seat first.
//
// Who gets a freed seat. All held requests of the proxy sit in one list in
// arrival order, and a free seat goes to the oldest one that can use it: the
// lane is among its lanes, and the lane is below the seats its class may use.
// Requests of one source and one class therefore leave in arrival order. A
// seat only an interactive request may use (the QoS reserve) does not wait
// for a background request that is ahead.
//
// No overtaking. Whoever reads a lane's load for a routing decision
// (laneLoad) first hands every free seat to the held requests, under the lock
// that guards the list. An arrival thus sees a free seat only when no held
// request can use it.
//
// No double booking. A released request holds a claim on its seat, counted as
// load, from the moment it leaves the list until incrementConnections has
// counted it in flight. The claim belongs to that request (it travels in the
// request's context), so another request's arrival on the lane cannot use it
// up, and it is dropped when the request ends without being forwarded. The
// least-loaded ledger (reservations.go) is not reused because it matches
// placeholders by lane name only, expires them, and can be switched off.
//
// A dead lane gets nobody. A request released to a lane is served there only
// if that lane is still Ready with its breaker closed, its own lane included;
// otherwise it gives the seat back and waits for its other lanes, to the end
// of the same wait.
//
// Requests that never ask for a seat are outside this: a caller that names
// the target lane is forwarded to it at once, as before. Everything is
// counted in this proxy replica.

const (
	// overflowWaitMaxHeld is how many requests one source lane may hold.
	overflowWaitMaxHeld = 64
	// overflowWaitRecheck is the safety net behind the wake-up in
	// decrementConnections: how often a held request looks for a free seat
	// by itself.
	overflowWaitRecheck = time.Second
)

// How a hold ended: the outcome label of
// flexinfer_proxy_overflow_wait_duration_seconds.
const (
	overflowWaitSource     = "source"
	overflowWaitTarget     = "target"
	overflowWaitTimeout    = "timeout"
	overflowWaitClientGone = "client_gone"
	// overflowWaitQueueFull is a request that was not held because its lane
	// already held overflowWaitMaxHeld; only the counter reports it.
	overflowWaitQueueFull = "queue_full"
)

// overflowWaitFor parses m's flexinfer.ai/overflow-wait. Zero is off.
func overflowWaitFor(m *aiv1alpha2.Model) time.Duration {
	raw := strings.TrimSpace(m.Annotations[constants.AnnotationOverflowWait])
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		slog.Debug("ignoring unparsable overflow-wait annotation", "model", m.Name, "value", raw)
		return 0
	}
	return max(d, 0)
}

// seatLane is a lane a held request may be served on, with the seats its
// class may use there. seats <= 0 means the lane never counts as full.
type seatLane struct {
	name  string
	seats int
}

// seatWaiter is one held request. Its fields are guarded by seatHolds.mu.
type seatWaiter struct {
	source  string
	lanes   []seatLane // in order of preference
	seq     uint64
	granted chan string // buffered; receives the lane once released
}

// seatHolds is the list of held requests and the claims of released ones.
type seatHolds struct {
	// active is the number of held requests plus outstanding claims. While it
	// is zero, laneLoad and wake touch nothing else.
	active atomic.Int64
	// inFlight reads a lane's in-flight count.
	inFlight func(string) int64
	// maxHeld overrides overflowWaitMaxHeld when positive.
	maxHeld int

	mu      sync.Mutex
	seq     uint64
	waiters []*seatWaiter // ordered by seq
	held    map[string]int
	claims  map[string]int
}

// overflowHolds returns the proxy's holds, built on first use because tests
// build Proxy literals.
func (p *Proxy) overflowHolds() *seatHolds {
	p.seatHoldsOnce.Do(func() {
		p.seatHolds = &seatHolds{
			inFlight: p.GetActiveConnections,
			held:     map[string]int{},
			claims:   map[string]int{},
		}
	})
	return p.seatHolds
}

// laneLoad is the load of a lane as a routing decision must see it: its
// in-flight requests plus the seats claimed by released requests, after held
// requests have taken the seats they can use.
func (p *Proxy) laneLoad(name string) int64 {
	h := p.overflowHolds()
	if h.active.Load() == 0 {
		return p.GetActiveConnections(name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grantLocked()
	return h.loadLocked(name)
}

func (h *seatHolds) loadLocked(name string) int64 {
	return h.inFlight(name) + int64(h.claims[name])
}

// grantLocked gives each free seat to the oldest held request that can use
// it.
func (h *seatHolds) grantLocked() {
	kept := h.waiters[:0]
	for _, w := range h.waiters {
		lane := h.freeLaneLocked(w)
		if lane == "" {
			kept = append(kept, w)
			continue
		}
		h.claims[lane]++ // active: the held request becomes a claim
		h.countHeldLocked(w.source, -1)
		w.granted <- lane
	}
	clear(h.waiters[len(kept):])
	h.waiters = kept
}

func (h *seatHolds) freeLaneLocked(w *seatWaiter) string {
	for _, l := range w.lanes {
		if l.seats <= 0 || h.loadLocked(l.name) < int64(l.seats) {
			return l.name
		}
	}
	return ""
}

func (h *seatHolds) countHeldLocked(source string, delta int) {
	h.held[source] += delta
	overflowWaitDepth.WithLabelValues(source).Set(float64(h.held[source]))
	if h.held[source] == 0 {
		delete(h.held, source)
	}
}

// insertLocked puts w at its place in arrival order.
func (h *seatHolds) insertLocked(w *seatWaiter) {
	i := len(h.waiters)
	for i > 0 && h.waiters[i-1].seq > w.seq {
		i--
	}
	h.waiters = append(h.waiters, nil)
	copy(h.waiters[i+1:], h.waiters[i:])
	h.waiters[i] = w
	h.countHeldLocked(w.source, 1)
}

// join holds a request for source until one of lanes has a seat. ok is false
// when source already holds as many requests as it may.
func (h *seatHolds) join(source string, lanes []seatLane) (w *seatWaiter, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	limit := h.maxHeld
	if limit <= 0 {
		limit = overflowWaitMaxHeld
	}
	if h.held[source] >= limit {
		return nil, false
	}
	h.seq++
	w = &seatWaiter{source: source, lanes: lanes, seq: h.seq, granted: make(chan string, 1)}
	// Before the seats are read: a request that ends from here on sees
	// active > 0 and wakes the list, one that ended earlier is already
	// missing from the count grantLocked reads.
	h.active.Add(1)
	h.insertLocked(w)
	h.grantLocked()
	return w, true
}

// wake hands out seats after a lane's in-flight count dropped.
func (h *seatHolds) wake() {
	if h.active.Load() == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grantLocked()
}

// leave takes w off the list. It returns the lane w was released to when
// that happened first; the caller then owns the claim on it.
func (h *seatHolds) leave(w *seatWaiter) (lane string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case lane = <-w.granted:
		return lane
	default:
	}
	for i, o := range h.waiters {
		if o == w {
			h.waiters = append(h.waiters[:i], h.waiters[i+1:]...)
			h.countHeldLocked(w.source, -1)
			h.active.Add(-1)
			break
		}
	}
	return ""
}

// rejoin gives up w's claim on lane, which turned out unable to serve it, and
// holds w for its other lanes at its old place.
func (h *seatHolds) rejoin(w *seatWaiter, lane string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropClaimLocked(lane)
	h.active.Add(1)
	var lanes []seatLane
	for _, l := range w.lanes {
		if l.name != lane {
			lanes = append(lanes, l)
		}
	}
	w.lanes = lanes
	h.insertLocked(w)
	h.grantLocked()
}

// hasOtherLane reports whether w may be served on a lane besides lane.
func (h *seatHolds) hasOtherLane(w *seatWaiter, lane string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range w.lanes {
		if l.name != lane {
			return true
		}
	}
	return false
}

func (h *seatHolds) dropClaimLocked(lane string) {
	if h.claims[lane]--; h.claims[lane] <= 0 {
		delete(h.claims, lane)
	}
	h.active.Add(-1)
}

// wait blocks until w is released to a lane, until passes or ctx ends. A
// release that raced either of the last two wins, except that a caller who
// has gone gives the seat back. The outcome is empty for a release.
//
// until is a time, not a timer's channel: a request that is released at its
// deadline to a lane that then cannot serve it waits again (rejoin), and a
// timer that already fired would leave that second wait without an end.
func (h *seatHolds) wait(ctx context.Context, w *seatWaiter, until time.Time) (lane, outcome string) {
	recheck := time.NewTicker(overflowWaitRecheck)
	defer recheck.Stop()
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	deadline := timer.C
	for {
		select {
		case lane = <-w.granted:
			return lane, ""
		case <-recheck.C:
			h.wake()
		case <-deadline:
			if lane = h.leave(w); lane != "" {
				return lane, ""
			}
			return "", overflowWaitTimeout
		case <-ctx.Done():
			if lane = h.leave(w); lane != "" {
				h.claim(lane).release()
			}
			return "", overflowWaitClientGone
		}
	}
}

// seatClaim is a released request's hold on its seat. A nil claim is inert.
type seatClaim struct {
	holds  *seatHolds
	lane   string
	waited time.Duration
	once   sync.Once
}

func (h *seatHolds) claim(lane string) *seatClaim {
	return &seatClaim{holds: h, lane: lane}
}

// release drops the claim, once: the request is counted in flight, or will
// not be. Seats that freed while both counted are handed out now.
func (c *seatClaim) release() {
	if c == nil || c.lane == "" {
		return
	}
	c.once.Do(func() {
		c.holds.mu.Lock()
		defer c.holds.mu.Unlock()
		c.holds.dropClaimLocked(c.lane)
		c.holds.grantLocked()
	})
}

type seatClaimCtxKey struct{}

func seatClaimFrom(ctx context.Context) *seatClaim {
	c, _ := ctx.Value(seatClaimCtxKey{}).(*seatClaim)
	return c
}

// waitedSuffix is the ";waited=<ms>" of headerOverflowRoute, empty for a
// request that was not held.
func waitedSuffix(ctx context.Context) string {
	if c := seatClaimFrom(ctx); c != nil {
		return ";waited=" + strconv.FormatInt(c.waited.Milliseconds(), 10)
	}
	return ""
}

// overflowWaitLanes is the lane set of a hold for m: m itself, then every
// target that lacks nothing but a free seat.
func (p *Proxy) overflowWaitLanes(ctx context.Context, m *aiv1alpha2.Model, targets []string, path string, d *qosDecision) []seatLane {
	lanes := []seatLane{{name: m.Name, seats: classSeats(m, d)}}
	for _, target := range targets {
		if reason, tm := p.detourStayReason(ctx, m, target, path, anySeat); reason == "" {
			lanes = append(lanes, seatLane{name: target, seats: classSeats(tm, d)})
		}
	}
	return lanes
}

// Why a held request released to its own lane is not served there
// (sourceStayReason): the reason label of an overflowRouteSkipped whose target
// is the source.
const (
	overflowSourceNotReady    = "source_not_ready"
	overflowSourceBreakerOpen = "source_breaker_open"
)

// sourceStayReason is why m cannot serve a request now, or "": the check
// detourStayReason makes of a target, for the lane the request came for. m
// is read again because the caller's copy is as old as the hold.
func (p *Proxy) sourceStayReason(ctx context.Context, m *aiv1alpha2.Model) string {
	sm, err := p.getModel(ctx, m.Name)
	if err != nil || sm == nil || sm.Status.Phase != aiv1alpha2.ModelPhaseReady {
		return overflowSourceNotReady
	}
	if p.laneBreakerOpen(sm) {
		return overflowSourceBreakerOpen
	}
	return ""
}

// laneBreakerOpen reports whether m's breaker is open. Like every check that
// may be followed by a forward, it refreshes the lane's budget (prepareLane).
func (p *Proxy) laneBreakerOpen(m *aiv1alpha2.Model) bool {
	if p.laneConfig.LaneBreakerThreshold <= 0 {
		return false
	}
	open, _, _ := p.prepareLane(m.Name, m.Annotations)
	return open
}

// anySeat is the seat rule of a check that leaves seats out.
func anySeat(*aiv1alpha2.Model) bool { return true }

// waitForOverflowSeat ends routeOverflow for a request that found m full and
// no target able to take it. When m opts in and a target was refused for its
// seats alone, the request is held until m or such a target has a free seat.
// It reports whether the request was answered; false leaves it for m's normal
// path, as routeOverflow does.
func (p *Proxy) waitForOverflowSeat(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, targets []string, body []byte, start time.Time) bool {
	maxWait := overflowWaitFor(m)
	if maxWait <= 0 {
		return false
	}
	lanes := p.overflowWaitLanes(r.Context(), m, targets, r.URL.Path, qosDecisionFrom(r.Context()))
	if len(lanes) == 1 {
		return false
	}
	return p.holdForSeat(w, r, m, lanes, maxWait, body, start)
}

// holdForSeat holds a request for m until one of lanes has a free seat, for
// at most maxWait, and serves it there. m's own lane may be the only one.
// Nothing is written to the caller while it is held. False leaves the request
// for m's normal path: m has a seat for it, the wait ran out, or m already
// holds as many requests as it may.
func (p *Proxy) holdForSeat(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model, lanes []seatLane, maxWait time.Duration, body []byte, start time.Time) bool {
	ctx := r.Context()
	holds := p.overflowHolds()
	waiter, ok := holds.join(m.Name, lanes)
	if !ok {
		overflowRouteTotal.WithLabelValues(m.Name, "", overflowRouteHeld, overflowWaitQueueFull).Inc()
		return false
	}
	heldAt := time.Now()
	until := heldAt.Add(maxWait)

	var lane, outcome string
	for {
		lane, outcome = holds.wait(ctx, waiter, until)
		if lane == "" {
			break
		}
		// Every lane was checked when the hold began; it may have left its
		// card or opened its breaker since. That holds for m too: when m dies
		// its in-flight request ends, and that freed seat must not draw the
		// held requests onto it while another lane can still serve them.
		var reason string
		if lane == m.Name {
			reason = p.sourceStayReason(ctx, m)
		} else {
			reason, _ = p.detourStayReason(ctx, m, lane, r.URL.Path, anySeat)
		}
		if reason == "" {
			break
		}
		if !holds.hasOtherLane(waiter, lane) {
			if lane == m.Name {
				// m is all that is left: its normal path answers, with the
				// error a request that was never held would get.
				break
			}
			// Nothing is left to wait for; m was given up earlier.
			overflowRouteTotal.WithLabelValues(m.Name, lane, overflowRouteSkipped, reason).Inc()
			holds.claim(lane).release()
			lane, outcome = "", overflowWaitTimeout
			break
		}
		overflowRouteTotal.WithLabelValues(m.Name, lane, overflowRouteSkipped, reason).Inc()
		holds.rejoin(waiter, lane)
	}
	switch lane {
	case "":
	case m.Name:
		outcome = overflowWaitSource
	default:
		outcome = overflowWaitTarget
	}

	claim := holds.claim(lane)
	claim.waited = time.Since(heldAt)
	overflowWaitDuration.WithLabelValues(m.Name, outcome).Observe(claim.waited.Seconds())
	slog.Info("overflow wait",
		append([]any{
			"event", "overflow_wait",
			"model", m.Name,
			"lane", lane,
			"outcome", outcome,
			"waited_ms", claim.waited.Milliseconds(),
			"class", qosClassLabel(ctx),
		}, callerIdentityFrom(r).logAttrs()...)...)
	if outcome != overflowWaitTarget {
		// serveOverflow counts what becomes of the others.
		overflowRouteTotal.WithLabelValues(m.Name, "", overflowRouteHeld, outcome).Inc()
	}
	if outcome == overflowWaitClientGone {
		// Nobody is left to answer. A request whose context ended counts as
		// timeout (responseOutcomeAfter); no lane will count this one.
		requestsTotal.WithLabelValues(m.Name, "timeout").Inc()
		return true
	}

	// The claim travels with the request, on m's normal path too, until
	// trackAndServe has counted it. The caller's *Request is updated in place
	// because routeOverflow returns only a bool. A request refused before it
	// is forwarded drops the claim when the server ends its context.
	*r = *r.WithContext(context.WithValue(ctx, seatClaimCtxKey{}, claim))
	context.AfterFunc(ctx, claim.release)

	if outcome == overflowWaitTarget {
		defer claim.release()
		return p.serveOverflow(w, r, m.Name, lane, body, start)
	}
	w.Header().Set(headerOverflowRoute, w.Header().Get(headerOverflowRoute)+waitedSuffix(r.Context()))
	return false
}
