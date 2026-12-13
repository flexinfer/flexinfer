package backend

import (
	"fmt"
	"path"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// llamaCppImageRules defines the image resolution precedence for llama.cpp.
//
// AMD arch-specific rules are env-only (no built-in default) so they fall
// through to the AMD-generic image when no env override is set. The arch
// defaults now live in deploy/gpuprofiles/gfx1100.yaml, gfx906.yaml, and
// sm_52.yaml —
// callers that pass a GPUProfile through backend.ResolveBackendImage get the
// per-arch image from the profile, and only nodes without a profile fall back
// to this slice.
var llamaCppImageRules = []ImageRule{
	// AMD arch-specific (env-only; profile owns the default)
	{Vendor: GPUVendorAMD, ArchPrefix: "gfx110", EnvVar: "DEFAULT_LLAMA_CPP_IMAGE_GFX1100"},
	{Vendor: GPUVendorAMD, ArchPrefix: "gfx906", EnvVar: "DEFAULT_LLAMA_CPP_IMAGE_GFX906"},
	// AMD generic
	{Vendor: GPUVendorAMD, EnvVar: "DEFAULT_LLAMA_CPP_IMAGE_AMD", Default: "ghcr.io/ggml-org/llama.cpp:server-rocm"},
	// CPU-only
	{Vendor: GPUVendorCPU, EnvVar: "DEFAULT_LLAMA_CPP_IMAGE_CPU", Default: "ghcr.io/ggml-org/llama.cpp:server"},
	// NVIDIA Maxwell sub-arch (env-only; profile owns the default)
	{Vendor: GPUVendorNVIDIA, ArchPrefix: "sm_5", EnvVar: "DEFAULT_LLAMA_CPP_IMAGE_MAXWELL"},
	// NVIDIA/global default
	{EnvVar: "DEFAULT_LLAMA_CPP_IMAGE", Default: "ghcr.io/ggml-org/llama.cpp:server-cuda"},
}

// LlamaCppBackend implements the Backend interface for llama.cpp.
// llama.cpp provides efficient LLM inference for GGUF models.
type LlamaCppBackend struct {
	BaseBackend
}

func init() {
	MustRegister(&LlamaCppBackend{})
}

func (b *LlamaCppBackend) Name() string {
	return NameLlamaCpp
}

func (b *LlamaCppBackend) Aliases() []string {
	return []string{"llama.cpp", "llama-cpp", "llama_cpp"}
}

func (b *LlamaCppBackend) Image(gpuVendor GPUVendor, gpuArch string) string {
	return ResolveImage(llamaCppImageRules, gpuVendor, gpuArch)
}

func (b *LlamaCppBackend) Port() int32 {
	return PortLlamaCpp
}

// Command returns the llama-server binary path.
// Required for custom images that use tini as entrypoint (e.g., Harbor ROCm builds).
func (b *LlamaCppBackend) Command() []string {
	return []string{"/opt/src/llama.cpp/build/bin/llama-server"}
}

// CommandForImage adjusts the container command to the resolved image layout.
//
// The custom Harbor builds use tini as their entrypoint and need the explicit
// llama-server binary path (see Command). The public upstream images
// (ghcr.io/ggml-org/llama.cpp:server*, and the legacy ggerganov path) already
// launch llama-server via their own entrypoint at /app/llama-server — which is
// NOT on PATH and NOT at /opt/src — so forcing Command on them would fail the
// container with "no such file or directory". For those images we return nil to
// fall back to the image's own entrypoint.
//
// Unlike the runtime DaemonSet subprocess path (which has a PATH-resolution
// fallback via resolveExecutable), the dedicated-Deployment path sets Command
// verbatim, so this image-aware selection is what keeps a plain CPU/CUDA
// llamacpp Model with no spec.image runnable.
func (b *LlamaCppBackend) CommandForImage(image string) []string {
	if isUpstreamLlamaCppImage(image) {
		return nil
	}
	return b.Command()
}

// isUpstreamLlamaCppImage reports whether the image is a public upstream
// llama.cpp server image whose own entrypoint already launches llama-server.
// Covers the current ggml-org repository and the legacy ggerganov path it was
// renamed from. Custom builds (e.g. registry.harbor.lan/...) return false and
// keep the explicit binary-path command.
func isUpstreamLlamaCppImage(image string) bool {
	return strings.Contains(image, "ggml-org/llama.cpp") ||
		strings.Contains(image, "ggerganov/llama.cpp")
}

func (b *LlamaCppBackend) Args(spec *ModelSpec) []string {
	port := spec.ConfigInt("port", int(b.Port()))
	args := []string{
		"--host", "0.0.0.0",
		"--port", fmt.Sprintf("%d", port),
	}

	// Model path
	if modelPath := llamaCppModelPath(spec); modelPath != "" {
		args = append(args, "--model", modelPath)
	} else if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}

	// Context size
	if ctxSize := spec.ConfigInt("contextSize", 0); ctxSize > 0 {
		args = append(args, "--ctx-size", fmt.Sprintf("%d", ctxSize))
	}

	// Number of GPU layers - handle CPU-only mode
	if spec.GPUVendor == GPUVendorCPU {
		// CPU-only inference: no GPU layers
		args = append(args, "--n-gpu-layers", "0")
	} else if nGPU := spec.ConfigInt("nGPULayers", 0); nGPU > 0 {
		args = append(args, "--n-gpu-layers", fmt.Sprintf("%d", nGPU))
	} else {
		// Default to using all layers on GPU
		args = append(args, "--n-gpu-layers", fmt.Sprintf("%d", DefaultGPULayersAll))
	}

	// Batch size
	if batchSize := spec.ConfigInt("batchSize", 0); batchSize > 0 {
		args = append(args, "--batch-size", fmt.Sprintf("%d", batchSize))
	}

	// Number of threads - important for CPU inference
	if threads := spec.ConfigInt("threads", 0); threads > 0 {
		args = append(args, "--threads", fmt.Sprintf("%d", threads))
	}

	// Flash attention is tri-state. Every pinned build (b8173 and later, plus
	// rocm-gfx906-patched-v3 at e8e2616) defaults to --flash-attn auto, which
	// enables FA wherever the device supports it, gfx906 and CPU included. So
	// flashAttention: false must pass "off" rather than omit the flag; leaving
	// the key unset keeps auto. "on" stays GPU-only as before.
	if flashAttention, ok := spec.ConfigOptionalBool("flashAttention"); ok {
		if !flashAttention {
			args = append(args, "--flash-attn", "off")
		} else if spec.GPUVendor != GPUVendorCPU {
			args = append(args, "--flash-attn", "on")
		}
	}

	// Tensor placement overrides (-ot, e.g. per_layer_token_embd=CPU). llama.cpp
	// splits one value on commas, so a list renders as a single comma-joined flag.
	if overrides := llamaCppConfigList(spec, "overrideTensor"); len(overrides) > 0 {
		args = append(args, "--override-tensor", strings.Join(overrides, ","))
	}

	// Load and lazy-read modes (Qwen4 keeps its per-layer embedding table on the
	// host and reads its rows from disk on demand: loadMode mmap, lazyMode on).
	if loadMode := strings.TrimSpace(spec.ConfigString("loadMode", "")); loadMode != "" {
		args = append(args, "--load-mode", loadMode)
	}
	if lazyMode, ok := llamaCppOnOffAuto(spec, "lazyMode"); ok {
		args = append(args, "--lazy-mode", lazyMode)
	}

	// Multimodal projection file for vision models (e.g., LLaVA, Qwen-VL)
	if mmproj := spec.ConfigString("mmproj", ""); mmproj != "" {
		args = append(args, "--mmproj", mmproj)
	}

	// Extra GGUF files of the model (--ple, an alias of --shard), such as a
	// separately shipped per-layer embedding (n-gram) table. Relative paths
	// resolve against the model's cache directory, like ggufFile.
	if ple := llamaCppPLEFiles(spec); len(ple) > 0 {
		args = append(args, "--ple", strings.Join(ple, ","))
	}

	// Chat template (e.g., chatml, llama2, etc.)
	if chatTemplate := spec.ConfigString("chatTemplate", ""); chatTemplate != "" {
		args = append(args, "--chat-template", chatTemplate)
	}

	// Jinja template engine (required for tool/function calling support)
	if spec.ConfigBool("jinja", false) {
		args = append(args, "--jinja")
	}

	// Explicit device selection (useful on multi-GPU nodes). llama-server
	// takes device names as --list-devices prints them (ROCm0, CUDA0,
	// Vulkan0), never an index, so only spec.config.device is passed.
	//
	// gpuDeviceOrdinal is not a fallback here. It pins the card through the
	// visibility env (DeviceIsolationEnvVars), after which the process sees
	// one device and needs no --device. Passing the ordinal broke the first
	// llama.cpp load in a gfx1100 runtime pod (2026-12-13): the load payload
	// fills gpuDeviceOrdinal "0" from the GPUProfile's usableDeviceIndices and
	// b11847 exited with `invalid device: 0`.
	if device := spec.ConfigString("device", ""); device != "" {
		args = append(args, "--device", device)
	}

	// Parallel requests
	if parallel := spec.ConfigInt("parallel", 0); parallel > 0 {
		args = append(args, "--parallel", fmt.Sprintf("%d", parallel))
	}

	// Restart-persistent KV slot snapshots. Controller validation requires the
	// selected GPU/backend image to carry a matching hardware certificate before
	// this opt-in reaches a workload.
	if slotSavePath := strings.TrimSpace(spec.ConfigString("slotSavePath", "")); slotSavePath != "" {
		args = append(args, "--slot-save-path", slotSavePath)
	}

	// Local speculative decoding. Keep this opt-in: b8173 ngram-simple is proven
	// on gfx906 but can finish up to one final draft batch short of max_tokens.
	// The draft window's flag names depend on the image's llama.cpp build; see
	// llamaCppDraftWindowFlags.
	if specType := strings.TrimSpace(spec.ConfigString("specType", "")); specType != "" {
		args = append(args, "--spec-type", specType)
	}
	if maxFlag, minFlag, ok := llamaCppDraftWindowFlags(spec); ok {
		if draftMax, set := configOptionalInt(spec, "draftMax"); set {
			args = append(args, maxFlag, fmt.Sprintf("%d", draftMax))
		}
		if draftMin, set := configOptionalInt(spec, "draftMin"); set {
			args = append(args, minFlag, fmt.Sprintf("%d", draftMin))
		}
	}

	// KV cache quantization (for memory efficiency)
	if cacheTypeK := spec.ConfigString("cacheTypeK", ""); cacheTypeK != "" {
		args = append(args, "--cache-type-k", cacheTypeK)
	}
	if cacheTypeV := spec.ConfigString("cacheTypeV", ""); cacheTypeV != "" {
		args = append(args, "--cache-type-v", cacheTypeV)
	}

	// Ubatch size for better throughput
	if ubatchSize := spec.ConfigInt("ubatchSize", 0); ubatchSize > 0 {
		args = append(args, "--ubatch-size", fmt.Sprintf("%d", ubatchSize))
	}

	// Thinking/reasoning output format for OpenAI-compatible responses.
	if reasoningFormat := spec.ConfigString("reasoningFormat", ""); reasoningFormat != "" {
		args = append(args, "--reasoning-format", reasoningFormat)
	}
	if reasoningBudget, ok := configOptionalInt(spec, "reasoningBudget"); ok {
		args = append(args, "--reasoning-budget", fmt.Sprintf("%d", reasoningBudget))
	}
	// Whether the chat template thinks at all (on|off|auto), separate from how
	// the thoughts are returned (reasoningFormat) and how long they may run.
	if reasoning, ok := llamaCppOnOffAuto(spec, "reasoning"); ok {
		args = append(args, "--reasoning", reasoning)
	}

	// Embedding mode (required for /v1/embeddings endpoint)
	if spec.ConfigBool("embedding", false) {
		args = append(args, "--embeddings")
	}

	// Embedding pooling type (llama-server --pooling: none|mean|cls|last|rank).
	// Required for embedding models whose GGUF defaults to pooling 'none'
	// (token-level), which the OpenAI-compatible /v1/embeddings endpoint rejects
	// ("Pooling type 'none' is not OAI compatible"). gte-Qwen2 needs 'last';
	// bge models bake a compatible pooling head into the GGUF and need no override.
	if pooling := spec.ConfigString("pooling", ""); pooling != "" {
		args = append(args, "--pooling", pooling)
	}

	// Reranking mode (required for /v1/rerank endpoint). Mutually exclusive with
	// --embeddings in llama-server (both set the pooling head); reranking implies
	// pooling type RANK. Kill-test 2026-06-03 PASS: bge-reranker-v2-m3 GGUF
	// GPU-resident on gfx906, /v1/rerank returns correct cohere-style scores
	// (60-validation-matrix.md "S1.3 kill-test").
	if spec.ConfigBool("reranking", false) {
		args = append(args, "--reranking")
	}

	// Enable metrics endpoint
	if spec.ConfigBool("metrics", false) {
		args = append(args, "--metrics")
	}

	// Disable llama.cpp's auto-fit sizing. Some ROCm paths can still query
	// device memory during model load, so broken devices may also need to be
	// hidden with HIP_VISIBLE_DEVICES/ROCR_VISIBLE_DEVICES.
	if spec.ConfigBool("fitOff", false) {
		args = append(args, "-fit", "off")
	}

	return args
}

