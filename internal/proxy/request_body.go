package proxy

import (
	"bytes"
	"io"
	"net/http"
)

// A request body is read into memory once. Job detection (jobs.go,
// jobs_diarize.go), model extraction from a multipart form (resolver.go) and
// routing (routing.go) each need the whole body; each used to io.ReadAll its
// own copy, so one synchronous transcription upload was held up to six times
// and a 57.6 MB diarize job took a 256Mi proxy past its limit on 2026-12-01.
// The first stage now reads the body into a bufferedBody and the later ones
// take the same bytes.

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

// bufferRequestBody returns r's whole body and leaves r.Body at its start for
// the next reader. A body an earlier stage buffered is returned as is. The
// bytes are shared with every later stage: callers must not modify them. On a
// read error r.Body is left consumed, as after a failed io.ReadAll.
func bufferRequestBody(r *http.Request) ([]byte, error) {
	if data, ok := buffered(r); ok {
		return data, nil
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
