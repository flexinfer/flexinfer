package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/k8surl"
	"github.com/flexinfer/flexinfer/pkg/memlimit"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
)

// E6 (December 2026 round, §6.5): a job input over the spool threshold is on
// disk from its submission to its forward, never in memory. These tests hold
// that: what a large job allocates does not grow with its upload, two large
// jobs at once allocate two constants, every spool file is removed on every
// path, a streamed forward that fails is retried by the runner and not by the
// handler, and a request that is not a job reaches its lane byte for byte.

// jobAllocBound is what one job may allocate whatever the size of its upload:
// the fake API client's objects and the proxy's per-request state (6 to 9 MB
// per job measured on 2026-12-01), with room for a race-instrumented build.
const jobAllocBound = 24 << 20

// largeUploadBytes is the upload of the large-job tests: 64 MiB, four times
// the spool threshold, or FLEXINFER_TEST_UPLOAD_BYTES (the KT-JOBS-LARGE
// harness runs 251658240 and 57600044).
func largeUploadBytes(t *testing.T) int64 {
	t.Helper()
	if v := os.Getenv("FLEXINFER_TEST_UPLOAD_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		require.NoError(t, err)
		return n
	}
	return 64 << 20
}

// asTheProxy sets Go's soft memory limit from the cgroup as the proxy does
// (pkg/memlimit), so a run under a memory limit collects as the pod would.
func asTheProxy(t *testing.T) {
	t.Helper()
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	if limit, ok := memlimit.Apply(); ok {
		t.Logf("soft memory limit %d bytes", limit)
	}
}

// allowInputs lets inputs up to limit be stored, keeping the 64 MiB
// in-memory budget of a live proxy.
func (f *jobFixture) allowInputs(limit int64) {
	f.p.jobs.cfg.MaxInputBytes = limit
	f.p.jobs.cfg.MaxBufferedInputBytes = defaultJobMaxBufferedInputBytes
	f.p.jobs.inputs = semaphore.NewWeighted(defaultJobMaxBufferedInputBytes)
}

// lowerSpoolThreshold makes small uploads take the spooled path.
func (f *jobFixture) lowerSpoolThreshold(n int64) { f.p.jobs.cfg.SpoolThreshold = n }

// submitJob sends r through the proxy's handler and returns the job's id.
func (f *jobFixture) submitJob(t *testing.T, r *http.Request) string {
	t.Helper()
	rec := httptest.NewRecorder()
	f.p.handler().ServeHTTP(rec, r)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var obj jobObject
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))
	require.NotEmpty(t, obj.ID)
	return obj.ID
}

var diarizeFields = [][2]string{{"model", "whisper"}, {"diarize", "true"}, {"language", "en"}}

// TestStreamedDiarizeJobAllocatesAConstant runs a diarize job over the spool
// threshold at two sizes. The upload is spooled at submission, stored from
// the file, and each step's body is written to a spool file and streamed, so
// what the job allocates is the same at both sizes and under jobAllocBound.
// Run under a memory limit with FLEXINFER_TEST_UPLOAD_BYTES=251658240, this is
// KT-JOBS-LARGE's 240 MiB job.
func TestStreamedDiarizeJobAllocatesAConstant(t *testing.T) {
	size := largeUploadBytes(t)
	asTheProxy(t)
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.drain.Store(true)
	f.allowInputs(size + 4096)

	run := func(size int64) *aiv1alpha2.InferenceJob {
		return f.runClaimedJob(t, f.submitJob(t, streamedUpload(t, diarizeFields, size)))
	}
	// Small jobs first pay for what the test's API client and the spool set
	// up once, on the buffered path and on the streamed one.
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, run(1<<10).Status.Phase)
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, run(f.p.jobs.cfg.SpoolThreshold+1).Status.Phase)

	var half, full *aiv1alpha2.InferenceJob
	allocHalf := allocatedDuring(func() { half = run(size / 2) })
	asrBefore, diarBefore := f.receivedBytes("whisper"), f.receivedBytes("pyannote-vii")
	allocFull := allocatedDuring(func() { full = run(size) })
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, half.Status.Phase, half.Status.Error)
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, full.Status.Phase, full.Status.Error)
	t.Logf("upload %d bytes: allocated %d bytes (%.3fx); at half the size %d bytes", size, allocFull,
		float64(allocFull)/float64(size), allocHalf)

	assert.Greater(t, f.receivedBytes("whisper")-asrBefore, size, "the ASR lane got the whole file")
	assert.Greater(t, f.receivedBytes("pyannote-vii")-diarBefore, size, "the diarization lane got the whole file")
	assert.Less(t, allocFull, uint64(jobAllocBound), "a streamed job allocates a constant")
	assert.Less(t, allocFull, allocHalf+uint64(size)/8, "what a job allocates does not grow with its upload")
	assert.Empty(t, spoolEntries(t, f), "every spool file is removed")
	assert.Zero(t, testutil.ToFloat64(jobsSpoolReservedBytes), "every spool reservation is given back")
}

