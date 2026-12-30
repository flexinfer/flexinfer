---
title: Request Routing
description: Configure routing strategies for multi-replica models.
---

# Request Routing

FlexInfer supports multiple routing strategies for distributing requests across replicas of a model. The default behavior uses Kubernetes Service load balancing (round-robin), but you can enable smarter routing for better performance.

## Why Custom Routing Matters

### KV-Cache Locality

LLM inference backends maintain a KV-cache for each conversation. When requests from the same conversation hit different pods:

- KV-cache must be recomputed from scratch
- Latency increases significantly (especially for long contexts)
- GPU memory is wasted on duplicate caches

Session affinity routing ensures requests with the same session ID always hit the same pod, maximizing KV-cache hits.

### System Prompt Sharing

Many applications use the same system prompt across different conversations. Prefix-based routing groups requests with the same system prompt to the same pod, enabling:

- Shared KV-cache for the system prompt portion
- Reduced memory usage
- Faster time-to-first-token for new conversations

## Routing Strategies

### Default (Kubernetes Service)

By default, requests are routed through Kubernetes Service load balancing, which typically uses round-robin selection. This is the recommended configuration for most workloads.

```yaml
apiVersion: inference.flexinfer.ai/v1alpha2
kind: Model
metadata:
  name: my-model
spec:
  # No routing annotation = Kubernetes Service load balancing
  backend: ollama
  source: ollama://llama3:8b
```

**When to use default routing:**
- Stateless inference (embeddings, single-shot completions)
- Development/testing environments
- Applications that handle their own routing

### Session Affinity

Routes requests with the same session to the same pod.

```yaml
apiVersion: inference.flexinfer.ai/v1alpha2
kind: Model
metadata:
  name: my-model
  annotations:
    flexinfer.ai/routing: session-affinity
```

Session ID is extracted from (in priority order):

1. `X-Session-ID` header
2. `X-Conversation-ID` header
3. `session_id` field in request body
4. Hash of first few messages (implicit session from conversation history)

**Example request:**

```bash
curl -X POST http://proxy:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "X-Session-ID: user-123-conversation-456" \
  -d '{
    "messages": [{"role": "user", "content": "Hello"}]
  }'
```

### Prefix-Based Routing

Routes requests with the same system prompt to the same pod.

```yaml
apiVersion: inference.flexinfer.ai/v1alpha2
kind: Model
metadata:
  name: my-model
  annotations:
    flexinfer.ai/routing: prefix
```

Prefix is extracted from:

1. `X-Flexinfer-Cache-Key` header (explicit override)
2. `cache_key` or `cacheKey` field in request body (explicit override)
3. `prefix` field in request body (legacy explicit field)
4. Canonicalized context hash from:
   - routed model identity (falls back to request body `model` when route model is unavailable)
   - all `role: "system"` messages (normalized). `content` may be plain text or structured text-part arrays.
   - optional document context (`document_context`, `documentContext`, `context`, or first `documents[]` text payload)

If no prefix key can be derived, prefix routing falls back to session-derived affinity (when available), then to Service DNS.

**Best for:**

- Applications with long, shared system prompts
- Multi-tenant scenarios where each tenant has a unique system prompt
- Workflows where many users share the same context

**Example:**

```bash
# Both requests will route to the same pod
curl -X POST http://proxy:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "messages": [
      {"role": "system", "content": "You are an expert Python developer..."},
      {"role": "user", "content": "How do I use decorators?"}
    ]
  }'

curl -X POST http://proxy:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "messages": [
      {"role": "system", "content": "You are an expert Python developer..."},
      {"role": "user", "content": "Explain async/await"}
    ]
  }'
```

### Explicit Cache-Key Contract

Use explicit cache keys when your client already has a stable context identifier (for example, `tenant/doc-version`).

```bash
curl -X POST http://proxy:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "X-Flexinfer-Cache-Key: tenant-a/doc-42" \
  -d '{
    "messages": [
      {"role": "user", "content": "Summarize this document"}
    ]
  }'
```

Body-based equivalent:

```json
{
  "cache_key": "tenant-a/doc-42",
  "messages": [{"role": "user", "content": "Summarize this document"}]
}
```

Precedence for `flexinfer.ai/routing: prefix`:
1. `X-Flexinfer-Cache-Key`
2. `cache_key` / `cacheKey`
3. `prefix`
4. canonicalized model/system/document context
5. session-derived fallback (`X-Session-ID`, etc.)
6. Kubernetes Service routing fallback

