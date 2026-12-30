---
title: Proxy API
description: HTTP entrypoint for routing, activation, and discovery.
---

# Proxy API

Binary: `flexinfer-proxy` (`services/flexinfer/cmd/flexinfer-proxy`)

The proxy is intentionally small: it doesn’t define a new inference protocol. Instead, it:

- routes requests to backend services
- uses the `"model"` selection semantics common to OpenAI-compatible APIs
- queues during cold starts

Machine-readable OpenAPI spec:

- `services/flexinfer/specs/openapi/flexinfer-proxy.openapi.yaml`

## HTTP endpoints

### `GET /healthz`

Returns `200 ok` when the process is up.

### `GET /metrics`

Prometheus metrics for proxy queueing + activation behavior.

### `GET /v1/models`

OpenAI-compatible model listing. It aggregates:

- v1alpha1 `ModelDeployment` resources
- v1alpha2 `Model` resources

Response shape:

```json
{ "object": "list", "data": [ { "id": "llama3-8b", "object": "model", "created": 0, "owned_by": "flexinfer", "metadata": {}, "flexinfer": {} } ] }
```

Each v1alpha2 Model carries the cold capability descriptor under `flexinfer` (below). Parked
Models (`spec.litellm.enabled: false`) are not listed.

### `GET /v1/models/{name}`

The OpenAI model object for one lane, answered from its Model CR. `name` may be the CR name, a
served name or an alias. The read never touches demand, queues or activates, so a caller can learn
a cold lane's limits and ETA without waking it. Unknown names answer 404 `model_not_found`; a
parked Model answers 404 `model_parked` with the error envelope.

```json
{"id": "wan21-t2v-1p3b-gfx1100", "object": "model", "created": 1761868800, "owned_by": "flexinfer",
 "metadata": {"backend": "diffusers", "phase": "Idle", "ready": false, "...": "..."},
 "flexinfer": {
   "phase": "Idle", "loading_substage": null, "ready": false, "eta_seconds": 212, "reroute_to": null,
   "serve_paths": ["/v1/videos/generations"], "serve_paths_declared": true,
   "modalities": {"input": ["text"], "output": ["video"]},
   "limits": {"video": {"max_pixels": 399360, "dimension_multiple": 16, "max_num_frames": 81,
     "num_frames_step": 4, "max_fps": 24, "max_num_inference_steps": 50, "max_prompt_chars": 4000,
     "default_size": "832x480", "default_num_frames": 81, "default_fps": 16, "requires_image": false}}}}
```

| Field | Source |
|---|---|
| `phase`, `loading_substage`, `eta_seconds`, `reroute_to` | as in the error envelope; `eta_seconds` is 0 for a Ready lane and the whole cold-start p50 for an idle one |
| `ready` | `status.phase == Ready` |
| `serve_paths` | `flexinfer.ai/serve-paths` (`serve_paths_declared: true`; the proxy rejects other paths), else the backend's default paths (diffusers by `pipelineMode`, whispercpp transcriptions, a llama.cpp lane with `embedding: true` or `reranking: true` its retrieval path, other LLM backends chat and completions) |
| `modalities` | from `serve_paths` (`text`, `image`, `video`, `audio`, `embedding`, `score`); an `image2video` lane also takes `image` |
| `max_model_len` | the context window from `spec.config` (`maxModelLen`, `maxTotalSeqLength`, `contextWindowSize`, `contextSize`); omitted for media lanes |
| `max_input_tokens`, `max_batch`, `truncate` | embedding and rerank lanes on llama.cpp: the most tokens one input may hold, the most inputs one request may carry (`spec.config.maxBatch`, default 2048), and whether `"truncate": true` is accepted. Derived from the lane's `contextSize`, `ubatchSize`, `batchSize`, `parallel` and `pooling`; `metadata.max_input_tokens` carries the same number. Omitted for other lanes. See "Retrieval input window" |
| `structured_output` | `true` when the lane's structured-output envelope is certified and rendered (Model condition `StructuredOutput=True`, see "Structured outputs and tool calls"); omitted otherwise |
| `diarization` | lanes that serve `/v1/audio/transcriptions`, and pyannote lanes: `{"available", "model", "code", "reason"}`, all keys present. `available` is whether `diarize=true` is accepted now, `model` the diarization lane, and `code`/`reason` what a diarize request would get otherwise (`diarization_not_certified`). Omitted for other lanes. See "Diarized transcriptions" |
| `speech` | speech lanes (annotation `flexinfer.ai/speech-pipeline`): `{"pipeline", "voices", "default_voice", "response_formats", "sample_rate", "decode_model", "streaming", "max_input_chars"}`. `voices` are the names `POST /v1/audio/speech` accepts for this lane and `decode_model` the lane that turns its tokens into audio. Omitted for other lanes. See "Streamed speech" |
| `limits.image` / `.video` / `.audio` | diffusers lanes: the bounds `build/server-diffusers.py` enforces for the lane's `pipelineMode`, with the defaults its `spec.config` sets (`numInferenceSteps`, `videoSize`, `videoFrames`, `videoFps`) |

The diffusers bounds are fixed per pipeline mode in the server, not per Model, so they are derived
rather than declared; `pkg/modelmeta` mirrors them and `TestDiffusersLimitsMatchTheServer` fails if
the server's bounds change without the mirror. Code: `internal/proxy/models.go`,
`pkg/modelmeta/capabilities.go`.

### Jobs (async)

Long work — a render, a transcription, a long chat — can run in the background instead of holding
a connection. The shape copies the OpenAI Responses API `background` mode. OpenAI removed its
Videos API on 2026-09-24; frontends that still speak it reach the video lanes through the
`/v1/videos` alias below. Off unless the proxy runs with
`FLEXINFER_JOBS_ENABLED=true` (chart `proxy.jobs.enabled`); every endpoint below then needs the
same bearer token as inference, and answers 501 `jobs_disabled` when jobs are off.

**Submitting.** Either:

- add `"background": true` to the JSON body, a `background=true` form field to a multipart body,
  or send `Prefer: respond-async`, on `/v1/chat/completions`, `/v1/images/generations`,
  `/v1/images/edits`, `/v1/audio/transcriptions`, `/v1/audio/speech`, `/v1/audio/generations` or
  `/v1/videos/generations`. Optional headers: `X-FlexInfer-Webhook-Url`,
  `X-FlexInfer-Webhook-Secret`, `Idempotency-Key`, `X-FlexInfer-QoS`. `stream: true` is refused
  (400) for background requests;
- or `POST /v1/jobs` with
  `{"path": "/v1/…", "request": {…the inference body…}, "model": "…" (default: request.model),
  "webhook": {"url", "secret", "events"}, "ttl_seconds", "idempotency_key", "qos_class"}`.

Submission answers 200 with the job object and `Location: /v1/jobs/{id}` at once; nothing reaches
the lane yet. It applies the same gates a synchronous request meets first: 404 `model_not_found`
for an unknown model or one whose `flexinfer.ai/serve-paths` excludes the path, 404 `model_parked`
for a de-advertised one. A repeated `Idempotency-Key` from the same caller returns the first job.

```json
{"id": "job-3f9c…", "object": "job", "created_at": 1761930000, "status": "queued",
 "background": true, "model": "qwen-image-21", "path": "/v1/images/generations", "progress": 0,
 "started_at": null, "completed_at": null, "expires_at": null, "error": null, "output": null,
 "flexinfer": {"lane": null, "qos_class": null, "queue_position": 0, "eta_seconds": 212,
   "attempts": 0, "runner": null},
 "webhook": {"url": "https://…", "events": ["job.completed", "job.failed", "job.cancelled", "job.incomplete"], "delivered": []}}
```

`status` is `queued`, `in_progress`, `completed`, `failed`, `cancelled` or `incomplete`. A
completed job's `output` is `{"url": "/v1/jobs/{id}/content", "content_type", "bytes", "sha256"}`;
a failed one's `error` is `{"code", "message", "status"}` with an error-envelope code or the lane's
own.

| Endpoint | |
|---|---|
| `GET /v1/jobs/{id}` | the job object, with `queue_position` and the lane's `eta_seconds` while it waits |
| `GET /v1/jobs/{id}/content` | the stored response body, with its `Content-Type` and `ETag: "<sha256>"`; 409 `job_not_completed` before then |
| `POST /v1/jobs/{id}/cancel` | asks the runner to stop the job; a finished job is returned unchanged |
| `GET /v1/jobs?status=&model=&limit=` | newest first, `{"object": "list", "data": […], "has_more"}` |

