// Package constants defines shared annotation and label keys used across the
// flexinfer control plane (controller, scheduler, proxy, agent).
package constants

// Pod annotations used on model inference pods.
const (
	AnnotationModel          = "flexinfer.ai/model"
	AnnotationBackend        = "flexinfer.ai/backend"
	AnnotationVRAMEstimateMB = "flexinfer.ai/gpu.vram-estimate-mb"
)

// Model routing-policy annotations consumed by the proxy.
const (
	// AnnotationServePaths optionally restricts which inference path prefixes a
	// Model serves (comma-separated, e.g. "/v1/audio/transcriptions" for an
	// ASR-only model). The proxy rejects requests to any other path at the edge
	// without serving, cold-starting, or touching demand. Absent/empty means the
	// model serves all paths (default).
	AnnotationServePaths = "flexinfer.ai/serve-paths"

	// AnnotationDiarizationModel, on an ASR Model, names the diarization lane
	// (a pyannote Model) a diarize=true transcription on it runs after the
	// transcription, inside a job (D5-a). The proxy accepts diarize=true only
	// while that lane's GPUProfile certifies it (condition BackendCertificate).
	AnnotationDiarizationModel = "flexinfer.ai/diarization-model"

	// AnnotationServingPriorityClass, when set on a Model, is written to the
	// serving Deployment pod's PriorityClassName. Use it to protect a warm
	// retrieval/serving lane from GPU preemption by lower-priority ModelCache
	// transform/quant Jobs that share the same single-GPU node -- e.g. the
	// radeonvii embed/rerank plane set to "flexinfer-serving-critical" (150000),
	// above flexinfer-modelcache-transform (100000). The named PriorityClass MUST
	// already exist in the cluster or the pod fails admission. Since 2026-09-14
	// the controller applies a fleet default (chart
	// controller.runtime.servingDefaults.priorityClass, normally
	// flexinfer-serving-critical) when the annotation is ABSENT; an explicit
	// empty value opts a Model out (no PriorityClass).
	AnnotationServingPriorityClass = "flexinfer.ai/serving-priority-class"

	// AnnotationRoutePriority ranks the members of a shared service-label group
	// for routing preference. The proxy routes only within the highest-priority
	// tier of Ready members; lower tiers serve only while no higher-tier member
	// is Ready. That expresses "fast primary + availability fallback" — e.g. the
	// orpheus-tts group prefers the gfx1100 speed tier and degrades to the warm
	// gfx906 twin when a gaming lease evicts it. Parsed as an integer; higher
	// wins (same direction as spec.gpu.priority, which governs GPU election, a
	// separate mechanism). Absent, empty, or unparsable means 0, the default
	// tier — annotation-less groups keep exact legacy behavior. Within a tier
	// the configured label-group routing mode (round-robin, least-loaded, or
	// hash pinning) applies unchanged.
	AnnotationRoutePriority = "flexinfer.ai/route-priority"

	// AnnotationFailoverFor names a Model this shared-GPU member stands in for.
	// While that Model is down (Failed, or pinned to a node whose GPU health
	// label reads degraded), the member's own group election ranks it at the
	// higher of the two gpu.priority values and counts the down Model's demand
	// as its own, so a warm copy of an always-on lane on another card can
	// preempt a lower-priority tenant there. The member must run once elected
	// (serverless.minReplicas >= 1, or not serverless). Absent, empty,
	// self-referencing, on a scale-to-zero member, or naming a Model that is
	// up: no effect.
	AnnotationFailoverFor = "flexinfer.ai/failover-for"

	// AnnotationUnavailableRerouteTo names an equivalent lane, usually the
	// same weights on another card. The proxy serves a request for the
	// annotated Model there while the Model cannot serve and waiting would
	// not help (Failed, or parked behind a hold its demand cannot lift, a
	// gaming session included) and the equivalent is Ready. See
	// internal/proxy/unavailable_reroute.go.
	AnnotationUnavailableRerouteTo = "flexinfer.ai/unavailable-reroute-to"

	// AnnotationReasoningEffortCompat opts a lane that serves with thinking off
	// into the proxy's reasoning_effort normalization for chat completions: an
	// effort turns thinking on for that request, and one that means "no
	// reasoning" or contradicts enable_thinking=false is dropped, instead of
	// reaching a chat template that raises on the pair. The value is "true", or
	// a comma-separated list of the efforts the lane's template takes (from
	// minimal, low, medium, high, xhigh, max); with a list, any other effort is
	// replaced by the nearest listed one. Absent, empty or anything else: the
	// body is forwarded untouched.
	AnnotationReasoningEffortCompat = "flexinfer.ai/reasoning-effort-compat"

	// AnnotationOverflowWait, on a lane with flexinfer.ai/overflow-to, has the
	// proxy hold a request that finds the lane and its overflow targets full,
	// and serve it on whichever has a free seat first. The value is the longest
	// hold as a Go duration ("60s"); the request is then forwarded to the lane.
	// Absent, empty, zero, negative or unparsable: no hold, the request is
	// forwarded to the lane at once.
	AnnotationOverflowWait = "flexinfer.ai/overflow-wait"

	// AnnotationOverflowWarmStay keeps continuing chat conversations on a lane
	// that flexinfer.ai/overflow-to would otherwise move while it is full. The
	// value is a positive number of bytes: a chat completion stays when the
	// proxy recently sent the lane at least that much of its messages array as
	// an earlier request. Absent, empty, "0" or unparseable: every request
	// overflows as without it.
	AnnotationOverflowWarmStay = "flexinfer.ai/overflow-warm-stay"
)

