package proxy

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	laneBreakerOpen  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "flexinfer_proxy_lane_breaker_open", Help: "Whether a lane breaker is open."}, []string{"model"})
	laneBreakerTrips = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "flexinfer_proxy_lane_breaker_trips_total", Help: "Lane breaker openings."}, []string{"model"})
	requestsTotal    = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_requests_total",
			Help: "Total number of requests processed by the proxy.",
		},
		[]string{"model", "status"},
	)

	scaleUpsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_scale_ups_total",
			Help: "Total number of scale-up operations triggered.",
		},
		[]string{"model"},
	)

	// upstreamRetriesTotal counts upstream forward retries triggered by a
	// dial-class failure (stale direct-load target, rolling backend pod). A
	// rising rate for a model points at backend churn or a stale fast-path
	// target the proxy is self-healing.
	upstreamRetriesTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_upstream_retries_total",
			Help: "Total upstream forward retries after a dial-class failure, by model and reason.",
		},
		[]string{"model", "reason"},
	)

	requestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_request_duration_seconds",
			Help:    "Histogram of request processing duration.",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"model"},
	)

	// Request queue metrics
	queuedRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_queued_requests_total",
			Help: "Total number of requests queued during cold start.",
		},
		[]string{"model"},
	)

	queueRejectedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_queue_rejected_total",
			Help: "Total number of requests rejected due to full queue.",
		},
		[]string{"model"},
	)

	queueWaitDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_queue_wait_duration_seconds",
			Help:    "Time requests spent waiting in queue during cold start.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 20, 30, 60},
		},
		[]string{"model"},
	)

	activeConnections = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "flexinfer_proxy_active_connections",
			Help: "Number of active connections per model.",
		},
		[]string{"model"},
	)

	queueDepth = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "flexinfer_proxy_queue_depth",
			Help: "Current number of requests waiting in queue per model.",
		},
		[]string{"model"},
	)

	// Endpoint routing metrics
	endpointChangesTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_endpoint_changes_total",
			Help: "Total number of endpoint changes detected per model and change type.",
		},
		[]string{"model", "change_type"},
	)

	endpointCount = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "flexinfer_proxy_endpoint_count",
			Help: "Current number of endpoints per model.",
		},
		[]string{"model"},
	)

	endpointRefreshDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_endpoint_refresh_duration_seconds",
			Help:    "Time spent refreshing endpoints.",
			Buckets: []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1},
		},
	)

	// Context-aware routing observability metrics
	routingDecisionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_routing_decisions_total",
			Help: "Total routing decisions by model, strategy, key source, and outcome.",
		},
		[]string{"model", "strategy", "key_source", "outcome"},
	)

	routingTargetHitsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_routing_target_hits_total",
			Help: "Total routed request hits per model, strategy, and selected target.",
		},
		[]string{"model", "strategy", "target"},
	)

	routingKeyCardinality = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "flexinfer_proxy_routing_key_cardinality",
			Help: "Approximate unique routing key count observed per model/strategy/source (bounded in-memory set).",
		},
		[]string{"model", "strategy", "key_source"},
	)

	routingKeyCardinalityOverflowTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_routing_key_cardinality_overflow_total",
			Help: "Total times routing key cardinality tracking reached its in-memory cap per model/strategy/source.",
		},
		[]string{"model", "strategy", "key_source"},
	)

	// Rate limiting metrics
	rateLimitedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_rate_limited_total",
			Help: "Total number of requests rejected due to rate limiting.",
		},
		[]string{"model", "scope"},
	)

	proxyShutdownsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_shutdowns_total",
			Help: "Total proxy graceful shutdown lifecycle events by result.",
		},
		[]string{"result"},
	)

	proxyShutdownDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_shutdown_duration_seconds",
			Help:    "Duration of proxy graceful shutdown drain attempts.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600},
		},
	)

	// Backoff metrics
	activationRetriesTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_activation_retries_total",
			Help: "Total number of activation retries per model.",
		},
		[]string{"model"},
	)

	activationRetryWaitDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_activation_retry_wait_duration_seconds",
			Help:    "Time spent waiting between activation retries.",
			Buckets: []float64{1, 2, 5, 10, 15, 20, 30, 45, 60},
		},
		[]string{"model"},
	)

	// Activation lifecycle metrics
	activationDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_activation_duration_seconds",
			Help:    "Total time from activation trigger to model Ready.",
			Buckets: []float64{1, 5, 10, 30, 60, 120, 180, 300, 600, 900},
		},
		[]string{"model", "backend", "result"},
	)

	maxTokensClampedTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_max_tokens_clamped_total",
			Help: "Total inbound requests whose max_tokens was reduced to fit the model's context window.",
		},
		[]string{"model", "reason"},
	)

	// reasoningCompatTotal counts chat completions whose reasoning_effort or
	// thinking switch the proxy edited for the serving lane
	// (reasoning_compat.go), by the rule applied.
	reasoningCompatTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_reasoning_compat_total",
			Help: "Chat completions whose reasoning_effort was normalized, by serving lane and rule.",
		},
		[]string{"model", "rule"},
	)

	// contextOverflowTotal counts runtime context-length rejections on a Model
	// with a flexinfer.ai/context-overflow-to lane, by outcome: "rerouted" (the
	// request was replayed to the target) or "target_unavailable" (the target
	// was not Ready, so the client got the original 400).
	contextOverflowTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_context_overflow_total",
			Help: "Total over-length prompts on a Model with a context-overflow lane, by outcome.",
		},
		[]string{"model", "target", "outcome"},
	)

	// swapReplaysTotal counts idempotent requests held back after a drain or
	// gateway failure that coincided with a swap of their lane, by outcome:
	// "same_lane" or "reroute" (the replay was answered below 500 on the lane
	// or its unavailable-reroute-to equivalent), "failed" (the replay failed
	// too), "no_ready_lane" (nothing could serve within the bound; the
	// original failure was returned).
	swapReplaysTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_replays_total",
			Help: "Total idempotent requests replayed after a lane swap, by lane and outcome.",
		},
		[]string{"lane", "outcome"},
	)

	// inputWindowTotal counts embeddings and rerank requests the retrieval
	// input contract acted on, by outcome: "input_too_long" (the engine
	// refused an over-window input and the caller got a typed 400),
	// "truncated" (the engine refused, the inputs were cut on request and
	// the request was sent again), "truncate_unsupported" and
	// "batch_too_large" (refused before the lane saw them).
	inputWindowTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_input_window_total",
			Help: "Total embeddings and rerank requests the input-window contract acted on, by lane and outcome.",
		},
		[]string{"lane", "outcome"},
	)

	// unavailableRerouteTotal counts requests for a Model with a
	// flexinfer.ai/unavailable-reroute-to lane that arrived while the Model
	// could not serve, by reason (failed, parked, preempted) and outcome:
	// "rerouted" (served on the target) or "target_unavailable" (the target
	// was not Ready or its breaker was open, so the request took its normal
	// path).
	unavailableRerouteTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_unavailable_reroute_total",
			Help: "Total requests for an unavailable Model with an unavailable-reroute lane, by reason and outcome.",
		},
		[]string{"model", "target", "reason", "outcome"},
	)

	// Per-request token-shape histograms. Observed in logUpstreamUsage from the
	// upstream `usage` block, labeled by resolved model so the traffic mix can be
	// read per serving lane. This is the only place the proxy surfaces request
	// shape to Prometheus — the per-request usage *log* line is unreachable in
	// the aggregator (the proxy is pinned to a control-plane node whose pod logs
	// are not scraped), so these metrics are the durable, scrape-reliable path
	// for grounding workload-conditional decisions (e.g. blanket n-gram SD,
	// which is a win on short Q/A but a tax on long-form generation).
	//
	// COVERAGE: non-streaming JSON completions always carry a parseable usage
	// block. Streaming (SSE) completions are observed too, but only when the
	// client requested stream_options.include_usage (so the engine emits a
	// terminal usage chunk; usageSniffingBody captures it as it flows past).
	// Streaming requests without that opt-in are still unobserved — the
	// completionsTotal{stream} counter is the coverage denominator that
	// quantifies any remaining blind spot per lane.
	//
	// Buckets span the LLM token range (16 → 32768) so both short Q/A and
	// long-context lanes land in distinct buckets.
	llmTokenBuckets = []float64{16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768}

	requestPromptTokens = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_request_prompt_tokens",
			Help:    "Histogram of upstream-reported prompt_tokens per request, by resolved model. Non-streaming completions, plus streaming completions that include a terminal usage chunk.",
			Buckets: llmTokenBuckets,
		},
		[]string{"model"},
	)

	requestCompletionTokens = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_request_completion_tokens",
			Help:    "Histogram of upstream-reported completion_tokens per request, by resolved model. Non-streaming completions, plus streaming completions that include a terminal usage chunk.",
			Buckets: llmTokenBuckets,
		},
		[]string{"model"},
	)

	// completionsTotal counts successful completion responses by resolved model
	// and whether the client streamed. It is the **coverage denominator** for the
	// token-shape histograms above. Those observe all non-streaming completions
	// plus streaming completions that carry a terminal usage chunk
	// (stream_options.include_usage); the remaining blind spot is streaming
	// requests that omit it. The stream=true share here bounds that gap — a high
	// streaming share whose usage chunks are absent means the histogram-based
	// workload verdict (e.g. blanket n-gram SD) must be read with caution.
	// schemaConstrainedRequestsTotal counts forwarded requests that constrain
	// their output (response_format json_schema/json_object/structural_tag,
	// Responses text.format, vLLM structured_outputs, required or named
	// tool_choice), by resolved model, constraint kind and upstream status
	// class. The proxy passes those fields through untouched; this is the tag.
	// Against flexinfer_proxy_completions_total it gives a lane's
	// schema-constrained share; code="4xx" catches schemas the lane rejects.
	schemaConstrainedRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_schema_constrained_requests_total",
			Help: "Forwarded requests that constrain their output (response_format, text.format, structured_outputs, required/named tool_choice), by resolved model, constraint kind and upstream status class.",
		},
		[]string{"model", "constraint", "code"},
	)

	completionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_completions_total",
			Help: "Total successful completion responses by resolved model and stream flag. The stream=true share is the blind spot of the request_*_tokens histograms (non-streaming only).",
		},
		[]string{"model", "stream"},
	)

	// Prefix-cache (APC) effectiveness, in tokens, by resolved model.
	//
	//	rate(flexinfer_proxy_cached_prompt_tokens_total[5m])
	//	  / rate(flexinfer_proxy_prompt_tokens_total[5m])
	//
	// is the windowed share of prompt tokens served from the prefix cache —
	// the durable, app-visible answer to "is APC actually working on this
	// lane". It replaces eyeballing the per-request
	// X-Flexinfer-Prefix-Cache-Hit-Rate header, which carries the engine's
	// *lifetime* ratio and so cannot show a recent regression.
	//
	// Both counters advance only when the engine actually reported
	// prompt_tokens_details.cached_tokens. Keeping the denominator on the
	// same population as the numerator means engines that never report the
	// field (llama.cpp) stay absent rather than pinning the ratio to zero.
	//
	// Recorded on non-streaming completions AND on streaming completions
	// that carry a terminal usage chunk (stream_options.include_usage) —
	// streamed traffic is the majority shape for chat clients, and before
	// this it contributed nothing to prefix-cache observability.
	//
	// NOTE: vLLM reports cached_tokens in whole KV blocks. On hybrid
	// GDN/Mamba lanes the attention block is aligned up to the mamba page
	// size (qwen35-9b: 544 tokens), so prompts shorter than one block
	// always report zero cached tokens. A low ratio on a short-prompt lane
	// is expected, not a fault.
	observedPromptTokensTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_prompt_tokens_total",
			Help: "Total prompt tokens on completions where the engine reported prefix-cache detail. Denominator for flexinfer_proxy_cached_prompt_tokens_total.",
		},
		[]string{"model"},
	)

	cachedPromptTokensTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_cached_prompt_tokens_total",
			Help: "Total prompt tokens served from the engine's prefix cache (usage.prompt_tokens_details.cached_tokens), by resolved model. Divide by flexinfer_proxy_prompt_tokens_total for the APC hit share.",
		},
		[]string{"model"},
	)

	stalledLoadTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_stalled_load_total",
			Help: "Total times the proxy observed a Model's cold-start load as stalled (LoadingSubstage + no LoadingProgressAt advance within threshold).",
		},
		[]string{"model", "substage"},
	)

	admissionDecisionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_admission_decisions_total",
			Help: "Total admission decisions. reason=in_budget|over_budget; allow=true|false. Only present when context-bounded admission is enforced for the model.",
		},
		[]string{"model", "reason", "allow"},
	)

	activationFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_activation_failures_total",
			Help: "Total activation failures by model and reason.",
		},
		[]string{"model", "reason"},
	)

	// Label-group routing observability (F4-proxy-prefix-pinning). One counter
	// increment per pickReadyMemberRouted call. `strategy` is the configured
	// mode (round-robin|least-loaded|prefix-or-rr|session-or-rr|
	// prefix-session-or-rr). `outcome` is what actually happened on this call:
	// least_loaded, hashed_prefix, hashed_session, fallback_no_key (mode tried
	// but no key extractable), fallback_single (only one Ready candidate so no
	// choice to make), priority_pick (route-priority narrowed multiple Ready
	// members to a single preferred one), or default_rr (mode was round-robin
	// or empty). A label with a standby copy reports seat_free, seat_spill or
	// saturated instead (standby.go).
	labelGroupRouteDecisionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_label_group_route_decisions_total",
			Help: "Label-group routing decisions by label, configured strategy, and per-call outcome.",
		},
		[]string{"label", "strategy", "outcome"},
	)

	labelGroupRouteTargetHitsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_label_group_route_target_hits_total",
			Help: "Label-group route selections by label, configured strategy, and selected model.",
		},
		[]string{"label", "strategy", "model"},
	)

	// Least-loaded reservation ledger observability. A reservation is recorded
	// each time pickLeastLoaded steers a request to a member; it counts as load
	// until a real connection consumes it or its TTL
	// (PROXY_LEAST_LOADED_RESERVATION_TTL) elapses. A rising _total with a flat
	// active_connections rate marks a burst the ledger spread; a rising
	// _expired_total marks picks that never became served connections (dropped
	// callers, rejected queue slots, cold-start timeouts).
	leastLoadedReservationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_least_loaded_reservations_total",
			Help: "Total least-loaded pick reservations recorded per model (burst-spread placeholders ahead of the connection gauge).",
		},
		[]string{"model"},
	)

	leastLoadedReservationsExpiredTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_least_loaded_reservations_expired_total",
			Help: "Total least-loaded reservations that expired before a real connection consumed them, per model.",
		},
		[]string{"model"},
	)

	// Caller QoS classes (D3, qos.go). `class` is the resolved class
	// (interactive|background|batch), `lane` the Model the request resolved
	// to (the parent for a LoRA adapter). `outcome` is unenforced on lanes
	// that do not enforce classes.
	qosDecisionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_qos_decisions_total",
			Help: "QoS class decisions by resolved class, lane and outcome.",
		},
		[]string{"class", "lane", "outcome"},
	)

	// callerWorkloadLookupsTotal counts how each request's caller was named
	// (caller_workload.go): header (X-FlexInfer-Caller set), resolved (the
	// peer is a running pod), host_network, unknown, or disabled (no pod
	// index: permission missing, off switch, or not synced).
	callerWorkloadLookupsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_caller_workload_lookups_total",
			Help: "Caller naming by result: header, resolved, host_network, unknown or disabled.",
		},
		[]string{"result"},
	)

	// classRouteTotal counts background and batch requests for a lane with a
	// flexinfer.ai/background-to lane (class_route.go). outcome is rerouted
	// (served on the target), stayed (served on the source; reason says why
	// the target was skipped) or fallback (the target failed before the
	// first byte and the source served it; reason is the target's status).
	classRouteTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_class_route_total",
			Help: "Background/batch class routing by class, source lane, target lane, outcome and reason.",
		},
		[]string{"class", "source", "target", "outcome", "reason"},
	)

	// overflowRouteTotal counts requests that found a lane with a
	// flexinfer.ai/overflow-to annotation at its seats (overflow_route.go).
	// outcome is rerouted (served on the target), skipped (the target could
	// not take it; reason says why, one count per target tried) or fallback
	// (the target failed before the first byte and the source served it;
	// reason is the target's status). A request the source keeps for its
	// cached prompt (warm_prefix.go) is skipped once, with target none and
	// reason warm_prefix.
	// A request held for a free seat (overflow_wait.go) that did not go to a
	// target counts as held, with an empty target and reason source, timeout,
	// client_gone or queue_full (not held: the lane already held its maximum).
	overflowRouteTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_overflow_route_total",
			Help: "Overflow routing of a full lane by source lane, target lane, outcome and reason.",
		},
		[]string{"source", "target", "outcome", "reason"},
	)

	// Requests held for the first free seat of a lane with
	// flexinfer.ai/overflow-wait or its overflow targets (overflow_wait.go).
	// outcome is where the hold ended: source, target, timeout (forwarded to
	// the source) or client_gone.
	overflowWaitDepth = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "flexinfer_proxy_overflow_wait_depth",
			Help: "Requests the proxy holds for a free seat on a full lane or its overflow targets, by source lane.",
		},
		[]string{"source"},
	)

	overflowWaitDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_overflow_wait_duration_seconds",
			Help:    "Time the proxy held a request for a free seat, by source lane and outcome (source, target, timeout, client_gone).",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300},
		},
		[]string{"source", "outcome"},
	)

	// standbyWakeTotal counts what a saturated label group did about its
	// standby copies (standby.go). outcome is requested (demand stamped on
	// the standby), throttled (the standby already carries a fresh stamp),
	// failed (the stamp could not be written), none_wakeable (every standby
	// is Ready, Failed, unstaged or was refused by its card) or background
	// (a proxy-internal request, which never creates demand). standby is
	// empty for the last two. A full lane with flexinfer.ai/overflow-to
	// (overflow_route.go) wakes its parked targets the same way; label is
	// then the lane's name.
	standbyWakeTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "flexinfer_proxy_standby_wake_total",
			Help: "Standby wake decisions of a saturated label group or full lane by label, standby lane and outcome.",
		},
		[]string{"label", "standby", "outcome"},
	)

	// qosTTFT is time from the proxy receiving a streaming completion to the
	// first upstream body byte. vLLM writes nothing before the first token,
	// so this is TTFT as the caller sees it, queueing included.
	qosTTFT = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_qos_ttft_seconds",
			Help:    "Time to first upstream byte for streaming completions, by QoS class and lane.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300},
		},
		[]string{"class", "lane"},
	)

	qosRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "flexinfer_proxy_qos_request_duration_seconds",
			Help:    "End-to-end proxy request duration by QoS class and lane.",
			Buckets: []float64{0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600},
		},
		[]string{"class", "lane"},
	)
)

