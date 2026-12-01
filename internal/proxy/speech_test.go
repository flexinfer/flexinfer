package proxy

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/internal/voiceloop"
	"github.com/flexinfer/flexinfer/pkg/constants"
	"github.com/flexinfer/flexinfer/pkg/validation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	testSpeechLane  = "orpheus-3b-test"
	testDecodeLane  = "snac-decode-test"
	testSpeechVoice = "tara,leo,zoe"
)

func speechLaneModel() *aiv1alpha2.Model {
	return &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: testSpeechLane, Namespace: "default", Annotations: map[string]string{
			constants.AnnotationServePaths: "/v1/completions,/v1/audio/speech",
			annotationSpeechPipeline:       speechPipelineOrpheusSNAC,
			annotationSpeechVoices:         testSpeechVoice,
			annotationSpeechDecodeModel:    testDecodeLane,
		}},
		Spec:   aiv1alpha2.ModelSpec{Backend: "llamacpp", Source: "HF://x/y"},
		Status: aiv1alpha2.ModelStatus{Phase: aiv1alpha2.ModelPhaseReady},
	}
}

// stubSpeechLanes stands in for the two lanes behind a speech pipeline. The
// token lane answers each segment with `frames` frames (see framesFor); the
// decode lane answers every frame with 2048 samples equal to that frame's
// first code, so the audio a test reads back is the frames it was built from,
// in order, with nothing repeated and nothing missing.
type stubSpeechLanes struct {
	t *testing.T
	// framesFor is the frame count of a segment, by its prompt.
	framesFor func(prompt string) int
	// firstCode is the code before a segment's first frame, by its prompt;
	// nil numbers the segments in arrival order.
	firstCode func(prompt string) int32
	// beforeToken runs before the token lane writes frame i of a prompt.
	beforeToken func(prompt string, frame int)
	// tokenStatus and decodeStatus answer an error envelope instead when set.
	tokenStatus  int
	decodeStatus int
	// cutAfter ends a token stream without its terminator after that many
	// frames, by panicking the way the reverse proxy does.
	cutAfter int

	mu          sync.Mutex
	nextCode    int32
	prompts     []string
	tokenBodies []map[string]any
	decodeSizes []int
	decodeIDs   []string
	headers     []http.Header
}

func (s *stubSpeechLanes) dispatch(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	require.NoError(s.t, err)
	s.mu.Lock()
	s.headers = append(s.headers, r.Header.Clone())
	s.mu.Unlock()
	switch r.URL.Path {
	case pathCompletions:
		s.tokens(w, r, body)
	case pathAudioDecode:
		s.decode(w, r, body)
	default:
		http.Error(w, "unexpected path "+r.URL.Path, http.StatusTeapot)
	}
}

func (s *stubSpeechLanes) envelope(w http.ResponseWriter, status int, lane string) {
	w.Header().Set(headerActivation, "Loading/LoadingWeights")
	w.Header().Set("Retry-After", "17")
	validation.WriteError(w, status, "model "+lane+" is cold starting",
		validation.ErrorTypeServiceUnavailable, validation.CodeModelColdStarting)
}

