// Command voice-loop is a demonstrator for the flexinfer voice stack's full
// conversational loop (ASR → LLM → TTS) through a single proxy base URL.
//
// Usage:
//
//	voice-loop -proxy http://localhost:18080 -text "what time is the meeting" -out reply.wav -verify
//	voice-loop -proxy http://localhost:18080 -audio question.wav -out reply.wav -verify
//
// With -verify the synthesized reply is transcribed back through Whisper so the
// round-trip transcript can be eyeballed against the model's reply.
//
// With -speak the loop is skipped and the text goes straight to the speech
// route, read as a stream and timed against a listener who plays it as it
// arrives. This is the conformance client for a speech lane (KT-TTS-STREAM):
//
//	voice-loop -proxy http://10.43.49.107 -tts-model orpheus-tts -voice leo \
//	    -speak "The quick brown fox." -repeat 10 -json
//	voice-loop -proxy ... -tts-model orpheus-tts -voice leo -speak-file passage.txt -format pcm -out passage.pcm
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/flexinfer/flexinfer/internal/voiceloop"
)

func main() {
	proxy := flag.String("proxy", "http://localhost:18080", "flexinfer proxy base URL")
	audioPath := flag.String("audio", "", "path to an input audio file (speech). Mutually exclusive with -text")
	text := flag.String("text", "", "input text (skips ASR). Mutually exclusive with -audio")
	// The gemma4 26B default was retired with its lanes on 2026-09-13; the
	// `workhorse` service label resolves to whichever Qwen3.8-27B lane is Ready.
	chatModel := flag.String("chat-model", "workhorse", "chat model for /v1/chat/completions")
	// The `asr` service label resolves to the Ready ASR lane: since 2026-11-02
	// that is whisper-large-v3-turbo-radeonvii (whisper.cpp on gfx906). The old
	// default named the gfx1100 vLLM lane, parked since 2026-06-23, which the
	// proxy answers with 404 model_parked.
	asrModel := flag.String("asr-model", "asr", "ASR model or service label for /v1/audio/transcriptions")
	ttsModel := flag.String("tts-model", "kokoro", "TTS model for /v1/audio/speech: a speech lane, its service label, or kokoro")
	voice := flag.String("voice", "af_heart", "voice id (a speech lane lists its voices in GET /v1/models/{name})")
	format := flag.String("format", "wav", "TTS audio format (a speech lane: wav, pcm)")
	stream := flag.Bool("stream", false, "read the TTS response as a stream and report first audio, real-time factor and underruns")
	speak := flag.String("speak", "", "speak this text and report the stream's timing; skips ASR and chat")
	speakFile := flag.String("speak-file", "", "like -speak, with the text read from a file")
	repeat := flag.Int("repeat", 1, "with -speak: number of requests, one after another")
	asJSON := flag.Bool("json", false, "with -speak: print one JSON object per request and a summary")
	system := flag.String("system", "You are a concise voice assistant. Answer in one short sentence.", "system prompt")
	maxTokens := flag.Int("max-tokens", 256, "max chat reply tokens")
	out := flag.String("out", "reply.wav", "output path for synthesized reply audio")
	verify := flag.Bool("verify", false, "transcribe the TTS output back through ASR (intelligibility check)")
	flag.Parse()

	if *speak != "" || *speakFile != "" {
		if err := runSpeak(*proxy, *speak, *speakFile, *out, *ttsModel, *voice, *format, *repeat, *asJSON); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}

	if err := run(*proxy, *audioPath, *text, *out, voiceloop.Config{
		ChatModel: *chatModel,
		ASRModel:  *asrModel,
		TTSModel:  *ttsModel,
		Voice:     *voice,
		Format:    *format,
		System:    *system,
		MaxTokens: *maxTokens,
		Stream:    *stream,
		Verify:    *verify,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(proxy, audioPath, text, out string, cfg voiceloop.Config) error {
	if (audioPath == "") == (text == "") {
		return fmt.Errorf("provide exactly one of -audio or -text")
	}

	var audio []byte
	var audioName string
	if audioPath != "" {
		b, err := os.ReadFile(audioPath)
		if err != nil {
			return fmt.Errorf("read audio: %w", err)
		}
		audio = b
		audioName = audioPath
	}

	c := voiceloop.NewClient(proxy, nil)
	res, err := voiceloop.Run(context.Background(), c, cfg, audio, audioName, text)
	if err != nil {
		return err
	}

	if res.Transcript != "" {
		fmt.Printf("ASR transcript : %s\n", res.Transcript)
	}
	fmt.Printf("LLM reply      : %s\n", res.Reply)
	if err := os.WriteFile(out, res.Audio, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}
	fmt.Printf("TTS audio      : %d bytes (%s) → %s\n", len(res.Audio), res.ContentType, out)
	if res.Speech != nil {
		printSpeech(res.Speech)
	}
	if cfg.Verify {
		fmt.Printf("Round-trip ASR : %s\n", res.Verification)
	}
	return nil
}

// speechReport is one -speak request in -json output.
type speechReport struct {
	Run            int               `json:"run"`
	Model          string            `json:"model,omitempty"`
	DecodeModel    string            `json:"decode_model,omitempty"`
	Activation     string            `json:"activation,omitempty"`
	ContentType    string            `json:"content_type"`
	Bytes          int               `json:"bytes"`
	FirstAudioMs   float64           `json:"first_audio_ms"`
	WallMs         float64           `json:"wall_ms"`
	AudioSeconds   float64           `json:"audio_seconds"`
	RealtimeFactor float64           `json:"realtime_factor"`
	Underruns      int               `json:"underruns"`
	StalledMs      float64           `json:"stalled_ms"`
	MinLeadMs      float64           `json:"min_lead_ms"`
	Server         map[string]string `json:"server,omitempty"`
}

func ms(d interface{ Microseconds() int64 }) float64 { return float64(d.Microseconds()) / 1000 }

// runSpeak streams text through the speech route repeat times and reports
// each stream's timing. The last response is written to out.
func runSpeak(proxy, text, file, out, model, voice, format string, repeat int, asJSON bool) error {
	if (text == "") == (file == "") {
		return fmt.Errorf("provide exactly one of -speak or -speak-file")
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read %s: %w", file, err)
		}
		text = string(b)
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("nothing to speak")
	}
	c := voiceloop.NewClient(proxy, nil)
	var runs []*voiceloop.SpeechStream
	for i := 1; i <= max(repeat, 1); i++ {
		s, err := c.SpeakStream(context.Background(), text, voice, model, format)
		if err != nil {
			return fmt.Errorf("request %d: %w", i, err)
		}
		runs = append(runs, s)
		if asJSON {
			line, err := json.Marshal(speechReport{
				Run: i, Model: s.Model, DecodeModel: s.DecodeModel, Activation: s.Activation, ContentType: s.ContentType,
				Bytes: len(s.Audio), FirstAudioMs: ms(s.FirstAudio), WallMs: ms(s.Wall), AudioSeconds: s.AudioSeconds,
				RealtimeFactor: s.RealtimeFactor, Underruns: s.Underruns, StalledMs: ms(s.Stalled), MinLeadMs: ms(s.MinLead),
				Server: s.Server,
			})
			if err != nil {
				return err
			}
			fmt.Println(string(line))
		} else {
			fmt.Printf("request %d\n", i)
			printSpeech(s)
		}
	}
	last := runs[len(runs)-1]
	if out != "" {
		if err := os.WriteFile(out, last.Audio, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", out, err)
		}
	}
	summary := voiceloop.SummarizeSpeech(runs)
	if asJSON {
		line, err := json.Marshal(map[string]any{"summary": summary})
		if err != nil {
			return err
		}
		fmt.Println(string(line))
		return nil
	}
	fmt.Printf("summary        : %d request(s), first audio p50 %.0f ms (max %.0f), real-time factor p50 %.2f (min %.2f), %d underrun(s)\n",
		summary.Runs, summary.FirstAudioP50Ms, summary.FirstAudioMaxMs, summary.RealtimeFactorP50, summary.RealtimeFactorMin, summary.Underruns)
	return nil
}

func printSpeech(s *voiceloop.SpeechStream) {
	fmt.Printf("TTS stream     : first audio %.0f ms, %.2f s of audio in %.2f s (real-time factor %.2f), %d underrun(s), least lead %.0f ms\n",
		ms(s.FirstAudio), s.AudioSeconds, s.Wall.Seconds(), s.RealtimeFactor, s.Underruns, ms(s.MinLead))
	if s.Model != "" {
		fmt.Printf("TTS lanes      : %s, decoded by %s\n", s.Model, s.DecodeModel)
	}
}
