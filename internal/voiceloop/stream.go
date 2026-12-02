package voiceloop

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SpeechStream is what a listener of one streamed /v1/audio/speech response
// experienced. The listener modelled here starts playing at the first audio
// byte and never pauses on purpose, so every number is the worst case for a
// player with no buffer of its own.
type SpeechStream struct {
	// Audio is the whole response body. A streamed WAV's header is rewritten
	// with its real length, so the bytes are a valid file.
	Audio       []byte
	ContentType string
	// Model and DecodeModel are the lanes the proxy says served the request
	// (empty for a sibling service such as Kokoro).
	Model       string
	DecodeModel string
	Activation  string
	SampleRate  int

	// FirstAudio is the time from sending the request to the first audio
	// byte (after a WAV header).
	FirstAudio time.Duration
	// Wall is the time from sending the request to the last byte.
	Wall         time.Duration
	AudioSeconds float64
	// RealtimeFactor is AudioSeconds over Wall.
	RealtimeFactor float64
	// Underruns counts arrivals that came after playback had run out of
	// audio; Stalled is the silence those added up to.
	Underruns int
	Stalled   time.Duration
	// MinLead is the least audio the listener had in hand when more arrived,
	// negative for an underrun. Zero when the audio came in one piece.
	MinLead time.Duration
	Reads   int
	// Server holds the proxy's own account of the stream, from the response
	// trailers (X-FlexInfer-Speech-*), keyed without the prefix.
	Server map[string]string
}

const speechTrailerPrefix = "X-Flexinfer-Speech-"