func (s *stubSpeechLanes) tokens(w http.ResponseWriter, r *http.Request, body []byte) {
	var req map[string]any
	require.NoError(s.t, json.Unmarshal(body, &req))
	prompt, _ := req["prompt"].(string)
	s.mu.Lock()
	s.prompts = append(s.prompts, prompt)
	s.tokenBodies = append(s.tokenBodies, req)
	n := 5
	if s.framesFor != nil {
		n = s.framesFor(prompt)
	}
	// Reserve this segment's codes now. Segments generated at the same time
	// may arrive in either order; firstCode places them by their text.
	first := s.nextCode
	s.nextCode += int32(n)
	if s.firstCode != nil {
		first = s.firstCode(prompt)
	}
	s.mu.Unlock()
	if s.tokenStatus != 0 {
		s.envelope(w, s.tokenStatus, testSpeechLane)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	event := func(text string) {
		line, err := json.Marshal(map[string]any{"choices": []map[string]any{{"text": text}}})
		require.NoError(s.t, err)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", line)
	}
	for _, marker := range []int{4, 5, 1} {
		event(fmt.Sprintf("<custom_token_%d>", marker))
	}
	for i := 0; i < n; i++ {
		if s.beforeToken != nil {
			s.beforeToken(prompt, i)
		}
		if r.Context().Err() != nil {
			return
		}
		if s.cutAfter > 0 && i == s.cutAfter {
			panic(http.ErrAbortHandler)
		}
		for slot := 0; slot < speechFrameTokens; slot++ {
			code := first + int32(i) + 1
			if slot != 0 {
				code = int32(slot)
			}
			event(fmt.Sprintf("<custom_token_%d>", orpheusAudioTokenBase+slot*orpheusCodebookSize+int(code)))
		}
	}
	// The lane stops on end-of-speech and strips it; a stub that ignores
	// `stop` would go on, which the parser must also survive.
	event("<custom_token_2><custom_token_6>")
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func (s *stubSpeechLanes) decode(w http.ResponseWriter, r *http.Request, body []byte) {
	var req struct {
		Model  string   `json:"model"`
		Frames []string `json:"frames"`
	}
	require.NoError(s.t, json.Unmarshal(body, &req))
	require.Equal(s.t, testDecodeLane, req.Model)
	require.Len(s.t, req.Frames, 3)
	c0, err := base64.StdEncoding.DecodeString(req.Frames[0])
	require.NoError(s.t, err)
	c1, err := base64.StdEncoding.DecodeString(req.Frames[1])
	require.NoError(s.t, err)
	c2, err := base64.StdEncoding.DecodeString(req.Frames[2])
	require.NoError(s.t, err)
	require.Equal(s.t, len(c0)*2, len(c1), "codebook rates are 1:2:4")
	require.Equal(s.t, len(c0)*4, len(c2), "codebook rates are 1:2:4")
	s.mu.Lock()
	s.decodeSizes = append(s.decodeSizes, len(c0)/4)
	s.decodeIDs = append(s.decodeIDs, r.Header.Get("X-Request-ID"))
	s.mu.Unlock()
	if s.decodeStatus != 0 {
		s.envelope(w, s.decodeStatus, testDecodeLane)
		return
	}
	pcm := make([]byte, 0, len(c0)/4*speechFrameBytes)
	for off := 0; off < len(c0); off += 4 {
		code := int16(binary.LittleEndian.Uint32(c0[off:]))
		for i := 0; i < speechFrameSamples; i++ {
			pcm = binary.LittleEndian.AppendUint16(pcm, uint16(code))
		}
	}
	// A complete WAV document, as build/server-snac.py answers.
	doc := wavStreamHeader()
	binary.LittleEndian.PutUint32(doc[4:], uint32(36+len(pcm)))
	binary.LittleEndian.PutUint32(doc[40:], uint32(len(pcm)))
	w.Header().Set("Content-Type", "audio/wav")
	_, _ = w.Write(append(doc, pcm...))
}

func newSpeechTestProxy(t *testing.T, stub *stubSpeechLanes, models ...*aiv1alpha2.Model) *Proxy {
	t.Helper()
	p := setupTestProxy(t)
	if len(models) == 0 {
		models = []*aiv1alpha2.Model{speechLaneModel()}
	}
	for _, m := range models {
		require.NoError(t, p.client.Create(context.Background(), m))
	}
	stub.t = t
	p.speechDispatch = stub.dispatch
	return p
}

func speechPOST(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// frameCodes reads back the frame codes of stub-decoded samples and fails on a
// frame whose samples are not all the same.
func frameCodes(t *testing.T, pcm []byte) []int {
	t.Helper()
	require.Zero(t, len(pcm)%speechFrameBytes, "audio is whole frames")
	codes := make([]int, 0, len(pcm)/speechFrameBytes)
	for off := 0; off < len(pcm); off += speechFrameBytes {
		code := binary.LittleEndian.Uint16(pcm[off:])
		for i := 2; i < speechFrameBytes; i += 2 {
			if binary.LittleEndian.Uint16(pcm[off+i:]) != code {
				t.Fatalf("frame at byte %d mixes samples of two frames", off)
			}
		}
		codes = append(codes, int(code))
	}
	return codes
}

func consecutive(from, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = from + i
	}
	return out
}

func decodeErrorEnvelope(t *testing.T, body []byte) validation.OpenAIError {
	t.Helper()
	var resp validation.OpenAIErrorResponse
	require.NoError(t, json.Unmarshal(body, &resp), "body: %s", body)
	return resp.Error
}

// One utterance comes back as a streamed WAV whose samples are the lane's
// frames in order: every chunk's context was decoded and cut off again.
func TestLaneSpeechStreamsFramesInOrder(t *testing.T) {
	stub := &stubSpeechLanes{framesFor: func(string) int { return 31 }}
	p := newSpeechTestProxy(t, stub)

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hello there.","voice":"leo"}`))

	res := rec.Result()
	require.Equal(t, http.StatusOK, res.StatusCode, rec.Body.String())
	assert.Equal(t, "audio/wav", res.Header.Get("Content-Type"))
	assert.Equal(t, testSpeechLane, res.Header.Get(headerSpeechModel))
	assert.Equal(t, testDecodeLane, res.Header.Get(headerSpeechDecodeModel))
	assert.Equal(t, "24000", res.Header.Get(headerSpeechSampleRate))
	assert.NotEmpty(t, res.Header.Get("X-Request-ID"))

	body := rec.Body.Bytes()
	require.Greater(t, len(body), 44)
	assert.Equal(t, wavStreamHeader(), body[:44], "a WAV header of unknown length precedes the samples")
	assert.Equal(t, consecutive(1, 31), frameCodes(t, body[44:]))

	assert.Equal(t, "2.645", res.Trailer.Get(trailerSpeechAudioSeconds), "31 frames of 2048 samples at 24 kHz")
	for _, name := range speechTrailers {
		assert.NotEmpty(t, res.Trailer.Get(name), name)
	}

	require.Len(t, stub.tokenBodies, 1)
	sent := stub.tokenBodies[0]
	assert.Equal(t, testSpeechLane, sent["model"])
	assert.Equal(t, "<|audio|>leo: Hello there.<|eot_id|>", sent["prompt"])
	assert.Equal(t, true, sent["stream"])
	assert.Equal(t, []any{orpheusEndOfSpeechStr}, sent["stop"], "the lane stops at end of speech instead of generating a next turn")

	// The first decode waits for the first chunk and its look-ahead, and takes
	// whatever else is ready by then; no decode carries more than a chunk and
	// its context. (TestLaneSpeechStreamsBeforeGenerationEnds pins the first
	// chunk's size by holding the lane.)
	require.NotEmpty(t, stub.decodeSizes)
	assert.GreaterOrEqual(t, stub.decodeSizes[0], speechFirstChunkFrames+speechRightContext)
	for _, n := range stub.decodeSizes {
		assert.LessOrEqual(t, n, speechLeftContext+speechMaxChunkFrames+speechRightContext)
	}
	requestID := res.Header.Get("X-Request-ID")
	assert.Equal(t, requestID+"-snac0", stub.decodeIDs[0], "forwards carry the request's ID and their step")
}

func TestLaneSpeechPCMAndDefaultVoice(t *testing.T) {
	stub := &stubSpeechLanes{framesFor: func(string) int { return 3 }}
	p := newSpeechTestProxy(t, stub)

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi.","response_format":"pcm","stream_format":"audio","speed":1.0}`))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "audio/pcm;rate=24000;channels=1", rec.Header().Get("Content-Type"))
	assert.Equal(t, consecutive(1, 3), frameCodes(t, rec.Body.Bytes()), "pcm has no header")
	assert.Equal(t, "<|audio|>tara: Hi.<|eot_id|>", stub.prompts[0], "the lane's first voice is its default")
}

func TestLaneSpeechVoiceAsObject(t *testing.T) {
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub)

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi.","voice":{"id":"Zoe"}}`))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "<|audio|>zoe: Hi.<|eot_id|>", stub.prompts[0])
}

// Several sentences are generated as separate utterances and played in the
// order they were written, also when the lane generates two at a time and the
// second finishes first.
func TestLaneSpeechSegmentsPlayInOrder(t *testing.T) {
	for _, parallel := range []string{"", "2"} {
		t.Run("parallel="+parallel, func(t *testing.T) {
			first := strings.Repeat("The first sentence is long enough to fill a segment on its own. ", 4)
			var secondDone atomic.Bool
			stub := &stubSpeechLanes{
				framesFor: func(prompt string) int {
					if strings.Contains(prompt, "Second") {
						return 4
					}
					return 6
				},
				firstCode: func(prompt string) int32 {
					if strings.Contains(prompt, "Second") {
						return 6
					}
					return 0
				},
			}
			if parallel != "" {
				// Hold the first utterance until the second has been generated.
				stub.beforeToken = func(prompt string, frame int) {
					if strings.Contains(prompt, "Second") {
						if frame == 3 {
							secondDone.Store(true)
						}
						return
					}
					for frame == 2 && !secondDone.Load() {
						time.Sleep(time.Millisecond)
					}
				}
			}
			lane := speechLaneModel()
			if parallel != "" {
				lane.Annotations[annotationSpeechParallel] = parallel
			}
			p := newSpeechTestProxy(t, stub, lane)

			rec := httptest.NewRecorder()
			input, err := json.Marshal(first + "Second one.")
			require.NoError(t, err)
			p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":`+string(input)+`,"response_format":"pcm"}`))

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, stub.prompts, 2, "the input is two segments")
			assert.Equal(t, consecutive(1, 10), frameCodes(t, rec.Body.Bytes()), "segments play in input order")
		})
	}
}