func llamaCppModelPath(spec *ModelSpec) string {
	if spec == nil || spec.ModelPath == "" {
		return ""
	}
	modelPath := spec.ModelPath
	ggufFile := strings.TrimLeft(strings.TrimSpace(spec.ConfigString("ggufFile", "")), "/")
	if ggufFile == "" {
		ggufFile = strings.TrimLeft(strings.TrimSpace(spec.ConfigString("modelFile", "")), "/")
	}
	if ggufFile == "" || strings.Contains(ggufFile, "..") || path.Base(modelPath) == path.Base(ggufFile) {
		return modelPath
	}
	if strings.HasSuffix(strings.ToLower(path.Base(modelPath)), ".gguf") {
		return modelPath
	}
	return path.Join(modelPath, ggufFile)
}

// llamaCppConfigList reads a key given as a YAML list, a comma-separated
// string, or both, and returns its trimmed non-empty items.
func llamaCppConfigList(spec *ModelSpec, key string) []string {
	var out []string
	for _, item := range spec.ConfigStringSlice(key) {
		for _, part := range strings.Split(item, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// llamaCppOnOffAuto reads an on|off|auto key. YAML 1.1 decodes a bare on/off
// as a boolean, so true and false are accepted as on and off.
func llamaCppOnOffAuto(spec *ModelSpec, key string) (string, bool) {
	if spec.Config == nil {
		return "", false
	}
	switch v := spec.Config[key].(type) {
	case bool:
		if v {
			return "on", true
		}
		return "off", true
	case string:
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			return v, true
		}
	}
	return "", false
}

// llamaCppPLEFiles returns config.ple with each relative path joined to the
// directory that holds the model (spec.ModelPath, or its parent when it names
// a .gguf file). Absolute paths, and every path when no ModelPath is known,
// pass through unchanged.
func llamaCppPLEFiles(spec *ModelSpec) []string {
	files := llamaCppConfigList(spec, "ple")
	if len(files) == 0 || spec.ModelPath == "" {
		return files
	}
	dir := spec.ModelPath
	if strings.HasSuffix(strings.ToLower(path.Base(dir)), ".gguf") {
		dir = path.Dir(dir)
	}
	for i, file := range files {
		if !strings.HasPrefix(file, "/") {
			files[i] = path.Join(dir, file)
		}
	}
	return files
}

func (b *LlamaCppBackend) Env(spec *ModelSpec) []corev1.EnvVar {
	var env []corev1.EnvVar

	// Add ROCm environment for AMD GPUs.
	// llama.cpp uses HIP directly (not PyTorch), so PYTORCH_* vars are
	// irrelevant but harmless. ROCmEnvVars handles per-arch differences
	// (gfx906 gets HSA_ENABLE_SDMA=0 instead of gfx1100 HSA override).
	if spec.GPUVendor == GPUVendorAMD {
		env = append(env, ROCmEnvVars(spec.GPUArch)...)
		env = append(env, DeviceIsolationEnvVars(spec)...)
	}

	return env
}

// LlamaCppSpecDraftFlagsSinceBuild is the llama.cpp build (b8955, released
// 2026-04-28) that replaced --draft-max/--draft-min with per-type spellings in
// one commit: draft-model spec types take --spec-draft-n-max/--spec-draft-n-min
// (defaults 3/0), and the n-gram types are sized by their own --spec-ngram-*
// flags. From that build on the old names abort llama-server at startup.
const LlamaCppSpecDraftFlagsSinceBuild = 8955

// llamaCppDraftWindowFlags returns the flags that carry config.draftMax and
// config.draftMin for this Model's image, or ok=false when its spec type has
// no such window there.
//
// Spec types prefixed "draft-" (draft-mtp) exist only from b8955 on, so they
// always get the new spelling. Otherwise config.llamacppBuild (the image's
// llama.cpp build number, e.g. 11847) selects it: a b8955+ build gives the
// draft-model spelling, except for the n-gram types, whose window moved to
// --spec-ngram-* and is not rendered from these keys. An unset build keeps the
// pre-b8955 spelling that the certified gfx906 b8173 ngram-simple envelope uses.
func llamaCppDraftWindowFlags(spec *ModelSpec) (maxFlag, minFlag string, ok bool) {
	specType := strings.TrimSpace(spec.ConfigString("specType", ""))
	build, hasBuild := configOptionalInt(spec, "llamacppBuild")
	modern := strings.HasPrefix(specType, "draft-") || (hasBuild && build >= LlamaCppSpecDraftFlagsSinceBuild)
	switch {
	case !modern:
		return "--draft-max", "--draft-min", true
	case strings.HasPrefix(specType, "ngram-"):
		return "", "", false
	default:
		return "--spec-draft-n-max", "--spec-draft-n-min", true
	}
}

func configOptionalInt(spec *ModelSpec, key string) (int, bool) {
	if spec.Config == nil {
		return 0, false
	}
	raw, ok := spec.Config[key]
	if !ok {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func (b *LlamaCppBackend) ReadinessProbe() *corev1.Probe {
	return HTTPReadinessProbe("/health", 8080, 10, 10, 5)
}

func (b *LlamaCppBackend) StartupTimeout() time.Duration {
	return 60 * time.Second
}

// SupportsGPUVendor returns true for NVIDIA, AMD, and CPU-only inference.
// llama.cpp is unique in supporting efficient CPU-only inference.
func (b *LlamaCppBackend) SupportsGPUVendor(vendor GPUVendor) bool {
	return vendor == GPUVendorNVIDIA || vendor == GPUVendorAMD || vendor == GPUVendorCPU
}

// SupportedQuantFormats returns GGUF — the native format for llama.cpp.
func (b *LlamaCppBackend) SupportedQuantFormats() []string {
	return []string{"GGUF"}
}
