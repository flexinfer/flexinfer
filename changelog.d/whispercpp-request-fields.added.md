Request-field contract for `whispercpp` transcription lanes (E2b, one ASR path). whisper-server
silently ignores a multipart field it does not read, so a caller moving from faster-whisper lost
`hotwords` and `vad_filter` with a 200. The proxy now refuses such a field with a typed 400 in the
error envelope (`unsupported_parameter`, or `invalid_field_value` for a value the server would
misread or answer 500 for) before the request queues, cold-starts or becomes a diarize job, and
the runtime ingress applies the same check and renames `vad_filter` to the `vad` whisper-server
reads. New Model config keys `vadModel` (`--vad-model`) and `vad` (`--vad`). The field table, with
the whisper.cpp v1.9.6 source line of each field, is in `docs/operations/whispercpp-asr.md`.
`build/Dockerfile.runtime-gfx906-whispercpp` is the off-CI layer that puts whisper.cpp v1.9.6 and
the Silero VAD model on a gfx906 runtime digest. Nothing live changes: the proxy and runtime
images are pinned by digest, and no Model sets `vadModel` yet.
