# ASR on the Radeon VII (whisper.cpp)

Speech-to-text through the Model API. The `whispercpp` backend runs whisper.cpp's `whisper-server`
inside the gfx906 runtime pod on `cblevins-radeonvii`, beside the retrieval plane, Orpheus and
pyannote. It serves the OpenAI `POST /v1/audio/transcriptions` contract through `flexinfer-proxy`.

Decision, kill-test and apply plan:
- `.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §4, §4.1 (KT-ASR results) and §4.2;
- the harness and evidence in `.loom/kt-asr-2026-10-30/`.

## Architecture

```
caller ──/v1/audio/transcriptions (multipart, model=<lane or label>)──> flexinfer-proxy
   └─> Model Service ─> runtime model ingress (adds OpenAI `words`) ─> whisper-server (gfx906)
```

- **Binary:** `/opt/whispercpp/bin/whisper-server` in the gfx906 runtime image.
  - whisper.cpp `v1.9.5` (`build/runtime.yaml` `whispercpp_version`), HIP build for gfx906.
  - Statically linked, so it never loads llama.cpp's `libggml` from `/opt/llamacpp/bin`.
- **Weights:** `HF://ggerganov/whisper.cpp` with `config.modelFile`, for example
  `ggml-large-v3-turbo-q8_0.bin`.
  - The Local cache prefetch downloads only that file.
- **Ingress:** whisper-server lists sub-word tokens under `segments[].words`.
  - The runtime ingress (`internal/runtime/whispercpp_words.go`) merges them into the OpenAI
    top-level `words` list (`{word, start, end, probability}`).
  - The transcription client's aligner reads that list. A whispercpp Model always gets this
    ingress, with or without `FLEXINFER_RUNTIME_REQUEST_DRAIN`.
- **Routing:** the proxy resolves the multipart `model` field like any other Model.
  - No static route or upstream env is involved.
  - LiteLLM advertises the lane as `audio_transcription` because its `serve-paths` is audio-only.

## Request contract

```bash
curl -sS http://flexinfer-proxy.flexinfer-system.svc/v1/audio/transcriptions \
  -F model=whisper-large-v3-turbo-radeonvii \
  -F response_format=verbose_json \
  -F 'timestamp_granularities[]=word' \
  -F file=@meeting.wav
```

- **Audio:** WAV, MP3, FLAC or OGG. The runtime image has no ffmpeg, so convert m4a and webm
  first.
- **`response_format`:** `json` (default), `text`, `srt`, `vtt` or `verbose_json`.
- **Optional fields:** see "Request fields" below. A field the lane cannot honour is refused with a
  400, never ignored.
- **Concurrency:** whisper-server handles one request at a time; later requests wait on its mutex.
- **Endpoints:** whisper-server also serves `POST /load`, which loads any server-side path, and
  `/inference`. The Model's `flexinfer.ai/serve-paths` must stay `/v1/audio/transcriptions` only.
- **Timeouts:** whisper-server sends nothing until the transcript is done.
  - The Model therefore sets `flexinfer.ai/lane-first-byte-budget`.
  - Size it for the longest recording you expect at the measured speed.

### Request fields

whisper-server reads a fixed set of multipart fields and ignores every other one without an error,
so a caller that moves here from faster-whisper would lose `hotwords` and `vad_filter` with a 200.
The lane's contract is `backend.CheckWhisperCppFields` (`backend/whispercpp_fields.go`):

- `flexinfer-proxy` checks every multipart transcription addressed to a `whispercpp` lane before it
  queues, cold-starts or becomes a job, and refuses with a 400 in the error envelope
  (`internal/proxy/transcription_fields.go`). It never edits the upload.
- The runtime ingress applies the same check in front of whisper-server and does the renames
  (`internal/runtime/whispercpp_fields.go`). It needs a runtime image built from a master with the
  contract; the whisper.cpp v1.9.6 layer's build gate checks that.

Source for every row: whisper.cpp **v1.9.6** `examples/server/server.cpp` (commit `96ec4d98`),
`get_req_parameters`. v1.9.5 reads the same fields; the server's request handling changed only in
the VAD language fix and the unix-socket bind.

| What the faster-whisper callers send | whisper-server | Name on this lane | Source line |
|---|---|---|---|
| `prompt` | supported, as the initial prompt of the first 30 s window | `prompt`; add `carry_initial_prompt=true` to prepend it to every window | 571, 575, 955 |
| `hotwords` | **not supported**: the server has no field for it | refused, 400 `unsupported_parameter`; put the terms in `prompt` | no `hotwords` in the file |
| `vad_filter` | supported under another name, and only when the server was started with `--vad-model` | `vad_filter` or `vad` (the ingress sends `vad`); needs `config.vadModel` on the Model, else 400 `unsupported_parameter` | 599, 261, 974 |
| `language` | supported; empty or `auto` detects | `language` (lane default `auto`) | 563 |
| `temperature` | supported, one number; the fallback step is `temperature_inc` | `temperature` (0–1); a list such as `0,0.2,0.4` is refused, 400 `invalid_field_value` | 583, 587 |
| word timestamps (`timestamp_granularities[]=word`) | the field is not read; `verbose_json` always lists tokens under `segments[].words` | `response_format=verbose_json`; the ingress adds the OpenAI top-level `words`. `timestamp_granularities[]` is accepted with `verbose_json` and refused without it | 637–641, 1150–1157 |

