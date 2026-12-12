package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// Streamed speech on a lane (E2a of the December 2026 round).
//
// POST /v1/audio/speech whose `model` names a speech lane is served here as
// one pipeline: the lane generates Orpheus speech tokens, a snac lane decodes
// them, and the audio is written to the caller as it is decoded. Both halves
// are ordinary forwards through handleRequest, so alias and label resolution,
// cold start, the first-byte budget, the lane breaker, QoS and the typed
// error envelope apply as they do to any other caller of those lanes.
//
// A lane is a speech lane when its Model carries
// flexinfer.ai/speech-pipeline. Any other `model` (Kokoro's, or none) goes to
// the Kokoro sibling as before (kokoro.go).
//
//	flexinfer.ai/speech-pipeline: orpheus-snac
//	flexinfer.ai/speech-voices: tara,leah,jess,leo,dan,mia,zac,zoe   (first is the default)
//	flexinfer.ai/speech-decode-model: <snac lane>
//	flexinfer.ai/speech-parallel-segments: "1"                       (optional, 1-4)
const (
	annotationSpeechPipeline    = "flexinfer.ai/speech-pipeline"
	annotationSpeechVoices      = "flexinfer.ai/speech-voices"
	annotationSpeechDecodeModel = "flexinfer.ai/speech-decode-model"
	annotationSpeechParallel    = "flexinfer.ai/speech-parallel-segments"

	speechPipelineOrpheusSNAC = "orpheus-snac"

	pathCompletions = "/v1/completions"
	// pathAudioDecode is the snac backend's route (build/server-snac.py).
	pathAudioDecode = "/v1/audio/decode"

	speechFormatWAV = "wav"
	speechFormatPCM = "pcm"

	// speechMaxInputChars is the OpenAI Speech API's input limit.
	speechMaxInputChars = 4096
	// speechMaxRequestBytes bounds the JSON body: the input and a few fields.
	speechMaxRequestBytes = 1 << 20
	// speechMaxParallelSegments is one llama.cpp lane's slot count.
	speechMaxParallelSegments = 4

	codeSpeechVoiceUnknown      = "voice_not_found"
	codeSpeechFormatUnsupported = "unsupported_response_format"
	codeSpeechMisconfigured     = "speech_lane_misconfigured"
	codeSpeechNoAudio           = "speech_no_audio"
	codeSpeechBadLaneResponse   = "speech_bad_lane_response"

	headerSpeechModel       = "X-FlexInfer-Speech-Model"
	headerSpeechDecodeModel = "X-FlexInfer-Speech-Decode-Model"
	headerSpeechSampleRate  = "X-FlexInfer-Speech-Sample-Rate"
)

// speechFormats are the response_format values a speech lane answers.
var speechFormats = []string{speechFormatWAV, speechFormatPCM}

// SpeechDescriptor is what a caller needs to use a speech lane, part of the
// lane's descriptor (GET /v1/models/{name}).
type SpeechDescriptor struct {
	Pipeline        string   `json:"pipeline"`
	Voices          []string `json:"voices"`
	DefaultVoice    string   `json:"default_voice"`
	ResponseFormats []string `json:"response_formats"`
	SampleRate      int      `json:"sample_rate"`
	// DecodeModel is the lane that turns the tokens into audio.
	DecodeModel   string `json:"decode_model"`
	Streaming     bool   `json:"streaming"`
	MaxInputChars int    `json:"max_input_chars"`
}

// speechDescriptor is m's speech block, nil when m is not a speech lane.
func speechDescriptor(m *aiv1alpha2.Model) *SpeechDescriptor {
	if m == nil || strings.TrimSpace(m.Annotations[annotationSpeechPipeline]) != speechPipelineOrpheusSNAC {
		return nil
	}
	d := &SpeechDescriptor{
		Pipeline:        speechPipelineOrpheusSNAC,
		Voices:          []string{},
		ResponseFormats: speechFormats,
		SampleRate:      speechSampleRate,
		DecodeModel:     strings.TrimSpace(m.Annotations[annotationSpeechDecodeModel]),
		Streaming:       true,
		MaxInputChars:   speechMaxInputChars,
	}
	for _, v := range strings.Split(m.Annotations[annotationSpeechVoices], ",") {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			d.Voices = append(d.Voices, v)
		}
	}
	if len(d.Voices) > 0 {
		d.DefaultVoice = d.Voices[0]
	}
	return d
}

