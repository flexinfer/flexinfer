package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
)

// Large job inputs on disk (E6 of the December 2026 round, §6.5 of
// .loom/local/flexinfer/10-research-gfx1100-gfx906-december-round-2026-12-01.md).
//
// The 2026-12-01 fix held a job's upload in memory once: at submission, and
// again while each forward ran. A job input over FLEXINFER_JOBS_SPOOL_THRESHOLD_BYTES
// is now never held:
//
//   - Submission: the body is written to the jobs spool directory as it
//     arrives (spoolUpload), its form fields are read from the file, and the
//     job store takes it from there. A request over the threshold that turns
//     out not to be a job is read back into one buffer, as before, and the
//     file is removed before the request goes on.
//   - Forward: the runner copies the stored input (or, for a diarize step, the
//     step's re-encoded form) to a spool file and forwards it as a
//     spooledBody with X-Model-ID set, so no stage of the routing path reads it
//     whole (request_body.go). The handler sends it once; the runner retries
//     the job when the forward fails.
//
// JSON bodies are not spooled: the routing path rewrites them (model name,
// max_tokens, QoS priority) and so reads them whole. A stored JSON input stays
// capped at FLEXINFER_JOBS_MAX_BUFFERED_INPUT_BYTES, which is also the budget
// for the inputs forwards hold in memory at once (jobRunner.holdInput).
//
// Disk: the spool directory is an emptyDir whose sizeLimit evicts the pod
// when it is exceeded. FLEXINFER_JOBS_SPOOL_BYTES is that size; spooled inputs
// (uploads being submitted and inputs being forwarded) keep within half of it,
// leaving the other half to response spools. A submission that finds no room
// takes the in-memory path of before; a forward waits for room. Every spool
// file is removed when its request or attempt ends, and a starting runner
// removes what a killed one left (the emptyDir outlives a container restart).

const (
	// defaultJobSpoolThreshold is the default FLEXINFER_JOBS_SPOOL_THRESHOLD_BYTES.
	defaultJobSpoolThreshold = 16 << 20
	// defaultJobSpoolBytes is the default FLEXINFER_JOBS_SPOOL_BYTES, the
	// chart's default job-spool sizeLimit.
	defaultJobSpoolBytes = 4 << 30
	// defaultJobMaxBufferedInputBytes is the default
	// FLEXINFER_JOBS_MAX_BUFFERED_INPUT_BYTES: the 64 MiB that fits a 256Mi proxy.
	defaultJobMaxBufferedInputBytes = 64 << 20

	// jobSpoolPrefix starts the name of every file the jobs spool holds.
	jobSpoolPrefix = "flexinfer-job-"

	codeJobSpoolFull = "job_spool_full"
)

// spoolFile is a file in the jobs spool directory with the size and SHA-256
// of what was written to it, and the share of the disk budget it holds.
type spoolFile struct {
	file    *os.File
	size    int64
	hash    hash.Hash
	release func()
}

func (s *spoolFile) Write(p []byte) (int, error) {
	n, err := s.file.Write(p)
	s.hash.Write(p[:n])
	s.size += int64(n)
	return n, err
}

// sum is the hex SHA-256 of what was written.
func (s *spoolFile) sum() string { return hex.EncodeToString(s.hash.Sum(nil)) }

// section reads the file from its start, without moving its position.
func (s *spoolFile) section() *io.SectionReader { return io.NewSectionReader(s.file, 0, s.size) }

// body is the file as a forward's request body, sent from its start.
func (s *spoolFile) body() (*spooledBody, error) {
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("job spool: %w", err)
	}
	return &spooledBody{file: s.file, size: s.size}, nil
}

// remove deletes the file and gives back its disk budget. It is safe on a nil
// or removed file.
func (s *spoolFile) remove() {
	if s == nil || s.file == nil {
		return
	}
	_ = s.file.Close()
	_ = os.Remove(s.file.Name())
	s.file = nil
	if s.release != nil {
		s.release()
		s.release = nil
	}
}

// spoolBudget is the disk the jobs spool lets spooled inputs take at once.
func (r *jobRunner) spoolBudget() int64 { return r.cfg.SpoolBytes / 2 }

// reserveSpool takes n bytes of the spool budget and returns the release. A
// reservation larger than the budget takes all of it, so the largest input
// still runs, alone. With wait false it fails at once when there is no room.
func (r *jobRunner) reserveSpool(ctx context.Context, n int64, wait bool) (func(), bool, error) {
	if r.spool == nil || n <= 0 {
		return func() {}, true, nil
	}
	n = min(n, r.spoolBudget())
	if !wait {
		if !r.spool.TryAcquire(n) {
			return nil, false, nil
		}
	} else if err := r.spool.Acquire(ctx, n); err != nil {
		return nil, false, err
	}
	jobsSpoolReservedBytes.Add(float64(n))
	released := false
	return func() {
		if !released {
			released = true
			r.spool.Release(n)
			jobsSpoolReservedBytes.Sub(float64(n))
		}
	}, true, nil
}

