package proxy

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// trackAndServe serves a request while tracking active connections.
func (p *Proxy) trackAndServe(w http.ResponseWriter, r *http.Request, modelName string, start time.Time) {
	p.trackAndServeWithDemand(w, r, modelName, start, true)
}

// trackAndServeBackground serves an already-Ready model without publishing a
// foreground LastActiveTime signal. Connection and request metrics still apply;
// only the demand heartbeat is suppressed.
func (p *Proxy) trackAndServeBackground(w http.ResponseWriter, r *http.Request, modelName string, start time.Time) {
	p.trackAndServeWithDemand(w, r, modelName, start, false)
}

func (p *Proxy) trackAndServeWithDemand(w http.ResponseWriter, r *http.Request, modelName string, start time.Time, recordDemand bool) {
	// A lane that enforces QoS classes may hold or refuse background work
	// (qos_gate.go); every other lane admits at once as "unenforced".
	qos := qosDecisionFrom(r.Context())
	qosOutcome, releaseSeat, ok := p.qosAdmit(w, r, qos)
	if !ok {
		return
	}
	defer releaseSeat()

	// Track connection
	p.incrementConnections(modelName)
	defer p.decrementConnections(modelName)
	seatClaimFrom(r.Context()).release() // counted in flight now (overflow_wait.go)

	if recordDemand {
		stopHeartbeat := p.startLastAccessHeartbeat(r.Context(), modelName)
		defer stopHeartbeat()
	}

	// Count only after forwarding completes. ReverseProxy aborts interrupted
	// streams with ErrAbortHandler; account for the failure before propagating it.
	observed := &outcomeWriter{ResponseWriter: w}
	defer func() {
		aborted := recover()
		status := responseOutcomeAfter(observed, r, aborted != nil)
		requestsTotal.WithLabelValues(modelName, status).Inc()
		requestDuration.WithLabelValues(modelName).Observe(time.Since(start).Seconds())
		observeQoSServed(qos, qosOutcome, time.Since(start))
		if aborted != nil {
			panic(aborted)
		}
	}()
	p.serveProxy(observed, r, modelName)

}

// lastAccessHeartbeat is the demand signal shared by a model's in-flight
// foreground requests. Background requests do not join it. Request boundaries
// only mark it dirty and wake the model's writer goroutine, which owns every
// LastActiveTime write: no request waits on the API server, and boundaries
// that arrive while a write is in flight coalesce into the next write.
type lastAccessHeartbeat struct {
	mu       sync.Mutex
	requests int
	dirty    bool // a request boundary is waiting for its forced refresh
	writing  bool // the writer is talking to the API server
	// release asks the writer to hand the lane's shared GPU back
	// (status.releasedAt) once every recorded boundary is written.
	release bool
	// released is set once this replica has written a release and cleared
	// by its next demand write, which must not be skipped as redundant.
	released bool
	// interactiveAt is the last boundary of a client request the proxy
	// forwarded to the backend, as opposed to a job's forward or a request
	// the proxy answered itself: the job runner keeps a lane's idle window
	// when a client used it recently.
	interactiveAt time.Time
	wake          chan struct{}
}

// refresh records a request boundary. The writer starts a forced write after
// this call, so the stored timestamp is never older than the boundary.
func (h *lastAccessHeartbeat) refresh() {
	h.mu.Lock()
	h.dirty = true
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default: // a wake-up is already pending
	}
}

// settled reports whether every recorded boundary and release has been
// written.
func (h *lastAccessHeartbeat) settled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.dirty && !h.release && !h.writing
}

// flushLastAccess waits, up to timeout, for every model's recorded request
// boundaries to be written.
func (p *Proxy) flushLastAccess(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	p.lastAccessHeartbeats.Range(func(_ string, heartbeat *lastAccessHeartbeat) bool {
		for !heartbeat.settled() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(10 * time.Millisecond)
		}
		return true
	})
}