**Videos alias.** `POST /v1/videos`, `GET /v1/videos/{id}`, `GET /v1/videos/{id}/content` and
`DELETE /v1/videos/{id}` accept the OpenAI Videos API shape (Infinite Canvas and similar creative
frontends still send it) and run it as a job on `/v1/videos/generations` (`internal/proxy/videos.go`).
The create is multipart (`model`, `prompt`, `seconds`, `size`, an image in `input_reference`,
`first_frame`, `image`, `image[]` or `images`) or JSON (`input_reference`/`image` as a data URI);
`negative_prompt`, `seed`, `num_frames`, `fps` and `num_inference_steps` pass through, and fields
the lanes have no use for (`ratio`, `generate_audio`, `watermark`, reference video/audio) are dropped.

- `size` is kept when it fits the Wan lanes (area ≤ 832×480, sides multiples of 16); otherwise it
  snaps by orientation to `832x480`, `480x832` or `624x624`.
- Without `num_frames`, `seconds` becomes frames at 16 fps, **capped at 33 frames (2 s)**, so a warm
  1.3B lane finishes inside the ~5 minute poll budget these clients give a clip. An explicit
  `num_frames` is kept up to the lane's 81. Frames always round down to 4k+1.
- The answer is a video object: `{"id", "object": "video", "model", "status", "progress",
  "created_at", "completed_at", "expires_at", "seconds", "size", "error", "flexinfer"}`, where
  `seconds` and `size` are what the lane renders, not what was asked. `incomplete` reads as `failed`.
- `content` decodes the lane's `b64_json` and serves the MP4 itself (`?variant=video` only;
  `thumbnail` and `spritesheet` are 404). 409 `job_not_completed` before then.
- `DELETE` cancels a queued or running clip and deletes a finished one with its stored output.
- Only jobs on `/v1/videos/generations` are visible here; any other id is 404.

**Running.** The proxy's runner (`internal/proxy/jobs_runner.go`) claims queued jobs with a status
update on the observed `resourceVersion`, so more than one proxy replica is safe, and sends each
job's request through the proxy's own handler: alias and label resolution, admission, the
cold-start queue (which activates the lane and stamps its demand exactly as a client request
does), the lane's first-byte budget, breaker and reroutes. A diffusers lane runs one job at a time,
and diffusers lanes that share a GPU (`spec.gpu.shared`) share that one slot, so two renders never
contend for the same card; other lanes run `FLEXINFER_JOBS_PER_MODEL` (default 2), overridable per
Model with `flexinfer.ai/job-concurrency`. A job waiting for a slot is not demand; a running job
is, including while it waits to retry. A 502/503/504 or 429 from the path (cold start, queue full,
preempted, breaker open) is retried after its `Retry-After` (5–60 s) until the job has waited
`FLEXINFER_JOBS_MAX_WAIT` (default 6 h); `model_failed`, any 4xx and a fourth 500 fail it. The
runner stamps `status.heartbeatAt` every 15 s; another runner reclaims a job silent for 45 s.

**A job that loses its runner.** A job found `in_progress` with no live runner lost that runner
while it ran: the proxy was restarted, or the job itself took it down. It is claimed again
(`flexinfer.attempts` counts claims), but not at once: 30 s after its last heartbeat the first
time and 60 s the second, so a job that kills the proxy meets one that has been serving in
between. The third loss fails the job with `job_runner_lost` and it is not run again.
`POST /v1/jobs/{id}/cancel` ends such a job without waiting.

**Giving the card back.** When a job on a shared-GPU slot ends, the runner releases its lane
unless a running job, or a queued job about to take one of the slot's free places, uses the
same lane. A release is `status.releasedAt` on the Model, written after the job's last demand
stamp. The controller
treats a release that no demand has answered for 45 s as "idle now": the lane scales to
`minReplicas` without waiting for `serverless.idleTimeout`, stops holding the slot through the
swap cooldown, and the lane it displaced takes the card back. Every demand stamp clears
`releasedAt`, and a standing release makes the next stamp unskippable, so any later request for
the lane, on any proxy replica, cancels the release within one 30 s heartbeat. Three cases keep the normal idle
window: a client request reached the lane within one idle timeout on this proxy replica, a
request is in flight on it, or the lane is not a serverless member of a shared group. "Reached
the lane" means the proxy forwarded it to the lane's backend. A request the proxy answered
itself while the lane was not Ready (a `Prefer: wait=0` probe, the preempted wait, a queue
timeout or `queue_full`) still stamps demand but does not keep the idle window.
`flexinfer_jobs_lane_releases_total{lane,result}` counts the decisions (`released`,
`kept_interactive`, `not_applicable`). A cluster whose Model CRD predates `status.releasedAt`
drops the field, and lanes then idle out as before.

**Storage.** The response is spooled to `FLEXINFER_JOBS_SPOOL_DIR`, hashed, and stored under
`jobs/<namespace>/<job>/output` in MinIO (`FLEXINFER_JOBS_STORE=s3`: path-style, SigV4,
`FLEXINFER_JOBS_S3_{ENDPOINT,BUCKET,REGION,ACCESS_KEY,SECRET_KEY}`) or on a mounted PVC
(`FLEXINFER_JOBS_STORE=pvc`, `FLEXINFER_JOBS_PVC_{PATH,CLAIM}`). A JSON request over 256 KiB, and
any multipart upload, is stored the same way as input `body` and replayed verbatim. A stored input
over `FLEXINFER_JOBS_MAX_INPUT_BYTES` (default 256 MiB) is refused at submission with 413
`job_input_too_large`; a JSON input is held to `FLEXINFER_JOBS_MAX_BUFFERED_INPUT_BYTES` (default
64 MiB) instead, because the routing path reads JSON whole to rewrite it. An upload that is not a
job is not limited by either.

