package voiceloop

// Config holds the per-run knobs for the conversational loop.
type Config struct {
	// ChatModel is the OpenAI `model` for /v1/chat/completions: a Model CR
	// name or a service label such as `workhorse`. Resolved by the proxy's
	// model router.
	ChatModel string
	// ASRModel is the `model` for /v1/audio/transcriptions: a Whisper Model
	// CR name or the `asr` service label.
	ASRModel string
	// TTSModel is the `model` for /v1/audio/speech: a speech lane or its
	// service label (streamed Orpheus), or the Kokoro sibling's "kokoro".
	TTSModel string
	// Voice is a voice the TTS model lists (a lane's are in its descriptor,
	// GET /v1/models/{name}; Kokoro: e.g. "af_heart").
	Voice string
	// Format is the TTS response audio format ("wav", "mp3", ...).
	Format string
	// System is an optional system prompt prepended to the chat turn.
	System string
	// MaxTokens caps the chat reply length.
	MaxTokens int
	// Stream, when true, reads the TTS response as a stream and records what
	// a listener playing it as it arrives would have heard (Result.Speech).
	Stream bool
	// Verify, when true, transcribes the TTS output back through ASR so the
	// round-trip transcript can be compared to Reply (intelligibility check).
	Verify bool
}

// Result captures every stage of one loop pass.
type Result struct {
	// Transcript is the ASR output of the input audio (empty for text input).
	Transcript string
	// Prompt is the text actually sent to the LLM (Transcript or the raw text).
	Prompt string
	// Reply is the LLM's assistant message.
	Reply string
	// Audio is the synthesized speech bytes for Reply.
	Audio []byte
	// ContentType is the TTS response Content-Type (e.g. "audio/wav").
	ContentType string
	// Speech is the timing of the TTS stream (Stream only).
	Speech *SpeechStream
	// Verification is the round-trip ASR transcript of Audio (Verify only).
	Verification string
}
