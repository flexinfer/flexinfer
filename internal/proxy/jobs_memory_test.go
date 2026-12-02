package proxy

import (
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/memlimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// KT-DIAR window 2 (2026-12-01): a 57,600,044-byte diarize upload took the
// 256Mi proxy past its limit within two seconds of the claim, and every
// restart claimed the job again. These tests hold the two properties that
// were missing: an upload is in the proxy's memory once at a time, and a job
// whose runner keeps dying is given up.

// memoryTestUploadBytes is the upload size of the memory tests: 32 MiB, or
// FLEXINFER_TEST_UPLOAD_BYTES (the window's fixture is 57600044). It has to
// dwarf what the test's fake API client allocates per job (6 to 9 MB, measured
// 2026-12-01), which the bounds below leave room for.
func memoryTestUploadBytes(t *testing.T) int64 {
	t.Helper()
	if v := os.Getenv("FLEXINFER_TEST_UPLOAD_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		require.NoError(t, err)
		return n
	}
	return 32 << 20
}

// zeros is an endless reader of zero bytes.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

// streamedUpload is a multipart transcription request whose file is size zero
// bytes, generated as it is read: the test never holds the upload, so what the
// process allocates is what the proxy allocates. The length is declared, as a
// real client's is.
func streamedUpload(t *testing.T, fields [][2]string, size int64) *http.Request {
	t.Helper()
	return streamedUploadOf(t, fields, size, func() io.Reader { return zeros{} })
}

// streamedUploadOf is streamedUpload with the file's bytes from source, which
// must give the same bytes each time it is called (the length is counted on
// a first pass).
func streamedUploadOf(t *testing.T, fields [][2]string, size int64, source func() io.Reader) *http.Request {
	t.Helper()
	write := func(w io.Writer, boundary string) (string, error) {
		mw := multipart.NewWriter(w)
		if boundary != "" {
			if err := mw.SetBoundary(boundary); err != nil {
				return "", err
			}
		}
		for _, f := range fields {
			if err := mw.WriteField(f[0], f[1]); err != nil {
				return "", err
			}
		}
		fw, err := mw.CreateFormFile("file", "meeting.wav")
		if err != nil {
			return "", err
		}
		if _, err := io.CopyN(fw, source(), size); err != nil {
			return "", err
		}
		return mw.Boundary(), mw.Close()
	}
	var length countingWriter
	boundary, err := write(&length, "")
	require.NoError(t, err)
	pr, pw := io.Pipe()
	go func() {
		_, err := write(pw, boundary)
		_ = pw.CloseWithError(err)
	}()
	r := httptest.NewRequest(http.MethodPost, pathAudioTranscriptions, pr)
	r.ContentLength = length.n
	r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	return r
}

// allocatedDuring runs fn and returns the bytes the process allocated in it.
func allocatedDuring(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func (f *jobFixture) limitInputs(limit int64) {
	f.p.jobs.cfg.MaxInputBytes = limit
	f.p.jobs.cfg.MaxBufferedInputBytes = limit
	f.p.jobs.inputs = semaphore.NewWeighted(limit)
}

// runClaimedJob runs one runner pass, which claims the queued job id, and
// waits for its goroutine without touching the API. waitJob passes every
// 20 ms, and each pass allocates in the fake client: on a slow run (the race
// detector, a loaded runner) that dwarfed the upload and the allocation bound
// measured the wait instead of the job.
func (f *jobFixture) runClaimedJob(t *testing.T, id string) *aiv1alpha2.InferenceJob {
	t.Helper()
	f.p.jobs.pass(context.Background())
	deadline := time.Now().Add(60 * time.Second)
	for f.p.jobs.runningCount() > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("job %s still running", id)
		}
		time.Sleep(2 * time.Millisecond)
	}
	return getJob(t, f, id)
}

func (f *jobFixture) receivedBytes(name string) int64 {
	if n, ok := f.received.Load(name); ok {
		return n.(*atomic.Int64).Load()
	}
	return 0
}

