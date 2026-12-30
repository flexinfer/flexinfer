package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/constants"
)

func overflowWaitAnn(targets, wait string) map[string]string {
	return map[string]string{annotationOverflowTo: targets, constants.AnnotationOverflowWait: wait}
}

// waitFixture is a home lane with overflow-wait and its twin, one seat each,
// both taken by a request the test ends with decrementConnections.
func waitFixture(t *testing.T, wait string) *spillFixture {
	t.Helper()
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 1, overflowWaitAnn("twin", wait)),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil))
	inFlight(f.p, "home", 1)
	inFlight(f.p, "twin", 1)
	return f
}

// serveAsync serves req in the background and delivers its recorder.
func serveAsync(p *Proxy, req *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		p.handleRequest(rec, req)
		done <- rec
	}()
	return done
}

func answer(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-done:
		return rec
	case <-time.After(10 * time.Second):
		t.Fatal("the request was not answered")
		return nil
	}
}

func heldBy(p *Proxy, source string) int {
	h := p.overflowHolds()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[source]
}

func waitHeld(t *testing.T, p *Proxy, source string, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return heldBy(p, source) == n }, 5*time.Second, time.Millisecond,
		"%s holds %d requests", source, n)
}

// requireNoHolds checks that nothing is left waiting or claimed.
func requireNoHolds(t *testing.T, p *Proxy) {
	t.Helper()
	h := p.overflowHolds()
	h.mu.Lock()
	defer h.mu.Unlock()
	assert.Empty(t, h.waiters)
	assert.Empty(t, h.held)
	assert.Empty(t, h.claims)
	assert.Zero(t, h.active.Load())
}

func heldCount(reason string) float64 {
	return testutil.ToFloat64(overflowRouteTotal.WithLabelValues("home", "", overflowRouteHeld, reason))
}

func assertWaitedRoute(t *testing.T, prefix string, rec *httptest.ResponseRecorder) {
	t.Helper()
	assert.Regexp(t, "^"+regexp.QuoteMeta(prefix)+`;waited=\d+$`, rec.Header().Get(headerOverflowRoute))
}

func TestOverflowWaitOffForwardsToTheSourceAtOnce(t *testing.T) {
	for _, value := range []string{"absent", "", "0", "0s", "-5s", "soon", "60"} {
		t.Run(value, func(t *testing.T) {
			f := waitFixture(t, value)
			if value == "absent" {
				m := &aiv1alpha2.Model{}
				require.NoError(t, f.p.client.Get(context.Background(), client.ObjectKey{Name: "home", Namespace: f.p.namespace}, m))
				delete(m.Annotations, constants.AnnotationOverflowWait)
				require.NoError(t, f.p.client.Update(context.Background(), m))
			}

			rec := answer(t, serveAsync(f.p, chatReq("home")))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, `{"choices":[{"message":{"content":"home"}}]}`, rec.Body.String())
			assert.Equal(t, "home;stayed="+classStayNoSeat, rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, "home", rec.Header().Get(headerServedBy))
			assert.Zero(t, f.served("twin"))
			requireNoHolds(t, f.p)
		})
	}
}

func TestOverflowWaitServesOnWhicheverLaneFreesFirst(t *testing.T) {
	t.Run("target", func(t *testing.T) {
		f := waitFixture(t, "60s")
		before := overflowCount("twin", overflowRouteRerouted, "none")
		done := serveAsync(f.p, chatReq("home"))
		waitHeld(t, f.p, "home", 1)
		assert.Equal(t, 1.0, testutil.ToFloat64(overflowWaitDepth.WithLabelValues("home")))

		f.p.decrementConnections("twin")

		rec := answer(t, done)
		require.Equal(t, http.StatusOK, rec.Code)
		assertWaitedRoute(t, "home->twin", rec)
		assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
		assert.Equal(t, 1, f.served("twin"))
		assert.Zero(t, f.served("home"))
		assert.Equal(t, before+1, overflowCount("twin", overflowRouteRerouted, "none"))
		assert.Zero(t, testutil.ToFloat64(overflowWaitDepth.WithLabelValues("home")))
		requireNoHolds(t, f.p)
	})
	t.Run("source", func(t *testing.T) {
		f := waitFixture(t, "60s")
		before := heldCount(overflowWaitSource)
		done := serveAsync(f.p, chatReq("home"))
		waitHeld(t, f.p, "home", 1)

		f.p.decrementConnections("home")

		rec := answer(t, done)
		require.Equal(t, http.StatusOK, rec.Code)
		assertWaitedRoute(t, "home;stayed="+classStayNoSeat, rec)
		assert.Equal(t, "home", rec.Header().Get(headerServedBy))
		assert.Equal(t, 1, f.served("home"))
		assert.Zero(t, f.served("twin"))
		assert.Equal(t, before+1, heldCount(overflowWaitSource))
		requireNoHolds(t, f.p)
	})
}

