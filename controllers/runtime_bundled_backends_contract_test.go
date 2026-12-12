package controllers

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	aiv1alpha2 "github.com/flexinfer/flexinfer/api/v1alpha2"
	"github.com/flexinfer/flexinfer/backend"
	pkgrt "github.com/flexinfer/flexinfer/pkg/runtime"
)

// gfx1100RuntimeBundledBackends lists, for each certified gfx1100 runtime
// digest, the backends that image can launch as a process inside the runtime
// pod: a binary or server script the supervisor spawns (inferCommand and
// LlamaCppBackend.Command in internal/runtime/manager.go and backend/). The
// GPUProfile's spec.runtime.bundledBackends is the only thing the controller
// reads to decide in-pod versus a dedicated Deployment, and nothing checks it
// against the image, so a backend listed there that the pinned image lacks
// fails every load with "executable file not found". A repin that adds a
// backend lists it here with the digest.
var gfx1100RuntimeBundledBackends = map[string][]string{
	// rocm-gfx1100-serving-b8637f35: the vLLM 0.17 serving persona
	// (build/Dockerfile.runtime-serving), which omits llama.cpp and Ollama.
	"sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278": {backend.NameVLLM, backend.NameDiffusers, backend.NameSNAC},
	// The vLLM 0.32 stacked serving persona (build/Dockerfile.runtime-serving-v032)
	// and its two diffusers overlays: the supervisor, server-diffusers.py and
	// server-snac.py, no llama.cpp.
	"sha256:527e2714c163f3c284bcba7e168590e8cb8960e2b1cf247b00976bb7b8f30d0b": {backend.NameVLLM, backend.NameDiffusers, backend.NameSNAC},
	"sha256:a8d525e02c2106856a20768349b6708334eff1f5f53ecd849170fa134564a409": {backend.NameVLLM, backend.NameDiffusers, backend.NameSNAC},
	"sha256:c54cad123fd667bd82413e102e785348347148856b144d1fff1ef894901ab0c7": {backend.NameVLLM, backend.NameDiffusers, backend.NameSNAC},
	// c54cad12 plus llama.cpp b11847 in /opt/llamacpp/bin, on PATH
	// (build/Dockerfile.runtime-serving-v032-llamacpp-overlay).
	"sha256:8ec55bfa08e36c242b9ff765e0c40cec1c8106ee9ba99323dbc8d72fcc89560b": {backend.NameVLLM, backend.NameDiffusers, backend.NameSNAC, backend.NameLlamaCpp},
}

// TestGfx1100CertifiedRuntimesDeclareBundledBackends: every certified gfx1100
// runtime says which backends it carries, so a repin cannot skip the question.
func TestGfx1100CertifiedRuntimesDeclareBundledBackends(t *testing.T) {
	for digest := range gfx1100CertifiedRuntimes {
		if len(gfx1100RuntimeBundledBackends[digest]) == 0 {
			t.Errorf("certified gfx1100 runtime %s declares no bundled backends in gfx1100RuntimeBundledBackends", digest)
		}
	}
	for digest := range gfx1100RuntimeBundledBackends {
		if _, ok := gfx1100CertifiedRuntimes[digest]; !ok {
			t.Errorf("gfx1100RuntimeBundledBackends lists %s, which is not in gfx1100CertifiedRuntimes", digest)
		}
	}
}

