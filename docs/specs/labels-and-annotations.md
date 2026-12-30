---
title: Labels & annotations
description: Node labels, pod labels, and discovery/routing annotations.
---

# Labels & annotations

## Node labels (agent)

The node agent applies GPU capability labels. Common keys:

- `flexinfer.ai/gpu.vendor` → `AMD` / `NVIDIA`
- `flexinfer.ai/gpu.arch` → `gfx1100` / `sm_90` / etc
- `flexinfer.ai/gpu.vram` → `24Gi`
- `flexinfer.ai/gpu.count` → `1`
- `flexinfer.ai/gpu.int4` → `true|false`

See `services/flexinfer/AGENTS.md` for the full list.

## Workload labels (controller)

The controller labels managed pods/services for discovery:

- `flexinfer.ai/model`: model name
- `flexinfer.ai/backend`: backend name
- `flexinfer.ai/gpu-group`: shared group name (v1alpha2 `spec.gpu.shared`)

## LiteLLM discovery annotations

When enabled (`spec.litellm.enabled: true`), the controller adds:

- `litellm.flexinfer.ai/served-model`
- `litellm.flexinfer.ai/aliases` (comma-separated)
- `litellm.flexinfer.ai/copilot-model` (optional)

## Proxy ↔ GPUGroup annotations (v1alpha1)

The proxy writes queue state onto a `GPUGroup` so the controller can decide swaps:

- `flexinfer.ai/queue.<modelName>: "<depth>"`
- `flexinfer.ai/queue-since.<modelName>: "<rfc3339>"`

## Routing annotations

The proxy uses annotations to enable advanced routing strategies for multi-replica models.

### `flexinfer.ai/routing`

Enables direct pod routing instead of Kubernetes Service round-robin. Without this annotation, requests are routed through the Kubernetes Service for standard load balancing.

| Value | Description |
|-------|-------------|
| `session-affinity` | Route requests with the same session ID to the same pod for KV-cache locality |
| `prefix` | Route requests with the same system prompt to the same pod for shared prefix caching |
| `least-loaded` | Route to the pod with the fewest active connections |

**Example:**

```yaml
apiVersion: inference.flexinfer.ai/v1alpha2
kind: Model
metadata:
  name: my-chatbot
  annotations:
    flexinfer.ai/routing: session-affinity
```

**Note:** Models without this annotation use Kubernetes Service DNS for load balancing, which is the recommended default for most workloads.

### `flexinfer.ai/unavailable-reroute-to`

Names an equivalent Model (same weights or the same vector space on another card), by name or alias. The proxy reads it in two places:

- **Admission** (G1, `internal/proxy/unavailable_reroute.go`, MR !1204): a request for a Model that cannot serve now (Failed, or parked behind a holder its demand cannot beat, a gaming session on its node included) is served once on the equivalent if that Model is Ready with a closed breaker. A lane parked by a gaming session with no Ready equivalent answers 503 `model_parked` at once instead of queueing.
- **Swap-safe replay** (`internal/proxy/swap_replay.go`): an idempotent request already forwarded to the lane that fails with 502/503/504 while the lane is parked, or after waiting for a draining lane runs out, is replayed once on the equivalent. See `docs/specs/proxy-api.md` § Swap-safe replay.

The equivalent is never cold-started from either path, and its own `unavailable-reroute-to` is never followed. Absent, empty or naming the Model itself: no effect.

```yaml
metadata:
  name: gte-qwen2-1p5b-radeonvii
  annotations:
    flexinfer.ai/unavailable-reroute-to: gte-qwen2-1p5b-cpu-5930k
```

### `flexinfer.ai/background-to`

Names the lane that serves this Model's `background` and `batch` chat and text completions when it
can (E1, `internal/proxy/class_route.go`, `docs/specs/proxy-api.md` "Class routing across cards"):
the target must be Ready with a closed breaker, serve the path, have a context window at least the
Model's, and have a seat. A target that fails before its first byte hands the request back to this
Model. The target is never cold-started and its own `background-to` is never followed. Absent,
empty or naming the Model itself: no effect.

```yaml
metadata:
  name: qwen38-27b-autoround-workhorse
  annotations:
    flexinfer.ai/background-to: qwen38-27b-xtx-warm-canary
```

