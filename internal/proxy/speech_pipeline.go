package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flexinfer/flexinfer/pkg/validation"
)

// The speech pipeline of one request: generate, decode, write.
//
// Each segment of the input is one streamed /v1/completions forward to the
// speech lane. Its tokens become frames in a queue; the handler goroutine
// takes frames from the queues in order, decodes them a chunk at a time on the
// snac lane and writes the samples out.
//
// A chunk is decoded with frames of context on both sides and the context is
// cut off again: the SNAC decoder is convolutional, and a chunk decoded alone
// clicks at its edges. With 3 frames before and 2 after, the result is within
// -69 dB of decoding the utterance whole (matrix row gfx906-tts-stream-2026-12-01).
// The 2 frames after are 171 ms of look-ahead, paid once per segment.
//
// How many frames go into a chunk follows the lead: the audio already written
// minus the time since the first byte, which is how far ahead of a listener
// who plays as it arrives the stream is. Below speechTargetLead every decode
// takes whatever is ready, so nothing waits. Above it, the spare lead is spent
// on waiting for a larger chunk, which costs fewer decode calls.

const (
	// speechFirstChunkFrames is the first chunk of a response: first audio
	// needs this many frames plus the look-ahead. It is also the audio a
	// listener holds while the second chunk is decoded. Replaying a live
	// lane's tokens at its 98.7 tokens/s against the decoder on the Radeon VII
	// node's CPU (2026-12-01), 2 frames gave first audio at 0.51 s with the
	// lead between -12 and +60 ms (an underrun in 2 of 3 runs); 3 frames gave
	// 0.62 s and +109 to +149 ms, with none in 4.
	speechFirstChunkFrames = 3
	// speechMaxChunkFrames bounds a chunk (about 1 s of audio).
	speechMaxChunkFrames = 12
	speechLeftContext    = 3
	speechRightContext   = 2
	// speechTargetLead is the lead kept in hand before chunks grow.
	speechTargetLead = 500 * time.Millisecond

	speechFrameBytes = speechFrameSamples * 2
	// speechErrorBodyLimit bounds a lane's error body kept for the caller.
	speechErrorBodyLimit = 64 << 10

	trailerSpeechAudioSeconds = "X-FlexInfer-Speech-Audio-Seconds"
	trailerSpeechRTF          = "X-FlexInfer-Speech-Realtime-Factor"
	trailerSpeechFirstAudioMs = "X-FlexInfer-Speech-First-Audio-Ms"
	trailerSpeechMinLeadMs    = "X-FlexInfer-Speech-Min-Lead-Ms"
	trailerSpeechUnderruns    = "X-FlexInfer-Speech-Underruns"
	trailerSpeechDecodeMs     = "X-FlexInfer-Speech-Decode-Ms"
	// trailerSpeechModels lists the token lanes whose audio was written, in
	// the order they were first played (more than one only when the
	// segments were placed over a label's copies, speech_spread.go).
	trailerSpeechModels = "X-FlexInfer-Speech-Models"
)

var speechTrailers = []string{
	trailerSpeechAudioSeconds, trailerSpeechRTF, trailerSpeechFirstAudioMs,
	trailerSpeechMinLeadMs, trailerSpeechUnderruns, trailerSpeechDecodeMs, trailerSpeechModels,
}

// Sampling of the Orpheus reference; a repeat penalty of at least 1.1 is what
// keeps the model from looping.
const (
	orpheusTemperature   = 0.6
	orpheusTopP          = 0.9
	orpheusRepeatPenalty = 1.1
)

// speechFailure is why a pipeline stopped. A lane's own answer (status,
// header, body) is handed to the caller unchanged; anything else is an error
// this pipeline raises.
type speechFailure struct {
	status  int
	header  http.Header
	body    []byte
	code    string
	message string
}

func (f *speechFailure) Error() string {
	if f.message != "" {
		return f.message
	}
	return fmt.Sprintf("lane answered %d", f.status)
}