func TestOverflowWaitHoldsOnlyForTargetsThatLackASeatAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		twin  *aiv1alpha2.Model
		setup func(f *spillFixture)
		stay  string
	}{
		"not ready":      {twin: classModel("twin", aiv1alpha2.ModelPhaseLoading, 131072, 1, nil), stay: classStayNotReady},
		"window smaller": {twin: classModel("twin", aiv1alpha2.ModelPhaseReady, 32768, 1, nil), stay: classStayWindow},
		// The arrival check reads seats before the breaker, so the reason is
		// the seat; the lane is still not one to wait for.
		"full with its breaker open": {
			twin: classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil),
			setup: func(f *spillFixture) {
				f.p.laneConfig.LaneBreakerThreshold = 1
				b := f.p.lane("twin")
				b.mu.Lock()
				b.open = true
				b.mu.Unlock()
			},
			stay: classStayNoSeat,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSpillFixture(t,
				classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 1, overflowWaitAnn("twin", "60s")), tc.twin)
			inFlight(f.p, "home", 1)
			inFlight(f.p, "twin", 1)
			if tc.setup != nil {
				tc.setup(f)
			}

			rec := answer(t, serveAsync(f.p, chatReq("home")))

			assert.Equal(t, "home;stayed="+tc.stay, rec.Header().Get(headerOverflowRoute))
			assert.Equal(t, 1, f.served("home"))
		})
	}
}

// laneUpstream replaces a lane's upstream with one that records the order of
// the requests' "n" field and how many it served at once.
type laneUpstream struct {
	mu       sync.Mutex
	order    []string
	now, max int
}

func (f *spillFixture) trackUpstream(t *testing.T, name string, hold time.Duration) *laneUpstream {
	t.Helper()
	u := &laneUpstream{}
	n := regexp.MustCompile(`"user":"([^"]*)"`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		if m := n.FindSubmatch(b); m != nil {
			u.order = append(u.order, string(m[1]))
		}
		u.now++
		u.max = max(u.max, u.now)
		u.mu.Unlock()
		time.Sleep(hold)
		// Before the answer: the proxy may forward the next request as soon
		// as it has read this one's last byte.
		u.mu.Lock()
		u.now--
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+name+`"}}]}`)
	}))
	t.Cleanup(srv.Close)
	f.p.directLoadTargets.Store(name, srv.URL)
	return u
}

