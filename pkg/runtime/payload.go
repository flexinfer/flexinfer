// Package runtime provides shared types and utilities for communicating
// with flexinfer-runtime pods. Used by both the proxy (direct load path)
// and the controller (reconcile path).
package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	corev1 "k8s.io/api/core/v1"
)

// LoadPayload is the JSON body sent to POST /api/v1/models/{name}/load.
// This matches the runtime.LoadRequest struct accepted by the runtime API.
type LoadPayload struct {
	Backend   string         `json:"backend"`
	Model     string         `json:"model"`
	ModelPath string         `json:"modelPath,omitempty"`
	Config    map[string]any `json:"config,omitempty"`
	Env       []EnvVar       `json:"env,omitempty"`

	// Generation is the Model's metadata.generation the payload was rendered
	// from, and SpecHash a digest of the rendered launch (every field above).
	// The runtime records both per loaded model and reports them back, so the
	// controller can tell when a spec edit changed what is running.
	Generation int64  `json:"generation,omitempty"`
	SpecHash   string `json:"specHash,omitempty"`
	// Reload asks the runtime to restart an already-loaded model with this
	// payload instead of treating the load as idempotent. Request drain still
	// applies: a model with accepted requests answers 409 until they finish.
	Reload bool `json:"reload,omitempty"`

	// HWQueues is the GPUProfile compute-queue budget the runtime admits this
	// load against. It is admission metadata, not launch configuration, so it
	// is excluded from SpecHash: a profile budget edit must not read as a spec
	// change of every loaded model.
	HWQueues *HWQueueBudget `json:"hwQueues,omitempty"`
}

// HWQueueBudget is a GPUProfile's maxHWQueues / reservedHWQueues pair.
type HWQueueBudget struct {
	Max      int32 `json:"max"`
	Reserved int32 `json:"reserved,omitempty"`
}

// Marshal serializes the payload for the runtime load API.
func (p *LoadPayload) Marshal() ([]byte, error) {
	return marshalLoadPayload(*p)
}

// launchSpecHash digests the launch fields of a payload; the bookkeeping
// fields (Generation, SpecHash, Reload) are excluded so the hash only moves
// when what the runtime would start changes. encoding/json sorts map keys, so
// equal payloads hash equally.
func launchSpecHash(p LoadPayload) (string, error) {
	p.Generation, p.SpecHash, p.Reload, p.HWQueues = 0, "", false, nil
	data, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("hashing load payload: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8]), nil
}

// BuildLoadPayload constructs a serialized LoadPayload from model metadata.
// Both the proxy and controller use this to build identical load requests.
// The modelBasePath is the runtime's model mount root (e.g. "/models").
func BuildLoadPayload(backendName, source, modelBasePath string, config map[string]any) ([]byte, error) {
	model := ExtractModelFromSource(source)
	payload := LoadPayload{
		Backend: backendName,
		Model:   model,
		Config:  config,
	}
	// For pvc:// sources, resolve the full modelPath so the runtime doesn't
	// fall back to its default (basePath/modelName) which may be wrong.
	// The PVC is mounted at modelBasePath/<pvc-name> (e.g. /models/my-pvc),
	// so include the PVC name in the path before the subpath.
	if strings.HasPrefix(source, "pvc://") && modelBasePath != "" {
		pvcParts := strings.SplitN(strings.TrimPrefix(source, "pvc://"), "/", 2)
		if len(pvcParts) >= 1 {
			pvcName := pvcParts[0]
			payload.ModelPath = modelBasePath + "/" + pvcName + model
		}
	}
	return marshalLoadPayload(payload)
}

// HWQueueEstimateConfigKey carries Model spec.gpu.hwQueueEstimate in the load
// config, next to vramEstimateMB.
const HWQueueEstimateConfigKey = "hwQueueEstimate"

// EnvVar is a serializable env var overlay for runtime-managed subprocesses.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// BuildLoadOptions configures how load payloads are enriched for a model.
type BuildLoadOptions struct {
	ModelBasePath string
	GPUVendor     backend.GPUVendor
	GPUProfile    *aiv1alpha2.GPUProfileSpec
	// LoRAAdapters is the number of LoRAAdapter CRs targeting the model; when
	// >0 the payload enables LoRA support. LoRAMaxRank is the largest rank they
	// declare (0 = use vLLM's default). The controller computes both.
	LoRAAdapters int
	LoRAMaxRank  int
}

// ApplyLoRAConfig sets the vLLM LoRA launch knobs on a config map when the model
// has adapters. count is the number of adapters targeting the model; maxRank the
// largest rank they declare. These keys are read by backend.VLLMBackend.Args/Env
// on both the dedicated Deployment and runtime-managed load paths, so LoRA is
// enabled identically regardless of how the model is served. Returns config
// unchanged when count <= 0.
//
// maxLoras (vLLM --max-loras, the adapters one batch can mix) is the Model's
// own config.maxLoras when set to a positive integer, else the adapter count.
// Each slot reserves the adapter's weights in VRAM ahead of the KV pool
// (0.53 GiB per rank-32 slot on Qwen3.8-27B), so slots no adapter fills are
// not free. A lane that wants headroom, so a new adapter does not change the
// launch and restart the pod, sets config.maxLoras explicitly.
func ApplyLoRAConfig(config map[string]any, count, maxRank int) map[string]any {
	if count <= 0 {
		return config
	}
	if config == nil {
		config = make(map[string]any, 3)
	}
	maxLoras, ok := positiveConfigInt(config["maxLoras"])
	if !ok {
		maxLoras = count
	}
	config["enableLora"] = true
	config["maxLoras"] = maxLoras
	if maxRank > 0 {
		config["maxLoraRank"] = maxRank
	}
	return config
}

// positiveConfigInt reads a Model config value that should be a positive
// integer. CRD config arrives as JSON, so numbers decode as float64 and some
// manifests quote them; anything else, or a value below 1, reports false.
func positiveConfigInt(v any) (int, bool) {
	var n int
	switch val := v.(type) {
	case int:
		n = val
	case int32:
		n = int(val)
	case int64:
		n = int(val)
	case float64:
		if val != float64(int(val)) {
			return 0, false
		}
		n = int(val)
	case json.Number:
		i, err := val.Int64()
		if err != nil {
			return 0, false
		}
		n = int(i)
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			return 0, false
		}
		n = i
	default:
		return 0, false
	}
	return n, n >= 1
}