// speechQueue holds one segment's frames as they are generated.
type speechQueue struct {
	mu         sync.Mutex
	frames     []orpheusFrame
	done       bool
	fail       *speechFailure
	activation string
	// lane is the token lane generating the segment.
	lane    string
	changed chan struct{}
}

func newSpeechQueue() *speechQueue {
	return &speechQueue{changed: make(chan struct{}, 1)}
}

func (q *speechQueue) signal() {
	select {
	case q.changed <- struct{}{}:
	default:
	}
}

// begin records the lane a generation of the segment is sent to. A segment
// tried again on another lane has no frames, and the first lane's activation
// is not the one that served it.
func (q *speechQueue) begin(lane string) {
	q.mu.Lock()
	q.lane, q.activation = lane, ""
	q.mu.Unlock()
}

func (q *speechQueue) generatedBy() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.lane
}

func (q *speechQueue) frameCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames)
}

func (q *speechQueue) push(frames []orpheusFrame) {
	if len(frames) == 0 {
		return
	}
	q.mu.Lock()
	q.frames = append(q.frames, frames...)
	q.mu.Unlock()
	q.signal()
}

// finish ends the segment; fail is nil for a stream that ended normally.
func (q *speechQueue) finish(fail *speechFailure) {
	q.mu.Lock()
	if !q.done {
		q.done, q.fail = true, fail
	}
	q.mu.Unlock()
	q.signal()
}

// wait blocks until the queue holds at least need frames or the segment has
// ended, and returns the frame count and whether it ended.
func (q *speechQueue) wait(ctx context.Context, need int) (int, bool, error) {
	for {
		q.mu.Lock()
		n, done := len(q.frames), q.done
		q.mu.Unlock()
		if n >= need || done {
			return n, done, nil
		}
		select {
		case <-q.changed:
		case <-ctx.Done():
			return n, done, ctx.Err()
		}
	}
}

func (q *speechQueue) slice(lo, hi int) []orpheusFrame {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]orpheusFrame(nil), q.frames[lo:hi]...)
}

func (q *speechQueue) failure() *speechFailure {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.fail
}

// speechTokenSink is the ResponseWriter of a segment's completion forward. It
// reads the lane's event stream as it is written and queues the frames.
type speechTokenSink struct {
	header  http.Header
	status  int
	q       *speechQueue
	parser  orpheusParser
	line    []byte
	errBody bytes.Buffer
	// streamErr is an error event the lane sent inside a 200 stream.
	streamErr string
}

func (k *speechTokenSink) Header() http.Header { return k.header }

func (k *speechTokenSink) WriteHeader(status int) {
	if k.status != 0 {
		return
	}
	k.status = status
	if v := k.header.Get(headerActivation); v != "" {
		k.q.mu.Lock()
		k.q.activation = v
		k.q.mu.Unlock()
	}
}

// Flush lets the forward flush after each event.
func (k *speechTokenSink) Flush() {}

func (k *speechTokenSink) Write(b []byte) (int, error) {
	if k.status == 0 {
		k.WriteHeader(http.StatusOK)
	}
	if k.status != http.StatusOK {
		if room := speechErrorBodyLimit - k.errBody.Len(); room > 0 {
			k.errBody.Write(b[:min(len(b), room)])
		}
		return len(b), nil
	}
	k.line = append(k.line, b...)
	for {
		i := bytes.IndexByte(k.line, '\n')
		if i < 0 {
			break
		}
		k.event(bytes.TrimSpace(k.line[:i]))
		k.line = k.line[i+1:]
	}
	if len(k.line) == 0 {
		k.line = nil
	}
	return len(b), nil
}