// TestStreamedBackgroundJobAllocatesAConstant: a background transcription over
// the threshold is spooled, copied without its background field into a second
// spool file, stored, and forwarded from a third, all without holding it.
func TestStreamedBackgroundJobAllocatesAConstant(t *testing.T) {
	size := largeUploadBytes(t)
	asTheProxy(t)
	f := newDiarizeFixture(t, asrLaneModel(""))
	f.drain.Store(true)
	f.allowInputs(size + 4096)
	fields := [][2]string{{"model", "whisper"}, {"background", "true"}}
	run := func(size int64) *aiv1alpha2.InferenceJob {
		return f.runClaimedJob(t, f.submitJob(t, streamedUpload(t, fields, size)))
	}
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, run(f.p.jobs.cfg.SpoolThreshold+1).Status.Phase)

	before := f.receivedBytes("whisper")
	var j *aiv1alpha2.InferenceJob
	allocated := allocatedDuring(func() { j = run(size) })
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	t.Logf("upload %d bytes, allocated %d bytes (%.3fx)", size, allocated, float64(allocated)/float64(size))
	assert.Greater(t, f.receivedBytes("whisper")-before, size)
	assert.Less(t, allocated, uint64(jobAllocBound))
	assert.Empty(t, spoolEntries(t, f))
}

// TestTwoConcurrentLargeJobs submits two large diarize jobs at once and runs
// them together: each is a constant, and the two together are two. With
// FLEXINFER_TEST_UPLOAD_BYTES=57600044 under a memory limit, this is
// KT-JOBS-LARGE's pair of 30-minute meetings.
func TestTwoConcurrentLargeJobs(t *testing.T) {
	size := largeUploadBytes(t)
	asTheProxy(t)
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.drain.Store(true)
	f.allowInputs(size + 4096)
	require.Equal(t, aiv1alpha2.InferenceJobCompleted,
		f.runClaimedJob(t, f.submitJob(t, streamedUpload(t, diarizeFields, f.p.jobs.cfg.SpoolThreshold+1))).Status.Phase)

	ids := make([]string, 2)
	allocated := allocatedDuring(func() {
		var wg sync.WaitGroup
		for i := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ids[i] = f.submitJob(t, streamedUpload(t, diarizeFields, size))
			}()
		}
		wg.Wait()
		f.p.jobs.pass(context.Background())
		assert.Equal(t, 2, f.p.jobs.runningCount(), "both jobs run at once")
		deadline := time.Now().Add(120 * time.Second)
		for f.p.jobs.runningCount() > 0 {
			if time.Now().After(deadline) {
				t.Fatal("jobs still running")
			}
			time.Sleep(2 * time.Millisecond)
		}
	})
	for _, id := range ids {
		j := getJob(t, f, id)
		assert.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	}
	t.Logf("two uploads of %d bytes, allocated %d bytes (%.3fx of one)", size, allocated, float64(allocated)/float64(size))
	assert.Less(t, allocated, uint64(2*jobAllocBound))
	assert.Empty(t, spoolEntries(t, f))
	assert.Zero(t, testutil.ToFloat64(jobsSpoolReservedBytes))
}