// Node annotations written by the flexinfer-agent for scheduler scoring.
const (
	NodeAnnotationGPUUtil           = "flexinfer.ai/gpu.util"
	NodeAnnotationCost              = "flexinfer.ai/cost"
	NodeAnnotationKVCacheUsage      = "flexinfer.ai/kv-cache-usage"
	NodeAnnotationGPUFreeMemory     = "flexinfer.ai/gpu-free-memory"
	NodeAnnotationSpotTerminating   = "flexinfer.ai/spot-terminating"
	NodeAnnotationSpotTerminatingAt = "flexinfer.ai/spot-terminating-at"

	// NodeAnnotationGPUHealthReason explains a NodeLabelGPUHealth=degraded
	// verdict, one entry per affected card ("card0: pcie-link-down
	// (current_link_speed=Unknown)"); empty while the node is healthy.
	NodeAnnotationGPUHealthReason = "flexinfer.ai/gpu.health-reason"
	// NodeAnnotationGPUHealthSince is the RFC3339 time of the last
	// NodeLabelGPUHealth transition.
	NodeAnnotationGPUHealthSince = "flexinfer.ai/gpu.health-since"
)

// Service annotations for model routing.
const (
	ServiceAnnotationActiveLabels  = "ai.flexinfer/active-services"
	ServiceAnnotationServiceLabels = "flexinfer.ai/service-labels"
)

// LiteLLM service/deployment annotations for proxy discovery.
const (
	LiteLLMAnnotationServedModel  = "litellm.flexinfer.ai/served-model"
	LiteLLMAnnotationAliases      = "litellm.flexinfer.ai/aliases"
	LiteLLMAnnotationCopilotModel = "litellm.flexinfer.ai/copilot-model"
	LiteLLMAnnotationCapabilities = "litellm.flexinfer.ai/capabilities"
)

// GPU lease (training-vs-serving scheduling) labels and data keys.
//
// A GPU lease is a transient, scheduler-honored hold placed on a shared-GPU
// group by a training/quant workload so it can obtain the card without grabbing
// amd.com/gpu and contending with the serving leader. While an unexpired lease
// exists for a group, chooseSharedGroupLeaders parks every serving member (no
// leader) and keeps them parked until the lease is released or expires.
//
// Slice-1 carrier: a labeled ConfigMap named "gpu-lease-<group>". Slice 2 may
// promote this to a first-class GPULease CRD without changing the election
// contract (it only needs groupHasActiveLease).
const (
	// LabelGPULeaseGroup marks a ConfigMap as a GPU lease and records the
	// shared-GPU group it holds. Used to list active leases.
	LabelGPULeaseGroup = "ai.flexinfer/gpu-lease"

	// GPULeaseDataGroup is the shared-GPU group the lease holds.
	GPULeaseDataGroup = "group"
	// GPULeaseDataNode is the node whose card the lease holds (informational).
	GPULeaseDataNode = "node"
	// GPULeaseDataOwner is the owning workload (e.g. ModelCache name) for
	// observability and PreemptedBy attribution.
	GPULeaseDataOwner = "owner"
	// GPULeaseDataAcquiredAt is the RFC3339 acquisition timestamp.
	GPULeaseDataAcquiredAt = "acquiredAt"
	// GPULeaseDataExpiresAt is the RFC3339 TTL deadline. The election ignores a
	// lease once now >= expiresAt, so a dead acquirer cannot strand serving
	// forever (crash-safety backstop).
	GPULeaseDataExpiresAt = "expiresAt"
)

// GPULeaseConfigMapName returns the canonical lease ConfigMap name for a group.
func GPULeaseConfigMapName(group string) string {
	return "gpu-lease-" + group
}

// Job annotations for cache operations.
const (
	JobAnnotationSource      = "flexinfer.ai/source"
	JobAnnotationCacheKind   = "flexinfer.ai/cache-kind"
	JobAnnotationCachePVC    = "flexinfer.ai/cache-pvc"
	JobAnnotationCacheDest   = "flexinfer.ai/cache-dest"
	JobAnnotationCachePath   = "flexinfer.ai/cache-path"
	JobAnnotationCacheSrcPVC = "flexinfer.ai/cache-src-pvc"
)