// A request the lane cannot serve is refused with the typed envelope before
// any lane is called.
func TestLaneSpeechRejectsWhatTheLaneCannotServe(t *testing.T) {
	long, err := json.Marshal(strings.Repeat("a", speechMaxInputChars+1))
	require.NoError(t, err)
	cases := []struct {
		name, body, code, param string
	}{
		{"unknown voice", `{"model":"M","input":"Hi.","voice":"alloy"}`, codeSpeechVoiceUnknown, "voice"},
		{"voice of the wrong type", `{"model":"M","input":"Hi.","voice":7}`, validation.CodeInvalidFieldValue, "voice"},
		{"mp3", `{"model":"M","input":"Hi.","response_format":"mp3"}`, codeSpeechFormatUnsupported, "response_format"},
		{"opus", `{"model":"M","input":"Hi.","response_format":"opus"}`, codeSpeechFormatUnsupported, "response_format"},
		{"sse", `{"model":"M","input":"Hi.","stream_format":"sse"}`, validation.CodeInvalidFieldValue, "stream_format"},
		{"speed", `{"model":"M","input":"Hi.","speed":1.5}`, validation.CodeInvalidFieldValue, "speed"},
		{"no input", `{"model":"M","input":"  "}`, validation.CodeMissingRequiredField, "input"},
		{"input too long", `{"model":"M","input":` + string(long) + `}`, validation.CodeInvalidFieldValue, "input"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubSpeechLanes{}
			p := newSpeechTestProxy(t, stub)

			rec := httptest.NewRecorder()
			p.handleAudioSpeech(rec, speechPOST(strings.Replace(tc.body, `"M"`, `"`+testSpeechLane+`"`, 1)))

			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			e := decodeErrorEnvelope(t, rec.Body.Bytes())
			assert.Equal(t, validation.ErrorTypeInvalidRequest, e.Type)
			assert.Equal(t, tc.code, e.Code)
			require.NotNil(t, e.Param)
			assert.Equal(t, tc.param, *e.Param)
			assert.Empty(t, stub.prompts, "no lane is called")
			assert.Empty(t, stub.decodeSizes, "no lane is called")
		})
	}
}

