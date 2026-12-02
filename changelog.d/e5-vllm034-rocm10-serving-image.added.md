E5, the ROCm 10 canary: a vLLM 0.34.0 serving persona on upstream's ROCm 10 base
(`build/Dockerfile.runtime-serving-v034`, CI job `publish_serving_rocm_gfx1100_v034`, tags
`runtime:rocm-gfx1100-serving-v034[-<sha>]`) with the four plugins and their build verifiers, and a
version record at `/opt/flexinfer/stack-versions.txt`. No lane or GPUProfile uses it. plugin-common
0.9.0 accepts vLLM 0.34.0's scheduler for the prefill cap patch; the RDNA3 W4A16 plugin 0.1.2 allows
0.34.0, whose kernel source is unchanged. `spec.config.extensibleKVCache` renders 0.34's
`--[no-]enable-extensible-kv-cache` and is refused below `vllmVersion` 0.34.0.
