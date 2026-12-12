package proxy

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// Lane saturation telemetry.
//
// Standby copies (standby.go) and overflow routing (overflow_route.go) act
// when a lane is at its seats (laneSeats). Choosing the lanes to annotate
// needs to know how often each lane is full, and the sampled
// flexinfer_proxy_active_connections gauge misses short bursts. This file
// measures it for every lane, annotated or not, and changes no routing
// decision:
//
//   - flexinfer_proxy_lane_seats{model} is each Model's laneSeats (0 when
//     undeclared), from the Model index standby.go rebuilds at most every
//     standbyIndexTTL from the informer-backed client.
//   - flexinfer_proxy_lane_arrivals_total{model,class,seat} counts requests
//     that arrive at a Ready lane, by whether the lane had a free seat:
//     free, full (in-flight at or over its seats) or undeclared. It is
//     counted once, on the lane the request named, before class routing or
//     overflow routing moves it; the lane that then serves it does not count
//     it again. The proxy-internal background workload (jobs and prewarm) is
//     not counted.
//   - flexinfer_proxy_lane_full_seconds_total{model} is the time the lane
//     spent with its in-flight requests at or over its seats, and
//     flexinfer_proxy_lane_full_episodes_total{model} how many times it
//     became full. Both follow the requests the lane actually serves, moved
//     ones included, because those are the requests that hold its seats.
//
// The full time is kept without a goroutine: each change of a lane's
// in-flight count opens or closes an episode under the lane's own lock, and
// a scrape adds the open episode's elapsed time. Seats and in-flight requests
// are counted in this proxy replica, as the QoS seat gate and overflow
// routing count them. In-flight counts the requests being forwarded, not the
// least-loaded reservations of requests about to be.

// Values of the seat label of flexinfer_proxy_lane_arrivals_total.
const (
	laneSeatFree       = "free"
	laneSeatFull       = "full"
	laneSeatUndeclared = "undeclared"
)

var (
	laneArrivalsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_lane_arrivals_total",
			Help: "Requests that arrived at a Ready lane, by caller class and whether the lane had a free seat (free, full, undeclared). Counted once on the lane the request named, before class or overflow routing.",
		},
		[]string{"model", "class", "seat"},
	)

	laneSeatsDesc = prometheus.NewDesc(
		"flexinfer_proxy_lane_seats",
		"Requests a lane serves at once (flexinfer.ai/lane-seats, else spec.config.maxNumSeqs, else spec.config.parallel); 0 is undeclared.",
		[]string{"model"}, nil,
	)
	laneFullSecondsDesc = prometheus.NewDesc(
		"flexinfer_proxy_lane_full_seconds_total",
		"Seconds the lane's in-flight requests in this proxy replica were at or over its seats.",
		[]string{"model"}, nil,
	)
	laneFullEpisodesDesc = prometheus.NewDesc(
		"flexinfer_proxy_lane_full_episodes_total",
		"Times the lane's in-flight requests in this proxy replica reached its seats.",
		[]string{"model"}, nil,
	)

	// scrapedLaneSaturation is the tracker the registered collector reads:
	// the proxy New built last (there is one per process).
	scrapedLaneSaturation atomic.Pointer[laneSaturation]
)

// laneSaturation is the per-lane seat state of one proxy. Its zero value is
// ready to use.
type laneSaturation struct {
	lanes TypedSyncMap[string, *laneSeatState]
	// now is the clock; nil is time.Now. Tests set it before any use.
	now func() time.Time
}

// laneSeatState is one lane's seats and full time.
type laneSeatState struct {
	mu    sync.Mutex
	seats int
	// listed is false once the lane is missing from the Model index: its
	// seats gauge is no longer reported.
	listed bool
	// declared is set once the lane has declared seats; from then on its
	// full-time counters are reported.
	declared    bool
	fullSince   time.Time // zero while the lane has a free seat
	fullSeconds float64   // closed episodes
	episodes    uint64
}

func (s *laneSaturation) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// settle opens or closes the lane's full episode for inFlight. The caller
// holds st.mu.
func (st *laneSeatState) settle(inFlight int64, now time.Time) {
	full := st.seats > 0 && inFlight >= int64(st.seats)
	switch {
	case full && st.fullSince.IsZero():
		st.fullSince = now
		st.episodes++
	case !full && !st.fullSince.IsZero():
		st.fullSeconds += now.Sub(st.fullSince).Seconds()
		st.fullSince = time.Time{}
	}
}