### `flexinfer.ai/standby-for` and `flexinfer.ai/lane-seats`

Standby copies of a service-label group (`internal/proxy/standby.go`, `docs/user/routing.md`
"Standby copies"). `standby-for` names the label or labels (comma-separated) a normally parked
Model stands by for; the Model must also list the label in `spec.serviceLabels`. A label with a
standby is picked by free seats, and when every Ready member is at its seats the proxy stamps
demand on one standby that is not Ready. The shared-GPU election still decides whether it runs.
A streamed speech request for such a label places each of its segments the same way
(`docs/specs/proxy-api.md` "Segment placement"). Absent: no effect on any label.

| Annotation | Value | Effect |
|---|---|---|
| `flexinfer.ai/standby-for` | service label, or a comma list | this Model is woken when that label's Ready members are all full |
| `flexinfer.ai/lane-seats` | integer ≥ 1 | requests the lane serves at once at full speed; default `spec.config.maxNumSeqs`, then `spec.config.parallel`; undeclared = never full |

```yaml
metadata:
  name: orpheus-3b-7900xtx
  annotations:
    flexinfer.ai/standby-for: orpheus-tts
    flexinfer.ai/lane-seats: "1"
```

### `flexinfer.ai/overflow-to`

Overflow for a lane that is named directly (`internal/proxy/overflow_route.go`,
`docs/user/routing.md` "Overflow for a named lane"). The value is a Model name or alias, or a
comma list tried in order. While the Model is at its seats (`flexinfer.ai/lane-seats`, else
`spec.config.maxNumSeqs`, then `spec.config.parallel`; for background and batch requests on a lane
that enforces classes, the seats left after the interactive reserve), a request for it is served on
the first listed lane that is Ready, has its breaker closed, serves the path, has a context window
at least the Model's own and has a free seat. A target that fails before the first byte hands the
request back to the Model. A parked target is woken by interactive requests only, through the same
throttled demand stamp as a standby copy; the shared-GPU election still decides whether it runs.
Applies to every caller class and every JSON request; never to the proxy-internal background
workload or a LoRA adapter. Absent, or on a Model that declares no seats: no effect.

```yaml
metadata:
  name: qwen38-27b-autoround-workhorse
  annotations:
    flexinfer.ai/overflow-to: qwen38-27b-xtx-warm-canary
```

### `flexinfer.ai/overflow-wait`

First free seat for a lane with `flexinfer.ai/overflow-to` (`internal/proxy/overflow_wait.go`). The
value is a Go duration such as `"60s"`. A request that finds the Model at its seats, with no target
able to take it and at least one target refused only for having no free seat, is held in the proxy
and served on whichever of those lanes has a free seat first. Without it the request is forwarded to
the Model and waits in that engine's queue, even when the target frees first.

- **Order.** A free seat goes to the oldest held request that can use it, and a new arrival sees a
  free seat only when no held request can use it. On a lane that enforces classes, a held background
  or batch request cannot use the interactive reserve, so an interactive request may be served ahead
  of it.
- **Bounds.** After the duration the request is forwarded to the Model. A Model holds at most 64
  requests per proxy replica; the next one is forwarded to the Model at once.
- **Lanes.** The set is fixed when the hold begins: the Model and the targets that lacked only a
  seat. A target that has left its card or opened its breaker when its seat frees is dropped from
  the set and the request keeps its place.
- **Not held back:** requests that name the target lane. They are forwarded to it at once, as ever.

Nothing is written to the caller while a request is held, so the duration must stay below the
callers' own time-to-first-byte timeouts. Absent, empty, zero, negative or unparsable, or on a Model
without `flexinfer.ai/overflow-to`: no effect.