func TestLaneSpeechUnknownVoiceListsTheVoices(t *testing.T) {
	p := newSpeechTestProxy(t, &stubSpeechLanes{})

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi.","voice":"alloy"}`))

	assert.Contains(t, decodeErrorEnvelope(t, rec.Body.Bytes()).Message, "tara, leo, zoe")
}

func TestLaneSpeechNeedsADecodeLane(t *testing.T) {
	lane := speechLaneModel()
	delete(lane.Annotations, annotationSpeechDecodeModel)
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub, lane)

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi."}`))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, codeSpeechMisconfigured, decodeErrorEnvelope(t, rec.Body.Bytes()).Code)
	assert.Empty(t, stub.prompts)
}

// What a lane (or this proxy, about that lane) answers before any audio went
// out reaches the caller unchanged: status, envelope, Retry-After and the
// activation header.
func TestLaneSpeechPassesALaneErrorThrough(t *testing.T) {
	for _, tc := range []struct {
		name string
		stub *stubSpeechLanes
		lane string
	}{
		{"token lane", &stubSpeechLanes{tokenStatus: http.StatusServiceUnavailable}, testSpeechLane},
		{"decode lane", &stubSpeechLanes{decodeStatus: http.StatusServiceUnavailable}, testDecodeLane},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newSpeechTestProxy(t, tc.stub)

			rec := httptest.NewRecorder()
			p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi."}`))

			require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
			e := decodeErrorEnvelope(t, rec.Body.Bytes())
			assert.Equal(t, validation.CodeModelColdStarting, e.Code)
			assert.Contains(t, e.Message, tc.lane)
			assert.Equal(t, "17", rec.Header().Get("Retry-After"))
			assert.Equal(t, "Loading/LoadingWeights", rec.Header().Get(headerActivation))
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		})
	}
}