// observe re-evaluates name after its in-flight count changed. The count is
// read under the lane's lock, so the last of several concurrent changes
// leaves the state that matches the final count. A name without seats state
// (a LoRA adapter, or a lane not yet indexed) costs one map lookup.
func (s *laneSaturation) observe(name string, count *int64) {
	st, ok := s.lanes.Load(name)
	if !ok {
		return
	}
	st.mu.Lock()
	st.settle(atomic.LoadInt64(count), s.clock())
	st.mu.Unlock()
}

// setSeats records name's seats and re-evaluates it against its in-flight
// count.
func (s *laneSaturation) setSeats(name string, seats int, inFlight func(string) int64) {
	st, _ := s.lanes.LoadOrStore(name, &laneSeatState{})
	st.mu.Lock()
	st.seats, st.listed = seats, true
	st.declared = st.declared || seats > 0
	st.settle(inFlight(name), s.clock())
	st.mu.Unlock()
}

// syncSeats records the seats of every indexed Model. A lane missing from
// the index (its Model was deleted) stops being full and drops out of the
// seats gauge; its counters stay, as counters must.
func (s *laneSaturation) syncSeats(seats map[string]int, inFlight func(string) int64) {
	for name, n := range seats {
		s.setSeats(name, n, inFlight)
	}
	s.lanes.Range(func(name string, st *laneSeatState) bool {
		if _, ok := seats[name]; ok {
			return true
		}
		st.mu.Lock()
		st.seats, st.listed = 0, false
		st.settle(0, s.clock())
		st.mu.Unlock()
		return true
	})
}

// laneSaturationSample is one lane's state at a moment.
type laneSaturationSample struct {
	seats       int
	listed      bool
	declared    bool
	fullSeconds float64
	episodes    uint64
}

// sample reads name's state, counting an open episode up to now.
func (s *laneSaturation) sample(name string) (laneSaturationSample, bool) {
	st, ok := s.lanes.Load(name)
	if !ok {
		return laneSaturationSample{}, false
	}
	return st.sample(s.clock()), true
}

func (st *laneSeatState) sample(now time.Time) laneSaturationSample {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := laneSaturationSample{
		seats:       st.seats,
		listed:      st.listed,
		declared:    st.declared,
		fullSeconds: st.fullSeconds,
		episodes:    st.episodes,
	}
	if !st.fullSince.IsZero() {
		out.fullSeconds += now.Sub(st.fullSince).Seconds()
	}
	return out
}

// laneSeatLabel is the seat label of an arrival on a lane with seats seats
// and inFlight requests already being served.
func laneSeatLabel(seats int, inFlight int64) string {
	switch {
	case seats <= 0:
		return laneSeatUndeclared
	case inFlight >= int64(seats):
		return laneSeatFull
	default:
		return laneSeatFree
	}
}

// observeLaneArrival counts a request that arrived at the Ready lane m,
// before any routing, and records m's seats from the Model in hand. It also
// keeps the Model index fresh (at most one cached List per
// standbyIndexTTL), so lanes reached only by a reroute get their seats too.
// For a LoRA adapter m is its parent: the arrival is the parent's, while the
// adapter's in-flight requests are tracked under the adapter's name.
func (p *Proxy) observeLaneArrival(ctx context.Context, m *aiv1alpha2.Model) {
	p.modelIndex(ctx)
	seats := laneSeats(m)
	p.laneSaturation.setSeats(m.Name, seats, p.GetActiveConnections)
	seat := laneSeatLabel(seats, p.GetActiveConnections(m.Name))
	laneArrivalsTotal.WithLabelValues(m.Name, qosClassLabel(ctx), seat).Inc()
}

// laneSaturationCollector reports the seats gauge and the full-time counters
// of the tracker source returns, computed at scrape time.
type laneSaturationCollector struct {
	source func() *laneSaturation
}

func (c laneSaturationCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- laneSeatsDesc
	ch <- laneFullSecondsDesc
	ch <- laneFullEpisodesDesc
}

func (c laneSaturationCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.source()
	if s == nil {
		return
	}
	now := s.clock()
	s.lanes.Range(func(name string, st *laneSeatState) bool {
		v := st.sample(now)
		if v.listed {
			ch <- prometheus.MustNewConstMetric(laneSeatsDesc, prometheus.GaugeValue, float64(v.seats), name)
		}
		if v.declared {
			ch <- prometheus.MustNewConstMetric(laneFullSecondsDesc, prometheus.CounterValue, v.fullSeconds, name)
			ch <- prometheus.MustNewConstMetric(laneFullEpisodesDesc, prometheus.CounterValue, float64(v.episodes), name)
		}
		return true
	})
}