func spoolEntries(t *testing.T, f *jobFixture) []string {
	t.Helper()
	entries, err := os.ReadDir(f.p.jobs.cfg.SpoolDir)
	require.NoError(t, err)
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestDiarizeJobHoldsItsUploadOnceAtATime runs a diarize job end to end and
// bounds what the proxy allocated for it: the upload once at submission and
// once per step (the proxy's handler reads a request body whole), three times
// in all. Before, the same job allocated the upload more than thirty times
// over and held five copies at once. Run under a memory limit with
// FLEXINFER_TEST_UPLOAD_BYTES=57600044, this is the window's job.
func TestDiarizeJobHoldsItsUploadOnceAtATime(t *testing.T) {
	size := memoryTestUploadBytes(t)
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	if limit, ok := memlimit.Apply(); ok {
		t.Logf("soft memory limit %d bytes", limit)
	}
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.drain.Store(true)
	f.limitInputs(max(size+4096, defaultJobMaxInputBytes))

	run := func(size int64) *aiv1alpha2.InferenceJob {
		rec := httptest.NewRecorder()
		f.p.handler().ServeHTTP(rec, streamedUpload(t, [][2]string{{"model", "whisper"}, {"diarize", "true"}, {"language", "en"}}, size))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var obj jobObject
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))
		return f.runClaimedJob(t, obj.ID)
	}
	// A first small job pays for what the test's API client sets up once.
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, run(1<<10).Status.Phase)
	asrBefore, diarBefore := f.receivedBytes("whisper"), f.receivedBytes("pyannote-vii")

	var j *aiv1alpha2.InferenceJob
	allocated := allocatedDuring(func() { j = run(size) })
	require.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase, j.Status.Error)
	t.Logf("upload %d bytes, allocated %d bytes (%.2fx)", size, allocated, float64(allocated)/float64(size))

	assert.Greater(t, f.receivedBytes("whisper")-asrBefore, size, "the ASR lane got the whole file")
	assert.Greater(t, f.receivedBytes("pyannote-vii")-diarBefore, size, "the diarization lane got the whole file")
	assert.Less(t, allocated, uint64(size)*7/2, "the upload is allocated three times: at submission and once per step")
	assert.Empty(t, spoolEntries(t, f), "the spooled request and both responses are removed")
}

// TestSynchronousUploadIsHeldOnce: a transcription that is not a job is read
// into memory once, by the stage that looks for a job in it, and the stages
// after it (model extraction, routing) take the same bytes.
func TestSynchronousUploadIsHeldOnce(t *testing.T) {
	size := memoryTestUploadBytes(t)
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.drain.Store(true)

	run := func(size int64) {
		rec := httptest.NewRecorder()
		f.p.handler().ServeHTTP(rec, streamedUpload(t, [][2]string{{"model", "whisper"}, {"language", "en"}}, size))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, diarASRReply, rec.Body.String())
	}
	run(1 << 10)
	before := f.receivedBytes("whisper")
	allocated := allocatedDuring(func() { run(size) })
	t.Logf("upload %d bytes, allocated %d bytes (%.2fx)", size, allocated, float64(allocated)/float64(size))
	assert.Greater(t, f.receivedBytes("whisper")-before, size)
	assert.Less(t, allocated, uint64(size)*5/4)
	assert.Equal(t, 0, f.jobCount(t))
}

func TestJobInputOverTheLimitIsRefused(t *testing.T) {
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	f.limitInputs(1 << 10)

	for name, fields := range map[string][][2]string{
		"diarize":    {{"model", "whisper"}, {"diarize", "true"}},
		"background": {{"model", "whisper"}, {"background", "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			f.p.handler().ServeHTTP(rec, streamedUpload(t, fields, 4<<10))
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), codeJobInputTooLarge)
			assert.Contains(t, rec.Body.String(), "FLEXINFER_JOBS_MAX_INPUT_BYTES")
			assert.Equal(t, 0, f.jobCount(t))
		})
	}
	assertNoUpstreamRequest(t, f)

	t.Run("an upload that is not a job is not limited", func(t *testing.T) {
		rec := httptest.NewRecorder()
		f.p.handler().ServeHTTP(rec, streamedUpload(t, [][2]string{{"model", "whisper"}}, 4<<10))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		<-f.bodies
	})

	t.Run("a job stored under a larger limit fails without a forward", func(t *testing.T) {
		big := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
		rec := httptest.NewRecorder()
		big.p.handler().ServeHTTP(rec, streamedUpload(t, [][2]string{{"model", "whisper"}, {"diarize", "true"}}, 4<<10))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var obj jobObject
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))
		big.limitInputs(1 << 10)
		j := big.waitJob(t, obj.ID)
		assert.Equal(t, aiv1alpha2.InferenceJobFailed, j.Status.Phase)
		require.NotNil(t, j.Status.Error)
		assert.Equal(t, codeJobInputTooLarge, j.Status.Error.Code)
		assertNoUpstreamRequest(t, big)
	})
}

// TestRunnerHoldsInputsWithinItsBudget: forwards whose inputs do not fit the
// budget together take turns, and a forward that stops waiting gives nothing
// back it did not take.
func TestRunnerHoldsInputsWithinItsBudget(t *testing.T) {
	f := newJobFixture(t, readyLane("whisper", "whispercpp", nil))
	f.limitInputs(100)
	r := f.p.jobs

	releaseFirst, err := r.holdInput(context.Background(), 60)
	require.NoError(t, err)
	releaseSmall, err := r.holdInput(context.Background(), 40)
	require.NoError(t, err, "inputs that fit together are held together")

	waited := make(chan func(), 1)
	go func() {
		release, err := r.holdInput(context.Background(), 60)
		if err == nil {
			waited <- release
		}
	}()
	select {
	case <-waited:
		t.Fatal("a second 60-byte input must wait for the first")
	case <-time.After(50 * time.Millisecond):
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = r.holdInput(ctx, 60)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "a cancelled job stops waiting")

	releaseFirst()
	select {
	case release := <-waited:
		release()
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting input never got the budget")
	}
	releaseSmall()

	release, err := r.holdInput(context.Background(), 1000)
	require.NoError(t, err, "an input over the budget takes all of it instead of waiting for ever")
	release()
	release, err = r.holdInput(context.Background(), 0)
	require.NoError(t, err)
	release()
}

