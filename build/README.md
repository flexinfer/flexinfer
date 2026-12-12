# build/ — Image Build Map

Authoritative map of every Dockerfile in this directory: what builds it, what image it produces, and who consumes it. Update this table when adding or removing a Dockerfile.

Audit rule (CI greps are substring-prone — use exact match):

```bash
for f in build/Dockerfile.*; do b=$(basename "$f"); \
  grep -rqE "${b}[\"' ]|${b}\$" .gitlab-ci.yml .gitlab/ Makefile build/*.sh scripts/ || echo "ORPHAN: $b"; done
```

A file with no CI/Makefile/script reference is either an orphan (delete it) or an **off-CI manual recipe** (document it in the off-CI table below). Off-CI recipes build on the cluster BuildKit (`ci-build/buildkitd-central`) through `cluster-buildkit build ... --push` from `~/workspace/bin`; the Makefile's `BUILDX` defaults to it. A dropped port-forward cancels the build, so leave multi-hour compiles to their CI `publish_*` jobs. The from-source multi-arch builds (`build/build-torch-multiarch.sh`, `build/build-vllm-multiarch*.sh`) still use the `7900xtx` Docker engine: their working set is too large for the in-cluster BuildKit nodes, and the vLLM scripts `docker run` the result.

Build-node disk pressure is tracked in GitLab issue
[#35](https://gitlab.flexinfer.ai/services/flexinfer/-/issues/35). Before large
ROCm/CUDA rebuilds, run `scripts/check-build-node-disk.sh` and follow
[Docker build node disk management](../docs/dev/build-node-disk-management.md)
for BuildKit GC, pruning, alert thresholds, and free-space requirements. The
checked-in BuildKit GC profile is `build/buildkitd-gc.toml`; scheduled builder
cleanup should use `scripts/prune-build-node-disk.sh`.

## ⚠ The two-image vLLM trap

There are TWO separate vLLM image families. Bumping one does not fix the other:

| Image | Dockerfile | Built by | Used for |
|---|---|---|---|
| `flexinfer/vllm` (standalone) | `Dockerfile.vllm-gfx1100-qwen35-patched-nodiag` | CI `publish_vllm_rocm_gfx1100_qwen35_patched` | `backend: vllm` Models that get their own pod |
| `flexinfer/runtime` (DaemonSet) | `Dockerfile.runtime` (unified) / `Dockerfile.runtime-serving` (serving persona) | CI `publish_unified_rocm_gfx1100` / `publish_serving_rocm_gfx1100` (changes-gated, `.gitlab/ci/runtime-publish.yml`); `build/build-runtime.sh` is the off-CI fallback | In-process vLLM/transformers/diffusers/snac in the runtime DaemonSet. Pins are checked against Harbor by `scripts/check-runtime-pin-drift.py` (CI `runtime_pin_drift`, issue #74) |

## Go component images (CI `release` stage, `build_image` helper)

| Dockerfile | Image | Notes |
|---|---|---|
| `Dockerfile.manager.bin` | `flexinfer-controller` | Binary copied in; built by CI release job |
| `Dockerfile.agent.bin` | `flexinfer-agent` | " |
| `Dockerfile.sched.bin` | `flexinfer-scheduler` | " |
| `Dockerfile.bench.bin` | `flexinfer-bench` | " |
| `Dockerfile.proxy.bin` | `flexinfer-proxy` | " |
| `Dockerfile.flash-loader.bin` | `flexinfer-flash-loader` | " |
| `Dockerfile.model-tools` | `model-tools` | " |

The old from-source variants (`Dockerfile.agent`, `.proxy`, `.manager`, `.sched`, `.bench`, `.flash-loader`) were removed 2026-06-12 — the `.bin` variants are canonical.

## Runtime family

| Dockerfile | Built by | Image / consumer |
|---|---|---|
| `Dockerfile.runtime` | CI `publish_unified_rocm_gfx1100` (changes-gated, ~4 h) and `publish_gaming_rocm_gfx1100` (`INCLUDE_GAMING`); `build/build-runtime.sh <arch> --push` off-CI fallback | `flexinfer/runtime:rocm-gfx1100[-<sha>]` unified utility runtime (GPUProfile fallback surface) and `:rocm-gfx1100-gaming`; contract-checked by `scripts/check-runtime-patch-contracts.py` |
| `Dockerfile.runtime-serving` | CI `publish_serving_rocm_gfx1100` (changes-gated, ~3 h) | `flexinfer/runtime:rocm-gfx1100-serving[-<sha>]` — the persona `build/runtime.yaml` assigns to the managed DaemonSet lanes (promotion via `scripts/promote-runtime-digest.sh gfx1100-serving`) |
| `Dockerfile.runtime-serving-native-w4a16` | CI `publish_serving_rocm_gfx1100_native_w4a16` | `flexinfer/runtime:rocm-gfx1100-v032-native-w4a16[-<sha>]` — vLLM-from-source canary with the native RDNA3 W4A16 op; unpromotable by design (no Go runtime binary). The v0.23 build of this recipe (`…-v023-native-w4a16-037d0bc1`, digest `2e9652ed…`) is what promoted Models pin; its recipe was repointed to v0.26 in place, see issue #74 |
| `Dockerfile.runtime-serving-v032` | CI `publish_serving_rocm_gfx1100_v032` (changes-gated); `build/build-runtime.sh gfx1100-serving-v032` off-CI | `flexinfer/runtime:rocm-gfx1100-serving-v032[-<sha>]` — the stacked serving persona on vLLM 0.32: the native-W4A16 stack (same base, plugins and ISA check) plus the `flexinfer-runtime` supervisor, `server-diffusers.py` and `server-snac.py`, so a runtime DaemonSet can host the 0.32 text lanes. The vLLM stack is frozen: the overlay installs against a pre-overlay `pip list` snapshot as constraints, and `scripts/verify_runtime_serving_stack.py` re-checks it plus every spawn target at build time. Not promoted to any DaemonSet yet (issue #74 S2) |
| `Dockerfile.runtime-serving-v032-llamacpp-overlay` | CI `publish_runtime_rocm_gfx1100_llamacpp_overlay` (`.gitlab/ci/runtime-publish-llamacpp-gfx1100.yml`; changes-gated on master, manual on MRs and web/api pipelines) | `flexinfer/runtime:rocm-gfx1100-serving-v032-c54cad12-llamacpp-b11847[-<sha>]` — the live XTX runtime digest (`BASE`) plus llama.cpp b11847 for gfx1100 in `/opt/llamacpp/bin` (appended to `PATH`, `$ORIGIN` RUNPATH, no `LD_LIBRARY_PATH` change), built on the base's own ROCm 7.2.3 / Ubuntu 22.04. Every base file stays byte-identical; the base verifier is re-run. Lets llama.cpp lanes load in the gfx1100 runtime pod once a repin and `llamacpp` in the gfx1100 GPUProfile's `bundledBackends` land (window-gated); not pinned anywhere yet |
| `Dockerfile.runtime-serving-qwen4-nightly` | CI `publish_serving_rocm_gfx1100_qwen4_nightly` (changes-gated, `.gitlab/ci/runtime-publish-qwen4.yml`) | `flexinfer/runtime:rocm-gfx1100-qwen4-nightly[-<sha>]` — the Qwen4-35B-A3B kill-test image: an upstream vLLM nightly (ROCm 10.1, Python 3.14) pinned by digest and used as built, with no FlexInfer plugin and no Go runtime binary, so it is unpromotable by design. `scripts/verify_vllm_upstream_image.py` asserts gfx1100 device code, the RDNA3 operator and the `Qwen4MoeForConditionalGeneration` registry entry at build time. No lane, GPUProfile or `build/runtime.yaml` profile names it |
| `Dockerfile.runtime-gfx906` | CI (changes-gated job in `.gitlab-ci.yml`) | gfx906 runtime variant |
| `Dockerfile.runtime-torch-multiarch` | `build/build-torch-multiarch.sh` (off-CI, manual-only) | `flexinfer/torch:rocm6.3.4-multiarch` — one torch wheel carrying gfx906+gfx1100 device code |
| `Dockerfile.unified-gfx906` | CI `publish_unified_rocm_gfx906` | `flexinfer/runtime:unified-gfx906` — community PyTorch, replaces old per-task gfx906 images (incl. quantize via `USE_RUNTIME_FOR_QUANTIZE`) |
| `Dockerfile.runtime` with nvidia args (`build/runtime.yaml` profile `cuda-maxwell`) | No CI job | `flexinfer/runtime:cuda-maxwell`, never built and with no consumer: a recipe only. Maxwell runs dedicated pods ([gpu-compatibility.md](../docs/agents/gpu-compatibility.md#maxwell-runtime-posture-gtx-980-ti)). Before anyone builds it, it needs the Ivy Bridge flags `-DGGML_AVX2=OFF -DGGML_FMA=OFF -DGGML_BMI2=OFF`, which `Dockerfile.llamacpp-cuda-maxwell` already sets. Without them llama.cpp SIGILLs on the i7-3770K host. |

Promotion tooling (issue #74): `scripts/check-runtime-pin-drift.py` (CI `runtime_pin_drift`, advisory) compares every
pinned runtime digest with the newest immutable tag in Harbor; `scripts/propose-runtime-promotions.py` (CI
`runtime_promotion_proposals`, S4) turns that report into one Markdown proposal per trailing profile — the exact
`scripts/promote-runtime-digest.sh … --apply` command, rollback digest, consumers and dry-run diff — kept as pipeline
artifacts under `promotion-proposals/`. With `FLEXINFER_PROMOTE_MR_TOKEN` set (project access token, `api` +
`write_repository`; unset today) a schedule/master run also pushes `bot/promote-<profile>-<digest>` with the promotion
applied plus a `pending` matrix row and opens a Draft MR. Profiles with `promotion.require_prewarm` stay proposal-only
(`--apply` gates on the live prewarm pods). Merge stays human: run the profile's kill-test, flip the matrix row.

The drift report counts a digest as a build of its profile only when it carries the floating tag or
`<floating>-<commit sha>`, the tag the profile's CI job pushes. A digest tagged `<floating>-<anything else>`, such as
the hand-built `rocm-gfx906-humanizer-<sha>` overlay, is an **off-profile build**: it fails `--strict`, is listed under
`off_profile_builds` in the JSON, and the proposal for that profile opens with a warning, because promoting the CI
build would drop whatever the overlay added. The report also flags, without failing, a split pin: a GPUProfile
`spec.runtime.image` that differs from the runtime DaemonSet image for the same `gpuArch`. No Go code reads that
GPUProfile field today. `scripts/check-runtime-patch-contracts.py` (CI `runtime_patch_contracts`) holds the publish
jobs that hardcode their build args and `runtime.env` heredoc instead of calling `build-runtime.sh`
(`publish_runtime_rocm_gfx906`, `publish_unified_rocm_gfx1100`, `publish_serving_rocm_gfx1100`,
`publish_gaming_rocm_gfx1100`, `publish_serving_rocm_gfx1100_native_w4a16`,
`publish_serving_rocm_gfx1100_v032`) to `runtime.yaml`. It checks each value
against what `build-runtime.sh` would derive, where a profile-level `llamacpp_version`/`go_version`/`ollama_version`/
`ollama_go_version` overrides the top-level key, so a version bumped in only one file fails the lint stage.
Divergences that predate the check are listed in `KNOWN_PUBLISH_JOB_DIVERGENCES` and printed as warnings on every run.
Reconciling one fails the check until its entry is deleted.

## vLLM family

| Dockerfile | Built by | Image / consumer |
|---|---|---|
| `Dockerfile.vllm-gfx1100-qwen35-patched-nodiag` | CI `publish_vllm_rocm_gfx1100_qwen35_patched` | `flexinfer/vllm` standalone (see trap above) |
| `Dockerfile.vllm-rocm` | CI `publish_vllm_rocm` | `library/vllm-api:rocm-navi` |
| `Dockerfile.vllm-rocm-gfx1100` / `-fa` | CI `publish_vllm_rocm_gfx1100` / `_fa` | `library/vllm-api:rocm-gfx1100` (+ flash-attn variant) |
| `Dockerfile.vllm-rocm-gfx906` / `-fa` | CI `publish_vllm_rocm_gfx906` / `_fa` | gfx906 vllm-api (+ flash-attn variant) |
| `Dockerfile.vllm-rocm-multiarch` / `-serve` | `build/build-vllm-multiarch.sh` / `-serve.sh` (off-CI) | `flexinfer/vllm:rocm6.3.4-multiarch[-serve]` — unified gfx906+gfx1100; `-serve` digest pinned by gfx906 GPUProfile |
| `Dockerfile.vllm-nightly-rocm-gfx1100` | `make` target (`DOCKER_CONTEXT_GPU`) | nightly vLLM experiment image |
| `Dockerfile.vllm-omni-rocm-gfx1100` | `make` target | `flexinfer/vllm-omni:rocm-gfx1100` (GPUProfile ref) |

## Backend images

| Dockerfile | Built by | Image / consumer |
|---|---|---|
| `Dockerfile.llamacpp-rocm-gfx1100` | CI `publish_llamacpp_rocm_gfx1100` + `make` | gfx1100 llama.cpp server (`library/llamacpp:rocm-gfx1100-<release>`, Glimmer lane; b11847 on ROCm 7.2.3 since S5 2026-10-24) |
| `Dockerfile.llamacpp-vulkan-gfx1100` | off-CI (`cluster-buildkit build`, see the file header) | gfx1100 llama.cpp Vulkan/RADV probe (`library/llamacpp:vulkan-radv-<release>`), the A/B arm of `deploy/debug/qwen38-27b-gguf-spec-probe.yaml`; never pinned by a lane |
| `Dockerfile.llamacpp-rocm-gfx906` | CI `publish_llamacpp_rocm_gfx906` + `make` | gfx906 llama.cpp (`library/llamacpp:rocm-gfx906-patched-*`, hipMemGetInfo patch) |
| `Dockerfile.llamacpp-cuda-maxwell` | CI `publish_llamacpp_cuda_maxwell` + `make` | GTX 980 Ti (sm_52, no-AVX2 host) |
| `Dockerfile.ollama-cuda-maxwell` | CI `publish_ollama_maxwell` + `make` | `flexinfer/ollama:cuda-maxwell` |
| `Dockerfile.mlc-cuda` | CI `publish_mlcllm_cuda` | MLC-LLM CUDA |
| `Dockerfile.mlc-cuda-maxwell` | CI `publish_mlcllm_maxwell` + `make` | `flexinfer/mlc-llm:cuda-maxwell-*` |
| `Dockerfile.mlc-rocm` | CI `publish_mlcllm_rocm` | MLC-LLM ROCm (legacy) |
| `Dockerfile.mlc-rocm64-full` | CI `publish_mlcllm_rocm64` (manual) + `make` | `library/mlc-llm:rocm64-src` (from-source) |
| `Dockerfile.mlc-rocm64-gfx906` | `make` target | `flexinfer/mlc-llm:rocm64-gfx906` (GPUProfile ref) |
| `Dockerfile.comfyui-rocm-gfx1100` | CI `publish_comfyui_rocm_gfx1100` | `flexinfer/comfyui:rocm-gfx1100` (GPUProfile ref) |
| `Dockerfile.comfyui-rocm-gfx906` | CI `publish_comfyui_rocm_gfx906` | `flexinfer/comfyui:rocm-gfx906` (GPUProfile ref) |
| `Dockerfile.diffusers-cuda` | CI `publish_diffusers_cuda` + `make` | diffusers CUDA |
| `Dockerfile.diffusers-rocm` | CI `publish_diffusers_rocm_gfx1100` + `make` | `library/diffusers-api:rocm-*` / `flexinfer/diffusers:rocm-gfx1100` |
| `Dockerfile.diffusers-rocm-gfx906` | CI `publish_diffusers_rocm_gfx906` + `make` | `flexinfer/diffusers:rocm-gfx906` (GPUProfile ref) |

## Quantizer images

| Dockerfile | Built by | Image / consumer |
|---|---|---|
| `Dockerfile.quantizer-gptq` | CI `build_quantizer_gptq` | CUDA GPTQ quantizer (gptqmodel 7.x / torch 2.8 pin set — see MR !612) |
| `Dockerfile.quantizer-awq` | CI `build_quantizer_awq` | CUDA AWQ quantizer |
| `Dockerfile.quantizer-gguf` | CI `build_quantizer_gguf` | GGUF quantizer |

## Off-CI manual recipes (referenced images, no CI job — do NOT delete)

These look orphaned to a CI-only audit but are the only build recipes for images pinned by live config:

| Dockerfile | Image | Pinned by |
|---|---|---|
| `Dockerfile.pyannote-rocm-gfx906` | `flexinfer/pyannote-diarization@sha256:…` | `deploy/system/pyannote-diarization/deployment.yaml` (live voice stack) |
| `Dockerfile.runtime-gfx906-pyannote` | `flexinfer/runtime:rocm-gfx906-pyannote-<base12>` (a layer on the gfx906 runtime digest) | Nothing yet: the KT-DIAR window builds it (`.loom/32-iteration-plan-d5a-diarize-job-2026-11-01.md` W1); the `pyannote` backend is refused until `deploy/gpuprofiles/gfx906.yaml` certifies the digest |
| `Dockerfile.runtime-gfx906-llamacpp` | `flexinfer/runtime:rocm-gfx906-<base12>-llamacpp-<build>` (llama.cpp rebuilt on the ROCm 6.2 builder, layered on the gfx906 runtime digest) | Prewarm only (`deploy/system/values-k3s.yaml`, radeonvii-gfx906) until the S8 owner-window repin; its llama.cpp stage is a copy of stage 2 of `Dockerfile.runtime-gfx906`, so change both together |
| `Dockerfile.quantizer-gptq-rocm` | `flexinfer/quantizer:gptq-rocm-gfx1100` | `pkg/quantization/gpu_job.go` (`DefaultGPTQROCmImage`) + `deploy/system/values-k3s.yaml` |
| `Dockerfile.quantizer-awq-rocm` | `flexinfer/quantizer:awq-rocm-gfx1100` | `deploy/system/values-k3s.yaml` (`images.quantization.awq`) |
| `Dockerfile.mlc-rocm64-gfx1100` | `flexinfer/mlc-llm:rocm64-gfx1100` | `deploy/gpuprofiles/` |

## Removed 2026-06-12 (recoverable from git history)

`abliteration-overlay`, `ablitfix`, `mlc-rocm64-build`, `mlc-rocm64-hipblas`, `quantizer-gptq-rocm-gfx906` (superseded by `unified-gfx906`), `quantizer-overlay`, `runtime-patch` (patch wiring lives in `Dockerfile.runtime` now), `vllm-gfx1100-v018`, and the six from-source Go component Dockerfiles plus `comfyui-rocm`, `vllm-omni-rocm` (superseded base variants). Harbor tags built from them keep serving; the Dockerfiles are frozen in history at commit `3749d287^`.