// blockingLane answers the first request only once released, after reading
// its body, and every later one at once.
type blockingLane struct {
	srv      *httptest.Server
	arrived  chan struct{}
	release  chan struct{}
	requests atomic.Int32
}

func newBlockingLane(t *testing.T, reply string) *blockingLane {
	t.Helper()
	b := &blockingLane{arrived: make(chan struct{}, 8), release: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if b.requests.Add(1) == 1 {
			b.arrived <- struct{}{}
			select {
			case <-b.release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(func() {
		select {
		case <-b.release:
		default:
			close(b.release)
		}
		b.srv.Close()
	})
	return b
}

// TestSpoolFilesAreRemovedOnEveryPath: success is covered above; these are
// the other ways a request or an attempt ends.
func TestSpoolFilesAreRemovedOnEveryPath(t *testing.T) {
	const small = 8 << 10

	t.Run("a job that fails", func(t *testing.T) {
		f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
		f.lowerSpoolThreshold(1 << 10)
		f.drain.Store(true)
		f.statusFor.Store("whisper", http.StatusBadRequest)
		j := f.runClaimedJob(t, f.submitJob(t, streamedUpload(t, diarizeFields, small)))
		assert.Equal(t, aiv1alpha2.InferenceJobFailed, j.Status.Phase)
		assert.EqualValues(t, 1, f.requestCount("whisper"), "the step's body was streamed once")
		assert.Empty(t, spoolEntries(t, f))
	})

	t.Run("a job cancelled while its forward runs", func(t *testing.T) {
		f := newDiarizeFixture(t, asrLaneModel(""))
		f.lowerSpoolThreshold(1 << 10)
		lane := newBlockingLane(t, diarASRReply)
		f.p.directLoadTargets.Store("whisper", lane.srv.URL)
		id := f.submitJob(t, streamedUpload(t, [][2]string{{"model", "whisper"}, {"background", "true"}}, small))
		f.p.jobs.pass(context.Background())
		select {
		case <-lane.arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("the forward never reached the lane")
		}
		assert.NotEmpty(t, spoolEntries(t, f), "the input is spooled while it is forwarded")
		rec, _ := f.do(t, http.MethodPost, "/v1/jobs/"+id+"/cancel", nil, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		f.p.jobs.pass(context.Background())
		j := f.runClaimedJob(t, id)
		assert.Equal(t, aiv1alpha2.InferenceJobCancelled, j.Status.Phase)
		assert.Empty(t, spoolEntries(t, f))
		assert.Zero(t, testutil.ToFloat64(jobsSpoolReservedBytes))
	})

	t.Run("a submission over the input limit", func(t *testing.T) {
		f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
		f.lowerSpoolThreshold(1 << 10)
		f.allowInputs(4 << 10)
		for name, fields := range map[string][][2]string{
			"diarize":    diarizeFields,
			"background": {{"model", "whisper"}, {"background", "true"}},
		} {
			rec := httptest.NewRecorder()
			f.p.handler().ServeHTTP(rec, streamedUpload(t, fields, small))
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, name+": "+rec.Body.String())
			assert.Contains(t, rec.Body.String(), codeJobInputTooLarge)
			assert.Contains(t, rec.Body.String(), "FLEXINFER_JOBS_MAX_INPUT_BYTES")
		}
		assert.Equal(t, 0, f.jobCount(t))
		assert.Empty(t, spoolEntries(t, f))
	})

	t.Run("a client that leaves mid-upload", func(t *testing.T) {
		f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"))
		f.lowerSpoolThreshold(1 << 10)
		full, ct := multipartBody(t, map[string]string{"model": "whisper", "diarize": "true"}, "meeting.wav", make([]byte, small))
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(full[:len(full)/2])
			_ = pw.CloseWithError(io.ErrUnexpectedEOF)
		}()
		r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, pr)
		r.ContentLength = int64(len(full))
		r.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		f.p.handler().ServeHTTP(rec, r)
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		assert.Equal(t, 0, f.jobCount(t))
		assert.Empty(t, spoolEntries(t, f))
		assert.Zero(t, testutil.ToFloat64(jobsSpoolReservedBytes))
	})

	t.Run("an upload that is not a job", func(t *testing.T) {
		f := newDiarizeFixture(t, asrLaneModel(""))
		f.lowerSpoolThreshold(1 << 10)
		f.drain.Store(true)
		rec := httptest.NewRecorder()
		f.p.handler().ServeHTTP(rec, streamedUpload(t, [][2]string{{"model", "whisper"}}, small))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Empty(t, spoolEntries(t, f))
	})

	t.Run("files a killed runner left", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"flexinfer-job-upload-1", "flexinfer-job-step-2", "flexinfer-job-3", "keep.txt"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600))
		}
		f := newJobFixture(t)
		newJobRunner(f.p, JobsConfig{Enabled: true, Store: f.p.jobs.cfg.Store, SpoolDir: dir, PerModel: 1, MaxRunning: 1,
			PollInterval: time.Hour, MaxWait: time.Minute})
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "keep.txt", entries[0].Name())
	})
}

