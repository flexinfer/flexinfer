package runtime

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/flexinfer/flexinfer/backend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const whisperCppTestAudio = "RIFF\x00\x01\r\n--not-a-boundary\r\nmeeting-audio"

// whisperCppUpload builds a transcription upload: the fields in order, then
// the audio.
func whisperCppUpload(t *testing.T, fields [][2]string) (*http.Request, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		require.NoError(t, mw.WriteField(f[0], f[1]))
	}
	fw, err := mw.CreateFormFile("file", "meeting.wav")
	require.NoError(t, err)
	_, _ = fw.Write([]byte(whisperCppTestAudio))
	require.NoError(t, mw.Close())
	r := httptest.NewRequest(http.MethodPost, backend.WhisperCppInferencePath, bytes.NewReader(buf.Bytes()))
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r, buf.Bytes()
}

// forwardedForm parses the request as whisper-server would receive it.
func forwardedForm(t *testing.T, r *http.Request) (map[string][]string, string) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	require.Equal(t, int64(len(body)), r.ContentLength)
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	require.NoError(t, err)
	form, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).ReadForm(1 << 20)
	require.NoError(t, err)
	file, err := form.File["file"][0].Open()
	require.NoError(t, err)
	audio, err := io.ReadAll(file)
	require.NoError(t, err)
	return form.Value, string(audio)
}

func TestWhisperCppRequestRewritesAcceptedFields(t *testing.T) {
	r, _ := whisperCppUpload(t, [][2]string{
		{"model", "asr"}, {"vad_filter", "True"}, {"prompt", "Terms: FHIR."}, {"carry_initial_prompt", "TRUE"},
		{"language", "en"}, {"response_format", "verbose_json"}, {"timestamp_granularities[]", "word"},
	})
	rec := httptest.NewRecorder()
	require.True(t, adaptWhisperCppRequest(rec, r, backend.WhisperCppFieldCaps{VAD: true}), rec.Body.String())

	fields, audio := forwardedForm(t, r)
	assert.Equal(t, []string{"true"}, fields["vad"], "vad_filter reaches whisper-server as the vad it reads")
	assert.NotContains(t, fields, "vad_filter")
	assert.Equal(t, []string{"true"}, fields["carry_initial_prompt"], "parse_str_to_bool reads TRUE as false")
	assert.Equal(t, []string{"Terms: FHIR."}, fields["prompt"])
	assert.Equal(t, []string{"en"}, fields["language"])
	assert.Equal(t, []string{"word"}, fields["timestamp_granularities[]"])
	assert.Equal(t, whisperCppTestAudio, audio, "the audio is forwarded byte for byte")
}

func TestWhisperCppRequestWithoutRewritesIsForwardedByteForByte(t *testing.T) {
	r, sent := whisperCppUpload(t, [][2]string{
		{"model", "asr"}, {"language", "en"}, {"prompt", "x"}, {"temperature", "0.2"}, {"vad", "false"},
	})
	contentType := r.Header.Get("Content-Type")
	require.True(t, adaptWhisperCppRequest(httptest.NewRecorder(), r, backend.WhisperCppFieldCaps{}))
	got, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	assert.Equal(t, sent, got)
	assert.Equal(t, contentType, r.Header.Get("Content-Type"))
}

func TestWhisperCppRequestRefusesWhatTheServerWouldIgnore(t *testing.T) {
	for name, tc := range map[string]struct {
		fields [][2]string
		caps   backend.WhisperCppFieldCaps
		code   string
		param  string
	}{
		"hotwords":                {[][2]string{{"hotwords", "FHIR Kubernetes"}}, backend.WhisperCppFieldCaps{VAD: true}, "unsupported_parameter", "hotwords"},
		"vad without a VAD model": {[][2]string{{"vad_filter", "true"}}, backend.WhisperCppFieldCaps{}, "unsupported_parameter", "vad_filter"},
		"unknown field":           {[][2]string{{"batch_size", "8"}}, backend.WhisperCppFieldCaps{}, "unsupported_parameter", "batch_size"},
		"a number stof throws on": {[][2]string{{"temperature", "warm"}}, backend.WhisperCppFieldCaps{}, "invalid_field_value", "temperature"},
		"words without verbose":   {[][2]string{{"timestamp_granularities[]", "word"}}, backend.WhisperCppFieldCaps{}, "invalid_field_value", "timestamp_granularities[]"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := whisperCppUpload(t, tc.fields)
			rec := httptest.NewRecorder()
			require.False(t, adaptWhisperCppRequest(rec, r, tc.caps))
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			var envelope struct {
				Error struct {
					Type, Code, Message string
					Param               *string
				}
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope), rec.Body.String())
			assert.Equal(t, "invalid_request_error", envelope.Error.Type)
			assert.Equal(t, tc.code, envelope.Error.Code)
			require.NotNil(t, envelope.Error.Param)
			assert.Equal(t, tc.param, *envelope.Error.Param)
			assert.Contains(t, envelope.Error.Message, tc.param)
		})
	}
}