**Large inputs.** A job upload over `FLEXINFER_JOBS_SPOOL_THRESHOLD_BYTES` (default 16 MiB) that is
not JSON (a multipart form, or another body sent with `Prefer: respond-async`) is never held in the
proxy's memory. At submission it is written to `FLEXINFER_JOBS_SPOOL_DIR` as it arrives, its form
fields are read from the file, and the store takes it from there. A request over the threshold that
turns out not to be a job is read back into memory once, as before, and reaches its lane byte for
byte. When the job runs, the runner copies the stored input (for a diarize step, the step's form)
to a spool file and forwards it with `X-Model-ID` set, so no stage of the routing path reads it
whole. Such a forward is sent once: the handler does not retry it after a dial failure or hold it
for a swap replay, and the job's own retries (Retry-After, `FLEXINFER_JOBS_MAX_WAIT`) take their
place. It is never class-routed (that applies to JSON completions). Spooled inputs keep within half
of `FLEXINFER_JOBS_SPOOL_BYTES` (default 4 GiB, the spool volume's size); a forward waits for room,
and a submission that finds none is read into memory as before
(`flexinfer_jobs_spool_full_total`), or, when it needs a second copy to drop its `background`
field, answered 503 `job_spool_full` with `Retry-After: 30`. Every spool file is removed when its
request or attempt ends, and a starting proxy removes the files a killed one left.
`flexinfer_jobs_spool_reserved_bytes` is the spool in use for inputs. Inputs at or under the
threshold, and all JSON inputs, are held in memory once while their forward runs, and the runner
keeps those within `FLEXINFER_JOBS_MAX_BUFFERED_INPUT_BYTES` by making forwards that do not fit
together take turns.

An output over
`FLEXINFER_JOBS_MAX_OUTPUT_BYTES` (default 1 GiB), or a failed store, ends the job `incomplete`.
Each job carries the `flexinfer.ai/job-storage` finalizer: when the job is deleted (TTL or by
hand) the proxy deletes its stored objects first.

**Webhooks.** [Standard Webhooks](https://www.standardwebhooks.com): a POST of
`{"type": "job.completed", "timestamp": …, "data": <job object>}` with `webhook-id:
<job>.<event>` (the same on every retry, for deduplication), `webhook-timestamp`, and with a secret
`webhook-signature: v1,<base64 HMAC-SHA256(secret, id.timestamp.body)>`; a `whsec_` secret is
base64-decoded. Events: `job.in_progress`, `job.completed`, `job.failed`, `job.cancelled`,
`job.incomplete` (default: the four terminal ones). Retries at 0, 5 s, 30 s, 2 min and 10 min;
deliveries are recorded in `status.webhook`. A secret sent with a request is stored as the Secret
`<job>-webhook`, owned by the job.

Not built yet: `background` with `stream: true` and resumable streams (`starting_after`, as the
Responses API), which would give psyche-simulation a resumable chat stream.

### Diarized transcriptions

`POST /v1/audio/transcriptions` with the multipart field `diarize=true`, or with `speaker` in
`timestamp_granularities[]`, asks for speaker-attributed words (D5-a of
`.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.5). It is always a job,
with or without `background`; the answer is the job object, and the job's content is the diarized
transcript. A transcription without those fields is untouched by any of this: it is forwarded to
the ASR lane with the bytes the client sent (`TestTranscriptionWithoutDiarizeIsUnchanged`).

A `whispercpp` ASR lane takes a fixed set of fields. The proxy refuses any other field, and a value
the lane would misread, with a 400 (`unsupported_parameter` or `invalid_field_value`) on the
synchronous path and at a diarize submission; an accepted upload is still forwarded byte for byte,
and the lane's runtime ingress renames `vad_filter` to the `vad` whisper-server reads. The field
table is in `docs/operations/whispercpp-asr.md`, "Request fields".

The ASR lane names its diarization lane with the annotation `flexinfer.ai/diarization-model` (a
`pyannote` Model serving `/v1/audio/diarizations`); a request may name another with the field
`diarization_model`. Extra fields: `num_speakers`, or `min_speakers` and `max_speakers` (1–64),
passed to the diarization lane. `response_format` may be absent, `json`, `verbose_json` or
`diarized_json`; all answer the same document. Submission refuses:

| Status | Code | When |
|---|---|---|
| 501 | `jobs_disabled` | the job API is off |
| 501 | `diarization_not_certified` | the ASR lane names no diarization lane, or it does not exist, is not `pyannote`, is parked by name, does not serve `/v1/audio/diarizations`, or is not certified: its Model lacks condition `BackendCertificate=True`, which the controller sets only when the GPUProfile certifies the runtime image it loads in (`docs/specs/crds.md`). `param` is `diarize`; no `Retry-After`. The `flexinfer` block describes the diarization lane. The ASR lane's descriptor carries the same code and reason under `flexinfer.diarization` |
| 400 | `invalid_field_value` | `stream=true`, or another `response_format` (`text`, `srt`, `vtt`) |
| 404 | `model_not_found` | as for any job |

**Running.** The runner (`internal/proxy/jobs_diarize.go`) sends the upload to the ASR lane with
`response_format=verbose_json` and `timestamp_granularities[]=word` and `segment` (the diarize and
speaker fields removed), then to the diarization lane with `file`, the speaker counts and
`model=<lane>`. Both are ordinary forwards through the proxy (cold start, first-byte budget,
breaker, retries). A retry resumes at the step that failed, so a cold diarization lane does not
re-run the transcription, and the wait demands the lane it waits on. The job's concurrency is the
ASR lane's. A transcription without word timings fails the job with `transcript_unusable`.

**Result.** The ASR lane's verbose_json with every field kept, plus:

```json
{"text": " Hi all. Thanks, it works.", "language": "english", "duration": 4.0, "segments": […],
 "words": [{"word": "Hi", "start": 0.1, "end": 0.3, "probability": 0.9, "speaker": "SPEAKER_00"}, …],
 "speakers": ["SPEAKER_00", "SPEAKER_01"],
 "utterances": [{"speaker": "SPEAKER_00", "start": 0.1, "end": 0.7, "text": "Hi all."},
                {"speaker": "SPEAKER_01", "start": 2.0, "end": 3.1, "text": "Thanks, it works."}],
 "diarization": {"model": "pyannote-diarization-radeonvii", "pipeline": "pyannote/speaker-diarization-3.1",
   "num_speakers": 2, "segments": [{"start": 0.0, "end": 1.0, "speaker": "SPEAKER_00"}, …]}}
```

A word's speaker is the one whose turns overlap it longest (ties: the turn that starts first); a
word inside no turn takes the nearest turn's speaker within 1 s, else it has no `speaker` key.
`utterances` are runs of one speaker's words. `diarization.segments` are the lane's turns as it
returned them, for clients that align themselves or score against an RTTM. Words come from the ASR
lane's top-level `words` (the whispercpp runtime ingress adds them); without them they are merged
from whisper-server's per-segment tokens (`pkg/transcript`). Runner-recorded errors add
`transcript_unusable` to those of "Jobs (async)".

### Streamed speech

`POST /v1/audio/speech` with the OpenAI Speech body. When `model` names a speech lane (a Model, an
alias or a service label), the proxy runs the lane's token stream and the audio decode as one
pipeline and writes audio as it is decoded. Any other `model` goes to the Kokoro sibling as before
(`FLEXINFER_KOKORO_UPSTREAM`; 503 when unset).

A speech lane is an Orpheus-3B Model with these annotations; its descriptor lists the same values
under `flexinfer.speech` (`GET /v1/models/{name}`):

| Annotation | |
|---|---|
| `flexinfer.ai/speech-pipeline` | `orpheus-snac`, the only pipeline: Orpheus speech tokens from `/v1/completions`, decoded by SNAC 24 kHz |
| `flexinfer.ai/speech-voices` | comma-separated voice names; the first is the default |
| `flexinfer.ai/speech-decode-model` | the `snac` lane that serves `/v1/audio/decode` |
| `flexinfer.ai/speech-parallel-segments` | optional, 1–4 (default 1): how many sentences of one request are generated at once (on this lane, or over the label's copies; see "Segment placement") |

| Field | |
|---|---|
| `model` | the speech lane, an alias of it, or a service label whose Ready member is one. The voices, the decode lane and the parallel count are read from the member the label resolves to |
| `input` | 1–4096 characters. It is spoken a sentence or two at a time (segments of about 220 characters, 320 at most); the audio is continuous |
| `voice` | one of the lane's voices, as a name or `{"id": "<name>"}`; the lane's default when absent. OpenAI's names (`alloy`, …) are not mapped |
| `response_format` | `wav` (default) or `pcm`: 24 kHz mono signed 16-bit little-endian. `wav` carries a header whose two length fields are `0xFFFFFFFF`, because the length is not known when the stream starts. `mp3`, `opus`, `aac` and `flac` are refused: the proxy has no encoder for them |
| `stream_format` | absent or `audio`. `sse` is refused |
| `speed` | absent or `1.0` |
| `instructions` | ignored |

The response is chunked `audio/wav` or `audio/pcm;rate=24000;channels=1`, with
`X-FlexInfer-Speech-Model` (the lane that generated the first audio), `X-FlexInfer-Speech-Decode-Model`,
`X-FlexInfer-Speech-Sample-Rate`, and `X-FlexInfer-Activation` when the lane was cold. First audio
needs the first three frames (256 ms of audio) plus two frames of look-ahead from the lane and one
decode. After the body come trailers with the proxy's own account of the stream:

| Trailer | |
|---|---|
| `X-FlexInfer-Speech-Audio-Seconds` | audio written |
| `X-FlexInfer-Speech-Realtime-Factor` | audio seconds per second of request time, from arrival to the last byte |
| `X-FlexInfer-Speech-First-Audio-Ms` | arrival to the first audio byte |
| `X-FlexInfer-Speech-Min-Lead-Ms` | the least audio a listener playing from the first byte had in hand when more was written; negative means the stream fell behind |
| `X-FlexInfer-Speech-Underruns` | writes that came after that listener had run out of audio |
| `X-FlexInfer-Speech-Decode-Ms` | time spent in decode calls |
| `X-FlexInfer-Speech-Models` | the token lanes whose audio was written, comma-separated, in the order they were first played; more than one only under "Segment placement" |

Both halves are ordinary forwards through this proxy as the caller (their `Authorization`,
`X-FlexInfer-QoS` and `Prefer` go along; request IDs are `<id>-tts<n>` and `<id>-snac<n>`, and
`<id>-tts<n>r1` for a segment tried on a second lane), so each lane's cold start, first-byte budget,
breaker, QoS seat, request counters and served-model rewrite apply as for any caller. Errors:

| Status | `error.code` | When |
|---|---|---|
| 400 | `voice_not_found` | `voice` is not one of the lane's; the message lists them. `param` is `voice` |
| 400 | `unsupported_response_format` | `response_format` other than `wav` or `pcm` |
| 400 | `invalid_field_value` / `missing_required_field` | `input` empty or over 4096 characters, `speed` other than 1.0, `stream_format: sse`, a `voice` that is neither a string nor `{"id"}` |
| as answered | as answered | before any audio is written, what either lane (or this proxy about that lane) answers is passed through unchanged: status, envelope, `Retry-After`, `X-FlexInfer-Activation`. A cold token lane and a parked decode lane both look exactly as they do to a direct caller |
| 502 | `speech_no_audio` | the lane answered 200 without one audio frame |
| 502 | `speech_bad_lane_response` / `no_response` | a lane's answer could not be used (an error event in the token stream, a decode that is not 24 kHz mono 16-bit WAV of the expected length), or it gave none |
| 503 | `speech_lane_misconfigured` | the lane has no `speech-decode-model` or no `speech-voices` |

A failure after audio has started cannot change the status: the connection is aborted, so the body
ends without its terminating chunk and never looks complete. A caller that disconnects cancels the
generation. Metrics: `flexinfer_proxy_speech_requests_total{model,outcome}`,
`flexinfer_proxy_speech_first_audio_seconds`, `flexinfer_proxy_speech_realtime_factor`,
`flexinfer_proxy_speech_audio_seconds_total`, `flexinfer_proxy_speech_underruns_total`.

**Segment placement.** Each segment is its own `/v1/completions` forward: the prompt is the voice
and the segment's text, the sampling is the same on every lane, and nothing (KV cache, seed, earlier
tokens) carries over from the segment before. Its frames go into the segment's own queue and play in
input order, so the lane that generates a segment does not change where it plays.

When `model` is a service label that has a standby copy (`flexinfer.ai/standby-for`,
`docs/specs/labels-and-annotations.md`), the segments are placed over the label's copies:

- Segment 0 goes to the member the request resolved to. Each later segment is placed when its
  parallel slot frees, by the same free-seat pick the label's requests get (`flexinfer.ai/lane-seats`,
  route-priority tiers, least-loaded within a tier), over the members that are speech lanes with the
  request's voice and the same `speech-decode-model`. The request's own segments in flight hold
  connections on their lanes and count against those seats. Each placement is one
  `flexinfer_proxy_label_group_route_decisions_total` increment.
- When every Ready member is at its seats the segment is still placed (on the member least over its
  seats) and the standby gets demand, as for a request. The proxy-internal background workload never
  wakes it.
- A segment whose lane fails before the segment's first audio frame (no response, 429 or 5xx, or a
  200 stream that broke or reported an error before its first frame) is generated once more on
  another Ready member, chosen by the same pick. Nothing of the failed attempt was played. A 4xx,
  a failure after the first frame, or a second failure ends the request as above.

A lane named directly, an alias, and a label without a standby keep every segment on the one lane
the request resolved to.

Chunks are decoded with three frames of context before and two after, which are cut off again; a
chunk decoded alone clicks at its edges. A chunk is whatever is ready while the stream is less
than 0.5 s ahead of a listener, and grows to at most 12 frames (1 s) once it is further ahead.
`cmd/voice-loop -speak` is the conformance client: it times a stream against a listener who plays
it as it arrives. Code: `internal/proxy/speech*.go`.

### `/sdapi/v1/*` (AUTOMATIC1111 image alias)

Roleplay front ends (Talemate, SillyTavern) create images through
the Stable Diffusion WebUI REST API, not the OpenAI Images API. The proxy answers the calls they
make and runs `txt2img` on an image lane (`internal/proxy/a1111.go`). Off unless the proxy runs with
`FLEXINFER_A1111_MODEL` (chart value `proxy.a1111Model`): without it every route below returns 503.

| Route | Answer |
|---|---|
| `GET /sdapi/v1/samplers` | one entry, "Lane default". Clients use this as the readiness probe |
| `GET /sdapi/v1/schedulers` | one entry, "automatic" |
| `GET /sdapi/v1/sd-models` | the default lane, as `title` and `model_name` |
| `GET /sdapi/v1/options` | `{"sd_model_checkpoint": "<default lane>"}` |
| `POST /sdapi/v1/txt2img` | `{"images": ["<base64>"], "parameters": {…}, "info": "<JSON string>"}` |
| `POST /sdapi/v1/interrupt` | `{}`. A client that cancels drops its `txt2img` connection, which already cancels the wait |

`txt2img` becomes `POST /v1/images/generations` on the lane and goes through the normal request
path, so alias resolution, activation, the GPU swap and the lane's first-byte budget apply.

- **Lane:** `override_settings.sd_model_checkpoint` when the client names one, otherwise the default.
- **Translated:** `prompt`, `negative_prompt`, `width` and `height` (default 1024, clamped to
  256–2048, rounded down to a multiple of 16), `seed` (−1 means random and is dropped), and
  `batch_size` × `n_iter` as the image count, capped at 4.
- **Not translated:** `steps`, `cfg_scale`, `sampler_name` and `scheduler`. These clients send
  Stable Diffusion defaults on every request (Talemate: `cfg_scale` 7, "DPM++ 2M"), which are wrong
  for a Qwen-Image lane, so the lane's own defaults apply.
- **Errors:** a non-200 from the proxy or the lane is returned unchanged, with its `Retry-After`.
  A 200 with no image is a 502.
- The routes take the same bearer token as the rest of the proxy when auth is on. WebUI clients send
  none, so they can only use the alias where the proxy is reachable without one (in-cluster).

### `/*` (reverse proxy)

All other paths are forwarded to the selected model backend (subject to scale-to-zero/activation).

## Model selection

The proxy extracts model name from (first match wins):

1. `X-Model-ID` header
2. `/model/<name>/...` path prefix (stripped before forwarding)
3. OpenAI JSON body `{ "model": "<name>" }` (POST + `application/json`)
4. Multipart form `"model"` field (POST + `multipart/form-data`, e.g., `/v1/images/edits`)

For multipart requests, the payload is forwarded intact to the backend — no JSON model rewriting occurs.

## Request flow

```mermaid
flowchart TD
    req(["Incoming request"]):::step --> edge{"Token, model name,<br/>rate limit OK?"}:::step
    edge -->|"401 · 400 · 429"| rej(["Rejected"]):::fail
    edge -->|yes| resolve["Resolve service label,<br/>alias, LoRA parent"]:::proxy
    resolve --> gates{"Model serves this path,<br/>prompt within budget?"}:::step
    gates -->|"404 · 413"| rej
    gates -->|yes| ready{"Model<br/>Ready?"}:::step
    ready -->|yes| breaker{"Lane breaker<br/>open?"}:::step
    breaker -->|"503"| rej
    breaker -->|no| forward["Route and forward"]:::proxy
    ready -->|no| cold["handleColdStart()<br/>queue · activate · drain"]:::proxy
    cold --> forward
    forward --> overflow{"400 context length,<br/>overflow lane set?"}:::step
    overflow -->|yes| replay["Replay once to<br/>the overflow lane"]:::proxy
    overflow -->|no| swap{"Idempotent path, 502/503/504<br/>during a lane swap?"}:::step
    swap -->|yes| swapreplay["Replay once on the lane<br/>or its equivalent"]:::proxy
    swap -->|no| resp(["Response"]):::ok
    replay --> resp
    swapreplay --> resp

    classDef step fill:#E0E7FF,stroke:#6366F1,color:#0F172A
    classDef proxy fill:#60A5FA,stroke:#1E40AF,color:#0F172A
    classDef fail fill:#F06F6B,stroke:#8B3A3A,color:#0F172A
    classDef ok fill:#34D399,stroke:#047857,color:#0F172A
```

Forwarding rewrites `"model"` in a JSON body to the backend's model name; a multipart body is forwarded intact. Status codes the proxy itself returns:

| Gate | Status | `error.code` |
|---|---|---|
| Bearer token invalid (auth enabled) | 401 | `invalid_api_key` |
| No model name in header, path, JSON or multipart | 400 | `missing_required_field` |
| Rate limit exceeded | 429 + `Retry-After` | `rate_limit_exceeded` |
| Request validation failed (when enabled) | 400 | `validation_error` |
| No such Model, or the Model does not serve this path (`flexinfer.ai/serve-paths`) | 404 | `model_not_found` |
| Prompt over the context budget (`flexinfer.ai/admission` opt-in) | 413 | `admission_rejected` |
| Lane breaker open | 503 | `lane_unresponsive` |
| Not Ready and parked: `spec.litellm.enabled: false` | 404 | `model_parked` |
| Not Ready and parked behind a higher-priority warm primary | 503 | `model_parked` |
| Not Ready and parked by a gaming session on its node, with no Ready equivalent (`flexinfer.ai/unavailable-reroute-to`) | 503 | `model_parked` |
| Background-class request to a lane that is not Ready | 503 | by lane state |
| Cold start: queue full | 503 | `queue_full` |
| QoS: no seat for a `background`/`batch` request within the queue bound (enforcing lanes only) | 503 + `Retry-After` | `queue_full` |
| Cold start: `Prefer: wait=N` elapsed | 503 | by lane state |
| Cold start: preempted wait elapsed, a higher-priority lane holds the shared GPU (no `Prefer: wait`) | 503 | `model_preempted` |
| Cold start: activation failed (scale-up error, Failed phase, readiness timeout in the queue processor) | 503 | by lane state, `model_failed` for a Failed Model |
| Cold start: weight load stalled | 503 | `stalled_load` |
| Cold start: readiness timeout | 504 | by lane state |
| No first byte from the lane within its budget (counts against the breaker) | 504 | `lane_unresponsive` |
| Every forward attempt failed at the transport | 502 | `lane_unresponsive` |
| Over the lane's context, overflow lane not Ready or its breaker open | 400 | `context_overflow` |

"By lane state" is `model_failed` (Phase Failed), `model_parked` (parked behind a primary or by a gaming session),
`model_preempted` (Phase Preempted, or shared group Queued/Preempted), else `model_cold_starting`.

Code: `internal/proxy/proxy.go` (`handleRequest`), `errors.go`, `load_eta.go`, `lane_breaker.go`,
`context_overflow.go`, `swap_replay.go`, `queue.go`, `routing_retry.go`, `pkg/validation/errors.go`.

## Error envelope

Every error the proxy originates about a lane is an OpenAI error object with a `flexinfer` block
inside `error`:

```json
{"error": {"type": "service_unavailable_error", "code": "model_cold_starting",
  "message": "model \"qwen38-27b-autoround-workhorse\" is not ready after the preferred wait of 0s; activation continues",
  "flexinfer": {"phase": "Loading", "loading_substage": "Compiling",
    "eta_seconds": 95, "retry_after_seconds": 30, "reroute_to": null, "queue_position": null}}}
```

All six keys are always present; a value the proxy does not know is `null`. Errors that are not
about a lane (401, 400 missing model, 404 unknown model, 429) keep the plain OpenAI shape. A 413
from admission also keeps its top-level `admission` block. The three retrieval codes add an
`input_window` object to the block (see "Retrieval input window").

| Code | Status | Meaning | `Retry-After` |
|---|---|---|---|
| `model_cold_starting` | 503 (`Prefer: wait`, failed activation), 504 (queue timeout) | Not Ready and nothing blocks it: scaled to zero, Pending or Loading. Retrying works. | ETA clamped to 5–30 s; 30 s when the ETA is unknown |
| `model_parked` | 503, or 404 for `spec.litellm.enabled: false` | Parked behind a warm primary it cannot outrank, parked by a gaming session on its node, or de-advertised | 60 s on the 503; none on the 404 |
| `model_preempted` | 503 / 504 | Lost its shared GPU to a peer; waits on the election. Also the answer at the end of the preempted wait (20 s by default) | 30 s |
| `model_failed` | 503 / 504 | Phase Failed; retrying cannot help until it recovers | 60 s |
| `lane_unresponsive` | 503 (breaker open), 504 (first-byte budget), 502 (transport) | The lane is Ready but did not answer | breaker reopen on the 503; 5 s on the 502; none on the 504 |
| `context_overflow` | 400 | Over the lane's context; its `flexinfer.ai/context-overflow-to` lane cannot take the replay now. `reroute_to` names it and the block describes it | none |
| `admission_rejected` | 413 | Refused by the admission filter (was `context_window_exceeded`) | none |
| `queue_full` | 503 | The lane's cold-start queue (`PROXY_MAX_QUEUE_SIZE`) is full, or (QoS, enforcing lanes) no seat freed for a `background`/`batch` request within the queue bound; then `queue_position` is set | as `model_cold_starting`; QoS: recent request duration × requests ahead per background seat |
| `stalled_load` | 503 | The weight load stopped making progress | 30 s |
| `input_too_long` | 400 | One input of an embeddings or rerank request holds more tokens than the lane accepts. `param` names the item (`input[3]`, `documents[3]`) | none |
| `batch_too_large` | 400 | More inputs (or documents) than the lane's `max_batch`; refused before the lane sees the request | none |
| `truncate_unsupported` | 400 | `"truncate": true` on a rerank request, or on a lane whose descriptor has no `"truncate": true` | none |
| `diarization_not_certified` | 501 | `diarize=true` on a transcription whose ASR lane has no certified diarization lane (see "Diarized transcriptions"); the block describes the diarization lane, the ASR lane's descriptor has the same reason | none |
| `unsupported_parameter`, `invalid_field_value` | 400 | A multipart transcription for a `whispercpp` lane carries a field whisper-server would ignore (`hotwords`, an unknown field, `vad_filter` on a lane without a VAD model) or a value it would misread or answer 500 for. `param` names the field. Checked before the request queues, cold-starts or becomes a job (`docs/operations/whispercpp-asr.md`, "Request fields") | none |

Fields:

- `phase`, `loading_substage`: the Model's `status.phase` and `status.loadingSubstage` when the
  error was written (the target lane's for `context_overflow`).
- `eta_seconds`: seconds until Ready. The lane's cold-start p50 minus how long its current load has
  run (from the `ModelReady=False` transition), never below a floor for the current substage (60 s
  `ImagePulling`, 30 s `Initializing` and `LoadingWeights`, 15 s `Compiling`, 5 s
  `HealthCheckPending`). The p50 is `flexinfer_model_cold_start_duration_seconds` over 7 days for the
  lane's `serving_path` when `FLEXINFER_PROXY_PROMETHEUS_URL` is set, else the last load the
  controller wrote to `status.metrics.loadTimeSeconds`. `null` with no load history, and for
  `model_failed`, `model_parked` and `model_preempted`, which wait on something other than a clock.
  For `lane_unresponsive` from an open breaker it is the time to the breaker's probe; for a Ready
  lane otherwise 0.
- `retry_after_seconds`: equals the `Retry-After` header. Every 503 carries one.
- `reroute_to`: an equivalent lane (`flexinfer.ai/unavailable-reroute-to`) or the overflow lane.
- `queue_position`: on a QoS `queue_full`, the caller's 1-based place in the lane's class queue
  (also sent as `X-FlexInfer-Queue-Position`); `null` otherwise.

The messages keep their earlier wording, so callers that still match text keep working; decide on
`code` instead.

### `X-FlexInfer-Activation`

Every response to a request that entered the cold-start queue carries
`X-FlexInfer-Activation: <phase>/<substage>` (or `<phase>` with no substage): the lane state the
request found on arrival, including on the eventual 200. Error responses from the queue carry the
state when the error was written.

### `Prefer: wait=N`

A caller that sends `Prefer: wait=N` ([RFC 7240](https://www.rfc-editor.org/rfc/rfc7240#section-4.3))
waits at most N seconds in the cold-start queue, then gets a 503 whose code names the lane state,
with `eta_seconds` and `Retry-After`, instead of holding the connection to the cold-start timeout.
The activation it started continues. The response carries `Preference-Applied: wait=N` when the
preference shortened the wait. Without the header the queue waits up to the lane's cold-start
timeout, except on a lane that cannot win its shared GPU (next section).

### Preempted wait

A request without `Prefer: wait`, to a shared-GPU lane that a higher-priority lane holds the card
against, waits at most the preempted wait (default 20 s) and then gets 503 `model_preempted` with
`Retry-After: 30` and the `flexinfer` block. Without the bound such a request waited up to the
lane's `serverless.coldStartTimeout` (25 min on the XTX warm lane), since demand cannot move the
card to a lower-priority lane. The request still stamps `lastActiveTime` on arrival, so the lane
comes back when the card frees. If the lane is served within the bound, the caller gets the answer.

The proxy decides from the Model status in its informer cache, with no API-server call. A lane
"cannot win right now" when all of these hold:

- it is set aside by the election: phase `Preempted`, or `status.sharedGroup.state` `Preempted` or
  `Queued`;
- `status.sharedGroup.preemptedBy` names a Model (not a park class such as `primary/` or
  `gpu-lease/`) in the same shared group whose `status.sharedGroup.state` is `Active`;
- that Model's `gpu.priority` is strictly higher than the lane's;
- that Model has not handed the card back. It has handed it back when it carries a standing
  release (a `status.releasedAt` newer than or in the same second as its `lastActiveTime`, the
  controller's `releaseStanding`) and a release scales it off the card: it is serverless with
  `minReplicas: 0` and is not a warm primary. Such a holder gives the card up after the 45 s release
  grace. A released holder that is not serverless, has `minReplicas >= 1` or is a warm primary keeps
  its replica and the card;
- when the holder has handed the card back, another member of the group still outranks the lane
  for it: a Model with a strictly higher `gpu.priority` that is not on the card itself, can take
  demand (not `Failed`, cache ready), and has demand within its activity window that a release of
  its own has not withdrawn (a standing release older than the 45 s grace). The job runner releases
  a lane after its last job on it and then forwards the group's next job to another lane, whose
  cold-start queue stamps that lane's demand at once, so the card goes there and not to the waiting
  lane. That Model is named in the 503. A failover stand-in is not counted (it ranks as the Model it
  stands in for). A multi-model group admits other wanters beside the leader while their
  `gpu.vramEstimateMB` fits the GPUProfile's `vramMB`, so there the contender is named only when it
  and the lane do not fit together. The group is multi-model when the GPUProfile for the
  architecture of the lane's `nodeSelector` sets `features.multiModel`, as the election resolves it,
  hostname heuristic included (a `cblevins-7900xtx` selector resolves to gfx1100). When a member
  other than the holder is `Active`, no contender is named. For a lane with
  `warmPolicy: primary` behind a holder that is not one, only a contender at or above the holder's
  priority counts, since the warm primary reclaims the card from the idle released holder ahead of
  lower wanters. With no such member the lane is about to come back and keeps the full wait;
- for a lane with `spec.config.warmPolicy: primary` behind a holder that is not a warm primary
  itself: that Model's demand (`lastActiveTime`, or an activation request from the last 30 min) is
  within its activity window (2 min, or its `idleTimeout` when shorter for a scale-to-zero holder).
  A warm primary reclaims the card from an idle holder of any priority that is not a warm primary,
  so once that holder's demand lapses its request keeps the full wait. An on-demand lane has no such
  reclaim and returns only when the holder idles out or is released.

The bound is armed for every request to a shared-GPU lane, whether or not the lane is losing when
the request arrives. When it fires the proxy reads the status again: a lane that cannot win answers
the 503; any other keeps the request and checks again every 5 s until the request is served or the
cold-start timeout ends it. A handover passes through states in which the lane only seems to be
winning (a released holder before the next job's lane shows demand), and a lane elected but not yet
loading can be set aside again by a higher-priority lane's demand; the repeated check catches both.
The refusal message gives the time the request actually waited. Everything else keeps the
full wait: a lane that holds the card and is loading, an equal- or lower-priority holder (the
election can hand the card over on demand), a failover stand-in (`flexinfer.ai/failover-for`), a
force-promoted lane, a request with `Prefer: wait=N` (its own wait applies), and a job's forward
(the runner retries on its own schedule).

Trade-off: the decision is read from the informer cache, so a request can be refused in the short
window between the controller admitting the lane and the proxy's cache showing it. The client's
retry after `Retry-After` then succeeds or waits for the load.

Settings: `FLEXINFER_PROXY_PREEMPTED_WAIT` (Go duration, default `20s`) and, per lane, the Model
annotation `flexinfer.ai/preempted-wait` (a positive duration, overrides the setting). The proxy
counts these answers as `flexinfer_proxy_requests_total{status="preempted"}`, not `error`.

### Cold-start queue slots

The cold-start queue holds at most `PROXY_MAX_QUEUE_SIZE` (default 100) waiting requests per lane.
A request leaves the queue as soon as it stops waiting: when it is served, refused, times out, or
its client disconnects. A slot is therefore taken only while a client waits on it, and `queue_full`
means that many clients are waiting now. A lane has one queue and one activation at a time: the
queue stays registered while its activation waits, even with no request in it, and the stale-queue
sweeper only removes a queue whose activation has ended.

A queued request is served on the activation's goroutine once the lane is Ready. A failure while
serving it (the client leaving mid-stream, the upstream resetting after the headers, or any other
panic) ends only that request: the queue goes on with the next one. If nothing was sent yet the
client gets a 500; if the response was cut short, its connection is closed, as for a request
served directly. A job's forward that fails this way is retried as a lost response (502
`no_response`).

## Structured outputs and tool calls

The proxy forwards output constraints to the lane untouched on `/v1/chat/completions`,
`/v1/completions` and `/v1/responses`: `response_format` (`json_schema`, `json_object`,
`structural_tag`), the Responses `text.format`, vLLM's `structured_outputs`
(`json | regex | choice | grammar | structural_tag`; the `guided_*` fields left vLLM in v0.12) and
`tools` / `tool_choice`. vLLM 0.32 enforces them with its structured-output backend (`auto`:
xgrammar or guidance) on every vllm lane; named and `required` `tool_choice` compile the tool
schemas the same way.

**Byte-exact forwarding.** The proxy edits at most three top-level fields: `model` (alias to the
served name), `max_tokens` (the context-window clamp) and `priority` (QoS class on a priority
lane). Each edit splices that one top-level value (`internal/proxy/body_fields.go`); every other
byte reaches the lane as sent, on the first forward, the dial retry, a context-overflow or
unavailable reroute, and a swap replay (which re-sends the original body). This matters because
xgrammar emits object fields in the order a schema declares them; a body re-encoded through a Go
map would have its schema keys sorted. A `model` property inside a schema or tool is never taken
for the top-level field.

**Tag.** A request carrying one of these constraints is logged on its `request usage` line with
`schema_constrained=true` and `constraint=<kind>`, and counted in
`flexinfer_proxy_schema_constrained_requests_total{model,constraint,code}`. Kinds, first match
wins: `structured_outputs.<json|regex|choice|grammar|structural_tag>`,
`response_format.<json_schema|json_object|structural_tag>`, `text.format.<json_schema|json_object>`,
`tool_choice.required`, `tool_choice.function`. `response_format: text` and `tool_choice: auto`
are unconstrained.

**Certification.** Any vllm lane accepts these fields. A lane whose Model sets
`spec.capabilities.structuredOutput` and whose GPUProfile carries the `vllm/structured-outputs`
certificate for its image has passed KT-SO (100 % parse on schema-constrained tool-call turns,
decode within 10 % of unguided, MTP position-0 acceptance ≥ 0.75, greedy parity unchanged); its
descriptor says `structured_output: true`. `flexinfer-bench tool_call_conformance --url <lane>`
runs that gate against any lane.

## Swap-safe replay

A multi-model runtime drains a lane before it unloads or reloads it: the lane's ingress answers new requests with `503 model is draining` (`Retry-After: 1`) while accepted ones finish, then the backend stops and its port closes. For idempotent, non-streaming requests the proxy holds back the failure and replays the request **once** when the failure coincides with a swap of the lane.

| | |
|---|---|
| Paths | `POST /v1/embeddings`, `/v1/rerank`, `/rerank`, `/v1/score`, and `/v1/audio/transcriptions` without `stream=true`. Never chat or completions, never a streamed body, never a LoRA adapter. |
| Held back | 502, 503 and 504 (bodies up to 64 KiB). Every other status passes through as it arrives. |
| Swap signals | The lane is parked in its shared group (`status.sharedGroup.state` not `Active`); the body is the runtime's drain answer; the lane is not `Ready`; or it was preempted, or became `Ready`, in the last 60 s. Without a signal the failure is the lane's own and reaches the caller unchanged. |
| Where | A parked lane is replayed on its `flexinfer.ai/unavailable-reroute-to` equivalent at once, if that Model is `Ready`, serves the path and its breaker is closed; a parked lane without one fails fast with the original response. A draining or reloading lane is replayed on itself once it is `Ready` and `Active` again and `GET /health` on its target answers below 500, polled every 250 ms; when the wait runs out the equivalent is used if it can serve. The equivalent is never cold-started. |
| Bound | The wait ends at the earliest of `FLEXINFER_PROXY_SWAP_REPLAY_WAIT` (default `30s`), the lane's first-byte budget measured from the request start, and the client's own deadline or disconnect. Then the original failure is returned. |
| Caller sees | The replay's response, with `X-FlexInfer-Replayed: <lane>-><served lane>` (for example `gte-qwen2-1p5b-radeonvii->gte-qwen2-1p5b-cpu-5930k`). The held-back response's headers are discarded. A replay that fails is returned as is; it is never replayed again. |
| Metric | `flexinfer_proxy_replays_total{lane,outcome}`, outcome `same_lane`, `reroute`, `failed` or `no_ready_lane`. |
| Off switch | `FLEXINFER_PROXY_SWAP_REPLAY=false` on the proxy. |

This sits after the dial-class retry in `routing_retry.go`, which re-dials a refused or reset connection once through the Service before any status exists.

## Retrieval input window

An embedding or rerank lane accepts a bounded number of tokens per input. llama-server refuses an
input over that bound, and for an encoder (`bge-large`, `bge-reranker`) it refuses with HTTP 500
`input (N tokens) is too large to process`, failing the whole batch without naming the item. On a
llama.cpp lane with `embedding: true` or `reranking: true` the proxy turns that into a contract a
caller can read and act on.

**Limits.** `GET /v1/models/{name}` carries them in the `flexinfer` block:

```json
{"id": "bge-large-radeonvii", "metadata": {"max_input_tokens": 512, "context_window": 512, "...": "..."},
 "flexinfer": {"serve_paths": ["/v1/embeddings"], "modalities": {"input": ["text"], "output": ["embedding"]},
   "max_model_len": 512, "max_input_tokens": 512, "max_batch": 2048, "truncate": true, "...": "..."}}
```

| Lane type | `max_input_tokens` | Engine's answer over it |
|---|---|---|
| Embedding, pooling not `last` (an encoder, or mean/CLS pooling) | min(`ubatchSize`, slot context): the input must fit one ubatch | HTTP 500 `server_error` over the ubatch |
| Embedding, `pooling: last` | slot context − 1: the input is split across ubatches, and N tokens need N < context | HTTP 400 `exceed_context_size_error` |
| Rerank | min(`ubatchSize`, slot context − 1) for the query, one document and the rerank template together. A lower bound: an encoder reranker takes one token more | HTTP 500 (encoder) or 400 (causal) |

The slot context is `contextSize`, divided by `parallel` when the Model sets it; `ubatchSize`
defaults to 512 and is capped by a smaller `batchSize`. Special tokens count. The live lanes:
`bge-large-radeonvii` 512, `gte-qwen2-1p5b-radeonvii` 1023, `qwen3-embedding-4b-radeonvii` 4095.

**Shared context.** A `pooling: last` lane with no `parallel` runs llama-server's four default
slots over one KV pool of `contextSize` tokens. The limit holds for an input alone, but inputs in
flight together must fit the pool together: past it the server fails every request it is
processing with HTTP 500 `Context size has been exceeded.`, which the proxy passes on as the lane
error it is. Such a lane's descriptor carries no `truncate`, because inputs cut to exactly the
limit are the ones that cannot be held together. Giving the lane a context per slot (`parallel: 4`
with four times the `contextSize`) removes the shared pool and turns `truncate` on.
`gte-qwen2-1p5b-radeonvii` and its CPU twin were deployed with a shared pool until 2026-12-02;
since then no deployed embedding lane is.

**Batch composition on gte.** On `gte-qwen2-1p5b-radeonvii` the embedding of an input moves by
about 1e-4 in cosine (2.5e-4 at worst in the 2026-12-02 replay) with what else is in the same
request: an input sent alone twice gives the same vector (cosine 1.0 to six decimals), the same
input inside a batch does not quite. It is a property of the engine, measured at the lane Service with no truncation and no
proxy. bge-large moves less (within 1e-4) and qwen3-embedding-4b not at all. A caller that
compares vectors bit for bit across batch shapes should embed one input per request on gte.

**Over-window input.** The engine decides what is too long: the request is forwarded as it is, so
a request that fits costs no extra call and the proxy never refuses an input the lane would have
embedded. When the engine refuses, the proxy holds the answer back, counts the candidate items
with the lane's own `/tokenize` and answers 400:

```json
{"error": {"type": "invalid_request_error", "code": "input_too_long", "param": "input[12]",
  "message": "input[12] is 542 tokens; 'bge-large-radeonvii' accepts at most 512 tokens per input. Shorten it, or send \"truncate\": true.",
  "flexinfer": {"phase": "Ready", "loading_substage": null, "eta_seconds": 0, "retry_after_seconds": null,
    "reroute_to": null, "queue_position": null,
    "input_window": {"max_input_tokens": 512, "max_batch": 2048, "truncate": true,
      "index": 12, "tokens": 542, "over": [{"index": 12, "tokens": 542}, {"index": 40, "tokens": 517}]}}}}
```

`index` and `tokens` describe the first over-window item, `over` lists all of them (64 at most), so
a caller can fix a batch in one pass. Both are `null` when the lane's tokenizer did not answer and
the request held more than one input; the code and the limit are still there. A lone string (or a
bare token array) is the input itself, so its `param` is `input`, not `input[0]`. For rerank the
indices are into `documents`, and `tokens` is an estimate of the engine's count for the query, that
document and the template together, derived from the one total the engine reports.
`max_input_tokens` in the error is the engine's own figure.

**`truncate`.** `"truncate": true` (or `"END"`) on `POST /v1/embeddings` makes the proxy answer the
engine's refusal itself: it cuts every over-window input to the limit the engine named and sends
the request once more. A cut input is the head of the input as the lane's tokenizer splits it,
closed by the special tokens that tokenizer ends every input with (a BERT `[SEP]`, a last-token
pooler's EOS), and it is forwarded as a token array; the other inputs go as the caller wrote them.
The answer carries `X-FlexInfer-Truncated-Inputs: <count>`, `0` when everything fit, in which
case the request cost nothing extra. Only inputs longer than the limit in bytes are sent to the
tokenizer. Any other value of `truncate` is not read and is forwarded as before. When the
tokenizer does not answer, the caller gets the `input_too_long` refusal. Rerank requests, and
lanes whose descriptor has no `"truncate": true` (a shared-context lane, and every engine but
llama.cpp today), answer 400 `truncate_unsupported`: an engine's own truncation field, such as
vLLM's `truncate_prompt_tokens`, is forwarded untouched.

**`max_batch`.** A request with more inputs than `max_batch` answers 400 `batch_too_large` with
`input_window.batch_size`, before the lane sees it.

| | |
|---|---|
| Paths | `POST /v1/embeddings` (`input`), `/v1/rerank` and `/rerank` (`documents`), JSON bodies. |
| Lanes | llama.cpp Models with `embedding: true` or `reranking: true` and a derivable limit. Every other lane is forwarded as before, except that `"truncate": true` is refused. |
| Held back | The lane's 400 and 500 (bodies up to 64 KiB). Anything that is not llama-server's over-window refusal reaches the caller unchanged. |
| Metric | `flexinfer_proxy_input_window_total{lane,outcome}`, outcome `input_too_long`, `truncated`, `truncate_unsupported` or `batch_too_large`. An `input_too_long` answer counts as `success` in `flexinfer_proxy_requests_total`: it is the caller's error, not the lane's. |
| Log | `event=input_window` with the lane, outcome, index, tokens and the caller's identity. The `request_usage` line of the same `request_id` keeps the engine's own status (500 or 400). |
| Off switch | `FLEXINFER_PROXY_INPUT_WINDOW=false` on the proxy. |

Evidence: validation row `gfx906-embed-window-2026-12-01` (KT-EMBED-WINDOW); replay
`scripts/kt-embed-window.py`. Code: `internal/proxy/input_window.go`, `pkg/modelmeta/retrieval.go`.

## Scale-to-zero contract

If a model has zero replicas (idle), the proxy may:

- enqueue the request (bounded by `PROXY_MAX_QUEUE_SIZE`)
- activate the model
- wait for readiness (bounded by `PROXY_QUEUE_TIMEOUT` / `PROXY_COLD_START_TIMEOUT`)

Configuration details live in `docs/CONFIGURATION.md`.

## Caller QoS classes

Every inference request resolves to one QoS class (`internal/proxy/qos.go`). First match wins:

1. `X-FlexInfer-QoS: interactive|background|batch` request header (case-insensitive; an unknown
   value is ignored).
2. The caller-identity map in ConfigMap `flexinfer-proxy-qos` (chart values `proxy.qos`): first
   the sha256 of the bearer key (`apiKeys`, stored as `sha256:<hex>`), then the caller name
   (`callers`). The caller name is the `X-FlexInfer-Caller` header when the request sets it.
   Without the header the map is tried with the source workload first (see "Caller names from the
   source workload" below) and the User-Agent's first product token second (`loom-mills/1.4` →
   `loom-mills`), all lower-cased. An `X-FlexInfer-Caller` that the map does not name resolves to
   the default; it never falls back to the workload.
3. A LiteLLM alias suffix on the requested model: `workhorse-background` routes to `workhorse` as
   `background`, `<name>-batch` as `batch`. The suffix is honoured only when the full name is not
   itself a Model, service label, alias or LoRA adapter.
4. `interactive`.

| Class | vLLM priority | Intended callers |
|---|---|---|
| `interactive` | 0 | people waiting on an answer: jobsearch, psyche, the HUD, fi-fhir |
| `background` | 10 | agent research, shadow judging, evaluation sweeps (Mills) |
| `batch` | 20 | asynchronous jobs |

The proxy strips `X-FlexInfer-QoS` and `X-FlexInfer-Caller` before forwarding. The class is
independent of the proxy-internal `X-FlexInfer-Internal-Workload-Class` header, which only decides
whether a request may create cold-start demand: a `background` request still activates a cold
lane.

The class labels the `request start` and `request usage` log lines (`qos_class`, `qos_source`,
`caller`; `request start` also carries `caller_workload`) and three metrics: `flexinfer_proxy_qos_decisions_total{class,lane,outcome}`,
`flexinfer_proxy_qos_ttft_seconds{class,lane}` (streaming completions, time to the first upstream
byte) and `flexinfer_proxy_qos_request_duration_seconds{class,lane}`. A lane that does not enforce
classes serves every request as before and counts it as `outcome="unenforced"`.

`qos_source` is `header`, `api_key`, `caller` (the map named the header or the User-Agent token),
`workload` (the map named the source workload), `alias` or `default`.

### Caller names from the source workload

No consumer sends `X-FlexInfer-Caller`, so the proxy names a request without it after the pod that
opened the connection (`internal/proxy/caller_workload.go`). The name is
`<namespace>/<workload>`, lower-cased, where the workload is the pod's controller with its
generated suffix removed:

| Pod controller | Workload | Example |
|---|---|---|
| ReplicaSet of a Deployment | the ReplicaSet without its `pod-template-hash` suffix | `ai/litellm`, `loom-mills/loom-mills-operator`, `daemon/daemon-worker` |
| Job of a CronJob | the Job without its `-<8 or more digits>` schedule suffix | `news-analyzer/news-analyzer-summarizer-batch` |
| Job started by hand, StatefulSet, DaemonSet, other | the controller's name | `loom-hub/qdrant` |
| none | the pod's name | |

The pod is found by the connection's peer IP in an informer cache of pods in every namespace,
indexed by IP. The request path never calls the API server for it. Pods that are `Succeeded` or
`Failed` are left out of the index, because the network hands their IP to new pods; when two
running pods share an IP for a moment, the newer one is taken.

| Source | Caller name | `flexinfer_proxy_caller_workload_lookups_total{result}` |
|---|---|---|
| `X-FlexInfer-Caller` set | the header; no lookup | `header` |
| a running pod | `<namespace>/<workload>`, then the User-Agent token | `resolved` |
| a host-network address (a node IP, shared by every host-network pod on it) | the User-Agent token | `host_network` |
| any other address (another host, a pod not yet in the cache, loopback) | the User-Agent token | `unknown` |
| no index (permission missing, `FLEXINFER_PROXY_CALLER_WORKLOAD=false`) | the User-Agent token | `disabled` |

A request that reaches the proxy through LiteLLM or an ingress controller is named after that hop
(`ai/litellm`), so it keeps the default class unless the map names that hop. That is intended:
LiteLLM fronts the chat UIs.

The cache needs `list` and `watch` on `pods` in every namespace: chart value
`proxy.callerWorkload.enabled: true` adds the rule to ClusterRole `<fullname>-proxy`. At start the
proxy checks both verbs with a SelfSubjectAccessReview (as it does for its Model cache) and, when
either is denied or the informer does not sync, runs without the index: callers are named by header
and User-Agent exactly as before.

### Class routing across cards

A Model annotated `flexinfer.ai/background-to: <lane>` (`internal/proxy/class_route.go`) sends its
`background` and `batch` chat and text completions to `<lane>`, usually the same weights on another
card, when all of these hold:

- the target is `Ready` (the proxy never cold-starts it: a parked or preempted target is skipped);
- its lane breaker is closed;
- it serves the request's path (`flexinfer.ai/serve-paths`);
- its context window is at least the source's (`maxModelLen` and its aliases), so any prompt the
  source would take fits; the proxy does not count tokens;
- it has a seat: this proxy's in-flight requests on the target are below its
  `spec.config.maxNumSeqs`, less its interactive reserve when the target enforces classes itself.
  The check and the forward are not atomic; two requests that arrive together can both take the
  last seat, and the second waits in the target engine's queue.

Otherwise the request stays on the source behind the source's own seat gate, as before.
Interactive requests, the proxy-internal background workload, LoRA adapters and other paths are
never class-routed. The target is served once; its own `background-to` is not followed.

The target is served like the context-overflow and unavailable reroutes: its first-byte budget
(`flexinfer.ai/lane-first-byte-budget`) is loaded, the body carries the target's served name, and
its own seat gate and QoS metrics count the request under the target lane. If the target answers
5xx or 429 before the first body byte (a drain's 503, the 502 of a pod a render preempted, the
breaker's 504), the answer is held back and the source serves the same request at once; the client
sees only the source's answer. A 4xx other than 429, and anything after the first byte, passes
through.

`X-FlexInfer-Class-Route` reports what happened:

| Value | Meaning |
|---|---|
| `<source>-><target>` | served on the target |
| `<source>-><target>;fallback=<status>` | the target failed before the first byte with `<status>`; the source served it |
| `<source>;stayed=<reason>` | the target was skipped; the source served it |

Every forwarded response carries `X-FlexInfer-Served-By: <lane>`, and the `request usage` line's
`resolved_model` names the same lane. The counter
`flexinfer_proxy_class_route_total{class,source,target,outcome,reason}` has `outcome` `rerouted`
(`reason="none"`), `stayed` (`reason` one of `target_not_ready`, `target_missing`,
`target_breaker_open`, `target_no_seat`, `target_window`, `target_path`) or `fallback` (`reason` the
target's status, or `client_gone` when the caller left first).

### Overflow routing for a full lane

A Model annotated `flexinfer.ai/overflow-to: <lane>[,<lane>...]` hands a request to the first
listed lane that can take it while the Model itself has no free seat, or while its lane breaker
is open. Seats are
`flexinfer.ai/lane-seats`, else `spec.config.maxNumSeqs`, then `spec.config.parallel`; for a
background or batch request on a lane that enforces classes they are the seats left after the
interactive reserve. A target can take the request under the conditions of class routing above,
with its own seats counted the same way, and it is served the same way: once, under its own lane,
with a 5xx or 429 before the first byte held back and the request served on the source instead.

Unlike class routing it applies to every class and to every request with a JSON body. The
proxy-internal background workload and LoRA adapters are never moved, and a request class routing
moved or brought back is not moved again. When no target can take the request it is served on the
source; if a listed target is parked, an interactive request also stamps demand on it (throttled,
one target at a time), and the shared-GPU election decides whether it runs.

`X-FlexInfer-Overflow-Route` is set only when the source was full, with the three forms of
`X-FlexInfer-Class-Route`; `stayed` carries the first target's reason. The counter
`flexinfer_proxy_overflow_route_total{source,target,outcome,reason}` has `outcome` `rerouted`
(`reason="none"`), `skipped` (one count per target that could not take the request, `reason` as
for class routing's `stayed`) or `fallback` (`reason` the target's status, or `client_gone`).

With `flexinfer.ai/overflow-wait` on the source, a request that finds the source and its targets
full is held for the first free seat among them (`docs/specs/labels-and-annotations.md`), and any
of the three forms ends with `;waited=<ms>`. The counter has `outcome="held"`, with an empty
`target`, for a held request that did not go to a target: `reason` is `source`, `timeout`,
`client_gone`, or `queue_full` for a request that was not held because the lane held its maximum.
A held request is served on a lane only if that lane is still Ready with its breaker closed when a
seat frees. Otherwise the lane is skipped (`outcome="skipped"`, `target` the lane; for the source
itself `reason` is `source_not_ready` or `source_breaker_open`) and the request waits for its
other lanes until the same deadline.

With `flexinfer.ai/overflow-warm-stay` on the source, a chat completion whose earlier turns the
source was recently sent is not moved and no target is tried: the header is
`<source>;stayed=warm_prefix` and the counter has `outcome="skipped"`, `reason="warm_prefix"`,
`target="none"`. It is checked before the hold above, so such a request is never held.

### Enforcement

A lane enforces classes only when it opts in (`docs/specs/labels-and-annotations.md`,
`flexinfer.ai/qos`): `spec.config.schedulingPolicy: priority`, or the annotation
`flexinfer.ai/qos: proxy` for the proxy gate without vLLM priority. On such a lane the proxy keeps
an in-flight count against `spec.config.maxNumSeqs` (the seats):

- `interactive` is always forwarded at once, even past the seat count (vLLM queues it).
- `background` and `batch` are forwarded while fewer than `seats - reserve` requests are in
  flight, where the reserve (`flexinfer.ai/qos-interactive-reserve`, default 1 on a lane with two
  or more seats) stays free for interactive turns. Otherwise they wait in a per-lane queue,
  `background` ahead of `batch`, FIFO within a class, for up to `FLEXINFER_PROXY_QOS_QUEUE_WAIT`
  (chart `proxy.qos.queueWait`, default 60 s) and at most `proxy.qos.queueDepth` (default 32)
  deep.
- A request the queue cannot take, or that waits out the bound, gets **503** `queue_full` in the
  error envelope, with `Retry-After` (the lane's recent request duration times the requests ahead
  per background seat, 30 s per request before the lane has history) and its place in the queue in
  `flexinfer.queue_position` and `X-FlexInfer-Queue-Position`.
- The cold-start queue drains in the same class order.
- On a lane with `schedulingPolicy: priority` the proxy sets the vLLM per-request `priority` on
  chat and text completions (`0` / `10` / `20` by class), overwriting any value the caller sent,
  so a caller cannot promote itself. Every other lane forwards the body untouched: vLLM 0.32
  rejects a non-zero `priority` unless the engine runs priority scheduling.

The reserve exists because vLLM 0.32 does not preempt a running sequence to free a seat: once
`max_num_seqs` sequences run, its scheduler stops admitting, and `--scheduling-policy priority`
only orders the waiting queue and chooses which sequence to preempt when KV blocks run out. Without
the reserve, two background generations would hold both seats of a two-seat lane and an
interactive turn would wait for one to finish.

Outcomes in `flexinfer_proxy_qos_decisions_total`: `admitted` (took a seat at once), `queued`
(after waiting), `rejected` (503 `queue_full`), `canceled` (the caller left while waiting),
`unenforced`. The gate counts one proxy replica's requests and assumes one lane replica.

The proxy re-reads the mounted map every 30 s, so a values change needs no pod roll.