// DirectRuntimeLoadEligibility reports whether a Model can be loaded via the
// node-local unified runtime daemonset instead of a dedicated Deployment.
//
// Today, runtime pods only see the node-local hostPath mounted at /models. Raw
// pvc:// sources require an explicit PVC mount on the serving pod, so sending
// them through the runtime daemonset fails even if the cache-check job passes.
//
// CPU-only models (gpu.vendor: cpu) are never runtime-eligible. The unified
// runtime serves a single backend subprocess at a time on the GPU device
// ("Only one backend subprocess runs at a time", internal/runtime/manager.go),
// so a CPU model loaded into it would occupy that single slot and block GPU
// models from serving on the same node — even though it never touches the GPU.
// Routing CPU models to a dedicated Deployment lets them run concurrently with
// the node's GPU runtime (e.g. a warm CPU tool router alongside a warm GPU
// embedding lane on the Radeon VII). See services/flexinfer#62.
func DirectRuntimeLoadEligibility(model *aiv1alpha2.Model, backendName string, profile *aiv1alpha2.GPUProfileSpec) (bool, string) {
	if model == nil {
		return false, "model is nil"
	}
	// A model-specific image can intentionally carry a newer or otherwise
	// incompatible backend than the node's persistent runtime. Let canaries opt
	// into the dedicated Deployment path so their image is actually exercised
	// instead of silently loading through the bundled runtime version.
	if model.Spec.ConfigBool("dedicatedDeployment", false) {
		return false, "config.dedicatedDeployment requires the model-specific image and Deployment path"
	}
	// Fail closed on launch overrides the payload cannot carry: loading such a
	// Model in-pod would silently drop its wrapper (and the env or policy the
	// wrapper sets), which for the INT4 MTP head means garbage output.
	if key, ok := UncarriedLaunchOverride(model); ok {
		return false, LaunchOverrideIneligibleReason(key)
	}
	// Require an explicit gpu.vendor: cpu. GetGPUVendor() also returns CPU when
	// the GPU block is absent entirely, but GPU-less models keep their existing
	// runtime eligibility — only an explicit CPU declaration opts out.
	if model.Spec.GPU != nil && model.Spec.GetGPUVendor() == aiv1alpha2.GPUVendorCPU {
		return false, "cpu-only models use a dedicated Deployment, not the single-slot GPU runtime"
	}
	if ok, reason := RuntimeProfileBundlesBackend(profile, backendName); !ok {
		return false, reason
	}
	if usesLocalCache(model) {
		if model.Status.Cache == nil || !model.Status.Cache.Ready {
			return false, "staged Local cache is not ready"
		}
	}
	if strings.HasPrefix(model.Spec.Source, "pvc://") {
		if !usesLocalCache(model) {
			return false, "raw pvc:// sources require staged Local cache for runtime loads"
		}
	}
	return true, ""
}