// newSpoolFile creates an empty spool file named for kind that holds
// release's share of the budget.
func (r *jobRunner) newSpoolFile(kind string, release func()) (*spoolFile, error) {
	f, err := os.CreateTemp(r.cfg.SpoolDir, jobSpoolPrefix+kind+"-*")
	if err != nil {
		release()
		return nil, fmt.Errorf("job spool: %w", err)
	}
	return &spoolFile{file: f, hash: sha256.New(), release: release}, nil
}

// sweepSpool removes the spool files a previous process left in dir: the
// emptyDir outlives a container that was OOM-killed or restarted, and a file
// of an upload or attempt that process was in the middle of has no owner.
func sweepSpool(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), jobSpoolPrefix) {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			removed++
		}
	}
	if removed > 0 {
		slog.Info("job spool: removed files a previous run left", "dir", dir, "files", removed)
	}
}

// ── submission ───────────────────────────────────────────────────

// jsonContentType reports a body the routing path reads whole: any JSON
// type (application/json, +json, x-ndjson), matched as loosely as the routing
// path's own strings.Contains checks. Such a body is never spooled.
func jsonContentType(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "json")
}

// spoolCandidate reports a request whose body the job middleware spools when
// it is large: a multipart form (a transcription, an image edit), or any body
// but JSON when the request already asks to run as a job. JSON is never
// spooled (see the top of this file).
func spoolCandidate(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if jsonContentType(ct) {
		return false
	}
	mediaType, _, _ := mime.ParseMediaType(ct)
	return mediaType == "multipart/form-data" || prefersAsync(r)
}

// spoolReadLimit is the largest body the job middleware reads to look for a
// job in: a body over it takes the synchronous path.
func (r *jobRunner) spoolReadLimit() int64 {
	return max(int64(maxJobSubmitBytes), r.cfg.MaxInputBytes)
}

// spoolUpload writes r's body to a spool file when it is over the spool
// threshold and returns the file, which the caller removes once the request
// is done. It returns nil, leaving r.Body as before, for a body at or under
// the threshold (it is then buffered by the stage that reads it, as before),
// when the spool has no room, and when jobs are off. A body over the read
// limit is returned in the file with over set and r.Body reading it, from the
// file and then the connection, for the synchronous path.
func (p *Proxy) spoolUpload(r *http.Request) (up *spoolFile, over bool, err error) {
	jr := p.jobs
	if jr == nil || r.Body == nil || r.Body == http.NoBody || !spoolCandidate(r) {
		return nil, false, nil
	}
	threshold, limit := jr.cfg.SpoolThreshold, jr.spoolReadLimit()
	if r.ContentLength >= 0 && r.ContentLength <= threshold {
		return nil, false, nil
	}
	if r.ContentLength > limit {
		// Not a job by size; the synchronous path reads it as before.
		return nil, false, nil
	}
	reserve := r.ContentLength
	if reserve < 0 {
		// Undeclared: look at the first threshold bytes in memory, as the
		// buffered path would, and spool only what goes past them.
		if _, past, err := bufferRequestBodyUpTo(r, threshold); err != nil || !past {
			return nil, false, nil
		}
		reserve = limit + 1
	}
	release, ok, _ := jr.reserveSpool(r.Context(), reserve, false)
	if !ok {
		jobsSpoolFullTotal.WithLabelValues("submit").Inc()
		slog.Warn("job spool full; reading the upload into memory", "path", r.URL.Path,
			"bytes", r.ContentLength, "budget", jr.spoolBudget())
		return nil, false, nil
	}
	up, err = jr.newSpoolFile("upload", release)
	if err != nil {
		return nil, false, err
	}
	original := r.Body
	if _, err := io.Copy(up, io.LimitReader(original, limit+1)); err != nil {
		up.remove()
		return nil, false, fmt.Errorf("reading request body: %w", err)
	}
	if up.size > limit {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(up.section(), original), original}
		return up, true, nil
	}
	_ = original.Close()
	r.Body = http.NoBody
	r.ContentLength = up.size
	return up, false, nil
}

// handBack gives a spooled request that is not a job back to the synchronous
// path: its bytes are read into one buffer, which the stages after the job
// middleware share (request_body.go), and the file is removed before the
// request goes on. A body over the read limit already reads from the file and
// the connection; its file stays until the request is done.
func handBack(r *http.Request, up *spoolFile, over bool) error {
	if up == nil || over {
		return nil
	}
	data, err := readBody(up.section(), up.size)
	up.remove()
	if err != nil {
		return err
	}
	r.Body = newBufferedBody(data)
	r.ContentLength = int64(len(data))
	return nil
}

// spoolMultipartFields reads the form fields of a spooled multipart upload.
func spoolMultipartFields(up *spoolFile, boundary string) (map[string][]string, error) {
	return multipartFields(up.section(), boundary)
}