func TestWhisperCppRequestLeavesOtherRequestsAlone(t *testing.T) {
	caps := backend.WhisperCppFieldCaps{}
	for name, r := range map[string]*http.Request{
		"health":        httptest.NewRequest(http.MethodGet, "/health", nil),
		"a JSON body":   httptest.NewRequest(http.MethodPost, backend.WhisperCppInferencePath, bytes.NewReader([]byte(`{"hotwords":"x"}`))),
		"another path":  httptest.NewRequest(http.MethodPost, "/load", bytes.NewReader([]byte("x"))),
		"a broken form": httptest.NewRequest(http.MethodPost, backend.WhisperCppInferencePath, bytes.NewReader([]byte("--b\r\nnot a part"))),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "a JSON body" {
				r.Header.Set("Content-Type", "application/json")
			}
			if name == "a broken form" {
				r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
			}
			rec := httptest.NewRecorder()
			assert.True(t, adaptWhisperCppRequest(rec, r, caps))
			assert.Zero(t, rec.Body.Len())
		})
	}
	t.Run("a broken form reaches whisper-server whole", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, backend.WhisperCppInferencePath, bytes.NewReader([]byte("--b\r\nnot a part")))
		r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
		require.True(t, adaptWhisperCppRequest(httptest.NewRecorder(), r, caps))
		got, _ := io.ReadAll(r.Body)
		assert.Equal(t, "--b\r\nnot a part", string(got))
	})
}

func TestWhisperCppCapsFromArgs(t *testing.T) {
	model := filepath.Join(t.TempDir(), "ggml-silero-v6.2.0.bin")
	require.NoError(t, os.WriteFile(model, []byte("ggml"), 0o600))
	assert.True(t, whisperCppCapsFromArgs([]string{"--port", "8000", "--vad-model", model}).VAD)
	assert.False(t, whisperCppCapsFromArgs([]string{"--vad-model", model + ".missing"}).VAD,
		"a config naming a model this image lacks gives no VAD: the request is refused instead of failing in whisper_full")
	assert.False(t, whisperCppCapsFromArgs([]string{"--port", "8000"}).VAD)
	assert.Nil(t, ingressRequestAdapter(backend.NameLlamaCpp, nil))
	assert.NotNil(t, ingressRequestAdapter(backend.NameWhisperCpp, nil))
}

// TestModelIngressAppliesTheRequestAdapter: the adapter runs in front of the
// backend, and a refused request never reaches it.
func TestModelIngressAppliesTheRequestAdapter(t *testing.T) {
	var got map[string][]string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseMultipartForm(1<<20))
		got = r.MultipartForm.Value
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer upstream.Close()
	ingress, err := newModelIngress(freeIngressTestPort(t), int32(upstream.Listener.Addr().(*net.TCPAddr).Port))
	require.NoError(t, err)
	defer ingress.close()
	ingress.adaptRequest = ingressRequestAdapter(backend.NameWhisperCpp, nil)

	r, _ := whisperCppUpload(t, [][2]string{{"vad_filter", "false"}, {"prompt", "x"}})
	rec := httptest.NewRecorder()
	ingress.ServeHTTP(rec, r)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"false"}, got["vad"])
	assert.NotContains(t, got, "vad_filter")

	got = nil
	r, _ = whisperCppUpload(t, [][2]string{{"hotwords", "x"}})
	rec = httptest.NewRecorder()
	ingress.ServeHTTP(rec, r)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Nil(t, got, "whisper-server never sees a refused request")
}