func numberedReq(n int) *http.Request {
	body := fmt.Sprintf(`{"model":"home","user":"%d","messages":[{"role":"user","content":"hi"}]}`, n)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestOverflowWaitIsFirstInFirstOut(t *testing.T) {
	f := waitFixture(t, "60s")
	home := f.trackUpstream(t, "home", 0)
	var done []<-chan *httptest.ResponseRecorder
	for i := 1; i <= 3; i++ {
		done = append(done, serveAsync(f.p, numberedReq(i)))
		waitHeld(t, f.p, "home", i)
	}

	// One seat frees; each request frees it for the next.
	f.p.decrementConnections("home")
	for _, d := range done {
		require.Equal(t, http.StatusOK, answer(t, d).Code)
	}

	assert.Equal(t, []string{"1", "2", "3"}, home.order)
	assert.Equal(t, 1, home.max)
	requireNoHolds(t, f.p)
}

func TestOverflowWaitReleasesOneRequestPerFreedSeat(t *testing.T) {
	f := waitFixture(t, "60s")
	h := f.p.overflowHolds()
	lanes := []seatLane{{"home", 1}, {"twin", 1}}
	first, _ := h.join("home", lanes)
	second, _ := h.join("home", lanes)

	f.p.decrementConnections("twin")

	require.Equal(t, "twin", <-first.granted)
	// The first is released but not yet counted in flight. Nothing may take
	// its seat: not the second on any wake-up, not an arrival, and not the
	// count of another request that names the lane itself.
	h.wake()
	assert.Empty(t, second.granted)
	assert.EqualValues(t, 1, f.p.laneLoad("twin"))
	f.p.incrementConnections("twin")
	assert.EqualValues(t, 2, f.p.laneLoad("twin"))
	f.p.decrementConnections("twin")
	assert.Empty(t, second.granted)

	// Forwarded: the claim turns into an in-flight request.
	claim := h.claim("twin")
	f.p.incrementConnections("twin")
	claim.release()
	claim.release()
	assert.EqualValues(t, 1, f.p.laneLoad("twin"))
	assert.Empty(t, second.granted)

	f.p.decrementConnections("twin")
	assert.Equal(t, "twin", <-second.granted)
	h.claim("twin").release()
	requireNoHolds(t, f.p)
}

func TestOverflowWaitNeverOverfillsALaneUnderLoad(t *testing.T) {
	f := waitFixture(t, "60s")
	home := f.trackUpstream(t, "home", 2*time.Millisecond)
	twin := f.trackUpstream(t, "twin", 2*time.Millisecond)
	const n = 40
	var done []<-chan *httptest.ResponseRecorder
	for i := range n {
		done = append(done, serveAsync(f.p, numberedReq(i)))
	}
	waitHeld(t, f.p, "home", n)

	f.p.decrementConnections("home")
	f.p.decrementConnections("twin")
	for _, d := range done {
		require.Equal(t, http.StatusOK, answer(t, d).Code)
	}

	assert.Equal(t, 1, home.max, "home has one seat")
	assert.Equal(t, 1, twin.max, "twin has one seat")
	assert.Equal(t, n, len(home.order)+len(twin.order))
	assert.NotEmpty(t, home.order)
	assert.NotEmpty(t, twin.order)
	requireNoHolds(t, f.p)
}

func TestOverflowWaitAnArrivalDoesNotOvertake(t *testing.T) {
	for _, freed := range []string{"home", "twin"} {
		t.Run(freed, func(t *testing.T) {
			f := waitFixture(t, "60s")
			h := f.p.overflowHolds()
			held, _ := h.join("home", []seatLane{{"home", 1}, {"twin", 1}})

			// The moment inside decrementConnections when the count has
			// dropped and the held requests have not been woken.
			count, _ := f.p.connectionTracking.Load(freed)
			atomic.AddInt64(count, -1)

			arrival := serveAsync(f.p, chatReq("home"))
			require.Equal(t, freed, <-held.granted, "the arrival's own check hands the seat to the held request")
			waitHeld(t, f.p, "home", 1)
			assert.Zero(t, f.served("home")+f.served("twin"), "the arrival waits behind it")

			h.claim(freed).release() // the held request is done
			require.Equal(t, http.StatusOK, answer(t, arrival).Code)
			assert.Equal(t, 1, f.served(freed))
			requireNoHolds(t, f.p)
		})
	}
}

func TestOverflowWaitForwardsToTheSourceWhenTheWaitRunsOut(t *testing.T) {
	f := waitFixture(t, "30ms")
	before := heldCount(overflowWaitTimeout)

	rec := answer(t, serveAsync(f.p, chatReq("home")))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, `{"choices":[{"message":{"content":"home"}}]}`, rec.Body.String())
	assertWaitedRoute(t, "home;stayed="+classStayNoSeat, rec)
	assert.Zero(t, f.served("twin"))
	assert.Equal(t, before+1, heldCount(overflowWaitTimeout))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitCallerLeaves(t *testing.T) {
	f := waitFixture(t, "60s")
	before := heldCount(overflowWaitClientGone)
	timeouts := testutil.ToFloat64(requestsTotal.WithLabelValues("home", "timeout"))
	ctx, cancel := context.WithCancel(context.Background())
	gone := serveAsync(f.p, chatReq("home").WithContext(ctx))
	waitHeld(t, f.p, "home", 1)
	next := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 2)

	cancel()

	rec := answer(t, gone)
	assert.Empty(t, rec.Body.String())
	waitHeld(t, f.p, "home", 1)
	assert.Zero(t, f.served("home")+f.served("twin"))
	assert.Equal(t, before+1, heldCount(overflowWaitClientGone))
	assert.Equal(t, timeouts+1, testutil.ToFloat64(requestsTotal.WithLabelValues("home", "timeout")))

	f.p.decrementConnections("twin")
	assertWaitedRoute(t, "home->twin", answer(t, next))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitCallerWhoLeavesAsItIsReleasedGivesTheSeatBack(t *testing.T) {
	f := waitFixture(t, "60s")
	h := f.p.overflowHolds()
	lanes := []seatLane{{"home", 1}, {"twin", 1}}
	first, _ := h.join("home", lanes)
	second, _ := h.join("home", lanes)
	f.p.decrementConnections("twin")

	// What wait does when it sees the caller gone with the seat granted.
	require.Equal(t, "twin", h.leave(first))
	h.claim("twin").release()

	assert.Equal(t, "twin", <-second.granted)
	h.claim("twin").release()
	requireNoHolds(t, f.p)
}

func TestOverflowWaitDepthCap(t *testing.T) {
	f := waitFixture(t, "60s")
	f.p.overflowHolds().maxHeld = 1
	before := heldCount(overflowWaitQueueFull)
	held := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 1)

	rec := answer(t, serveAsync(f.p, chatReq("home")))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home;stayed="+classStayNoSeat, rec.Header().Get(headerOverflowRoute), "not held")
	assert.Equal(t, 1, f.served("home"))
	assert.Equal(t, before+1, heldCount(overflowWaitQueueFull))

	f.p.decrementConnections("twin")
	assertWaitedRoute(t, "home->twin", answer(t, held))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitFallsBackToTheSourceWhenTheTargetFails(t *testing.T) {
	f := waitFixture(t, "60s")
	f.status["twin"] = http.StatusServiceUnavailable
	done := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 1)

	f.p.decrementConnections("twin")

	rec := answer(t, done)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, `{"choices":[{"message":{"content":"home"}}]}`, rec.Body.String())
	assertWaitedRoute(t, "home->twin;fallback=503", rec)
	assert.Equal(t, "home", rec.Header().Get(headerServedBy))
	assert.Equal(t, 1, f.served("home"))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitSkipsATargetThatLeftWhileTheRequestWasHeld(t *testing.T) {
	f := waitFixture(t, "60s")
	before := overflowCount("twin", overflowRouteSkipped, classStayNotReady)
	done := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 1)
	setPhase(t, f.p, "twin", aiv1alpha2.ModelPhaseIdle)

	f.p.decrementConnections("twin")
	require.Eventually(t, func() bool {
		return overflowCount("twin", overflowRouteSkipped, classStayNotReady) == before+1
	}, 5*time.Second, time.Millisecond)
	waitHeld(t, f.p, "home", 1)
	f.p.decrementConnections("home")

	rec := answer(t, done)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "home", rec.Header().Get(headerServedBy))
	assert.Zero(t, f.served("twin"))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitOnALaneThatEnforcesClasses(t *testing.T) {
	// Two seats, one kept for interactive turns, one in flight.
	ann := overflowWaitAnn("twin", "60s")
	ann[annotationQoS] = "proxy"
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 2, ann),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil))
	inFlight(f.p, "home", 1)
	inFlight(f.p, "twin", 1)

	background := serveAsync(f.p, classReq("home", "background"))
	waitHeld(t, f.p, "home", 1)

	// The free seat is the reserve: the held request cannot use it.
	rec := answer(t, serveAsync(f.p, classReq("home", "interactive")))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get(headerOverflowRoute))
	assert.Equal(t, 1, heldBy(f.p, "home"))

	f.p.decrementConnections("home")
	rec = answer(t, background)
	require.Equal(t, http.StatusOK, rec.Code)
	assertWaitedRoute(t, "home;stayed="+classStayNoSeat, rec)
	assert.Equal(t, 2, f.served("home"))
	requireNoHolds(t, f.p)
}

