package proxy

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/benchmarkconfig"
)

// fakeClock is a settable clock for laneSaturation.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func withFakeClock(p *Proxy) *fakeClock {
	c := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	p.laneSaturation.now = c.now
	return c
}

func arrivals(model, class, seat string) float64 {
	return testutil.ToFloat64(laneArrivalsTotal.WithLabelValues(model, class, seat))
}

func outFlight(p *Proxy, name string, n int) {
	for i := 0; i < n; i++ {
		p.decrementConnections(name)
	}
}

func fullSample(t *testing.T, p *Proxy, name string) laneSaturationSample {
	t.Helper()
	v, ok := p.laneSaturation.sample(name)
	require.True(t, ok, "lane %s has saturation state", name)
	return v
}

func TestLaneSeatLabel(t *testing.T) {
	assert.Equal(t, laneSeatUndeclared, laneSeatLabel(0, 5))
	assert.Equal(t, laneSeatFree, laneSeatLabel(2, 0))
	assert.Equal(t, laneSeatFree, laneSeatLabel(2, 1))
	assert.Equal(t, laneSeatFull, laneSeatLabel(2, 2), "at its seats the arrival has none")
	assert.Equal(t, laneSeatFull, laneSeatLabel(2, 3))
}

func TestLaneSaturationCountsTimeAtOrOverSeats(t *testing.T) {
	p := setupTestProxyWithRouting(t)
	clock := withFakeClock(p)
	p.laneSaturation.setSeats("lane", 2, p.GetActiveConnections)

	inFlight(p, "lane", 1)
	clock.advance(time.Second)
	assert.Zero(t, fullSample(t, p, "lane").episodes, "one of two seats taken")

	inFlight(p, "lane", 1) // at its seats
	clock.advance(3 * time.Second)
	v := fullSample(t, p, "lane")
	assert.EqualValues(t, 1, v.episodes)
	assert.InDelta(t, 3, v.fullSeconds, 1e-9, "an open episode counts up to the scrape")

	inFlight(p, "lane", 1) // over its seats: the same episode
	clock.advance(2 * time.Second)
	outFlight(p, "lane", 2) // a seat is free again
	clock.advance(10 * time.Second)
	v = fullSample(t, p, "lane")
	assert.EqualValues(t, 1, v.episodes)
	assert.InDelta(t, 5, v.fullSeconds, 1e-9, "a closed episode stops counting")

	// Lowering the seats to the one request in flight opens a new episode.
	p.laneSaturation.setSeats("lane", 1, p.GetActiveConnections)
	clock.advance(4 * time.Second)
	v = fullSample(t, p, "lane")
	assert.EqualValues(t, 2, v.episodes)
	assert.InDelta(t, 9, v.fullSeconds, 1e-9)

	// Undeclaring the seats closes it: an undeclared lane is never full.
	p.laneSaturation.setSeats("lane", 0, p.GetActiveConnections)
	clock.advance(4 * time.Second)
	v = fullSample(t, p, "lane")
	assert.InDelta(t, 9, v.fullSeconds, 1e-9)
	assert.True(t, v.declared, "the counters stay reported once a lane declared seats")
}

func TestLaneSaturationIgnoresNamesWithoutSeats(t *testing.T) {
	p := setupTestProxyWithRouting(t)
	inFlight(p, "adapter", 3)
	_, ok := p.laneSaturation.sample("adapter")
	assert.False(t, ok, "in-flight changes never create state for a name the index does not hold")
}

func TestLaneSaturationConcurrentChangesSettleOnTheFinalCount(t *testing.T) {
	p := setupTestProxyWithRouting(t)
	p.laneSaturation.setSeats("lane", 4, p.GetActiveConnections)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				p.incrementConnections("lane")
				p.decrementConnections("lane")
			}
		}()
	}
	wg.Wait()

	require.Zero(t, p.GetActiveConnections("lane"))
	st, _ := p.laneSaturation.lanes.Load("lane")
	st.mu.Lock()
	defer st.mu.Unlock()
	assert.True(t, st.fullSince.IsZero(), "no episode is left open once every request is done")
}