// speechParallelSegments is how many utterances of one request the lane
// generates at once.
func speechParallelSegments(m *aiv1alpha2.Model) int {
	n, err := strconv.Atoi(strings.TrimSpace(m.Annotations[annotationSpeechParallel]))
	if err != nil {
		return 1
	}
	return min(max(n, 1), speechMaxParallelSegments)
}

// speechRequest is the OpenAI Speech API body. `voice` is a name or
// {"id": "..."}.
type speechRequest struct {
	Model          string          `json:"model"`
	Input          string          `json:"input"`
	Voice          json.RawMessage `json:"voice"`
	ResponseFormat string          `json:"response_format"`
	StreamFormat   string          `json:"stream_format"`
	Speed          *float64        `json:"speed"`
}

func (r speechRequest) voiceName() (string, error) {
	if len(r.Voice) == 0 || isJSONNull(r.Voice) {
		return "", nil
	}
	var name string
	if err := json.Unmarshal(r.Voice, &name); err == nil {
		return strings.ToLower(strings.TrimSpace(name)), nil
	}
	var ref struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.Voice, &ref); err != nil {
		return "", fmt.Errorf(`must be a voice name or {"id": "<name>"}`)
	}
	return strings.ToLower(strings.TrimSpace(ref.ID)), nil
}

// handleAudioSpeech is POST /v1/audio/speech: the lane pipeline when `model`
// names a speech lane, otherwise the Kokoro sibling.
func (p *Proxy) handleAudioSpeech(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if body, over, err := bufferRequestBodyUpTo(r, speechMaxRequestBytes); err == nil && !over {
			var name string
			if raw, ok := topLevelValue(body, "model"); ok && json.Unmarshal(raw, &name) == nil {
				if lane, group := p.speechLane(r, strings.TrimSpace(name), body); lane != nil {
					p.serveLaneSpeech(w, r, lane, group, body)
					return
				}
			}
		}
	}
	p.handleSpeech(w, r)
}

// speechLane resolves name (a Model, an alias or a service label) to the
// speech lane that would serve it, nil when it is not one. A label picks its
// member the way handleRequest does, so the voices and the decode lane are
// read from the lane that generates; group is that label and its members
// (empty for a name that is not a label), which speech_spread.go may place
// later segments on.
func (p *Proxy) speechLane(r *http.Request, name string, body []byte) (*aiv1alpha2.Model, speechGroup) {
	var group speechGroup
	if p.client == nil || name == "" {
		return nil, group
	}
	ctx := r.Context()
	if p.resolver != nil {
		if members, isLabel := p.resolver.ResolveServiceLabelGroup(ctx, name); isLabel && len(members) > 0 {
			if !p.anySpeechLane(ctx, members) {
				return nil, group
			}
			pickCtx := ctx
			if speechBackground(r) {
				// Jobs and prewarm never create demand, a standby's included.
				pickCtx = withoutStandbyWake(ctx)
			}
			group = speechGroup{label: name, members: members}
			name = p.pickReadyMemberRouted(pickCtx, name, members, r, body)
		}
		name = p.resolver.ResolveModelAlias(ctx, name)
	}
	if !isValidModelResourceName(name) {
		return nil, speechGroup{}
	}
	m, err := p.getModel(ctx, name)
	if err != nil || speechDescriptor(m) == nil {
		return nil, speechGroup{}
	}
	return m, group
}

func (p *Proxy) anySpeechLane(ctx context.Context, names []string) bool {
	for _, n := range names {
		if m, err := p.getModel(ctx, n); err == nil && speechDescriptor(m) != nil {
			return true
		}
	}
	return false
}