// SpeakStream posts text to /v1/audio/speech and reads the response as it
// arrives, timing each piece against a listener playing it.
func (c *Client) SpeakStream(ctx context.Context, text, voice, model, format string) (*SpeechStream, error) {
	payload, err := json.Marshal(map[string]any{
		"model": model, "voice": voice, "input": text, "response_format": format,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal speech request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/audio/speech", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("new speech request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	sent := time.Now()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("speech http do: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("speech: status %d: %s", resp.StatusCode, truncate(body, 512))
	}

	s := &SpeechStream{
		ContentType: resp.Header.Get("Content-Type"),
		Model:       resp.Header.Get("X-FlexInfer-Speech-Model"),
		DecodeModel: resp.Header.Get("X-FlexInfer-Speech-Decode-Model"),
		Activation:  resp.Header.Get("X-FlexInfer-Activation"),
		Server:      map[string]string{},
	}
	wav := strings.HasPrefix(s.ContentType, "audio/wav") || strings.HasPrefix(s.ContentType, "audio/x-wav")
	header := 0
	if wav {
		header = wavHeaderBytes
	}
	bytesPerSecond := 0
	if rate, err := strconv.Atoi(resp.Header.Get("X-FlexInfer-Speech-Sample-Rate")); err == nil && rate > 0 {
		s.SampleRate, bytesPerSecond = rate, rate*2
	}

	var firstAt time.Time
	var body bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			now := time.Now()
			before := body.Len()
			body.Write(buf[:n])
			if bytesPerSecond == 0 && wav && body.Len() >= wavHeaderBytes {
				s.SampleRate = int(binary.LittleEndian.Uint32(body.Bytes()[24:28]))
				bytesPerSecond = int(binary.LittleEndian.Uint32(body.Bytes()[28:32]))
			}
			if !wav && bytesPerSecond == 0 {
				// Raw samples with no rate given: the OpenAI default.
				s.SampleRate, bytesPerSecond = 24000, 48000
			}
			if body.Len() > header && bytesPerSecond > 0 {
				if firstAt.IsZero() {
					firstAt = now
					s.FirstAudio = now.Sub(sent)
				} else if had := before - header; had > 0 {
					// Audio in hand when this piece arrived: what was
					// received less what has been played, and playback
					// does not advance while it is stalled.
					lead := time.Duration(float64(had)/float64(bytesPerSecond)*float64(time.Second)) - (now.Sub(firstAt) - s.Stalled)
					if s.Reads == 0 || lead < s.MinLead {
						s.MinLead = lead
					}
					if lead < 0 {
						// Playback had stopped; it resumes now.
						s.Underruns++
						s.Stalled -= lead
					}
					s.Reads++
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, fmt.Errorf("read speech body after %d bytes: %w", body.Len(), rerr)
		}
	}
	s.Wall = time.Since(sent)
	s.Audio = body.Bytes()
	if audio := len(s.Audio) - header; audio > 0 && bytesPerSecond > 0 {
		s.AudioSeconds = float64(audio) / float64(bytesPerSecond)
		s.RealtimeFactor = s.AudioSeconds / s.Wall.Seconds()
	}
	if wav {
		finalizeWAV(s.Audio)
	}
	for name, values := range resp.Trailer {
		if strings.HasPrefix(name, speechTrailerPrefix) && len(values) > 0 {
			s.Server[strings.ToLower(strings.TrimPrefix(name, speechTrailerPrefix))] = values[0]
		}
	}
	return s, nil
}

const wavHeaderBytes = 44

// finalizeWAV writes the real sizes into a streamed WAV header, which carries
// 0xFFFFFFFF for both because the length was not known when it was sent.
func finalizeWAV(doc []byte) {
	if len(doc) < wavHeaderBytes || string(doc[0:4]) != "RIFF" || string(doc[36:40]) != "data" {
		return
	}
	if binary.LittleEndian.Uint32(doc[40:44]) != 0xFFFFFFFF {
		return
	}
	binary.LittleEndian.PutUint32(doc[4:8], uint32(len(doc)-8))
	binary.LittleEndian.PutUint32(doc[40:44], uint32(len(doc)-wavHeaderBytes))
}

// SpeechSummary is the conformance figures over repeated streams of one text.
type SpeechSummary struct {
	Runs               int     `json:"runs"`
	FirstAudioP50Ms    float64 `json:"first_audio_p50_ms"`
	FirstAudioMaxMs    float64 `json:"first_audio_max_ms"`
	AudioSeconds       float64 `json:"audio_seconds"`
	RealtimeFactorMin  float64 `json:"realtime_factor_min"`
	RealtimeFactorP50  float64 `json:"realtime_factor_p50"`
	Underruns          int     `json:"underruns"`
	StalledMs          float64 `json:"stalled_ms"`
	MinLeadMs          float64 `json:"min_lead_ms"`
	ServerUnderruns    int     `json:"server_underruns"`
	ServerFirstAudioMs float64 `json:"server_first_audio_p50_ms"`
}

// SummarizeSpeech reduces runs to the figures KT-TTS-STREAM reads.
func SummarizeSpeech(runs []*SpeechStream) SpeechSummary {
	out := SpeechSummary{Runs: len(runs)}
	if len(runs) == 0 {
		return out
	}
	var first, rtf, serverFirst []float64
	out.MinLeadMs = float64(runs[0].MinLead.Milliseconds())
	for _, r := range runs {
		first = append(first, float64(r.FirstAudio.Microseconds())/1000)
		rtf = append(rtf, r.RealtimeFactor)
		out.AudioSeconds += r.AudioSeconds
		out.Underruns += r.Underruns
		out.StalledMs += float64(r.Stalled.Microseconds()) / 1000
		out.MinLeadMs = min(out.MinLeadMs, float64(r.MinLead.Milliseconds()))
		if n, err := strconv.Atoi(r.Server["underruns"]); err == nil {
			out.ServerUnderruns += n
		}
		if ms, err := strconv.ParseFloat(r.Server["first-audio-ms"], 64); err == nil {
			serverFirst = append(serverFirst, ms)
		}
	}
	out.FirstAudioP50Ms, out.FirstAudioMaxMs = median(first), first[len(first)-1]
	out.RealtimeFactorP50, out.RealtimeFactorMin = median(rtf), rtf[0]
	out.ServerFirstAudioMs = median(serverFirst)
	return out
}

// median sorts v in place and returns its middle value, 0 when empty.
func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sort.Float64s(v)
	if len(v)%2 == 1 {
		return v[len(v)/2]
	}
	return (v[len(v)/2-1] + v[len(v)/2]) / 2
}