// TestSpoolBudget: spooled inputs keep within half the spool volume. A
// submission that finds no room takes the in-memory path of before, and a
// forward waits for room.
func TestSpoolBudget(t *testing.T) {
	f := newDiarizeFixture(t, asrLaneModel(""))
	f.lowerSpoolThreshold(1 << 10)
	f.drain.Store(true)
	f.p.jobs.cfg.SpoolBytes = 64 << 10
	f.p.jobs.spool = semaphore.NewWeighted(f.p.jobs.spoolBudget())

	hold, ok, err := f.p.jobs.reserveSpool(context.Background(), f.p.jobs.spoolBudget(), false)
	require.NoError(t, err)
	require.True(t, ok)
	fullBefore := testutil.ToFloat64(jobsSpoolFullTotal.WithLabelValues("submit"))
	id := f.submitJob(t, streamedUpload(t, [][2]string{{"model", "whisper"}, {"background", "true"}}, 8<<10))
	assert.InDelta(t, fullBefore+1, testutil.ToFloat64(jobsSpoolFullTotal.WithLabelValues("submit")), 0,
		"a full spool is counted and the upload is read into memory instead")

	f.p.jobs.pass(context.Background())
	time.Sleep(50 * time.Millisecond)
	assert.Zero(t, f.requestCount("whisper"), "the forward waits for room in the spool")
	assert.Equal(t, 1, f.p.jobs.runningCount())
	hold()
	j := f.runClaimedJob(t, id)
	assert.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	assert.EqualValues(t, 1, f.requestCount("whisper"))
	assert.Empty(t, spoolEntries(t, f))
	assert.Zero(t, testutil.ToFloat64(jobsSpoolReservedBytes))

	t.Run("the input limit must fit the spool", func(t *testing.T) {
		cfg := JobsConfig{Enabled: true, Store: f.p.jobs.cfg.Store, PerModel: 1, MaxRunning: 1, PollInterval: time.Second,
			MaxWait: time.Minute, SpoolBytes: 4 << 30, MaxInputBytes: 1 << 30}
		require.NoError(t, cfg.validate())
		cfg.MaxInputBytes = 1<<30 + 1
		assert.ErrorContains(t, cfg.validate(), "FLEXINFER_JOBS_SPOOL_BYTES")
	})
}

// failingThenOKLane answers its first request with status and every later one
// with reply, recording what each request carried.
type failingThenOKLane struct {
	srv     *httptest.Server
	mu      sync.Mutex
	lengths []int64
	models  []string
}

func newFailingThenOKLane(t *testing.T, status int, reply string) *failingThenOKLane {
	t.Helper()
	l := &failingThenOKLane{}
	l.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		l.mu.Lock()
		l.lengths = append(l.lengths, n)
		l.models = append(l.models, r.Header.Get("X-Model-ID"))
		first := len(l.lengths) == 1
		l.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":"model_cold_starting","message":"warming"}}`)
			return
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(l.srv.Close)
	return l
}