// uncarriedLaunchOverrideKeys are the spec.config keys that change how the
// dedicated Deployment launches the backend process but that the runtime has
// no counterpart for. The runtime manager always starts b.Command() (or the
// inferred launcher) with b.Args(spec); it never reads these keys, so a load
// payload that carries them in Config would still start the plain launcher.
//
//   - command: the container command override (controllers/model_deployment.go),
//     used for wrappers such as `bash -lc 'export X=1; exec vllm serve "$@"'`.
var uncarriedLaunchOverrideKeys = []string{"command"}

// UncarriedLaunchOverride reports the first spec.config launch override on
// model that a runtime load payload cannot carry, if any. Such a Model must be
// served by a dedicated Deployment.
func UncarriedLaunchOverride(model *aiv1alpha2.Model) (string, bool) {
	if model == nil {
		return "", false
	}
	cfg := model.Spec.GetConfigMap()
	if len(cfg) == 0 {
		return "", false
	}
	spec := backend.ModelSpec{Config: cfg}
	for _, key := range uncarriedLaunchOverrideKeys {
		if len(spec.ConfigStringSlice(key)) > 0 {
			return key, true
		}
	}
	return "", false
}

// LaunchOverrideIneligibleReason is the eligibility reason for a Model whose
// launch depends on the spec.config override key.
func LaunchOverrideIneligibleReason(key string) string {
	return fmt.Sprintf("config.%s overrides the backend launch and the runtime load payload cannot carry it; move wrapper env to config.env or keep the Deployment path", key)
}

// RuntimeProfileBundlesBackend reports whether a selected persistent runtime
// image is allowed to launch backendName. Missing metadata preserves the
// legacy behavior so older GPUProfiles keep working until they opt into the
// explicit bundledBackends contract.
func RuntimeProfileBundlesBackend(profile *aiv1alpha2.GPUProfileSpec, backendName string) (bool, string) {
	backendName = strings.TrimSpace(backendName)
	if backendName == "" || profile == nil || profile.Runtime == nil || len(profile.Runtime.BundledBackends) == 0 {
		return true, ""
	}
	for _, bundled := range profile.Runtime.BundledBackends {
		if strings.EqualFold(strings.TrimSpace(bundled), backendName) {
			return true, ""
		}
	}
	arch := strings.TrimSpace(profile.Architecture)
	if arch == "" {
		arch = "selected"
	}
	return false, fmt.Sprintf("runtime profile for %s does not bundle backend %q; use the dedicated backend image", arch, backendName)
}

// BuildLoadPayloadForModel constructs a payload using the model CR plus
// runtime-only enrichment such as cold-start timeout, compilation cache env,
// and GPUProfile-derived device pinning defaults.
func BuildLoadPayloadForModel(model *aiv1alpha2.Model, b backend.Backend, opts BuildLoadOptions) ([]byte, error) {
	payload, err := NewLoadPayloadForModel(model, b, opts)
	if err != nil {
		return nil, err
	}
	return payload.Marshal()
}