func TestOverflowWaitClaimEndsWithARequestThatIsNeverForwarded(t *testing.T) {
	// The target leaves and then the source's breaker opens while the request
	// is held. The source is all that is left, so it gets the request:
	// rejectLane answers it and trackAndServe never runs.
	f := waitFixture(t, "60s")
	f.p.laneConfig.LaneBreakerThreshold = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := overflowCount("twin", overflowRouteSkipped, classStayNotReady)
	done := serveAsync(f.p, chatReq("home").WithContext(ctx))
	waitHeld(t, f.p, "home", 1)
	setPhase(t, f.p, "twin", aiv1alpha2.ModelPhaseIdle)
	f.p.decrementConnections("twin")
	require.Eventually(t, func() bool {
		return overflowCount("twin", overflowRouteSkipped, classStayNotReady) == before+1
	}, 5*time.Second, time.Millisecond)
	waitHeld(t, f.p, "home", 1)
	b := f.p.lane("home")
	b.mu.Lock()
	b.open, b.until = true, time.Now().Add(time.Minute)
	b.mu.Unlock()

	f.p.decrementConnections("home")

	require.Equal(t, http.StatusServiceUnavailable, answer(t, done).Code)
	cancel() // as net/http does when the handler returns
	require.Eventually(t, func() bool { return f.p.laneLoad("home") == 0 }, 5*time.Second, time.Millisecond)
	requireNoHolds(t, f.p)
}

