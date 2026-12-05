Qwen4-35B-A3B kill-test image for gfx1100: an upstream vLLM nightly (ROCm 10.1), pinned by digest and
used as built (`build/Dockerfile.runtime-serving-qwen4-nightly`, CI job
`publish_serving_rocm_gfx1100_qwen4_nightly`, tags `runtime:rocm-gfx1100-qwen4-nightly[-<sha>]`). It
carries no FlexInfer plugin and no runtime supervisor; no lane or GPUProfile uses it.
`build/scripts/verify_vllm_upstream_image.py` fails the build unless the wheel has gfx1100 device code
in every bundle not compiled for another GPU family only, the RDNA3 W4A16 operator, and
`Qwen4MoeForConditionalGeneration` in vLLM's model registry.