Also accepted, read by the server under the same name: `response_format` (`json`, `text`, `srt`,
`vtt`, `verbose_json`), `translate`, `detect_language`, `temperature_inc`, `beam_size`, `best_of`,
`max_context`, `max_len`, `split_on_word`, `no_timestamps`, `token_timestamps`, `audio_ctx`,
`offset_t`, `offset_n`, `duration`, `word_thold`, `entropy_thold`, `logprob_thold`,
`no_speech_thold`, `suppress_nst` (or `suppress_non_speech`), `no_language_probabilities`, and with
a VAD model `vad_threshold`, `vad_min_speech_duration_ms`, `vad_min_silence_duration_ms`,
`vad_max_speech_duration_s`, `vad_speech_pad_ms`, `vad_samples_overlap`. Read by the proxy: `model`,
`background`, `diarize` and the diarize job's `diarization_model`, `num_speakers`, `min_speakers`,
`max_speakers`.

Refused:

| Request | Status and code |
|---|---|
| a field the server does not read (`hotwords`, `chunking_strategy`, `word_timestamps`, anything unknown), or one the lane does not expose (`debug_mode`, `tinydiarize`) | 400 `unsupported_parameter`, `param` names the field |
| `vad=true`, `vad_filter=true` or a `vad_*` setting on a lane without `config.vadModel` | 400 `unsupported_parameter` |
| a number the server would parse with `std::stoi`/`std::stof` and answer 500 for, a boolean that is not one, a field sent twice, `stream=true`, another `response_format`, `timestamp_granularities[]` without `verbose_json` | 400 `invalid_field_value` |

Booleans may be spelled `true`/`false`, `1`/`0`, `yes`/`no` in any case. whisper-server itself reads
only the exact strings `true`, `1`, `yes` and `y` as true, so the ingress respells a `True`.

**VAD.** whisper-server takes the Silero VAD weights only at start. The v1.9.6 runtime layer
(`build/Dockerfile.runtime-gfx906-whispercpp`) carries `ggml-silero-v6.2.0.bin`; a lane opts in
with `config.vadModel: /opt/whispercpp/models/ggml-silero-v6.2.0.bin`, and `config.vad: true` makes
VAD the default for requests that do not send `vad=false`. VAD runs on the CPU. With VAD on,
silence is removed before decoding and timestamps are mapped back to the original audio.

### Speaker-attributed transcripts (`diarize=true`, D5-a)

Add `-F diarize=true` (and optionally `-F num_speakers=N`) and the transcription runs as a job:
whisper.cpp, then the pyannote lane the ASR Model names in `flexinfer.ai/diarization-model`, then a
merge that labels every word with a speaker. The answer is the job object; poll it and read the
content when it is `completed`:

```bash
JOB=$(curl -sS http://flexinfer-proxy.flexinfer-system.svc/v1/audio/transcriptions \
  -F model=whisper-large-v3-turbo-radeonvii -F diarize=true -F file=@meeting.wav | jq -r .id)
curl -sS http://flexinfer-proxy.flexinfer-system.svc/v1/jobs/$JOB            # status, progress
curl -sS http://flexinfer-proxy.flexinfer-system.svc/v1/jobs/$JOB/content    # words[].speaker, utterances
```

This replaces the client-side merge of `/v1/audio/transcriptions` and `/diarize`: the transcription
client's aligner and jobsearch read `words[].speaker` or `utterances` instead. Until the KT-DIAR window certifies
the gfx906 profile for pyannote, the request answers 501 `diarization_not_certified` and
`GET /v1/models/whisper-large-v3-turbo-radeonvii` shows why under `flexinfer.diarization`; clients
keep their current path on that code. Contract: `docs/specs/proxy-api.md`, "Diarized
transcriptions".

## Measured on the Radeon VII (KT-ASR, 2026-10-30)

`large-v3-turbo` q8_0, `GPU_MAX_HW_QUEUES=1`, `HSA_CU_MASK=0:0-39`:

| | Value |
|---|---|
| 60-minute meeting | 103.6 s, 34.7× real time (41.4× without the mask) |
| VRAM per process | 1,319 MiB |
| HWS compute queues | 3 (0 SDMA) |
| Load | 3.0–3.5 s |
| WER, AMI EN2001a 60 min | 21.0 % (production faster-whisper large-v3: 21.2 %) |
| gte / bge p95 during a transcription | −0.2 % / −9.6 % vs baseline (without the mask: +38–54 % / +13–40 %) |

**Why the CU mask.** Unmasked, whisper.cpp keeps all 60 compute units busy, and the hardware
scheduler queues gte's kernels behind it.
- `HSA_CU_MASK=0:0-39` in the Model's `config.env` confines whisper-server to 40 CUs. KFD spreads
  them evenly over the 4 shader engines.
- The retrieval lanes then run beside it at their baseline latency, while the lane stays 7× above
  the 5× real-time bar.
- The mask reaches whisper-server alone, through the runtime load payload.

## Placement

- **Priority:** below gte-qwen2 (114).
  - Humanizer (130, 11,000 MB) plus bge-large, bge-reranker and gte already uses 15,800 of
    16,384 MB.
  - A lane ranked above gte would therefore evict gte during a Humanizer burst. At its lower
    priority the ASR lane is evicted instead, and its in-pod reload takes seconds.
- **Queues:** warm-pinned (`minReplicas: 1`), with `hwQueueEstimate: 3`.
  - The card holds about 18 of 24 compute queues with the warm plane, pyannote and ASR.

## Operations

- **Health:** `GET /health` on the lane returns `{"status":"ok"}` once the model is loaded and
  503 while it loads.
- **Count queues on the node:** run from any privileged pod with `/sys` visible:
  ```bash
  for d in /sys/class/kfd/kfd/proc/*; do c=0; for q in $d/queues/*; do [ "$(cat $q/type)" = 0 ] && c=$((c+1)); done; echo "$(basename $d) $c"; done
  ```
- **Rollback:** delete or revert the Model. The transcription client keeps working against the
  CPU faster-whisper Deployment in namespace `ai` until its Whisper URL setting moves to the proxy.
