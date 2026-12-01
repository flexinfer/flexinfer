package backend

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// SNACBackend runs the bundled SNAC waveform decoder inside flexinfer-runtime.
type SNACBackend struct {
	BaseBackend
}

func init() {
	MustRegister(&SNACBackend{})
}

func (b *SNACBackend) Name() string {
	return NameSNAC
}

func (b *SNACBackend) Image(GPUVendor, string) string {
	// SNAC is a subprocess in the unified runtime image, not a standalone image.
	return ""
}

func (b *SNACBackend) Port() int32 {
	return PortSNAC
}

func (b *SNACBackend) Args(*ModelSpec) []string {
	return nil
}

func (b *SNACBackend) Env(spec *ModelSpec) []corev1.EnvVar {
	modelID := spec.Model
	if modelID == "" {
		modelID = "hubertsiuzdak/snac_24khz"
	}
	port := spec.ConfigInt("port", int(b.Port()))
	env := []corev1.EnvVar{
		{Name: "SNAC_MODEL_ID", Value: modelID},
		{Name: "PORT", Value: fmt.Sprintf("%d", port)},
	}
	if spec.GPUVendor == GPUVendorAMD {
		env = append(env, ROCmEnvVars(spec.GPUArch)...)
		env = append(env, DeviceIsolationEnvVars(spec)...)
	}
	return env
}

// SupportsGPUVendor includes CPU. The decoder is 13M parameters:
// server-snac.py falls back to CPU when no device is visible, and with two or
// more threads it decodes several times faster than real time (matrix row
// gfx906-tts-stream-2026-12-01), so a speech pipeline's decode lane can run
// without a GPU slot or compute queues. A CPU Model names its image and the
// server command itself (spec.image, spec.config.command) and sets its thread
// count with spec.config.env OMP_NUM_THREADS.
func (b *SNACBackend) SupportsGPUVendor(vendor GPUVendor) bool {
	return vendor == GPUVendorCPU || vendor == GPUVendorAMD || vendor == GPUVendorNVIDIA
}

func (b *SNACBackend) ReadinessProbe() *corev1.Probe {
	return HTTPReadinessProbe("/health", PortSNAC, 0, 5, 3)
}

func (b *SNACBackend) StartupProbe() *corev1.Probe {
	return HTTPStartupProbe("/health", PortSNAC, b.StartupTimeout())
}

func (b *SNACBackend) StartupTimeout() time.Duration {
	return 5 * time.Minute
}

func (b *SNACBackend) NeedsVolume() bool {
	return false
}

func (b *SNACBackend) DefaultIdleTimeout() time.Duration {
	return 5 * time.Minute
}