// A lane that answers 200 with no audio token is an error, not an empty file.
func TestLaneSpeechNoAudioIsAnError(t *testing.T) {
	p := newSpeechTestProxy(t, &stubSpeechLanes{framesFor: func(string) int { return 0 }})

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi."}`))

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	assert.Equal(t, codeSpeechNoAudio, decodeErrorEnvelope(t, rec.Body.Bytes()).Code)
}

// The forwards are the caller's: their auth and QoS class go along, and a
// model header meant for the speech request does not route the decode.
func TestLaneSpeechForwardsCarryTheCallersHeaders(t *testing.T) {
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub)

	req := speechPOST(`{"model":"` + testSpeechLane + `","input":"Hi."}`)
	req.Header.Set("Authorization", "Bearer abc")
	req.Header.Set(headerQoS, "interactive")
	req.Header.Set("X-Model-ID", testSpeechLane)
	req.Header.Set("X-Request-ID", "req-7")
	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "req-7", rec.Header().Get("X-Request-ID"))
	require.NotEmpty(t, stub.headers)
	for _, h := range stub.headers {
		assert.Equal(t, "Bearer abc", h.Get("Authorization"))
		assert.Equal(t, "interactive", h.Get(headerQoS))
		assert.Empty(t, h.Get("X-Model-ID"))
		assert.True(t, strings.HasPrefix(h.Get("X-Request-ID"), "req-7-"), h.Get("X-Request-ID"))
	}
}

func TestLaneSpeechChecksAuth(t *testing.T) {
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub)
	p.authEnabled, p.authToken = true, "secret"

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi."}`))

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Empty(t, stub.prompts)
}

// A `model` that is not a speech lane still reaches the Kokoro sibling, body
// intact.
func TestAudioSpeechFallsBackToKokoro(t *testing.T) {
	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFFkokoro"))
	}))
	defer upstream.Close()

	plain := &aiv1alpha2.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "orpheus-plain", Namespace: "default"},
		Spec:       aiv1alpha2.ModelSpec{Backend: "llamacpp", Source: "HF://x/y"},
		Status:     aiv1alpha2.ModelStatus{Phase: aiv1alpha2.ModelPhaseReady},
	}
	for _, model := range []string{"kokoro", "orpheus-plain"} {
		t.Run(model, func(t *testing.T) {
			stub := &stubSpeechLanes{}
			p := newSpeechTestProxy(t, stub, speechLaneModel(), plain.DeepCopy())
			p.kokoroUpstream = upstream.URL

			body := `{"model":"` + model + `","voice":"af_heart","input":"hello world"}`
			rec := httptest.NewRecorder()
			p.handleAudioSpeech(rec, speechPOST(body))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, body, gotBody)
			assert.Contains(t, rec.Body.String(), "kokoro")
			assert.Empty(t, stub.prompts)
		})
	}
}

