package backend

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Request-field contract of a whispercpp transcription lane (E2b of the
// December round: one ASR path). whisper-server reads a fixed set of
// multipart fields and silently ignores every other one, so a caller moving
// from faster-whisper would lose `hotwords` and `vad_filter` without an
// error. CheckWhisperCppFields is the one description of what the lane takes:
// the proxy refuses a request with it before a cold start or a job
// (internal/proxy/transcription_fields.go), and the runtime ingress applies
// its rewrites in front of whisper-server
// (internal/runtime/whispercpp_fields.go).
//
// Source: whisper.cpp v1.9.6 examples/server/server.cpp, get_req_parameters
// (lines 485-642). v1.9.5 reads the same fields. The table in
// docs/operations/whispercpp-asr.md lists each field with its line.

// ConfigWhisperCppVADModel is the Model config key naming the Silero VAD
// weights whisper-server loads for a request with vad=true. The server takes
// the path only at start (--vad-model), never from a request.
const ConfigWhisperCppVADModel = "vadModel"

// WhisperCppBundledVADModel is the Silero VAD model the gfx906 runtime image
// carries from the whisper.cpp v1.9.6 layer on.
const WhisperCppBundledVADModel = "/opt/whispercpp/models/ggml-silero-v6.2.0.bin"

// WhisperCppFieldCaps is what a lane's whisper-server was started with.
type WhisperCppFieldCaps struct {
	// VAD: the lane names a VAD model. Without one a vad=true request fails
	// inside whisper_full with a 500.
	VAD bool
}

// WhisperCppFieldCapsFromConfig reads a Model's config.
func WhisperCppFieldCapsFromConfig(config map[string]interface{}) WhisperCppFieldCaps {
	path, _ := config[ConfigWhisperCppVADModel].(string)
	return WhisperCppFieldCaps{VAD: strings.TrimSpace(path) != ""}
}

// WhisperCppFieldError is a field the lane refuses.
type WhisperCppFieldError struct {
	Field string
	// Unsupported: the lane cannot honour the field at all. False: the lane
	// takes the field but not this value.
	Unsupported bool
	Reason      string
}

func (e *WhisperCppFieldError) Error() string {
	if e.Unsupported {
		return fmt.Sprintf("Unsupported field '%s': %s", e.Field, e.Reason)
	}
	return fmt.Sprintf("Invalid value for field '%s': %s", e.Field, e.Reason)
}

// WhisperCppFieldRewrite is how one accepted field is sent to whisper-server.
type WhisperCppFieldRewrite struct {
	Name  string
	Value string
}

type whisperCppFieldKind int

const (
	whisperCppAny whisperCppFieldKind = iota
	whisperCppBool
	whisperCppInt
	whisperCppFloat
)

// whisperCppServerFields are the fields whisper-server reads and this lane
// exposes, with the type the server parses them as. Not exposed: debug_mode
// (writes a mel dump into the server's working directory), tinydiarize (needs
// a tdrz model) and diarize (the server's stereo-energy heuristic; on this
// API diarize=true is the proxy's pyannote job).
var whisperCppServerFields = map[string]whisperCppFieldKind{
	"language":                    whisperCppAny,
	"prompt":                      whisperCppAny,
	"carry_initial_prompt":        whisperCppBool,
	"temperature_inc":             whisperCppFloat,
	"translate":                   whisperCppBool,
	"detect_language":             whisperCppBool,
	"offset_t":                    whisperCppInt,
	"offset_n":                    whisperCppInt,
	"duration":                    whisperCppInt,
	"max_context":                 whisperCppInt,
	"max_len":                     whisperCppInt,
	"best_of":                     whisperCppInt,
	"beam_size":                   whisperCppInt,
	"audio_ctx":                   whisperCppInt,
	"word_thold":                  whisperCppFloat,
	"entropy_thold":               whisperCppFloat,
	"logprob_thold":               whisperCppFloat,
	"no_speech_thold":             whisperCppFloat,
	"split_on_word":               whisperCppBool,
	"no_timestamps":               whisperCppBool,
	"token_timestamps":            whisperCppBool,
	"suppress_non_speech":         whisperCppBool,
	"suppress_nst":                whisperCppBool,
	"no_language_probabilities":   whisperCppBool,
	"vad_threshold":               whisperCppFloat,
	"vad_min_speech_duration_ms":  whisperCppInt,
	"vad_min_silence_duration_ms": whisperCppInt,
	"vad_max_speech_duration_s":   whisperCppFloat,
	"vad_speech_pad_ms":           whisperCppInt,
	"vad_samples_overlap":         whisperCppFloat,
}

// whisperCppProxyFields are read by the proxy, not by whisper-server: the
// lane name, the job marker, and the diarize job's fields, which select
// nothing on a request that does not ask for speakers.
var whisperCppProxyFields = map[string]bool{
	"file": true, "model": true, "background": true,
	"diarization_model": true, "num_speakers": true, "min_speakers": true, "max_speakers": true,
}

// whisperCppUnsupportedHints says what to send instead of a field other
// transcription servers take.
var whisperCppUnsupportedHints = map[string]string{
	"hotwords":                   "whisper.cpp has no hot-word biasing; put the terms in 'prompt' (with carry_initial_prompt=true to keep them past the first 30 s window)",
	"word_timestamps":            "send response_format=verbose_json; the answer always carries 'words'",
	"initial_prompt":             "the field is 'prompt'",
	"chunking_strategy":          "send vad=true (or vad_filter=true) for voice-activity chunking",
	"tinydiarize":                "send diarize=true for speaker-attributed words",
	"debug_mode":                 "the lane does not expose it",
	"condition_on_previous_text": "the lane decodes every window without the previous text",
}

var whisperCppResponseFormats = map[string]bool{"json": true, "text": true, "srt": true, "vtt": true, "verbose_json": true}

// WhisperCppParseBool reads a boolean form value the way callers spell it.
func WhisperCppParseBool(v string) (value, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "y":
		return true, true
	case "false", "0", "no", "n":
		return false, true
	}
	return false, false
}