// event handles one line of the stream.
func (k *speechTokenSink) event(line []byte) {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || payload[0] != '{' {
		return // [DONE]
	}
	var ev struct {
		Choices []struct {
			Text string `json:"text"`
		} `json:"choices"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}
	if len(ev.Error) > 0 && !isJSONNull(ev.Error) && k.streamErr == "" {
		k.streamErr = string(ev.Error)
	}
	for _, c := range ev.Choices {
		k.q.push(k.parser.feed(c.Text))
	}
}

// result reads the end of the stream once the forward has returned: nil for
// a stream that ended normally, else why the segment failed.
func (k *speechTokenSink) result(ctx context.Context, panicked bool) *speechFailure {
	if len(k.line) > 0 {
		k.event(bytes.TrimSpace(k.line))
		k.line = nil
	}
	switch {
	case k.status == http.StatusOK && k.streamErr != "":
		return &speechFailure{status: http.StatusBadGateway, code: codeSpeechBadLaneResponse,
			message: "speech lane reported an error while generating: " + k.streamErr}
	case k.status == http.StatusOK && panicked:
		return &speechFailure{status: http.StatusBadGateway, code: codeSpeechBadLaneResponse,
			message: "speech lane's token stream was cut short"}
	case k.status == http.StatusOK:
		return nil
	case k.status == 0:
		msg := "the proxy wrote no response for the speech lane"
		if err := ctx.Err(); err != nil {
			msg = "speech request ended: " + err.Error()
		}
		return &speechFailure{status: http.StatusBadGateway, code: "no_response", message: msg}
	default:
		return &speechFailure{status: k.status, header: k.header, body: bytes.Clone(k.errBody.Bytes())}
	}
}

// speechRun is one request's pipeline. Everything below `dispatch` belongs to
// the handler goroutine.
type speechRun struct {
	p         *Proxy
	caller    *http.Request
	requestID string
	lane      string
	decoder   string
	voice     string
	format    string
	segments  []string
	parallel  int
	dispatch  http.HandlerFunc
	// spread is where segments after the first may go; nil keeps them all on
	// lane (speech_spread.go).
	spread *speechPlacement

	began        time.Time
	started      bool
	firstAudio   time.Time
	samples      int64
	leadSeen     bool
	minLead      time.Duration
	underruns    int
	decodeCalls  int
	decodeTime   time.Duration
	framesPlayed int
	// lanes are the token lanes whose audio was written, in first-played order.
	lanes []string
}

// serve runs the pipeline and writes the response.
func (s *speechRun) serve(w http.ResponseWriter) {
	s.began = time.Now()
	ctx, cancel := context.WithCancel(s.caller.Context())
	queues := make([]*speechQueue, len(s.segments))
	for i := range queues {
		queues[i] = newSpeechQueue()
	}
	var generators sync.WaitGroup
	generators.Add(1)
	go func() {
		defer generators.Done()
		s.generateAll(ctx, queues)
	}()
	err := s.play(ctx, w, queues)
	cancel()
	generators.Wait()
	s.finish(w, err)
}

// generateAll starts the segments in order, at most s.parallel at a time. A
// segment's slot frees when its generation ends, not when it has been played,
// so the lane never idles between segments.
func (s *speechRun) generateAll(ctx context.Context, queues []*speechQueue) {
	slots := make(chan struct{}, max(s.parallel, 1))
	var running sync.WaitGroup
	defer running.Wait()
	for i, q := range queues {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			for _, rest := range queues[i:] {
				rest.finish(&speechFailure{status: http.StatusBadGateway, code: "no_response",
					message: "speech request ended: " + ctx.Err().Error()})
			}
			return
		}
		// A segment is placed once its slot is free, so the pick sees the
		// segments still generating on their lanes.
		lane := s.segmentLane(ctx, i)
		running.Add(1)
		go func() {
			defer running.Done()
			defer func() { <-slots }()
			s.generate(ctx, i, q, lane)
		}()
	}
}

// generate runs one segment's completion on lane and feeds q. When the
// segments are spread and lane fails before the segment's first frame, the
// segment is tried once more on another member (speech_spread.go).
func (s *speechRun) generate(ctx context.Context, index int, q *speechQueue, lane string) {
	text := s.segments[index]
	var tried []string
	for attempt := 0; ; attempt++ {
		tried = append(tried, lane)
		// Only the lane differs between attempts: the prompt and sampling are
		// the same on every copy.
		body, err := json.Marshal(map[string]any{
			"model":          lane,
			"prompt":         orpheusPrompt(s.voice, text),
			"max_tokens":     orpheusMaxTokens(text),
			"temperature":    orpheusTemperature,
			"top_p":          orpheusTopP,
			"repeat_penalty": orpheusRepeatPenalty,
			"stop":           []string{orpheusEndOfSpeechStr},
			"stream":         true,
		})
		if err != nil {
			q.finish(&speechFailure{status: http.StatusInternalServerError, code: validation.CodeServerError,
				message: "encoding the speech lane request: " + err.Error()})
			return
		}
		q.begin(lane)
		step := "tts" + strconv.Itoa(index)
		if attempt > 0 {
			step += "r" + strconv.Itoa(attempt)
		}
		sink := &speechTokenSink{header: http.Header{}, q: q}
		panicked := s.forward(ctx, pathCompletions, body, sink, step)
		fail := sink.result(ctx, panicked)
		if fail != nil && attempt+1 < speechSegmentAttempts && s.spread != nil && sink.retryable(ctx, panicked) {
			if next, ok := s.place(ctx, tried); ok {
				slog.Info("speech segment failed before its first frame: trying another lane",
					"request_id", s.requestID, "segment", index, "lane", lane, "next", next, "error", fail.Error())
				lane = next
				continue
			}
		}
		q.finish(fail)
		return
	}
}

// forward sends one request through the proxy's own handler as the caller:
// their headers (auth, QoS class, Prefer) with the lane's path and body. The
// token forwards run off the handler goroutine, where net/http recovers
// nothing, so a panic is recovered here: http.ErrAbortHandler (the reverse
// proxy's answer to a stream cut short) quietly, anything else with a stack.
func (s *speechRun) forward(ctx context.Context, path string, body []byte, w http.ResponseWriter, step string) (panicked bool) {
	req := s.caller.Clone(ctx)
	req.Method = http.MethodPost
	req.URL.Path = path
	req.URL.RawPath = ""
	req.URL.RawQuery = ""
	req.RequestURI = ""
	req.Body = newBufferedBody(body)
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-ID", s.requestID+"-"+step)
	// The body names the lane; a header meant for the speech request must
	// not route the decode forward too.
	for _, h := range []string{"Content-Length", "Content-Encoding", "X-Model-ID", "Accept", "Accept-Encoding"} {
		req.Header.Del(h)
	}
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		panicked = true
		if v == http.ErrAbortHandler { //nolint:errorlint // net/http compares the sentinel the same way
			slog.Debug("speech forward aborted", "path", path, "request_id", s.requestID)
			return
		}
		slog.Error("panic serving a speech forward", "path", path, "request_id", s.requestID,
			"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
	}()
	s.dispatch(w, req)
	return false
}

// play decodes the queues in order and writes the audio.
func (s *speechRun) play(ctx context.Context, w http.ResponseWriter, queues []*speechQueue) error {
	for index, q := range queues {
		decoded := 0
		for {
			n, done, err := q.wait(ctx, decoded+s.chunkWant()+speechRightContext)
			if err != nil {
				return err
			}
			ready := n - decoded
			if !done {
				ready -= speechRightContext
			}
			if ready <= 0 {
				if done {
					break
				}
				continue
			}
			take := min(ready, speechMaxChunkFrames)
			lo := max(decoded-speechLeftContext, 0)
			hi := min(decoded+take+speechRightContext, n)
			pcm, err := s.decode(ctx, q.slice(lo, hi))
			if err != nil {
				return err
			}
			from := (decoded - lo) * speechFrameBytes
			if err := s.write(w, q, pcm[from:from+take*speechFrameBytes]); err != nil {
				return err
			}
			decoded += take
		}
		s.framesPlayed += decoded
		if decoded > 0 {
			if lane := q.generatedBy(); !containsString(s.lanes, lane) {
				s.lanes = append(s.lanes, lane)
			}
		}
		if fail := q.failure(); fail != nil {
			return fail
		}
		slog.Debug("speech segment played", "request_id", s.requestID, "segment", index, "frames", decoded)
	}
	return nil
}

// chunkWant is how many frames to gather before the next decode.
func (s *speechRun) chunkWant() int {
	if !s.started {
		return speechFirstChunkFrames
	}
	spare := s.lead(time.Now()) - speechTargetLead
	if spare <= 0 {
		return 1
	}
	return min(speechMaxChunkFrames, 1+int(spare.Seconds()/speechFrameSeconds))
}

// lead is the audio written minus the time since the first byte.
func (s *speechRun) lead(now time.Time) time.Duration {
	audio := time.Duration(s.samples) * time.Second / speechSampleRate
	return audio - now.Sub(s.firstAudio)
}

// decode sends frames to the snac lane and returns their samples.
func (s *speechRun) decode(ctx context.Context, frames []orpheusFrame) ([]byte, error) {
	body, err := json.Marshal(map[string]any{"model": s.decoder, "frames": snacDecodeFrames(frames)})
	if err != nil {
		return nil, &speechFailure{status: http.StatusInternalServerError, code: validation.CodeServerError,
			message: "encoding the decode request: " + err.Error()}
	}
	buf := &bufferedResponse{header: http.Header{}}
	began := time.Now()
	panicked := s.forward(ctx, pathAudioDecode, body, buf, "snac"+strconv.Itoa(s.decodeCalls))
	s.decodeTime += time.Since(began)
	s.decodeCalls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if panicked || buf.status == 0 {
		return nil, &speechFailure{status: http.StatusBadGateway, code: "no_response",
			message: fmt.Sprintf("decode lane %q gave no response", s.decoder)}
	}
	if buf.status != http.StatusOK {
		return nil, &speechFailure{status: buf.status, header: buf.header, body: buf.body.Bytes()}
	}
	pcm, err := wavPCM16(buf.body.Bytes())
	if err == nil && len(pcm) != len(frames)*speechFrameBytes {
		err = fmt.Errorf("%d frames decoded to %d bytes, want %d", len(frames), len(pcm), len(frames)*speechFrameBytes)
	}
	if err != nil {
		return nil, &speechFailure{status: http.StatusBadGateway, code: codeSpeechBadLaneResponse,
			message: fmt.Sprintf("decode lane %q: %v", s.decoder, err)}
	}
	return pcm, nil
}

// write sends samples to the caller, with the response head before the first.
func (s *speechRun) write(w http.ResponseWriter, q *speechQueue, pcm []byte) error {
	now := time.Now()
	if !s.started {
		h := w.Header()
		contentType := "audio/wav"
		if s.format == speechFormatPCM {
			contentType = "audio/pcm;rate=" + strconv.Itoa(speechSampleRate) + ";channels=1"
		}
		h.Set("Content-Type", contentType)
		// The lane that generated the first audio: the request's lane unless
		// its first segment was tried again elsewhere.
		h.Set(headerSpeechModel, q.generatedBy())
		h.Set(headerSpeechDecodeModel, s.decoder)
		h.Set(headerSpeechSampleRate, strconv.Itoa(speechSampleRate))
		q.mu.Lock()
		activation := q.activation
		q.mu.Unlock()
		if activation != "" {
			h.Set(headerActivation, activation)
		}
		for _, name := range speechTrailers {
			h.Add("Trailer", name)
		}
		w.WriteHeader(http.StatusOK)
		s.started, s.firstAudio = true, now
		if s.format == speechFormatWAV {
			if _, err := w.Write(wavStreamHeader()); err != nil {
				return err
			}
		}
	} else {
		lead := s.lead(now)
		if !s.leadSeen || lead < s.minLead {
			s.leadSeen, s.minLead = true, lead
		}
		if lead < 0 {
			s.underruns++
		}
	}
	if _, err := w.Write(pcm); err != nil {
		return err
	}
	s.samples += int64(len(pcm) / 2)
	// A writer that cannot flush (a job's spool) keeps the bytes anyway.
	_ = http.NewResponseController(w).Flush()
	return nil
}

// finish writes the trailers of a response that played, or the error of one
// that did not start, and aborts one that failed part-way.
func (s *speechRun) finish(w http.ResponseWriter, err error) {
	wall := time.Since(s.began)
	audio := float64(s.samples) / speechSampleRate
	attrs := []any{
		"request_id", s.requestID, "model", s.lane, "decode_model", s.decoder, "voice", s.voice,
		"segments", len(s.segments), "frames", s.framesPlayed, "audio_seconds", audio,
		"wall_seconds", wall.Seconds(), "decode_calls", s.decodeCalls, "decode_seconds", s.decodeTime.Seconds(),
		"underruns", s.underruns, "min_lead_ms", s.minLead.Milliseconds(), "lanes", s.lanes,
	}
	if s.started {
		attrs = append(attrs, "first_audio_ms", s.firstAudio.Sub(s.began).Milliseconds())
	}

	if err == nil && !s.started {
		err = &speechFailure{status: http.StatusBadGateway, code: codeSpeechNoAudio,
			message: fmt.Sprintf("speech lane %q generated no audio for this input", s.lane)}
	}
	if err == nil {
		h := w.Header()
		h.Set(trailerSpeechAudioSeconds, strconv.FormatFloat(audio, 'f', 3, 64))
		h.Set(trailerSpeechRTF, strconv.FormatFloat(audio/max(wall.Seconds(), 1e-9), 'f', 3, 64))
		h.Set(trailerSpeechFirstAudioMs, strconv.FormatInt(s.firstAudio.Sub(s.began).Milliseconds(), 10))
		h.Set(trailerSpeechMinLeadMs, strconv.FormatInt(s.minLead.Milliseconds(), 10))
		h.Set(trailerSpeechUnderruns, strconv.Itoa(s.underruns))
		h.Set(trailerSpeechDecodeMs, strconv.FormatInt(s.decodeTime.Milliseconds(), 10))
		h.Set(trailerSpeechModels, strings.Join(s.lanes, ","))
		slog.Info("speech served", attrs...)
		observeSpeech(s.lane, "success", s.firstAudio.Sub(s.began), audio, wall, s.underruns)
		return
	}

	canceled := s.caller.Context().Err() != nil
	outcome := "error"
	if canceled {
		outcome = "canceled"
	}
	slog.Warn("speech failed", append(attrs, "started", s.started, "error", err.Error())...)
	observeSpeech(s.lane, outcome, 0, audio, wall, s.underruns)
	if s.started {
		// The status is out; a short body must not look complete.
		if s.caller.Context().Value(http.ServerContextKey) != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	if canceled {
		return
	}
	var fail *speechFailure
	if !errors.As(err, &fail) {
		validation.WriteInternalError(w, "speech pipeline failed: "+err.Error())
		return
	}
	if fail.body != nil || fail.message == "" {
		// The lane's (or this proxy's) own answer about that lane.
		for _, name := range []string{"Content-Type", "Retry-After", headerActivation} {
			if v := fail.header.Get(name); v != "" {
				w.Header().Set(name, v)
			}
		}
		w.WriteHeader(fail.status)
		if _, werr := w.Write(fail.body); werr != nil {
			slog.Debug("speech error write failed", "error", werr)
		}
		return
	}
	validation.WriteError(w, fail.status, fail.message, upstreamErrorType, fail.code)
}
