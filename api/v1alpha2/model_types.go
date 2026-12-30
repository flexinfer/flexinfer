/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha2

import (
	"encoding/json"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ModelFinalizer is the finalizer used for Model cleanup
const ModelFinalizer = "flexinfer.ai/model-cleanup"

// Model phases
type ModelPhase string

const (
	// ModelPhaseIdle - model is not loaded (scaled to zero)
	ModelPhaseIdle ModelPhase = "Idle"
	// ModelPhasePending - model is being scheduled/loaded
	ModelPhasePending ModelPhase = "Pending"
	// ModelPhaseLoading - model container is starting
	ModelPhaseLoading ModelPhase = "Loading"
	// ModelPhaseReady - model is ready to serve requests
	ModelPhaseReady ModelPhase = "Ready"
	// ModelPhasePreempted - model was evicted by higher priority model
	ModelPhasePreempted ModelPhase = "Preempted"
	// ModelPhaseFailed - model failed to load
	ModelPhaseFailed ModelPhase = "Failed"
)

// LoadingSubstage refines the Loading phase with progress detail so operators
// can distinguish a transient slow-load from a wedged-load without tailing pod
// logs. It also carries the explicit Preempted state while Phase ==
// ModelPhasePreempted so clients can show one status column for startup and
// shared-GPU eviction.
type LoadingSubstage string

const (
	// LoadingSubstageImagePulling - kubelet is pulling the runtime container image.
	LoadingSubstageImagePulling LoadingSubstage = "ImagePulling"
	// LoadingSubstageInitializing - container is up and the runtime process is starting.
	LoadingSubstageInitializing LoadingSubstage = "Initializing"
	// LoadingSubstageLoadingWeights - the backend is reading model weights from storage.
	LoadingSubstageLoadingWeights LoadingSubstage = "LoadingWeights"
	// LoadingSubstageCompiling - backend is running torch.compile / kernel warmup.
	LoadingSubstageCompiling LoadingSubstage = "Compiling"
	// LoadingSubstageHealthCheckPending - weights loaded, awaiting readiness probe success.
	LoadingSubstageHealthCheckPending LoadingSubstage = "HealthCheckPending"
	// LoadingSubstagePreempted - loading/serving was interrupted by a higher-priority peer.
	LoadingSubstagePreempted LoadingSubstage = "Preempted"
)

// Condition types for Model status
const (
	// ConditionModelCached indicates the model is cached on disk
	ConditionModelCached = "Cached"
	// ConditionKVPoolShort indicates a profiled pool below the lane envelope.
	ConditionKVPoolShort = "KVPoolShort"
	// ConditionModelLoaded indicates the model is loaded in memory
	ConditionModelLoaded = "Loaded"
	// ConditionModelReady indicates the model is ready to serve
	ConditionModelReady = "Ready"
	// ConditionModelSchedulable indicates whether the model can be scheduled
	ConditionModelSchedulable = "Schedulable"
	// ConditionConfigValid indicates whether the model's config is conflict-free
	ConditionConfigValid = "ConfigValid"
	// ConditionPromotionGate indicates whether a gated quantized artifact may be promoted to a warm primary.
	ConditionPromotionGate = "PromotionGate"
	// ConditionStructuredOutput reports whether a Model that sets
	// spec.capabilities.structuredOutput got its certified structured-output
	// flag rendered (True) or why not (False). Absent when not requested.
	ConditionStructuredOutput = "StructuredOutput"
	// ConditionBackendCertificate reports, for a backend the controller serves
	// only behind a GPUProfile certificate (pyannote), whether the selected
	// image is certified (True) or why not (False). Absent for other backends.
	ConditionBackendCertificate = "BackendCertificate"
)

// Condition reasons for Model status
const (
	ReasonKVPoolShort   = "KVPoolShort"
	ReasonKVPoolOK      = "KVPoolOK"
	ReasonKVPoolRecheck = "KVPoolRecheck"
	// ReasonNoMatchingNodes - no nodes match the model's GPU/selector requirements
	ReasonNoMatchingNodes = "NoMatchingNodes"
	// ReasonGPUDegraded - the only nodes matching the selector carry the node
	// agent's flexinfer.ai/gpu.health=degraded label (PCIe link down, SMU
	// unresponsive, hung vendor tools). The Deployment is parked until the
	// agent clears the label; the proxy fast-fails requests meanwhile.
	ReasonGPUDegraded = "GPUDegraded"
	// ReasonAmbiguousGPUVendor - multiple GPU vendors found, must specify gpu.vendor
	ReasonAmbiguousGPUVendor = "AmbiguousGPUVendor"
	// ReasonBackendUnsupported - backend does not support the detected GPU vendor
	ReasonBackendUnsupported = "BackendUnsupported"
	// ReasonVRAMInsufficient - model VRAM estimate exceeds GPU capacity
	ReasonVRAMInsufficient = "VRAMInsufficient"
	// ReasonHWQueuesInsufficient - model hardware compute-queue estimate
	// exceeds the GPUProfile queue budget (maxHWQueues - reservedHWQueues)
	ReasonHWQueuesInsufficient = "HWQueuesInsufficient"
	// ReasonSchedulable - model can be scheduled
	ReasonSchedulable = "Schedulable"
	// ReasonCacheNotReady - waiting for cache to be ready
	ReasonCacheNotReady = "CacheNotReady"
	// ReasonWaitingForActivation - model is idle, waiting for traffic
	ReasonWaitingForActivation = "WaitingForActivation"
	// ReasonStartingBackend - backend container is starting
	ReasonStartingBackend = "StartingBackend"
	// ReasonBackendReady - backend is ready to serve requests
	ReasonBackendReady = "BackendReady"
	// ReasonPreempted - model was preempted by higher priority model
	ReasonPreempted = "Preempted"
	// ReasonGPULeaseHeld - serving is parked because a training/quant GPU lease
	// holds the shared card. Distinct from ReasonPreempted so dashboards, the
	// proxy, and operators can tell an intentional, transient training park from
	// a serving-vs-serving preemption or an outage.
	ReasonGPULeaseHeld = "GPULeaseHeld"
	// ReasonGamingLeaseHeld - serving is parked because a GamingSession holds
	// the model's node. Like ReasonGPULeaseHeld this is an intentional,
	// transient park (the session carries a mandatory deadline), not an outage.
	ReasonGamingLeaseHeld = "GamingLeaseHeld"
	// ReasonParkedBehindPrimary - this shared-GPU member is statically
	// un-promotable: a warm-pinned/warm-primary leader of strictly higher
	// priority holds the single slot and never idles out, so the demand-swap
	// (which requires this member's priority >= the leader's) can never promote
	// it. Distinct from ReasonPreempted because the park is permanent under the
	// current config, not transient contention — the proxy uses it to fast-fail
	// instead of spinning a cold-start the election will immediately kill.
	ReasonParkedBehindPrimary = "ParkedBehindPrimary"
	// ReasonAliasConflict - litellm alias or copilotAlias conflicts with another model
	ReasonAliasConflict = "AliasConflict"
	// ReasonConfigValid - model config has no conflicts
	ReasonConfigValid = "ConfigValid"
	// ReasonConfigInvalid - a spec.config value cannot be rendered (for example
	// a malformed or reserved spec.config.env entry)
	ReasonConfigInvalid = "ConfigInvalid"
	// ReasonPromotionGateNotRequired - no promotion gate is configured
	ReasonPromotionGateNotRequired = "PromotionGateNotRequired"
	// ReasonPromotionGateCanary - the gated artifact is canary/scale-to-zero only
	ReasonPromotionGateCanary = "PromotionGateCanary"
	// ReasonPromotionGateValidated - validation evidence permits primary promotion
	ReasonPromotionGateValidated = "PromotionGateValidated"
	// ReasonPromotionGateBlocked - validation evidence is missing for primary promotion
	ReasonPromotionGateBlocked = "PromotionGateBlocked"
	// ReasonStructuredOutputCertified - the GPUProfile certificate matches the
	// selected image and --structured-outputs-config is rendered
	ReasonStructuredOutputCertified = "StructuredOutputCertified"
	// ReasonStructuredOutputNotCertified - the certificate is missing, partial,
	// not digest-pinned, or bound to another image; nothing is rendered
	ReasonStructuredOutputNotCertified = "StructuredOutputNotCertified"
	// ReasonStructuredOutputUnsupported - the backend or serving path cannot
	// carry the certified flag (not vllm, or a runtime-pod load)
	ReasonStructuredOutputUnsupported = "StructuredOutputUnsupported"
	// ReasonBackendCertified - the GPUProfile carries a complete certificate
	// for the backend, bound to the image this Model selects
	ReasonBackendCertified = "BackendCertified"
	// ReasonBackendNotCertified - the certificate is missing, partial, not
	// digest-pinned or bound to another image, so the controller refuses the
	// Model (Phase Failed, Schedulable False with this reason)
	ReasonBackendNotCertified = "BackendNotCertified"
)

// KVCachePressurePolicy defines how to react to KV-cache pressure.
type KVCachePressurePolicy string

const (
	// KVCachePressurePolicyObserve only monitors and emits events.
	KVCachePressurePolicyObserve KVCachePressurePolicy = "Observe"
	// KVCachePressurePolicyReconfigure patches backend args (e.g., increase swap-space).
	KVCachePressurePolicyReconfigure KVCachePressurePolicy = "Reconfigure"
	// KVCachePressurePolicyEvict scales down the lowest-priority replica under pressure.
	KVCachePressurePolicyEvict KVCachePressurePolicy = "Evict"
)

// KVCacheReconfigureStrategy defines which backend knobs to reduce under pressure.
type KVCacheReconfigureStrategy string

const (
	// KVCacheReconfigureStrategyReduceSeqs reduces vLLM maxNumSeqs.
	KVCacheReconfigureStrategyReduceSeqs KVCacheReconfigureStrategy = "ReduceSeqs"
	// KVCacheReconfigureStrategyReduceMaxLen reduces vLLM maxModelLen.
	KVCacheReconfigureStrategyReduceMaxLen KVCacheReconfigureStrategy = "ReduceMaxLen"
	// KVCacheReconfigureStrategyBoth reduces both maxNumSeqs and maxModelLen.
	KVCacheReconfigureStrategyBoth KVCacheReconfigureStrategy = "Both"
)

// KVCacheSpec configures KV-cache management policies for a model.
// FlexInfer observes cache pressure from agent metrics and reacts according to the policy.
// +kubebuilder:object:generate=true
type KVCacheSpec struct {
	// PressurePolicy defines how to react when KV-cache usage exceeds watermarks.
	// +kubebuilder:validation:Enum=Observe;Reconfigure;Evict
	// +kubebuilder:default=Observe
	// +optional
	PressurePolicy KVCachePressurePolicy `json:"pressurePolicy,omitempty"`

	// HighWatermark is the KV-cache utilization ratio that triggers the pressure policy.
	// +optional
	HighWatermark *resource.Quantity `json:"highWatermark,omitempty"`

	// LowWatermark is the target KV-cache utilization ratio after pressure mitigation.
	// +optional
	LowWatermark *resource.Quantity `json:"lowWatermark,omitempty"`

	// MaxBlockSize overrides the vLLM --block-size argument for KV-cache block allocation.
	// +optional
	MaxBlockSize *int `json:"maxBlockSize,omitempty"`

	// SwapSpace configures the vLLM --swap-space argument (GiB) for CPU-offloaded KV-cache.
	// +optional
	SwapSpace *resource.Quantity `json:"swapSpace,omitempty"`

	// ReconfigureStrategy defines which vLLM config knobs the Reconfigure
	// pressure policy reduces. Defaults to reducing maxNumSeqs.
	// +kubebuilder:validation:Enum=ReduceSeqs;ReduceMaxLen;Both
	// +kubebuilder:default=ReduceSeqs
	// +optional
	ReconfigureStrategy KVCacheReconfigureStrategy `json:"reconfigureStrategy,omitempty"`

	// ReconfigureCooldown is how long after a reconfigure action before
	// the controller considers restoring the original config.
	// Prevents thrashing between reduced and original settings.
	// Default: 5m.
	// +optional
	ReconfigureCooldown *metav1.Duration `json:"reconfigureCooldown,omitempty"`
}

// KVCacheStatus reports observed KV-cache metrics.
// +kubebuilder:object:generate=true
type KVCacheStatus struct {
	// Utilization is the current KV-cache usage ratio (0.0 to 1.0).
	// +optional
	Utilization string `json:"utilization,omitempty"`

	// Pressure indicates whether the model is under KV-cache pressure.
	// +optional
	Pressure bool `json:"pressure,omitempty"`

	// LastPressureTime is when cache pressure was last detected.
	// +optional
	LastPressureTime *metav1.Time `json:"lastPressureTime,omitempty"`

	// LastAction describes the most recent action taken in response to pressure.
	// +optional
	LastAction string `json:"lastAction,omitempty"`

	// Reconfigured indicates whether the controller has applied config overrides
	// to reduce KV-cache pressure.
	// +optional
	Reconfigured bool `json:"reconfigured,omitempty"`

	// ReconfiguredAt is when the reconfigure action was applied.
	// +optional
	ReconfiguredAt *metav1.Time `json:"reconfiguredAt,omitempty"`

	// OriginalConfig captures the original backend config fields that were
	// overridden by the active reconfigure action.
	// +optional
	OriginalConfig *apiextensionsv1.JSON `json:"originalConfig,omitempty"`

	// OriginalMaxNumSeqs is the original maxNumSeqs value before reconfigure,
	// used to restore the config when pressure subsides.
	// +optional
	OriginalMaxNumSeqs *int32 `json:"originalMaxNumSeqs,omitempty"`

	// ReconfiguredMaxNumSeqs is the reduced maxNumSeqs value applied by reconfigure.
	// +optional
	ReconfiguredMaxNumSeqs *int32 `json:"reconfiguredMaxNumSeqs,omitempty"`

	// OriginalMaxModelLen is the original maxModelLen value before reconfigure,
	// used to restore the config when pressure subsides.
	// +optional
	OriginalMaxModelLen *int32 `json:"originalMaxModelLen,omitempty"`

	// ReconfiguredMaxModelLen is the reduced maxModelLen value applied by reconfigure.
	// +optional
	ReconfiguredMaxModelLen *int32 `json:"reconfiguredMaxModelLen,omitempty"`

	// Evicted indicates the controller has scaled down replicas due to KV-cache pressure.
	// +optional
	Evicted bool `json:"evicted,omitempty"`

	// EvictedAt is when the eviction was triggered.
	// +optional
	EvictedAt *metav1.Time `json:"evictedAt,omitempty"`
}

// ModelCapabilities declares model capabilities for downstream consumers.
// Unset fields are auto-inferred from backend type and config.
// +kubebuilder:object:generate=true
type ModelCapabilities struct {
	// ToolCalling enables OpenAI-compatible function/tool calling.
	// Auto: true for vllm, ollama; true for llamacpp when jinja=true.
	// +optional
	ToolCalling *bool `json:"toolCalling,omitempty"`

	// Vision enables multimodal image input.
	// Auto: true for llamacpp when mmproj is configured.
	// +optional
	Vision *bool `json:"vision,omitempty"`

	// ImageGeneration marks this as an image generation model.
	// Auto: true for diffusers, comfyui, vllm-omni.
	// +optional
	ImageGeneration *bool `json:"imageGeneration,omitempty"`

	// StructuredOutput opts a vllm lane into a certified structured-output
	// envelope: the controller renders --structured-outputs-config with
	// backend auto only when the selected GPUProfile carries a complete
	// vllm/structured-outputs backend-capability certificate bound to the
	// exact digest-pinned image this Model launches, and only on a dedicated
	// Deployment (spec.config.dedicatedDeployment: true). Otherwise nothing is
	// rendered and the StructuredOutput condition says why. Never auto-set.
	// +optional
	StructuredOutput *bool `json:"structuredOutput,omitempty"`
}

// ModelSpec defines the desired state of Model
// This is the simplified v1alpha2 spec optimized for homelab users.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="!self.source.startsWith('pvc://') || !has(self.cache) || !has(self.cache.strategy) || size(self.cache.strategy) == 0 || self.cache.strategy == 'SharedPVC' || self.cache.strategy == 'Local' || self.cache.strategy == 'None'",message="spec.cache.strategy must be SharedPVC, Local, or None when spec.source is pvc://... (SharedPVC copies to a cache PVC; Local stages onto node-local storage for unified runtimes; None mounts the source directly)"
// +kubebuilder:validation:XValidation:rule="!has(self.resources) || !has(self.resources.limits) || (!('nvidia.com/gpu' in self.resources.limits) && !('amd.com/gpu' in self.resources.limits) && !('gpu.intel.com/i915' in self.resources.limits))",message="Do not set GPU limits in spec.resources.limits; use spec.gpu.vendor/spec.gpu.count instead"
// +kubebuilder:validation:XValidation:rule="!has(self.resources) || !has(self.resources.requests) || (!('nvidia.com/gpu' in self.resources.requests) && !('amd.com/gpu' in self.resources.requests) && !('gpu.intel.com/i915' in self.resources.requests))",message="Do not set GPU requests in spec.resources.requests; use spec.gpu.vendor/spec.gpu.count instead"
// +kubebuilder:validation:XValidation:rule="!has(self.gpu) || self.gpu.vendor == 'auto' || !has(self.nodeSelector) || !('node.flexstack.io/gpu-vendor' in self.nodeSelector) || self.nodeSelector['node.flexstack.io/gpu-vendor'] == self.gpu.vendor",message="spec.nodeSelector['node.flexstack.io/gpu-vendor'] must match spec.gpu.vendor"
type ModelSpec struct {
	// Backend is the inference backend to use.
	// Supported: ollama, vllm, mlc-llm, llamacpp, diffusers, comfyui, vllm-omni
	// +kubebuilder:validation:Required
	Backend string `json:"backend"`

	// Image overrides the container image for this model's backend.
	// When set, takes precedence over GPUProfile and backend-default images.
	// +optional
	Image string `json:"image,omitempty"`

	// ImageDigest pins the resolved backend image to an immutable content
	// digest for reproducible deployments. When set, the digest is applied to
	// whatever image is otherwise resolved (per-model Image override, GPUProfile
	// image, or backend default): any existing tag/digest is stripped and
	// replaced with "@sha256:<digest>". Keeping the human-readable tag in Image
	// while pinning reproducibility here is the recommended pattern.
	// Accepts a bare 64-char hex digest or the "sha256:<hex>" form.
	// +kubebuilder:validation:Pattern=`^(sha256:)?[a-f0-9]{64}$`
	// +optional
	ImageDigest string `json:"imageDigest,omitempty"`

	// Source is the model source URI.
	// Formats:
	//   - HF://org/model        - HuggingFace model
	//   - ollama://model:tag   - Ollama model
	//   - file:///path/to/model - Local file path
	//   - pvc://name/path      - PVC-backed model
	// +kubebuilder:validation:Required
	Source string `json:"source"`

	// GPU configures GPU allocation and sharing.
	// +optional
	GPU *GPUSpec `json:"gpu,omitempty"`

	// Serverless configures scale-to-zero behavior.
	// Enabled by default for homelab use.
	// +optional
	Serverless *ServerlessSpec `json:"serverless,omitempty"`

	// Cache configures model caching behavior.
	// If not specified, cache strategy is inferred from gpu.shared.
	// +optional
	Cache *CacheSpec `json:"cache,omitempty"`

	// Config contains backend-specific configuration as JSON.
	// These are passed to the backend plugin for container configuration.
	// See backend documentation for available options.
	// Example: {"mode": "server", "maxNumSequence": 4}
	// +optional
	Config *apiextensionsv1.JSON `json:"config,omitempty"`

	// Resources defines compute resources for the model container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// NodeSelector for scheduling the model to specific nodes.
	// If not specified, auto-detects GPU nodes.
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Tolerations are appended to the pod's tolerations.
	// The controller always adds a GPU-node toleration (dedicated=gpu:NoSchedule);
	// any tolerations specified here are merged with that default.
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// LiteLLM configures proxy integration for unified API access.
	// +optional
	LiteLLM *LiteLLMSpec `json:"litellm,omitempty"`

	// ServiceLabels are semantic labels describing model capabilities.
	// Used for dynamic routing (e.g., ["textgen", "code", "fast"]).
	// +optional
	// +kubebuilder:validation:MaxItems=10
	ServiceLabels []string `json:"serviceLabels,omitempty"`

	// KVCache configures KV-cache pressure management.
	// Only effective with backends that support KV-cache tuning (vLLM).
	// +optional
	KVCache *KVCacheSpec `json:"kvCache,omitempty"`

	// Capabilities declares model capabilities for downstream consumers.
	// Unset fields are auto-inferred from backend type and config.
	// +optional
	Capabilities *ModelCapabilities `json:"capabilities,omitempty"`

	// Quantize configures post-download quantization of model weights.
	// When set, the controller downloads the source model, quantizes it,
	// and serves the quantized output.
	// +optional
	Quantize *QuantizationSpec `json:"quantize,omitempty"`
}

// GPUVendor selects which vendor GPU resource to request.
type GPUVendor string

const (
	GPUVendorAuto   GPUVendor = "auto"
	GPUVendorNVIDIA GPUVendor = "nvidia"
	GPUVendorAMD    GPUVendor = "amd"
	GPUVendorCPU    GPUVendor = "cpu"
)

// GPUSpec configures GPU allocation and sharing.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="self.vendor != 'cpu' || !has(self.count)",message="gpu.count must be omitted when gpu.vendor is cpu"
// +kubebuilder:validation:XValidation:rule="self.vendor != 'cpu' || !has(self.vramEstimateMB)",message="gpu.vramEstimateMB must be omitted when gpu.vendor is cpu"
// +kubebuilder:validation:XValidation:rule="self.vendor != 'cpu' || !has(self.hwQueueEstimate)",message="gpu.hwQueueEstimate must be omitted when gpu.vendor is cpu"
// +kubebuilder:validation:XValidation:rule="self.vendor != 'cpu' || !has(self.shared) || size(self.shared) == 0",message="gpu.shared must be empty when gpu.vendor is cpu"
type GPUSpec struct {
	// Vendor selects the GPU vendor to target.
	// Use "auto" (or omit) to auto-detect based on available nodes.
	// Use "cpu" for CPU-only inference (no GPU resource requests).
	// +kubebuilder:validation:Enum=auto;nvidia;amd;cpu
	// +kubebuilder:default=auto
	// +optional
	Vendor GPUVendor `json:"vendor,omitempty"`

	// Shared groups models together for time-sharing a GPU.
	// Models with the same shared value compete for the same GPU,
	// with higher priority models preempting lower priority ones.
	// If not set, model gets exclusive GPU access.
	// +optional
	Shared string `json:"shared,omitempty"`

	// Priority within a shared group. Higher = more important.
	// Models with higher priority preempt lower priority ones.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1000
	// +kubebuilder:default=100
	// +optional
	Priority *int32 `json:"priority,omitempty"`

	// Count is the number of GPUs required.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=8
	// +optional
	Count *int32 `json:"count,omitempty"`

	// VRAMEstimateMB is the estimated VRAM usage in MB.
	// Used for scheduling decisions in shared groups.
	// +optional
	VRAMEstimateMB *int64 `json:"vramEstimateMB,omitempty"`

	// HWQueueEstimate is the number of hardware compute queues (HWS queue
	// slots) this model's processes hold on one GPU. It is consulted only on
	// architectures whose GPUProfile sets maxHWQueues: the shared-group
	// election and the runtime's load admission keep the summed estimate
	// within maxHWQueues - reservedHWQueues. Unset defaults from the backend
	// and the effective GPU_MAX_HW_QUEUES (GPUProfile env overlaid by
	// spec.config.env): (GPU_MAX_HW_QUEUES, default 4) + 2 per HIP process,
	// one process for llamacpp, ollama and diffusers and two for vllm. 3 for a
	// llama.cpp lane under the gfx906 cap of 1.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	// +optional
	HWQueueEstimate *int32 `json:"hwQueueEstimate,omitempty"`

	// SwapCooldown overrides the default anti-thrashing cooldown for this
	// model's shared group. After a swap, the controller blocks further
	// demand-based swaps for this duration. Defaults to 5m if unset.
	// Set lower for small models that load quickly, higher for large ones.
	// +optional
	SwapCooldown *metav1.Duration `json:"swapCooldown,omitempty"`

	// ForcePromotion makes this model bypass the Ready-first preference and
	// anti-thrashing cooldown in the shared-group leader chooser. When true,
	// this model is selected as the active leader purely on Priority among
	// other force-promoted members, evicting the current Ready leader even
	// without proxy traffic (LastActiveTime) or a higher priority than the
	// demand-swap threshold. Intended for operator-driven canary rollouts
	// and Slice 1-style kill-tests where the new claimant needs a Deployment
	// before it can become Ready (chicken-and-egg breaker). Use sparingly:
	// while true, the normal warm-primary protection is disabled for this
	// group. Set back to false (or remove) once the forced-active model is
	// no longer wanted active. Default: false.
	// +optional
	ForcePromotion *bool `json:"forcePromotion,omitempty"`
}

// ServerlessSpec configures scale-to-zero behavior.
// +kubebuilder:object:generate=true
type ServerlessSpec struct {
	// Enabled controls scale-to-zero.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// MinReplicas is the minimum number of replicas to keep running.
	// Use 0 for true scale-to-zero. Use 1 for "warm start" behavior.
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`

	// IdleTimeout is how long to wait before scaling to zero.
	// Default: 5m for LLMs, 10m for image generation backends.
	// +optional
	IdleTimeout *metav1.Duration `json:"idleTimeout,omitempty"`

	// ColdStartTimeout is max time to wait for model activation.
	// Requests exceeding this get 503 Service Unavailable.
	// +kubebuilder:default="60s"
	// +optional
	ColdStartTimeout *metav1.Duration `json:"coldStartTimeout,omitempty"`
}

// CacheSpec configures model caching behavior.
// +kubebuilder:object:generate=true
type CacheSpec struct {
	// Strategy for caching models.
	// - Memory: Keep model weights in RAM (fast reload, uses RAM)
	// - SharedPVC: Store on shared PVC (slower reload, saves RAM)
	// - Local: Use a hostPath directory (e.g., NVMe) for model storage
	// - None: No caching (downloads each time)
	// Default: Memory if gpu.shared is set, SharedPVC otherwise.
	// +kubebuilder:validation:Enum=Memory;SharedPVC;Local;None
	// +optional
	Strategy string `json:"strategy,omitempty"`

	// PVCName is the PVC to use for SharedPVC strategy.
	// Auto-created if not specified.
	// +optional
	PVCName string `json:"pvcName,omitempty"`

	// StorageClass for auto-created PVCs.
	// +kubebuilder:default="longhorn"
	// +optional
	StorageClass string `json:"storageClass,omitempty"`

	// Size is the storage size for auto-created PVCs.
	// +kubebuilder:default="50Gi"
	// +optional
	Size string `json:"size,omitempty"`

	// HostPath is the base directory on the node for Local strategy model storage.
	// A subdirectory per model is created automatically: <hostPath>/<namespace>/<model-name>/
	// +kubebuilder:default="/var/lib/flexinfer/models"
	// +optional
	HostPath string `json:"hostPath,omitempty"`

	// CompilationCache configures persistent GPU kernel compilation caching.
	// When enabled, MIOpen/PyTorch/Triton compilation artifacts are stored on
	// a hostPath volume that survives pod restarts, eliminating recompilation
	// on GPU swaps. Only effective for AMD ROCm backends.
	// +optional
	CompilationCache *CompilationCacheSpec `json:"compilationCache,omitempty"`

	// FlashLoader configures the flash-loader init container for multi-tier model loading.
	// When enabled, model files are parallel-copied from the source volume (PVC or hostPath)
	// to a tmpfs volume before the backend starts, reducing cold-start I/O latency.
	// +optional
	FlashLoader *FlashLoaderSpec `json:"flashLoader,omitempty"`

	// Prefetch controls when the controller populates this cache, independently
	// of when the serving pod starts.
	// +optional
	Prefetch *PrefetchSpec `json:"prefetch,omitempty"`
}

// Prefetch policies for PrefetchSpec.Policy.
const (
	// PrefetchPolicyEager stages weights as soon as the Model reconciles.
	PrefetchPolicyEager = "Eager"
	// PrefetchPolicyOnDemand defers staging until the model is wanted.
	PrefetchPolicyOnDemand = "OnDemand"
	// PrefetchPolicyDisabled stages only on an explicit request.
	PrefetchPolicyDisabled = "Disabled"
)

// PrefetchSpec controls when model weights are populated into the cache.
//
// Prefetch is what makes a cold start cheap: with weights already staged,
// activation skips the download entirely. Staging them eagerly costs cache
// storage for models that may never be asked for, so this spec lets an
// operator trade storage against first-request latency per model.
// +kubebuilder:object:generate=true
type PrefetchSpec struct {
	// Policy selects when the controller populates the cache.
	//   - Eager: stage as soon as the Model reconciles. This is the historical
	//     behavior and remains the default, so omitting this spec changes nothing.
	//   - OnDemand: defer staging until the model is wanted — a request has
	//     arrived, minReplicas is above zero, a warm policy holds it up, or an
	//     explicit prefetch is requested. The first request after an idle period
	//     pays the download.
	//   - Disabled: never stage automatically. Only an explicit prefetch request
	//     populates the cache. Use for models parked behind a slow or metered link.
	// +kubebuilder:validation:Enum=Eager;OnDemand;Disabled
	// +kubebuilder:default=Eager
	// +optional
	Policy string `json:"policy,omitempty"`

	// Priority orders this model against other prefetch candidates when cache
	// space is reclaimed. Higher values are evicted last. Mirrors the range of
	// the v1alpha1 ModelCache retentionPriority field.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=50
	// +optional
	Priority *int32 `json:"priority,omitempty"`

	// IdleTTL marks staged weights as reclaimable once the model has been
	// inactive for this long. Empty or "0s" keeps them indefinitely.
	//
	// This never deletes anything on its own: it only reports the cache as
	// evictable so that `flexinfer cache capacity` and the eviction tooling can
	// rank candidates. Reclaiming is always an explicit, confirmed action.
	// +optional
	IdleTTL *metav1.Duration `json:"idleTTL,omitempty"`
}

// GetPolicy returns the effective prefetch policy, defaulting to Eager.
func (s *PrefetchSpec) GetPolicy() string {
	if s == nil || s.Policy == "" {
		return PrefetchPolicyEager
	}
	return s.Policy
}

// GetPriority returns the configured prefetch priority, defaulting to 50.
func (s *PrefetchSpec) GetPriority() int32 {
	if s == nil || s.Priority == nil {
		return 50
	}
	return *s.Priority
}

// GetIdleTTL returns the configured idle TTL, or zero when weights should be
// kept indefinitely.
func (s *PrefetchSpec) GetIdleTTL() time.Duration {
	if s == nil || s.IdleTTL == nil {
		return 0
	}
	return s.IdleTTL.Duration
}

// PrefetchSpecOrDefault returns the model's prefetch spec, or nil when unset.
// Callers should use the GetX accessors, which are nil-safe.
func (s *CacheSpec) PrefetchSpecOrDefault() *PrefetchSpec {
	if s == nil {
		return nil
	}
	return s.Prefetch
}

// PrefetchSpec returns this model's cache prefetch spec, which may be nil.
// The PrefetchSpec accessors are nil-safe, so callers need not branch.
func (m *Model) PrefetchSpec() *PrefetchSpec {
	if m == nil || m.Spec.Cache == nil {
		return nil
	}
	return m.Spec.Cache.Prefetch
}

// PrefetchEvictable reports whether this model's staged weights have gone idle
// past their configured IdleTTL, and by how much.
//
// It never deletes anything: the result ranks reclaim candidates for the
// capacity report and the confirm-gated eviction path. A model with no TTL, no
// staged cache, or a warm floor is never a candidate.
func (m *Model) PrefetchEvictable(now time.Time) (bool, time.Duration) {
	if m == nil || m.Status.Cache == nil || !m.Status.Cache.Ready {
		return false, 0
	}
	ttl := m.PrefetchSpec().GetIdleTTL()
	if ttl <= 0 {
		return false, 0
	}
	// A model pinned warm is never a reclaim candidate, however long it has
	// been since its last request.
	if !m.Spec.IsServerless() || m.Spec.GetMinReplicas() > 0 {
		return false, 0
	}
	last := m.Status.LastActiveTime
	if last == nil {
		// Never activated: fall back to when the weights were staged, so a
		// model that was prefetched and then never used is still reclaimable.
		last = m.Status.Cache.LastPrefetchTime
	}
	if last == nil {
		return false, 0
	}
	idle := now.Sub(last.Time)
	if idle <= ttl {
		return false, 0
	}
	return true, idle - ttl
}

// Compilation cache scopes for CompilationCacheSpec.Scope.
const (
	// CompilationCacheScopeModel keeps one compile cache per Model (default).
	CompilationCacheScopeModel = "Model"
	// CompilationCacheScopeImage shares one compile cache per GPU arch and
	// serving-image digest on each node.
	CompilationCacheScopeImage = "Image"
)

// CompilationCacheSpec configures host-persistent GPU compilation caching.
// +kubebuilder:object:generate=true
type CompilationCacheSpec struct {
	// Enabled controls whether compilation cache persistence is active.
	// Default: true when gpu.shared is set and gpu.vendor is amd.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// HostPath is the base directory on the node for compilation caches.
	// A subdirectory per model is created automatically: <hostPath>/<namespace>/<model-name>/
	// (with scope Image: <hostPath>/shared/<gpuArch>/<digest12>/).
	// +kubebuilder:default="/var/lib/flexinfer/compile-cache"
	// +optional
	HostPath string `json:"hostPath,omitempty"`

	// Scope selects which lanes share the cache directory under HostPath.
	// - Model (default): <hostPath>/<namespace>/<model-name>/, one cache per Model.
	// - Image: <hostPath>/shared/<gpuArch>/<digest12>/, one cache per GPU arch and
	// serving-image digest (first 12 hex digits) on each node.
	// Triton, Inductor, vLLM, MIOpen and comgr key their entries by source,
	// options, toolchain and shapes, so lanes on one image reuse each other's
	// kernels while different models keep separate config-hash subtrees.
	// Only lanes with the same HostPath share; keep the default to share with
	// the runtime pod. An image that is not digest-pinned, or an unknown GPU
	// arch, falls back to Model.
	// +kubebuilder:validation:Enum=Model;Image
	// +optional
	Scope string `json:"scope,omitempty"`

	// SeedFrom is an absolute node directory, such as the lane's earlier
	// per-Model cache, copied once into an Image-scoped cache that has not been
	// seeded yet. Existing entries are kept; a missing or empty source is
	// skipped. Mounted read-only and never modified. Ignored for scope Model.
	// +kubebuilder:validation:Pattern=`^/`
	// +optional
	SeedFrom string `json:"seedFrom,omitempty"`

	// SizeLimit is a soft limit for the compilation cache directory.
	// Not enforced by Kubernetes (hostPath has no built-in quota), but
	// used by the controller to set resource expectations.
	// +kubebuilder:default="2Gi"
	// +optional
	SizeLimit string `json:"sizeLimit,omitempty"`
}

// FlashLoaderSpec configures the flash-loader init container for multi-tier model loading.
// When enabled, model files are parallel-copied from the source volume (PVC or hostPath)
// to a tmpfs volume before the backend starts, reducing cold-start I/O latency.
// +kubebuilder:object:generate=true
type FlashLoaderSpec struct {
	// Enabled activates flash-loader. Default: auto (true when cache.strategy
	// is Local or SharedPVC with gpu.shared set).
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// Concurrency is the number of parallel copy goroutines.
	// +kubebuilder:default=4
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=32
	// +optional
	Concurrency *int32 `json:"concurrency,omitempty"`

	// TmpfsSizeLimit caps the tmpfs destination volume.
	// Defaults to cache.size if not specified.
	// +optional
	TmpfsSizeLimit string `json:"tmpfsSizeLimit,omitempty"`

	// BufferSizeKB sets the per-worker I/O buffer in KB.
	// Larger buffers improve NVMe sequential throughput.
	// +kubebuilder:default=4096
	// +kubebuilder:validation:Minimum=32
	// +kubebuilder:validation:Maximum=16384
	// +optional
	BufferSizeKB *int32 `json:"bufferSizeKB,omitempty"`

	// VerifyIntegrity enables post-copy size verification.
	// +optional
	VerifyIntegrity *bool `json:"verifyIntegrity,omitempty"`

	// Image overrides the flash-loader init container image.
	// +optional
	Image string `json:"image,omitempty"`
}

// LiteLLMSpec configures LiteLLM proxy integration.
// +kubebuilder:object:generate=true
type LiteLLMSpec struct {
	// Enabled controls whether LiteLLM annotations are added.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// ServedModelName is the model name exposed to clients.
	// Defaults to Model resource name.
	// +optional
	ServedModelName string `json:"servedModelName,omitempty"`

	// Aliases are additional model names that route to this model.
	// +optional
	Aliases []string `json:"aliases,omitempty"`

	// CopilotAlias enables IDE/Copilot compatibility mode.
	// +optional
	CopilotAlias string `json:"copilotAlias,omitempty"`
}

// KVPoolStatus records the boot-time vLLM profile and durable recheck budget.
// +kubebuilder:object:generate=true
type KVPoolStatus struct {
	// KVCacheTokens is the profiled GPU KV cache capacity in tokens.
	// +optional
	KVCacheTokens *int64 `json:"kvCacheTokens,omitempty"`
	// MaxConcurrency is the profiled concurrency at the configured context length.
	// +optional
	MaxConcurrency string `json:"maxConcurrency,omitempty"`
	// PodName identifies the pod whose logs were observed (even if lines were absent).
	PodName string `json:"podName,omitempty"`
	// PodUID distinguishes replacements that reuse a pod name.
	PodUID     string      `json:"podUID,omitempty"`
	ObservedAt metav1.Time `json:"observedAt,omitempty"`
	// RecheckedReplicaSets lists ReplicaSet UIDs whose recheck budget was consumed.
	// It is persisted before pod deletion to prevent repeated deletes after conflicts.
	// +optional
	RecheckedReplicaSets []string `json:"recheckedReplicaSets,omitempty"`
}

// ModelStatus contains the observed model state.
// +kubebuilder:object:generate=true
type ModelStatus struct {
	// KVPool contains the last observed vLLM boot profile.
	// +optional
	KVPool *KVPoolStatus `json:"kvPool,omitempty"`

	// Phase is the current model lifecycle phase.
	// +optional
	Phase ModelPhase `json:"phase,omitempty"`

	// LoadingSubstage refines Phase=Loading with granular progress detail so
	// operators and the proxy can distinguish ImagePulling / Initializing /
	// LoadingWeights / Compiling / HealthCheckPending. When Phase=Preempted,
	// it is set to Preempted so clients can surface shared-GPU eviction in the
	// same status field.
	// +kubebuilder:validation:Enum=ImagePulling;Initializing;LoadingWeights;Compiling;HealthCheckPending;Preempted
	// +optional
	LoadingSubstage LoadingSubstage `json:"loadingSubstage,omitempty"`

	// Message is a short human-readable summary of the current status, analogous
	// to the STATUS column of `kubectl get pod`. During Loading it carries the
	// most informative progress hint (e.g. "pulling image", "starting container").
	// +optional
	Message string `json:"message,omitempty"`

	// LoadingProgressAt is the wall-clock time at which LoadingSubstage or
	// Message last changed. The proxy reads this to detect stalled loads: if
	// Phase==Loading and time.Since(LoadingProgressAt) exceeds a threshold
	// with LoadingSubstage==LoadingWeights, new requests fail fast with 503
	// instead of being queued indefinitely.
	// +optional
	LoadingProgressAt *metav1.Time `json:"loadingProgressAt,omitempty"`

	// Conditions represent the latest observations of the Model's state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// GPU contains allocated GPU information.
	// +optional
	GPU *GPUStatus `json:"gpu,omitempty"`

	// Endpoint is the service endpoint for the model.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// LastActiveTime is when the model last served a request.
	// +optional
	LastActiveTime *metav1.Time `json:"lastActiveTime,omitempty"`

	// ActivationRequestedAt is the explicit activation request the controller
	// last honored, copied from the flexinfer.ai/activate-requested-at
	// annotation. The controller only adopts a request strictly newer than this
	// value, so re-applying a manifest that still carries an old timestamp
	// cannot resurrect an idle model. It also anchors the activation window:
	// the model is held warm until this instant plus activationDemandWindow.
	// +optional
	ActivationRequestedAt *metav1.Time `json:"activationRequestedAt,omitempty"`

	// ReleasedAt is when the proxy's job runner gave this model's shared GPU
	// back: the last background job that needed the lane ended and no other
	// job or client asked for it. A release that no demand signal has
	// answered makes the controller treat the model as idle after a short
	// grace instead of after serverless.idleTimeout. Any later request
	// supersedes it by writing a newer lastActiveTime.
	// +optional
	ReleasedAt *metav1.Time `json:"releasedAt,omitempty"`

	// Metrics contains runtime performance metrics.
	// +optional
	Metrics *MetricsStatus `json:"metrics,omitempty"`

	// SharedGroup tracks state within the shared GPU group.
	// Only populated when gpu.shared is set.
	// +optional
	SharedGroup *SharedGroupStatus `json:"sharedGroup,omitempty"`

	// Cache tracks the cache state.
	// +optional
	Cache *CacheStatus `json:"cache,omitempty"`

	// KVCache tracks observed KV-cache metrics and pressure state.
	// +optional
	KVCache *KVCacheStatus `json:"kvCache,omitempty"`
}

// GPUStatus contains allocated GPU information.
// +kubebuilder:object:generate=true
type GPUStatus struct {
	// Node is where the GPU is allocated.
	Node string `json:"node,omitempty"`
	// Device is the GPU device index.
	Device string `json:"device,omitempty"`
	// Vendor is NVIDIA, AMD, or Intel.
	Vendor string `json:"vendor,omitempty"`
	// Architecture is the GPU arch (e.g., sm_89, gfx1100).
	Architecture string `json:"architecture,omitempty"`
	// MemoryMB is total GPU memory.
	MemoryMB int64 `json:"memoryMB,omitempty"`
}

// MetricsStatus contains runtime metrics.
// +kubebuilder:object:generate=true
type MetricsStatus struct {
	// TokensPerSecond is the measured generation speed.
	TokensPerSecond string `json:"tokensPerSecond,omitempty"`
	// LoadTimeSeconds is how long the model took to load.
	LoadTimeSeconds string `json:"loadTimeSeconds,omitempty"`
	// AvgLatencyMs is average request latency.
	AvgLatencyMs string `json:"avgLatencyMs,omitempty"`
}

// SharedGroupStatus tracks state within a shared GPU group.
// +kubebuilder:object:generate=true
type SharedGroupStatus struct {
	// GroupName is the shared group identifier.
	GroupName string `json:"groupName,omitempty"`
	// State within the group: Active, Queued, Preempted.
	State string `json:"state,omitempty"`
	// QueuePosition when waiting to be loaded.
	QueuePosition int32 `json:"queuePosition,omitempty"`
	// PreemptedBy is which model caused preemption. The election may prefix the
	// attribution to encode the park class: GPULeasePreemptedByPrefix
	// ("gpu-lease/") for a training lease hold, or PreemptedByPrimaryPrefix
	// ("primary/") for a statically-un-promotable park behind a warm leader.
	// The bare leader/owner name follows the prefix.
	PreemptedBy string `json:"preemptedBy,omitempty"`
	// PreemptedAt is when preemption occurred.
	PreemptedAt *metav1.Time `json:"preemptedAt,omitempty"`
}

// PreemptedByPrimaryPrefix marks a SharedGroupStatus.PreemptedBy attribution as
// a statically-un-promotable park: the named leader is warm-pinned/warm-primary
// and outranks this member, so it can never be promoted by demand under the
// current config. Consumers (the proxy fast-fail gate, dashboards) detect this
// park class via the prefix; the bare leader name follows it. Kept in the API
// package so both the controller and the proxy share one definition. The GPU
// lease equivalent (gpu-lease/) lives in the controller package because nothing
// cross-package needs it.
const PreemptedByPrimaryPrefix = "primary/"

// PreemptedByGamingPrefix marks a SharedGroupStatus.PreemptedBy attribution as
// a gaming session hold ("gaming/<session>"): the group's node is leased for
// gaming and no member runs until the session ends, whatever its demand. The
// controller's scheduling overlay writes it and the proxy reads it to answer
// requests for such a lane at once.
const PreemptedByGamingPrefix = "gaming/"

// CacheStatus tracks the cache state.
// +kubebuilder:object:generate=true
type CacheStatus struct {
	// Strategy being used.
	Strategy string `json:"strategy,omitempty"`
	// Ready indicates cache is populated.
	Ready bool `json:"ready,omitempty"`
	// PVCName is the PVC being used (if SharedPVC).
	PVCName string `json:"pvcName,omitempty"`
	// JobName is the cache job responsible for ensuring the artifact is present.
	// +optional
	JobName string `json:"jobName,omitempty"`
	// JobPhase is a coarse cache job phase: Pending, Running, Succeeded, Failed.
	// +optional
	JobPhase string `json:"jobPhase,omitempty"`
	// Message is an optional human-friendly cache status message.
	// +optional
	Message string `json:"message,omitempty"`
	// SizeBytes is the cached model size, as measured by the cache job that
	// staged or verified the artifact. It is block usage, which is what the
	// volume actually gives up, and covers only this model's own directory, so
	// the per-model sizes on a shared cache PVC can be summed without
	// double-counting. 0 means unknown rather than empty: a cache staged before
	// the job reported sizes, or populated out of band, carries no measurement
	// until its cache job next runs.
	SizeBytes int64 `json:"sizeBytes,omitempty"`
	// StagedKey identifies what a node-local HF cache stage put on disk: a
	// digest of the source, the resolved download options, the cache directory
	// and the node selector the stage ran under. It is set only while the cache
	// is ready. A spec edit that leaves it unchanged keeps the cache ready
	// across the generation bump instead of re-running the stage Job; any
	// change to it stages again.
	// +optional
	StagedKey string `json:"stagedKey,omitempty"`
	// Quantization records the result of weight quantization.
	// +optional
	Quantization *QuantizationStatus `json:"quantization,omitempty"`

	// PrefetchPolicy is the effective prefetch policy after defaulting.
	// +optional
	PrefetchPolicy string `json:"prefetchPolicy,omitempty"`
	// PrefetchDeferred reports that staging is intentionally held off by
	// policy rather than failing or still running. Message carries the reason.
	// +optional
	PrefetchDeferred bool `json:"prefetchDeferred,omitempty"`
	// LastPrefetchTime is when this cache last finished staging successfully.
	// +optional
	LastPrefetchTime *metav1.Time `json:"lastPrefetchTime,omitempty"`
	// PrefetchRequestedAt echoes the most recent explicit prefetch request the
	// controller has honored, so a repeated request is not replayed forever.
	// +optional
	PrefetchRequestedAt *metav1.Time `json:"prefetchRequestedAt,omitempty"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status
//+kubebuilder:resource:shortName=mdl
//+kubebuilder:printcolumn:name="Backend",type="string",JSONPath=".spec.backend"
//+kubebuilder:printcolumn:name="Phase",type="string",JSONPath=".status.phase"
//+kubebuilder:printcolumn:name="Shared",type="string",JSONPath=".spec.gpu.shared",priority=1
//+kubebuilder:printcolumn:name="Priority",type="integer",JSONPath=".spec.gpu.priority",priority=1
//+kubebuilder:printcolumn:name="TPS",type="string",JSONPath=".status.metrics.tokensPerSecond"
//+kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// Model is the simplified resource for deploying ML models.
// It replaces the v1alpha1 ModelDeployment + GPUGroup workflow
// with a single, homelab-friendly resource.
type Model struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ModelSpec   `json:"spec,omitempty"`
	Status ModelStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// ModelList contains a list of Model
type ModelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Model `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Model{}, &ModelList{})
}

// Helper methods for ModelSpec

// GetPriority returns the GPU priority, defaulting to 100.
func (s *ModelSpec) GetPriority() int32 {
	if s.GPU != nil && s.GPU.Priority != nil {
		return *s.GPU.Priority
	}
	return 100
}

// IsForcePromoted reports whether the model has gpu.forcePromotion=true,
// requesting that the shared-group leader chooser bypass the Ready-first
// preference and anti-thrashing cooldown for this claimant.
func (s *ModelSpec) IsForcePromoted() bool {
	if s.GPU == nil || s.GPU.ForcePromotion == nil {
		return false
	}
	return *s.GPU.ForcePromotion
}

// GetGPUCount returns the number of GPUs required, defaulting to 1.
func (s *ModelSpec) GetGPUCount() int32 {
	if s.GPU == nil {
		return 0
	}
	if strings.ToLower(string(s.GPU.Vendor)) == string(GPUVendorCPU) {
		return 0
	}
	if s.GPU.Count != nil {
		return *s.GPU.Count
	}
	return 1
}

// GetGPUVendor returns the configured GPU vendor selector.
// Defaults to "auto" when not specified.
func (s *ModelSpec) GetGPUVendor() GPUVendor {
	if s.GPU == nil {
		return GPUVendorCPU
	}
	v := strings.ToLower(strings.TrimSpace(string(s.GPU.Vendor)))
	if v == "" {
		return GPUVendorAuto
	}
	switch GPUVendor(v) {
	case GPUVendorAuto, GPUVendorNVIDIA, GPUVendorAMD, GPUVendorCPU:
		return GPUVendor(v)
	default:
		return GPUVendorAuto
	}
}

// GetMinReplicas returns the minimum number of replicas to keep running.
// Defaults to 0 when serverless is enabled.
func (s *ModelSpec) GetMinReplicas() int32 {
	if !s.IsServerless() {
		return 1
	}
	if s.Serverless != nil && s.Serverless.MinReplicas != nil {
		return *s.Serverless.MinReplicas
	}
	return 0
}

// IsShared returns true if this model participates in GPU sharing.
func (s *ModelSpec) IsShared() bool {
	return s.GPU != nil && s.GPU.Shared != ""
}

// IsServerless returns true if scale-to-zero is enabled.
func (s *ModelSpec) IsServerless() bool {
	if s.Serverless == nil || s.Serverless.Enabled == nil {
		return true // Default to serverless for homelab
	}
	return *s.Serverless.Enabled
}

// GetConfigMap parses the JSON config into a map.
// Returns nil if config is not set.
func (s *ModelSpec) GetConfigMap() map[string]any {
	if s.Config == nil || s.Config.Raw == nil {
		return nil
	}
	var result map[string]any
	if err := json.Unmarshal(s.Config.Raw, &result); err != nil {
		return nil
	}
	return result
}

// ConfigString returns a config value as string with default.
func (s *ModelSpec) ConfigString(key, defaultVal string) string {
	cfg := s.GetConfigMap()
	if cfg == nil {
		return defaultVal
	}
	if v, ok := cfg[key].(string); ok {
		return v
	}
	return defaultVal
}

// ConfigInt returns a config value as int with default.
func (s *ModelSpec) ConfigInt(key string, defaultVal int) int {
	cfg := s.GetConfigMap()
	if cfg == nil {
		return defaultVal
	}
	switch v := cfg[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return defaultVal
}

// GetKVCacheHighWatermark returns the high watermark as a float64, defaulting to 0.85.
func (s *ModelSpec) GetKVCacheHighWatermark() float64 {
	if s.KVCache != nil && s.KVCache.HighWatermark != nil {
		return s.KVCache.HighWatermark.AsApproximateFloat64()
	}
	return 0.85
}

// GetKVCacheLowWatermark returns the low watermark as a float64, defaulting to 0.60.
func (s *ModelSpec) GetKVCacheLowWatermark() float64 {
	if s.KVCache != nil && s.KVCache.LowWatermark != nil {
		return s.KVCache.LowWatermark.AsApproximateFloat64()
	}
	return 0.60
}

// GetKVCachePressurePolicy returns the pressure policy, defaulting to Observe.
func (s *ModelSpec) GetKVCachePressurePolicy() KVCachePressurePolicy {
	if s.KVCache != nil && s.KVCache.PressurePolicy != "" {
		return s.KVCache.PressurePolicy
	}
	return KVCachePressurePolicyObserve
}

// GetKVCacheReconfigureStrategy returns the reconfigure strategy, defaulting to ReduceSeqs.
func (s *ModelSpec) GetKVCacheReconfigureStrategy() KVCacheReconfigureStrategy {
	if s.KVCache != nil && s.KVCache.ReconfigureStrategy != "" {
		return s.KVCache.ReconfigureStrategy
	}
	return KVCacheReconfigureStrategyReduceSeqs
}

// GetKVCacheReconfigureCooldown returns the reconfigure cooldown, defaulting to 5m.
func (s *ModelSpec) GetKVCacheReconfigureCooldown() time.Duration {
	if s.KVCache != nil && s.KVCache.ReconfigureCooldown != nil {
		return s.KVCache.ReconfigureCooldown.Duration
	}
	return 5 * time.Minute
}

// ConfigBool returns a config value as bool with default.
func (s *ModelSpec) ConfigBool(key string, defaultVal bool) bool {
	cfg := s.GetConfigMap()
	if cfg == nil {
		return defaultVal
	}
	if v, ok := cfg[key].(bool); ok {
		return v
	}
	return defaultVal
}