// whisperCppReadsTrue is whisper-server's parse_str_to_bool: exactly "true",
// "1", "yes" or "y" is true and everything else, "True" included, is false.
func whisperCppReadsTrue(v string) bool {
	return v == "true" || v == "1" || v == "yes" || v == "y"
}

// CheckWhisperCppFields checks the non-file form fields of a transcription
// request against what a whispercpp lane takes. It returns the first refused
// field in name order, or the fields that must reach whisper-server under
// another name or spelling (vad_filter as vad, "True" as "true"). A field
// that is absent from the result is forwarded as the client sent it. Numbers
// are checked because whisper-server parses them with std::stoi and
// std::stof, which throw on anything else and answer 500.
func CheckWhisperCppFields(fields map[string][]string, caps WhisperCppFieldCaps) (map[string]WhisperCppFieldRewrite, *WhisperCppFieldError) {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)

	format := strings.TrimSpace(lastValue(fields["response_format"]))
	var rewrites map[string]WhisperCppFieldRewrite
	rewrite := func(field, name, value string) {
		if rewrites == nil {
			rewrites = map[string]WhisperCppFieldRewrite{}
		}
		rewrites[field] = WhisperCppFieldRewrite{Name: name, Value: value}
	}
	unsupported := func(field, reason string) (map[string]WhisperCppFieldRewrite, *WhisperCppFieldError) {
		return nil, &WhisperCppFieldError{Field: field, Unsupported: true, Reason: reason}
	}
	invalid := func(field, reason string) (map[string]WhisperCppFieldRewrite, *WhisperCppFieldError) {
		return nil, &WhisperCppFieldError{Field: field, Reason: reason}
	}
	noVAD := "this lane's whisper-server has no VAD model (config." + ConfigWhisperCppVADModel + ")"

	for _, name := range names {
		if whisperCppProxyFields[name] {
			continue
		}
		values := fields[name]
		raw := lastValue(values)
		value := strings.TrimSpace(raw)
		if name == "timestamp_granularities[]" || name == "timestamp_granularities" {
			for _, g := range values {
				switch strings.ToLower(strings.TrimSpace(g)) {
				case "segment", "word":
				case "speaker":
					return invalid(name, "'speaker' is a diarize job; send it through flexinfer-proxy to a lane with a certified diarization lane")
				default:
					return invalid(name, "use segment or word")
				}
			}
			if format != "verbose_json" {
				return invalid(name, "segment and word timestamps are returned in verbose_json only; set response_format=verbose_json")
			}
			continue
		}
		// whisper-server reads one value per field; which one of several is
		// its HTTP library's choice.
		if len(values) > 1 {
			return invalid(name, "sent more than once")
		}
		switch name {
		case "response_format":
			if !whisperCppResponseFormats[value] {
				return invalid(name, "use json, text, srt, vtt or verbose_json")
			}
			continue
		case "temperature":
			t, err := strconv.ParseFloat(value, 32)
			if err != nil || t < 0 || t > 1 {
				return invalid(name, "a number from 0 to 1")
			}
			continue
		case "stream":
			on, ok := WhisperCppParseBool(value)
			if !ok {
				return invalid(name, "true or false")
			}
			if on {
				return invalid(name, "whisper.cpp answers when the transcript is complete and cannot stream")
			}
			continue
		case "diarize":
			on, ok := WhisperCppParseBool(value)
			if !ok {
				return invalid(name, "true or false")
			}
			if on {
				return invalid(name, "diarize=true is a job; send it through flexinfer-proxy to a lane with a certified diarization lane")
			}
			continue
		case "vad", "vad_filter":
			if _, both := fields["vad"]; both && name == "vad_filter" {
				return invalid(name, "send vad or vad_filter, not both")
			}
			on, ok := WhisperCppParseBool(value)
			if !ok {
				return invalid(name, "true or false")
			}
			if on && !caps.VAD {
				return unsupported(name, noVAD)
			}
			switch {
			case name == "vad_filter":
				rewrite(name, "vad", strconv.FormatBool(on))
			case on && !whisperCppReadsTrue(raw):
				rewrite(name, name, "true")
			}
			continue
		}

		kind, known := whisperCppServerFields[name]
		if !known {
			reason := "whisper.cpp's server does not read it"
			if hint := whisperCppUnsupportedHints[name]; hint != "" {
				reason = hint
			}
			return unsupported(name, reason)
		}
		if strings.HasPrefix(name, "vad_") && !caps.VAD {
			return unsupported(name, noVAD)
		}
		switch kind {
		case whisperCppBool:
			on, ok := WhisperCppParseBool(value)
			if !ok {
				return invalid(name, "true or false")
			}
			if on && !whisperCppReadsTrue(raw) {
				rewrite(name, name, "true")
			}
		case whisperCppInt:
			if _, err := strconv.ParseInt(value, 10, 32); err != nil {
				return invalid(name, "an integer")
			}
		case whisperCppFloat:
			if _, err := strconv.ParseFloat(value, 32); err != nil {
				return invalid(name, "a number")
			}
		}
	}
	return rewrites, nil
}

func lastValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
