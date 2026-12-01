// Package voiceloop is a demonstrator for the flexinfer voice stack's full
// conversational loop: speech-in → transcription (ASR) → chat (LLM) →
// speech-out (TTS), all through the single flexinfer-proxy base URL.
//
// It exercises three OpenAI-compatible routes the proxy now exposes:
//
//	POST /v1/audio/transcriptions  → `asr` label, whisper.cpp lane (gfx906)  [ASR]
//	POST /v1/chat/completions      → `workhorse` label, Qwen3.8-27B (gfx1100) [LLM]
//	POST /v1/audio/speech          → a speech lane (Orpheus tokens + SNAC decode,
//	                                 streamed) or the Kokoro sibling           [TTS]
//
// With Verify enabled, the TTS audio is fed back through ASR so the round-trip
// transcript can be compared to the model's reply — a machine check that the
// synthesized speech is intelligible, not just non-silent bytes.
//
// SpeakStream is the conformance client for the streamed speech route: it
// times the response against a listener who plays it as it arrives and reports
// first audio, the real-time factor and underruns (KT-TTS-STREAM).
package voiceloop