Safety rules:
- explicit cache keys are normalized and validated
- max explicit key length is `128` characters
- allowed characters: `A-Z a-z 0-9 . _ : / = -`
- malformed keys are ignored (router falls through to the next source)
- key strictness bounds are operator-configurable through proxy env/Helm values

#### Operator Keying Knobs

Tune these values when you need stricter cardinality control or longer canonical segments:

```yaml
proxy:
  routing:
    explicitKeyMaxLength: 128
    systemSegmentMaxLength: 512
    documentSegmentMaxLength: 256
```

These map to:
- `PROXY_ROUTING_EXPLICIT_KEY_MAX_LENGTH`
- `PROXY_ROUTING_SYSTEM_SEGMENT_MAX_LENGTH`
- `PROXY_ROUTING_DOCUMENT_SEGMENT_MAX_LENGTH`

Invalid (non-positive) values safely fall back to defaults.

### Least-Loaded

Routes to the pod with the lowest current load (active connections).

```yaml
apiVersion: inference.flexinfer.ai/v1alpha2
kind: Model
metadata:
  name: my-model
  annotations:
    flexinfer.ai/routing: least-loaded
```

**How it works:**
- Proxy tracks active connections per pod
- Requests route to the pod with fewest active connections
- Falls back to first available pod if all have equal load

**Burst safety (reservations):**

The active-connection gauge only advances once the proxy actually starts serving
a request upstream. A burst of concurrent requests for the same service label
can therefore all observe the same lowest load and stampede one member before
any gauge moves. To close that window, each least-loaded pick records a
short-lived **reservation** for the member it selects. Subsequent picks in the
same burst count unexpired reservations as load, so the burst spreads across
members instead of piling onto one. When the real connection begins, it consumes
the reservation (a tracked connection replaces its placeholder); reservations
that never become connections — dropped callers, rejected queue slots,
cold-start timeouts — expire on their own.

- `PROXY_LEAST_LOADED_RESERVATION_TTL` — reservation lifetime (default `10s`).
  The TTL is a self-healing bound: a picked request that never turns into a
  served connection stops counting as phantom load after this long.
- Set `PROXY_LEAST_LOADED_RESERVATION_TTL=0` to disable the reservation ledger
  entirely. Least-loaded then behaves exactly as before: raw active connections
  plus a round-robin tie-break.
- Reservations are observable via `flexinfer_proxy_least_loaded_reservations_total`
  (picks steered) and `flexinfer_proxy_least_loaded_reservations_expired_total`
  (picks that never became connections).

**Best for:**
- Workloads with variable request durations
- Models where some requests are much slower (e.g., long generations)
- Preventing hot spots on individual pods
- Bursty arrivals where many requests land before any connection registers

## How It Works

### Consistent Hashing

Session affinity and prefix routing use consistent hashing to select pods:

1. Session ID or prefix is hashed to a point on a virtual ring
2. The hash ring contains multiple virtual nodes per real pod
3. Requests are routed to the pod whose virtual node is closest to the hash

**Benefits:**

- Same key always routes to the same pod
- When pods are added/removed, only ~1/N of keys are remapped
- Virtual nodes ensure even distribution across pods

### Endpoint Discovery

The proxy watches Kubernetes EndpointSlices to maintain the list of ready pods for each model. When endpoints change:

1. New pods are added to the hash ring
2. Removed pods are deleted from the ring
3. Minimal redistribution occurs (unlike round-robin restart)

## Monitoring

### Metrics

Monitor routing effectiveness with these metrics:

| Metric | Description |
|--------|-------------|
| `flexinfer_proxy_requests_total{model,status}` | Total requests per model (by status) |
| `flexinfer_proxy_active_connections{model}` | Current connections per model |
| `flexinfer_proxy_label_group_route_decisions_total{label,strategy,outcome}` | Shared-label decisions; `least_loaded` confirms active-load selection |
| `flexinfer_proxy_label_group_route_target_hits_total{label,strategy,model}` | Shared-label traffic distribution by selected Model |
| `flexinfer_proxy_standby_wake_total{label,standby,outcome}` | What a saturated label group, or a full lane with `overflow-to`, did about its parked copies |
| `flexinfer_proxy_overflow_route_total{source,target,outcome,reason}` | Where a request went that found a lane with `overflow-to` at its seats |
| `flexinfer_proxy_lane_seats{model}` | Declared seats per lane (`0` = undeclared) |
| `flexinfer_proxy_lane_arrivals_total{model,class,seat}` | Arrivals at a Ready lane by whether it had a free seat: `free`, `full`, `undeclared` |
| `flexinfer_proxy_lane_full_seconds_total{model}` | Seconds a lane's in-flight requests were at or over its seats |
| `flexinfer_proxy_lane_full_episodes_total{model}` | Times a lane reached its seats |
| `flexinfer_proxy_least_loaded_reservations_total{model}` | Least-loaded pick reservations recorded per model (burst-spread placeholders ahead of the connection gauge) |
| `flexinfer_proxy_least_loaded_reservations_expired_total{model}` | Reservations that expired before a real connection consumed them (dropped callers, rejected queue slots, cold-start timeouts) |
| `flexinfer_proxy_routing_decisions_total{model,strategy,key_source,outcome}` | Routing decisions by strategy and key source (`outcome`: `pod` or `service-fallback`) |
| `flexinfer_proxy_routing_target_hits_total{model,strategy,target}` | Route-hit distribution by selected target (`target` is pod IP:port or `service-dns`) |
| `flexinfer_proxy_routing_key_cardinality{model,strategy,key_source}` | Approximate unique routing-key count per source (bounded in-memory tracker) |
| `flexinfer_proxy_routing_key_cardinality_overflow_total{model,strategy,key_source}` | Number of times cardinality tracking reached its cap |

### Shared service-label routing