func TestHoldForSeatCanWaitForTheSourceAlone(t *testing.T) {
	f := waitFixture(t, "")
	m := &aiv1alpha2.Model{}
	require.NoError(t, f.p.client.Get(context.Background(), client.ObjectKey{Name: "home", Namespace: f.p.namespace}, m))
	r := chatReq("home")
	w := httptest.NewRecorder()
	answered := make(chan bool, 1)
	go func() {
		answered <- f.p.holdForSeat(w, r, m, []seatLane{{"home", 1}}, time.Minute, []byte(`{}`), time.Now())
	}()
	waitHeld(t, f.p, "home", 1)

	f.p.decrementConnections("twin")
	assert.Equal(t, 1, heldBy(f.p, "home"), "twin is not in the lane set")
	f.p.decrementConnections("home")

	assert.False(t, <-answered, "left for the source's normal path")
	assert.EqualValues(t, 1, f.p.laneLoad("home"), "with the seat claimed")
	seatClaimFrom(r.Context()).release()
	requireNoHolds(t, f.p)
}

// A request released at its deadline to a lane that then refuses it waits
// again; that second wait must end at once. Whether the first wait returns
// through the release or through the deadline is the select's choice, so the
// case is run repeatedly: with a shared timer every second round would hang.
func TestOverflowWaitKeepsItsLimitAfterARefusedRelease(t *testing.T) {
	for range 50 {
		load := map[string]int64{"home": 1, "twin": 1}
		h := &seatHolds{
			inFlight: func(name string) int64 { return load[name] },
			held:     map[string]int{},
			claims:   map[string]int{},
		}
		w, ok := h.join("home", []seatLane{{"home", 1}, {"twin", 1}})
		require.True(t, ok)
		until := time.Now().Add(-time.Millisecond)
		h.mu.Lock()
		load["twin"] = 0
		h.grantLocked()
		h.mu.Unlock()

		lane, outcome := h.wait(context.Background(), w, until)
		require.Equal(t, "twin", lane)
		require.Empty(t, outcome)

		h.rejoin(w, "twin")
		h.mu.Lock()
		load["twin"] = 1 // the refused lane is of no use to w anyway
		h.mu.Unlock()
		done := make(chan [2]string, 1)
		go func() {
			lane, outcome := h.wait(context.Background(), w, until)
			done <- [2]string{lane, outcome}
		}()
		select {
		case got := <-done:
			require.Equal(t, [2]string{"", overflowWaitTimeout}, got)
		case <-time.After(5 * time.Second):
			t.Fatal("the second wait has no end")
		}
		assert.Zero(t, h.active.Load())
		assert.Empty(t, h.waiters)
	}
}

func setPhase(t *testing.T, p *Proxy, name string, phase aiv1alpha2.ModelPhase) {
	t.Helper()
	m := &aiv1alpha2.Model{}
	require.NoError(t, p.client.Get(context.Background(), client.ObjectKey{Name: name, Namespace: p.namespace}, m))
	m.Status.Phase = phase
	require.NoError(t, p.client.Status().Update(context.Background(), m))
}

func openBreaker(p *Proxy, name string) {
	p.laneConfig.LaneBreakerThreshold = 1
	b := p.lane(name)
	b.mu.Lock()
	b.open = true
	b.mu.Unlock()
}

// The home lane dies while requests are held: its in-flight request ends and
// frees the seat, which must not draw the held requests onto the dead lane.
func TestOverflowWaitSkipsASourceThatStoppedServingWhileTheRequestWasHeld(t *testing.T) {
	for name, tc := range map[string]struct {
		fail   func(f *spillFixture)
		reason string
	}{
		"not ready":    {func(f *spillFixture) { setPhase(t, f.p, "home", aiv1alpha2.ModelPhaseIdle) }, overflowSourceNotReady},
		"breaker open": {func(f *spillFixture) { openBreaker(f.p, "home") }, overflowSourceBreakerOpen},
	} {
		t.Run(name, func(t *testing.T) {
			f := waitFixture(t, "60s")
			before := overflowCount("home", overflowRouteSkipped, tc.reason)
			done := serveAsync(f.p, chatReq("home"))
			waitHeld(t, f.p, "home", 1)
			tc.fail(f)

			f.p.decrementConnections("home")
			require.Eventually(t, func() bool {
				return overflowCount("home", overflowRouteSkipped, tc.reason) == before+1
			}, 5*time.Second, time.Millisecond)
			waitHeld(t, f.p, "home", 1)
			f.p.decrementConnections("twin")

			rec := answer(t, done)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
			assertWaitedRoute(t, "home->twin", rec)
			assert.Zero(t, f.served("home"))
			requireNoHolds(t, f.p)
		})
	}
}

