---
title: CPU-Only Backend Guide
description: Running inference on CPU with llama.cpp (GGUF).
---

# CPU-Only Backend Guide

FlexInfer supports CPU-only inference via the `llamacpp` backend. This is useful for:

- Nodes without GPUs (dev boxes, CI runners, edge nodes)
- Small models (1-3B) and testing
- Low-cost, higher-latency workloads (batch jobs, background tasks)

## Quick Start (v1alpha2)

This example downloads a GGUF repo from HuggingFace to a cache PVC and runs llama.cpp on CPU.

```yaml
apiVersion: ai.flexinfer/v1alpha2
kind: Model
metadata:
  name: tinyllama-cpu
spec:
  backend: llamacpp
  source: HF://TheBloke/TinyLlama-1.1B-Chat-v1.0-GGUF
  gpu:
    vendor: cpu
  config:
    # Required for HF:// sources with llama.cpp:
    # pick a .gguf file inside the repo downloaded to /models/<modelName>/...
    ggufFile: tinyllama-1.1b-chat-v1.0.Q4_K_M.gguf
    threads: 4
    contextSize: 2048
    batchSize: 256
  resources:
    requests:
      cpu: "2"
      memory: 4Gi
    limits:
      cpu: "4"
      memory: 8Gi
  serverless:
    idleTimeout: 10m
```

Notes:

- For `spec.gpu.vendor: cpu`, omit `spec.gpu.count` (it is rejected by CRD validation).
- Many clusters taint GPU nodes with `dedicated=gpu:NoSchedule`. FlexInfer only adds that toleration when GPUs are requested, so CPU models will naturally avoid dedicated GPU nodes.

## Sources And File Paths

llama.cpp needs a **GGUF file path**.

Supported patterns:

- `HF://org/repo` with `spec.config.ggufFile: <file>.gguf`
  - FlexInfer downloads the repo to `/models/<modelName>/` and passes `/models/<modelName>/<ggufFile>` to llama.cpp.
  - For llama.cpp, FlexInfer now defaults to selective HF prefetch and downloads only the configured GGUF (and optional relative `mmproj`) instead of the full repo.
  - Advanced options: `spec.config.hfAllowPatterns`, `spec.config.hfIgnorePatterns`, `spec.config.hfRevision`.
- `pvc://pvc-name/path/to/model.gguf`
  - FlexInfer mounts the PVC at `/models` and passes `/models/path/to/model.gguf` to llama.cpp.
- `file:///absolute/path/to/model.gguf`
  - Use a path that is not hidden by the `/models` volume mount (for example, a file baked into a custom image under `/opt/models/...`).

## Performance Expectations

CPU inference is typically **10-50x slower** than modern GPUs. Real performance depends on:

- Model size and quantization (prefer Q4/Q5 GGUF for CPU)
- CPU ISA (AVX2 is a practical baseline; AVX512 helps)
- Memory bandwidth
- Threading configuration

## llama.cpp Config Keys (v1alpha2)

`spec.config` is passed through to the backend plugin. For llama.cpp, the following keys are supported:

- `ggufFile` (string): Required for `HF://` sources. A `.gguf` filename within the repo.
- `contextSize` (int): `--ctx-size`
- `batchSize` (int): `--batch-size`
- `threads` (int): `--threads` (set to physical cores, not hyperthreads)
- `parallel` (int): `--parallel`
- `nGPULayers` (int): `--n-gpu-layers` (ignored when `gpu.vendor: cpu`, which forces `0`)
- `flashAttention` (bool): `true` passes `--flash-attn on` (not on `gpu.vendor: cpu`), `false` passes `--flash-attn off` on every vendor, and leaving it unset keeps llama.cpp's default `auto`, which turns FA on wherever the device supports it (gfx906 and CPU included)
- `cacheTypeK` / `cacheTypeV` (string): `--cache-type-k` / `--cache-type-v`
- `ubatchSize` (int): `--ubatch-size`
- `metrics` (bool): `--metrics`
- `chatTemplate` (string): `--chat-template`
- `mmproj` (string): `--mmproj` (multimodal projection file)
- `reasoningFormat` (string): `--reasoning-format` (`none`, `deepseek`, `deepseek-legacy`)
- `reasoningBudget` (int): `--reasoning-budget` (`-1` or `0` in current llama-server builds)
- `reasoning` (string): `--reasoning` (`on`, `off`, `auto`): whether the chat template thinks at all, separate from `reasoningFormat` and `reasoningBudget`. A bare YAML `on`/`off` decodes as a boolean and is rendered as `on`/`off`
- `overrideTensor` (list or comma-separated string): `--override-tensor` (`-ot`), `<tensor name regex>=<buffer type>` items such as `per_layer_token_embd=CPU`, joined into one comma-separated flag (llama.cpp splits the value on commas, so a pattern cannot contain one)
- `loadMode` (string): `--load-mode` (`auto`, `none`, `mmap`, `mlock`, `mmap+mlock`, `dio`)
- `lazyMode` (string): `--lazy-mode` (`on`, `off`, `auto`): read large tensors such as per-layer embeddings from disk on demand (`on` needs mmap). Booleans render as `on`/`off`, as for `reasoning`
- `ple` (list or comma-separated string): `--ple` (an alias of `--shard`), extra GGUF files of the model such as a separately shipped per-layer embedding table. Relative paths resolve against the model's cache directory like `ggufFile` and are added to the `HF://` download and to the files the cache stage requires; absolute paths are passed as given and not downloaded
- `device` (string): `--device`, a device name as `llama-server --list-devices` prints it (for example `ROCm0`), not an index
- `hipVisibleDevices` / `rocrVisibleDevices` (string): AMD device pinning env vars
- `gpuDeviceOrdinal` (string): sets `GPU_DEVICE_ORDINAL`, and the visibility env vars when neither is set; it is never passed as `--device`

`reasoning`, `overrideTensor`, `loadMode`, `lazyMode` and `ple` render only when set. `--override-tensor`, `--load-mode`, `--lazy-mode` and `--reasoning` exist in llama.cpp b11847 and b13034. `--ple`/`--shard` exists in b13034 but not in b11847, where llama-server aborts on it, so set `ple` only on a b13034 or newer image. The controller does not check the image's build for these keys.