func (p *Proxy) lastAccessHeartbeatFor(modelName string) *lastAccessHeartbeat {
	if heartbeat, ok := p.lastAccessHeartbeats.Load(modelName); ok {
		return heartbeat
	}
	heartbeat, loaded := p.lastAccessHeartbeats.LoadOrStore(modelName,
		&lastAccessHeartbeat{wake: make(chan struct{}, 1)})
	if !loaded {
		go p.runLastAccessWriter(modelName, heartbeat)
	}
	return heartbeat
}

// startLastAccessHeartbeat joins a request the proxy forwards to the lane's
// backend to the lane's demand heartbeat. A forward that is not a job's
// (jobForwardContext) also counts as interactive use of the lane at both of
// its boundaries.
func (p *Proxy) startLastAccessHeartbeat(ctx context.Context, modelName string) func() {
	return p.startDemandHeartbeat(modelName, !isJobForward(ctx))
}

// startDemandHeartbeat joins a request to the lane's demand heartbeat; the
// returned func leaves it. interactive marks heartbeat.interactiveAt at both
// boundaries, which keeps the job runner from releasing the lane
// (releaseJobLane). Only a request that reaches the backend marks it: a
// request waiting in the cold-start queue joins with interactive false, so a
// request the proxy then refuses (a Prefer: wait=0 probe, the preempted wait,
// a queue timeout) is demand but not interactive use. The drain forwards a
// queued request through trackAndServe, which marks it then.
func (p *Proxy) startDemandHeartbeat(modelName string, interactive bool) func() {
	heartbeat := p.lastAccessHeartbeatFor(modelName)
	heartbeat.mu.Lock()
	heartbeat.requests++
	if interactive {
		heartbeat.interactiveAt = time.Now()
	}
	heartbeat.mu.Unlock()
	heartbeat.refresh()

	var once sync.Once
	return func() {
		once.Do(func() {
			heartbeat.mu.Lock()
			heartbeat.requests--
			if interactive {
				heartbeat.interactiveAt = time.Now()
			}
			heartbeat.mu.Unlock()
			// A completed or canceled request starts a fresh idle window.
			heartbeat.refresh()
		})
	}
}

// runLastAccessWriter performs a forced write after every request boundary
// and, while a foreground request is live, a throttled write on the model's
// heartbeat interval so long requests outlive short idle timeouts. It writes
// with the proxy context because a request context may already be done.
func (p *Proxy) runLastAccessWriter(modelName string, heartbeat *lastAccessHeartbeat) {
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	interval := lastAccessHeartbeatInterval
	var ticker *time.Ticker
	var tick <-chan time.Time
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.wake:
		case <-tick:
		}

		heartbeat.mu.Lock()
		force := heartbeat.dirty
		heartbeat.dirty = false
		write := force || heartbeat.requests > 0
		// A release is dropped, not deferred, while a request is live: that
		// request is the demand the release would deny.
		release := heartbeat.release && heartbeat.requests == 0
		heartbeat.release = false
		answerRelease := write && heartbeat.released
		if answerRelease {
			heartbeat.released = false
		}
		heartbeat.writing = write || release
		heartbeat.mu.Unlock()

		next := interval
		if write {
			next = p.touchLastAccess(ctx, modelName, force, answerRelease)
		}
		// After the boundary write, so the job's own last demand stamp does
		// not cancel the release. A request that starts from here on is a
		// new boundary: its write clears the release again.
		if release && p.writeLaneRelease(ctx, modelName) {
			heartbeat.mu.Lock()
			heartbeat.released = true
			heartbeat.mu.Unlock()
		}

		heartbeat.mu.Lock()
		heartbeat.writing = false
		live := heartbeat.requests > 0
		heartbeat.mu.Unlock()

		switch {
		case !live && ticker != nil:
			ticker.Stop()
			ticker, tick = nil, nil
		case live && ticker == nil:
			ticker = time.NewTicker(next)
			tick = ticker.C
		case live && next != interval:
			ticker.Reset(next)
		}
		interval = next
	}
}