func TestLaneSaturationCollector(t *testing.T) {
	p := setupTestProxyWithRouting(t)
	clock := withFakeClock(p)
	for name, seats := range map[string]int{"full-lane": 1, "idle-lane": 2, "open-lane": 0} {
		require.NoError(t, p.client.Create(context.Background(),
			classModel(name, aiv1alpha2.ModelPhaseReady, 4096, seats, nil)))
	}
	require.NotNil(t, p.modelIndex(context.Background()))
	inFlight(p, "full-lane", 1)
	clock.advance(1500 * time.Millisecond)

	c := laneSaturationCollector{source: func() *laneSaturation { return &p.laneSaturation }}
	want := `
# HELP flexinfer_proxy_lane_full_episodes_total Times the lane's in-flight requests in this proxy replica reached its seats.
# TYPE flexinfer_proxy_lane_full_episodes_total counter
flexinfer_proxy_lane_full_episodes_total{model="full-lane"} 1
flexinfer_proxy_lane_full_episodes_total{model="idle-lane"} 0
# HELP flexinfer_proxy_lane_full_seconds_total Seconds the lane's in-flight requests in this proxy replica were at or over its seats.
# TYPE flexinfer_proxy_lane_full_seconds_total counter
flexinfer_proxy_lane_full_seconds_total{model="full-lane"} 1.5
flexinfer_proxy_lane_full_seconds_total{model="idle-lane"} 0
# HELP flexinfer_proxy_lane_seats Requests a lane serves at once (flexinfer.ai/lane-seats, else spec.config.maxNumSeqs, else spec.config.parallel); 0 is undeclared.
# TYPE flexinfer_proxy_lane_seats gauge
flexinfer_proxy_lane_seats{model="full-lane"} 1
flexinfer_proxy_lane_seats{model="idle-lane"} 2
flexinfer_proxy_lane_seats{model="open-lane"} 0
`
	require.NoError(t, testutil.CollectAndCompare(c, strings.NewReader(want)))

	// A deleted Model leaves the seats gauge and stops being full; its
	// counters stay.
	full, err := p.getModel(context.Background(), "full-lane")
	require.NoError(t, err)
	require.NoError(t, p.client.Delete(context.Background(), full))
	p.standbyIndex.Store(nil)
	require.NotNil(t, p.modelIndex(context.Background()))
	clock.advance(time.Minute)

	v := fullSample(t, p, "full-lane")
	assert.False(t, v.listed)
	assert.InDelta(t, 1.5, v.fullSeconds, 1e-9)
	assert.Equal(t, 2, testutil.CollectAndCount(c, "flexinfer_proxy_lane_seats"))
	assert.Equal(t, 2, testutil.CollectAndCount(c, "flexinfer_proxy_lane_full_seconds_total"))
}

func TestLaneSaturationCollectorWithoutAProxy(t *testing.T) {
	c := laneSaturationCollector{source: func() *laneSaturation { return nil }}
	assert.Zero(t, testutil.CollectAndCount(c))
}

func TestLaneArrivalsCountFreeFullAndUndeclared(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 0, nil))
	free, full := arrivals("home", "interactive", laneSeatFree), arrivals("home", "interactive", laneSeatFull)
	undeclared := arrivals("twin", "interactive", laneSeatUndeclared)

	require.Equal(t, http.StatusOK, f.serve(t, chatReq("home")).Code)
	inFlight(f.p, "home", 2)
	require.Equal(t, http.StatusOK, f.serve(t, chatReq("home")).Code)
	require.Equal(t, http.StatusOK, f.serve(t, chatReq("twin")).Code)

	assert.Equal(t, free+1, arrivals("home", "interactive", laneSeatFree))
	assert.Equal(t, full+1, arrivals("home", "interactive", laneSeatFull),
		"a lane at its seats with no overflow-to still serves, and the arrival says it was full")
	assert.Equal(t, undeclared+1, arrivals("twin", "interactive", laneSeatUndeclared))
	assert.Equal(t, 2, f.served("home"))
}

func TestLaneArrivalsCountAnOverflowedRequestOnceOnTheLaneItNamed(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, overflowTo("twin")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil))
	inFlight(f.p, "home", 2)
	homeFull := arrivals("home", "interactive", laneSeatFull)
	twinAny := arrivals("twin", "interactive", laneSeatFree) + arrivals("twin", "interactive", laneSeatFull)

	rec := f.serve(t, chatReq("home"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, homeFull+1, arrivals("home", "interactive", laneSeatFull))
	assert.Equal(t, twinAny, arrivals("twin", "interactive", laneSeatFree)+arrivals("twin", "interactive", laneSeatFull),
		"the target serves the request without counting another arrival")
	// The moved request held the target's only seat while it ran.
	assert.EqualValues(t, 1, fullSample(t, f.p, "twin").episodes)
	assert.EqualValues(t, 1, fullSample(t, f.p, "home").episodes, "home has been full since the arrival saw its seats")
}

func TestLaneArrivalsCountAClassRoutedRequestOnceOnTheLaneItNamed(t *testing.T) {
	f := newClassFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, backgroundToTwin),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 2, nil))
	homeFree := arrivals("home", "batch", laneSeatFree)
	twinFree := arrivals("twin", "batch", laneSeatFree)

	rec := f.serve(t, classReq("home", "batch"))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home->twin", rec.Header().Get(headerClassRoute))
	assert.Equal(t, homeFree+1, arrivals("home", "batch", laneSeatFree))
	assert.Equal(t, twinFree, arrivals("twin", "batch", laneSeatFree))
}

func TestLaneArrivalsSkipTheProxyInternalBackgroundWorkload(t *testing.T) {
	f := newSpillFixture(t, classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, nil))
	before := arrivals("home", "interactive", laneSeatFree) + arrivals("home", "background", laneSeatFree)

	req := chatReq("home")
	req.Header.Set(benchmarkconfig.HeaderInternalWorkloadClass, benchmarkconfig.WorkloadClassBackground)
	require.Equal(t, http.StatusOK, f.serve(t, req).Code)

	assert.Equal(t, 1, f.served("home"))
	assert.Equal(t, before, arrivals("home", "interactive", laneSeatFree)+arrivals("home", "background", laneSeatFree))
}