// NewLoadPayloadForModel is BuildLoadPayloadForModel before serialization,
// stamped with the Model generation and the launch SpecHash.
func NewLoadPayloadForModel(model *aiv1alpha2.Model, b backend.Backend, opts BuildLoadOptions) (*LoadPayload, error) {
	if model == nil {
		return nil, fmt.Errorf("model is required")
	}
	if b == nil {
		return nil, fmt.Errorf("backend is required")
	}

	vendor := resolvedVendor(opts.GPUVendor, opts.GPUProfile)
	config := cloneConfig(model.Spec.GetConfigMap())
	config = applyColdStartTimeout(config, model)
	config = backend.ApplyVLLMDefaultsFromProfile(config, opts.GPUProfile, b.Name())
	config = applyGPUProfileDeviceDefaults(config, vendor, opts.GPUProfile)
	config = applyRuntimeBackendPort(config, b)
	config = ApplyLoRAConfig(config, opts.LoRAAdapters, opts.LoRAMaxRank)
	// Admission must use the same estimate as the controller's shared-GPU
	// election. Without this, the runtime sees zero and can race an eviction.
	if model.Spec.GPU != nil && model.Spec.GPU.VRAMEstimateMB != nil {
		if config == nil {
			config = make(map[string]any, 1)
		}
		config["vramEstimateMB"] = *model.Spec.GPU.VRAMEstimateMB
	}
	// The same holds for an explicit compute-queue estimate. Unset, the
	// runtime derives it from the backend and the env it is about to launch.
	if model.Spec.GPU != nil && model.Spec.GPU.HWQueueEstimate != nil {
		if config == nil {
			config = make(map[string]any, 1)
		}
		config[HWQueueEstimateConfigKey] = *model.Spec.GPU.HWQueueEstimate
	}

	payload := LoadPayload{
		Backend: b.Name(),
		Model:   ExtractModelFromSource(model.Spec.Source),
		Config:  config,
	}
	if opts.ModelBasePath != "" {
		if usesLocalCache(model) {
			payload.ModelPath = runtimeLocalCacheModelPath(model, opts.ModelBasePath)
			payload.ModelPath = appendRuntimeGGUFFile(payload.ModelPath, config)
		} else if strings.HasPrefix(model.Spec.Source, "file://") {
			payload.ModelPath = strings.TrimPrefix(model.Spec.Source, "file://")
		} else if strings.HasPrefix(model.Spec.Source, "pvc://") {
			pvcParts := strings.SplitN(strings.TrimPrefix(model.Spec.Source, "pvc://"), "/", 2)
			if len(pvcParts) >= 1 {
				payload.ModelPath = opts.ModelBasePath + "/" + pvcParts[0] + payload.Model
			}
		}
	}
	payload.Config = normalizeRuntimeConfigPaths(payload.Config, payload.ModelPath, opts.ModelBasePath)

	if cachePath, enabled := ResolveCompilationCachePath(model); enabled {
		if cc, ok := b.(backend.CompilationCacheConfigurer); ok {
			payload.Env = appendCoreEnvVars(payload.Env, compilationCacheEnv(model, cc, cachePath))
		}
	}
	payload.Env = applyGPUProfileRuntimeEnv(payload.Env, config, vendor, opts.GPUProfile)
	// Per-Model env (spec.config.env) overrides the backend's and the
	// GPUProfile's tunables, as on the dedicated path.
	modelEnv, err := backend.ModelEnvVars(config)
	if err != nil {
		return nil, err
	}
	payload.Env = appendCoreEnvVars(payload.Env, modelEnv)

	if maxQueues, reserved, ok := backend.HWQueueBudget(opts.GPUProfile); ok {
		payload.HWQueues = &HWQueueBudget{Max: maxQueues, Reserved: reserved}
	}

	payload.Generation = model.Generation
	if payload.SpecHash, err = launchSpecHash(payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// ResolveCompilationCachePath returns the in-container path that should back
// persistent GPU kernel caches for a runtime-managed model.
func ResolveCompilationCachePath(model *aiv1alpha2.Model) (string, bool) {
	if model == nil {
		return "", false
	}

	basePath := "/var/lib/flexinfer/compile-cache"
	if model.Spec.Cache != nil && model.Spec.Cache.CompilationCache != nil {
		cc := model.Spec.Cache.CompilationCache
		if cc.Enabled != nil && !*cc.Enabled {
			return "", false
		}
		if cc.HostPath != "" {
			basePath = cc.HostPath
		}
		return filepath.Join(basePath, model.Namespace, model.Name), true
	}

	// Keep runtime-managed loads aligned with controller-managed pods:
	// shared AMD models get persistent compile cache by default.
	if model.Spec.IsShared() {
		vendor := model.Spec.GetGPUVendor()
		if vendor == aiv1alpha2.GPUVendorAMD || vendor == aiv1alpha2.GPUVendorAuto {
			return filepath.Join(basePath, model.Namespace, model.Name), true
		}
	}

	return "", false
}

func usesLocalCache(model *aiv1alpha2.Model) bool {
	if model == nil || model.Spec.Cache == nil {
		return false
	}
	return model.Spec.Cache.Strategy == "Local"
}

func runtimeLocalCacheModelPath(model *aiv1alpha2.Model, modelBasePath string) string {
	root := path.Join(strings.TrimRight(modelBasePath, "/"), model.Namespace, model.Name)
	subPath := pvcSubPath(model.Spec.Source)
	if subPath == "" {
		return root
	}
	return path.Join(root, subPath)
}

func appendRuntimeGGUFFile(modelPath string, config map[string]any) string {
	ggufFile := strings.TrimLeft(strings.TrimSpace(configString(config, "ggufFile")), "/")
	if ggufFile == "" {
		ggufFile = strings.TrimLeft(strings.TrimSpace(configString(config, "modelFile")), "/")
	}
	if ggufFile == "" || strings.Contains(ggufFile, "..") || path.Base(modelPath) == path.Base(ggufFile) {
		return modelPath
	}
	return path.Join(modelPath, ggufFile)
}

func runtimeArtifactRoot(modelPath string) string {
	if modelPath == "" {
		return ""
	}
	base := path.Base(modelPath)
	if strings.Contains(base, ".") {
		return path.Dir(modelPath)
	}
	return modelPath
}

func normalizeRuntimeConfigPaths(config map[string]any, modelPath, modelBasePath string) map[string]any {
	if len(config) == 0 {
		return config
	}

	root := runtimeArtifactRoot(modelPath)
	if root == "" {
		return config
	}

	vaeRepo, _ := config["vaeRepo"].(string)
	vaePath, hasVAEPath := config["vaePath"].(string)
	if !hasVAEPath || strings.TrimSpace(vaePath) == "" {
		if strings.TrimSpace(vaeRepo) == "" {
			return config
		}
		out := cloneConfig(config)
		out["vaePath"] = path.Join(root, ".vae", path.Base(strings.TrimSpace(vaeRepo)))
		return out
	}

	trimmed := strings.TrimSpace(vaePath)
	if !strings.HasPrefix(trimmed, "/") {
		out := cloneConfig(config)
		out["vaePath"] = path.Join(root, trimmed)
		return out
	}

	if modelBasePath != "" && strings.HasPrefix(trimmed, strings.TrimRight(modelBasePath, "/")+"/.vae/") && root != strings.TrimRight(modelBasePath, "/") {
		out := cloneConfig(config)
		out["vaePath"] = path.Join(root, ".vae", path.Base(trimmed))
		return out
	}

	return config
}

func pvcSubPath(source string) string {
	if !strings.HasPrefix(source, "pvc://") {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(source, "pvc://"), "/", 2)
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimLeft(parts[1], "/")
}

func marshalLoadPayload(payload LoadPayload) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshalling load payload: %w", err)
	}
	return data, nil
}

