package proxy

import (
	"context"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Standby copies for a service-label group.
//
// A group of Models that share a service label is how one logical model is
// served from several cards. Before this file the proxy only spread requests
// over the members that were already Ready, and it only woke a lane when the
// group had no Ready member at all. A standby is a member that is normally
// parked and is woken by load:
//
//	flexinfer.ai/standby-for: orpheus-tts      (on the parked copy; a comma list is allowed)
//	flexinfer.ai/lane-seats: "1"               (on every member that should count as full)
//
// For a label that has at least one standby the pick is seat-aware:
//
//   - A Ready member has a free seat while its in-flight requests (plus the
//     least-loaded reservations) are below its seats. A member that declares
//     no seats always has one, so a group saturates only when every Ready
//     member declares its seats.
//   - The request goes to a member with a free seat in the highest
//     route-priority tier that has one. A lower tier therefore takes the
//     overflow of a full preferred tier instead of being shadowed by it.
//   - When no Ready member has a free seat the request is served anyway, on
//     the member that is least over its seats, and the proxy stamps demand on
//     one standby that is not Ready. The controller's shared-GPU election
//     decides whether the standby runs: it joins its card only if it fits the
//     VRAM and hardware-queue budget there, and a standby whose gpu.priority
//     is below the card's Ready leader never takes the card from it.
//
// The standby is released by its own serverless idle timeout: once the
// preferred members have free seats again it gets no requests.
//
// Labels without a standby are picked exactly as before. The proxy-internal
// background workload (jobs and prewarm) never wakes a standby. Seats are
// counted in this proxy replica, like the QoS seat gate's.
//
// The annotation is the operator's opt-in to demand on a parked lane, so it
// also applies to a standby with spec.litellm.enabled=false, which a request
// by name would never cold-start.
const (
	annotationStandbyFor = "flexinfer.ai/standby-for"
	annotationLaneSeats  = "flexinfer.ai/lane-seats"

	// standbyIndexTTL bounds how stale the label -> standbys index may be.
	standbyIndexTTL = 5 * time.Second
	// standbyWakeInterval is how often a loading standby's demand stamp is
	// refreshed. It is well inside the election's two-minute demand window,
	// so a group that stays saturated keeps its standby wanted while it loads.
	standbyWakeInterval = 20 * time.Second
	// standbyStartGrace is how long a stamped standby gets to start loading
	// before the next standby is tried.
	standbyStartGrace = 30 * time.Second
	// standbyDemandWindow mirrors the shared-GPU election's demand window
	// (controllers.sharedDemandWindow): a stamp older than this no longer
	// makes the standby wanted.
	standbyDemandWindow = 2 * time.Minute
	// standbyWakeTimeout bounds one demand stamp.
	standbyWakeTimeout = 5 * time.Second

	// Outcomes of flexinfer_proxy_label_group_route_decisions_total for a
	// label with a standby.
	elasticOutcomeSeat      = "seat_free"
	elasticOutcomeSpill     = "seat_spill"
	elasticOutcomeSaturated = "saturated"

	// Outcomes of flexinfer_proxy_standby_wake_total.
	standbyWakeRequested = "requested"
	standbyWakeThrottled = "throttled"
	standbyWakeFailed    = "failed"
	standbyWakeNone      = "none_wakeable"
	standbyWakeSkipped   = "background"
)

// standbySnapshot is the published Model index: label -> standby Models,
// and every Model's declared seats (laneSeats), which lane_saturation.go
// reports for every lane.
type standbySnapshot struct {
	at      time.Time
	byLabel map[string][]string
	seats   map[string]int
}

type noStandbyWakeCtxKey struct{}

// withoutStandbyWake marks a pick that must not create demand on a standby.
func withoutStandbyWake(ctx context.Context) context.Context {
	return context.WithValue(ctx, noStandbyWakeCtxKey{}, true)
}

func standbyWakeAllowed(ctx context.Context) bool {
	off, _ := ctx.Value(noStandbyWakeCtxKey{}).(bool)
	return !off
}

// standbyLabels parses flexinfer.ai/standby-for.
func standbyLabels(m *aiv1alpha2.Model) []string {
	if m == nil {
		return nil
	}
	var labels []string
	for _, l := range strings.Split(m.Annotations[annotationStandbyFor], ",") {
		if l = strings.TrimSpace(l); l != "" {
			labels = append(labels, l)
		}
	}
	return labels
}

// laneSeats is how many requests a lane serves at once at full speed:
// flexinfer.ai/lane-seats, else the engine's own slot count
// (spec.config.maxNumSeqs for vLLM, spec.config.parallel for llama.cpp).
// Zero means undeclared: the lane never counts as full.
func laneSeats(m *aiv1alpha2.Model) int {
	if m == nil {
		return 0
	}
	if raw := strings.TrimSpace(m.Annotations[annotationLaneSeats]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
		slog.Debug("ignoring unparsable lane-seats annotation", "model", m.Name, "value", raw)
	}
	if n := m.Spec.ConfigInt("maxNumSeqs", 0); n > 0 {
		return n
	}
	if n := m.Spec.ConfigInt("parallel", 0); n > 0 {
		return n
	}
	return 0
}

// standbysFor returns the standby Models of label, in stable sorted order.
// The index is rebuilt from the Model list at most every standbyIndexTTL; a
// failed list keeps the previous index.
func (p *Proxy) standbysFor(ctx context.Context, label string) []string {
	if snap := p.modelIndex(ctx); snap != nil {
		return snap.byLabel[label]
	}
	return nil
}

// modelIndex returns the Model index, rebuilding it when it is older than
// standbyIndexTTL. A rebuild also refreshes every lane's seats for the
// saturation metrics.
func (p *Proxy) modelIndex(ctx context.Context) *standbySnapshot {
	if p.client == nil {
		return nil
	}
	snap := p.standbyIndex.Load()
	// One request rebuilds a stale index; the others of the same moment keep
	// the previous one.
	if (snap == nil || time.Since(snap.at) >= standbyIndexTTL) && p.standbyIndexBusy.CompareAndSwap(false, true) {
		if fresh := p.buildStandbyIndex(ctx); fresh != nil {
			p.standbyIndex.Store(fresh)
			p.laneSaturation.syncSeats(fresh.seats, p.GetActiveConnections)
			snap = fresh
		}
		p.standbyIndexBusy.Store(false)
	}
	return snap
}

func (p *Proxy) buildStandbyIndex(ctx context.Context) *standbySnapshot {
	var list aiv1alpha2.ModelList
	if err := p.client.List(ctx, &list, client.InNamespace(p.namespace)); err != nil {
		slog.Debug("standby index: listing Models failed", "error", err)
		return nil
	}
	snap := &standbySnapshot{at: time.Now(), byLabel: map[string][]string{}, seats: make(map[string]int, len(list.Items))}
	for i := range list.Items {
		m := &list.Items[i]
		snap.seats[m.Name] = laneSeats(m)
		for _, label := range standbyLabels(m) {
			snap.byLabel[label] = append(snap.byLabel[label], m.Name)
		}
	}
	for label := range snap.byLabel {
		sort.Strings(snap.byLabel[label])
	}
	return snap
}

// elasticMember is one Ready member of a label that has a standby.
type elasticMember struct {
	name     string
	priority int
	seats    int
	load     int64
}

func (m elasticMember) free() bool {
	return m.seats <= 0 || m.load < int64(m.seats)
}

// excess is how far a full member is over its seats.
func (m elasticMember) excess() int64 {
	return m.load - int64(m.seats)
}

// pickElastic is the seat-aware pick for a label with a standby. ok is false
// when the label has no standby or no member is Ready: the caller then picks
// as it always did, which includes the cold start of an empty group.
func (p *Proxy) pickElastic(ctx context.Context, label string, members []string) (name, outcome string, ok bool) {
	standbys := p.standbysFor(ctx, label)
	if len(standbys) == 0 {
		return "", "", false
	}

	ledger := p.reservations()
	var ready []elasticMember
	for _, n := range members {
		m, err := p.getModel(ctx, n)
		if err != nil || m.Status.Phase != aiv1alpha2.ModelPhaseReady {
			continue
		}
		ready = append(ready, elasticMember{
			name:     n,
			priority: modelRoutePriority(m),
			seats:    laneSeats(m),
			load:     p.GetActiveConnections(n) + int64(ledger.pending(n)),
		})
	}
	if len(ready) == 0 {
		return "", "", false
	}

	top := ready[0].priority
	for _, m := range ready[1:] {
		top = max(top, m.priority)
	}

	// The highest tier with a free seat takes the request.
	bestTier, found := 0, false
	for _, m := range ready {
		if m.free() && (!found || m.priority > bestTier) {
			bestTier, found = m.priority, true
		}
	}
	if found {
		var candidates []string
		for _, m := range ready {
			if m.free() && m.priority == bestTier {
				candidates = append(candidates, m.name)
			}
		}
		outcome = elasticOutcomeSeat
		if bestTier != top {
			outcome = elasticOutcomeSpill
		}
		picked := p.pickLeastLoaded(label, candidates)
		if len(candidates) == 1 {
			// pickLeastLoaded reserves only a choice among several; the seat
			// count of the next pick must see this one too.
			ledger.reserve(picked)
		}
		return picked, outcome, true
	}

	// Every Ready member is full. Serve on the one least over its seats (the
	// preferred tier wins a tie) and ask for a standby.
	least := ready[0]
	for _, m := range ready[1:] {
		if m.excess() < least.excess() || (m.excess() == least.excess() && m.priority > least.priority) {
			least = m
		}
	}
	var candidates []string
	for _, m := range ready {
		if m.excess() == least.excess() && m.priority == least.priority {
			candidates = append(candidates, m.name)
		}
	}
	picked := p.pickRoundRobin(label, candidates)
	ledger.reserve(picked)
	p.wakeStandby(ctx, label, standbys)
	return picked, elasticOutcomeSaturated, true
}

// wakeStandby stamps demand on one standby of label that is not Ready, off
// the request path. It wakes one standby at a time; see standbyWakeTarget.
func (p *Proxy) wakeStandby(ctx context.Context, label string, standbys []string) {
	if !standbyWakeAllowed(ctx) {
		standbyWakeTotal.WithLabelValues(label, "", standbyWakeSkipped).Inc()
		return
	}
	now := time.Now()
	target, hold := p.standbyWakeTarget(ctx, standbys, now)
	if target == "" {
		standbyWakeTotal.WithLabelValues(label, "", standbyWakeNone).Inc()
		return
	}
	if hold {
		standbyWakeTotal.WithLabelValues(label, target, standbyWakeThrottled).Inc()
		return
	}

	last := p.standbyWakeStamp(target)
	prev, stamp := last.Load(), now.UnixNano()
	if !last.CompareAndSwap(prev, stamp) {
		// Another request of the same burst took this stamp.
		standbyWakeTotal.WithLabelValues(label, target, standbyWakeThrottled).Inc()
		return
	}

	wake := p.standbyWake
	if wake == nil {
		if p.activator == nil {
			return
		}
		wake = p.activator.TriggerScaleUp
	}
	slog.Info("no free seat: waking standby", "label", label, "standby", target)
	go func() {
		wakeCtx, cancel := context.WithTimeout(context.Background(), standbyWakeTimeout)
		defer cancel()
		if err := wake(wakeCtx, target); err != nil {
			slog.Warn("standby wake failed", "label", label, "standby", target, "error", err)
			standbyWakeTotal.WithLabelValues(label, target, standbyWakeFailed).Inc()
			// Let the next saturated request try again at once.
			last.CompareAndSwap(stamp, 0)
			return
		}
		standbyWakeTotal.WithLabelValues(label, target, standbyWakeRequested).Inc()
	}()
}

func (p *Proxy) standbyWakeStamp(name string) *atomic.Int64 {
	last, _ := p.standbyWakes.LoadOrStore(name, new(atomic.Int64))
	return last
}

// standbyWakeTarget picks the standby to stamp, in route-priority and then
// name order, skipping any that is Ready or cannot load (Failed, or its cache
// is not staged). hold means the target already carries a fresh stamp and
// nothing is to be written now.
//
//   - A standby that is loading is the target until it is Ready, so only one
//     loads at a time. Its stamp is refreshed every standbyWakeInterval to
//     keep it wanted while the group stays saturated.
//   - A standby that was never stamped, or whose stamp is older than the
//     election's demand window, is stamped.
//   - A standby stamped within standbyStartGrace is waited for: the
//     controller has not had time to start it.
//   - A standby stamped longer ago than that which is still not loading was
//     refused by its card's election (no room, or a higher-priority lane
//     holds it). Its demand is still fresh, so the next standby is tried.
func (p *Proxy) standbyWakeTarget(ctx context.Context, standbys []string, now time.Time) (target string, hold bool) {
	type candidate struct {
		name     string
		priority int
		loading  bool
	}
	var candidates []candidate
	for _, n := range standbys {
		m, err := p.getModel(ctx, n)
		if err != nil {
			continue
		}
		switch {
		case m.Status.Phase == aiv1alpha2.ModelPhaseReady,
			m.Status.Phase == aiv1alpha2.ModelPhaseFailed,
			m.Status.Cache != nil && !m.Status.Cache.Ready:
			continue
		}
		candidates = append(candidates, candidate{
			name:     n,
			priority: modelRoutePriority(m),
			loading:  m.Status.Phase == aiv1alpha2.ModelPhasePending || m.Status.Phase == aiv1alpha2.ModelPhaseLoading,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].priority != candidates[j].priority {
			return candidates[i].priority > candidates[j].priority
		}
		return candidates[i].name < candidates[j].name
	})
	for _, c := range candidates {
		if c.loading {
			return c.name, p.standbyStampAge(c.name, now) < standbyWakeInterval
		}
	}
	for _, c := range candidates {
		age := p.standbyStampAge(c.name, now)
		switch {
		case age >= standbyDemandWindow:
			return c.name, false
		case age < standbyStartGrace:
			return c.name, true
		}
	}
	return "", false
}

// standbyStampAge is how long ago name was last stamped; a standby that was
// never stamped reads as older than the demand window.
func (p *Proxy) standbyStampAge(name string, now time.Time) time.Duration {
	last, ok := p.standbyWakes.Load(name)
	if !ok || last.Load() == 0 {
		return standbyDemandWindow
	}
	return now.Sub(time.Unix(0, last.Load()))
}