// TestStreamedForwardIsRetriedByTheRunner: a streamed forward that fails is
// not replayed inside the handler (its input is consumed); the runner waits
// and retries the job, which streams its input again from the store.
func TestStreamedForwardIsRetriedByTheRunner(t *testing.T) {
	previous := jobRetryMinWait
	jobRetryMinWait = 10 * time.Millisecond
	t.Cleanup(func() { jobRetryMinWait = previous })

	f := newDiarizeFixture(t, asrLaneModel(""))
	f.lowerSpoolThreshold(1 << 10)
	lane := newFailingThenOKLane(t, http.StatusServiceUnavailable, diarASRReply)
	f.p.directLoadTargets.Store("whisper", lane.srv.URL)

	id := f.submitJob(t, streamedUpload(t, [][2]string{{"model", "whisper"}, {"background", "true"}}, 8<<10))
	stored := storedBodyInput(getJob(t, f, id)).Bytes
	retries := jobsRetriesTotal.WithLabelValues("whisper", "model_cold_starting")
	before := testutil.ToFloat64(retries)
	j := f.runClaimedJob(t, id)
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	assert.InDelta(t, before+1, testutil.ToFloat64(retries), 0, "the runner retried the job once")
	assert.EqualValues(t, 1, j.Status.Attempts, "a retry is not a new claim")
	lane.mu.Lock()
	defer lane.mu.Unlock()
	assert.Equal(t, []int64{stored, stored}, lane.lengths, "each forward sent the whole stored input")
	assert.Equal(t, []string{"whisper", "whisper"}, lane.models, "a streamed forward names its model by header")
	assert.Empty(t, spoolEntries(t, f))
}

// TestStreamedForwardIsSentOnce: the handler's own retry after a dial-class
// failure replays a buffered body; a streamed one is sent once and the
// failure goes back to the runner.
func TestStreamedForwardIsSentOnce(t *testing.T) {
	t.Setenv(envMaxForwardAttempts, "3")
	var connections atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if connections.Add(1) == 1 {
			// A lane that dies after reading the request: EOF, retryable.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = io.WriteString(w, `{"text":"ok"}`)
	}))
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	require.NoError(t, err)

	newProxy := func() *Proxy {
		connections.Store(0)
		p := &Proxy{namespace: "default"}
		p.directLoadTargets.Store("whisper", srv.URL)
		// The handler retries on the lane's Service: point it at the server.
		p.proxyMap.Store(k8surl.ServiceURL("whisper", "default", 8000, true),
			proxyEntry{proxy: httputil.NewSingleHostReverseProxy(target), created: time.Now()})
		return p
	}
	payload := make([]byte, 32<<10)
	_, _ = rand.Read(payload)

	t.Run("buffered", func(t *testing.T) {
		p := newProxy()
		r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		p.forwardWithRetry(rec, r, "whisper", "whisper", 8000, payload, payload)
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.EqualValues(t, 2, connections.Load(), "the handler replayed the buffered body")
	})

	t.Run("streamed", func(t *testing.T) {
		p := newProxy()
		file, err := os.CreateTemp(t.TempDir(), "flexinfer-job-request-*")
		require.NoError(t, err)
		t.Cleanup(func() { _ = file.Close() })
		_, err = file.Write(payload)
		require.NoError(t, err)
		_, err = file.Seek(0, io.SeekStart)
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, nil)
		r.Body = &spooledBody{file: file, size: int64(len(payload))}
		r.ContentLength = int64(len(payload))
		rec := httptest.NewRecorder()
		p.forwardWithRetry(rec, r, "whisper", "whisper", 8000, nil, nil)
		assert.Equal(t, http.StatusBadGateway, rec.Code, "the failure goes back to the runner")
		assert.EqualValues(t, 1, connections.Load(), "a streamed body is sent once")
	})
}

