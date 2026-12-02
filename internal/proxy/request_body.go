package proxy

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
)

// A request body is read into memory once. Job detection (jobs.go,
// jobs_diarize.go), model extraction from a multipart form (resolver.go) and
// routing (routing.go) each need the whole body; each used to io.ReadAll its
// own copy, so one synchronous transcription upload was held up to six times
// and a 57.6 MB diarize job took a 256Mi proxy past its limit on 2026-12-01.
// The first stage now reads the body into a bufferedBody and the later ones
// take the same bytes. A job's input over the spool threshold is never held:
// its forward sends a spooledBody from disk (jobs_spool.go).

// maxPresizedBodyBytes is the largest declared Content-Length a read
// allocates up front. A larger or undeclared body grows as it arrives.
const maxPresizedBodyBytes = 256 << 20

// bufferedBody is a request body held in memory, readable from its start.
type bufferedBody struct {
	*bytes.Reader
	data []byte
}

func newBufferedBody(data []byte) *bufferedBody {
	return &bufferedBody{Reader: bytes.NewReader(data), data: data}
}

func (*bufferedBody) Close() error { return nil }

// unread reports that nothing has been read from the body yet.
func (b *bufferedBody) unread() bool { return b.Len() == len(b.data) }

// buffered returns the bytes of a body an earlier stage already holds.
func buffered(r *http.Request) ([]byte, bool) {
	if b, ok := r.Body.(*bufferedBody); ok && b.unread() {
		return b.data, true
	}
	return nil, false
}

// readBody reads all of body. A declared size allocates the result once
// instead of growing it; the result is what io.ReadAll would return.
func readBody(body io.Reader, size int64) ([]byte, error) {
	if size <= 0 || size > maxPresizedBodyBytes {
		return io.ReadAll(body)
	}
	buf := make([]byte, size)
	n := 0
	for n < len(buf) {
		m, err := body.Read(buf[n:])
		n += m
		if err == io.EOF {
			return buf[:n], nil
		}
		if err != nil {
			return buf[:n], err
		}
	}
	// The declared size is in; a well-formed body ends here.
	rest, err := io.ReadAll(body)
	return append(buf, rest...), err
}

// spooledBody is a job's stored request sent from a file in the jobs spool
// directory (jobs_spool.go), for inputs over the spool threshold. No stage of
// the routing path reads it whole: bufferRequestBody refuses it, a field check
// reads its form through fields (ReadAt, which leaves the send position
// alone), and the forward sends it once. It is never replayed inside the
// handler; the job runner retries the job instead. Close leaves the file to
// the runner, which removes it after the forward.
type spooledBody struct {
	file *os.File
	size int64
}

func (b *spooledBody) Read(p []byte) (int, error) { return b.file.Read(p) }

func (*spooledBody) Close() error { return nil }

// section reads the whole body from its start without moving the position
// the forward sends from.
func (b *spooledBody) section() *io.SectionReader { return io.NewSectionReader(b.file, 0, b.size) }

// fields reads the body's form fields without moving the position the
// forward sends from, then drops the file from the page cache. The field
// check reads the whole file (the multipart reader scans the file part to
// reach the fields after it) and the forward reads it again; on real audio
// both passes read unaligned, so each marks every page accessed, and the
// second marking moved the whole input to the active list, which a pod's
// working set counts: 203 MiB of a 240 MiB input for the length of its
// whisper.cpp forward on 2026-12-02 (KT-JOBS-LARGE). Dropped here, the
// forward is the pages' only read and they stay inactive.
func (b *spooledBody) fields(boundary string) (map[string][]string, error) {
	fields, err := multipartFields(b.section(), boundary)
	dropSpoolCache(b.file)
	return fields, err
}

// streamedBody returns r's body when it is a job's spooled input.
func streamedBody(r *http.Request) (*spooledBody, bool) {
	b, ok := r.Body.(*spooledBody)
	return b, ok
}

// errBodyStreamed is what bufferRequestBody returns for a spooled body: the
// stage takes its no-body branch instead of reading the input whole.
var errBodyStreamed = errors.New("request body is a job input streamed from the spool; it is not buffered")

// bufferRequestBody returns r's whole body and leaves r.Body at its start for
// the next reader. A body an earlier stage buffered is returned as is. The
// bytes are shared with every later stage: callers must not modify them. On a
// read error r.Body is left consumed, as after a failed io.ReadAll. A job's
// spooled input is not read: it returns errBodyStreamed.
func bufferRequestBody(r *http.Request) ([]byte, error) {
	if data, ok := buffered(r); ok {
		return data, nil
	}
	if _, ok := streamedBody(r); ok {
		return nil, errBodyStreamed
	}
	original := r.Body
	data, err := readBody(original, r.ContentLength)
	if err != nil {
		return nil, err
	}
	_ = original.Close()
	r.Body = newBufferedBody(data)
	r.ContentLength = int64(len(data))
	return data, nil
}

// bufferRequestBodyUpTo is bufferRequestBody for a body that may be too large
// to hold: over reports a body longer than limit, which is left unread when
// its length was declared and otherwise readable from its start, unbuffered.
// A read error also leaves r.Body readable from its start and unbuffered, so
// the next reader meets the same error.
func bufferRequestBodyUpTo(r *http.Request, limit int64) (data []byte, over bool, err error) {
	if data, ok := buffered(r); ok {
		return data, int64(len(data)) > limit, nil
	}
	if _, ok := streamedBody(r); ok {
		return nil, false, errBodyStreamed
	}
	if r.ContentLength > limit {
		return nil, true, nil
	}
	original := r.Body
	data, err = readBody(io.LimitReader(original, limit+1), r.ContentLength)
	over = int64(len(data)) > limit
	if over || err != nil {
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(data), original), original}
		return nil, over, err
	}
	r.Body = newBufferedBody(data)
	r.ContentLength = int64(len(data))
	return data, false, nil
}