```yaml
metadata:
  annotations:
    flexinfer.ai/overflow-to: my-lane-on-the-other-card
    flexinfer.ai/overflow-wait: "60s"

### `flexinfer.ai/overflow-warm-stay`

Keeps a continuing long conversation on a full lane that `flexinfer.ai/overflow-to` would otherwise
move (`internal/proxy/warm_prefix.go`). The target has never seen the conversation and reads the
whole prompt again; the source still has it in its prompt cache and resumes it once a slot frees.
Set it on the source lane, next to `overflow-to`.

| Annotation value | Effect |
|---|---|
| a positive integer, in bytes | a `/v1/chat/completions` request that finds the lane at its seats is not moved when at least this much of its `messages` was already sent to the lane |
| absent, empty or `"0"` | every request overflows as `overflow-to` describes |
| anything else | same as absent, and logged once as a warning |

For each request forwarded to the lane, whether it named the lane or overflow or class routing moved
it there, the proxy records a hash of the whole `messages` array. A later turn has that array as a
prefix, and the longest recorded prefix is the request's warm byte count. The hash covers each
message's raw JSON bytes as sent, so a caller that changes the whitespace or key order of its history
between turns never matches. The count is bytes of JSON, not tokens, and includes inline image data.
Only `messages` is compared, not `tools` or `chat_template_kwargs`.

A request that stays carries `X-FlexInfer-Overflow-Route: <lane>;stayed=warm_prefix`, is counted on
`flexinfer_proxy_overflow_route_total` with `target="none"`, `outcome="skipped"`,
`reason="warm_prefix"`, and does not wake a parked target.

Limits:

- A request that stays waits for the request in flight on its lane, however long that takes: the
  proxy does not know the remaining time. On a lane that enforces QoS classes, a background or batch
  request that stays waits at the seat gate, under the gate's queue bounds.
- The record is an estimate of the engine's cache. It holds the last 512 prompts per lane for 30
  minutes each, and is dropped when a request finds the lane not Ready. An engine restart that no
  request notices is only covered by the 30 minutes.
- Seats and the record are per proxy replica: a turn that reaches another replica than the turn
  before it has no match there.

```yaml
metadata:
  name: my-chat-lane
  annotations:
    flexinfer.ai/overflow-to: my-chat-lane-twin
    flexinfer.ai/overflow-warm-stay: "32768"
```

### `flexinfer.ai/reasoning-effort-compat`

For a lane that serves with thinking off by default and whose chat template raises when a request
carries a reasoning effort while thinking is off (llama-server answers that with HTTP 500). The
proxy edits a `/v1/chat/completions` JSON body so a standard `reasoning_effort` does what the caller
asked for (`internal/proxy/reasoning_compat.go`).

| Annotation value | Effect |
|---|---|
| `"true"` | the rules below; an effort is never replaced by another |
| a comma list from `minimal`, `low`, `medium`, `high`, `xhigh`, `max` | the rules below, and an effort outside the list is replaced by the nearest listed one, the lower of two equally near. For a template that refuses some efforts even with thinking on |
| absent, empty or anything else | the body is forwarded untouched |

The thinking switch is `chat_template_kwargs.enable_thinking`, else a top-level `enable_thinking`;
`null` counts as unset.

| Thinking switch | `reasoning_effort` | Edit | Rule |
|---|---|---|---|
| unset or `false` | `none`, `off`, `disabled` | `reasoning_effort` removed | `effort_none` |
| `false` | any other string | `reasoning_effort` removed | `thinking_off_wins` |
| unset, or `true` only at the top level | any other string | `chat_template_kwargs.enable_thinking` set to `true`, other kwargs kept | `effort_enables_thinking` |
| `true` in `chat_template_kwargs` | a known effort outside the lane's list | `reasoning_effort` replaced | `effort_mapped` |
| anything else, including a missing, `null`, empty or non-string effort and malformed JSON | | none | |

Every byte outside the edited fields is kept. The setting is the serving lane's: a request that
overflow, class or context-overflow routing moves is edited from the caller's original body for the
lane it reaches, so annotate each lane that needs it. Use it only on a lane whose default is
thinking off, since removing an effort leaves the lane's default in force. The response carries
`X-FlexInfer-Reasoning-Compat: <rule>`, with `;effort=<sent>-><forwarded>` when the effort was
replaced, and `flexinfer_proxy_reasoning_compat_total{model,rule}` counts the edits.

Turning this on for a live lane is a lane change: it needs its own row in
`.loom/60-validation-matrix.md`.

```yaml
metadata:
  name: my-thinking-off-lane
  annotations:
    flexinfer.ai/reasoning-effort-compat: "low,high,xhigh"