// TestRequestsThatAreNotJobsReachTheLaneByteForByte: an upload over the spool
// threshold that is not a job is spooled to look for a job in, then read back
// into one buffer; the lane gets exactly the client's bytes, declared length
// or not, and no file is left.
func TestRequestsThatAreNotJobsReachTheLaneByteForByte(t *testing.T) {
	f := newDiarizeFixture(t, asrLaneModel(""))
	f.lowerSpoolThreshold(64 << 10)
	audio := make([]byte, 256<<10)
	_, _ = rand.Read(audio)
	body, ct := multipartBody(t, map[string]string{"model": "whisper", "language": "en"}, "meeting.wav", audio)

	for _, declared := range []bool{true, false} {
		t.Run("declared length "+strconv.FormatBool(declared), func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, io.MultiReader(bytes.NewReader(body)))
			r.ContentLength = -1
			if declared {
				r.ContentLength = int64(len(body))
			}
			r.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()
			f.p.handler().ServeHTTP(rec, r)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.JSONEq(t, diarASRReply, rec.Body.String())
			assert.Equal(t, body, <-f.bodies, "the lane gets the client's bytes")
			assert.Empty(t, spoolEntries(t, f))
		})
	}

	t.Run("a JSON request is not spooled", func(t *testing.T) {
		g := newJobFixture(t, readyLane("workhorse", "vllm", nil))
		g.lowerSpoolThreshold(16)
		sent := []byte(`{"model":"workhorse","messages":[{"role":"user","content":"a request well over sixteen bytes"}]}`)
		rec, _ := g.do(t, http.MethodPost, "/v1/chat/completions", bytes.NewReader(sent), nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		// Only the model name is rewritten, to the lane's backend name, as
		// for any JSON request.
		assert.JSONEq(t, `{"model":"/b","messages":[{"role":"user","content":"a request well over sixteen bytes"}]}`, string(<-g.bodies))
		assert.Empty(t, spoolEntries(t, g))
	})

	t.Run("an undeclared job upload is spooled past the threshold", func(t *testing.T) {
		f.drain.Store(true)
		t.Cleanup(func() { f.drain.Store(false) })
		r := streamedUpload(t, [][2]string{{"model", "whisper"}, {"background", "true"}}, 512<<10)
		r.ContentLength = -1
		j := f.runClaimedJob(t, f.submitJob(t, r))
		assert.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
		assert.Greater(t, storedBodyInput(j).Bytes, int64(512<<10))
		assert.Empty(t, spoolEntries(t, f))
	})
}

// TestStreamedTranscriptionFieldsAreStillChecked: a whispercpp lane refuses a
// field its server would ignore; a job's streamed input is checked from its
// file, and refused before anything is sent.
func TestStreamedTranscriptionFieldsAreStillChecked(t *testing.T) {
	f := newDiarizeFixture(t, asrLaneModel(""))
	f.lowerSpoolThreshold(1 << 10)
	id := f.submitJob(t, streamedUpload(t, [][2]string{{"model", "whisper"}, {"background", "true"}, {"hotwords", "flexinfer"}}, 8<<10))
	j := f.runClaimedJob(t, id)
	assert.Equal(t, aiv1alpha2.InferenceJobFailed, j.Status.Phase)
	require.NotNil(t, j.Status.Error)
	assert.EqualValues(t, http.StatusBadRequest, j.Status.Error.Status, j.Status.Error.Message)
	assert.Contains(t, j.Status.Error.Message, "hotwords")
	assert.Zero(t, f.requestCount("whisper"), "the lane is never called")
	assert.Empty(t, spoolEntries(t, f))
}

// TestSpoolCandidate: only bodies the routing path never reads whole are
// spooled: a multipart form, or another non-JSON body sent async. Any JSON
// type stays buffered, as loosely as the routing path matches JSON.
func TestSpoolCandidate(t *testing.T) {
	for _, c := range []struct {
		contentType string
		async, want bool
	}{
		{"multipart/form-data; boundary=x", false, true},
		{"multipart/form-data; boundary=x", true, true},
		{"audio/wav", true, true},
		{"audio/wav", false, false},
		{"application/json", true, false},
		{"application/json; charset=utf-8", true, false},
		{"application/x-ndjson", true, false},
		{"application/vnd.api+json", true, false},
	} {
		r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, nil)
		r.Header.Set("Content-Type", c.contentType)
		if c.async {
			r.Header.Set("Prefer", "respond-async")
		}
		assert.Equal(t, c.want, spoolCandidate(r), "%s async=%v", c.contentType, c.async)
	}
}
