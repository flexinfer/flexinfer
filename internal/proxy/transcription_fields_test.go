package proxy

import (
	"encoding/json"
	"net/http"
	"testing"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	"github.com/flexinfer/flexinfer/pkg/validation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

// vadLaneModel is the ASR lane with a VAD model in its config.
func vadLaneModel() *aiv1alpha2.Model {
	m := asrLaneModel("pyannote-vii")
	m.Spec.Config = &apiextensionsv1.JSON{Raw: []byte(`{"modelFile":"ggml.bin","vadModel":"` + backend.WhisperCppBundledVADModel + `"}`)}
	return m
}

type fieldRefusal struct {
	Error struct {
		Type      string          `json:"type"`
		Code      string          `json:"code"`
		Message   string          `json:"message"`
		Param     *string         `json:"param"`
		FlexInfer json.RawMessage `json:"flexinfer"`
	} `json:"error"`
}

// TestTranscriptionFieldsRefusedBeforeTheLane: a field whisper-server would
// ignore is answered with a typed 400 in the lane envelope and never reaches
// the lane.
func TestTranscriptionFieldsRefusedBeforeTheLane(t *testing.T) {
	for name, tc := range map[string]struct {
		lane   *aiv1alpha2.Model
		fields map[string]string
		code   string
		param  string
	}{
		"hotwords": {
			vadLaneModel(), map[string]string{"model": "whisper", "hotwords": "FHIR Kubernetes", "prompt": "Interview."},
			validation.CodeUnsupportedParameter, "hotwords",
		},
		"vad_filter on a lane without a VAD model": {
			asrLaneModel("pyannote-vii"), map[string]string{"model": "whisper", "vad_filter": "true"},
			validation.CodeUnsupportedParameter, "vad_filter",
		},
		"a field no server reads": {
			asrLaneModel(""), map[string]string{"model": "whisper", "batch_size": "8"},
			validation.CodeUnsupportedParameter, "batch_size",
		},
		"a temperature whisper-server would answer 500 for": {
			asrLaneModel(""), map[string]string{"model": "whisper", "temperature": "0.0,0.2"},
			validation.CodeInvalidFieldValue, "temperature",
		},
		"word timestamps without verbose_json": {
			asrLaneModel(""), map[string]string{"model": "whisper", "timestamp_granularities[]": "word"},
			validation.CodeInvalidFieldValue, "timestamp_granularities[]",
		},
		"streaming": {
			asrLaneModel(""), map[string]string{"model": "whisper", "stream": "true"},
			validation.CodeInvalidFieldValue, "stream",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiarizeFixture(t, tc.lane, diarizationLaneModel("pyannote-vii", true, ""))
			rec, _ := f.transcribe(t, tc.fields)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			var got fieldRefusal
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			assert.Equal(t, validation.ErrorTypeInvalidRequest, got.Error.Type)
			assert.Equal(t, tc.code, got.Error.Code)
			require.NotNil(t, got.Error.Param)
			assert.Equal(t, tc.param, *got.Error.Param)
			assert.Contains(t, got.Error.Message, "'"+tc.param+"'")
			assert.Contains(t, string(got.Error.FlexInfer), `"phase":"Ready"`, "the lane block of the error envelope")
			assert.Empty(t, rec.Header().Get("Retry-After"), "retrying the same request cannot help")
			assertNoUpstreamRequest(t, f)
			assert.Equal(t, 0, f.jobCount(t))
		})
	}
}

// TestTranscriptionFieldsAcceptedAreForwardedUnchanged: the proxy checks, the
// runtime ingress renames; an accepted upload leaves the proxy byte for byte.
func TestTranscriptionFieldsAcceptedAreForwardedUnchanged(t *testing.T) {
	for name, tc := range map[string]struct {
		lane   *aiv1alpha2.Model
		fields map[string]string
	}{
		"the faster-whisper fields on a lane with VAD": {vadLaneModel(), map[string]string{
			"model": "whisper", "language": "en", "response_format": "verbose_json", "timestamp_granularities[]": "word",
			"vad_filter": "true", "prompt": "Interview call. Terms: FHIR.", "temperature": "0",
		}},
		"vad_filter=false without a VAD model": {asrLaneModel(""), map[string]string{"model": "whisper", "vad_filter": "false"}},
		"server-native tuning":                 {asrLaneModel(""), map[string]string{"model": "whisper", "beam_size": "5", "carry_initial_prompt": "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiarizeFixture(t, tc.lane)
			rec, sent := f.transcribe(t, tc.fields)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, sent, <-f.bodies, "the lane gets the client's bytes")
		})
	}
}

// TestTranscriptionFieldsOnlyOnWhisperCppLanes: another backend's ASR lane has
// its own field set and is not checked.
func TestTranscriptionFieldsOnlyOnWhisperCppLanes(t *testing.T) {
	lane := asrLaneModel("")
	lane.Spec.Backend = "vllm"
	f := newDiarizeFixture(t, lane)
	rec, sent := f.transcribe(t, map[string]string{"model": "whisper", "hotwords": "FHIR", "vad_filter": "true"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, sent, <-f.bodies)
}

// TestDiarizeJobRefusesFieldsAtSubmission: a diarize request is checked as
// its transcription step will send it, so the refusal is the submission's
// answer and no job is created.
func TestDiarizeJobRefusesFieldsAtSubmission(t *testing.T) {
	f := newDiarizeFixture(t, asrLaneModel("pyannote-vii"), diarizationLaneModel("pyannote-vii", true, ""))
	rec, _ := f.transcribe(t, map[string]string{"model": "whisper", "diarize": "true", "num_speakers": "2", "hotwords": "FHIR"})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"code":"`+validation.CodeUnsupportedParameter+`"`)
	assert.Contains(t, rec.Body.String(), `"param":"hotwords"`)
	assert.Equal(t, 0, f.jobCount(t))
	assertNoUpstreamRequest(t, f)

	// The diarize fields themselves, json without verbose and a speaker
	// granularity are the job's own and are not the ASR lane's to refuse.
	rec, _ = f.transcribe(t, map[string]string{
		"model": "whisper", "num_speakers": "2", "response_format": "json", "timestamp_granularities[]": "speaker", "prompt": "Interview.",
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, f.jobCount(t))
}

func TestDiarizeASRFields(t *testing.T) {
	got := diarizeASRFields(map[string][]string{
		"model": {"whisper"}, "diarize": {"true"}, "num_speakers": {"2"}, "response_format": {"diarized_json"},
		"timestamp_granularities[]": {"speaker"}, "prompt": {"x"}, "background": {"true"}, "stream": {"false"},
	})
	assert.Equal(t, map[string][]string{
		"model": {"whisper"}, "prompt": {"x"},
		"response_format": {"verbose_json"}, "timestamp_granularities[]": {"word", "segment"},
	}, got)
}