```

### `flexinfer.ai/qos` and `flexinfer.ai/qos-interactive-reserve`

Caller QoS enforcement on a lane (`internal/proxy/qos_gate.go`, `docs/specs/proxy-api.md` "Caller
QoS classes"). A lane enforces classes when `spec.config.schedulingPolicy: priority` is set (proxy
seat gate plus vLLM per-request priority) or when `flexinfer.ai/qos: proxy` is set (the gate
alone). `flexinfer.ai/qos: off` turns both off. The gate needs `spec.config.maxNumSeqs`.

| Annotation | Value | Effect |
|---|---|---|
| `flexinfer.ai/qos` | `proxy` | seat gate and class-ordered queue, no vLLM priority field |
| `flexinfer.ai/qos` | `off` | no enforcement even with `schedulingPolicy: priority` |
| `flexinfer.ai/qos-interactive-reserve` | integer ≥ 0 | seats held for interactive requests; default 1 when `maxNumSeqs` ≥ 2, capped at `maxNumSeqs - 1` |

## Async job annotations

On a Model:

| Annotation | Value | Effect |
|---|---|---|
| `flexinfer.ai/job-concurrency` | integer ≥ 1 | async jobs the proxy runs at once on this lane; default 1 for diffusers lanes (which share one slot per `spec.gpu.shared` group), else `FLEXINFER_JOBS_PER_MODEL` (2) |
| `flexinfer.ai/unavailable-reroute-to` | Model name | also surfaced as `reroute_to` in the error envelope and the `GET /v1/models/{name}` descriptor |
| `flexinfer.ai/diarization-model` | Model name | on an ASR lane: the pyannote lane a `diarize=true` transcription calls after it (D5-a); accepted only while that lane has `BackendCertificate=True`, else 501 `diarization_not_certified` |

On an `InferenceJob` (written by the proxy):

| Key | Kind | Meaning |
|---|---|---|
| `flexinfer.ai/job-caller` | annotation | the submitting caller (`X-FlexInfer-Caller`, else the User-Agent product), replayed so the job runs in the caller's QoS class |
| `flexinfer.ai/job-user-agent` | annotation | the submitting User-Agent, replayed on the job's request |
| `flexinfer.ai/job-idempotency` | label | hash of caller and `Idempotency-Key`; a repeat submission returns the first job |
| `flexinfer.ai/job-storage` | finalizer | the proxy deletes the job's stored inputs and output before the job goes |
| `flexinfer.ai/job-pipeline` | annotation | `diarize` for a diarized transcription: the runner transcribes, then diarizes, then merges |
| `flexinfer.ai/job-diarization-model` | annotation | the diarization lane a `diarize` job calls, resolved and checked at submission |

## GPUProfile backend-capability certificates

Probe evidence that binds an opt-in backend feature to the exact image that passed its kill-test
(`api/v1alpha2/gpuprofile_certificate.go`). Three keys move together; a partial triple counts as
uncertified, and the image must equal the digest-pinned image the Model launches.

| Annotation | Value |
|---|---|
| `flexinfer.ai/backend-certificate-<backend>-<capability>` | `image@sha256:...` |
| `flexinfer.ai/backend-certificate-<backend>-<capability>-since` | RFC3339 time |
| `flexinfer.ai/backend-certificate-<backend>-<capability>-evidence` | matrix row or doc |

Capabilities in use: `llamacpp-stateful-slots`, `llamacpp-ngram-simple-draft16-min1`,
`llamacpp-draft-mtp`, `llamacpp-draft-mtp-draft<N>-min<M>` (a failed check marks the Model
`Schedulable=False`), `vllm-structured-outputs` (D4: gates `spec.capabilities.structuredOutput`;
an uncertified opt-in renders nothing and reports condition `StructuredOutput=False`), and
`pyannote-speaker-diarization` (D5-a: gates the `pyannote` backend itself, bound to the profile's
`spec.runtime.image`; an uncertified profile fails the Model with condition
`BackendCertificate=False`, reason `BackendNotCertified`). Details in
`docs/agents/gpu-compatibility.md`.

## Service label routing

Service labels can be attached to a model and used for routing. Relevant fields/annotations:

- v1alpha2: `Model.spec.serviceLabels`
- v1alpha1: `ModelDeployment.spec.serviceLabels`
- proxy uses `ai.flexinfer/active-services` to cache active service labels during GPUGroup swaps