var metricsOnce sync.Once

// InitModelMetrics pre-initializes all per-model proxy metrics with zero values
// so Grafana displays "0" instead of "No data" for idle panels.
// Safe to call repeatedly for the same model.
func InitModelMetrics(model string) {
	laneBreakerOpen.WithLabelValues(model).Add(0)
	laneBreakerTrips.WithLabelValues(model)
	for _, status := range []string{"timeout", "upstream_error", "lane_unresponsive"} {
		requestsTotal.WithLabelValues(model, status)
	}
	// Counters: calling WithLabelValues creates the series at 0
	requestsTotal.WithLabelValues(model, "success")
	requestsTotal.WithLabelValues(model, "error")
	scaleUpsTotal.WithLabelValues(model)
	queuedRequestsTotal.WithLabelValues(model)
	queueRejectedTotal.WithLabelValues(model)
	activationRetriesTotal.WithLabelValues(model)

	// Gauges: explicitly set to 0
	activeConnections.WithLabelValues(model).Add(0)
	queueDepth.WithLabelValues(model).Add(0)
	endpointCount.WithLabelValues(model).Add(0)
}

// RegisterMetrics registers all proxy Prometheus metrics. Safe to call multiple times.
func RegisterMetrics() {
	metricsOnce.Do(func() {
		prometheus.MustRegister(laneBreakerOpen, laneBreakerTrips)
		prometheus.MustRegister(requestsTotal)
		prometheus.MustRegister(scaleUpsTotal)
		prometheus.MustRegister(upstreamRetriesTotal)
		prometheus.MustRegister(requestDuration)
		prometheus.MustRegister(queuedRequestsTotal)
		prometheus.MustRegister(queueRejectedTotal)
		prometheus.MustRegister(queueWaitDuration)
		prometheus.MustRegister(activeConnections)
		prometheus.MustRegister(queueDepth)
		prometheus.MustRegister(endpointChangesTotal)
		prometheus.MustRegister(endpointCount)
		prometheus.MustRegister(endpointRefreshDuration)
		prometheus.MustRegister(routingDecisionsTotal)
		prometheus.MustRegister(routingTargetHitsTotal)
		prometheus.MustRegister(routingKeyCardinality)
		prometheus.MustRegister(routingKeyCardinalityOverflowTotal)
		prometheus.MustRegister(activationRetriesTotal)
		prometheus.MustRegister(activationRetryWaitDuration)
		prometheus.MustRegister(activationDurationSeconds)
		prometheus.MustRegister(activationFailuresTotal)
		prometheus.MustRegister(rateLimitedTotal)
		prometheus.MustRegister(proxyShutdownsTotal)
		prometheus.MustRegister(proxyShutdownDuration)
		prometheus.MustRegister(maxTokensClampedTotal)
		prometheus.MustRegister(reasoningCompatTotal)
		prometheus.MustRegister(contextOverflowTotal)
		prometheus.MustRegister(swapReplaysTotal)
		prometheus.MustRegister(inputWindowTotal)
		prometheus.MustRegister(unavailableRerouteTotal)
		prometheus.MustRegister(requestPromptTokens)
		prometheus.MustRegister(requestCompletionTokens)
		prometheus.MustRegister(completionsTotal)
		prometheus.MustRegister(finishReasonsTotal)
		prometheus.MustRegister(schemaConstrainedRequestsTotal)
		prometheus.MustRegister(observedPromptTokensTotal)
		prometheus.MustRegister(cachedPromptTokensTotal)
		prometheus.MustRegister(stalledLoadTotal)
		prometheus.MustRegister(admissionDecisionsTotal)
		prometheus.MustRegister(labelGroupRouteDecisionsTotal)
		prometheus.MustRegister(labelGroupRouteTargetHitsTotal)
		prometheus.MustRegister(leastLoadedReservationsTotal)
		prometheus.MustRegister(leastLoadedReservationsExpiredTotal)
		prometheus.MustRegister(qosDecisionsTotal, qosTTFT, qosRequestDuration)
		prometheus.MustRegister(callerWorkloadLookupsTotal, classRouteTotal)
		prometheus.MustRegister(standbyWakeTotal, overflowRouteTotal)
		prometheus.MustRegister(overflowWaitDepth, overflowWaitDuration)
		prometheus.MustRegister(laneArrivalsTotal, laneSaturationCollector{source: scrapedLaneSaturation.Load})
	})
}