func TestAudioSpeechWithoutKokoroStillAnswers503(t *testing.T) {
	p := newSpeechTestProxy(t, &stubSpeechLanes{})

	rec := httptest.NewRecorder()
	p.handleAudioSpeech(rec, speechPOST(`{"model":"kokoro","input":"hello"}`))

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// The route is registered on the mux and serves the pipeline.
func TestAudioSpeechRoute(t *testing.T) {
	stub := &stubSpeechLanes{}
	p := newSpeechTestProxy(t, stub)

	rec := httptest.NewRecorder()
	p.newServeMux().ServeHTTP(rec, speechPOST(`{"model":"`+testSpeechLane+`","input":"Hi.","response_format":"pcm"}`))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, consecutive(1, 5), frameCodes(t, rec.Body.Bytes()))
}

// The descriptor lists the lane's voices, so a caller reads them without
// waking anything.
func TestSpeechDescriptor(t *testing.T) {
	p := newSpeechTestProxy(t, &stubSpeechLanes{})

	rec := httptest.NewRecorder()
	p.newServeMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models/"+testSpeechLane, nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got struct {
		FlexInfer struct {
			Speech     *SpeechDescriptor `json:"speech"`
			Modalities struct {
				Output []string `json:"output"`
			} `json:"modalities"`
		} `json:"flexinfer"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.NotNil(t, got.FlexInfer.Speech)
	assert.Equal(t, SpeechDescriptor{
		Pipeline: speechPipelineOrpheusSNAC, Voices: []string{"tara", "leo", "zoe"}, DefaultVoice: "tara",
		ResponseFormats: []string{"wav", "pcm"}, SampleRate: 24000, DecodeModel: testDecodeLane,
		Streaming: true, MaxInputChars: speechMaxInputChars,
	}, *got.FlexInfer.Speech)
	assert.Contains(t, got.FlexInfer.Modalities.Output, "audio")

	assert.Nil(t, speechDescriptor(&aiv1alpha2.Model{}), "a lane without the annotation has no speech block")
}

// Audio reaches the caller while the lane is still generating: the first
// chunk is on the wire before the token stream goes on.
func TestLaneSpeechStreamsBeforeGenerationEnds(t *testing.T) {
	firstAudioRead := make(chan struct{})
	stub := &stubSpeechLanes{
		framesFor: func(string) int { return 12 },
		beforeToken: func(_ string, frame int) {
			if frame == speechFirstChunkFrames+speechRightContext {
				select {
				case <-firstAudioRead:
				case <-time.After(10 * time.Second):
				}
			}
		},
	}
	p := newSpeechTestProxy(t, stub)
	srv := httptest.NewServer(http.HandlerFunc(p.handleAudioSpeech))
	defer srv.Close()

	res, err := http.Post(srv.URL+"/v1/audio/speech", "application/json",
		strings.NewReader(`{"model":"`+testSpeechLane+`","input":"Hi.","response_format":"pcm"}`))
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)

	first := make([]byte, speechFirstChunkFrames*speechFrameBytes)
	_, err = io.ReadFull(res.Body, first)
	require.NoError(t, err, "the first chunk arrives while the lane is held mid-utterance")
	assert.Equal(t, consecutive(1, speechFirstChunkFrames), frameCodes(t, first))
	close(firstAudioRead)

	rest, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, consecutive(1+speechFirstChunkFrames, 12-speechFirstChunkFrames), frameCodes(t, rest))
	assert.Equal(t, "1.024", res.Trailer.Get(trailerSpeechAudioSeconds), "trailers follow the body")
	assert.NotEmpty(t, res.Trailer.Get(trailerSpeechRTF))
}

// A token stream cut short after audio went out must not look like a complete
// response, and must not take the proxy down: the forward's panic happens off
// the handler goroutine.
func TestLaneSpeechCutStreamAbortsTheResponse(t *testing.T) {
	stub := &stubSpeechLanes{framesFor: func(string) int { return 30 }, cutAfter: 9}
	p := newSpeechTestProxy(t, stub)
	srv := httptest.NewServer(http.HandlerFunc(p.handleAudioSpeech))
	defer srv.Close()

	res, err := http.Post(srv.URL+"/v1/audio/speech", "application/json",
		strings.NewReader(`{"model":"`+testSpeechLane+`","input":"Hi.","response_format":"pcm"}`))
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)

	body, err := io.ReadAll(res.Body)
	require.Error(t, err, "the connection is aborted instead of ending the body cleanly")
	assert.Equal(t, consecutive(1, len(body)/speechFrameBytes), frameCodes(t, body[:len(body)/speechFrameBytes*speechFrameBytes]),
		"what was generated before the cut is still played in order")

	// The proxy is still serving.
	stub.cutAfter = 0
	res2, err := http.Post(srv.URL+"/v1/audio/speech", "application/json",
		strings.NewReader(`{"model":"`+testSpeechLane+`","input":"Hi.","response_format":"pcm"}`))
	require.NoError(t, err)
	defer func() { _ = res2.Body.Close() }()
	_, err = io.ReadAll(res2.Body)
	require.NoError(t, err)
}

// A caller that leaves stops the generation.
func TestLaneSpeechStopsWhenTheCallerLeaves(t *testing.T) {
	generating := make(chan struct{})
	stopped := make(chan struct{})
	var once sync.Once
	stub := &stubSpeechLanes{framesFor: func(string) int { return 2000 }}
	stub.beforeToken = func(_ string, frame int) {
		if frame == 20 {
			once.Do(func() { close(generating) })
		}
		time.Sleep(time.Millisecond)
	}
	p := newSpeechTestProxy(t, stub)
	inner := stub.dispatch
	p.speechDispatch = func(w http.ResponseWriter, r *http.Request) {
		inner(w, r)
		if r.URL.Path == pathCompletions && r.Context().Err() != nil {
			close(stopped)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(p.handleAudioSpeech))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/audio/speech",
		strings.NewReader(`{"model":"`+testSpeechLane+`","input":"Hi."}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	<-generating
	cancel()
	_ = res.Body.Close()

	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the token forward kept running after the caller left")
	}
}