func cloneConfig(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func applyColdStartTimeout(config map[string]any, model *aiv1alpha2.Model) map[string]any {
	if model == nil || model.Spec.Serverless == nil || model.Spec.Serverless.ColdStartTimeout == nil {
		return config
	}
	if config == nil {
		config = make(map[string]any, 1)
	}
	if _, exists := config["startupTimeoutSeconds"]; !exists {
		config["startupTimeoutSeconds"] = model.Spec.Serverless.ColdStartTimeout.Duration.Seconds()
	}
	return config
}

func RuntimePortForBackend(b backend.Backend) int32 {
	if b == nil {
		return RuntimeBackendPort
	}
	if b.Port() == RuntimeAPIPort {
		return RuntimeBackendPort
	}
	return b.Port()
}

func applyRuntimeBackendPort(config map[string]any, b backend.Backend) map[string]any {
	if b == nil || b.Port() != RuntimeAPIPort {
		return config
	}
	if config == nil {
		config = make(map[string]any, 1)
	}
	if _, exists := config["port"]; !exists {
		config["port"] = float64(RuntimeBackendPort)
	}
	return config
}

func applyGPUProfileDeviceDefaults(config map[string]any, vendor backend.GPUVendor, profile *aiv1alpha2.GPUProfileSpec) map[string]any {
	if profile == nil || len(profile.UsableDeviceIndices) == 0 {
		return config
	}
	if config == nil {
		config = make(map[string]any, 3)
	}
	joined := strings.Join(profile.UsableDeviceIndices, ",")
	first := profile.UsableDeviceIndices[0]

	switch vendor {
	case backend.GPUVendorAMD:
		if _, ok := config["hipVisibleDevices"]; !ok {
			config["hipVisibleDevices"] = joined
		}
		if _, ok := config["rocrVisibleDevices"]; !ok {
			config["rocrVisibleDevices"] = joined
		}
		if _, ok := config["gpuDeviceOrdinal"]; !ok {
			config["gpuDeviceOrdinal"] = first
		}
	}
	return config
}

func applyGPUProfileRuntimeEnv(env []EnvVar, config map[string]any, vendor backend.GPUVendor, profile *aiv1alpha2.GPUProfileSpec) []EnvVar {
	if profile == nil {
		return env
	}

	// GPUProfile-declared env is authoritative for the runtime path. Push it
	// into the payload so the runtime manager's overlayEnvVars(req.Env) step
	// overrides the in-code ROCmEnvVars baseline. See
	// backend.ResolveBackendROCmEnv for the precedence contract.
	if profileEnv, ok := backend.EnvFromProfile(profile); ok {
		env = appendCoreEnvVars(env, profileEnv)
	}

	if len(profile.UsableDeviceIndices) == 0 || vendor != backend.GPUVendorNVIDIA {
		return env
	}

	joined := strings.Join(profile.UsableDeviceIndices, ",")
	if value := configString(config, "cudaVisibleDevices"); value != "" {
		joined = value
	}
	env = appendOrReplaceEnv(env, EnvVar{Name: "CUDA_VISIBLE_DEVICES", Value: joined})
	env = appendOrReplaceEnv(env, EnvVar{Name: "NVIDIA_VISIBLE_DEVICES", Value: joined})
	return env
}

func appendCoreEnvVars(dst []EnvVar, src []corev1.EnvVar) []EnvVar {
	for _, item := range src {
		dst = appendOrReplaceEnv(dst, EnvVar{Name: item.Name, Value: item.Value})
	}
	return dst
}

func appendOrReplaceEnv(env []EnvVar, item EnvVar) []EnvVar {
	for i := range env {
		if env[i].Name == item.Name {
			env[i].Value = item.Value
			return env
		}
	}
	return append(env, item)
}

func configString(config map[string]any, key string) string {
	if len(config) == 0 {
		return ""
	}
	if value, ok := config[key].(string); ok {
		return value
	}
	return ""
}

func resolvedVendor(vendor backend.GPUVendor, profile *aiv1alpha2.GPUProfileSpec) backend.GPUVendor {
	if vendor == backend.GPUVendorAMD || vendor == backend.GPUVendorNVIDIA || vendor == backend.GPUVendorIntel || vendor == backend.GPUVendorCPU {
		return vendor
	}
	if profile != nil {
		return backend.GPUVendor(strings.ToLower(profile.Vendor))
	}
	return vendor
}

// ExtractModelFromSource strips the scheme prefix from a model source URI.
//
//	HF://org/model     -> org/model
//	ollama://model:tag -> model:tag
//	file:///path       -> /path
//	pvc://name/path    -> /path
func ExtractModelFromSource(source string) string {
	if strings.HasPrefix(source, "HF://") {
		return strings.TrimPrefix(source, "HF://")
	}
	if strings.HasPrefix(source, "ollama://") {
		return strings.TrimPrefix(source, "ollama://")
	}
	if strings.HasPrefix(source, "file://") {
		return strings.TrimPrefix(source, "file://")
	}
	if strings.HasPrefix(source, "pvc://") {
		parts := strings.SplitN(strings.TrimPrefix(source, "pvc://"), "/", 2)
		if len(parts) == 2 {
			return "/" + parts[1]
		}
	}
	return source
}

// RuntimeEndpoint represents a discovered runtime pod's API endpoint.
// Duplicated from controllers to avoid import cycles — the proxy cannot
// import the controllers package.
type RuntimeEndpoint struct {
	PodName  string
	PodIP    string
	Port     int32
	NodeName string
	GPUArch  string
	Ready    bool
}

// URL returns the HTTP URL for the runtime API.
func (e *RuntimeEndpoint) URL() string {
	return fmt.Sprintf("http://%s:%d", e.PodIP, e.Port)
}