When multiple Ready Models claim the same service label, set
`proxy.routing.labelGroupMode` (or
`FLEXINFER_PROXY_LABEL_GROUP_ROUTING`) to control member selection. The default
is `round-robin`. `least-loaded` selects the Ready Model with the fewest active
proxy connections and round-robins ties; it is the recommended mode for
single-sequence long-context replicas. Least-loaded also reserves each pick for
`PROXY_LEAST_LOADED_RESERVATION_TTL` (default `10s`, `0` to disable) so a burst
of concurrent requests spreads across members instead of stampeding whichever
member the connection gauge still shows as idle — see
[Least-Loaded](#least-loaded) for details. Prefix and session modes remain
available when cache affinity matters more than current load.

#### Preferred member (route-priority)

For asymmetric groups — a fast primary plus a slower availability fallback —
annotate the preferred Model with `flexinfer.ai/route-priority` (integer,
higher wins, absent = 0):

```yaml
metadata:
  annotations:
    flexinfer.ai/route-priority: "100"
```

The proxy narrows every pick to the highest-priority tier of the *Ready*
members before the configured mode runs: while the primary is Ready it takes
all traffic (decision outcome `priority_pick`), and the moment it leaves Ready
the group degrades to the next tier. When no member is Ready, the
deterministic cold-start target is the alphabetically first member of the
highest-priority tier. Members without the annotation share tier 0, so
symmetric fleets are unaffected. Within a tier the configured mode
(round-robin, least-loaded, hash pinning) applies unchanged. This is a routing
preference only — it is unrelated to `spec.gpu.priority`, which governs
shared-GPU election.

Example: the `orpheus-tts` TTS group prefers its gfx1100 twin (realtime
generation) and falls back to the warm gfx906 twin only when a gaming lease
evicts the primary.

#### Standby copies (standby-for, lane-seats)

A group can keep a copy of its model parked and have the proxy wake it under
load. Annotate the parked copy with the label it stands by for, and give every
member the number of requests it serves at once at full speed:

```yaml
# the warm copy
metadata:
  name: orpheus-3b-radeonvii
  annotations:
    flexinfer.ai/lane-seats: "1"
spec:
  serviceLabels: [orpheus-tts]
---
# the standby: same weights on another card, parked until it is needed
metadata:
  name: orpheus-3b-7900xtx
  annotations:
    flexinfer.ai/standby-for: orpheus-tts
    flexinfer.ai/lane-seats: "1"
spec:
  serviceLabels: [orpheus-tts]
  serverless:
    minReplicas: 0
    idleTimeout: 10m
```

`lane-seats` falls back to `spec.config.maxNumSeqs` (vLLM) and then
`spec.config.parallel` (llama.cpp). A member that declares none of the three
never counts as full.

For a label with at least one standby, the proxy picks by free seats, whatever
`labelGroupMode` is set:

- A Ready member has a free seat while its in-flight requests are below its
  seats.
- The request goes to a member with a free seat in the highest
  `route-priority` tier that has one, least-loaded first. A lower tier takes
  the overflow of a full preferred tier (decision outcome `seat_spill`)
  instead of being shadowed by it.
- When no Ready member has a free seat (outcome `saturated`), the request is
  still served, on the member least over its seats, and the proxy stamps
  demand on one standby that is not Ready.

The stamp is a request, not a guarantee. The shared-GPU election on the
standby's card decides:

- The standby joins the card only if it fits the VRAM and hardware-queue
  budget beside the lanes already there.
- A standby whose `spec.gpu.priority` is below the card's Ready lanes never
  takes the card from them. One at equal priority can take it from an idle
  lane, so keep a standby below every lane it must not evict.

One standby is woken at a time. A standby that has not started loading 30 s
after its stamp was refused by its card, and the next standby (by
`route-priority`, then name) is tried. Once it is Ready the standby is an
ordinary member with seats. It is released by its own `idleTimeout`: when the
preferred members have free seats again it gets no requests.

What does not wake a standby: a request that names a member directly instead
of the label, the proxy's own background workload (jobs and prewarm), and a
group whose Ready members do not all declare seats. A group with no Ready
member cold-starts as before. Seats are counted per proxy replica.

The annotation is the opt-in to demand on a parked lane, so a standby with
`spec.litellm.enabled: false` is woken too, although a request that names it
would never cold-start it.

A standby that runs in its node's runtime pod is loaded there as a process, so
waking it creates no pod. A standby whose backend the runtime image does not
bundle gets its own Deployment, with the pod start that implies.

Watch `flexinfer_proxy_standby_wake_total{label,standby,outcome}`: `requested`
(demand stamped), `throttled` (the standby already carries a fresh stamp),
`failed` (the stamp could not be written), `none_wakeable` (every standby is
Ready, Failed, unstaged or was refused by its card) and `background`.

#### Overflow for a named lane (overflow-to)

Standby copies act on requests for a service label. A request that names a
lane is served on that lane however full it is, and the extra request waits
in the engine's queue. To let it use a copy of the same weights on another
card, annotate the lane with the lanes that may take its overflow, in order:

```yaml
metadata:
  name: qwen4-35b-a3b-workhorse
  annotations:
    flexinfer.ai/overflow-to: qwen4-35b-a3b-xtx
```

That is the 5930k workhorse: one slot, with the same model and spec on the
7900 XTX's tenant.

While the lane has a free seat nothing changes. Once its in-flight requests
reach its seats (`flexinfer.ai/lane-seats`, else `spec.config.maxNumSeqs`,
then `spec.config.parallel`), the next request goes to the first listed lane
that can take it. That lane must be Ready with its breaker closed, serve the
request's path, have a context window at least as large as the source's, and
have a free seat of its own. A lane that declares no seats is never full and
never overflows.

- **Every caller class overflows.** On a lane that enforces QoS classes a
  background or batch request is out of seats once the seats left after the
  interactive reserve are taken, so it overflows before it would wait at the
  gate.
- **A failing target does not fail the request.** If the target answers 5xx
  or 429 before the first byte, the answer is held back and the source serves
  the request. A request is moved at most once.
- **A parked target is woken by interactive requests only.** When the lane is
  full and a listed target is parked, an interactive request stamps demand on
  it, throttled and one target at a time, as for a standby copy. The
  shared-GPU election decides whether it runs, so a target with a lower
  `gpu.priority` than its card's Ready leader never takes the card. Background
  and batch requests create no demand.
- **Not moved:** jobs and prewarm, requests for a LoRA adapter, and requests
  whose body is not JSON (audio uploads).

A lane whose breaker is open counts as full, so its requests go to a target
that can take them and are not refused while that target is idle.

The response carries `X-FlexInfer-Overflow-Route` only when the lane was full:
`<source>-><target>`, `<source>-><target>;fallback=<status>` or
`<source>;stayed=<reason>`. `X-FlexInfer-Served-By` names the lane that
answered. `flexinfer_proxy_overflow_route_total{source,target,outcome,reason}`
counts `rerouted`, `fallback` and `skipped`; `skipped` is counted once per
target that could not take the request, with the same reasons as class
routing (`target_not_ready`, `target_no_seat`, `target_window`, ...).

Two more annotations on the same lane change what a full lane does, and both
are off unless set (`docs/specs/labels-and-annotations.md`):

- `flexinfer.ai/overflow-warm-stay: "<bytes>"` keeps a chat completion on the
  lane when the lane was recently sent at least that many bytes of the same
  conversation. A spill would make the other lane read the whole prompt again;
  the lane that has it cached picks it up when its slot frees. The header reads
  `<source>;stayed=warm_prefix`, and the counter has `outcome="skipped"`,
  `reason="warm_prefix"`, `target="none"`.
- `flexinfer.ai/overflow-wait: "<duration>"` holds a request that finds the
  lane and its targets full, and serves it on whichever has a free seat first,
  in arrival order. The header ends with `;waited=<ms>`. Held requests show in
  `flexinfer_proxy_overflow_wait_depth{source}` and
  `flexinfer_proxy_overflow_wait_duration_seconds{source,outcome}`. Keep the
  duration under your callers' first-byte timeouts: a held request gets no
  bytes. A held request is never released to a lane that stopped being Ready
  or opened its breaker while it waited, its own lane included.

With both set, a conversation the lane has read stays on it and is not held;
other requests are held for the first free seat.

List only lanes that serve the same model: the request body is forwarded
unchanged apart from the served name.

#### Which lanes are full

Before annotating a lane with `standby-for` or `overflow-to`, check how often
it runs out of seats. The proxy measures it for every lane, annotated or not,
and these metrics change no routing:

- `flexinfer_proxy_lane_arrivals_total{model,class,seat}` counts each request
  that arrives at a Ready lane with `seat="free"`, `"full"` (the lane's
  in-flight requests were at or over its seats) or `"undeclared"` (the lane
  declares no seats, so nothing acts on it). A request that class routing or
  overflow routing moves is counted once, on the lane it named; the lane that
  serves it does not count it again. Jobs and prewarm are not counted.
- `flexinfer_proxy_lane_full_seconds_total{model}` is the time the lane spent
  at or over its seats and `flexinfer_proxy_lane_full_episodes_total{model}`
  how often it got there. These follow the requests the lane serves, moved
  ones included, because those hold its seats.
- `flexinfer_proxy_lane_seats{model}` is the seat count, to set beside
  `flexinfer_proxy_active_connections{model}`.

Lanes that were at their seats for more than 10 minutes in the last day:

```promql
sum by (model) (increase(flexinfer_proxy_lane_full_seconds_total[1d])) > 600
```

The share of a lane's arrivals that found it full:

```promql
sum by (model) (increase(flexinfer_proxy_lane_arrivals_total{seat="full"}[1d]))
  / sum by (model) (increase(flexinfer_proxy_lane_arrivals_total{seat!="undeclared"}[1d]))
```

Seats and in-flight requests are counted per proxy replica, as overflow
routing counts them. The `full` label compares in-flight requests to the
lane's own seats; it does not hold back the interactive reserve that
overflow routing applies to background and batch requests on a lane that
enforces QoS classes.

#### Context overflow (context-overflow-to)

A lane with a short context window can hand prompts that do not fit to a
sibling with a larger window. Annotate the short lane with the target Model
(or one of its aliases):

```yaml
metadata:
  annotations:
    flexinfer.ai/context-overflow-to: qwen4-35b-a3b-xtx
```

The 5930k workhorse set this to `qwen4-35b-a3b-xtx`, the 7900 XTX's
always-on tenant, from 2026-12-15 until the Qwen4 swap on the 5930k (C0 of
row `gfx1100-5930k-workhorse-qwen4-2026-12-15`). Both gfx1100 cards now hold
131,072 tokens, so no lane sets it.

On `/v1/chat/completions` and `/v1/completions`, the proxy holds back the
runtime's 400. If it is a prompt-length rejection, from vLLM ("maximum
context length" / "maximum model length") or llama.cpp's llama-server
("exceeds the available context size" / "is larger than the max context
size"), the proxy replays the original request once to the target. Both
runtimes refuse a streamed request with the same JSON 400 before any stream
starts, so streamed requests reroute too. The target rewrites the model name and clamps
`max_tokens` for its own window, and the response carries
`X-FlexInfer-Context-Overflow: <model>-><target>`.

Everything else passes through unchanged: success, streams and other 400s.
Two guards:

- The target must already be Ready. The reroute never cold-starts it, so it
  cannot preempt a shared GPU's leader, and the client gets the original 400
  instead.
- A rerouted request is never rerouted again.

The replay runs under the target's own lane breaker:

- **Budget.** It uses the target's `flexinfer.ai/lane-first-byte-budget`. The
  breaker waits for the first generated token, even on a streamed request, so
  a target that has to prefill long prompts needs a budget sized for that
  prefill. The 120 s default cuts anything longer.
- **Open breaker.** A target whose breaker is open gets no reroute, and the
  client gets the original 400.

Watch `flexinfer_proxy_context_overflow_total{model,target,outcome}`, where
outcome is `rerouted` or `target_unavailable`. Do not also opt the short lane
into context-bounded admission (`flexinfer.ai/admission`): its 413 is
returned before the runtime is asked, so nothing would reroute.

#### Unavailable reroute (unavailable-reroute-to)

A lane with an equivalent elsewhere, such as the same weights on another card,
can hand requests to it while it cannot serve. Annotate the lane with the
equivalent Model (or one of its aliases):

```yaml
metadata:
  annotations:
    flexinfer.ai/unavailable-reroute-to: qwen38-27b-xtx-warm-canary
```

The proxy serves the request once on the equivalent when two things hold. The
requested Model must be in one of these states:

| Reason | State |
|---|---|
| `failed` | `Failed`: GPU-degraded or missing node, failed load, stalled engine. |
| `parked` | Shared-group `preemptedBy` carries `primary/`, `gpu-lease/` or `gaming/`. |
| `preempted` | Queued behind a holder of strictly higher `gpu.priority`, which keeps the card until it idles out. |

The equivalent must also be Ready, serve the request path, and have a closed
lane breaker. The equivalent rewrites the model name, and the response carries
`X-FlexInfer-Unavailable-Reroute: <model>-><target>`. The reroute runs under
the target's lane breaker and `flexinfer.ai/lane-first-byte-budget`, as the
context-overflow replay does.

Everything else takes the normal path unchanged:

- A Model that is Ready, scaled to zero, or queued behind an equal- or
  lower-priority holder. Demand promotes those.
- A target that is not Ready. It is never cold-started from here, so the
  reroute cannot preempt a shared GPU's leader. The requested Model's own cold
  start still records demand, which a
  [`failover-for`](gpu-sharing.md#failover-stand-ins-failover-for) stand-in
  inherits.
  The exception is a Model parked by a gaming session (`gaming/`): no demand
  starts it until the session ends, so with no Ready target it answers
  `503 model_parked` at once and records no demand. See
  [the gaming runbook](gaming-mode-runbook.md#what-inference-callers-get-during-a-session).
- Background requests, which measure the lane they name.
- LoRA adapter requests.
- Models with `litellm.enabled: false`.

The target is served directly, so its own `unavailable-reroute-to` is never
consulted, and a pair can point at each other. Mills and LiteLLM's alias
rewrite address lanes by concrete name, so the label-group fallback never sees
their requests; this annotation is what moves them.

Watch `flexinfer_proxy_unavailable_reroute_total{model,target,reason,outcome}`,
where outcome is `rerouted` or `target_unavailable`.

### Logs

Enable debug logging to see routing decisions:

```text
routing to pod model=my-model strategy=prefix target=10.0.0.5:8000 key_source=explicit-header
routing fallback to service model=my-model strategy=prefix key_source=none
```

## Chat-with-Doc Benchmark Scenario

Use this benchmark to validate route stability and key-signal health for
`flexinfer.ai/routing: prefix` workloads.

### Scenario Goals

- Verify deterministic routing under repeated document-context traffic
- Verify malformed/invalid keys degrade safely (no routing failure)
- Measure route-hit distribution and key cardinality behavior
- Compare latency against a default-routing baseline

### Test Profile

Run three traffic phases against the same model service:

1. `explicit-stable`: repeated requests with a small fixed set of explicit cache keys
2. `canonical-context`: no explicit key, but stable system + document context segments
3. `malformed-key`: malformed `X-Flexinfer-Cache-Key` values to exercise fallback

### Example Load Generator (in-cluster)

```bash
kubectl -n flexinfer-system run routing-bench --image=python:3.11-alpine --restart=Never -- sleep 900
kubectl -n flexinfer-system exec routing-bench -- python3 - <<'PY'
import json, time, urllib.request

model_service = "http://YOUR-MODEL.flexinfer-system.svc.cluster.local:8000/v1/chat/completions"
headers = {"Content-Type": "application/json"}
docs = [
    ("tenant-a/doc-1", "FlexInfer routing guide section A"),
    ("tenant-a/doc-2", "FlexInfer routing guide section B"),
    ("tenant-a/doc-3", "FlexInfer routing guide section C"),
]

def run_phase(name, make_request, iterations=60):
    lat = []
    ok = 0
    for i in range(iterations):
        req = make_request(i)
        start = time.time()
        try:
            with urllib.request.urlopen(req, timeout=60) as resp:
                if 200 <= resp.status < 300:
                    ok += 1
                _ = resp.read()
        except Exception:
            pass
        lat.append(time.time() - start)
    lat_sorted = sorted(lat)
    p50 = lat_sorted[int(len(lat_sorted) * 0.50)]
    p95 = lat_sorted[int(len(lat_sorted) * 0.95)]
    print(f"{name}: ok={ok}/{iterations} p50={p50:.2f}s p95={p95:.2f}s")

def body(doc_text):
    return json.dumps({
        "model": "/models",
        "messages": [
            {"role": "system", "content": "You answer using provided document context only."},
            {"role": "user", "content": f"Summarize: {doc_text}"}
        ],
        "document_context": doc_text,
        "max_tokens": 120
    }).encode()

def explicit_stable(i):
    key, doc = docs[i % len(docs)]
    h = dict(headers)
    h["X-Flexinfer-Cache-Key"] = key
    return urllib.request.Request(model_service, data=body(doc), headers=h)

def canonical_context(i):
    _, doc = docs[i % len(docs)]
    return urllib.request.Request(model_service, data=body(doc), headers=headers)

def malformed_key(i):
    _, doc = docs[i % len(docs)]
    h = dict(headers)
    h["X-Flexinfer-Cache-Key"] = f"bad key with spaces {i}"
    return urllib.request.Request(model_service, data=body(doc), headers=h)

run_phase("explicit-stable", explicit_stable)
run_phase("canonical-context", canonical_context)
run_phase("malformed-key", malformed_key)
PY
kubectl -n flexinfer-system delete pod routing-bench
```

### PromQL Signals

Replace `$MODEL` with the ModelDeployment name.

```promql
# Key source mix
sum by (key_source) (
  rate(flexinfer_proxy_routing_decisions_total{model="$MODEL",strategy="prefix"}[5m])
)

# Service fallback ratio (should stay low in stable phases)
sum(rate(flexinfer_proxy_routing_decisions_total{model="$MODEL",strategy="prefix",outcome="service-fallback"}[5m]))
/
sum(rate(flexinfer_proxy_routing_decisions_total{model="$MODEL",strategy="prefix"}[5m]))

# Route-hit distribution by target
sum by (target) (
  rate(flexinfer_proxy_routing_target_hits_total{model="$MODEL",strategy="prefix"}[5m])
)

# Approximate key cardinality by source
max by (key_source) (
  flexinfer_proxy_routing_key_cardinality{model="$MODEL",strategy="prefix"}
)

# Cardinality tracker cap hits (should remain 0 in normal traffic)
increase(flexinfer_proxy_routing_key_cardinality_overflow_total{model="$MODEL",strategy="prefix"}[15m])

# p95 request latency for before/after routing comparison
histogram_quantile(0.95, sum by (le) (
  rate(flexinfer_proxy_request_duration_seconds_bucket{model="$MODEL"}[5m])
))
```

### Expected Signals

| Phase | Expected key source | Expected routing outcome | Cardinality expectation |
|------|----------------------|--------------------------|-------------------------|
| `explicit-stable` | `explicit-header` dominates | `pod` dominates, low fallback ratio | tracks fixed explicit key set (small, stable) |
| `canonical-context` | `canonical` dominates | `pod` dominates | tracks distinct normalized doc/system contexts |
| `malformed-key` | explicit source drops; canonical/session fallback increases | no routing failure; fallback may rise but remains bounded | no uncontrolled growth; overflow counter stays `0` |

Latency guidance:
- Compare against a short baseline run with default routing on the same model/config.
- Treat this benchmark as a pass when `prefix` routing is non-regressive (similar p95) and
  route stability improves for repeated context traffic.

## Troubleshooting Runbook (Prefix Routing)

Use this checklist when `flexinfer.ai/routing: prefix` traffic shows unexpected
latency, unstable target selection, or elevated service fallback.

### 1. Capture a Baseline Snapshot

```bash
NS=flexinfer-system
MODEL=<model-name>

kubectl get modeldeployment -n "${NS}" "${MODEL}" -o yaml | rg "routing|replicas|conditions"
kubectl get svc,endpoints -n "${NS}" -l "flexinfer.ai/model=${MODEL}" -o wide
kubectl get pods -n "${NS}" -l "flexinfer.ai/model=${MODEL}" -o wide
```

Expected:
- Routing annotation is `prefix`
- Service and endpoints exist and point to Ready pods
- Replica count and Ready pods align

### 2. Check Routing Outcomes and Key Sources

```bash
# Proxy decision logs for this model
kubectl logs -n "${NS}" deployment/flexinfer-proxy --since=15m | \
  rg "model=${MODEL} .*strategy=prefix"

# Fast signal for service fallback events
kubectl logs -n "${NS}" deployment/flexinfer-proxy --since=15m | \
  rg "model=${MODEL} .*strategy=prefix.*service-fallback|fallback to service"
```

PromQL quick checks:

```promql
# Fallback ratio by model
sum(rate(flexinfer_proxy_routing_decisions_total{model="$MODEL",strategy="prefix",outcome="service-fallback"}[5m]))
/
sum(rate(flexinfer_proxy_routing_decisions_total{model="$MODEL",strategy="prefix"}[5m]))

# Target-hit spread by pod/service
sum by (target) (
  rate(flexinfer_proxy_routing_target_hits_total{model="$MODEL",strategy="prefix"}[5m])
)
```

Expected:
- Stable traffic: fallback ratio remains low
- `key_source` trends match workload phase (`explicit-header`, `canonical`, or fallback sources)
- Target distribution changes gradually, not erratically

### 3. Validate Behavior During Endpoint Churn

In one terminal, watch endpoints and pods:

```bash
kubectl get endpoints -n "${NS}" -l "flexinfer.ai/model=${MODEL}" -w
kubectl get pods -n "${NS}" -l "flexinfer.ai/model=${MODEL}" -w
```

In another terminal, run the Chat-with-Doc benchmark scenario from this doc while
you restart the model deployment:

```bash
kubectl rollout restart deployment/"${MODEL}" -n "${NS}"
kubectl rollout status deployment/"${MODEL}" -n "${NS}" --timeout=5m
```

Expected:
- Temporary fallback increase during pod replacement is acceptable
- Fallback ratio returns to baseline after rollout completion
- No persistent `service-fallback` dominance after pods become Ready

### 4. Pod Restart Triage Checklist

If fallback does not recover after restart:

```bash
kubectl describe deployment -n "${NS}" "${MODEL}"
kubectl describe endpoints -n "${NS}" -l "flexinfer.ai/model=${MODEL}"
kubectl logs -n "${NS}" deployment/flexinfer-proxy --since=30m | \
  rg "model=${MODEL} .*strategy=prefix|ring|endpoint|fallback"
```

Inspect for:
- Pods failing readiness probes
- Endpoint list not updating after pod replacement
- Persistent malformed explicit keys (invalid charset/length) forcing fallback
- Unexpected routing mode changes in `ModelDeployment` annotations

### 5. Common Symptoms

| Symptom | Likely cause | First action |
|--------|---------------|--------------|
| High fallback ratio in steady-state | Missing/NotReady endpoints | Verify pod readiness and endpoint objects |
| Sudden target churn with stable traffic | Frequent pod restarts or rolling update in progress | Check rollout status and restart loops |
| Prefix requests route like random service LB | Invalid explicit keys or no canonical context | Validate request keys and system/doc context fields |
| Cardinality spike | Unbounded key input (client noise) | Tighten key-length/segment limits via proxy routing knobs |

## Recommendations

### When to Use Session Affinity

- Chat applications with conversation history
- Applications that maintain state across requests
- Workloads with variable context lengths

### When to Use Prefix Routing

- Applications with shared system prompts (e.g., coding assistants)
- Multi-tenant scenarios
- RAG applications with shared context documents

### When to Use Least-Loaded Routing

- Variable request durations (some fast, some slow)
- Batch processing with mixed workloads
- Preventing hot spots on specific pods

### When to Use Default Routing

- Stateless inference (embeddings, single-shot completions)
- Applications that already handle their own routing
- Development/testing environments

## Graceful Degradation

If the routing layer encounters issues, it falls back to Kubernetes Service routing:

- No ready endpoints → Service DNS
- Session ID not found → Random pod selection
- Hash ring empty → Service DNS

This ensures requests are never dropped due to routing configuration.