// stripSpooledBackground writes a spooled multipart upload without its
// "background" field to a second spool file; the first is removed. A spool
// with no room for the copy is errSpoolFull.
func (p *Proxy) stripSpooledBackground(ctx context.Context, up *spoolFile, boundary string) (*spoolFile, error) {
	release, ok, _ := p.jobs.reserveSpool(ctx, rewriteRoom(up.size, boundary, nil), false)
	if !ok {
		jobsSpoolFullTotal.WithLabelValues("submit").Inc()
		return nil, errSpoolFull
	}
	out, err := p.jobs.newSpoolFile("upload", release)
	if err != nil {
		return nil, err
	}
	if err := rewriteMultipartTo(out, up.section(), boundary, func(field string) bool { return field != "background" }, nil); err != nil {
		out.remove()
		return nil, fmt.Errorf("reading multipart body: %w", err)
	}
	up.remove()
	return out, nil
}

// errSpoolFull is a job submission the spool has no room for right now.
var errSpoolFull = errors.New("the proxy's job spool has no room for this upload now; retry shortly")

// ── forward ──────────────────────────────────────────────────────

// storedBodyInput is j's stored request body input, nil when the request is
// inline or in a ConfigMap or Secret.
func storedBodyInput(j *aiv1alpha2.InferenceJob) *aiv1alpha2.InferenceJobObject {
	for i := range j.Spec.InputRefs {
		if j.Spec.InputRefs[i].Name == jobStoredBodyInput {
			return &j.Spec.InputRefs[i]
		}
	}
	return nil
}

// streamsInput reports a job whose forward streams its stored input from the
// spool: a stored body over the spool threshold that is not JSON.
func (r *jobRunner) streamsInput(j *aiv1alpha2.InferenceJob) bool {
	in := storedBodyInput(j)
	if in == nil || in.Bytes <= r.cfg.SpoolThreshold {
		return false
	}
	return !jsonContentType(requestContentType(j))
}

// spoolStoredInput writes j's stored input to a spool file through encode
// (a plain copy, or a diarize step's re-encoded form) and returns it, ready to
// forward. It waits for room in the spool budget for room bytes. An error from
// the store is returned as is; an error encode makes of a readable input is
// returned as encodeErr.
func (r *jobRunner) spoolStoredInput(ctx context.Context, j *aiv1alpha2.InferenceJob, kind string, room int64,
	encode func(dst io.Writer, src io.Reader) error) (file *spoolFile, encodeErr, err error) {
	in := storedBodyInput(j)
	if in == nil {
		return nil, nil, errors.New("job has no stored request body")
	}
	release, _, err := r.reserveSpool(ctx, room, true)
	if err != nil {
		return nil, nil, err
	}
	file, err = r.newSpoolFile(kind, release)
	if err != nil {
		return nil, nil, err
	}
	rc, err := r.cfg.Store.Get(ctx, in.URI)
	if err != nil {
		file.remove()
		return nil, nil, fmt.Errorf("stored request body: %w", err)
	}
	defer func() { _ = rc.Close() }()
	src := &readErrRecorder{r: rc}
	if err := encode(file, src); err != nil {
		file.remove()
		if src.err != nil && !errors.Is(src.err, io.EOF) {
			return nil, nil, fmt.Errorf("reading the stored request: %w", src.err)
		}
		return nil, err, nil
	}
	dropSpoolCache(file.file)
	return file, nil, nil
}

// readErrRecorder remembers the error its reader returned, so a failed
// encode can tell a store read error from a malformed input.
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (e *readErrRecorder) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil {
		e.err = err
	}
	return n, err
}

// streamedAttempt forwards j's stored input from a spool file: one copy on
// disk for the length of the attempt, and nothing of it in memory.
func (r *jobRunner) streamedAttempt(ctx context.Context, j *aiv1alpha2.InferenceJob, progress *atomic.Int32) (*jobAttempt, error) {
	in := storedBodyInput(j)
	file, encodeErr, err := r.spoolStoredInput(ctx, j, "request", in.Bytes, func(dst io.Writer, src io.Reader) error {
		_, err := io.Copy(dst, src)
		return err
	})
	if err == nil && encodeErr != nil {
		err = encodeErr
	}
	if err != nil {
		return &jobAttempt{}, err
	}
	defer file.remove()
	if file.size != in.Bytes {
		return &jobAttempt{}, fmt.Errorf("stored request body is %d bytes, recorded as %d", file.size, in.Bytes)
	}
	body, err := file.body()
	if err != nil {
		return &jobAttempt{}, err
	}
	contentType := in.ContentType
	if contentType == "" {
		contentType = j.Spec.ContentType
	}
	return r.forward(ctx, j, jobForward{
		path: j.Spec.Path, contentType: contentType, body: body, model: j.Spec.Model, firstByte: jobProgressFirstByte,
	}, progress)
}
