package voiceloop

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamedWAVHeader is a 24 kHz mono 16-bit header of unknown length.
func streamedWAVHeader() []byte {
	h := make([]byte, 0, 44)
	h = append(h, "RIFF"...)
	h = binary.LittleEndian.AppendUint32(h, 0xFFFFFFFF)
	h = append(h, "WAVEfmt "...)
	h = binary.LittleEndian.AppendUint32(h, 16)
	h = binary.LittleEndian.AppendUint16(h, 1)
	h = binary.LittleEndian.AppendUint16(h, 1)
	h = binary.LittleEndian.AppendUint32(h, 24000)
	h = binary.LittleEndian.AppendUint32(h, 48000)
	h = binary.LittleEndian.AppendUint16(h, 2)
	h = binary.LittleEndian.AppendUint16(h, 16)
	h = append(h, "data"...)
	return binary.LittleEndian.AppendUint32(h, 0xFFFFFFFF)
}

// speechServer streams pieces of audio (seconds each) with a pause before
// each one, the way a speech lane's pipeline answers.
func speechServer(t *testing.T, wav bool, pieces []float64, pauses []time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/audio/speech", r.URL.Path)
		w.Header().Set("X-FlexInfer-Speech-Model", "orpheus-3b-radeonvii")
		w.Header().Set("X-FlexInfer-Speech-Decode-Model", "snac-decode")
		w.Header().Set("X-FlexInfer-Speech-Sample-Rate", "24000")
		w.Header().Set("Trailer", "X-FlexInfer-Speech-Underruns, X-FlexInfer-Speech-First-Audio-Ms")
		if wav {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(streamedWAVHeader())
		} else {
			w.Header().Set("Content-Type", "audio/pcm;rate=24000;channels=1")
		}
		for i, seconds := range pieces {
			time.Sleep(pauses[i])
			_, _ = w.Write(make([]byte, int(seconds*48000)))
			w.(http.Flusher).Flush()
		}
		w.Header().Set("X-FlexInfer-Speech-Underruns", "0")
		w.Header().Set("X-FlexInfer-Speech-First-Audio-Ms", "412")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSpeakStreamTimesAStreamThatKeepsUp(t *testing.T) {
	ms := time.Millisecond
	srv := speechServer(t, true, []float64{0.5, 0.5, 0.5}, []time.Duration{30 * ms, 50 * ms, 50 * ms})
	c := NewClient(srv.URL, srv.Client())

	s, err := c.SpeakStream(context.Background(), "hello", "leo", "orpheus-tts", "wav")
	require.NoError(t, err)

	assert.Equal(t, "orpheus-3b-radeonvii", s.Model)
	assert.Equal(t, "snac-decode", s.DecodeModel)
	assert.Equal(t, 24000, s.SampleRate)
	assert.InDelta(t, 1.5, s.AudioSeconds, 0.001, "the WAV header is not audio")
	assert.GreaterOrEqual(t, s.FirstAudio, 30*ms)
	assert.Less(t, s.FirstAudio, s.Wall)
	assert.Greater(t, s.RealtimeFactor, 1.0)
	assert.Zero(t, s.Underruns)
	assert.Positive(t, s.MinLead, "each piece arrived with audio still in hand")
	assert.Equal(t, map[string]string{"underruns": "0", "first-audio-ms": "412"}, s.Server)

	require.Len(t, s.Audio, 44+72000)
	assert.Equal(t, uint32(72000), binary.LittleEndian.Uint32(s.Audio[40:44]), "the saved file carries its real length")
	assert.Equal(t, uint32(36+72000), binary.LittleEndian.Uint32(s.Audio[4:8]))
}

// A piece that arrives after the audio before it has been played is an
// underrun; the silence it caused does not count against the next piece.
func TestSpeakStreamCountsUnderruns(t *testing.T) {
	ms := time.Millisecond
	srv := speechServer(t, false, []float64{0.1, 1.0, 0.1}, []time.Duration{0, 300 * ms, 50 * ms})
	c := NewClient(srv.URL, srv.Client())

	s, err := c.SpeakStream(context.Background(), "hello", "leo", "orpheus-tts", "pcm")
	require.NoError(t, err)

	assert.Equal(t, 1, s.Underruns, "the second piece came 200 ms late; the third came in time")
	assert.Greater(t, s.Stalled, 100*ms, "the stall is the lateness, about 200 ms")
	assert.Less(t, s.Stalled, 2*time.Second)
	assert.Negative(t, s.MinLead)
	assert.InDelta(t, 1.2, s.AudioSeconds, 0.001)
}

func TestSpeakStreamReportsTheErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"voice_not_found","message":"voice \"alloy\" is not one of the lane's voices"}}`))
	}))
	defer srv.Close()

	_, err := NewClient(srv.URL, srv.Client()).SpeakStream(context.Background(), "hello", "alloy", "orpheus-tts", "wav")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status 400")
	assert.Contains(t, err.Error(), "voice_not_found")
}

func TestRunWithStreamRecordsTheSpeechTiming(t *testing.T) {
	srv, calls := fakeStack(t)
	c := NewClient(srv.URL, srv.Client())

	res, err := Run(context.Background(), c, Config{
		ChatModel: "gemma4-26b-a4b-gptq", TTSModel: "kokoro", Voice: "af_heart", Format: "wav", MaxTokens: 128, Stream: true,
	}, nil, "", "what time is the meeting")
	require.NoError(t, err)

	require.NotNil(t, res.Speech)
	assert.Equal(t, res.Speech.Audio, res.Audio)
	assert.Contains(t, string(res.Audio), "synthetic-wav-bytes")
	assert.Equal(t, []string{"chat", "tts"}, *calls)
}

func TestSummarizeSpeech(t *testing.T) {
	ms := time.Millisecond
	got := SummarizeSpeech([]*SpeechStream{
		{FirstAudio: 500 * ms, RealtimeFactor: 1.3, AudioSeconds: 6, MinLead: 40 * ms, Server: map[string]string{"underruns": "0", "first-audio-ms": "480"}},
		{FirstAudio: 700 * ms, RealtimeFactor: 1.1, AudioSeconds: 6, MinLead: -20 * ms, Underruns: 1, Stalled: 20 * ms, Server: map[string]string{"underruns": "1", "first-audio-ms": "690"}},
		{FirstAudio: 600 * ms, RealtimeFactor: 1.2, AudioSeconds: 6, MinLead: 90 * ms, Server: map[string]string{"underruns": "0", "first-audio-ms": "590"}},
	})

	assert.Equal(t, SpeechSummary{
		Runs: 3, FirstAudioP50Ms: 600, FirstAudioMaxMs: 700, AudioSeconds: 18,
		RealtimeFactorMin: 1.1, RealtimeFactorP50: 1.2, Underruns: 1, StalledMs: 20, MinLeadMs: -20,
		ServerUnderruns: 1, ServerFirstAudioMs: 590,
	}, got)
	assert.Equal(t, SpeechSummary{}, SummarizeSpeech(nil))
}