// cmd/voice-loop's stream client is the conformance client of this route: it
// reads the pipeline's response and the proxy's own account in the trailers.
func TestVoiceLoopClientReadsALaneSpeechStream(t *testing.T) {
	stub := &stubSpeechLanes{framesFor: func(string) int { return 24 }}
	p := newSpeechTestProxy(t, stub)
	srv := httptest.NewServer(http.HandlerFunc(p.handleAudioSpeech))
	defer srv.Close()

	got, err := voiceloop.NewClient(srv.URL, srv.Client()).SpeakStream(context.Background(), "Hi.", "leo", testSpeechLane, "wav")
	require.NoError(t, err)

	assert.Equal(t, testSpeechLane, got.Model)
	assert.Equal(t, testDecodeLane, got.DecodeModel)
	assert.Equal(t, speechSampleRate, got.SampleRate)
	assert.InDelta(t, 24*speechFrameSeconds, got.AudioSeconds, 0.0001)
	assert.Equal(t, "2.048", got.Server["audio-seconds"])
	// Underruns are a matter of timing, which a test must not assert on a
	// shared machine; the figure only has to arrive.
	for _, key := range []string{"realtime-factor", "first-audio-ms", "min-lead-ms", "decode-ms", "underruns"} {
		assert.NotEmpty(t, got.Server[key], key)
	}
	assert.Equal(t, consecutive(1, 24), frameCodes(t, got.Audio[44:]))
	assert.Equal(t, uint32(len(got.Audio)-44), binary.LittleEndian.Uint32(got.Audio[40:44]), "the client writes the length into the header it saves")
}