// orphanedJob is a job its runner was claimed claims times and then lost:
// in progress, with a heartbeat age old.
func orphanedJob(t *testing.T, f *jobFixture, name, runner string, claims int32, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	job := &aiv1alpha2.InferenceJob{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: aiv1alpha2.InferenceJobSpec{Model: "workhorse", Path: "/v1/chat/completions",
			Request: &apiextensionsv1.JSON{Raw: []byte(`{"model":"workhorse","messages":[]}`)}},
	}
	require.NoError(t, f.client.Create(ctx, job))
	beat := metav1.NewTime(time.Now().Add(-age))
	job.Status = aiv1alpha2.InferenceJobStatus{Phase: aiv1alpha2.InferenceJobInProgress, Runner: runner, HeartbeatAt: &beat, Attempts: claims}
	require.NoError(t, f.client.Status().Update(ctx, job))
}

func getJob(t *testing.T, f *jobFixture, name string) *aiv1alpha2.InferenceJob {
	t.Helper()
	j := &aiv1alpha2.InferenceJob{}
	require.NoError(t, f.client.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, j))
	return j
}

// TestJobThatKeepsLosingItsRunnerIsGivenUp is the crash loop of 2026-12-01:
// the proxy restarted under its own pod name, found its job in progress with
// no goroutine running it, and claimed it again at once, three times in 90 s.
func TestJobThatKeepsLosingItsRunnerIsGivenUp(t *testing.T) {
	t.Run("a restarted runner leaves its lost job alone at first", func(t *testing.T) {
		f := newJobFixture(t, readyLane("workhorse", "vllm", nil))
		orphanedJob(t, f, "job-lost", "proxy-a", 1, 2*time.Second)
		f.p.jobs.pass(context.Background())
		j := getJob(t, f, "job-lost")
		assert.Equal(t, aiv1alpha2.InferenceJobInProgress, j.Status.Phase)
		assert.EqualValues(t, 1, j.Status.Attempts, "not claimed again two seconds after its last heartbeat")
		assert.Zero(t, f.requestCount("workhorse"))
	})

	t.Run("it is claimed again once the wait is over, and the wait doubles", func(t *testing.T) {
		f := newJobFixture(t, readyLane("workhorse", "vllm", nil))
		orphanedJob(t, f, "job-once", "proxy-a", 1, jobLostRunnerWait+time.Second)
		orphanedJob(t, f, "job-twice", "proxy-a", 2, jobLostRunnerWait+time.Second)
		j := f.waitJob(t, "job-once")
		assert.Equal(t, aiv1alpha2.InferenceJobCompleted, j.Status.Phase)
		assert.EqualValues(t, 2, j.Status.Attempts)
		twice := getJob(t, f, "job-twice")
		assert.Equal(t, aiv1alpha2.InferenceJobInProgress, twice.Status.Phase, "a second loss waits twice as long")
		assert.EqualValues(t, 2, twice.Status.Attempts)
	})

	t.Run("the third loss fails it without running it", func(t *testing.T) {
		f := newJobFixture(t, readyLane("workhorse", "vllm", nil))
		orphanedJob(t, f, "job-poison", "proxy-a", jobMaxClaims, time.Second)
		f.p.jobs.pass(context.Background())
		j := getJob(t, f, "job-poison")
		assert.Equal(t, aiv1alpha2.InferenceJobFailed, j.Status.Phase)
		require.NotNil(t, j.Status.Error)
		assert.Equal(t, codeJobRunnerLost, j.Status.Error.Code)
		assert.Contains(t, j.Status.Error.Message, "proxy-a")
		assert.NotNil(t, j.Status.CompletedAt)
		assert.Zero(t, f.requestCount("workhorse"), "the lane is never called")
	})

	t.Run("a cancel still ends a lost job at once", func(t *testing.T) {
		f := newJobFixture(t, readyLane("workhorse", "vllm", nil))
		orphanedJob(t, f, "job-cancel", "proxy-a", 1, time.Second)
		j := getJob(t, f, "job-cancel")
		j.Spec.Cancel = true
		require.NoError(t, f.client.Update(context.Background(), j))
		f.p.jobs.pass(context.Background())
		assert.Equal(t, aiv1alpha2.InferenceJobCancelled, getJob(t, f, "job-cancel").Status.Phase)
	})
}

func TestLostRunnerWait(t *testing.T) {
	assert.Equal(t, time.Duration(0), lostRunnerWait(0))
	assert.Equal(t, jobLostRunnerWait, lostRunnerWait(1))
	assert.Equal(t, 2*jobLostRunnerWait, lostRunnerWait(2))
	assert.Equal(t, 64*jobLostRunnerWait, lostRunnerWait(40), "the doubling stops")
}