// With no other lane to wait for, a source that stopped serving gets the
// request at once and answers it as it would one that was never held.
func TestHoldForSeatLeavesADeadSourceToItsNormalPathWhenItIsTheOnlyLane(t *testing.T) {
	f := waitFixture(t, "")
	m := &aiv1alpha2.Model{}
	require.NoError(t, f.p.client.Get(context.Background(), client.ObjectKey{Name: "home", Namespace: f.p.namespace}, m))
	r := chatReq("home")
	answered := make(chan bool, 1)
	go func() {
		answered <- f.p.holdForSeat(httptest.NewRecorder(), r, m, []seatLane{{"home", 1}}, time.Minute, []byte(`{}`), time.Now())
	}()
	waitHeld(t, f.p, "home", 1)
	openBreaker(f.p, "home")

	f.p.decrementConnections("home")

	select {
	case got := <-answered:
		assert.False(t, got, "left for the source's normal path")
	case <-time.After(5 * time.Second):
		t.Fatal("the request stayed held")
	}
	seatClaimFrom(r.Context()).release()
	requireNoHolds(t, f.p)
}

// A lane with an open breaker and a free seat: the hold starts on the target
// alone and the request is served there.
func TestOverflowWaitHoldsForTheTargetWhenTheSourceBreakerIsOpen(t *testing.T) {
	f := newSpillFixture(t,
		classModel("home", aiv1alpha2.ModelPhaseReady, 65536, 1, overflowWaitAnn("twin", "60s")),
		classModel("twin", aiv1alpha2.ModelPhaseReady, 131072, 1, nil))
	inFlight(f.p, "twin", 1)
	openBreaker(f.p, "home")
	done := serveAsync(f.p, chatReq("home"))
	waitHeld(t, f.p, "home", 1)

	f.p.decrementConnections("twin")

	rec := answer(t, done)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "twin", rec.Header().Get(headerServedBy))
	assertWaitedRoute(t, "home->twin", rec)
	assert.Zero(t, f.served("home"))
	requireNoHolds(t, f.p)
}

// Both lanes stop serving while a request is held. Once the last of them is
// given up there is nothing to wait for: the hold ends at once, not at its
// deadline, and the source's normal path answers.
func TestHoldForSeatEndsWhenEveryLaneStoppedServing(t *testing.T) {
	f := waitFixture(t, "")
	m := &aiv1alpha2.Model{}
	require.NoError(t, f.p.client.Get(context.Background(), client.ObjectKey{Name: "home", Namespace: f.p.namespace}, m))
	r := chatReq("home")
	before := heldCount(overflowWaitTimeout)
	answered := make(chan bool, 1)
	go func() {
		answered <- f.p.holdForSeat(httptest.NewRecorder(), r, m, []seatLane{{"home", 1}, {"twin", 1}}, time.Minute, []byte(`{}`), time.Now())
	}()
	waitHeld(t, f.p, "home", 1)
	openBreaker(f.p, "home")
	skipped := overflowCount("home", overflowRouteSkipped, overflowSourceBreakerOpen)
	f.p.decrementConnections("home")
	require.Eventually(t, func() bool {
		return overflowCount("home", overflowRouteSkipped, overflowSourceBreakerOpen) == skipped+1
	}, 5*time.Second, time.Millisecond)
	setPhase(t, f.p, "twin", aiv1alpha2.ModelPhaseIdle)

	f.p.decrementConnections("twin")

	select {
	case got := <-answered:
		assert.False(t, got, "left for the source's normal path")
	case <-time.After(5 * time.Second):
		t.Fatal("the request stayed held with no lane left")
	}
	assert.Equal(t, before+1, heldCount(overflowWaitTimeout))
	assert.Empty(t, seatClaimFrom(r.Context()).lane, "no seat is claimed")
	requireNoHolds(t, f.p)
}