// serveLaneSpeech validates the request against lane's descriptor and runs
// the pipeline.
func (p *Proxy) serveLaneSpeech(w http.ResponseWriter, r *http.Request, lane *aiv1alpha2.Model, group speechGroup, body []byte) {
	requestID := generateRequestID(r)
	w.Header().Set("X-Request-ID", requestID)
	if !p.checkAuth(r) {
		validation.WriteUnauthorized(w, "Invalid or missing bearer token")
		return
	}
	desc := speechDescriptor(lane)
	invalid := func(param, code, message string) {
		validation.WriteErrorWithParam(w, http.StatusBadRequest, message, validation.ErrorTypeInvalidRequest, code, param)
		observeSpeech(lane.Name, "invalid_request", 0, 0, 0, 0)
	}

	if desc.DecodeModel == "" || len(desc.Voices) == 0 {
		p.writeLaneError(w, lane, laneError{
			status:     http.StatusServiceUnavailable,
			code:       codeSpeechMisconfigured,
			message:    fmt.Sprintf("speech lane %q needs both %s and %s", lane.Name, annotationSpeechDecodeModel, annotationSpeechVoices),
			retryAfter: -1,
		})
		observeSpeech(lane.Name, "misconfigured", 0, 0, 0, 0)
		return
	}

	var in speechRequest
	if err := json.Unmarshal(body, &in); err != nil {
		invalid("", validation.CodeInvalidRequestError, "invalid speech request: "+err.Error())
		return
	}
	text := strings.TrimSpace(in.Input)
	if text == "" {
		invalid("input", validation.CodeMissingRequiredField, "Missing required field: input")
		return
	}
	if n := utf8.RuneCountInString(text); n > speechMaxInputChars {
		invalid("input", validation.CodeInvalidFieldValue,
			fmt.Sprintf("input is %d characters; the limit is %d", n, speechMaxInputChars))
		return
	}
	voice, err := in.voiceName()
	if err != nil {
		invalid("voice", validation.CodeInvalidFieldValue, "voice "+err.Error())
		return
	}
	if voice == "" {
		voice = desc.DefaultVoice
	}
	if !containsString(desc.Voices, voice) {
		invalid("voice", codeSpeechVoiceUnknown,
			fmt.Sprintf("voice %q is not one of lane %q's voices: %s", voice, lane.Name, strings.Join(desc.Voices, ", ")))
		return
	}
	format := strings.ToLower(strings.TrimSpace(in.ResponseFormat))
	if format == "" {
		format = speechFormatWAV
	}
	if !containsString(speechFormats, format) {
		invalid("response_format", codeSpeechFormatUnsupported,
			fmt.Sprintf("response_format %q is not supported; lane %q answers: %s (24 kHz mono 16-bit)",
				format, lane.Name, strings.Join(speechFormats, ", ")))
		return
	}
	if sf := strings.ToLower(strings.TrimSpace(in.StreamFormat)); sf != "" && sf != "audio" {
		invalid("stream_format", validation.CodeInvalidFieldValue,
			fmt.Sprintf("stream_format %q is not supported; the audio itself is streamed (stream_format \"audio\")", sf))
		return
	}
	if in.Speed != nil && *in.Speed != 1 {
		invalid("speed", validation.CodeInvalidFieldValue, "speed other than 1.0 is not supported by this lane")
		return
	}
	run := &speechRun{
		p:         p,
		caller:    r,
		requestID: requestID,
		lane:      lane.Name,
		decoder:   desc.DecodeModel,
		voice:     voice,
		format:    format,
		segments:  speechSegments(text),
		parallel:  speechParallelSegments(lane),
		dispatch:  p.speechDispatch,
	}
	run.spread = p.speechSpread(r, group, lane, desc, voice)
	if run.dispatch == nil {
		run.dispatch = p.handleRequest
	}
	run.serve(w)
}

func containsString(list []string, v string) bool {
	for _, have := range list {
		if have == v {
			return true
		}
	}
	return false
}
