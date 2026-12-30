---
title: Metrics
description: Prometheus metrics exposed by FlexInfer components.
---

# Metrics

FlexInfer components expose Prometheus metrics. The exact set depends on which binaries you deploy.

## Where Metrics Live

- **Controller manager (`flexinfer-manager`)**: exposes `/metrics` on `--metrics-bind-address` (default `:8080`) via controller-runtime.
- **Proxy (`flexinfer-proxy`)**: exposes `/metrics` on the proxy HTTP port (default `:8080`).
- **Node agent (`flexinfer-agent`)**: exposes `/metrics` on `--metrics-port` (default `:9100`).
- **Unified runtime (`flexinfer-runtime`)**: exposes `/metrics` on the runtime API port (default `:8080`).

Note: backend containers (e.g. diffusers-api, llama.cpp servers) are not required to expose Prometheus metrics. In the homelab, `diffusers-api` returns `404` for `/metrics` (expected).

## Shared Metrics Library (`pkg/metrics`)

Defined in `services/flexinfer/pkg/metrics/exporter.go`:

- `flexinfer_tokens_per_second{model,backend,node}`
- `flexinfer_model_load_seconds{model,node}` (most recent activation-to-Ready load; the last cold-start observation)
- `flexinfer_gpu_temperature_celsius{gpu,node}`
- `flexinfer_gpu_power_watts{gpu,node}` (node agent; board power from sysfs hwmon, only on nodes in `--gpu-power-nodes`; see [GPU power](#gpu-power-node-agent))
- `flexinfer_gpu_power_sampler_active{node}` (node agent; `1` while sampling, `0` after the sampler stopped itself, absent where sampling is off)
- `flexinfer_lane_energy_joules_total{model,node,gpu}` (node agent; counter of GPU energy attributed to a lane, see [lane energy](#lane-energy-node-agent))
- `flexinfer_gpu_vram_free_bytes{gpu,node,vendor}`
- `flexinfer_gpu_vram_total_bytes{gpu,node,vendor}`
- `flexinfer_gpu_vram_used_bytes{gpu,node,vendor}`
- `flexinfer_gpu_vram_utilization_percent{gpu,node,vendor}`
- `flexinfer_modelcache_resident_seconds{cache,node,strategy}`
- `flexinfer_dev_shm_utilization_percent{node}`
- `flexinfer_node_local_cache_bytes{node,namespace,model,orphan}` (node agent; allocated bytes of each `strategy: Local` cache directory, only with `--local-cache-root`; see [Local cache inventory](#local-cache-inventory-node-agent))
- `flexinfer_node_local_cache_orphans{node}` (node agent; count of the orphan entries above)
- `flexinfer_modelcache_evictions_total{cache,node,policy}`
- `flexinfer_modelcache_hit_rate{cache,node}`
- `flexinfer_modelcache_size_bytes{cache,node,strategy}`
- `flexinfer_modelcache_access_count{cache,node}`
- `flexinfer_modelcache_phase{cache,namespace,phase}`
- `flexinfer_kvcache_pressure_evictions_total{model,namespace}` (counts Evict-policy scale-downs under KV-cache pressure)
- `flexinfer_quantization_duration_seconds{model,format,type}` (histogram)
- `flexinfer_quantization_compression_ratio{model,format}`
- `flexinfer_quantization_jobs_total{model,status}`
- `flexinfer_quantization_cache_size_bytes{model,format}`
- `flexinfer_model_cold_start_duration_seconds{model,namespace,backend,cache_strategy,serving_path}` (histogram; buckets to 1800 s; `serving_path` = `deployment|runtime`)
- `flexinfer_model_swap_duration_seconds{model,namespace,backend,group,serving_path}` (histogram; buckets to 900 s; `serving_path` = `deployment|runtime`)
- `flexinfer_gpu_lease_active{group,namespace,owner}` (1 while a training/quant GPU lease holds a shared-GPU group and the serving incumbent is parked, 0 once released)
- `flexinfer_gpu_lease_acquired_total{group,namespace,owner}` (counter — total GPU lease acquisitions by training workloads)
- `flexinfer_model_backfill_starts_total{backfill,namespace,model}` (counter — admitted background Job attempts)
- `flexinfer_model_backfill_completions_total{backfill,namespace,model,result}` (counter — terminal attempts by result)
- `flexinfer_model_backfill_preemptions_total{backfill,namespace,model,reason}` (counter — foreground/gaming cancellations)
- `flexinfer_model_backfill_useful_running_seconds_total{backfill,namespace,model}` (counter — cumulative running time, excluding idle waits)

### GPU power (node agent)

`flexinfer_gpu_power_watts` is read from the amdgpu hwmon attribute
`power1_average` (the SMU's averaged board power, what `rocm-smi` reports), or
`power1_input` where a kernel exposes only that, converted from microwatts. The
agent never runs `rocm-smi`/`amd-smi` for it. Sampling is **off by default** and
enabled per node by name (`--gpu-power-nodes`, chart `agent.gpuPower.nodes`; no
wildcard), at `--gpu-power-interval` (default `1s`, minimum `500ms`).

- `gpu` is the DRM card index (`/sys/class/drm/cardN`), the same index
  `flexinfer_gpu_healthy` uses. It can differ from the `rocm-smi` index that
  `flexinfer_gpu_temperature_celsius` carries (the 5930k's discrete card is
  `card1` in sysfs and `0` in `rocm-smi`), so join power and temperature on
  `node`, not `gpu`.
- Only discrete cards are sampled (the iGPU filter of the health sentinel
  applies); a runtime-suspended card is skipped, not woken.
- The sampler stops for good, until the agent restarts, when the health
  sentinel reports the node degraded, a read fails with a device I/O error
  (`EIO`/`EREMOTEIO`/`ENXIO`/`ENODEV`), or a card's reads fail 5 times in a row
  (missing file, unparsable, or above 1000 W). It logs the reason
  (`GPU power sampling stopped`), deletes its `flexinfer_gpu_power_watts`
  series and sets `flexinfer_gpu_power_sampler_active` to `0`.

### Lane energy (node agent)

`flexinfer_lane_energy_joules_total{model,node,gpu}` integrates the power
samples on nodes where power sampling is on.

**Attribution rule.** Between two consecutive good samples of a card the agent
adds `(P_prev + P_now) / 2 × Δt` joules, split **equally** among the lanes
Active on the card at the later sample. A lane is Active on the card when its
`Model` (in the agent's namespace) is phase `Ready`, `status.gpu.node` is this
node, and it allocates a GPU (CPU-only lanes on the same node are not counted).
The lane set is re-listed every 15 s, so a lane that turns Ready or parks is
attributed at most 15 s late; three failed listings in a row clear it until
the API answers again.

- Energy while no lane is Active is attributed to nobody (an idle card's draw
  is no lane's cost). While any lane is Active, `sum by (node, gpu)` of the
  counter's rate equals the card's sampled power.
- On a shared card the split is by head count, not by work: the Radeon VII's
  four co-Active lanes (bge-large, bge-reranker, gte, orpheus) each get a
  quarter of its draw although gte carries most of the ~119K requests a day.
  A traffic- or busy-time-weighted split is a possible refinement; the equal
  split is the stated rule.
- Steps longer than 5 sampling periods (a stalled loop, a runtime-suspended
  card, a failed read) are not integrated. `Loading` and `Preempted` time is
  not attributed.
- A node with more than one sampled discrete card attributes nothing: the
  agent cannot tell which card a lane holds. Every node in the fleet has one.
- Needs `get`/`list` on `models.ai.flexinfer` in the agent's namespace; the
  chart grants it only while `agent.gpuPower.nodes` is non-empty.

Tokens per joule (the chart's Mission Control dashboard, "Tokens per Joule by
Lane"):

```promql
sum by (model) (rate(flexinfer_proxy_request_completion_tokens_sum[5m]))
  / sum by (model) (rate(flexinfer_lane_energy_joules_total[5m]) > 0)
```

and the same with `flexinfer_proxy_prompt_tokens_total` for embedding and
rerank lanes. Both token counters are the proxy's, keyed by resolved model,
and miss streaming requests that end without a usage chunk.

### Local cache inventory (node agent)

With `--local-cache-root` (chart `agent.localCacheInventory.enabled`, default
off) the agent walks the Local cache base every `--interval` in its own
goroutine: `<base>/<ns>/<name>` is one entry when a Model lives in namespace
`<ns>`, and anything else directly under the base is one entry with an empty
`namespace`. `orphan="true"` when no Model of that namespace/name exists (the
Models of every namespace, an uncached `List`; the chart grants cluster-wide
`get`/`list` on `models.ai.flexinfer` only while enabled). Sizes are du's:
allocated blocks, hard links once, symlinks not followed, cached per directory
until its mtime moves or 10 min pass.

- Before the first successful Model listing nothing is exported; afterwards a
  failed listing reuses the last good one. An unreadable base deletes the
  node's series.
- Cardinality: `namespace` and `model` are directory names on one node's disk,
  a few dozen per node, each holding GBs. A series is deleted when its
  directory goes or its orphan state flips; the Model list never adds one.
- User guide and alert: [Finding orphaned `Local` caches](../user/caching.md#finding-orphaned-local-caches).

### Registry Note (Important)

These metrics are registered to **controller-runtime's Prometheus registry** so they show up on:

- `flexinfer-manager` `/metrics` (controller-runtime server)
- any component that serves `sigs.k8s.io/controller-runtime/pkg/metrics.Registry` (the agent does)

## Proxy Metrics (`flexinfer-proxy`)

Defined in `services/flexinfer/internal/proxy/metrics.go`:

- `flexinfer_proxy_requests_total{model,status}`: `status="parked_gaming"` counts requests refused with 503 `model_parked` because a gaming session holds the lane's node (not counted as `error`)
- `flexinfer_proxy_scale_ups_total{model}`
- `flexinfer_proxy_request_duration_seconds{model}` (histogram)
- `flexinfer_proxy_queued_requests_total{model}`
- `flexinfer_proxy_queue_rejected_total{model}`
- `flexinfer_proxy_queue_wait_duration_seconds{model}` (histogram)
- `flexinfer_proxy_active_connections{model}`
- `flexinfer_proxy_label_group_route_decisions_total{label,strategy,outcome}`
- `flexinfer_proxy_label_group_route_target_hits_total{label,strategy,model}`
- `flexinfer_proxy_standby_wake_total{label,standby,outcome}`
- `flexinfer_proxy_overflow_route_total{source,target,outcome,reason}` — requests that found a lane with `flexinfer.ai/overflow-to` at its seats; `outcome` is `rerouted`, `skipped` (once per target that could not take the request, `reason` says why; a held request that was released to the source after it stopped serving counts with `target` the source and `reason` `source_not_ready` or `source_breaker_open`) or `fallback`. A request the lane keeps under `flexinfer.ai/overflow-warm-stay` counts once as `skipped` with `reason="warm_prefix"` and `target="none"`, since no target was tried. A request on a lane with `flexinfer.ai/overflow-wait` that was held and did not go to a target counts as `held`: `target` is empty and `reason` is `source`, `timeout`, `client_gone` or `queue_full` (not held, the lane already held its maximum).
- `flexinfer_proxy_overflow_wait_depth{source}` — gauge: requests the proxy holds for a free seat, by the lane they arrived at (`internal/proxy/overflow_wait.go`).
- `flexinfer_proxy_overflow_wait_duration_seconds{source,outcome}` (histogram) — how long a request was held; `outcome` is `source`, `target`, `timeout` (then forwarded to the source) or `client_gone`.
- `flexinfer_proxy_reasoning_compat_total{model,rule}` — chat completions the proxy edited for a serving lane with `flexinfer.ai/reasoning-effort-compat`; `rule` is `effort_none`, `thinking_off_wins`, `effort_enables_thinking` or `effort_mapped`. Counted once per lane the request is forwarded to, not per retry.
- `flexinfer_proxy_lane_seats{model}` — gauge: each Model's declared seats (`flexinfer.ai/lane-seats`, else `spec.config.maxNumSeqs`, else `spec.config.parallel`; `0` is undeclared), from the Model index the proxy rebuilds at most every 5 s from its informer cache. A deleted Model drops out. Defined in `internal/proxy/lane_saturation.go`, as are the next three.
- `flexinfer_proxy_lane_arrivals_total{model,class,seat}` — requests that arrive at a Ready lane, by QoS class (`interactive`, `background`, `batch`) and `seat` = `free`, `full` (this replica's in-flight requests on the lane were at or over its seats) or `undeclared`. Counted once, on the lane the request named, before class routing or overflow routing moves it; the lane that then serves a moved request does not count it again. Not counted: the proxy-internal background workload (jobs, prewarm), requests to a lane that is not Ready (cold starts, unavailable reroutes) and v1alpha1 ModelDeployments. A LoRA adapter request counts on its parent Model.
- `flexinfer_proxy_lane_full_seconds_total{model}` — seconds the lane's in-flight requests in this replica were at or over its seats. Follows the requests the lane serves, moved ones included. An open episode is counted up to the scrape, so a lane that stays full shows it at once. Reported for every lane that has declared seats.
- `flexinfer_proxy_lane_full_episodes_total{model}` — times the lane's in-flight requests reached its seats.
- `flexinfer_proxy_queue_depth{model}`
- `flexinfer_proxy_endpoint_changes_total{model,change_type}`
- `flexinfer_proxy_endpoint_count{model}`
- `flexinfer_proxy_endpoint_refresh_duration_seconds` (histogram)
- `flexinfer_proxy_routing_decisions_total{model,strategy,key_source,outcome}`
- `flexinfer_proxy_routing_target_hits_total{model,strategy,target}`
- `flexinfer_proxy_routing_key_cardinality{model,strategy,key_source}`
- `flexinfer_proxy_routing_key_cardinality_overflow_total{model,strategy,key_source}`
- `flexinfer_proxy_rate_limited_total{model,scope}`
- `flexinfer_proxy_activation_retries_total{model}`
- `flexinfer_proxy_replays_total{lane,outcome}` — idempotent requests (embeddings, rerank, non-streaming transcription) replayed once after a 502/503/504 that coincided with a swap of their lane; outcome `same_lane`, `reroute` (served by the `flexinfer.ai/unavailable-reroute-to` equivalent), `failed` (the replay failed too) or `no_ready_lane` (nothing could serve within the bound). See `docs/specs/proxy-api.md` § Swap-safe replay.
- `flexinfer_proxy_input_window_total{lane,outcome}` — embeddings and rerank requests the retrieval input contract acted on; outcome `input_too_long` (the engine refused an over-window input and the caller got a typed 400), `truncated` (the engine refused, the inputs were cut on `"truncate": true` and the request was sent again), `truncate_unsupported` or `batch_too_large` (both refused before the lane saw them). See `docs/specs/proxy-api.md` § Retrieval input window.
- `flexinfer_proxy_activation_retry_wait_duration_seconds{model}` (histogram)
- `flexinfer_proxy_request_prompt_tokens{model}` (histogram) — upstream-reported
  `prompt_tokens` per request, by resolved model. Observes **all non-streaming
  completions, plus streaming completions that carry a terminal `usage` chunk**
  (i.e. the client set `stream_options.include_usage`). Streaming requests that
  omit that opt-in are still unobserved.
- `flexinfer_proxy_request_completion_tokens{model}` (histogram) — upstream-reported
  `completion_tokens` per request, by resolved model. Same coverage as the prompt
  histogram above.
- `flexinfer_proxy_completions_total{model,stream}` (counter) — successful completion
  responses by resolved model and `stream` flag. **Coverage denominator** for the two
  histograms above: the `stream="true"` share bounds the remaining blind spot
  (streaming requests without a usage chunk). Read it before trusting a
  histogram-based workload verdict — e.g.
  `sum by (stream) (rate(flexinfer_proxy_completions_total{model="gemma4-26b-a4b-gptq"}[1d]))`.
  A high streaming share whose usage chunks are absent means the shape data is
  biased and the verdict must be read with caution. Streaming usage-chunk capture
  shipped in `internal/proxy/usage_log.go` (`usageSniffingBody`).
- `flexinfer_proxy_completion_finish_reasons_total{model,finish_reason,stream}` (counter) — successful
  completions by resolved model, finish reason and `stream` flag. `finish_reason` is `stop`, `length`,
  `tool_calls`, `content_filter`, `function_call` or `other`. Streams are counted when they end, with or
  without `stream_options.include_usage`. A completion that reported no finish reason (usually a caller
  that disconnected mid-stream) is not counted, so the gap to `flexinfer_proxy_completions_total` is the
  number of those. A lane's share of truncated answers is
  `sum(rate(flexinfer_proxy_completion_finish_reasons_total{model="M",finish_reason="length"}[1d])) / sum(rate(flexinfer_proxy_completion_finish_reasons_total{model="M"}[1d]))`.
- `flexinfer_proxy_schema_constrained_requests_total{model,constraint,code}` (counter) — forwarded
  chat, completions and responses requests that constrain their output, by resolved model,
  constraint kind (`response_format.json_schema`, `structured_outputs.json`, `text.format.json_schema`,
  `tool_choice.required`, … see `docs/specs/proxy-api.md`, "Structured outputs and tool calls")
  and upstream status class (`2xx`, `4xx`, `5xx`). The proxy forwards those fields untouched; this
  is the tag. A lane's constrained share is
  `sum(rate(flexinfer_proxy_schema_constrained_requests_total{model="M",code="2xx"}[1d])) / sum(rate(flexinfer_proxy_completions_total{model="M"}[1d]))`;
  `code="4xx"` shows schemas the lane rejected. The `request usage` log line carries the same
  `schema_constrained=true constraint=<kind>` fields.
- `flexinfer_proxy_qos_decisions_total{class,lane,outcome}` (counter) — one per request by
  resolved QoS class (`interactive|background|batch`), lane (the Model it resolved to, the parent
  for a LoRA adapter) and outcome (`admitted`, `queued`, `rejected`, `canceled` on lanes that enforce classes,
  `unenforced` elsewhere). See
  `docs/specs/proxy-api.md`, "Caller QoS classes".
- `flexinfer_proxy_qos_ttft_seconds{class,lane}` (histogram) — streaming completions only: time
  from the proxy receiving the request to the first upstream body byte, queueing included.
- `flexinfer_proxy_qos_request_duration_seconds{class,lane}` (histogram) — end-to-end proxy
  duration per class.

> **Why these exist (traffic-shape observability).** The per-request usage *log*
> line (`event=request_usage`, `internal/proxy/usage_log.go`) is the richer
> source but is **unreachable in the log aggregator**: the proxy is pinned to a
> control-plane node whose pod logs are not scraped into Loki, and its stream is
> drowned by controller-runtime `v1 Endpoints is deprecated` spam. These two
> histograms are the durable, scrape-reliable view of the per-lane traffic mix.
> Read them to ground workload-conditional decisions — e.g. blanket n-gram
> speculative decoding is a win on short Q/A but a tax on long-form generation
> (`ngram-sd-workload-conditional`), so the completion-token distribution and the
> prompt:completion ratio per lane decide whether SD should stay on. Example:
> `histogram_quantile(0.5, sum by (le) (rate(flexinfer_proxy_request_completion_tokens_bucket{model="gemma4-26b-a4b-gptq"}[1d])))`.

**Log lines behind these metrics.** `request_id` joins the three lines of one completion:

- `event=request_start` — written when the request enters forwarding.
- `event=request_usage` — written when the response headers arrive. For a non-streaming completion it
  carries `prompt_tokens`, `completion_tokens` and `finish_reason`; for a stream it cannot.
- `event=request_stream_end` — written when a streamed completion's body closes: `request_id`,
  `requested_model`, `resolved_model`, `finish_reason`, and `prompt_tokens` and `completion_tokens`
  when the stream carried a usage chunk. A stream that ended without a finish reason has an empty
  `finish_reason` and `finish_reason_missing=true`.

All three carry `requested_model`, the model name as the caller sent it, before QoS-suffix, label, alias,
LoRA or overflow resolution. `model` and `resolved_model` name the serving lane once a request has been
rerouted, so filter on `requested_model` to find the requests sent to a name.

### Async jobs (`internal/proxy/jobs_metrics.go`)

Exported by the proxy replica that submits or runs the job; `model` is the job's requested model.

- `flexinfer_jobs_submitted_total{model,path}` — jobs accepted (`background: true`, `Prefer:
  respond-async` or `POST /v1/jobs`).
- `flexinfer_jobs_finished_total{model,phase}` — jobs this replica brought to `completed`,
  `failed`, `cancelled` or `incomplete`.
- `flexinfer_jobs_running{key}` (gauge) — jobs this replica is running, by concurrency key
  (`model/<name>`, or `gpu/<shared group>` for diffusers lanes sharing a card).
- `flexinfer_jobs_queue_wait_seconds{model}` (histogram) — submission to first claim.
- `flexinfer_jobs_run_seconds{model,phase}` (histogram) — first claim to terminal phase, lane cold
  starts and retries included.
- `flexinfer_jobs_retries_total{model,code}` — attempts that waited to retry their lane, by the
  error-envelope code that made them wait (`model_cold_starting`, `queue_full`, …).
- `flexinfer_jobs_webhook_deliveries_total{event,result}` — webhook attempts, `delivered` or
  `failed`.

The manager exports the job population and TTL deletions (`pkg/metrics`,
`controllers/inferencejob_controller.go`):

- `flexinfer_jobs{namespace,phase}` (gauge) — InferenceJobs by phase.
- `flexinfer_jobs_gc_deleted_total{namespace,phase}` — finished jobs deleted after
  `ttlAfterFinished`.

## Runtime Metrics (`flexinfer-runtime`)

Defined in `services/flexinfer/internal/runtime/metrics.go`:

- `flexinfer_runtime_info{node,gpu_vendor,gpu_arch,runtime_profile,runtime_digest}` (gauge; always `1`; metadata labels identify the DaemonSet profile and immutable image digest, or `unresolved` for mutable tags)
- `flexinfer_runtime_uptime_seconds`
- `flexinfer_runtime_model_loads_total{backend,result}`
- `flexinfer_runtime_model_unloads_total{backend,reason}`
- `flexinfer_runtime_model_load_duration_seconds{model,backend}` (histogram; backend process start → Ready, excludes incumbent unload and VRAM drain)
- `flexinfer_runtime_model_swap_duration_seconds{model,backend,outcome}` (histogram; load request → Ready or terminal failure, including opMu queueing, incumbent unload and VRAM drain; `outcome` = `ready|failed|rejected|cancelled`; buckets to 900 s)
- `flexinfer_runtime_loaded_models{backend}` (gauge; tracked backend subprocesses in any state)
- `flexinfer_runtime_vram_drain_seconds{outcome}` (histogram; wait after unloading incumbents for VRAM release; `outcome` = `drained|plateau|timeout|telemetry_lost`; bounded by `FLEXINFER_RUNTIME_VRAM_DRAIN_TIMEOUT`, default 10s, `0` disables)
- `flexinfer_runtime_vram_drain_timeouts_total`
- `flexinfer_runtime_vram_telemetry_unknown_total{check,reason}` (`check` = `admission|drain`; `reason` = `absent|out_of_range|below_loaded_estimate` — a used-VRAM reading below half the Ready models' summed `vramEstimateMB` is treated as unknown and fails open)
- `flexinfer_runtime_backend_group_leftovers_total{backend,result}` (unloads where backend process-group members outlived the direct child; `result` = `exited|killed|survived`)
- `flexinfer_runtime_model_state{model,backend,state}`
- `flexinfer_runtime_backend_crashes_total{model,backend}`
- `flexinfer_runtime_health_check_failures_total{model,backend}`
- `flexinfer_runtime_gpu_vram_total_bytes{gpu_vendor,gpu_arch}`
- `flexinfer_runtime_gpu_vram_used_bytes{gpu_vendor,gpu_arch}`
- `flexinfer_runtime_gpu_vram_free_bytes{gpu_vendor,gpu_arch}`
- `flexinfer_runtime_gpu_temperature_celsius{gpu_vendor,gpu_arch}`
- `flexinfer_runtime_hw_queues{gpu_vendor,gpu_arch,source}` (gauge; hardware compute queues on the runtime's GPU. `source="estimated"` sums the `hwQueueEstimate` of the runtime's subprocesses; `source="observed"` counts the compute queues KFD lists in `/sys/class/kfd/kfd/proc/*/queues` for every process on the GPU, refreshed every 15 s and at each load admission, AMD only)
- `flexinfer_runtime_hw_queue_budget{gpu_vendor,gpu_arch,kind}` (gauge; the GPUProfile `maxHWQueues` / `reservedHWQueues` the runtime last received with a load, `kind` = `max|reserved`; absent until a budgeted load arrives)

## GPUGroup Controller Metrics (v1alpha1) — never implemented, superseded

The `flexinfer_gpugroup_*` family (and the proxy-side
`flexinfer_proxy_gpugroup_*` pair) was specified for the v1alpha1 GPUGroup
workflow but never implemented: no `controllers/gpugroup_controller.go`
exists, and no code emits these series (verified 2026-06-10 via
`git grep 'flexinfer_gpugroup' -- '*.go'`). The v1alpha1
ModelDeployment + GPUGroup workflow was replaced by the v1alpha2 shared-GPU
group scheduler (`controllers/model_shared_gpu.go`).

Use the shared-group scheduling metrics instead (see "Recently Shipped
Metrics" below):

| Specified but never emitted | Live equivalent |
|---|---|
| `flexinfer_gpugroup_active_model` | `flexinfer_sharedgroup_state{state="Active"}` |
| `flexinfer_gpugroup_swaps_total` | `flexinfer_sharedgroup_preemptions_total` |
| `flexinfer_gpugroup_model_queue_depth` | `sum by (group) (flexinfer_sharedgroup_state{state="Queued"})` |
| run-duration / cooldown / swap-blocked series | none (anti-thrashing internals are not exported) |

## Recently Shipped Metrics

The following metrics were added as part of the Sprint 1 observability initiative:

- **Model lifecycle** (emitted by `flexinfer-manager`): ✅
  - `flexinfer_model_phase{model,namespace,phase}` (gauge; `1` for current phase)
  - `flexinfer_model_transitions_total{model,namespace,from,to,reason}` (counter)
  - `flexinfer_model_ready_latency_seconds{model,namespace,backend}` (histogram; reconcile to Ready)
- **Serverless activations** (emitted by proxy): ✅
  - `flexinfer_proxy_activation_duration_seconds{model,backend,result}` (histogram; request seen to Ready)
  - `flexinfer_proxy_activation_failures_total{model,reason}` (counter; scale_up, ready_timeout, context_cancelled)
- **Shared-group scheduling (v1alpha2)** (emitted by `flexinfer-manager`): ✅
  - `flexinfer_sharedgroup_state{group,model,namespace,state}` (gauge; Active/Queued/Preempted)
  - `flexinfer_sharedgroup_preemptions_total{group,namespace,from,to}` (counter)
  - `flexinfer_sharedgroup_hw_queues{group,namespace,gpu_arch,kind}` (gauge; only where the GPUProfile sets `maxHWQueues`. `kind` = `estimated` (summed `hwQueueEstimate` of the Active set) / `budget` (`maxHWQueues - reservedHWQueues`) / `reserved`)
- **Cache/prefetch** (emitted by `flexinfer-manager`): ✅
  - `flexinfer_model_cache_job_duration_seconds{model,namespace,job_type,result}` (histogram; download/abliterate/quantize)
  - `flexinfer_model_cache_failures_total{model,namespace,reason}` (counter)
  - `flexinfer_model_cache_job_create_conflicts_total{job_type}` (counter; AlreadyExists races tolerated by the idempotent-create guard during controller rolling updates — `job_type` is the stage: download/abliterate/quantize/publish/publish_validate/stage_publish/finetune/image_warmup/cache-stage/cache-check/cache-prefetch)
  - `flexinfer_owned_jobs_stale_generation{owner_kind,namespace,owner}` (gauge; Jobs owned by a Model/ModelCache whose `flexinfer.ai/owner-generation` stamp is older than the owner's current `metadata.generation` — i.e. created under a superseded spec. Observability only, never auto-deleted: `metadata.generation` bumps on any spec change, so an older stamp does not imply the Job is unwanted. Series present ⟺ stale Jobs exist for that owner)
- **Benchmarks** (emitted by benchmarker via `pkg/metrics`): ✅
  - `flexinfer_benchmark_tokens_per_second{model,backend,gpu_vendor,gpu_arch}` (gauge)
  - `flexinfer_benchmark_vram_used_bytes{model,backend,gpu_vendor,gpu_arch}` (gauge; defined, not yet populated)