// TestGfx1100GPUProfileBundlesOnlyWhatItsRuntimeCarries: the gfx1100
// GPUProfile's bundledBackends is explicit (an empty list means "any backend"
// for legacy profiles) and names only backends that the image it pins and
// every unparked gfx1100 runtime DaemonSet image carry. bundledBackends is per
// architecture, so it governs every gfx1100 node with a live runtime pod.
func TestGfx1100GPUProfileBundlesOnlyWhatItsRuntimeCarries(t *testing.T) {
	gpuProfile := loadGfx1100GPUProfile(t)
	bundled := gpuProfile.Spec.Runtime.BundledBackends
	if len(bundled) == 0 {
		t.Fatalf("gfx1100 GPUProfile spec.runtime.bundledBackends is empty, which lets every backend load in-pod")
	}
	images := map[string]string{
		"gfx1100 GPUProfile spec.runtime.image": gpuProfile.Spec.Runtime.Image,
	}
	values := loadRuntimePinValues(t)
	for _, p := range gfx1100RuntimeProfiles(t, values) {
		if !p.Parked {
			images["runtime profile "+p.Name] = p.Image
		}
	}
	for where, image := range images {
		digest := runtimeDigest(t, where, image)
		carried := gfx1100RuntimeBundledBackends[digest]
		for _, name := range bundled {
			if !slices.Contains(carried, strings.ToLower(strings.TrimSpace(name))) {
				t.Errorf("gfx1100 GPUProfile bundles %q, but %s pins %s, which carries only %v", name, where, digest, carried)
			}
		}
	}
}

// TestGfx1100LlamaCppLaneRuntimeEligibility pins what listing llamacpp in the
// gfx1100 GPUProfile's bundledBackends does to the XTX Orpheus twin: today it
// takes the dedicated Deployment path; with llamacpp bundled it loads in the
// runtime pod once its Local cache is staged; a Model that opts into its own
// image with dedicatedDeployment keeps the Deployment either way.
func TestGfx1100LlamaCppLaneRuntimeEligibility(t *testing.T) {
	live := loadGfx1100GPUProfile(t)
	orpheus := loadDeployModelManifest(t, filepath.Join("..", "deploy", "models", "orpheus-3b-7900xtx.yaml"))
	if orpheus.Spec.Backend != backend.NameLlamaCpp {
		t.Fatalf("orpheus-3b-7900xtx backend = %q, want %q", orpheus.Spec.Backend, backend.NameLlamaCpp)
	}
	orpheus.Status.Cache = &aiv1alpha2.CacheStatus{Strategy: "Local", Ready: true}

	bundlesLlamaCpp := slices.Contains(live.Spec.Runtime.BundledBackends, backend.NameLlamaCpp)
	ok, reason := pkgrt.DirectRuntimeLoadEligibility(orpheus, backend.NameLlamaCpp, &live.Spec)
	if ok != bundlesLlamaCpp {
		t.Fatalf("live profile (llamacpp bundled=%v): orpheus eligible = %v (%s)", bundlesLlamaCpp, ok, reason)
	}
	if !bundlesLlamaCpp && !strings.Contains(reason, `does not bundle backend "llamacpp"`) {
		t.Fatalf("live profile: orpheus ineligible for %q, want the bundledBackends reason", reason)
	}

	withLlamaCpp := live.Spec.DeepCopy()
	if !bundlesLlamaCpp {
		withLlamaCpp.Runtime.BundledBackends = append(withLlamaCpp.Runtime.BundledBackends, backend.NameLlamaCpp)
	}
	if ok, reason := pkgrt.DirectRuntimeLoadEligibility(orpheus, backend.NameLlamaCpp, withLlamaCpp); !ok {
		t.Fatalf("llamacpp bundled: orpheus not eligible: %s", reason)
	}

	staging := orpheus.DeepCopy()
	staging.Status.Cache.Ready = false
	if ok, _ := pkgrt.DirectRuntimeLoadEligibility(staging, backend.NameLlamaCpp, withLlamaCpp); ok {
		t.Fatalf("llamacpp bundled: orpheus eligible before its Local cache is staged")
	}

	dedicated := withDedicatedDeploymentConfig(t, orpheus, true)
	dedicated.Spec.Image = "registry.harbor.lan/flexinfer/llamacpp@sha256:" + strings.Repeat("0", 64)
	if ok, reason := pkgrt.DirectRuntimeLoadEligibility(dedicated, backend.NameLlamaCpp, withLlamaCpp); ok || !strings.Contains(reason, "dedicatedDeployment") {
		t.Fatalf("llamacpp bundled: dedicatedDeployment Model eligible = %v (%s), want the Deployment path", ok, reason)
	}
}