// incrementConnections atomically increments the connection count.
//
// It also consumes one least-loaded reservation for the model: a real
// connection is now replacing the placeholder that pickLeastLoaded recorded
// when it steered the request here, so the reservation must stop double-counting
// as load. Direct / non-label-group requests never reserved, and consume is a
// cheap no-op when the model has no pending reservation (or the ledger is
// disabled).
func (p *Proxy) incrementConnections(modelName string) {
	count, _ := p.connectionTracking.LoadOrStore(modelName, new(int64))
	atomic.AddInt64(count, 1)
	activeConnections.WithLabelValues(modelName).Inc()
	p.laneSaturation.observe(modelName, count)
	p.reservations().consume(modelName)
}

// decrementConnections atomically decrements the connection count.
func (p *Proxy) decrementConnections(modelName string) {
	if count, ok := p.connectionTracking.Load(modelName); ok {
		atomic.AddInt64(count, -1)
		activeConnections.WithLabelValues(modelName).Dec()
		p.laneSaturation.observe(modelName, count)
		p.overflowHolds().wake()
	}
}

// GetActiveConnections returns the current connection count for a model.
func (p *Proxy) GetActiveConnections(modelName string) int64 {
	if count, ok := p.connectionTracking.Load(modelName); ok {
		return atomic.LoadInt64(count)
	}
	return 0
}

// incrementPodConnections atomically increments the connection count for a pod.
func (p *Proxy) incrementPodConnections(podAddr string) {
	count, _ := p.podConnectionCount.LoadOrStore(podAddr, new(int64))
	atomic.AddInt64(count, 1)
}

// decrementPodConnections atomically decrements the connection count for a pod.
func (p *Proxy) decrementPodConnections(podAddr string) {
	if count, ok := p.podConnectionCount.Load(podAddr); ok {
		atomic.AddInt64(count, -1)
	}
}

// getPodConnections returns the current connection count for a pod address.
func (p *Proxy) getPodConnections(podAddr string) int64 {
	if count, ok := p.podConnectionCount.Load(podAddr); ok {
		return atomic.LoadInt64(count)
	}
	return 0
}

// Unwrap lets ResponseController retain optional writer capabilities.
type outcomeWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	// writeFailed records that a write or flush to the client failed: the
	// client did not get the whole answer.
	writeFailed bool
}

func (w *outcomeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *outcomeWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *outcomeWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	if err != nil {
		w.writeFailed = true
	}
	return n, err
}
func (w *outcomeWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.writeFailed = true
	}
}

// delivered reports that the handler wrote a 2xx answer with a body and
// every write and flush reached the client.
func (w *outcomeWriter) delivered() bool {
	return w.status >= 200 && w.status < 300 && w.bytes > 0 && !w.writeFailed
}

func responseOutcome(w *outcomeWriter, r *http.Request) string {
	return responseOutcomeAfter(w, r, false)
}

// responseOutcomeAfter is the requests_total status of a finished request.
// aborted is true when the handler panicked (ReverseProxy aborts a stream it
// could not finish copying with http.ErrAbortHandler).
//
// A request whose context ended counts as timeout, unless the handler
// returned normally after delivering a whole 2xx answer: a client that closes
// its connection the moment it has read a stream's final "data: [DONE]"
// (Go's net/http does this when the body is closed before EOF) cancels the
// context while the handler is returning. Before E1 those complete answers
// counted as timeout; on the workhorse they were 1,076 of the 1,078
// "cancelled" requests of 2026-11-24..12-01, all from one streaming client.
func responseOutcomeAfter(w *outcomeWriter, r *http.Request, aborted bool) string {
	if r.Context().Err() != nil && (aborted || !w.delivered()) {
		return "timeout"
	}
	if aborted || w.status >= 500 {
		return "upstream_error"
	}
	return "success"
}
