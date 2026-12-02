package proxy

import (
	"bytes"
	"log/slog"
	"mime"
	"net/http"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/validation"
)

// Transcription request fields on a whispercpp lane (E2b, one ASR path).
// whisper-server silently ignores a multipart field it does not read, so a
// caller moving from faster-whisper would lose `hotwords`, and `vad_filter`
// on a lane without a VAD model, with a 200. The proxy refuses such a request
// with a typed 400 before it costs a cold start, a queue seat or a job. The
// contract is backend.CheckWhisperCppFields; the runtime ingress applies the
// same check and the renames (vad_filter as vad) in front of whisper-server,
// so the proxy never edits the upload: an accepted request is forwarded with
// the bytes the client sent. Lanes on any other backend are not checked.

// isWhisperCppLane reports a Model served by whisper-server.
func isWhisperCppLane(m *aiv1alpha2.Model) bool {
	if m == nil {
		return false
	}
	b, ok := backend.Get(m.Spec.Backend)
	return ok && b.Name() == backend.NameWhisperCpp
}

// refuseTranscriptionFields answers a transcription whose non-file fields the
// whispercpp lane m cannot honour, and reports whether it answered.
func (p *Proxy) refuseTranscriptionFields(w http.ResponseWriter, m *aiv1alpha2.Model, fields map[string][]string) bool {
	if !isWhisperCppLane(m) {
		return false
	}
	_, refused := backend.CheckWhisperCppFields(fields, backend.WhisperCppFieldCapsFromConfig(m.Spec.GetConfigMap()))
	if refused == nil {
		return false
	}
	code := validation.CodeInvalidFieldValue
	if refused.Unsupported {
		code = validation.CodeUnsupportedParameter
	}
	// A log line, not a metric label: the field name is the caller's text.
	slog.Info("transcription field refused", "event", "transcription_field_refused",
		"model", m.Name, "field", refused.Field, "code", code)
	p.writeLaneError(w, m, laneError{
		status:     http.StatusBadRequest,
		errType:    validation.ErrorTypeInvalidRequest,
		code:       code,
		message:    refused.Error(),
		param:      refused.Field,
		retryAfter: -1,
	})
	return true
}

// refuseTranscriptionRequest is refuseTranscriptionFields for a multipart
// transcription addressed to lane m. A request on another path, a lane that is
// not whispercpp and a body that is not a parseable form are left to the
// lane. The upload is read into the request's shared buffer (request_body.go),
// which the forward then takes as is; a job's input streamed from the spool
// is read from its file, dropped from the page cache, and left to be sent from
// its start (spooledBody.fields).
func (p *Proxy) refuseTranscriptionRequest(w http.ResponseWriter, r *http.Request, m *aiv1alpha2.Model) bool {
	if r.Method != http.MethodPost || r.URL.Path != pathAudioTranscriptions || !isWhisperCppLane(m) ||
		r.Body == nil || r.Body == http.NoBody {
		return false
	}
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "multipart/form-data" || params["boundary"] == "" {
		return false
	}
	var fields map[string][]string
	var err error
	if streamed, ok := streamedBody(r); ok {
		fields, err = streamed.fields(params["boundary"])
	} else {
		var body []byte
		if body, err = bufferRequestBody(r); err != nil {
			return false
		}
		fields, err = multipartFields(bytes.NewReader(body), params["boundary"])
	}
	if err != nil {
		return false
	}
	return p.refuseTranscriptionFields(w, m, fields)
}

// diarizeASRField reports a field of a diarize request that its transcription
// step forwards to the ASR lane. The step sets response_format and the
// timestamp granularities itself; the diarize and speaker fields go to the
// diarization lane or to nobody.
func diarizeASRField(field string) bool {
	switch field {
	case "background", formDiarize, formDiarizationModel, "response_format", "stream",
		formTimestampGranularity, "timestamp_granularities":
		return false
	}
	for _, f := range diarizeSpeakerFields {
		if field == f {
			return false
		}
	}
	return true
}

// diarizeASRFields are the fields of a diarize request as its transcription
// step will send them.
func diarizeASRFields(fields map[string][]string) map[string][]string {
	out := map[string][]string{"response_format": {"verbose_json"}, formTimestampGranularity: {"word", "segment"}}
	for name, values := range fields {
		if diarizeASRField(name) {
			out[name] = values
		}
	}
	return out
}
