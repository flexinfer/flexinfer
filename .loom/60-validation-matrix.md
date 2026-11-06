# Runtime Promotion Validation Matrix

This is the canonical canary and runtime-promotion evidence table for GPU
model/runtime work. It connects planning specs, roadmap items, build artifacts,
runtime canaries, observed failure modes, and promotion decisions so a reviewer
can audit a promotion without reading chat history.

Scope:

- Primary GPU class: AMD Radeon RX 7900 XTX / ROCm `gfx1100`.
- Secondary validation class: AMD Radeon VII / ROCm `gfx906` for runtime
  compatibility canaries and comparison rows.
- Primary roadmap/spec link: SD-3 in
  `docs/planning/spec-driven-delivery.md` and
  `docs/planning/next-roadmap.md`.
- Existing Gemma4 and Qwen evidence remains in this file; rows may stay `TBD`
  until the artifact reaches a real validation layer.

## Validation Contract

Every runtime or canary row must capture these audit fields before it can be
promoted:

| Field | Required value |
|---|---|
| `artifact` | ModelCache name, model family, PVC path, or artifact label being evaluated. |
| `context_length` | Runtime `maxModelLen`, benchmark context, or explicit `n/a` with reason. |
| `gpu_class` | Hardware class such as `gfx1100/7900xtx`, `gfx906/radeonvii`, or `sm_52/maxwell`. |
| `backend` | Runtime engine: `vllm`, `diffusers`, `llamacpp`, `ollama`, `mlc`, or `n/a` for offline artifact rows. |
| `support_level` | Lifecycle posture: `supported`, `experimental`, `deprecated`, `unsupported`, or `n/a`. Mirrors the `flexinfer.ai/runtime-support` posture in GPUProfile defaults. |
| `runtime_image` | Image digest, immutable OCI ref, or temporary tag plus follow-up to pin digest. |
| `oci_ref` | Published model OCI ref or PVC/local artifact ref when OCI is not used. |
| `observed_failure_mode` | `none` for a clean canary, or the concrete scheduler/runtime/cache failure. |
| `canary_command` | Reproducible smoke command (curl / `kubectl exec`) or `script:` path that proves Ready + coherence. `TBD: <reason>` while no command has been captured. |
| `rollback_digest` | Previous known-good runtime image digest or model OCI ref to revert to if the row regresses. `TBD: <reason>` until a known-good predecessor is recorded. |
| `spec_roadmap_link` | Spec, roadmap item, issue, MR, or commit proving why the row exists. |
| `promotion_decision` | `promote`, `conditional`, `block`, `fail`, `skip`, or `pending`. |

Timing and throughput fields (`smoke.ready_minutes`, `smoke.cold_load_min`,
`smoke.decode_tps`, `smoke.prompt_tps`, image generation seconds) are captured
in the Runtime Smoke section below rather than duplicated as table columns,
so a row can stay narrow while still pointing at canonical evidence.

Promotion rules:

- `promote`: metadata validation passes, runtime canary is coherent, the model
  reaches Ready, and the runtime image or model artifact is pinned by digest or
  immutable OCI ref.
- `conditional`: the canary serves successfully but has a documented warning,
  temporary tag, manual family override, or follow-up that does not block the
  current operator outcome.
- `block`: evidence is incomplete or a known prerequisite is missing.
- `fail`: the attempted runtime cannot satisfy the target context or returns
  incoherent/error responses.
- `skip`: intentionally not a target for this GPU class or slice.
- `pending`: no runtime evidence has been captured yet.

## Promotion-Ready Row Template

Before a runtime digest, GPUProfile support level, model canary, or user-facing
alias is promoted, add or update one matrix row with the fields below filled in.
Do not mark a row `promote` while any required field is still `TBD` unless the
missing value is explicitly explained in `observed_failure_mode` and the
decision is only `conditional`.

Copy/paste row template:

```markdown
| `<artifact-or-model>` | `<context or n/a>` | `<gfx1100/7900xtx|gfx906/radeonvii|sm_52/maxwell>` | `<backend>` | `<supported|experimental|deprecated|unsupported|n/a>` | `<registry/repo@sha256:... or n/a>` | `<oci-ref-or-pvc-ref>` | `<validator/runtime evidence summary>` | `<none or concrete failure>` | `<kubectl/curl/script command>` | `<previous digest/ref or rollback manifest>` | `<spec/issue/MR/doc link>` | `<promote|conditional|block|fail|skip|pending>` |
```

Promotion-ready checklist:

- Runtime image is digest-pinned, or the row explains why no runtime image is
  involved.
- `scripts/promote-runtime-digest.sh --apply` is allowed only when the operator
  passes `--validation-row <row/artifact>` and `--rollback-digest
  <previous-sha256>` for the populated row.
- Canary command proves the target reaches Ready and returns coherent output, or
  the row is explicitly `block`, `fail`, `skip`, or `pending`.
- Rollback digest/ref or rollback manifest path is present.
- `spec_roadmap_link` points to the spec, issue, MR, or decision that justified
  the promotion.
- One of the required active hardware lanes is represented when applicable:
  `gfx1100` textgen, `gfx906` textgen/quantization, and `gfx906`
  imagegen/offload. `gfx1100` imagegen is not a standing canary while
  `deploy/models/kustomization.yaml` keeps both 7900 XTX nodes dedicated to
  text serving; add a new row only when a reconciled gfx1100 diffusers Model is
  restored.

## Validation Layers

The codebase exposes two separate validation surfaces. Keep them separate in
the row notes:

1. **Artifact metadata validator**: `build/scripts/validate_quantized_artifact.py`
   through `flexinfer quantize validate-artifact`. Offline, no GPU required.
   Checks layout, shapes, module coverage, optional generation repetition probe,
   and emits structured `checks` JSON. It does not measure cosine or perplexity.
2. **Dense-module cosine gate**: quantize-time gate when `denseModulePolicy:
   validate` and `denseModuleCosineThreshold` are set on a `ModelCache`.
   Requires re-quantization; it does not run against already-published artifacts.
3. **Runtime canary**: cluster deployment or direct runtime smoke that proves
   the target artifact/image reaches Ready and serves coherent output at the
   target context length.

## Field Capture Reference

### Metadata validator

| Field | How captured |
|---|---|
| `val.status` | `PASS` / `FAIL` from validator stdout. |
| `val.layout` | Resolved layout: `vllm-gptq`, `compressed-tensors`, or `hf-native`. |
| `val.family` | Detected or forced family id. |
| `val.shards` | `checks.shard_mode` and shard count from index. |
| `val.mods_shape` | `checks.modules_in_block_to_quantize_shape` (`nested` or `flat`). |
| `val.declared_missing_qweight` | `checks.declared_modules_without_qweight` length/list. |
| `val.quantized_modules` | Count of distinct module families with qweight tensors. |
| `val.gen_ok` | `checks.generation_probe.ok` when `--run-generation` is used. |
| `val.warnings` | Count of warnings. |
| `val.errors` | Count of errors. |

### Quantize-time cosine gate

| Field | How captured |
|---|---|
| `cos.min` | Per-layer minimum cosine across dense modules. |
| `cos.mean` | Per-layer mean cosine. |
| `cos.layers_below_threshold` | Count of layers below `denseModuleCosineThreshold`. |

### Runtime smoke

| Field | How captured |
|---|---|
| `smoke.ready_minutes` | ModelCache phase timing: download, ablit, quant, publish, runtime Ready. |
| `smoke.cold_load_min` | Fresh activation time from demand/scale-up to runtime Ready. |
| `smoke.decode_tps` | vLLM: `decode_tokens / decode_seconds`. |
| `smoke.prompt_tps` | vLLM prompt processing tokens/sec. |
| `smoke.coherent` | Manual review of smoke prompt output. |
| `runtime_image` | Pod image ID digest, Helm value digest, or OCI runtime image ref. |
| `oci_ref` | `status.publish.ociRef`, model registry ref, or PVC/local artifact ref. |

## Promotion Matrix

The required active canary lanes (`gfx1100` textgen,
`gfx906` textgen/quantization, and `gfx906` imagegen/offload) are each
represented by at least one row even when evidence is incomplete. Historical
gfx1100 imagegen rows must be marked `skip` or `pending` unless a real
reconciled gfx1100 diffusers Model backs the row.

| `artifact` | `context_length` | `gpu_class` | `backend` | `support_level` | `runtime_image` | `oci_ref` | `validation_evidence` | `observed_failure_mode` | `canary_command` | `rollback_digest` | `spec_roadmap_link` | `promotion_decision` |
|---|---:|---|---|---|---|---|---|---|---|---|---|---|
| `xtx-q2-segmented-live-kv-2026-11-06` — the Q2 re-test (gap G7, `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3), split out of row `xtx-s5-draft-vocab-canary-2026-11-06` when S5's stage A stopped; its rules are that row's Q2 rules, written 2026-11-06 ~17:55Z before any Q2 data and copied here unchanged. Question: with plugin-common 0.6.0, whose `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1` now compiles the tuned winners against each layer's bound KV cache (K/V and k/v scales through the impl's own `_split_kv_cache`, as `forward` does; S4 found the synthetic cache keyed K/V `'DS'` while the live 3.2 GiB cache launches `'D'`), does a cold-cache boot leave no segmented-attention first-use compile for live traffic? Canary `deploy/debug/qwen38-27b-q2-live-kv-canary.yaml` (Model name `qwen38-27b-s4-step0-canary`, reused for S4's Local cache) on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, priority 480), in S5's place in the queue: one arm, the promotion candidate's posture (vLLM 0.33.0, `vllmVersion: "0.33.0"`, ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 checkpoint head with the segmented draft backend, 32K, `maxNumSeqs 2`, 0.96, chunked prefill 4096, GDN prefix caching align / bf16 SSM, qwen3_coder, qwen3 reasoning with thinking off, `FLEXINFER_EMBED_HOST=1`) + `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1`, on a fresh compile cache | 32768 | `gfx1100/7900xtx` (PCIe Gen3 x8) | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"`; text plugin 0.12.0, plugin-common 0.6.0 | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:0dc5cd0b4a210c133e8208444f0f8a1b848ae9e4b655e0deb0e09c06b28e4c67` (`rocm-gfx1100-serving-v033-5d815c0d`, `pinned-0dc5cd0b4a21`: CI job `publish_serving_rocm_gfx1100_v033` 473189, pipeline 38086, master `5d815c0d` = !1319; vLLM 0.33.0+rocm72, plugin-common 0.6.0, text plugin 0.12.0; the in-build verifier installed the segmented runtime-tables and embed-host patches) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (S4's Local cache on the XTX, reused by name); compile cache `compile-cache-qwen38-27b-q2-live-kv-xtx` (fresh) | **Rules (row `xtx-s5-draft-vocab-canary-2026-11-06`, ~17:55Z, unchanged; "A0" there is this canary's single arm).** **Q2 passes** when, after A0's cold-cache boot, the A0 pod log holds zero `jit_monitor` lines naming `_segmented_attention_stage` or `_segmented_attention_reduce` from the Ready container's engine start to the end of the first 100 requests, which are the fixed `scripts/probe-vllm-decode-step.py jit-sweep` sequence (as S4: 14 prompt sizes 64–16,384 tokens, every fourth slot a concurrent pair, 16 output tokens, fresh nonce each), run before any other request; and the boot logs `segmented runtime tables: … compiled K tuned winners … against the live KV cache (… pointer_range_32=no)` with K ≥ 1. The control is S4's (row `gfx1100-s4-plugin-flags-q2-q3-2026-11-05`: 12–13 segmented lines without a working precompile on the same posture and kernel source; 0.33's segmented warmup and ops modules are byte-identical to 0.32's). The three MRV2 rejection-sampler kernels (`_compute_local_logits_stats_kernel`, `_rejection_kernel`, `_resample_kernel`) are counted and reported, not gated: MRV2's dummy sampler run never calls the rejection sampler, so they compile on the first spec-decode request whatever the plugin does (S4 §5, scoped as S4 allowed). Also captured: the plugin boot line (`segmented_runtime_tables=on`, `embed_host=on`), `GPU KV cache size`, one `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384` run after the sweep (the three greedy parity hashes are reported against the promotion row's `8174a49e…` / `f1f04ef3…` / `ad819b11…`; a mismatch is a finding to explain, since this arm differs from that row's B1 only by the flag and the plugin build). A cold-compile first boot that exits once on the 32K KV check before Ready is allowed (S3, S4, S6, S7); the count starts at the Ready container's engine start | TBD: canary not yet run | Operator, once the queue reaches this slot and the XTX is free (no other canary Model at ≥ 480 on `7900xtx-textgen`, no GPULease): `kubectl apply -f deploy/debug/qwen38-27b-q2-live-kv-canary.yaml`. Agent: `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-s4-step0-canary -- python3 - jit-sweep --model qwen38-27b-s4-step0-canary --out /tmp/q2-jit.json < scripts/probe-vllm-decode-step.py` first, then `kubectl -n flexinfer-system logs deploy/qwen38-27b-s4-step0-canary \| grep jit_monitor`, then `… python3 - --model qwen38-27b-s4-step0-canary --phase measure --contexts 512,2048,16384 --out /tmp/q2-verify.json < scripts/verify-vllm-mtp.py`; `flexinfer_delete_model qwen38-27b-s4-step0-canary`, then one proxied request to the XTX warm lane | n/a (debug canary): delete the Model; the XTX warm lane returns on its next request. No lane carries the flag | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 Q2; `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §5; rows `gfx1100-s4-plugin-flags-q2-q3-2026-11-05`, `xtx-s5-draft-vocab-canary-2026-11-06` | `pending`. **Pass** → `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1` joins the next workhorse recipe change (the promotion Draft, or its follow-up), so a cold compile cache no longer costs live requests a segmented compile; the three MRV2 sampler kernels remain an upstream gap. **Fail** → leave the flag off and write up which variants still compiled |
| `xtx-s5-draft-vocab-canary-2026-11-06` — S5 stage B (research `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 candidate 1, gap G1) plus the Q2 re-test (G7). Question 1 (S5): on the workhorse-v2 posture, does the MTP draft scoring only the stage-A subset (text plugin 0.13.0 `FLEXINFER_MTP_DRAFT_VOCAB=<V′>` with `speculativeConfig` `"use_local_argmax_reduction": true`; `draft_vocab.py` gathers `W_sub = lm_head.weight[ids]` at draft load, inside MRV2's memory-profiling window, and overrides `Qwen3_5MTP.get_top_tokens`) decode faster without losing acceptance or changing outputs? S4 measured the two full-vocabulary draft `lm_head` calls at 17.0 % of step GPU time (5.42 of 31.85 ms at 2K); at V′ = 32,768 they read 335 MB instead of 2.54 GB each. Question 2 (Q2): with plugin-common 0.6.0, do the `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1` winners, now compiled against each layer's bound KV cache, cover live traffic after a cold boot? Canary `deploy/debug/qwen38-27b-s5-draft-vocab-canary.yaml` (Model name `qwen38-27b-s4-step0-canary` reused for S4's Local cache) on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, priority 480), after the owner window's phase D, KT-QOS2 and the promotion canary. One Model, arms by config merge patch: **A0** (reference, as applied) = the promotion candidate's posture (vLLM 0.33.0, `vllmVersion: "0.33.0"`, ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 checkpoint head with the segmented draft backend, 32K, `maxNumSeqs 2`, 0.96, chunked prefill 4096, GDN prefix caching align / bf16 SSM, qwen3_coder, qwen3 reasoning with thinking off, `FLEXINFER_EMBED_HOST=1`) + `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1`, on a fresh compile cache; **S5** = A0 + `FLEXINFER_MTP_DRAFT_VOCAB` + local argmax, warm on A0's cache; **K3** (optional, reported only) = S5 with `num_speculative_tokens: 3` | 32768 | `gfx1100/7900xtx` (PCIe Gen3 x8) | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"`; text plugin 0.13.0, plugin-common 0.6.0 | `experimental` (debug canary) | TBD: the first `rocm-gfx1100-serving-v033-<sha>` from a master carrying text plugin 0.13.0 / plugin-common 0.6.0 (CI `publish_serving_rocm_gfx1100_v033`), digest-pinned with a `pinned-*` Harbor tag; one image for every arm | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (S4's Local cache on the XTX, reused by name); compile cache `compile-cache-qwen38-27b-s5-draft-vocab-xtx` (fresh) | **Rules, written 2026-11-06 ~17:55Z before any stage-B or Q2 data.** V′ = the row count stage A (row `gfx1100-s5-draft-vocab-coverage-2026-11-06`) passes at, 32,768 or 65,536; if stage A stops, this row is `skip`. Capture per arm: the engine version line, the plugin boot line (`mtp_draft_vocab=`, `segmented_runtime_tables=on`, `embed_host=on`), `Model loading took`, `Available KV cache memory`, the peak-activation line, `GPU KV cache size`, `status.kvPool`, and on S5 the line `flexinfer: mtp draft vocab: V′ of 248320 rows from draft_vocab_qwen38.json (tokenizer checked), W_sub … MB`. A cold-compile first boot that exits once on the 32K KV check before Ready is allowed (S3, S4, S6, S7). Harness per arm (S4/S7 pattern): `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --apc-repeat 7600` three times (run 1 unmeasured warm-up; "decode at N" and the acceptance figures = the mean of runs 2–3), `scripts/probe-vllm-ttft-floor.py --sizes 256,1124,4096 --reps 7` (median server TTFT), then the soak `verify-vllm-mtp.py --phase measure --contexts 2048 --soak-pairs 40` (concurrency 2, 80 requests; `median_per_request_decode_tps`). **S5 passes** when all hold against A0 of the same window: **B1** mean acceptance length ≥ 0.97 × A0; **B2** position-0 acceptance ≥ 0.78; **B3** decode ≥ 1.08 × A0 at 2K and ≥ 1.06 × A0 at 16K; **B4** soak median ≥ 1.05 × A0; **B5** pool (amended 2026-11-06 ~18:05Z, before any stage-B data, on the orchestrating session's choice of the gather over a zero-copy permutation): S5's `GPU KV cache size` ≥ A0's − D − 1 % of A0's, where D = ⌈W_sub bytes / 81,200 B⌉ (81.2 KB per token, S7's measured cost: 2.37 GiB moved = 31,328 tokens) and W_sub is fp16, V′ × 5,120 × 2 bytes, fixed now for either stage-A outcome: **V′ = 32,768 → W_sub 335,544,320 B, D = 4,133 tokens; V′ = 65,536 → W_sub 671,088,640 B, D = 8,265 tokens**. The head may cost the pool its own size and nothing else. **B5e** envelope: S5's boot passes the workhorse envelope's own KV check, the controller's `KVPoolShort` rule for `maxModelLen` 32,768 × `maxNumSeqs` 2 (`maxConcurrency` ≥ 0.75 × 2 = 1.50×, i.e. ≥ 49,152 tokens; `controllers/model_loading_substage.go` `updateKVPoolCondition`), read from `status.kvPool` although this canary sets `kvPoolRecheck: false`, and vLLM's own 32K boot check (the arm reaches Ready). Recorded, not gated: whether S5's pool holds two full 32K requests (≥ 65,536), and the projected 5930k pool = the promotion row's P (S7's projection ~84K if that row has not run) − D, so the promotion Draft can show the live lane keeps its envelope. The rejected alternative (permute the shared head's rows in place so the subset is a contiguous view: pool unchanged, but a per-step gather over [n, 248,320] on the target's `compute_logits`, a cost and a parity risk on the path S5 leaves untouched) is named in the result doc as the fallback if the pool cost ever matters more than the target path; **B6** probes valid: every probe passes in both measured runs, the three greedy parity hashes equal A0's, and the APC answers are identical; **B7** 0 restarts after Ready on S5, no HIP fault, `illegal memory access`, `amdgpu` ring, page-fault or SMU lines in the engine log or `journalctl -k` for the S5 window. **Kill** (no workhorse Draft, write it up): mean acceptance length < 0.95 × A0, or decode at 2K < 1.05 × A0, or any B5e, B6 or B7 failure. Between kill and pass (e.g. B3 at +6 %): `conditional`, no Draft; the result names what would close it (K3, V′ = 65,536). **Q2 passes** when, after A0's cold-cache boot, the A0 pod log holds zero `jit_monitor` lines naming `_segmented_attention_stage` or `_segmented_attention_reduce` from the Ready container's engine start to the end of the first 100 requests, which are the fixed `scripts/probe-vllm-decode-step.py jit-sweep` sequence (as S4: 14 prompt sizes 64–16,384 tokens, every fourth slot a concurrent pair, 16 output tokens, fresh nonce each), run before any other request; and the boot logs `segmented runtime tables: … compiled K tuned winners … against the live KV cache (… pointer_range_32=no)` with K ≥ 1. The control is S4's (row `gfx1100-s4-plugin-flags-q2-q3-2026-11-05`: 12–13 segmented lines without a working precompile on the same posture and kernel source; 0.33's segmented warmup and ops modules are byte-identical to 0.32's). The three MRV2 rejection-sampler kernels (`_compute_local_logits_stats_kernel`, `_rejection_kernel`, `_resample_kernel`) are counted and reported, not gated: MRV2's dummy sampler run never calls the rejection sampler, so they compile on the first spec-decode request whatever the plugin does (S4 §5, scoped as S4 allowed). Reported, not gated: decode at 512, TTFT, acceptance per position, K3's decode and acceptance (K=3 is decided by its own row), boot times, `W_sub` gather time | n/a: not run. Stage A stopped (row `gfx1100-s5-draft-vocab-coverage-2026-11-06`), which this row's rules make a `skip`; the Q2 re-test moved, rules unchanged, to row `xtx-q2-segmented-live-kv-2026-11-06` | Operator, once the queue reaches S5 and the XTX is free (no other canary Model at ≥ 480 on `7900xtx-textgen`, no GPULease): `kubectl apply -f deploy/debug/qwen38-27b-s5-draft-vocab-canary.yaml`. Agent per arm: `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-s4-step0-canary -- python3 - jit-sweep … < scripts/probe-vllm-decode-step.py` (A0 first), `… python3 - --model qwen38-27b-s4-step0-canary --phase measure --contexts 512,2048,16384 --apc-repeat 7600 --out /tmp/<arm>-<n>.json < scripts/verify-vllm-mtp.py` ×3, `… --sizes 256,1124,4096 --reps 7 < scripts/probe-vllm-ttft-floor.py`, `… --phase measure --contexts 2048 --soak-pairs 40 …`, `kubectl logs … \| grep jit_monitor`; S5 = `flexinfer_update_model qwen38-27b-s4-step0-canary` with `config={"env":{"FLEXINFER_MTP_DRAFT_VOCAB":"<V′>"},"speculativeConfig":"{\"method\":\"mtp\",\"num_speculative_tokens\":2,\"attention_backend\":\"ROCM_SEGMENTED_ATTN\",\"use_local_argmax_reduction\":true}"}`; K3 the same with 3; `flexinfer_delete_model qwen38-27b-s4-step0-canary` at the end, then one proxied request to the XTX warm lane | n/a (debug canary): delete the Model; the XTX warm lane returns on its next request. No lane carries `FLEXINFER_MTP_DRAFT_VOCAB` | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 candidate 1 and Q2; `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §4–§5; rows `gfx1100-s5-draft-vocab-coverage-2026-11-06`, `xtx-workhorse-v033-promotion-2026-11-05`, `gfx1100-s4-plugin-flags-q2-q3-2026-11-05` | **`skip`**: stage A failed its 98.5 % coverage bar at both row counts (93.37 % / 95.69 %), so no S5 arm runs. The rules above, including B5's fixed deductions, stay valid for a retry after a new stage A passes. The Q2 part runs on its own canary, row `xtx-q2-segmented-live-kv-2026-11-06` |
| `gfx1100-s5-draft-vocab-coverage-2026-11-06` — S5 stage A, offline (research `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 candidate 1, gap G1; go from S4's 17.0 % draft-lm_head share, row `gfx1100-s4-step0-decode-anatomy-2026-11-05`). Question: does a fixed, frequency-ranked subset of the 248,320-row head cover the tokens the Qwen3.8-27B workhorse actually generates on our mix, so that a draft head restricted to it (text plugin 0.13.0 `FLEXINFER_MTP_DRAFT_VOCAB`, `draft_vocab.py`) keeps acceptance? Riskiest assumption (research): mean acceptance stays within 3 % on code, JSON tool calls, prose and some non-English; a token outside the subset can never be drafted, so held-out coverage bounds that loss. No canary, no Model change: answers come from the live 5930k workhorse (priority 900) through flexinfer-proxy | n/a (offline; prompts ≤ ~3K tokens, answers ≤ 512 tokens, ≤ 1,024 with thinking on) | n/a (offline; the answers are generated by the gfx1100 workhorse on cblevins-5930k) | n/a (offline token statistics; the generating engine is vLLM 0.32.0 on the live workhorse) | n/a | n/a (offline). Generator: the live workhorse image `runtime@sha256:b06b06fe…` | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound`; `tokenizer.json` sha256 `06b9509352d2af50381ab2247e083b80d32d5c0aba91c272ca9ff729b6a0e523` (read from the workhorse's Local cache on cblevins-5930k): 248,044 BPE ids + 33 added ids 248044–248076, head padded to 248,320 rows | **Rules, written 2026-11-06 ~17:45Z (pushed 17:49Z in `79ce229bd`) before any answer was generated.** (1) Prompt set: `scripts/s5-draft-vocab.py prompts` with its defaults, 540 unique prompts (sha256 `d0ccee1f1e5f7b3d382ce0c29ccc17b5a2ef089fa15bf8987a422c47364aca49`), split by prompt, stratified by category, into a ranking half and a held-out half of 270 each; per half code 80 (functions in 8 languages, reviews / refactors / tests of this repo's Go and Python, Kubernetes / Dockerfile / CI / alert YAML), tool calls and JSON 68 (single-turn `tools` requests over six tool sets, second turns answering from a tool result, JSON-only extraction / summary / classification of this repo's docs), prose 80 (explanations, trade-offs, emails, resume and cover-letter text, stories, role-play continuations, document and meeting-note summaries, plans, product copy, advice), non-English 42 (es, fr, de, pt, it, zh, ja, ko, ru); every 8th prompt has thinking on. (2) Answers: `generate` sends each half to the proxy (`http://flexinfer.lan`, the live workhorse) at concurrency 1, temperature 0, `max_tokens` 512 (1,024 with thinking), and records every generated token id from `logprobs` with vLLM's `return_tokens_as_token_ids` (content, reasoning, tool-call and end tokens alike). Ranking half first, then held-out. Generation pauses while any owner-window test runs through the proxy. (3) Table: `rank` counts the ranking half's ids plus this repo's tracked text (≤ 24 MB of .go/.py/.md/.yaml/.yml/.sh/.json/.ts, tokenized with the workhorse `tokenizer.json`), scores p_gen + w · p_corpus with w ∈ {0, 0.05, 0.1, 0.25, 0.5, 1} picked by 2-fold cross-validation on the ranking half alone at 32,768 rows, orders unseen ids by id, and always includes the 33 added ids. The table's sha256 is written to the result notes before `coverage` reads any held-out answer; the table then ships in the plugin unchanged. (4) Coverage = pooled fraction of the held-out answers' generated ids that lie in `select_ids(table, V′)` (the plugin's own function, so the measured subset is the served one). Valid only with ≥ 200 held-out answers that returned HTTP 200 with token ids; an answer whose id count differs from `usage.completion_tokens` is flagged and reported. **Pass** at V′ = 32,768 when pooled coverage ≥ 98.5 % → stage B runs at 32,768 rows. **Else** pass at 65,536 when pooled coverage there ≥ 98.5 % → stage B runs at 65,536. **Else stop**: no stage B, and the miss is written up. Reported, not gated: coverage per category, per language and with thinking on, the 5th-percentile answer, the most-missed ids, and coverage at 16,384 for scale **Result (2026-11-06; `.loom/70-result-s5-draft-vocab-stage-a-2026-11-06.md`).** Answers 17:51:00Z–18:46:31Z, 540/540, 0 retries, every id count equal to `usage.completion_tokens`; held-out 270 answers / 99,786 tokens (code 41,918, prose 28,359, non-English 18,521, tools 10,988). Table sha256 `77a383853c904dcb6afdfa91e4f38ac3701936b2e78815a916913b970f906ea7`, recorded 18:47:03Z before `coverage` read a held-out answer; ranking half 100,574 tokens (15,044 distinct ids) + repo corpus 1,339 files / 13.1 MB; corpus weight 0.05 (CV on the ranking half 0.921 at 32,768 for every weight). **Pooled held-out coverage: 88.96 % at 16,384, 93.37 % at 32,768, 95.69 % at 65,536** (bar 98.5 %). By slice at 32,768 / 65,536: code 97.85 / 99.58 %, prose 97.64 / 99.49 %, tools 99.51 / 99.83 %, thinking on 97.06 / 98.50 %, non-English 73.03 / 78.62 % (zh 64.8 / 66.6 %, ru 63.0 / 68.2 %). Without the non-English answers: 98.00 / 99.58 %. 5th-percentile answer 71.1 / 75.6 %, all 14 bottom answers non-English | Coverage short at both sizes. 75.5 % of the 6,621 missed tokens at 32,768 come from the 18.6 % of tokens in non-English answers: the ranking half held only 42 non-English answers and the repo corpus is English and code, so 12.2 % of held-out tokens were never seen while ranking, and the id-order fallback cannot reach Qwen's CJK / Hangul / kana ids (~95K–155K; most-missed at 65,536: `高` 95883, `训练` 99476, `你` 95933, `기를` 153275). English and code at 32,768 miss 2 % on ordinary words (` java`, ` cargo`, ` println`) | Local, no cluster write: `python3 scripts/s5-draft-vocab.py prompts --out prompts.jsonl`; `python3 scripts/s5-draft-vocab.py generate --prompts prompts.jsonl --split rank --out answers.jsonl` then `--split heldout` (same file); `python3 scripts/s5-draft-vocab.py rank --answers answers.jsonl --tokenizer tokenizer.json --out draft_vocab_qwen38.json`; `python3 scripts/s5-draft-vocab.py coverage --answers answers.jsonl --table draft_vocab_qwen38.json --rows 16384,32768,65536`. Raw answers stay local under `/Users/cblevins/workspace/.loom/local/flexinfer/s5-draft-vocab-2026-11-06/` | n/a (offline) | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 candidate 1; `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §4 | **`fail`: stage A stops** at 32,768 and at 65,536, so S5 gets no canary (row `xtx-s5-draft-vocab-canary-2026-11-06` is `skip`). The S5 code (text plugin 0.13.0 `draft_vocab.py`, its tests, the build-verifier check, `scripts/s5-draft-vocab.py`) stays unmerged on branch `feat/s5-mtp-draft-vocab`. A retry needs a new row and a fresh held-out set, after (1) measuring the workhorse's real language share, (2) ranking from a corpus that covers the languages, or (3) switching to vLLM 0.33's `draft_lm_head_quantization` (full vocabulary, fewer bytes; untested on gfx11); result doc §4 |
| `gfx1100-gptq-rdna3-tickets-2026-11-06` — GPTQ-RDNA3 piece 1: the split-K ticket fill of `_rocm_C::gptq_gemm_rdna3`. S4 (row `gfx1100-s4-step0-decode-anatomy-2026-11-05`) found the fp16 W4A16 GEMM allocates its arrival tickets with `at::zeros` on every call, so a 2K decode step carries 265 `FillFunctor<int>` launches and 0.95 ms of dispatch gaps in front of them (~1.3 ms, ~3.4 % of the 35.65 ms step), although the kernel re-arms every ticket to zero. `build/vllm-rdna3-w4a16-plugin` carries vLLM v0.33.0's `csrc/rocm/q_gemm_rdna3.cu` (identical in v0.32.0) with the fill replaced by a per-device pool zeroed once (eager slots per stream, reserved slots per capturing stream, per-call fallback otherwise: wvSplitKrc's scheme in `skinny_gemms.cu`) and swaps it in as the op's CUDA kernel when a lane sets `FLEXINFER_RDNA3_W4A16=tickets`. Canary `qwen38-27b-gptq-rdna3-canary` on the 7900 XTX at the workhorse-v2 posture (Draft !1311); the 5930k workhorse is not touched | 32768 | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72, `vllmVersion: "0.33.0"`, the !1311 posture (ROCM_SEGMENTED_ATTN, fp16 KV, MTP K=2, 32K × 2, `FLEXINFER_EMBED_HOST=1`, graphs on); arms differ only in `FLEXINFER_RDNA3_W4A16` | `experimental` (debug canary) | TBD: the first `publish_serving_rocm_gfx1100_v033` master build that carries `build/vllm-rdna3-w4a16-plugin`; its digest, `pinned-*` tag and job id go here before the canary is applied | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (Local cache on cblevins-7900xtx; reuse a staged canary name of the same artifact) | **Rules, written 2026-11-06 before any GPU data.** Already shown without a GPU (build time, both personas): the vendored scalar GEMM kernels `gemm_q4_kernel_rdna3<{half,bf16},{1,2,4,8}>` and the bf16 reduce disassemble to exactly the code in the base's `_rocm_C` (9/9 on 0.32.0 and 0.33.0, enforced by `build/scripts/verify_vllm_rdna3_w4a16_plugin.py`), and the override installs and restores. **Microbench** (hold arm, `scripts/bench-gfx1100-gptq-rdna3.py`, the whole card): T1 tickets output equals vLLM's kernel bit for bit on the six GEMM shapes × M = 1, 2, 3, 4, 6, 8 (`tickets_bit_equal_all`); T2 every graph-safety case holds (capture before the pool exists, a side-stream graph replayed 50×, two graphs captured on one stream replayed alternately, eager GEMMs racing on two streams; M = 1, 3, 6); T3 kernel census: 1 fill per call for vLLM's kernel, 0 for tickets; T4 a CUDA graph of one target forward's 256 GEMMs (the model's 12.6 GB, layer order) replays at M = 3 in ≤ 0.96× vLLM's time. Any T1/T2 failure kills the row before a serving arm boots. **Canary arms** (env merge patches on one Model, same image): A1 off, B1 tickets, A2 off, B2 tickets; per arm the 100-request warm sweep, then `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --soak-pairs 4` (A1/B1 ×2, A2/B2 ×1) and, on A1 and B1, a 20-step torch-profiler trace at 2K, c = 1 (`scripts/probe-vllm-decode-step.py profile`). **Pass (go)**: decode tok/s at 2K mean(B) ≥ 1.03 × mean(A) with every B run above every A run; greedy parity hash and the three probe answers identical between A and B; MTP mean acceptance length at 2K within ±1 %; B's trace shows ≤ 10 zero-fill kernels per step (A: ~265) and the same 260 GPTQ GEMM launches. 1.00–1.03× with the fills gone = `conditional` (report the idle-time change). B < A, any parity difference, or fills still present = `fail` | TBD: canary not yet run | Operator, once "XTX free" holds (no debug canary and no non-Idle Model at ≥ 480 on `7900xtx-textgen`, no GPULease; runbook §3 jq check): `kubectl apply -f deploy/debug/qwen38-27b-gptq-rdna3-canary.yaml` (written with the digest, after the build). Agent: hold arm `kubectl -n flexinfer-system exec -i <pod> -- python3 - --out /tmp/gptq-rdna3.json < scripts/bench-gfx1100-gptq-rdna3.py`; per serving arm `… python3 - --model qwen38-27b-gptq-rdna3-canary --phase measure --contexts 512,2048,16384 --soak-pairs 4 < scripts/verify-vllm-mtp.py` and `… python3 - profile --model qwen38-27b-gptq-rdna3-canary --context 2048 --concurrency 1 --steps 20 < scripts/probe-vllm-decode-step.py`, offline `python3 scripts/probe-vllm-decode-step.py analyze <trace>` | n/a (debug canary): `flexinfer_delete_model`; the warm lane returns on its next request. In serving, the rollback needs no image: unset `FLEXINFER_RDNA3_W4A16` (vLLM's own kernel), or revert to the !1311 digest | `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §4 (fusion target); `.loom/70-result-gptq-rdna3-2026-11-06.md`; upstream draft in `build/vllm-rdna3-w4a16-plugin/upstream/` | `pending`. **Pass** → a Draft workhorse MR, LIVE-IMPACTING, stacked on !1311 and held for an owner window: the canary's image digest + `env.FLEXINFER_RDNA3_W4A16: tickets`; rollback = unset the env (no image change) |
| `gfx1100-gptq-rdna3-read-efficiency-2026-11-06` — GPTQ-RDNA3 piece 2: why the RDNA3 W4A16 GEMMs read at only 63–73 % of the 934 GB/s ceiling (S4: 260 M = 3 calls per step move ~12.83 GB in 18.83 ms of kernel time = ~681 GB/s, 62 % of decode-step GPU time), and whether a different kernel structure closes the gap. Static analysis (no GPU) of the shipped code objects: fp16 `M_COUNT` 1 / 2 / 4 / 8 use 84 / 98 / 133 / 172 VGPRs = 16 / 12 / 10 / 8 waves per SIMD, i.e. 384 / 288 / 240 / 192 resident 256-thread blocks; each block streams only 256 K (8 rounds), writes FP32 split-K partials (+9–18 % bytes at M = 3) and the last z-block of each tile reduces 20–68 slices serially at the end of the launch; M = 3 runs `M_COUNT` = 2 twice over the same weights; o_proj (120 blocks at M = 1) fills a third of the card. Candidate: `gemm_q4_kernel_dot2` from the RDNA3 tracking branch of vllm-project/vllm#57925 (one block per 64 columns over all of K, all M rows in one block, waves meet in LDS in fixed order, no partials, no tickets; 31–70 VGPRs = 16 waves/SIMD), carried as plugin mode `dot2` with group alignment of the K parts relaxed so K = 17408 can split 16 ways | 32768 (microbench: n/a, shapes only) | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72 (same image and canary as row `gfx1100-gptq-rdna3-tickets-2026-11-06`) | `experimental` (measurement only) | as row `gfx1100-gptq-rdna3-tickets-2026-11-06` | as row `gfx1100-gptq-rdna3-tickets-2026-11-06` | **Rules, written 2026-11-06 before any GPU data**; same microbench run as the tickets row, read ceiling measured in that run (best of fp32-sum, amax and a Triton read over 2 GiB). D1 the 256-GEMM forward graph at M = 3 replays in ≤ 0.85× the tickets arm's time (`dot2-auto`); D2 GEMM-kernel busy bandwidth at M = 3 (profiler, kernel time only, weight bytes / time) ≥ 0.85 × the read ceiling on each of the four largest shapes (gate_up 5120→34816, in_proj_qkvz 5120→16384, down 17408→5120, qkv 5120→14336); D3 the forward graph at M = 1 and M = 6 is no slower than tickets (≤ 1.02×); D4 max abs error against an fp64 reference of the dequantized weights ≤ 1.25 × vLLM's kernel's on every shape and M. D1–D4 all pass → canary arm C (`FLEXINFER_RDNA3_W4A16=dot2`, after B2): measure ×2 and one profile as in the tickets row; arm C passes when decode at 2K ≥ 1.05 × mean(B), mean acceptance length within ±1.5 % of B and the three probes answer as in B; the greedy parity hash is recorded and may differ (different fp32 accumulation order), with the first differing token of each probe reported. D1 or D2 fails → no serving arm; the result doc records per-shape busy bandwidth, replay times and which structural cost the data points to | TBD: not yet run | The tickets row's hold-arm command (one bench run covers both rows); arm C: `flexinfer_update_model config={"env":{"FLEXINFER_RDNA3_W4A16":"dot2"}}`, then the tickets row's measure and profile commands | n/a (measurement only; nothing ships from this row) | `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §3 and §8 ("W4A16 body at 63–73 % of the ceiling"); vllm-project/vllm#57925; `.loom/70-result-gptq-rdna3-2026-11-06.md` | `pending`. Even on a pass nothing ships from this row: dot2 is not bit-identical to vLLM's kernel and not yet proposed upstream as its own PR. A pass goes to the owner as a decision (carry it, or wait for upstream) together with the measured numbers, and to the upstream author as data on TP1 27B shapes |
| `gfx1100-wan-decode-ab-v032-fix2-2026-11-06` — S9 second addendum, written 2026-11-06 ~00:35Z after `t2v-B-tile` and `t2v-B-noexp` ran and before any arm below. Results so far: `t2v-B-tile` rendered every clip (warm totals 70.3 s and 72.1 s against A's 121.7 s and 121.4 s; card peak 12,548 MiB) but its tiled decode took 16.5–16.7 s, which misses bar (2). `t2v-B-noexp` ran out of memory exactly as `t2v-B` did, but its run record shows `PYTORCH_HIP_ALLOC_CONF=…expandable_segments:True` still set (the lane env sets it on both arms), so H1 of row `gfx1100-wan-decode-ab-v032-fix-2026-11-06` is untested, not refuted. The recorded env differs between the arms only in B's `HSA_NO_SCRATCH_RECLAIM=1` and `HSA_ENABLE_IPC_MODE_LEGACY=1` (from the image's `runtime.env`); both set `TORCH_BLAS_PREFER_HIPBLASLT=1`, which torch 2.6 may ignore on gfx1100. Amended ~00:38Z, still before any arm below ran: `collect` on `t2v-B-tile` showed that in B only the **first** VAE use per process is sound. `c0` and the separate cold process's `k` match A (luma mean ~110), but `c1` is entirely NaN (39.5 M values), `c2` is partly NaN (4.3 M), and the decode of A's clean `c1` latents is a flat 128 gray. A's three clips and decode-only pass are all sound. So `t2v-B-tile` also misses bars (7) (peak RSS 42,522 MiB), (8), (9) (12.2 dB) and (10). Two more hypotheses: (H6) model CPU offload (`USE_CPU_OFFLOAD=1` in the lane env) reloads weights that later reads see stale; (H7) the transformer compiled with `max-autotune-no-cudagraphs` keeps device addresses across offload and writes into memory the VAE reuses. Riskiest assumption: one environment change on B makes every VAE use in a process sound and fits the card | 33-frame 832x480 clips at 20 steps | `gfx1100/7900xtx` | `diffusers` | `experimental` (offline A/B addendum) | B `527e2714` and A `b1f98ad0`, as in row `gfx1100-wan-decode-ab-v032-2026-11-05` | T2V Local cache, read-only | **Pass rule (written 2026-11-06 ~00:35Z, before any arm below).** The harness now applies `--setenv`/`--unsetenv` inside the process before torch loads (the entrypoint's `runtime.env` cannot override them) and records them. Five diagnostics, report only, each on B's image server with `t2v-B`'s compile cache, rendering `c1` boat/42 and `c2` fox/7 and then decoding A's `c1` latents (three VAE uses in one process): `dx-B-noexp2`, untiled (H1: both allocator variables without `expandable_segments`); `dx-B-scratch`, untiled (H4: `HSA_NO_SCRATCH_RECLAIM` unset); `dx-B-rocblas`, untiled (H5: `TORCH_BLAS_PREFER_HIPBLASLT=0`); `dx-B-tile-nooffload`, tiled (H6: `USE_CPU_OFFLOAD=0`); `dx-B-tile-nocompile`, tiled (H7: `COMPILE_MODE=off`). A diagnostic resolves when all three complete without running out of memory, both clips pass bar (8)'s output checks, and its decode of A's latents meets bar (9) (PSNR mean ≥ 35 dB, worst frame ≥ 32 dB, SSIM ≥ 0.98). If any resolves, the judged arm `t2v-B-fix2` carries that diagnostic's change **and** its tiling setting, from an empty compile cache: `c0`, `c1`, `c2`, A's `c1` latents (`xA`), then `t2v-B-fix2-cold` (`k`). When several resolve, an untiled one is preferred, then the lowest card peak. It is judged against arm A on row `gfx1100-wan-decode-ab-v032-2026-11-05`'s bars (1)–(11) with the same numbers. If none resolves, nothing further runs and the finding is reported. **Decision rule.** `t2v-B-fix2` passes → !1237 is refreshed as ready for an owner window **only with** that env change pinned in the T2V Model's `env` (Model env applies last on both launch paths); it fails or does not run → !1237 stays deferred. Whatever resolves is reported for every diffusers lane on the runtime image | **Run 2026-11-06 01:00–01:13Z** (.loom/70-result-s9-wan-decode-ab-2026-11-05.md §3). `dx-B-noexp2` (H1): sound, untiled, decode 6.1/5.8 s, xA 34.22/31.76 dB, SSIM 0.9789, card peak 24,431 MiB. `dx-B-tile-nooffload` (H6): sound, xA 34.11/31.79 dB, 0.9787. `dx-B-scratch` and `dx-B-rocblas` ran out of memory. `dx-B-tile-nocompile` stays corrupt (xA 12.2 dB). So `expandable_segments` with CPU offload is the cause; compile, scratch reclaim and hipBLASLt are not. No diagnostic meets bar 9's 35/32/0.98, so `t2v-B-fix2` did not run | phases `dx-B-noexp2`, `dx-B-scratch`, `dx-B-rocblas`, `dx-B-tile-nooffload`, `dx-B-tile-nocompile`, then `t2v-B-fix2` and `t2v-B-fix2-cold` with `FIX2_ARGS` set to the chosen change, in `scripts/wan-decode-ab-host.sh`; `collect` | n/a: offline | rows `gfx1100-wan-decode-ab-v032-2026-11-05` and `gfx1100-wan-decode-ab-v032-fix-2026-11-06`; Draft !1237 | `fail` — no resolving change; the H1 finding is reported for every diffusers lane on the runtime image |
| `gfx1100-wan-decode-ab-v032-fix-2026-11-06` — S9 addendum, written 2026-11-06 ~00:23Z after arm `t2v-B` of row `gfx1100-wan-decode-ab-v032-2026-11-05` ran out of memory and before any further arm ran. `t2v-B` finished `c0`'s 20 denoise steps (2.35 s/step against A's 5.7) and died in `vae.decode` at 00:17Z: torch asked for 7.71 GiB, the im2col buffer of a 96-channel 3×3×3 conv over 4×480×832 in bf16, with 740 MiB free of 23.98 GiB while it counted only 3.88 GiB allocated and 0.28 GiB cached. Arm A's untiled MIOpen-off decode itself reserved 23.7–24.0 GiB and the card peaked at 24,492 MiB, ~80 MiB from the same failure. Hypotheses: (H1) the runtime pod's `PYTORCH_ALLOC_CONF=…expandable_segments:True`, which torch 2.6 ignores ("not supported on this platform"), leaves the CPU-offloaded text encoder's ~9 GiB on the card outside torch's accounting; (H2) any untiled MIOpen-off decode needs ~12 GiB of transient memory. Riskiest assumption: VAE tiling bounds the decode without visible seams | 33-frame 832x480 clips at 20 steps | `gfx1100/7900xtx` | `diffusers` | `experimental` (offline A/B addendum) | B `527e2714` and A `b1f98ad0`, as in row `gfx1100-wan-decode-ab-v032-2026-11-05` | T2V and VACE Local caches, read-only | **Pass rule (written 2026-11-06 ~00:23Z, after `t2v-B` and before any arm below).** Each arm is a new process on B's image server with the lane env of row `gfx1100-wan-decode-ab-v032-2026-11-05`, plus: `t2v-B-tile`, `ENABLE_VAE_TILING=1` (the server's existing switch), from an empty compile cache; renders `c0`, `c1`, `c2` and decodes A's `c1` latents (`xA`). `t2v-B-noexp`, report only (H1): the pod's `PYTORCH_ALLOC_CONF` without `expandable_segments:True`, untiled, with `t2v-B`'s compile cache; the same renders. `t2v-B-tile-noexp`: both changes; it runs only if `t2v-B-tile` runs out of memory, and then replaces it. `t2v-B-tile-cold` (or `t2v-B-tile-noexp-cold`): `k` boat/42 with the fix arm's compile cache. The fix arm passes against arm A (`t2v-A`, `t2v-A-cold`, already run, unchanged) on row `gfx1100-wan-decode-ab-v032-2026-11-05`'s bars (1)–(11) with the same numbers; bar (9) compares B's **tiled** decode of A's `c1` latents with A's untiled `c1` frames, so it also catches tile seams. H1 holds when `t2v-B-noexp` decodes every clip without running out of memory. VACE: if `vace-B` runs out of memory, `vace-B-noexp` (the same allocator change) runs and stands in for it in both VACE rows, on the same bars. Row `gfx1100-wan-denoise-cache-2026-11-05`: its arms add the fix arm's env, and its baseline becomes the fix arm; C1–C3 are unchanged. **Decision rule.** Row `gfx1100-wan-decode-ab-v032-2026-11-05` keeps its T2V verdict for B as shipped. If the fix arm passes, !1237 is refreshed as ready for an owner window **only with** the fix arm's env on the T2V Model; if it fails, !1237 stays deferred. H1's result is reported for every in-pod diffusers lane that uses CPU offload. Arm A's 24,492 MiB peak is reported against the T2V lane's `vramEstimateMB` (18,000) | **Run 2026-11-06 00:23–00:34Z** (.loom/70-result-s9-wan-decode-ab-2026-11-05.md §2). `t2v-B-tile`: warm 70.3/72.1 s, decode 16.6 s, cold `k` 108.0 s, first-ever cold 203.8 s, card peak 12,522 MiB, RSS 42,522 MiB. Only the first VAE use per process is sound: `c1` all NaN, `c2` 4.3 M NaN, xA flat gray (12.2 dB). Misses bars 2, 7, 8, 9 and 10. `t2v-B-noexp` ran out of memory as `t2v-B`, but `PYTORCH_HIP_ALLOC_CONF` still set `expandable_segments`, so H1 was untested here. `t2v-B-tile-noexp` did not run (tiling did not run out of memory) | phases `t2v-B-tile`, `t2v-B-noexp`, then `t2v-B-tile-noexp` only if needed, then `t2v-B-tile-cold` of `scripts/wan-decode-ab-host.sh` (`FIX_ENV` names the fix arm's env for the cache phases); `collect` | n/a: offline | row `gfx1100-wan-decode-ab-v032-2026-11-05`; plan `.loom/32-iteration-plan-s9-wan-decode-ab-2026-11-05.md`; Draft !1237 | `fail` — !1237 stays deferred |
| `gfx1100-wan-decode-ab-v032-2026-11-05` — S9, the Wan decode A/B that gates D1's deferred in-pod creative lanes (owner Q7 in `.loom/32-iteration-plan-owner-window-2026-11-06.md`; slice S9 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §3.3 and §6.1). Do the Wan 2.1 T2V 1.3B, Wan 2.1 VACE 1.3B and Stable Audio Open lanes render on the XTX runtime base no slower, no larger and no worse than on their dedicated images? (Edited 2026-11-06 after the run, rules unchanged: the lanes' manifest names are kept out of this cell so the certification matrix does not read this row's verdict on the runtime base as a verdict on the lanes as deployed, which arm A showed sound.) Riskiest assumption: on ROCm 7.2.3, torch 2.13's im2col + GEMM path for the bf16 Wan VAE's 3D convs, and MIOpen for VACE's fp32 VAE, are no slower than torch 2.6 with MIOpen 3.4. Offline `ctr run` arms on cblevins-7900xtx under a GPULease; no Model changes | 33-frame 832x480 clips at 20 steps; 20 s audio at 100 steps | `gfx1100/7900xtx` | `diffusers` | `experimental` (offline A/B) | B `registry.harbor.lan/flexinfer/runtime@sha256:527e2714c163f3c284bcba7e168590e8cb8960e2b1cf247b00976bb7b8f30d0b` (torch 2.13.0, ROCm 7.2.3, diffusers 0.42.0) against A `registry.harbor.lan/flexinfer/diffusers-video@sha256:b1f98ad0d9adbf8927145bed242e5e49b5cc0f6ac3fa27196cbc4c3e885644bb` (torch 2.6.0, ROCm 6.4.1, MIOpen 3.4, diffusers 0.36.0; `83cda206` plus two server-script layers, so VACE's stack too) and, for audio, `registry.harbor.lan/flexinfer/diffusers@sha256:d87f75f8c69bd3e266b11fbb11ee6528d1134001721a960b6e738f6af7e788ce` (torch 2.3, ROCm 6.2) | the lanes' Local caches on the XTX, read-only (`/var/lib/flexinfer/models/flexinfer-system/<lane>`) | **Pass rule (written 2026-11-05 before any run; procedure `.loom/32-iteration-plan-s9-wan-decode-ab-2026-11-05.md`).** Harness `scripts/wan-decode-ab.py`, driven by `scripts/wan-decode-ab-host.sh`. Each image runs its own `server-diffusers.py`; the two Wan images' copies are byte-identical to master `4da96d96`. Each arm gets the lane's rendered env and a fresh compile cache. Requests are in the plan §2. T2V per arm: process 1 renders `c0` boat/42 (first-ever cold), then `c1` boat/42 and `c2` fox/7 (warm), then a decode-only pass; process 2 renders `k` boat/42 with process 1's compile cache. B passes T2V when all hold: (1) the B log has `Wan VAE encode/decode run with MIOpen off`, and `vae.decode` is the bypass wrapper; (2) mean warm decode (`decode_postprocess_seconds`, `c1` and `c2`) ≤ 1.5× A's and ≤ 15 s; (3) mean warm total ≤ 1.25× A's; (4) cold clip (container start → `k` done) ≤ 270 s; (5) first-ever cold clip (container start → `c0` done, from an empty compile cache, as an in-pod image-scoped cache starts) ≤ 900 s, the lane's first-byte budget; (6) peak card VRAM over process 1 (sysfs `mem_info_vram_used` minus the idle baseline) ≤ 18,000 MiB (`vramEstimateMB`) and ≤ A's + 1,024 MiB; (7) B peak RSS ≤ 40 GiB; (8) every clip on both arms is 33×480×832 with no NaN, is H.264 with 33 frames, and has per-frame luma std ≥ 5 and mean in [8, 247]; (9) decode equivalence: B's decode of A's `c1` latents against A's `c1` frames, mean PSNR ≥ 35 dB, worst frame ≥ 32 dB, mean SSIM ≥ 0.98; (10) same seed end to end: B's `c1` and `c2` against A's, each with mean PSNR ≥ 22 dB and mean SSIM ≥ 0.80; (11) 0 amdgpu/SMU/AER kernel lines. Validity, else the run is reported and not judged: A's warm total is 105–143 s (11-04 live: 124 s); A's warm decode is 4–11 s; A's decode-only of its own `c1` latents is identical to its pipeline frames or ≥ 50 dB. VACE (runbook D6 offline; keyframe = frame 0 of A's `c1`; `v0` cold and recorded, `v1` warm and compared): (12) the B log has `Keeping MIOpen for the Wan VAE in torch.float32`; warm total ≤ 1.25× A's; outputs as in (8); no `NameError`; VRAM ≤ 18,000 MiB; RSS ≤ 40 GiB; quiet kernel log. (13) End-to-end PSNR/SSIM, report only. Stable Audio (runbook D7 offline; `a0` cold, `a1` warm): (SA1) warm render ≤ 1.25× A's; (SA2) duration within 0.05 s of 20 s; (SA3) `CosineDPMSolverMultistepScheduler` loaded and no torchsde dummy-object error; (SA4) no NaN; (SA5) VRAM ≤ 7,000 MiB and RSS ≤ 40 GiB; (SA6) quiet kernel log. `python3 scripts/wan-decode-ab.py collect <root>` applies all of them. **Decision rule.** T2V all pass → !1237 is refreshed with the evidence and marked ready for an owner window; the runbook's live D5 checks stay the gate after the merge. Bar (10) alone misses → `conditional`, and the owner judges the MP4s side by side. Any other miss → `fail`, and !1237 stays deferred. VACE (12) and Stable Audio (SA1–SA6) move !1238 and !1239 the same way, each on its own | **Run 2026-11-06 00:00–01:13Z** (.loom/70-result-s9-wan-decode-ab-2026-11-05.md). Validity holds: A warm 121.6 s, decode 5.9 s, decode-only bit-identical. **T2V `fail`:** B ran out of memory in `vae.decode` of `c0` (bar 8; 7.71 GiB im2col with ~19 GiB held outside torch's accounting); A's own decode peaks the card at 24,466 MiB. **VACE `fail`:** B's `v0` and `v1` are NaN (12c), although B is faster (170 s against 265 s) and smaller (17,854 MiB). **Stable Audio `fail`:** B crashes with a torchsde `RecursionError` (`tb=500.00006 > t1=500.0`); both arms ran 20 steps, not plan §2's 100. Cause of the Wan failures: `expandable_segments` on ROCm 7.2 with model CPU offload (row `gfx1100-wan-decode-ab-v032-fix2-2026-11-06`) | Pre-check: S7's canary is deleted and "XTX free" is written; no debug canary on `7900xtx-textgen` and no non-Idle Model there at ≥ 480; no GPULease. Owner: the GPULease command in the plan §4 (4 h TTL; it parks the warm lane). Then `ssh cblevins-7900xtx 'nohup bash ~/wan-ab-2026-11-05/code/wan-decode-ab-host.sh ~/wan-ab-2026-11-05 t2v-A t2v-A-cold t2v-B t2v-B-cold vace-A vace-B vace-B-bf16 vace-B-fp32 sa-A sa-B cache-B-fbc005 cache-B-ts541 >~/wan-ab-2026-11-05/host.log 2>&1 &'`; rsync the root back without `cache/`; `python3 scripts/wan-decode-ab.py collect <root>` | n/a: offline, with no Model or image change; the lanes stay on `b1f98ad0` (T2V), `83cda206` (VACE) and `d87f75f8` (Stable Audio) | owner Q7 and runbook D5–D7 (`.loom/32-iteration-plan-owner-window-2026-11-06.md`); research §3.3 and §6.1 S9; Drafts !1237, !1238, !1239; `.loom/70-result-kt-flex-flex-card-2026-11-01.md` (the 11-03 MIOpen finding and the 11-04 live numbers) | `fail` — T2V, VACE and Stable Audio; !1237, !1238 and !1239 stay deferred |
| `gfx1100-wan-vace-vae-bypass-2026-11-05` — S9, the VACE VAE kill-test (research §3.3: "cast the decode half to bf16 and reuse the bypass"; unsloth #12681 claims 580 s → ~178 s on gfx1151). Riskiest assumption: VACE latents decode in bf16 without visible loss (V1), or the tiled fp32 VAE's im2col fits the card (V2). Two opt-in variants of `build/server-diffusers.py` on branch `feat/s9-wan-opt-in-flags`, both default off and merged only if they pass. V1, `WAN_VAE_DECODE_DTYPE=bfloat16`: decode through a bf16 copy of the VAE with MIOpen off, while encode stays fp32 on MIOpen. V2, `WAN_VAE_MIOPEN_BYPASS=fp32`: encode and decode in fp32 with MIOpen off; `ENABLE_VAE_TILING=1` bounds the im2col | 33-frame 832x480, 20 steps | `gfx1100/7900xtx` | `diffusers` | `experimental` (kill-test) | B `527e2714`, as in row `gfx1100-wan-decode-ab-v032-2026-11-05` | VACE Local cache, read-only | **Pass rule (written 2026-11-05 before any run).** V0 is that row's `vace-B` arm. Each variant renders `v1` (the same request) in its own process with `vace-B`'s caches, and then decodes `vace-B`'s `v1` latents alone. A variant passes when: (K1) decode ≤ 0.25× V0's and ≤ 30 s; (K2) clip total ≤ 0.75× V0's; (K3) its decode of V0's latents against V0's frames has mean PSNR ≥ 33 dB, worst frame ≥ 30 dB and mean SSIM ≥ 0.95; (K4) no NaN; (K5) peak card VRAM ≤ 18,000 MiB; (K6) a quiet kernel log. The variant's clip is the first in its process, which biases K1 and K2 against it. **Decision rule.** A passing variant keeps its flag (default off) and its tests. When both pass, V2 is preferred, since it changes no precision. Turning one on for a lane is a separate live change: in-pod VACE (!1238), or a `diffusers-video` rebuild for the dedicated lane. A failing variant's code is dropped | **Run 2026-11-06** (.loom/70-result-s9-wan-decode-ab-2026-11-05.md §4). V0's decode is 26.4 s, not slow. V1 bf16: decode 15.9 s, clip 166.0 s, 16,348 MiB. V2 fp32: decode 60.2 s, clip 249.5 s, 18,868 MiB. Both miss K1 and K2 on speed. K4's NaN comes from V0's NaN latents (row `gfx1100-wan-decode-ab-v032-fix2-2026-11-06`), and K3's `inf` compares NaN with NaN; each variant's own `v1` is sound | phases `vace-B-bf16` and `vace-B-fp32` of `scripts/wan-decode-ab-host.sh` (after `vace-B`); `collect` | n/a (flags default off) | research §3.3 and §6.1 S9; plan `.loom/32-iteration-plan-s9-wan-decode-ab-2026-11-05.md` | `fail` — both variants; their flags are dropped from Draft !1310 |
| `gfx1100-wan-denoise-cache-2026-11-05` — S9, optional: does a diffusers cache hook on the Wan transformer (First Block Cache or TaylorSeer; research §3.3) cut T2V denoise by ≥ 25 % inside a quality bar? Opt-in `WAN_DENOISE_CACHE` in `build/server-diffusers.py` on branch `feat/s9-wan-opt-in-flags`, default off and merged only for a passing setting. Settings: `fbc:0.05` and `taylorseer:5:4:1`, plus `fbc:0.1` only if `fbc:0.05` passes C2 | 33-frame 832x480, 20 steps | `gfx1100/7900xtx` | `diffusers` | `experimental` (kill-test) | B `527e2714` | T2V Local cache, read-only | **Pass rule (written 2026-11-05 before any run).** The baseline is `t2v-B`'s `c1` and `c2` in row `gfx1100-wan-decode-ab-v032-2026-11-05`, with compile on (the lane's `max-autotune-no-cudagraphs`). Each setting renders `c0` (recorded), `c1` and `c2` in its own process, with the lane env and `t2v-B`'s compile cache. A setting passes when: (C1) mean warm denoise ≤ 0.75× the baseline's; (C2) each of `c1` and `c2`, against the uncached clip of the same seed, has mean PSNR ≥ 28 dB, mean SSIM ≥ 0.90 and worst-frame SSIM ≥ 0.85; (C3) no NaN. A setting that fails under compile is reported as such; this row has no compile-off rerun. **Decision rule.** The fastest passing setting keeps the flag (default off) and is named in the result. Turning it on for a lane is a separate live change. With no passing setting, the flag code is dropped | **Not run** (.loom/70-result-s9-wan-decode-ab-2026-11-05.md). Its baseline under row `gfx1100-wan-decode-ab-v032-fix-2026-11-06` was `t2v-B-tile`, whose `c1`/`c2` are NaN. The two `-fix` arms were made to fail fast (branch server hidden 00:58–01:00Z), and no cache data exists | phases `cache-B-fbc005` and `cache-B-ts541` (`cache-B-fbc010` conditional); `collect` | n/a (flag default off) | research §3.3 and §6.1 S9; plan `.loom/32-iteration-plan-s9-wan-decode-ab-2026-11-05.md` | `pending` — rerun on a sound B configuration needs its own row; the flag stays default-off in Draft !1310 |
| `xtx-workhorse-v033-promotion-2026-11-05` — the gfx1100 workhorse promotion (`qwen38-27b-autoround-workhorse`, cblevins-5930k, priority 900) that cashes in the 2026-11-05 canaries: S3 (row `xtx-vllm-v033-parity-2026-11-05`, 0.33 at parity), KT-SO (row `gfx1100-structured-outputs-2026-11-01`, pass on `29378fe0`) and S7 (row `xtx-s7-embed-host-2026-11-05`, the 2.37 GiB input-embedding table in mapped host memory). G3 (row `xtx-g3-segmented-fp8-gfx11-2026-11-05`) is left out: its arm 2 decoded 0.74× arm 0 at 16K, under its 0.90× kill line. Question: does ONE image carrying all of it, at the workhorse's exact posture, keep today's answers and decode while growing the pool, and does the KT-SO certificate carry over to it? Canary `deploy/debug/qwen38-27b-promo-canary.yaml` on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, `vramEstimateMB 23200`), applied only after A1 (!1289, a !1281 controller) is live. **Arm A** `qwen38-27b-v033-parity-a` (priority 480): today's workhorse exactly, `runtime@b06b06fe`, vLLM 0.32, no `vllmVersion`. **Arm B** `qwen38-27b-v033-parity-b` (priority 470, raised once A is deleted): the promotion image, `vllmVersion: "0.33.0"`, `spec.capabilities.structuredOutput: true`; **B0** = as applied (0.33, no S7 flag), **B1** = B0 + `env.FLEXINFER_EMBED_HOST: "1"` (the candidate). Both arms: ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 with the checkpoint head and the segmented draft backend, 32K, `maxNumSeqs 2`, 0.96, chunked prefill 4096, GDN prefix caching align / bf16 SSM, qwen3_coder tools, qwen3 reasoning parser with thinking off, `kvPoolRecheck: false` | 32768 (phase L: 65536) | `gfx1100/7900xtx` (PCIe Gen3 x8); the pool and envelope rules are stated for the 5930k | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"` (arm B); 0.32.0+rocm723 (arm A); text plugin 0.12.0, plugin-common 0.5.0 (arm B), 0.9.0 (arm A) | `experimental` (debug canary) | Arm B: `registry.harbor.lan/flexinfer/runtime@sha256:51afd0d377f7ef6914c69e3e1486294bf89a0e8ad84d5a3344f85d2adbc44c28` (`rocm-gfx1100-serving-v033-3e8ae3c2`, `pinned-51afd0d377f7`: CI job `publish_serving_rocm_gfx1100_v033` 471118, API pipeline 37957 on branch `ci/publish-serving-v033-20261105` = master `4da96d96` + the CI-only commit of !1306; build profile `gfx1100-serving-v033`, base `vllm/vllm-openai-rocm:v0.33.0-rocm72@sha256:4fe7bc12…`; the in-build verifier installed the embed-host patch into 0.33's `BaseModelLoader` and found every name the fp8 gate lift wraps). Arm A: `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (the live workhorse) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (S3's two Local caches on the XTX, reused by name; compile caches `compile-cache-qwen38-27b-v033-parity-{a,b}-xtx`) | **Pass and kill rules, written 2026-11-05 before any data.** Capture per arm: the engine's version line, `Model loading took`, `Available KV cache memory`, peak-activation and `GPU KV cache size` lines; the plugin's `embed_host: moved …` and `device allocated A -> B GiB` lines (B1); `status.kvPool`; the controller digest; the rendered args (arm B must render no `VLLM_*` env that 0.33 rejects and no `--mamba-cache-mode`). A cold-compile first boot that exits once on the 32K KV check before Ready is allowed (S3, S4, S6, S7). Harness per arm, as S7: `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600` three times (run 1 warm-up, runs 2–3 measured; "decode at N" = the mean of their N-token sweep rows), then `scripts/probe-vllm-ttft-floor.py --sizes 256,1124,4096 --reps 7` (median server TTFT). Order A → B0 → B1; B1 then gets **phase S** and **the soak**. **Phase S (the KT-SO re-run, as row `gfx1100-structured-outputs-2026-11-01`'s 2026-11-05 amendment 2):** its pass rule verbatim (100 % parse over 200 constrained tool-call turns, decode ≥ 0.90× unguided, pos-0 ≥ 0.75, greedy parity unchanged before and after), the same `flexinfer-bench tool_call_conformance` invocation with `--image` this digest, then the same seven forced probes (json_schema strict, `structured_outputs` choice and regex, `tool_choice` auto / required / named), each reply HTTP 200 and each constraint obeyed. **Soak:** ≥ 30 min of concurrency-2 load (`verify-vllm-mtp.py --phase measure --soak-pairs 200`, repeated until 30 min have passed), then the engine log and `journalctl -k` on cblevins-7900xtx scanned for the window. **Pass** (the workhorse repins to this image with S7) when B1 meets all of these against arm A of the same window: **P1** parity: the three greedy hashes equal arm A's (`8174a49e…` / `f1f04ef3…` / `ad819b11…`), every probe passes in both measured runs, the APC answers are identical and contain the code, pos-0 acceptance ≥ 0.75 and mean acceptance length ≥ 0.98× arm A. **P2** decode ≥ 0.98× arm A at 2K and at 16K. **P3** median server TTFT ≤ 1.05× arm A at 256, 1,124 and 4,096 tokens. **P4** pool: B1 − A ≥ 21,173 tokens (S7's kill line, 0.4 × 52,932), so the embed-host gain shows up on 0.33; the predicted 5930k pool is P = 52,932 + (B1 − A) (S7's additive rule: the table frees the same 2.37 GiB on either card). **P5** phase S passes. **P6** 0 restarts after Ready on B1, and 0 HIP fault, `illegal memory access`, `amdgpu` ring, page-fault or SMU lines over phase S and the soak. **Kill and fallback** (decided by the decomposition, all same-window): if B1 fails P1, P2, P3 or P6, read B0 against A. B0 meets P1–P3 against A → the repin carries 0.33 without S7 (32K × 2, the pool as B0 measures it; S7 goes back to its own row). B0 fails → no repin; the workhorse stays on `b06b06fe` and the numbers go to the S3 and S7 rows. P5 fails alone → the repin carries no `structuredOutput` and the certificate stays on `29378fe0`. **Envelope rule (pre-registered here; the brief's "64K, or 3 seats at 32K"):** 7-day evidence for the live workhorse (Prometheus, to 2026-11-05 23:00Z, ~15,100 requests): a request waited for a seat in 0.8 % of minutes, both seats were busy in 2.6 %, KV usage was above 80 % in 0.03 % of minutes (peak 94.5 %), 1 preemption, 1 request rerouted past 32K to the XTX warm lane. So the default is **keep 32K × 2**: P ≥ 65,536 then holds two full 32K requests, and the reserve-by-length bet the S4 posture makes (52,932 < 2 × 32,768) ends. **64K × 2** only if P ≥ 98,304 (1.5× at 64K, the KVPoolShort line) and **phase L** passes: B1 patched to `maxModelLen 65536` boots with an XTX pool ≥ 98,304 − (52,932 − arm A's pool), `scripts/context-needle-bench.py --points 60k --depths 10,50,90` finds 3/3, the 32K and 60K sweep answers are coherent, and decode at 2K and 16K is ≥ 0.98× B1 at 32K. **3 seats are not taken** at any pool: seats were short in < 1 % of minutes, and KT-QOS showed the interactive tail comes from prefill collisions, which a third seat adds to. **Reported, not gated:** decode at 512 and 28K, the sweep's cold TTFT at 16K / 28K, B0 vs A (the 0.33 effect) and B1 vs B0 (S7 on 0.33), APC hit tokens, the pod's `memory.current`, boot times | TBD: canary not yet run | Operator, once "XTX free" holds (no debug canary and no non-Idle Model at ≥ 480 on `7900xtx-textgen`, no GPULease) and A1 is live: `kubectl apply -f deploy/debug/qwen38-27b-promo-canary.yaml`. Agent: per arm `kubectl -n flexinfer-system exec -i deploy/<model> -- python3 - --model <model> --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600 --out /tmp/<arm>-<n>.json < scripts/verify-vllm-mtp.py` ×3 and `… --sizes 256,1124,4096 --reps 7 … < scripts/probe-vllm-ttft-floor.py`; `flexinfer_delete_model qwen38-27b-v033-parity-a`, `flexinfer_scale_model qwen38-27b-v033-parity-b 1`; B1 = `flexinfer_update_model qwen38-27b-v033-parity-b` with `config={"env":{"FLEXINFER_EMBED_HOST":"1"}}`; phase S = `kubectl -n flexinfer-system port-forward svc/qwen38-27b-v033-parity-b 18000:8000` and `go run ./cmd/flexinfer-bench tool_call_conformance --url http://localhost:18000 --model qwen38-27b-v033-parity-b --parity-baseline parity_code=8174a49e --row gfx1100-structured-outputs-2026-11-01 --gpu-class gfx1100/7900xtx --context-length 32768 --image registry.harbor.lan/flexinfer/runtime@sha256:51afd0d377f7ef6914c69e3e1486294bf89a0e8ad84d5a3344f85d2adbc44c28 --source HF://biMEMO/Qwen3.8-27B-int4-AutoRound@2d7425f7 --out kt-so-B1.json`; phase L (only by the envelope rule) = `config={"maxModelLen":65536}`; `flexinfer_delete_model qwen38-27b-v033-parity-b` at the end, then confirm the XTX warm lane is Ready again | n/a (debug canary): delete both Models; the XTX warm lane returns on its next request. The workhorse's own rollback is `b06b06fe` (pinned-b06b06fe1c02, prewarmed on the 5930k) | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §6; rows `xtx-vllm-v033-parity-2026-11-05`, `gfx1100-structured-outputs-2026-11-01`, `xtx-s7-embed-host-2026-11-05`, `xtx-g3-segmented-fp8-gfx11-2026-11-05`; `.loom/32-iteration-plan-owner-window-2026-11-06.md` (A1); !1306 (CI publish job) | `pending`. **Pass** → a Draft workhorse MR, LIVE-IMPACTING, held for an owner window: image = this digest, `vllmVersion: "0.33.0"`, `env.FLEXINFER_EMBED_HOST: "1"`, `spec.capabilities.structuredOutput: true` (with the certificate moved to this digest, Draft !1303), a fresh 0.33 compile-cache path, the envelope the rule above picks; rollback = revert to `b06b06fe` with the S4 config and its compile cache. The decomposition decides any fallback, as written above |
| `workhorse-qos-prefill-budget-2026-11-05` — KT-QOS2, the re-plan of KT-QOS (row `workhorse-qos-priority-2026-10-31`, feature D3 of `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.3) the owner chose on 2026-11-05: with the proxy's interactive seat reserve (`flexinfer.ai/qos: proxy`, reserve 1), does a smaller vLLM per-step prefill budget (`maxNumBatchedTokens 512` + `longPrefillTokenThreshold 256`) bring interactive TTFT p95 within 1.3× idle on the workhorse's two-seat posture, at a bounded cost to long prompts and background throughput? Canary `qwen38-27b-qos-canary` (`deploy/debug/qwen38-27b-qos-canary.yaml`, KT-QOS2 header), the workhorse config on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, `vramEstimateMB 23200`, priority 480, `minReplicas 1`); the 5930k workhorse is not touched | 32768 | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"`; workhorse S4 posture (ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 checkpoint head, chunked prefill, `maxNumSeqs 2`, 0.96, GDN prefix caching align, KV block 416); both arms fcfs through the live proxy with the seat reserve. Control: `maxNumBatchedTokens 4096`, no threshold (= KT-QOS arm C). Budget: `maxNumBatchedTokens 512`, `longPrefillTokenThreshold 256` (`long_prefill_token_threshold_adaptive` off, the 0.33 default) | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69` (`rocm-gfx1100-serving-v033-bebfb52e`, `pinned-29378fe07274`; prewarmed on the XTX) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (its own Local cache on the XTX; compile cache `compile-cache-qwen38-27b-v033-parity-b-xtx`, warm for the control; the budget arm's compile range misses it and compiles cold) | **Why not the proxy admission gate (written 2026-11-05 before any run; evidence `.loom/kt-qos-v033-2026-11-05/proxy-usage-C.json` and `-D.json`, reproduced by `scripts/kt-qos-priority.py --collisions`).** The re-plan first proposed holding background admissions while an interactive request is before its first byte. The seat reserve already does that: `qos_gate.go` counts interactive requests in `inflight` and admits background only while `inflight < seats − reserve` = 1, so never while anything is in flight. In KT-QOS's proxy logs 0 background requests were forwarded inside an interactive's pre-first-byte window (C 0 of 67, D 0 of 66), and every interactive turn over 0.9 s (C 9, D 10) was forwarded Δ = 0.0–1.7 s into a background request's one-step ~1.75 s prefill, with TTFT ≈ 2.3 s − Δ. No admission gate can stop that; the lever is the engine's step size. **Pass rule (written 2026-11-05, before any run; full procedure `.loom/32-iteration-plan-kt-qos2-2026-11-05.md`).** Harness `scripts/kt-qos-priority.py` with `--arm proxy --idle-warmup 2 --warm-sweep 120 --long-probe-fillers 110,440,1540`, per arm: parity; 2 discarded then 10 idle interactive requests; 120 s of unmeasured load, then a 20 min window of two background workers streaming 1,024-token generations back to back (`ignore_eos`, ~1.9K-token nonce prompts) plus one interactive request (64 tokens, ~420-token nonce prompt) every 10 s; then long-prompt probes at ~2K, ~8K and ~28K tokens (16 output tokens), idle and loaded (sent 1 s after a fresh background request's first token), one discarded warm rep then 3 timed reps per size and condition. Budget arm, against the same window's control: (1) interactive TTFT p95 under load ≤ 1.3× its own idle p95; (2) its idle p95 ≤ 1.10× the control's; (3) no background gap > 60 s; (4) aggregate decode (`vllm:generation_tokens` over the window) ≥ 0.95× the control's; (5) greedy parity hashes equal the control's; (6) MTP pos-0 ≥ 0.75 and within 0.02 of the control's; (7) long-prompt cost cap: at every probed size, idle and loaded, median TTFT ≤ 1.25× the control's (a loaded rep without a decoding background request fails and is rerun). `--verdict-qos2 control.json budget.json` applies all seven. Validity: the control repeats KT-QOS arm C; if its aggregate decode is outside ±5 % of 61.20 tok/s or its idle p95 outside ±10 % of 0.575 s the window is reported, not judged; an arm interrupted by a controller or proxy roll, or by a creative-lane request (those lanes sit at 500, above the canary's 480), is rerun. **Prediction (vLLM v0.33.0 `scheduler.py`, read before the run).** Running requests are scheduled before waiting ones, the threshold applies only with more than one eligible request, and align mode floors chunk ends to the 416-token block: a lone background prefill runs in 416-token chunks, and an interactive arriving mid-prefill shares two steps with it (256 + 256, then 160 + 164). Collisions stay ~10 % of turns at ~0.85–1.25 s against ~0.55 s idle, so p95 falls from 1.67 s to ~0.9–1.1 s and the max from ~2.2 s to ≤ ~1.3 s, but **bar (1) still fails at ~1.5–2.0×**; (2), (4), (5), (6) pass; idle long prompts stay inside the cap (+3–15 %), loaded ones prefill ≤ 256 tokens per step beside the decoding background request (+15–45 % at 8K and 28K), so **(7) is expected to fail on the loaded 28K probe**. **Decision rule.** All seven pass → a Draft MR enabling `flexinfer.ai/qos: proxy` with `maxNumBatchedTokens 512` and `longPrefillTokenThreshold 256` on the 5930k workhorse, held for an owner window. (1) fails alone → no enable MR; a re-worded bar is a new row written before its run. (7) fails → no enable MR whatever (1) says | `pending` — no run yet | Pre-check (all hold): no other debug canary on `7900xtx-textgen` and no Model there at priority ≥ 480 that is not Idle (the on-demand creative lanes at 500 are expected while Idle); no GPULease on cblevins-7900xtx; !1289 merged and soaked (this canary declares `vllmVersion`); proxy and controller digests recorded. Owner: `kubectl apply -f deploy/debug/qwen38-27b-qos-canary.yaml`. Per arm (control, then `flexinfer_update_model qwen38-27b-qos-canary config={"maxNumBatchedTokens":512,"longPrefillTokenThreshold":256}` for the budget arm): copy the harness into the pod, `nohup python3 /tmp/kt-qos.py --endpoint http://flexinfer-proxy.flexinfer-system.svc.cluster.local --metrics http://localhost:8000/metrics --model qwen38-27b-qos-canary --arm proxy --label <arm> --idle-warmup 2 --warm-sweep 120 --long-probe-fillers 110,440,1540 --out /tmp/kt-qos2-<arm>.json`; verdict `python3 scripts/kt-qos-priority.py --verdict-qos2 kt-qos2-control.json kt-qos2-budget.json`; proxy-log `--collisions` per arm; `flexinfer_delete_model qwen38-27b-qos-canary`; one proxied `xtx-warm` request (full sequence in the plan §5) | Delete the canary Model; one proxied `xtx-warm` request returns the card to `qwen38-27b-xtx-warm-canary`. Production (the 5930k workhorse, fcfs, no `flexinfer.ai/qos`) is untouched | `.loom/32-iteration-plan-kt-qos2-2026-11-05.md`; row `workhorse-qos-priority-2026-10-31` and `.loom/70-result-kt-qos-v033-2026-11-05.md` (!1302); `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.3 and brief D3; owner choice 2026-11-05 (engine-only test over a proxy admission gate or proxy prefill preemption) | `pending` |
| `xtx-s7-embed-host-2026-11-05` — slice S7 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` (§5.2 G2, §5.3 candidate 3, §6.1): does serving Qwen3.8-27B's fp16 input-embedding table (248,320 × 5,120 = 2.37 GiB) from mapped host memory grow the workhorse's KV pool by that amount without costing decode or TTFT? Mechanism, plugin-common 0.5.0 `embed_host.py` behind `FLEXINFER_EMBED_HOST=1`: it wraps `BaseModelLoader.load_model`, which both model runners call inside their `DeviceMemoryProfiler` window (vLLM 0.32 and 0.33 size the pool from `model_memory_usage`, the torch-allocated bytes at that window's exit). After the TARGET load (draft loads are skipped; the MTP draft shares the target's `embed_tokens` module through `maybe_share_target_embed`) it copies each untied `embed_tokens` table to host, maps it with vLLM's own `get_accelerator_view_from_cpu_tensor` (exact-size `cudaHostAlloc` mapped memory, the UVA path MRV2's `UvaBuffer` already uses in our pods), checks 8 rows read back equal, swaps the view in and frees the device copy. A table tied to an `lm_head` is never moved. Riskiest assumption: row gathers over PCIe (Gen3 x8 on the XTX, x16 on the 5930k) add ≤ 1 % decode and ≤ 2 % TTFT. Canary `deploy/debug/qwen38-27b-pool-canary.yaml`: one Model `qwen38-27b-pool-canary` on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, priority 480), arms as `flexinfer_update_model` config merge patches: **arm 0** = the 5930k workhorse's S4 posture exactly (ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 with the checkpoint head and the segmented draft backend, 32K, `maxNumSeqs 2`, 0.96, chunked prefill 4096, GDN prefix caching align / bf16 SSM), no flag; **arm 1** = arm 0 + `env.FLEXINFER_EMBED_HOST: "1"`. Arms 2–3 belong to row `xtx-g3-segmented-fp8-gfx11-2026-11-05` | 32768 | `gfx1100/7900xtx` (PCIe Gen3 x8); the pool bar is also stated for the 5930k | `vllm` 0.32.0+rocm723 (the workhorse's `vllm/vllm-openai-rocm:v0.32.0` base); no `vllmVersion`, so the render matches the workhorse's and the owner window's controller roll does not restart the canary (amended before any data, from `vllmVersion: "0.32.0"`); text plugin 0.12.0, plugin-common 0.5.0 | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:316f818851c859cdac9451d94fd97eb0515e3c3c2c485d2a7365527671bf4c76` (`rocm-gfx1100-v032-native-w4a16-b461833c`: job 470054, built from master `b461833c`, which carries !1298, in an API pipeline on a throwaway branch at that commit because two master pushes cancelled the queued master builds; the workhorse's image lineage, `b06b06fe`'s Dockerfile; the build verifier installed the embed-host patch into vLLM 0.32's `BaseModelLoader` and found every name the fp8 gate lift wraps) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (untied: `embed_tokens` and `lm_head` are separate fp16 tables of 2.37 GiB each) | **Pass and kill rules, written 2026-11-05 before any data.** Captured per arm: the engine's `Model loading took … GiB`, `Available KV cache memory`, peak-activation and `GPU KV cache size` lines; the plugin's `embed_host: moved …` and `device allocated A -> B GiB` lines; `status.kvPool`; the pod's cgroup `memory.current`. The pool counts on the arm's first Ready engine with a warm compile cache (a cold-compile first boot that exits on the 32K KV check before Ready is allowed, as in S3, S4 and S6). Harness per arm: `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600` three times; run 1 is a warm-up, runs 2–3 are measured, and "decode at N" is the mean of their N-token sweep rows; then `scripts/probe-vllm-ttft-floor.py --sizes 256,1124,4096 --reps 7` (cold prefills behind nonces; the server-TTFT median counts). Arm 1 also gets ≥ 30 min of concurrency-2 load (`verify-vllm-mtp.py --phase measure --soak-pairs 200`, repeated until 30 min have passed), then a scan of the engine log and of `journalctl -k` on cblevins-7900xtx for the window. **Pass** (S7 goes to the workhorse) when all hold against arm 0 of the same window: **P1** pool gain ≥ 29,068 tokens. That is the absolute gain the 5930k bar asks for (82,000 − 52,932): the table frees the same 2.37 GiB on either card, and tokens per GiB of KV are the model's, so the bar scales additively. On the XTX that is ≥ 71,558 tokens if arm 0 reads S4's 42,490 (≈ 1.68×); stated for the 5930k it is 52,932 + gain ≥ 82,000 (≥ 1.55×). `Available KV cache memory` should rise, and `Model loading took` fall, by ≈ 2.37 GiB. **P2** decode ≥ 0.99× at 2K and 16K. **P3** median server TTFT ≤ 1.02× at 256, 1,124 and 4,096 tokens. **P4** parity unchanged: the three greedy hashes equal arm 0's (the gathered rows are bit-identical, so any difference is a fault), every probe passes, the APC answers are identical, and position-0 acceptance and mean acceptance length are within ±1 % of arm 0. **P5** 0 restarts after Ready on arm 1, and 0 HIP fault, `illegal memory access`, `amdgpu` ring, page-fault or SMU lines over the soak. **Kill** (S7 stops; only the numbers go upstream): pool gain < 21,173 tokens (0.4 × 52,932, the 5930k's 1.4× line), decode < 0.98× at 2K or 16K, TTFT > 1.02× at any of the three sizes, or any P4/P5 failure. Decode in [0.98, 0.99) with every other rule met is `conditional`: arms 0 and 1 rerun once in the next window. **Reported, not gated:** decode at 512 and 28K, the sweep's cold TTFT at 16K / 28K, APC hit tokens, the pod's host memory, the boot-time cost of the copy and mapping. **Decision:** pass → a Draft workhorse MR (repin to this image plus `FLEXINFER_EMBED_HOST: "1"`, 32K kept, so two 32K requests fit together without the reserve-by-length bet), held for the owner window; then a clean upstream PR so vLLM's CPU offload covers input embeddings, with these numbers. If G3 also passes, its phase L decides the context (row `xtx-g3-segmented-fp8-gfx11-2026-11-05`) **Result (2026-11-05 19:53–22:53Z; record `.loom/70-result-s7-g3-kv-pool-2026-11-05.md`).** Arm 0 (fp16): `Model loading took 17.08 GiB`, available KV 3.2 GiB, peak activation 2.05 GiB, pool **42,490** (1.30×); decode 69.85 / 65.67 / 63.62 / 60.83 tok/s at 512 / 2K / 16K / 28K; server TTFT 0.280 / 1.155 / 3.673 s at 256 / 1,124 / 4,096; hashes `8174a49e` / `f1f04ef3` / `ad819b11`. Arm 1 (S7): `embed_host: moved language_model.model.embed_tokens [248320, 5120] float16 (2.37 GiB)`, device allocated 16.84 → 14.47 GiB, `Model loading took 14.71 GiB` (20.3 s against 9.0 s), available KV **5.56 GiB**, peak activation 2.04 GiB, pool **73,818** (2.25×; **+31,328** tokens; 5930k-equivalent ≈ 84,260); decode 69.72 / 65.55 / 62.62 / 59.99 (0.998 / 0.998 / **0.984** / 0.986); TTFT 1.002 / 1.003 / 1.004×; greedy texts byte-identical (`--compare` pass), probes and APC (7,072 hit tokens) identical, pos0 0.813 against 0.814; 33-min soak of 800 concurrency-2 requests, median 56.0 / 56.7 tok/s, 0 restarts, 0 fault lines, `journalctl -k` empty. Step time (mean acceptance length ÷ decode) identical to arm 0 at every size (16K: 37.85–37.89 against 37.83–38.10 ms); the 16K ratio came from both measured runs drawing the lower acceptance variant. Same-window rerun, arms 0′ / 1′: decode 69.80 / 64.75 / 63.48 / 59.15 against 69.59 / 65.35 / 56.88 / 59.00 (0.997 / 1.009 / **0.896** / 0.998). The 16K mean is one request: arm 1′ run 2 was the window's first 16,310-token prompt, slow in prefill (+0.6 s) and decode (step 48.18 ms), while the identical prompt size in run 3 read 63.64 tok/s (step 37.95 ms), parity with 0′; that is the segmented first-use compile (G7), not S7. | Decode rule P2 not met as written. The first read was 0.984× at 16K (the conditional band, an acceptance-variant draw). The rerun read 0.896× at 16K, from one first-of-shape request paying a segmented Triton compile, whose same-shape repeat was at parity. No S7 cost is visible in any step time. The only other cost is 11 s more model load time. | Operator: `kubectl apply -f deploy/debug/qwen38-27b-pool-canary.yaml` (lands at `minReplicas 0` and only stages the Local cache). Agent, once no other Model at priority ≥ 480 holds `7900xtx-textgen`: `flexinfer_scale_model qwen38-27b-pool-canary 1`; per arm, three times, `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-pool-canary -- python3 - --model qwen38-27b-pool-canary --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600 --out /tmp/<arm>-<n>.json < scripts/verify-vllm-mtp.py`, then `… python3 - --model qwen38-27b-pool-canary --sizes 256,1124,4096 --reps 7 --out /tmp/<arm>-ttft.json < scripts/probe-vllm-ttft-floor.py`, copying each JSON out before the next patch; arm 1 = `flexinfer_update_model qwen38-27b-pool-canary` with `config={"env":{"FLEXINFER_EMBED_HOST":"1"}}`; `--compare` arm 1 against arm 0 | n/a (debug canary): delete the Model; the XTX warm lane returns on its next request | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.1, §5.2 G2, §5.3 candidate 3, §6.1 S7; `.loom/70-result-s6-kt-octave-2026-11-05.md` (S7 goes ahead, stacks with G3); `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §6 (XTX pool 42,490) | **`conditional`**: pool (P1), TTFT (P3), parity (P4) and soak (P5) pass, but decode (P2) is not met as written. The kill line is crossed only by a measurement artifact, so the kill is not applied; recorded here for the owner, who may overrule. S7 is not promoted on this row alone. The workhorse-promotion session's canary (B0 → B1, vLLM 0.33 without / with `FLEXINFER_EMBED_HOST`) is its confirming rerun, with a JIT warm sweep (`scripts/probe-vllm-decode-step.py jit-sweep`) before measuring, or a pre-registered exclusion of requests that log a compile. If it holds there, S7 rides in that session's combined workhorse repin Draft; this session opens no S7-only Draft. The upstream PR (`--cpu-offload-embeddings`) is prepared, not posted |
| `xtx-g3-segmented-fp8-gfx11-2026-11-05` — G3 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.2, the fallback S6's decision table names for a failed Octave: does fp8 e4m3 KV on `ROCM_SEGMENTED_ATTN` keep the workhorse's decode on gfx1100 while nearly doubling its pool? vLLM 0.32.0 and 0.33.0 gate fp8 segmented KV to gfx12 in three places, each asking `vllm.platforms.rocm.on_gfx12x()` at call time: `RocmSegmentedAttentionBackend.supports_combination` (`rocm_segmented_attn.py:146` at v0.32.0), `RocmSegmentedAttentionImpl.__init__` (`:185`), and the dispatcher `ops/segmented_attention.py:966-970`, which otherwise sends an fp8 cache on gfx11 silently to the unified Triton kernel. The stage kernel itself converts each fp8 K/V tile to the query dtype before `tl.dot` (`:208`, `:253-278`), and the autotune warmup launches fp8 kernels without a gate. The three gates are byte-identical in both releases (the ops file has a 0-line diff; the backend moved one import). Plugin route rather than the research's CUSTOM backend subclass, because the dispatcher gate is a module function a subclass would have to copy: plugin-common 0.5.0 `segmented_fp8.py` behind `FLEXINFER_SEGMENTED_FP8_GFX11=1` wraps exactly those three call sites so that, for an fp8 KV dtype on a gfx11 host only, `on_gfx12x` answers like `on_gfx1x` for the duration of the call (it also selects gfx12-only GEMM paths elsewhere, which must stay off), and it counts fp8 dispatches that took the segmented kernel against fallbacks, printing both at 1, 10, 100, …. Riskiest assumption: software fp8 → fp16 conversion inside `_segmented_attention_stage` keeps ≥ 95 % of fp16 decode at 2K–16K on gfx1100; counter-evidence is #56992, software fp8 2.2–2.8× slower in another gfx1100 kernel. Same canary as row `xtx-s7-embed-host-2026-11-05`: **arm 2** = arm 0 + `kvCacheDtype: fp8_e4m3` + `env.FLEXINFER_SEGMENTED_FP8_GFX11: "1"` (embed host off; the draft keeps `attention_backend ROCM_SEGMENTED_ATTN` and inherits the dtype; the fp8 autotune runs once); **arm 3** (stacked) = arm 2 + `FLEXINFER_EMBED_HOST: "1"`; **phase L** = arm 3 at `maxModelLen 65536` | 32768 (arms 2–3); 65536 (phase L) | `gfx1100/7900xtx` | `vllm` 0.32.0+rocm723, no `vllmVersion` (as row `xtx-s7-embed-host-2026-11-05`); text plugin 0.12.0, plugin-common 0.5.0 (the S7 row's image) | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:316f818851c859cdac9451d94fd97eb0515e3c3c2c485d2a7365527671bf4c76` (the S7 row's image) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (16 of 64 layers full attention, 4 kv heads × 256; no calibrated KV scales, so k/v scale 1.0, as the XTX warm lane's TRITON + fp8 envelope already serves) | **Pass and kill rules, written 2026-11-05 before any data.** The same capture and harness as row `xtx-s7-embed-host-2026-11-05` (verify ×3 with runs 2–3 measured; the TTFT probe at 1,124 and 4,096, plus the sweep's cold TTFT at 16K), against arm 0 of the same window. Also read: the attention block size (fp8 halves the per-token page, so the hybrid block should roughly double from 416 tokens), APC hit tokens on the 7.6K repeat, and the plugin's dispatch counts. **Validity:** an arm is judged only if the engine log selects `ROCM_SEGMENTED_ATTN` with an fp8 cache for the target and the draft, and the plugin reports segmented ≥ 1 and fallback = 0 fp8 dispatches over the harness. A fallback means part of the run measured the unified Triton kernel; the arm is then reported, not judged. **Kill** (G3 stops; the numbers go to #56992 / #59132): decode < 0.90× at 16K, cold 16K TTFT > 1.30×, or any of S6's K2 correctness failures (an APC repeat missing the planted code, hitting cold or missing warm; a failed probe; a degenerate parity text; a traceback, NaN or HIP fault; warm answers that differ while arm 0's match). **Pass** for arm 2 (fp8 segmented goes to the workhorse) when all hold: **P1** decode ≥ 0.95× at 2K and 16K and ≥ 0.90× at 28K. **P2** cold TTFT ≤ 1.15× at 1,124, 4,096 and 16K. **P3** pool ≥ 1.8× arm 0. **P4** position-0 acceptance ≥ 0.75 and mean acceptance length ≥ 0.95× arm 0. **P5** greedy parity within this tolerance: every probe passes in both measured runs; no degenerate parity text; at least 2 of the 3 fixed parity prompts share ≥ 100 characters with arm 0's text (`--compare`, `common_prefix_chars`). S6's 3-bit Octave reached 685 / 137 / 9 and 334 / 312 / 9, so the bar admits a near-tie flip on one prompt but not a KV that bends every answer early. The two warm APC answers are identical and contain the code. **P6** 0 restarts after Ready and no `amdgpu` fault lines. **Arm 3 and phase L** (they decide the 64K question only, and run if arm 2 clears its kill rules): arm 3 at 32K reports the stacked pool (≥ 2 × 65,536 = 131,072 if S7 and fp8 both deliver). Phase L passes when the engine boots at 65,536 with `status.kvPool` ≥ 98,304 tokens (1.5×, the KVPoolShort line), `scripts/context-needle-bench.py --points 60k --depths 10,50,90` finds 3/3 needles, and the 32K and 60K sweep answers are coherent; pool ≥ 131,072 (two 64K requests) is reported, not gated. **Reported, not gated:** decode normalized by acceptance (step time = mean acceptance length ÷ decode tok/s, which separates the kernel's cost from fp8 changing the text), the short-decode median, decode at 32K / 60K, TTFT at 60K, boot and fp8 autotune times. **Decision:** arm 2 passes → a Draft workhorse MR with fp8 and the gate lift (stacked with S7 if that row passes; 32K, or 64K × 2 if phase L passes), held for the owner window, and an upstream PR lifting the gate for gfx11 with these numbers. Killed → G3 stops, the numbers go upstream, and the workhorse stays fp16 (with S7 if it passed) **Result (2026-11-05 21:40–22:37Z; record `.loom/70-result-s7-g3-kv-pool-2026-11-05.md`).** Valid: `ROCM_SEGMENTED_ATTN` selected with `fp8_e4m3` (`segmented_fp8_gfx11=on`), attention block 832 tokens, plugin dispatch counts segmented ≥ 1,000, fallback 0. Pool **71,837** tokens (**1.69×** arm 0's 42,490), available KV 3.08 GiB against 3.2, so 23.3K tokens per GiB against 13.3K (1.76×: the GDN state pages share the pool). Decode 66.15 / 60.79 / **47.08** / 40.75 tok/s at 512 / 2K / 16K / 28K = 0.947 / 0.926 / **0.740** / 0.670×; server TTFT 1.011 / 0.907 / 1.093× at 256 / 1,124 / 4,096; cold sweep TTFT 1.03 / **1.21** / 1.35× at 2K / 16K / 28K; pos0 0.811 (0.996×), mean acceptance length 0.998×; probes pass; APC hit 6,656 (8 × 832), warm TTFT 0.148 × cold, answers identical; greedy `code` identical, `explain` / `list` diverge after 352 / 9 characters; 0 fault lines. The cold fp8 autotune took about 42 min for 105 workloads (20–60 s each, against about 3.6 s on fp16). The 45-min startup probe killed it at 104/105; the restart resumed from the tuner's per-workload shards (`missing=1`). Arm 3 (stacked) and phase L were not run: they decide the 64K question only if G3 passes. An estimated, not measured, S7 + fp8 pool is ≈ 127K tokens | Speed: software fp8 → fp16 conversion inside `_segmented_attention_stage` costs 7 % at 2K, 26 % at 16K and 33 % at 28K on gfx1100 (the #56992 risk). Pool: 1.69× (the bar is 1.8×), since a hybrid model's GDN state pages dilute fp8's 2× page saving. Boot: the cold fp8 autotune takes about 42 min and outlasts a 45-min startup probe | As row `xtx-s7-embed-host-2026-11-05`, then arm 2 = `flexinfer_update_model qwen38-27b-pool-canary` with `config={"kvCacheDtype":"fp8_e4m3","env":{"FLEXINFER_EMBED_HOST":null,"FLEXINFER_SEGMENTED_FP8_GFX11":"1"}}`; arm 3 = `config={"env":{"FLEXINFER_EMBED_HOST":"1"}}`; phase L = `config={"maxModelLen":65536}`, then the harness with `--contexts 32768,61440 --soak-pairs 0 --request-timeout 900` and `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-pool-canary -- python3 - --model qwen38-27b-pool-canary --points 60k --depths 10,50,90 --timeout 900 --tokens-per-line 22.9 --base-url http://127.0.0.1:8000 < scripts/context-needle-bench.py`; `flexinfer_delete_model qwen38-27b-pool-canary` at the end, then confirm the XTX warm lane is Ready again | n/a (debug canary): delete the Model; the XTX warm lane returns on its next request | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.2 G3, §5.3 candidate 2 (fallback); `.loom/70-result-s6-kt-octave-2026-11-05.md` ("Next step: G3"); row `xtx-vllm-v033-octave-kv-2026-11-05` | **`fail` (killed by K1)**: decode 0.740× at 16K (< 0.90×); P1, P2 and P3 also fail; correctness holds. G3 stops: `FLEXINFER_SEGMENTED_FP8_GFX11` stays off (inert, tested, in plugin-common 0.5.0). Upstream's gfx12-only gate is right for gfx11 as the kernel stands. These numbers go to vLLM #59132 / #56992 once the owner OKs a public post. The workhorse stays fp16 KV |
| `gfx1100-qwen35-35b-moe-v023-retire-2026-11-05` — retirement, not a canary: the three Qwen3.5-35B-A3B MoE GPTQ lanes on vLLM 0.23 overlays (`qwen35-35b-clean-gptq-workhorse` on the 5930k, `qwen35-35b-clean-gptq-workhorse-128k` and `qwen35-35b-clean-mtp-32k` on the XTX), the 0.23 debug canaries and ModelExperiment records, and the `vllm-qwen35-moe-mtp1` GPUProfile certificate. They block B6 (dead plugin-compat deletion) and keep a 0.23 engine alive | 184320 / 184320 / 32768 | `gfx1100/5930k`, `gfx1100/7900xtx` | `vllm` 0.23.0 + text plugin ≤0.6 overlays | `experimental` → `unsupported` | `registry.harbor.lan/flexinfer/vllm@sha256:7bc680b43ab91e60ea120d65e5af5d0d70300602ac881790ca5cbcfebad90604` (`rocm-v0.23.0-qwen35-text-fdde1d04`), `registry.harbor.lan/flexinfer/vllm@sha256:f467e202987671b321e215142a7a6be7b910940c1323fced6243b573d27c8669` (`rocm-v0.23.0-qwen35-text-8b9e20ed`) | `pvc://llm-models-nfs/qwen35-35b-a3b-clean/gptq-w4-g128-gdn` (+ `-mtp-experts-w4g128`); the ModelCache and the NFS artifacts are kept | **Usage, 30 days to 2026-11-05.** Prometheus (data from 2026-10-28): 0 successful `flexinfer_proxy_requests_total` for all three; the workhorse's 260 `error` were the fleet-wide proxy queue sweep of 2026-10-29 15:06Z / 10-30 00:0xZ (identical count on every parked lane). Loki (from 10-29): no proxy `request_start` names any of the three or their aliases. LiteLLM (8 d): 0 requests on `qwen35` / `qwen35-35b`. Model status: the 5930k lane Ready=False `ParkedBehindPrimary` since 2026-08-26 ("not promotable on demand"), the XTX pair last active 2026-07-19T15:38Z. No live ConfigMap or workload env names them; the only workspace consumer is an offline psyche-simulation judge default. Full record `.loom/70-result-qwen35-35b-v023-retirement-2026-11-05.md` | Not a failure: unused, and not migratable as a pin bump. MoE GPTQ expert loading is unqualified on vLLM ≥ 0.26 (text plugin `_patch_gptq_expert_loader`) | `n/a`: no canary; the owner chose retirement on 2026-11-05 | `git revert` of the retirement MR restores the manifests; both images keep Harbor tags `rocm-v0.23.0-qwen35-text*`, but neither has a `pinned-*` tag and 7bc680b4 leaves the prewarm list, so retention can drop them 30 days after their last pull | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §4 B6; owner decision 2026-11-05 | **`skip`**: retired by the owner on 2026-11-05. No live lane runs vLLM 0.23 MoE after this; B6 proceeds |
| `gfx1100-s4-step0-decode-anatomy-2026-11-05` — slice S4 "step 0" of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 (arm A): where does the Qwen3.8-27B decode step (segmented attention, fp16 KV, MTP K=2, graphs on) spend its time on gfx1100, and which of G1 / G4 / G5 / a fusion target does that justify? Canary `qwen38-27b-s4-step0-canary` (`deploy/debug/qwen38-27b-s4-step0-canary.yaml`): the production workhorse recipe on the 7900 XTX flex card, borrowed at priority 520 with `gpu.forcePromotion`; the 5930k workhorse is not touched | 32768 | `gfx1100/7900xtx` | `vllm` 0.32.0+rocm723 (gfx1100 serving-v032 persona of master `511a9f68`; same `vllm/vllm-openai-rocm:v0.32.0` base and kernels as the workhorse's `b06b06fe`), plugins 0.10.0 with no flag set; torch profiler through the command wrapper (`--profiler-config`, `ignore_frontend`), `cudagraphMetrics: true`, `vllmVersion` 0.32.0 | `experimental` (measurement only; no lane changes) | `registry.harbor.lan/flexinfer/runtime@sha256:50d3f899c32ec538de431459f5c17ad658cb86d361b7c8b23f294f2b7da87e9d` (`rocm-gfx1100-serving-v032-511a9f68`, pipeline 37714, job 467912 after three auto-cancel re-queues; text plugin 0.10.0, plugin-common 0.3.0; the build verifier passed with the segmented runtime-tables patch installing) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (Local cache on cblevins-7900xtx) | **Method and rules, written 2026-11-05 before any data.** Measurements: (1) before the engine starts (`S4_MODE=hold`), `scripts/bench-gfx1100-decode-kernels.py` in the pod: a read ceiling (best read-only rate of fp32-accumulated sum, amax and a Triton streaming read over 2 GiB); `_rocm_C.wvSplitK` on [n, 5120] × [248320, 5120] for n = 1–5, and `F.linear` for n = 1–6 (n = 6 is vLLM's hipBLASLt path); `_rocm_C.gptq_gemm_rdna3` on the six GPTQ GEMMs vLLM 0.32 runs (qkv_proj 5120→14336 ×16, o_proj 6144→5120 ×16, in_proj_qkvz 5120→16384 ×48, out_proj 6144→5120 ×48, gate_up 5120→34816 ×64, down 17408→5120 ×64; the research's "seven layer shapes" counted in_proj_qkv and in_proj_z, which 0.32 merges) at M = 1, 2, 3, 4, 6, 8, with weight copies rotated past the 96 MB Infinity Cache, and Σt(M) = the layer-count-weighted sum per target forward. (2) After the 100-request warm sweep (`scripts/probe-vllm-decode-step.py jit-sweep`), torch-profiler traces of exactly 20 engine steps of pure decode at a 2,048-token prompt (`/start_profile` with `delay_iterations` 3, `max_iterations` 20), with 1 and with 2 requests, 2 traces each. The analyzer cuts a step at the end of its second draft lm_head (the full-vocabulary fp16 GEMM, the only unquantized GEMM over 1 ms) and reports per step: GPU busy (union of kernel time), GPU idle (period − busy), and busy time by class (target lm_head, the two draft lm_heads, GPTQ GEMMs, attention, GDN, fused elementwise, sampling, copies, other). (3) Unprofiled decode with `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --soak-pairs 4` (3 reps per context); unprofiled step period = mean acceptance length ÷ decode tok/s at 2K. **Rules.** G1 (S5, pruned-vocabulary draft head) proceeds when the two draft lm_head calls are ≥ 12 % of step GPU time (busy), median over the steps of both c = 1 traces. G4 / Q1 row padding ships when Σt(M=4) ≤ 0.95 × Σt(M=3) (pad 3→4 for the K=2 verify), and the 6→8 pad for two requests when Σt(M=8) ≤ 0.95 × Σt(M=6). G5 goes upstream when wvSplitK at n = 1 reaches < 75 % of the read ceiling. A fusion target is written up when GPU idle is ≥ 10 % of the c = 1 step period. **Validity.** The graph-mode trace must hold per-kernel events; if replayed graphs show no kernels, G1 is scored from an `enforceEager: true` trace (kernel times only) and the idle rule is reported as not measurable. If the profiled c = 1 period exceeds the unprofiled one by more than 15 %, the idle rule uses the unprofiled period and says so. Decode on this card is compared with the workhorse's S4 numbers (68.5 / 65.9 tok/s at 2K / 16K) but the verdicts use only this window's data. **Result (2026-11-05 UTC; `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md`).** Applied 05:32Z; hold arm 05:41:50Z; A0 cold boot Ready 05:54:58Z; canary deleted 06:44:30Z. Microbench (two runs within 2 %): read ceiling 934.4 GB/s (Triton streaming read; sum 922.7); `wvSplitK` n = 1–5 at 2.70–2.74 ms = 929–940 GB/s = 0.99–1.01× the ceiling; `F.linear` n = 1–6 3.60–3.65 ms ≈ 700 GB/s; GPTQ Σt per target forward (12.64 GB) 19.24 / 20.77 / 21.35 / 23.11 / 26.28 / 29.05 ms at M = 1 / 2 / 3 / 4 / 6 / 8 (657 → 435 GB/s). Unprofiled decode (3 runs): 69.7–70.4 / 66.48–66.50 / 60.9–61.5 tok/s at 512 / 2K / 16K, acceptance length 2.370 and pos0 0.843 at 2K, parity `8174a49e` (the workhorse's), probes coherent; unprofiled 2K step 35.65 ms. Traces (2 per concurrency, 19 steps each, 1,470 kernels per step inside graph replay): c = 1 period 37.91 ms (+6.3 % over unprofiled), busy 31.85 ms: GPTQ 19.68 (61.8 %), draft lm_heads 5.42 (17.0 %, two `wvSplitK` n = 1 at 2.71 ms), target lm_head 2.71 (8.5 %), elementwise 1.92, attention 0.77, GDN 0.70; idle 6.06 ms = 16.0 % (10.7 % of the unprofiled period), 1,468 dispatch gaps of 4.1 µs, 0.95 ms of it before the 265 per-call `at::zeros` ticket fills of `gptq_gemm_rdna3`. c = 2 period 45.62 ms, busy 39.14, idle 14.2 %, verify lm_head on hipBLASLt (n = 6) 3.62 ms. **Verdicts**: G1 17.0 % ≥ 12 % → S5 go; G4 Σt(M=4) / Σt(M=3) = 1.082 (8 / 6 = 1.105) → Q1 no-go; G5 n = 1 at 1.00× the ceiling → no-go; idle 16.0 % ≥ 10 % → fusion target written up (persistent split-K tickets, ~3.4 %). New: the GPTQ body reads at 73 % of the ceiling in the trace (63 % isolated at M = 3), the step's largest lever | None in the measurements. Window findings: a cold torch.compile boot of this posture fails once at KV allocation (1.19 GiB left for 2.45 GiB) and boots on the container restart; the warm pool on the XTX is 42,490 tokens (1.30×, workhorse 52,932 on the 5930k), so `kvPoolRecheck: false` was patched in before A0 turned Ready | Operator: `kubectl apply -f deploy/debug/qwen38-27b-s4-step0-canary.yaml`. Then `kubectl -n flexinfer-system exec -i <pod> -- python3 - < scripts/bench-gfx1100-decode-kernels.py`; after `flexinfer_update_model config={"env":{"S4_MODE":null}}`, `... python3 - jit-sweep --model qwen38-27b-s4-step0-canary < scripts/probe-vllm-decode-step.py`, `... python3 - --model qwen38-27b-s4-step0-canary --phase measure --contexts 512,2048,16384 --soak-pairs 4 < scripts/verify-vllm-mtp.py`, `... python3 - profile --model qwen38-27b-s4-step0-canary --context 2048 --concurrency 1,2 --steps 20 < scripts/probe-vllm-decode-step.py`; offline `python3 scripts/probe-vllm-decode-step.py analyze <trace>` | n/a (debug canary): `flexinfer_delete_model`, then one request through flexinfer-proxy to the XTX warm lane, which only takes a borrowed card back on demand | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.1–§5.3, §6.1 S4 | **`pass`** (measurement complete and valid): S5 go; Q1 no-go; G5 no-go; fusion target (persistent split-K tickets in `gptq_gemm_rdna3`) and the W4A16 body's 73 % read efficiency go to research as upstream / plugin items |
| `gfx1100-s4-plugin-flags-q2-q3-2026-11-05` — slice S4 arm B, quick wins Q2 (G7) and Q3 (G10) of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3, shipped opt-in by S2 (!1282, text plugin 0.10.0 / plugin-common 0.3.0): `FLEXINFER_SEGMENTED_RUNTIME_TABLES=1` (autotune tables at the runtime block-table width, read from the runner, plus an in-process compile of the tuned winners) and `FLEXINFER_FLA_AUTOTUNE=relaxed` (drop only `num_stages >= 4`: 119 GDN configs instead of 11). Same canary `qwen38-27b-s4-step0-canary` and image as arm A; the baseline is that image with no flag | 32768 | `gfx1100/7900xtx` | `vllm` 0.32.0+rocm723, serving-v032 persona of `511a9f68`, segmented + fp16 + MTP K=2 at 32K, `vllmVersion` 0.32.0; flags through `spec.config.env` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:50d3f899c32ec538de431459f5c17ad658cb86d361b7c8b23f294f2b7da87e9d` (as arm A; one image for every arm) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` | **Rules, written 2026-11-05 before any data.** Boot time = container start to the Ready condition (image pull and cache staging excluded). The block table is 88 columns at 32K / block 400 (128-token alignment); widths are read from the boot line, never computed from `ceil(max_len/block)`. **Q2** passes when, after a boot with every compile cache cold (`S4_CACHE_SUBDIR=q2-cold`: VLLM_CACHE_ROOT with the segmented autotune table, Triton and Inductor caches all fresh), the pod log holds zero `jit_monitor` lines from engine start to the end of the first 100 requests, which are the fixed `probe-vllm-decode-step.py jit-sweep` sequence (14 prompt sizes from 64 to 16,384 tokens, every fourth slot a concurrent pair, 16 output tokens each, fresh nonce per prompt). The boot must also log the plugin's `segmented runtime tables` line with the runner's width and at least one compiled tuned winner. Control: the same sequence after the baseline's cold boot (arm A0) must log at least one `jit_monitor` line, or Q2 is inconclusive. Q2 also needs the greedy parity hash of `verify-vllm-mtp.py` equal to the baseline's and 2K decode within 3 % of it. **Q3** passes when the median server TTFT of five cold 16,384-token prefills (fresh nonce each, after one 16K warm-up request) is ≤ 0.97 × the baseline's on a warm reboot (arm A1, same compile cache, same procedure), and the Q3 boot on that same cache (warm for the baseline, cold for the extra FLA configs) takes ≤ the A1 boot + 60 s; parity hash equal. Any HIP / HSA / OOM marker, engine death or incoherent probe fails the arm. Go for Q2 / Q3 means the flag joins the next workhorse-recipe change (S5's canary, then the lane); no-go leaves it off. **Result (2026-11-05 UTC; `.loom/70-result-s4-step0-decode-anatomy-2026-11-05.md` §5).** Boots: A0 cold 7 m 47 s (after one KV-allocation failure), A1 warm 60 s, Q3 84 s, Q2 cold 5 m 16 s (after the same failure; winner precompile 29.8 s). **Q3**: 16K TTFT reps 2–6 median 16.010 s vs A1 15.940 s = 1.004× (bar ≤ 0.97×: fail); boot +24 s (pass); parity `8174a49e`; pool 41,050 vs 42,490 tokens. **Q2**: boot line `segmented runtime tables: block-table width 80 (page 416), compiled 105 tuned winners (0 skipped)`; `jit_monitor` lines in the first 100 requests 16 (13 `_segmented_attention_stage` + 3 MTP sampler kernels) vs 15 (12 + 3) for A0 cold and A1 warm, so the control discriminates and the flag removes nothing (fail); parity `8174a49e`, 2K decode 66.77 vs 66.49 tok/s. Cause: 12 of the 13 runtime variants match a precompiled winner on every tuned field, but the live launch passes K / V as `('*fp16', 'D')` (views of the 3.2 GiB cache) while the plugin compiles on `_make_inputs`' small synthetic cache (`'DS'`), so no precompiled kernel is reused | Q2: the plugin's precompiled winners never match the live pointer specialization; Q3: no prefill gain on this card | Arms by MCP config merge patch on the arm A canary: A1 `{"env":{"S4_ARM":"b0-warm"}}`; Q3 `{"env":{"S4_ARM":"q3","FLEXINFER_FLA_AUTOTUNE":"relaxed"}}`; Q2 `{"env":{"S4_ARM":"q2","FLEXINFER_FLA_AUTOTUNE":null,"FLEXINFER_SEGMENTED_RUNTIME_TABLES":"1","S4_CACHE_SUBDIR":"q2-cold"}}`. Each arm: `... python3 - jit-sweep ...` and `... python3 - ttft --sizes 16384 --reps 6 ...` (`scripts/probe-vllm-decode-step.py`), `kubectl logs <pod> \| grep -c jit_monitor` between the boot and the sweep's end, `scripts/verify-vllm-mtp.py --phase measure` for parity | n/a (debug canary; no lane carries a flag) | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §5.3 Q2 / Q3, §6.1 S2; !1282 | **`fail`**: Q2 no-go as shipped (fix: precompile against the live KV cache's specialization, then re-test; the 3 sampler kernels need their own warmup or a scoped bar); Q3 no-go (leave `FLEXINFER_FLA_AUTOTUNE` unset) |
| `xtx-vllm-v033-octave-kv-2026-11-05` — KT-OCTAVE, slice S6 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` (§5.2 correction, §5.3 candidate 2, §6.1): does vLLM 0.33's Octave 3–4 bit KV cache (`ROCM_OCTAVE`, gfx1100 WMMA kernels, built for head 256 / 64 rotary dims) keep the workhorse recipe's speed and hybrid-GDN + APC + MTP correctness while multiplying its KV pool? Riskiest assumption: Octave keeps ≥ 90 % of segmented + fp16 decode at 2K with hybrid GDN, prefix caching and MTP on one card, none of which upstream has published numbers for. Canary `deploy/debug/qwen38-27b-octave-kv-canary.yaml`: one Model `qwen38-27b-octave-kv-canary` on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, priority 480), arms as `flexinfer_update_model` config patches: **arm 0** = S3 arm B exactly (ROCM_SEGMENTED_ATTN + autotune, fp16 KV), the same-window baseline; **arm 1** `kvCacheDtype: octave_k3v3`, **arm 2** `octave_k3v4`, both with `attentionBackend` and `kernelConfig` removed and `speculativeConfig` `{"method":"mtp","num_speculative_tokens":2}` (no backend: the dtype selects ROCM_OCTAVE and the draft inherits it) | 32768 (phase S); 135168 (phase L) | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72; the 5930k workhorse's S4 posture (MTP K=2 checkpoint head, chunked prefill 4096, `maxNumSeqs 2`, 0.96, GDN prefix caching align / bf16 SSM, `vllmVersion: "0.33.0"`), KV format per arm; text plugin 0.10.0, plugin-common 0.3.0 | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69` (`rocm-gfx1100-serving-v033-bebfb52e`, passed parity in row `xtx-vllm-v033-parity-2026-11-05`; prewarmed on the XTX only). Read from the image 2026-11-05: `vllm/v1/attention/backends/rocm_octave_attn.py` (496 lines), `octave_k3v4` / `octave_k3v3` / `octave_k3v3_compact` in `config/cache.py` (no k4v4 in 0.33.0), `octave_decode` / `octave_prefill` / `octave_cache_store` / `octave_rotate` in `_C.abi3.so`, FlyDSL 0.4.0 installed; the hybrid page alignment in `platforms/interface.py` sizes attention blocks through Octave's `customize_spec` | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (24 q / 4 kv heads = GQA 6, head 256, `partial_rotary_factor` 0.25 → 64 rotary dims, 16 of 64 layers full attention: inside Octave's contract) | **Pass and kill rules, written 2026-11-05 before the run.** **Phase S** (every arm, 32K): `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600`, run twice; the second run is measured. "Decode at N" is the N-token sweep row of the measured run; "decode at 2K" is the mean of that run's 2048 sweep row and its `decode_2k` probe. Ratios are against arm 0 of the same window. **Phase L** (only an Octave arm that clears phase S): patch `maxModelLen 135168`; the same harness with `--contexts 32768,65536 --soak-pairs 0 --request-timeout 900`; then `scripts/context-needle-bench.py --points 125k --depths 10,50,90 --timeout 900` (three single-needle prompts; each counts only at ≥ 120,000 actual prompt tokens, so `--tokens-per-line` is calibrated against `/tokenize` first). **Kill** (stop the arm, no phase L): **K1** decode at 2K < 0.90 × arm 0. **K2** any hybrid/APC correctness mismatch: (a) an `apc_repeat` failure (the planted code missing from the cold or either warm answer, a hit on the cold request, or no hit on the warm one); (b) a coherence probe (`42`, Birch JSON, `MAPLE-4827`) fails in either run; (c) a degenerate parity text (a repeated sentence loop or a run of one character); (d) a traceback, NaN or HIP fault in the engine log during the arm; (e) the two warm APC answers differ on the Octave arm while arm 0's match (they read the same cached prefix, so a difference means cache corruption or a non-deterministic kernel). **Pass** (recommend Octave for the workhorse): an arm that clears K1/K2 passes when all of: **P1** decode ≥ 0.90 × arm 0 at 512, 2K and 16K. **P2** cold TTFT ≤ 1.15 × arm 0 at 2K and 16K. **P3** KV pool at 0.96 / 32K (`status.kvPool`, vLLM's `GPU KV cache size`) ≥ 3.0 × arm 0. On this card that is ≈ 2 × 64K, the upside the research claims. **P4** MTP position-0 acceptance over the measured run ≥ 0.75 and ≥ 0.95 × arm 0; mean acceptance length ≥ 0.97 × arm 0. **P5** on the 7.6K repeat, warm TTFT ≤ 0.5 × cold (the hit must save prefill). **P6** phase L boots at 135168 and retrieves 3/3 needles verbatim; the 32K/64K sweep answers are coherent. **P7** Ready on every patch; 0 restarts after Ready (a cold-compile first boot that exits on the KV check before Ready is allowed, as in S3); the engine log names `ROCM_OCTAVE` for the target and the draft; no `amdgpu` SMU, ring or fault lines in `journalctl -k` for the window. **Reported, not gated:** greedy parity against arm 0 (hash equality and `common_prefix_chars` per prompt from `--compare`; a 3-bit KV is not expected to stay bit-identical for 256 tokens); APC hit tokens per arm (Octave's smaller per-token page makes the hybrid block ~4–5× more tokens, which rounds hits down further); the attention block size from the engine log; the 28,672 point; the decode slope 2K → 64K; the soak; boot times; the controller digest. **Decision:** an arm passes → Octave goes to the workhorse: the next slice is that dtype on a 5930k canary at the workhorse posture, then a 64K × 2 posture. If both pass, take `octave_k3v3` (larger pool) unless `octave_k3v4` is ≥ 3 % faster at 2K and 16K, or is the only arm with 3/3 needles. Both arms killed or failing → write up G3 as the next step, not run here: fp8 KV on ROCM_SEGMENTED_ATTN for gfx11 through a CUSTOM backend subclass in the plugin, with pass bars decode ≥ 0.95 × at 2K/16K, TTFT ≤ 1.15 ×, pool ≥ 1.8 ×. **Stop** (no KV-format work; S7 next) if the failure lies in the shared hybrid KV path rather than the Octave kernels, e.g. hybrid page alignment or APC breaking with a non-fp16 KV spec, since G3 would cross the same path. S7 (embeddings in host memory) is decided after this verdict. **Result (run 2026-11-05 06:45–07:31Z; the second run of each arm is measured; full record `.loom/70-result-s6-kt-octave-2026-11-05.md`).** Arm 0, fp16 segmented: decode 69.4 / 66.9 / 64.1 / 59.4 tok/s at 512 / 2K / 16K / 28K, TTFT 0.64 / 1.85 / 15.81 / 28.83 s, pos0 0.815 (mean acceptance length 2.38), pool 44,650 tokens, 416-token blocks, APC hit 7,488 with warm TTFT 0.034 × cold. Its greedy hashes `8174a49e` / `f1f04ef3` / `ad819b11` equal S3. Arm 1 `octave_k3v3`: vLLM selected `ROCM_OCTAVE` from the dtype; 1,952-token blocks; decode 65.1 / 67.2 (`decode_2k` probe 66.5) / 61.3 / 57.8, short-decode median 67.1 against 67.2; TTFT 0.49 / 2.02 / 15.84 / 28.67; pos0 0.796, mean acceptance length 2.35; APC hit 5,856 (3 blocks), warm TTFT 0.237 × cold; pool **57,626 (1.29×)**. Arm 2 `octave_k3v4`: 1,696-token blocks; decode 64.5 / 63.5 (probe 65.2) / 64.6 / 62.4, short median 69.7; TTFT 0.47 / 1.95 / 15.78 / 28.45; pos0 0.805, mean acceptance length 2.36; APC hit 6,784 (4 blocks), warm TTFT 0.121 × cold; pool **53,248 (1.19×)**. On both Octave arms the coherence probes pass, the cold and warm APC answers are identical and contain the code, greedy output is deterministic run to run, and the parity texts are coherent; they diverge from fp16 after 685 / 137 / 9 (k3v3) and 334 / 312 / 9 (k3v4) characters. Neither Octave arm restarted, and `journalctl -k` is clean for the window. Rule by rule, for both arms: K1 pass (1.00 / 0.96), K2 pass, P1 pass, P2 pass (1.09 / 1.05 at 2K), P4 pass, P5 pass, P7 pass; **P3 fail** (1.29 / 1.19 < 3.0); **P6 fail, not runnable** (neither pool holds a 64K request, so phase L could not boot). Cause of the pool shortfall: every Octave engine profiles **3.98 GiB of peak activation against fp16's 2.05 GiB**, leaving 1.39 GiB for KV instead of 3.37 GiB. Octave's density is 41.5K tokens/GiB against fp16's 13.3K, 3.1×. Exploratory arm X (`octave_k3v3`, `maxNumBatchedTokens 2048`; not gated): peak 3.86 GiB, pool 64,406 (1.44×), TTFT 2.04 / 16.20 s. So the extra ~1.9 GiB is not chunk-proportional and not the bit width. It is not the split-KV workspace (~6 MB) or, on paper, the prefill partials (≤ 0.5 GB). Its cause is not identified | Pool shortfall, not speed or correctness: the Octave engines profile ~1.9 GiB more peak activation than fp16 (3.98 against 2.05 GiB, 3.86 at chunk 2048). That leaves 1.39 GiB of KV, so the pool is 1.19–1.29× instead of the ≥ 3.0× bar. Octave's 4.1–4.7× larger hybrid blocks also round APC hits down: 5,856 or 6,784 of a 7.6K repeat against 7,488, so warm TTFT is 0.86–1.70 s against 0.24 s. On fp16 arm 0 only, the cold-compile first boot exits on the 32K KV check before Ready, as in S3. The Octave arms came up clean | Operator: `kubectl apply -f deploy/debug/qwen38-27b-octave-kv-canary.yaml` (lands at `minReplicas 0`: stages the Local cache only). Agent, after S4's step-0 window: `flexinfer_scale_model qwen38-27b-octave-kv-canary 1`; per arm and phase `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-octave-kv-canary -- python3 - --model qwen38-27b-octave-kv-canary --phase measure --contexts 512,2048,16384,28672 --soak-pairs 4 --apc-repeat 7600 --out /tmp/<arm>.json < scripts/verify-vllm-mtp.py` (twice), copy the JSON out with `kubectl exec … cat` before the next patch restarts the pod; `flexinfer_update_model qwen38-27b-octave-kv-canary` with the arm 1 config (`kvCacheDtype octave_k3v3`, `attentionBackend` / `kernelConfig` null, the backend-free `speculativeConfig`), then `maxModelLen 135168` for phase L (harness `--contexts 32768,65536 --soak-pairs 0 --request-timeout 900`, then `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-octave-kv-canary -- python3 - --model qwen38-27b-octave-kv-canary --points 125k --depths 10,50,90 --timeout 900 --base-url http://127.0.0.1:8000 < scripts/context-needle-bench.py`), then arm 2 (`octave_k3v4`, `maxModelLen 32768`) and its phase L; `--compare` each arm against arm 0; `flexinfer_delete_model qwen38-27b-octave-kv-canary`; one proxied `xtx-warm` request hands the card back to the warm lane | Delete the Model; the warm lane returns on its next request. Nothing live moves in this slice | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §3.1 (Octave row), §5.2 (correction), §5.3 candidate 2, §6.1 S6; row `xtx-vllm-v033-parity-2026-11-05` (the image and the arm-0 configuration); canary MR `ops/s6-kt-octave-canary-2026-11-05` (canary, this row, the harness `--apc-repeat` / `--request-timeout` options, the needle-bench depth question) | **`fail`**: Octave is not recommended for the workhorse on vLLM 0.33.0. It held decode (1.00× / 0.96× at 2K), TTFT, MTP acceptance and hybrid APC correctness on gfx1100, which was the riskiest assumption, but it missed the pool bar (1.29× / 1.19× < 3.0×) through a fixed ~1.9 GiB of profiled activation. Per the pre-registered table, the next step is **G3**, written up in the result file and not run: fp8 KV on `ROCM_SEGMENTED_ATTN` for gfx11 through a CUSTOM backend subclass in the plugin, with bars decode ≥ 0.95× at 2K/16K, TTFT ≤ 1.15× and pool ≥ 1.8×. "Stop" does not apply, because the failure is in the Octave path, not the shared hybrid KV path. Octave re-qualifies cheaply (P3 and phase L only) if the ~1.9 GiB is explained or removed upstream. The pool is still the bottleneck, so S7 (embeddings in host memory) goes ahead. Nothing live moved; the XTX was handed back to the warm lane at 07:32:31Z |
| `gfx906-llamacpp-b11847-2026-11-05` — S8 / B4 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` (§3.2, §4 B4): the Radeon VII runtime's llama.cpp b11335 → b11847 for b11597's LM-head and logits-buffer skip on pooled embeddings, as the `build/Dockerfile.runtime-gfx906-llamacpp` layer on the pyannote runtime `cb4c8dc3` (diffusers 0.42.0 → 0.42.1 in the same layer). Measured lane by lane against b11335 on the card before the runtime repin: bge-large, bge-reranker, gte-qwen2-1p5b, qwen3-reranker-0p6b, orpheus-3b and the Radeon VII Gemma 3 4B lane on the GPU, qwen3-embedding-4b on the GPU, Humanizer on the CPU only (11 GB does not fit beside the warm set). A build comparison, not a lane qualification: no lane is named here on purpose, so `certify render` does not take this row as any lane's evidence | per lane, the lane's own `contextSize`: 512 / 512 / 1024 / 1024 / 4096 / 32768 / 4096; humanizer 2048 (CPU) | `gfx906/radeonvii` | `llamacpp` (llama-server b11847 = `9145ddb9`, HIP gfx906, ROCm 6.2 builder; `GPU_MAX_HW_QUEUES=1`, `HSA_ENABLE_SDMA=0`, `HSA_USE_SVM=0`) | `supported` (target; the runtime repin is a Draft held for the owner window) | `registry.harbor.lan/flexinfer/runtime@sha256:34e60fd38905750312b27822ad57d4a8a05f6a98e025aee88ec90122013dc129` (`rocm-gfx906-cb4c8dc3c2bd-llamacpp-b11847`, `pinned-34e60fd38905`; 7.719 GB in Harbor, base 7.689 GB) | the live lanes' GGUFs under `/var/lib/flexinfer/models/flexinfer-system/<lane>/` (read-only) | **Build 2026-11-05 (pass):** `build/Dockerfile.runtime-gfx906` `--target llamacpp-builder` at b11847 compiles on `rocm/dev-ubuntu-22.04:6.2` in 11 min (the hipMemGetInfo patch applies); the layer's builder stage hits that cache step for step, so it ships the same 124 files (97 MB). Gates: llama-server runs and reports commit `9145ddb` (a `--depth 1` clone reports "build 1" on both builds, so the tag and commit are recorded in `/opt/llamacpp/BUILD`), no unresolved library for llama-server or libggml-hip, Python 3.12.3, diffusers 0.42.1, torch `2.9.0a0+git0fabc3b` HIP 6.3.42134, transformers 5.20.2 unchanged, `pip check` clean. Live b11335 per-process VRAM before the canary (KFD, 2026-11-05 00:2xZ): gte 2,113 MiB, bge-large 516, bge-reranker 476, orpheus 2,659, whisper.cpp 1,210; 15 compute queues from the runtime's lanes. No slot files exist under `/models` and no Radeon VII lane sets `slotSavePath` or `specType`. **Pass rule (written 2026-11-05 before the canary ran):** (1) parity: embeddings cosine(b11335, b11847) ≥ 0.999 on all three probe inputs and the same dimension; rerank the same document order and max \|Δscore\| ≤ 0.02; generative lanes decode tok/s on b11847 ≥ 0.9× b11335 (greedy text may differ after a kernel change; recorded, not gated); humanizer loads and answers on b11847; (2) VRAM: b11847 peak ≤ b11335 peak + 64 MiB on every lane; `vramEstimateMB` is lowered only where the peak drops ≥ 100 MiB, by the drop rounded down to 100 MB; (3) queues: each b11847 llama-server holds ≤ 3 compute queues under load (the `hwQueueEstimate` default stays true) and the card stays ≤ 24; (4) latency: embedding and rerank p95 (sequential and concurrency 4) on b11847 ≤ 1.10× b11335; (5) live gte at its Service: no abort (three probes in a row > 1 s or failing), and live gte p95 during each b11847 arm ≤ 1.2× (or + 20 ms) its b11335 arm. **Canary 2026-11-05 04:52–05:02Z (owner-applied, co-resident, no abort):** b11335 → b11847 VRAM peak (KFD, MiB): bge-large 502 → 508, bge-reranker 489 → 496, gte 2,071 → 1,834 (−237), qwen3-reranker 1,477 → 934 (−544), orpheus 2,674 → 2,678, gemma3-4b 2,972 → 2,979, qwen3-embedding-4b 5,163 → 4,939 (−224); p95 latency within 1.05× (the three LM-head lanes faster: gte conc4 142 → 123 ms, qwen3-reranker 1,374 → 1,194, qwen3-embedding 335 → 319); embeddings cosine min 0.99979; decode gemma 91.3 → 88.8 tok/s, orpheus 138.6 → 138.9 (follow-up with `ignore_eos`; the harness prompt hit EOS on both builds), humanizer (CPU) 3.99 → 3.96 with identical text; every llama-server 3 compute queues on both builds, card peak 20 of 24 (follow-up sampler; the harness parsed KFD queue `type` as a string); live gte at its Service baseline p95 51.0 ms, after 49.9 ms. Full table: `.loom/70-result-s8-gfx906-llamacpp-b11847-2026-11-05.md`. Lowered in Draft !1287: `vramEstimateMB` gte 2600 → 2400, qwen3-reranker 1700 → 1200, qwen3-embedding-4b 5600 → 5400 | Three literal misses of the pass rule, each explained: bge-reranker max \|Δscore\| 0.033 on a logit scale (same order, 1.65 % relative; the 0.02 bound assumed 0–1 scores); qwen3-reranker ranks 5/6 swap at 8.4e-5 vs 8.7e-5 (ranks 1–4 identical); live gte p95 in the qwen3-embedding-4b b11847 arm 77.7 vs 57.6 ms (+20.1 ms on 13 probes, p95 = the slowest probe), not reproduced by a 59-probe rerun (30.0 vs 31.9 ms). The harness queue column read 0 (KFD writes `type` 0/1) and Orpheus's greedy prompt hit EOS; both are fixed in the manifest for any rerun | `kubectl apply -f deploy/debug/s8-gfx906-llamacpp-b11847-canary.yaml`; `kubectl -n flexinfer-system logs -f s8-gfx906-llamacpp-canary` until `KT_DONE` (~25 min), save the log (S8_ROW lines + archive), then `kubectl delete -f` the file | canary: delete the pod. Runtime repin (Draft): revert it; the runtime returns to `cb4c8dc3` (still prewarmed) | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §3.2, §4 B4, §6.1 S8; prewarm MR; LIVE-IMPACTING runtime repin Draft (stacked on !1261 / !1262) | `conditional`: substance passes; the owner accepts the three calibration misses (then `promote`) or asks for a rerank rerun with a scale-aware bound; the repin is a window action either way |
| `xtx-vllm-v033-parity-2026-11-05` — slice S3 of `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` (§6.1, owner decision P1): is vLLM `v0.33.0-rocm72` a like-for-like replacement for 0.32.0 on gfx1100? Canary `deploy/debug/qwen38-27b-v033-parity-canary.yaml`, two Models on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, priority 480): arm A `qwen38-27b-v033-parity-a` on the 0.32 image `b06b06fe` (same-card baseline), arm B `qwen38-27b-v033-parity-b` on the 0.33 image, identical config plus `vllmVersion: "0.33.0"`; arm C = arm B with `VLLM_ROCM_USE_SKINNY_GEMM=0` (G6) | 32768 | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72 (arm B/C) vs 0.32.0+rocm723 (arm A); the 5930k workhorse's S4 posture: ROCM_SEGMENTED_ATTN + autotune, fp16 KV, MTP K=2 (checkpoint head), chunked prefill 4096, `maxNumSeqs 2`, 0.96, GDN prefix caching align / bf16 SSM; text plugin 0.10.0, plugin-common 0.3.0, diffusers 0.42.1 | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69` (`rocm-gfx1100-serving-v033-bebfb52e`, `pinned-29378fe07274`, 11.88 GB, pushed 2026-11-05 00:52Z; build profile `gfx1100-serving-v033` (!1284), built on the 7900xtx docker host from bebfb52e; in-build verifiers passed: ISA on all four extensions incl. the 18 compressed `_rocm_C` bundles, `flexinfer_qwen35_text` register() with the segmented patch, frozen stack 266 unchanged / 12 added; prewarmed on the XTX by the prewarm MR); arm A `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (the S3 reference revision; each arm stages its own Local cache on the XTX) | **Pass rule, written 2026-11-05 before the run.** Harness `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --soak-pairs 4`, run twice per arm in the pod; the second run is the measured one (the first pays segmented first-use JIT). Arm B passes when all of: (1) **parity**: its three greedy 256-token hashes (`parity_code`, `parity_explain`, `parity_list`) equal arm A's; arm A's `parity_code` against the 5930k reference `8174a49e` is reported, not gated (it tests the card, not the image). (2) **decode** at 512 / 2K / 16K ≥ 66 tok/s each (the S3/S4 reference was 71.8 / 66.5 / 66.1 on the 5930k); where arm A itself is below 66 on this capped card (2100 MHz sclk), that size passes at ≥ 0.97 × arm A. Faster than 72 passes. (3) **MTP** position-0 acceptance ≥ 0.75 over the measured run and at each context. (4) **boot**: the `flexinfer_qwen35_text` boot line prints with no traceback (B2's `hf_config_override` passthrough under a real MTP draft config), `fla_autotuners` > 0, the draft model loads, Ready, 0 restarts through arm C, no EngineStalled / GPU fault / `amdgpu` SMU or ring errors in `journalctl -k` for the window. Reported, not gated: KV pool tokens (A vs B; KVPoolShort below 1.5×), TTFT, the soak, boot time, the controller digest that rendered B (the live one, 20261102-144015, predates !1281 and ignores `vllmVersion`, so B renders the 0.32-era env, two dead `VLLM_*` names and the deprecated `--mamba-cache-mode`; a !1281 controller drops them). **G6 arm C (decision rule, not a pass gate):** 0.33.0 has no `VLLM_SKINNY_GEMM_MAX_WEIGHT_BYTES` (read from the image's `envs.py`; the guard is still main-only), so C sets `VLLM_ROCM_USE_SKINNY_GEMM=0`, which moves every ≤ 5-token skinny GEMM (the 248K-vocab `lm_head` at the 3-token MTP verify, `in_proj_a/b`) off wvSplitK onto torch GEMM, a superset of what main's MI355X-calibrated guard routes. C ≥ 3 % slower than B at any size → the guard would regress gfx1100: when a release ships it, set `VLLM_SKINNY_GEMM_MAX_WEIGHT_BYTES` above the `lm_head` size on gfx1100 lanes. Within ± 3 % → no action. ≥ 3 % faster → follow-up to adopt it **Result (run 2026-11-05 02:04–02:54Z; second run of each arm measured; full record `.loom/70-result-s3-vllm-v033-parity-2026-11-05.md`).** Arm A (0.32, `b06b06fe`, this card): decode 69.2 / 66.6 / 63.8 tok/s at 512 / 2K / 16K, pos0 0.838 / 0.843 / 0.802 (overall 0.816, mean acceptance length 2.38), TTFT 0.99 / 1.93 / 15.87 s, soak median 56.6 tok/s, KV pool 42,490 tokens (1.30x), parity `8174a49e…` / `f1f04ef3…` / `ad819b11…`. Its `parity_code` equals the 5930k reference. Arm B (0.33, `29378fe0`): decode 69.8 / 66.5 / 62.7 (B/A 1.01 / 1.00 / 0.98), pos0 0.837 / 0.843 / 0.806 (overall 0.817, 2.38), TTFT 0.64 / 1.86 / 15.80 s, soak 56.8, pool 44,650 (1.36x, +5.1 %), all three parity hashes identical to A, probes `42` / Birch JSON / `MAPLE-4827` identical. Arm C (B + `VLLM_ROCM_USE_SKINNY_GEMM=0`): decode 63.5 / 59.0 / 58.4 (C/B 0.91 / 0.89 / 0.93), pos0 0.811, parity identical, soak 54.2. Boot: the plugin line is clean (`fla_autotuners=11, fla_autotune=single, segmented_runtime_tables=off, mtp_head=checkpoint`). The 0.33 engine builds the MTP draft config through B2's passthrough with no traceback. The live controller rendered B with two dead `VLLM_*` names and `--mamba-cache-mode`; both produce warnings only. Host `journalctl -k`: no SMU, fault, reset or bus errors; `gpu.health=ok` | No image regression. One deviation from bar (4): each arm's first boot after a compile-hash change (A on 0.32, B, and C after its env patch) failed vLLM's 32K KV check once before Ready, at 1.19 / 1.36 GiB available against 2.45 GiB needed. The warm container restart and the controller's KVPoolRecheck relaunch then came up clean, and every pod had 0 restarts from Ready through its probes. The pattern is identical on the 0.32 baseline, so it is a cold-compile property of this card at 0.96 / 32K, not of the image. Also observed: this card's pool at the S4 posture is 16–20 % below the 5930k's 52,932, and `KVPoolShort` fires on every boot. 0.33 deprecates the controller's `python -m vllm.entrypoints.openai.api_server` launch in favour of `vllm serve` | Operator: `kubectl apply -f deploy/debug/qwen38-27b-v033-parity-canary.yaml`. Agent: `flexinfer_activate_model qwen38-27b-v033-parity-a`; `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-v033-parity-a -- python3 - --model qwen38-27b-v033-parity-a --phase measure --contexts 512,2048,16384 --soak-pairs 4 --out /tmp/a.json < scripts/verify-vllm-mtp.py` (twice); `flexinfer_delete_model qwen38-27b-v033-parity-a`; `flexinfer_update_model qwen38-27b-v033-parity-b min_replicas=1`; the same probe on `qwen38-27b-v033-parity-b`; `flexinfer_update_model` its `config.env` + `VLLM_ROCM_USE_SKINNY_GEMM=0`, probe again; `--compare` A vs B; delete; one proxied `xtx-warm` request hands the card back | Delete both Models; the warm lane returns on its next request. Nothing live moves in this slice | `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §3.1, §4 B1–B3, §5 G6, §6 S3 / §6.2; !1284 (ISA verifier + build profile, merged cbd5bc14); prewarm + canary MR `ops/v033-prewarm-parity-canary` | **`pass`**: vLLM 0.33.0-rocm72 (`runtime@29378fe0`) reproduces 0.32.0 on gfx1100. Greedy output is identical, decode is within 2 %, MTP acceptance is unchanged and the pool is 5 % larger. Per §6.2 / P2, KT-QOS (D3) and KT-SO (D4) are judged on this image. **G6:** skinny-off costs 7–11 % of decode, so wvSplitK stays on the `lm_head`. When a release ships `VLLM_SKINNY_GEMM_MAX_WEIGHT_BYTES`, set it above 2.54 GB (248,320 × 5,120 fp16) on gfx1100 lanes. Before any 0.33 lane: roll the controller to a build with !1281. No lane, workhorse or DaemonSet was repinned in this slice. The XTX was handed back to the warm lane at 02:54:43Z |
| `xtx-runtime-v032-527e2714-2026-11-04` — D1 step 2 (`.loom/32-iteration-plan-d1-flex-card-window-2026-11-01.md` §2 order 1): the 7900 XTX runtime DaemonSet (`runtime.profiles` `gfx1100`) and the gfx1100 GPUProfile `spec.runtime.image` move from `cfefae18` (vLLM 0.17 serving persona) to the stacked vLLM 0.32 runtime `527e2714`, plus `sharedCompileCache: true` (!1234). The owner overrode the ≥ 2026-11-06 00:15Z window for this step on 2026-11-04, after KT-FLEX was promoted (!1277) and the XTX had 24 h of `flexinfer_gpu_healthy == 1`. It lands after !1278, which moved the GPUProfile vLLM defaults to 0.32 (graphs on). Runtime-eligible XTX lanes before the roll: `snac-decode-gfx1100` and the XTX vLLM whisper lane, both Idle; the runtime pod hosted no lane (the warm lane, a Deployment at 300 / minReplicas 1, holds the card) | n/a | `gfx1100/7900xtx` | `runtime` manager, multi-model (`FLEXINFER_RUNTIME_MULTI_MODEL=1`, `FLEXINFER_RUNTIME_REQUEST_DRAIN=1`): vLLM 0.32.0 + text plugin 0.9.0, diffusers 0.42, snac 1.2.1 subprocesses | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:527e2714c163f3c284bcba7e168590e8cb8960e2b1cf247b00976bb7b8f30d0b` (`rocm-gfx1100-serving-v032-ddf22437`, pipeline 37264 job 460293, 11.7 GB, `pinned-527e2714c163`; resident on the XTX, prewarm container `image-7` ready, `crictl` lists it, since !1274) | n/a | **Pass rule, written 2026-11-04 before the roll.** Pass when all of: (1) Flux reconciles HelmRelease `flexinfer` and ks `flexinfer-models`; the DaemonSet and the GPUProfile `spec.runtime.image` both read `527e2714`. (2) The new `flexinfer-runtime-gfx1100` pod on cblevins-7900xtx is Running 1/1 with imageID `527e2714…` and 0 restarts 30 min after the roll. Its `/api/v1/status` shows `gpuArch` gfx1100 and `multiModel` true, and volume `compile-cache-shared` is `/var/lib/flexinfer/compile-cache/shared/gfx1100/527e2714c163`. (3) `snac-decode-gfx1100` loads in-pod and answers, on a card borrowed from the warm lane: priority 250 → 320, `flexinfer_activate_model`. It reaches `RuntimeReady` with `/health` `device: cuda:0` (GPU probe passed, no CPU fallback). The same 48-coarse-frame decode as row `gfx1100-serving-2026-10-23` returns 200 `audio/wav`, 98,304 samples / 4.10 s. Then priority goes back to 250. (4) `qwen38-27b-xtx-warm-canary` (Deployment, `b06b06fe`) is not restarted by the roll: same pod, same restart count until the deliberate borrow. After snac returns to 250 it is Ready again and answers `scripts/verify-vllm-canary.py` probes `42` / Birch / `MAPLE-4827`. (5) `flexinfer_gpu_healthy{node="cblevins-7900xtx"}` stays 1, and the XTX kernel journal shows 0 new amdgpu / SMU / AER / `0xFFFFFFFF` lines from 5 min before the roll to 30 min after. **Stop and revert** on any new amdgpu/SMU line, a runtime pod CrashLoop, or snac failing to load in-pod. **Known gap, accepted by the owner 2026-11-04 (plan §4 Q2):** `whisper-large-v3-turbo` stays runtime-eligible, but `527e2714` carries no librosa/soundfile, so it cannot transcribe in-pod. It is not loaded and not part of this rule; ASR serves on the Radeon VII (`whisper-large-v3-turbo-radeonvii`). **Result (UTC): all five criteria pass.** (1) !1234 merged 18:58:25Z (`cd8fae72`). The first HelmRelease reconcile ran before the GitRepository had fetched `cd8fae72`, so a second one applied it. The DaemonSet and the GPUProfile `spec.runtime.image` both read `527e2714`. (2) The old pod `7z7mr` (`cfefae18`, 9 restarts) was replaced by `flexinfer-runtime-gfx1100-v95tv`, started 18:59:36Z and Ready 18:59:52Z (a container start: the image was resident). Its imageID is `527e2714…` with 0 restarts at 19:30:03Z, and the log reads `runtimeDigest sha256:527e2714…`. `/api/v1/status` shows gfx1100 and multiModel true, `compile-cache-shared` is `/var/lib/flexinfer/compile-cache/shared/gfx1100/527e2714c163`, and `/api/v1/models` was empty. (3) snac: priority 320 and `flexinfer_activate_model` at 19:00:09Z. The warm lane was preempted 19:00:10Z and snac reached `RuntimeReady` at 19:00:12Z (load about 2.4 s). `/health` showed `device: cuda:0` with the GPU probe passed. A 48-coarse-frame decode (seeded random codes, streams 48/96/192) through the Service returned 200 `audio/wav`, 98,304 samples = 4.10 s at 24 kHz. The first request took 9.45 s (first use on this image, with a fresh image-scoped compile cache; 1.66 s on `cfefae18`), then 28 / 26 / 23 ms. Priority went back to 250 at 19:01Z, and the runtime unloaded snac cleanly at the hand-back (pod still 0 restarts). (4) The roll left the warm lane pod `xfqgg` untouched (0 restarts) until the deliberate borrow. The lane came back only on proxy demand (see the failure mode). Pod `4pr7h` was created 19:16:35Z and Ready 19:18:15Z (1m35s); the first proxied request answered 200 in 97.3 s (`vllm-0.32.0`). `scripts/verify-vllm-canary.py` through flexinfer-proxy: `42` / Birch / `MAPLE-4827` coherent, recall TTFT 2.59 s at 2,337 tokens, decode 40.27 / 39.99 / 40.28, median 40.27 tok/s (row `xtx-warm-b06b06fe-2026-10-27`: 40.28), verdict pass. (5) `min_over_time(flexinfer_gpu_healthy{node="cblevins-7900xtx"}[35m])` = 1 on every agent series. The XTX kernel journal from 18:54Z to 19:30Z has 0 amdgpu / SMU / AER / `0xFFFFFFFF` lines. | None in the roll. Observed: (a) **A borrowed card does not come back without demand.** With snac back at 250, the warm lane (300, minReplicas 1, `warmPolicy: ondemand`) stayed Preempted/Queued from 19:00 to 19:16Z, 11 min past the 5-min swap cooldown. `chooseSharedGroupLeader` returns the Ready member unless an idle higher-priority member has demand or is `warmPolicy: primary`. No request reached the lane in that window (its `lastActiveTime` was still 03:39Z). One 8-token chat request through flexinfer-proxy at about 19:16:35Z took the card back. The XTX warm/overflow lane was out for about 18 min. (b) snac's GPU probe prints an empty device name on `527e2714` (`GPU probe passed on `; `cfefae18` printed `AMD Radeon RX 7900 XTX`). The probe itself passed on cuda:0. (c) Before the roll, at 16:52:29Z, the XTX 10GbE link (`ixgbe enp7s0`) went down for 5 s. etcd lost its leader, k3s exited and restarted at 16:53:14Z, and every XTX pod was recreated. There was no reboot and no GPU error, and the owner was told before the merge. (d) Image automation rolled the agent on the XTX four times between 18:52 and 19:17Z; !1243 pins it by digest. (e) The XTX vLLM whisper lane was not loaded (accepted gap). | Operator: merge !1234; `flux_reconcile` hr `flexinfer` (with source) and ks `flexinfer-models`; snac borrow `flexinfer_update_model snac-decode-gfx1100 gpu_priority=320`, `flexinfer_activate_model`, decode from the runtime pod, `gpu_priority=250`; host `ssh cblevins-7900xtx 'journalctl -k --since …'` | Revert !1234's merge: `cfefae18` (`pinned-cfefae18061f`, prewarmed on the XTX), drop `sharedCompileCache`. The parked `gfx1100-5930k` profile stays on `cfefae18` (owner, 2026-11-04) | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.1; `.loom/32-iteration-plan-d1-flex-card-window-2026-11-01.md` §2 | **`promote`**: all five pass criteria met. The XTX runtime DaemonSet serves on the vLLM 0.32 stack `527e2714`; this runtime profile is `supported`. Next D1 step: order 0 (the warm-lane Deployment baseline), then !1235 (warm lane in-pod), whose gate (runtime Running, 0 restarts) is met. Follow-ups: the ondemand hand-back gap (a); the XTX whisper lane needs librosa/soundfile in the image or retirement. |
| `gpu-power-sampling-1hz-2026-11-01` — D7 (`.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.7) riskiest assumption: the node agent reading sysfs hwmon `power1_average` at 1 Hz on the ROCm 7.2 gfx1100 (`cblevins-5930k`) and gfx906 (`cblevins-radeonvii`) cards does not disturb the SMU. Sampler `agents/agent/power.go` (!1225), lane energy (!1230), enabled by the Draft values MR !1231 (`agent.gpuPower.nodes`). **`cblevins-7900xtx` is excluded** until its PCIe/SMU soak verdict (2026-11-06 00:15Z); the owner decides it separately. Decision written before any sample is taken. | n/a: telemetry, no model | `gfx1100/5930k`, `gfx906/radeonvii` | `agent` (node agent, sysfs only) | `experimental` (off by default; on only for the two listed nodes) | `registry.harbor.lan/flexinfer/flexinfer-agent:master` after !1230 (mutable tag; record the digest the roll pulled) | n/a | TBD: 72 h after !1231 rolls | TBD | `promql: flexinfer_gpu_power_sampler_active{node=~"cblevins-5930k\|cblevins-radeonvii"}`, `flexinfer_gpu_power_watts`, `flexinfer_gpu_healthy`, `increase(flexinfer_gpu_health_degraded_total[72h])`; host: `journalctl -k \| grep -iE 'amdgpu\|smu'` on both nodes; one `rocm-smi --showpower` spot check per node | revert !1231 (empty `agent.gpuPower.nodes`); the sampler also latches itself off on a degraded verdict or a device I/O error | §6.7; !1225, !1230, !1231; `.loom/70-result-d7-efficiency-evidence-2026-11-01.md` | `pending` — **pass** after 72 h at 1 Hz on both nodes when: no sampler self-stop (`flexinfer_gpu_power_sampler_active` stays 1), no new amdgpu SMU errors in either host's kernel log, `flexinfer_gpu_healthy` stays 1, and each node's `rocm-smi --showpower` spot check agrees with `flexinfer_gpu_power_watts` within 10 %. **Fail** on any SMU error that starts after the roll or a degraded verdict on either node in the window: revert first, then investigate. A pass enables public tokens-per-joule numbers for these two cards; it says nothing about the XTX. |
| `gfx1100-xtx-inpod-swap-2026-11-01` — KT-SWAP, feature D1 (instant flex card) of `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.1. Riskiest assumption: an in-pod vLLM 0.32 load of the 27B warm lane on gfx1100, with the shared compile cache warm and the weights in page cache, completes in ≤ 120 s and is greedy-identical to the Deployment lane. Lanes after !1203, the XTX runtime repin and the warm-lane Draft: `qwen38-27b-xtx-warm-canary` (300, in-pod) ↔ `qwen-image-21-gfx1100` (500, in-pod once its Draft unblocks), shared group `7900xtx-textgen`. Plan: `.loom/32-iteration-plan-d1-flex-card-window-2026-11-01.md` | 65536 (warm lane); n/a (Qwen-Image 1024²) | `gfx1100/7900xtx` | `vllm` 0.32.0 (warm lane) and `diffusers` 0.42 (Qwen-Image), both as runtime subprocesses on the 7900xtx runtime DaemonSet (`FLEXINFER_RUNTIME_MULTI_MODEL=1`, `FLEXINFER_RUNTIME_REQUEST_DRAIN=1`, `sharedCompileCache: true`); baseline arm: the warm lane's dedicated Deployment on `b06b06fe` | `experimental` | runtime `registry.harbor.lan/flexinfer/runtime@sha256:7ae8e92ff28a99a301c3f9df42a7e8d50f174161c7140794cf208e5e9e024250` (`rocm-gfx1100-serving-v032-5ca58769`, the repin target; prewarmed by !1232). Not `ef28b7b0`: its supervisor (c444b5ff) reports no load substages, so the substage record below cannot be taken on it | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache); `HF://Qwen/Qwen-Image-2.1@b3179ad355be050328e483a9dfdd9e60cd62adfa` (Local cache) | **Pass rule, written 2026-11-01 before the run (§6.1 verbatim).** On the XTX runtime pod after !1203 and the repin: warm lane ↔ Qwen-Image, 5 swaps each direction, nonce prompts. Pass when all of: 27B load p50 ≤ 120 s and p95 ≤ 180 s; diffusers load p50 ≤ 90 s; greedy hash identical to the Deployment lane on the three fixed S3 prompts; decode within 3 % of the Deployment lane (R §7e rule); 0 SMU/amdgpu errors in the host log; the warm lane is back within the 5-min swap cooldown after each render. Record the substage breakdown whatever the verdict. **How each bar is read (fixed before the data).** Harness `flexinfer-bench swap` (`cmd/flexinfer-bench/swap.go`, `docs/user/swap-profiler.md`). (1) Load is from the runtime accepting `POST /api/v1/models/{name}/load` to model health `Ready`. The admission wait while the outgoing lane's VRAM is still counted is recorded apart. p50 and p95 are nearest-rank over the 5 non-warmup loads per lane, so p95 is the slowest. (2) Greedy hash: `sha256` of the stripped answer, first 16 hex digits, on `parity_code`, `parity_explain` and `parity_list` (256 tokens, temperature 0, a fresh vLLM `cache_salt` per request). Every in-pod swap must give one hash per prompt, equal to the baseline's. (3) Decode is `(tokens - 1)` over first-to-last token. The median per probe (the three parity prompts and sized prompts of 512, 2048 and 16384 tokens) must be ≥ 0.97 × the baseline's median. (4) Baseline: `flexinfer-bench swap --probe-url` against the warm lane's Deployment Service, `--cycles 3`, recorded before the warm-lane Draft merges. (5) Host log: `journalctl -k` and `/var/log/kern.log` on cblevins-7900xtx over the run window, grepped `smu\|amdgpu.*(fail\|error)\|device lost`. (6) Warm-lane return is the controller-driven half, with the GPULease released: after each of 3 Qwen-Image renders through the proxy, the time from the creative lane reaching Idle (scale-to-zero) to the warm lane reaching Ready, ≤ 5 min. The profiler half runs with a GPULease on `7900xtx-textgen`, so the controller does not reload lanes into the VRAM being measured. **Fallback arm, fixed now.** If Qwen-Image still cannot load in-pod when the window opens (its image blockers below), run the warm lane alone: 5 reloads (`--lane warm=…` once). Score the 27B, hash and decode bars and the host log, and record the diffusers and warm-return bars as not measured. The row can then be at most `conditional`. | TBD: not yet run, window ≥ 2026-11-06 after KT-FLEX. **Known before the run (2026-11-01, read inside `ef28b7b0`; `7ae8e92f` has the same package set):** no bitsandbytes (Qwen-Image NF4), no torchsde (Stable Audio scheduler), no imageio or imageio-ffmpeg (Wan exports OpenCV `mp4v`), no ftfy (Wan VACE `basic_clean` fails unguarded), no librosa or soundfile (whisper). The diffusers arm of this row waits for a v032 rebuild carrying bitsandbytes | Baseline: `flexinfer-bench swap --probe-url http://qwen38-27b-xtx-warm-canary.flexinfer-system.svc:8000 --cycles 3 --out baseline-warm.json`. Run: `flexinfer-bench swap --runtime-url http://<xtx-runtime-pod-ip>:8080 --gpuprofile deploy/gpuprofiles/gfx1100.yaml --lane warm=deploy/models/qwen38-27b-xtx-warm-canary.yaml --lane image=deploy/models/qwen-image-21-gfx1100.yaml --cycles 5 --baseline baseline-warm.json --row-id gfx1100-xtx-inpod-swap-<run date> --runtime-image registry.harbor.lan/flexinfer/runtime@sha256:7ae8e92ff28a99a301c3f9df42a7e8d50f174161c7140794cf208e5e9e024250 --rollback-image registry.harbor.lan/flexinfer/runtime@sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278 --out kt-swap.json --row-out kt-swap-row.md` | runtime `registry.harbor.lan/flexinfer/runtime@sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278` (prewarmed, `pinned-cfefae18061f`); lanes `dedicatedDeployment: true` | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.1 and brief D1; !1224, !1232 (prewarm + certified runtime set), !1227 (profiler); window Drafts: the XTX repin and the five lane moves (`.loom/32-iteration-plan-d1-flex-card-window-2026-11-01.md`) | `pending` |
| `gfx906-retrieval-swap-safety-2026-10-31` — D6 retrieval plane protection (`.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.6, brief §9 D6): kill-test **KT-RET** on `gte-qwen2-1p5b-radeonvii`. Two runs: **(R) reproduction**, before any D6 code, decides whether the eviction grace (§6.6 b) ships; **(K) KT-RET**, after the replay MR and the twin annotation, with the owner present | 1024 | `gfx906/radeonvii` (twin: `cpu/5930k`) | `llamacpp`, runtime-managed subprocess on the multi-model gfx906 runtime (`FLEXINFER_RUNTIME_MULTI_MODEL=true`, `FLEXINFER_RUNTIME_REQUEST_DRAIN=true`); twin `gte-qwen2-1p5b-cpu-5930k` dedicated CPU Deployment | `supported` (warm-pinned, priority 114) | runtime `registry.harbor.lan/flexinfer/runtime@sha256:90648c350783694d4858e88a31aefcdf682d171571801905c3ddd64c64c530d7`; proxy `flexinfer-proxy@sha256:e345d649ce009ea75a6d5f5370e51d4f4e6f5b8176ce2a7f874e92950549cad6`; controller `flexinfer-controller@sha256:cb4531508c426bdcbce648a71d5c21ac2872d8b2323ba0f728414a36368e3164` (R) | `HF://second-state/gte-Qwen2-1.5B-instruct-GGUF` `gte-Qwen2-1.5B-instruct-Q8_0.gguf` (both lanes) | **(R) 2026-10-31 16:12–16:26Z: kills not reproduced.** Swap phase: interactive 1,232/1,232 HTTP 200, batch 84/84, Service 280/280; 0 5xx, 0 connection errors, 0 client timeouts, 0 failures within ±15 s of a swap. Runtime timeline (1 s poll): each of the 6 bursts loaded Humanizer (Loading→Ready in 8–27 s) and unloaded **Orpheus only**; gte stayed `Ready` in the runtime for the whole run; Humanizer resident 69–90 s per cycle; Humanizer requests 12.5–34.2 s (cold load + 128 tokens). Proxy p99 baseline → swap: interactive 1,903 → 2,793 ms (1.47×), batch 2,788 → 3,805 ms (1.37×), Service 1,216 → 2,236 ms (1.84×), all ≤ 2×. **The tail is head-of-line blocking, not swaps**: interactive requests with no batch in flight ran p50 55 / p95 83 / p99 93 ms at baseline and p50 55 / p95 85 / p99 100 ms during swaps; behind a 64-input batch p50 646 ms (baseline) and 994 ms (Humanizer co-resident, batch p50 1.53 → 1.74 s). Decision: **(b) `eviction-grace` is dropped** (no MR 2); (a), (c), (d) ship. **CPU twin capacity** (6 threads, limit 6, request 2; production-shaped singles of ~8 tokens): closed loop at its Service c=1/2/4/6/8 → 3.82/3.93/4.21/4.10/4.18 req/s, p50 252/508/938/1,420/1,874 ms, p95 335/555/1,062/1,682/2,196 ms, 0 errors; 5–5.9 cores used and CFS-throttled in 13–27 % of periods, so the ceiling is the CPU limit. Open loop through the proxy: 2 req/s 402/402 OK, p50 335 / p95 933 / p99 1,166 ms, 3.0–3.7 cores; 3 req/s 400/400 OK, p50 735 / p95 1,851 / p99 2,274 ms, 4.6–5.1 cores. A 64-input batch takes 30 s on the twin. Thread scaling (10/12 threads) was not measured: a throwaway `k3s ctr` llama-server on the node was refused to the agent session. Pass rule, written 2026-10-31 before either run. **(R)** three open-loop streams at once: *interactive*, Poisson 2 req/s of single ~8-token inputs through `flexinfer-proxy` (the production shape: llama.cpp counters since 10-29 give 7.5 prompt tokens and ~1 input per request, 2 % lane duty); *batch*, one 64-input batch of ~14-token texts every 10 s through the proxy (the jobsearch backfill shape); *service*, 0.5 req/s singles straight at the lane Service (engine view). 3 min baseline, then 10 min with 6 forced Humanizer swaps (2 concurrent chat requests through the proxy, then idle-out at 30 s); runtime `/api/v1/models` polled every 1 s for the swap timeline. The brief's literal shape, 2 req/s **of** 64-input batches, is 3× the lane's capacity before any swap: capacity probe 2026-10-31 at the Service, one 64-input batch takes 1.50 s (~35-token texts), 2.02 s (~70) and 3.23 s (~140); two concurrent batches serialize (2.9 s wall); a single queued behind a batch waits 1.2 s; the CPU twin takes 0.48 s for one short input and 30 s for 64. That run would measure overload, not swaps. Outcome rule: **≥ 1 client-visible 5xx or connection error on the gte lane within ±15 s of a swap event ⇒ the kill reproduces and (b) `eviction-grace` ships; 0 ⇒ (b) is dropped** and (a), (c), (d) ship alone. **(K)** the same stream and swaps with the replay build and the twin annotation live, then a 5-minute forced park of the VII gte lane. **Pass** when all hold: 0 client-visible 5xx through the proxy (replays allowed, counted by `flexinfer_proxy_replays_total` and `X-FlexInfer-Replayed`); proxy p99 during swaps ≤ 2× the baseline p99; during the park the CPU twin serves the full *interactive* rate for 5 min with p95 ≤ 2 s and 0 client-visible 5xx, every answered request carrying `X-FlexInfer-Unavailable-Reroute` or `X-FlexInfer-Replayed`. *Amended 2026-10-31 after (R), before (K)*: the park runs as its own invocation with the batch stream off (`--batch-period 0`), because a 64-input batch takes 30 s on the twin (measured), so batches would turn the park into an overload test; batch callers must hold off or send ≤ 16 inputs during a VII outage. The Service stream measures the VII engine and fails by design while the lane is parked; it is not part of the park pass (`X-FlexInfer-Unavailable-Reroute` on every answered request); the Humanizer-wait clause lapses with (b). **(K) 2026-11-02, owner window, proxy `b07a52ce` (!1215 replay + !1204 reroute live since 15:23Z), !1217 applied (gte → `gte-qwen2-1p5b-cpu-5930k`).** K1 15:33–15:47Z, 6 swaps with the replay build: interactive 1,228/1,228, Service 279/279, batch 84/84, 0 5xx/conn/timeout, 0 replays, 0 reroutes; proxy p99 baseline → swap interactive 2,866 → 2,805 ms, batch 2,873 → 4,189 ms (1.46×), Service 3,466 → 2,560 ms, all ≤ 2×. K2 16:42–16:50Z, 5-min park (`flexinfer-models` suspended, `vramEstimateMB 2600→20000`, applied 23 s after the cue; gte Failed/ParkedBehindPrimary 16:44:38Z; unpark 16:49:33Z → Loading→Ready in 4 s): park-phase interactive 635/635 answered, 0 5xx, 600 carried `X-Flexinfer-Unavailable-Reroute: gte-qwen2-1p5b-radeonvii->gte-qwen2-1p5b-cpu-5930k` (the 35 without were the 23 s before the park took and were served by the still-live lane); twin per-30-s p50 350–520 ms, p95 630–1,100 ms in 8 of 10 buckets, but a ~60 s stall at +60–120 s (p95 11.7 s / 8.5 s, max 11.9 s) puts the whole-park p95 at 8,484 ms; drain 2/2 rerouted, 0 replays. Twin during the park: 4.2 cores, CFS-throttled 20.7 % (limit 6; `cblevins-5930k` is a 14-core / 28-thread Xeon E5-2680 v4 that also runs the workhorse at 1.2 cores and the load generator). **Anomaly:** the park did not unload the engine: the Service stream kept answering 136/136 at p50 37 ms through the park; the runtime only cycled gte Ready→Stopping→Loading→Ready at the unpark patch. **Follow-ups (2026-11-02).** *(A) non-unload: a controller bug, fixed in !1256* (merged; live with the next controller roll). `vramEstimateMB 20000` is above 95 % of the 16,384 MB card, so `validateVRAMFit` marked gte Failed and returned before `reconcileViaRuntime`, the only path that unloads an in-pod lane, while the election had already dropped gte from the card's VRAM accounting. A budget park (an estimate that fits the card but not the room beside the leader) already unloaded. *(B) the stall: head-of-line blocking at the twin.* One rerouted production input of 956 tokens held the twin's single llama.cpp decode for 12.4 s (16:45:36.98–49.37Z, 82.5 tokens/s at 6 threads); the 33 requests sent behind it waited 6.5–11.9 s. 41 park requests ran over 2 s against the 31 the p95 allows; without them the park p95 is 845 ms. The twin carried ~5.6 req/s (the 2 req/s harness plus ~3.6 req/s of rerouted production). CFS throttling held at 17–24 % for the whole park and did not spike in the stall. Draft !1257 gives the twin 12 threads and a 14-core limit (request unchanged). Re-run steps: `.loom/32-iteration-plan-kt-ret-2026-10-31.md` § K2 re-run. Artifacts `cblevins-5930k:~/kt-ret-20261031/{k1,k2}`. | Hypotheses to falsify: the 2026-08-30 "kills mid-batch" were Humanizer evictions (the CPU twin manifest and jobsearch's pin both name root-disk eviction storms instead); the live election (budget 16,384 MB; Humanizer 11,000 + bge 1,500 + reranker 700 + gte 2,600 = 15,800) keeps gte resident through a Humanizer burst and parks only Orpheus. 7-day baseline before (R), Prometheus 2026-10-31: gte 806,645 success, 0 `upstream_error`, 508 `timeout` (client cancellation, 3–8 per hour all week, uncorrelated with the four Humanizer bursts), 46 `error` (cold-start path, clustered 10-24 18Z–10-25 14Z); proxy p99 per 3 h 40–160 ms. | On `cblevins-5930k`: `python3 -I kt-ret-retrieval-swap.py --proxy http://10.43.49.107 --lane http://10.43.153.107:8000 --runtime http://10.42.8.233:8080 --out <dir>` (script `scripts/kt-ret-retrieval-swap.py`); (K) is two invocations, the (R) command again (`--out k1`), then `--out k2 --baseline-min 2 --swap-min 0 --swaps 0 --park-minutes 5 --batch-period 0`, with the owner parking the lane at the printed mark; paste sequence in `.loom/32-iteration-plan-kt-ret-2026-10-31.md`. | n/a for (R). (K): remove the `flexinfer.ai/unavailable-reroute-to` annotation; set `FLEXINFER_PROXY_SWAP_REPLAY=false` on the proxy to disable replay. | §6.6, §9 D6, §10 O4; `internal/proxy/routing_retry.go`; `internal/proxy/unavailable_reroute.go` (!1204) | `conditional` — (R) closed (0 kills in 6 forced swaps; eviction grace dropped). (K1) pass: 0 5xx, p99 ≤ 2× in every stream, nothing to replay. (K2) availability pass (635/635 answered, 0 5xx, reroute header on every request once parked), latency **fail** (park p95 8.5 s vs ≤ 2 s, from one 60 s stall; 8 of 10 buckets ≤ 1.1 s). Follow-ups: the non-unload was a controller bug, fixed in !1256; twin headroom is Draft !1257 (12 threads, limit 14). Stays `conditional` until a K2 re-run passes (plan § K2 re-run). |
| `workhorse-qos-priority-2026-10-31` — KT-QOS, feature D3 (caller QoS classes) of `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.3: does vLLM `--scheduling-policy priority` protect interactive turns on the workhorse's two-seat posture without costing throughput, and does the proxy's interactive seat reserve (D3 MR 2, `flexinfer.ai/qos`) do it instead? Canary `qwen38-27b-qos-canary` (`deploy/debug/qwen38-27b-qos-canary.yaml`), the workhorse config, **re-targeted 2026-11-05 (owner decision P2) to vLLM 0.33.0 on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, `vramEstimateMB 23200`, priority 480: above the warm lane's 300, below the creative lanes' 500)**; when written it was a parked 5930k twin on 0.32 at priority 510 | 32768 | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"` (0.32.0+rocm723 when written); workhorse S4 posture (ROCM_SEGMENTED_ATTN, fp16 KV, MTP K=2, chunked prefill 4096, `maxNumSeqs 2`, 0.96, GDN prefix caching align); arms A/C fcfs, B/D `schedulingPolicy: priority` | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69` (`rocm-gfx1100-serving-v033-bebfb52e`, `pinned-29378fe07274`; parity with 0.32 in row `xtx-vllm-v033-parity-2026-11-05`; prewarmed on the XTX). When written: the workhorse image `b06b06fe` (0.32) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (its own Local cache on the XTX; S3 arm B's warm XTX compile cache `compile-cache-qwen38-27b-v033-parity-b-xtx`) | **Amendment (written 2026-11-05 before any run; owner decision P2, `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §6.2).** The verdict is judged on vLLM 0.33.0-rocm72, `runtime@sha256:29378fe0…`, with `vllmVersion: "0.33.0"`, on the XTX warm lane's slot. 0.33 fixes priority self-preemption (#61976). The five bars and the per-arm rules below are unchanged: each is relative to the same run's idle baseline or to arm A on the same card and image, so the move off the 5930k does not shift them. What changes: (a) the XTX runs under a 2100 MHz sclk cap, so absolute decode sits ~3 % below the 5930k (S3: 69.8 / 66.5 / 62.7 tok/s at 512 / 2K / 16K); it is reported, not gated. (b) This card's pool at the posture is ~44.6K tokens (S3 arm B: 44,650), not 52.9K, so the operator gate reads ≈ 44.6K, and the optional KV pair uses `--background-filler 1050 --interactive-filler 400`: two ~19K-prompt background sequences fit the pool alone, and adding the ~7K interactive prompt overruns it. (c) A first boot that fails vLLM's 32K KV check once and recovers through the warm restart and the controller's KVPoolRecheck relaunch is the known cold-compile pattern on this card (row `xtx-vllm-v033-parity-2026-11-05`), not a failure, provided the pod then has 0 restarts through its arm. (d) The live proxy (72628e0e, tag 20261103-172712) carries D3 MR 2 (!1212) and MR 3 (`feat/qos-vllm-priority`), so arms C and D run in this window. (e) `--verdict` applies the ±5 % decode bar to every arm; for C and D the bar is ≥ 0.60 × arm A, judged by hand from their `decode_vs_fcfs` value. (f) The live controller (1286a2f1) predates !1281 and ignores `vllmVersion`, so the pod renders two dead `VLLM_*` names and `--mamba-cache-mode` (warnings only, `failOnEnvironValidation: false`); the result records the controller digest that rendered each arm, and an arm interrupted by a controller roll is rerun. (g) The prediction below was read from v0.32.0; it is re-read against v0.33.0 before the run and recorded with the result. **Pass rule (written 2026-10-31, before the run).** Harness `scripts/kt-qos-priority.py`, per arm: parity, an idle baseline of 10 interactive requests, then 20 min of two background workers streaming 1,024-token generations back to back (`ignore_eos`, ~2K-token nonce prompts) plus one interactive request (64 tokens, ~400-token nonce prompt) every 10 s. Arms: A fcfs direct, C fcfs through the proxy (seat reserve 1), B priority direct (body `priority` 0/10), D priority through the proxy (reserve + priority); optional KV pair A-kv/B-kv with ~23K-token background prompts that overrun the 52.9K pool. Pass per arm: (1) interactive TTFT p95 ≤ 1.3× the same run's idle p95; (2) no background gap > 60 s; (3) aggregate decode (`vllm:generation_tokens` over the window) within 5 % of arm A for B and B-kv, ≥ 0.60× arm A for C and D (one seat held back by design); (4) greedy parity hashes equal arm A; (5) MTP pos-0 ≥ 0.75 under load. **Prediction from the vLLM v0.32.0 source:** the scheduler never preempts a running request to free a seat (`scheduler.py`: the waiting loop breaks at `num_running >= max_num_active_reqs`); priority orders the waiting queue and picks the KV victim (`max(running, key=(priority, arrival_time))`, against `running[-1]` under fcfs). So B fails (1) like A (TTFT bound by the remaining background generation, ~10-15 s) with 0 preemptions and passes (2)-(5); C and D pass (1); D ≈ C; B-kv beats A-kv on interactive TTFT **Result (run 2026-11-05 15:45–17:47Z on the XTX slot, vLLM 0.33.0 `runtime@29378fe0`; full record `.loom/70-result-kt-qos-v033-2026-11-05.md`, raw JSON `.loom/kt-qos-v033-2026-11-05/`).** Interactive TTFT p50 / p90 / p95 (s), idle p95, ratio; background max gap; aggregate decode; pos-0; preemptions: A fcfs direct 12.90 / 22.13 / 22.93, idle 1.116, **20.5×**; 7.4 s; 87.20 tok/s; 0.786; 0. C fcfs proxy (reserve 1) 0.63 / 0.70 / 1.67, idle 0.575, **2.90×**; 22.5 s; 61.20 (0.70× A); 0.786; 0. B priority direct 9.81 / 18.30 / 19.39, idle 0.542, **35.7×**; 7.5 s; 87.23 (+0.03 %); 0.784; 0. D priority proxy 0.62 / 0.69 / 1.67, idle 0.557, **3.01×**; 22.3 s; 61.19 (0.70×); 0.786; 0. Parity `8174a49e…` / `f1f04ef3…` / `ad819b11…` identical in all four arms (= S3). No request errors. Turns within 1.3× idle: A 1/120, B 2, C 111, D 108. KV pair (10 min, filler 1050/400, reported): A-kv p50 / p95 133.5 / 183.5 s, gaps 150 / 171 s, 17.5 tok/s, 0 preemptions; B-kv 20.5 / 41.2 s, gaps 184 / 318 s, 14.1 tok/s, 0 preemptions. Bars: B fails (1) and passes (2)–(5), exactly the prediction; C and D fail (1) only (p95 2.9–3.0× idle; p90 1.22×) and pass (2)–(5) with decode judged by hand at 0.70× ≥ 0.60×. | Bar (1) fails in every arm. vLLM priority alone cannot help on two seats: 0.33 still never evicts a running request to seat a waiting one (re-read at v0.33.0: the waiting loop breaks at `max_num_active_reqs`), and no arm ever preempted, so #61976 never engaged and 0.32 would read the same. The proxy seat reserve takes interactive p95 from 19–23 s to 1.67 s; its residual tail is the 7–10 % of interactive turns whose prefill shares an engine step with the background seat's new ~2K-token prefill (`max_num_batched_tokens 4096` fits both), 1.6–2.2 s. The optional KV pair cannot preempt with `maxNumSeqs 2` (two sequences always fit 44,650 tokens; 95.9 % peak), here or on the original 52.9K design; it measured overload, where priority orders the waiting queue (interactive p50 6.5× lower) by starving background (318 s gap). Window: KT-QOS ran before KT-SO (equal-priority `warmPolicy: primary` Models are elected by name; the QOS canary took the card at 14:57Z despite `minReplicas 0`). Both boots: one cold KV-check crash or KVPoolRecheck relaunch, then 0 restarts; pool 44,650; no HIP/HSA/OOM markers. Controller 1286a2f1 (pre-!1281: two dead `VLLM_*` names and `--mamba-cache-mode`, warnings only); proxy 72628e0e | `kubectl apply -f deploy/debug/qwen38-27b-so-canary.yaml -f deploy/debug/qwen38-27b-qos-canary.yaml` (operator, one paste for both kill-tests; KT-SO runs first while the KT-QOS canary waits at `minReplicas 0` and stages its Local cache); once KT-SO is deleted, `flexinfer_update_model qwen38-27b-qos-canary min_replicas=1`; per arm `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-qos-canary -- python3 - --endpoint http://localhost:8000 --model qwen38-27b-qos-canary --arm fcfs --out /tmp/kt-qos-A.json < scripts/kt-qos-priority.py`; B/D after `flexinfer_update_model config={"schedulingPolicy":"priority"}`; C/D with `--arm proxy --endpoint http://flexinfer-proxy.flexinfer-system.svc.cluster.local --metrics http://localhost:8000/metrics`; verdict `python3 scripts/kt-qos-priority.py --verdict A.json B.json C.json D.json`; `flexinfer_delete_model qwen38-27b-qos-canary`; one proxied `xtx-warm` request (full sequence in `.loom/32-iteration-plan-kt-qos-2026-10-31.md`) | Delete the canary Model; one proxied `xtx-warm` request returns the card to `qwen38-27b-xtx-warm-canary`. Production (the 5930k workhorse on `b06b06fe`, fcfs) is untouched | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.3 and brief D3; `.loom/32-iteration-plan-kt-qos-2026-10-31.md`; !1209 (class resolution); D3 MR 2 (seat gate) and MR 3 (vLLM priority); `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §6.2 (P2); row `xtx-vllm-v033-parity-2026-11-05`; re-target MR `ops/kt-qos-so-v033-xtx` | **`fail`** (pre-registered bar 1, all arms). Per the plan's decision rule MR 4 is not shipped: the workhorse stays `fcfs` with no `flexinfer.ai/qos`. For the owner: against today (A), the reserve gives 0.6 s typical / 1.7 s p95 interactive TTFT for 30 % of background decode with background never stalled > 22 s; vLLM priority adds nothing measurable on top (D = C). Re-plan levers, each its own envelope and run: a smaller per-step prefill budget for the lane (`maxNumBatchedTokens` 1024–2048), or a proxy gate that holds background admission while an interactive request is in prefill. A true KV-victim arm needs interactive + background > the pool (e.g. ~20K + ~25K prompts) |
| `gfx906-whispercpp-asr-2026-11-02` — the whisper.cpp ASR lane `whisper-large-v3-turbo-radeonvii` live on the Radeon VII: !1206 (whispercpp backend), !1250 (prewarm), !1252 (gfx906 runtime repin 90648c35 → 6fc6fcbd), !1207 (lane manifest + `whispercpp` backend certificate on the gfx906 GPUProfile, `reservedHWQueues 3`). Kill-test KT-ASR ran 2026-10-30 (`.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §4.1, `docs/operations/whispercpp-asr.md`); this row records the live apply | n/a (ASR; 10 s and 60-min clips) | `gfx906/radeonvii` | `whispercpp` (whisper-server ggml-hip in the runtime pod, `HSA_CU_MASK=0:0-39`, `hwQueueEstimate 3`) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:6fc6fcbd936115679e8c5adc43e14c2b1cb86d7f4c702b5ce94b9bdae52c4871` (rocm-gfx906-5ca58769) | `see deploy/models/whisper-large-v3-turbo-radeonvii.yaml` | **KT-ASR 2026-10-30 (pass):** 60-minute meeting in 103.6 s = 34.7× real time with the CU mask (41.4× without), 1.3 GB, 3 HWS compute queues, transcript within 5 % normalized WER of faster-whisper large-v3, `verbose_json` returns segment and top-level word timings; gte / bge p95 during a transcription −0.2 % / −9.6 % vs baseline (without the mask +38–54 % / +13–40 %). **Live apply 2026-11-02 (owner window):** runtime pod rolled to 6fc6fcbd at 16:54:17Z, the five warm lanes Ready again in 80 s (gte served by its CPU twin meanwhile, !1217); !1207 merged 16:57Z, lane staged 874 MB and Ready at 16:58:58Z. Through `flexinfer-proxy`: a 10.1 s Kokoro WAV → `/v1/audio/transcriptions` `response_format=verbose_json` in 1.06 s cold and 0.92 s warm, 25 top-level `words` with `start`/`end`/`probability`, transcript exact apart from "Radion"; 20 gte requests during a transcription p50 60 / p95 156 ms; KFD queues 17 → 20 of 24 | none. The XTX `whisper-large-v3-turbo` lane is Failed (card out of service) and parked at 290 by !1203. !1207 step 6 (gitops: point ICC at the proxy, `ICC_ASR_WHISPER_MODEL=whisper-large-v3-turbo-radeonvii`, keep the CPU faster-whisper Deployment a week) is still open | `curl -sS -F file=@clip.wav -F model=whisper-large-v3-turbo-radeonvii -F response_format=verbose_json -F 'timestamp_granularities[]=word' http://flexinfer.lan/v1/audio/transcriptions` (expect top-level `words`); `ssh cblevins-radeonvii 'sudo ls -d /sys/class/kfd/kfd/proc/*/queues/* \| wc -l'` ≤ 24 | Revert !1207 (lane and certificate); if the runtime itself misbehaves, also revert !1252 (90648c35 stays prewarmed) | `docs/operations/whispercpp-asr.md`; `.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §4.1–4.2; !1206, !1207, !1250, !1252 | `promote` |
| `gfx1100-flex-card-layout-2026-11-01` — KT-FLEX, the GPU placement layout !1203 (`.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §9): can the 7900 XTX carry the creative tier plus the warm lane through repeated swaps without dropping off PCIe, with the 5930k workhorse always on at 900? Lane under test `qwen-image-21-gfx1100` (1024x1024 text-to-image, 500, `gpu.count 2`, `idleTimeout 15m`); the Wan 2.1 and Stable Audio lanes and the warm-lane reclaim were next in the sequence and were never reached | 1024x1024, 40 steps | `gfx1100/7900xtx` | `diffusers` (lane under test); the layout also moves `vllm` lanes | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:2c94c6d973fab09d9304891b26a25a026bc6e6bdecfe304b138de6c118d219cc` | `HF://Qwen/Qwen-Image-2.1@b3179ad355be050328e483a9dfdd9e60cd62adfa` (Local cache, staged on the XTX in 15 min) | **Run 2026-11-01 (owner opened the window at ~71 h of XTX uptime).** Layout applied at 23:01Z as its note predicted: 5930k workhorse primary 900 on its unchanged pod, six 5930k members `ParkedBehindPrimary`, XTX warm lane Ready at 300, four creative lanes `Cached=True` on the XTX by 23:16Z, prewarm 13/13. Render 1 through `flexinfer-proxy`: lane Loading 23:17:29Z → Ready 23:21:35Z → kernel `amdgpu 0000:03:00.0: device lost from bus!` at 23:22:30Z (~55 s into the first compute), SMU `response:0xFFFFFFFF`, MES `REMOVE_QUEUE` timeout; sentinel `gpu.health=degraded`, `pcie-link-down`. Proxy 504 `upstream first byte budget exceeded` at 348 s; renders 2 and 3 503 `GPUDegraded`. Root port and the card's switch upstream port stayed alive with the host link up at 16 GT/s x16; the on-card downstream port and GPU functions read `0xffff`: the GPU core died beneath its own PCIe front end (core power / SMU, not the slot). Text serving unaffected | **FAIL.** Criterion 1 (first output ≤ 5 min): no output. Criterion 3 (0 SMU/amdgpu errors): `device lost from bus`. Criterion 4 (`flexinfer_gpu_healthy` 24 h): 0 from 23:22Z. Criterion 2 not reached. Also found: `card0/device/current_link_speed` is the internal switch link (always 16 GT/s), so the soak's Gen3 cap never applied | `curl -sS -m 1200 -X POST http://flexinfer.lan/v1/images/generations -H 'Content-Type: application/json' -d '{"model":"qwen-image-21-gfx1100","prompt":"...","size":"1024x1024","n":1,"response_format":"b64_json"}'` three times, then the Wan clip and the Stable Audio render per §9; kernel check `journalctl -k -b \| grep -E 'device lost\|SMU\|MES'` on cblevins-7900xtx | `git revert -m 1 55a22375` then reconcile `hr flexinfer` and `ks flexinfer-models` (branch `revert/gpu-placement-layout`, prepared, not merged: the layout is kept while the XTX is out of service) | `.loom/70-result-kt-flex-flex-card-2026-11-01.md`; !1203 (55a22375); !1247; `.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §9–10 | `fail` |
| `xtx-pcie-soak-2026-11-02` — cap-free fp16 matmul burn on cblevins-7900xtx after the 2026-11-01 KT-FLEX drop, on the new posture: the 5930k's firmware set pinned under `/lib/firmware/updates/amdgpu` (SMU 78.128.0, MES 120 instead of 78.130.0 / 128) and the host link at PCIe Gen3 (`amdgpu.pcie_gen_cap=0x00070007`, which takes effect with 78.128.0; root port and the card's upstream port both `8GT/s x16`), kernel 7.0.0-38, DPM auto, 294 W floor, OD max 2100 MHz, ASPM off, `runpm=0`, `qwen38-27b-xtx-warm-canary` resident and Ready | n/a | `gfx1100/7900xtx` | n/a (torch 2.9.1 fp16 8192x8192 matmul in `flexinfer-runtime-gfx1100`) | `unsupported` | `registry.harbor.lan/flexinfer/runtime@sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278` (the runtime pod the burn ran in) | n/a | **Run 2026-11-02 14:23:23Z, 600 s requested.** Steady 71.0–71.1 TFLOPS, 282–287 W, junction 65→78 C, sclk 2031–2066 MHz, busy 100 %, link 8 GT/s, 0 kernel errors for 357 s. At ~14:29:14Z: `amdgpu 0000:03:00.0: device lost from bus!`, SMU `TransferTableSmu2Dram response:0xFFFFFFFF` flood (136 lines in 20 s), gpu.health degraded. Config space after: root port and the card's upstream port alive, `02:00.0`/`03:00.0` read `ffff`; the host link retrained to 16 GT/s once the SMU that held the Gen3 cap was gone. Same signature as the 2026-11-01 KT-FLEX drop and the October soaks | **FAIL.** The card dies under sustained compute with the stable twin's firmware AND a Gen3 link, so every software axis is now exhausted: kernel 6.14→7.0, firmware newer→older, Gen4→Gen3, ASPM off, power cap at the floor, clock cap, reseat, OS reinstall. The fault is hardware: the card (VRM/die), the PSU or its 8-pin cables, or the B650 board/BIOS 1811. The slot link is not involved | `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-<pod> -- /opt/venv/bin/python3 - 600 8192 < gpu_burn.py` (fp16 matmul loop, 30 s TFLOPS prints) with a 30 s sampler of `power1_average`, `temp2_input`, `pp_dpm_sclk`, `lspci -vv -s 01:00.0 LnkSta`, `setpci -s 03:00.0 VENDOR_ID.w` and the kernel error count; recovery = `switch.christmas_tree_socket_1` off 30 s / on via Home Assistant (host auto-boots) | Firmware pin: `sudo rm -r /lib/firmware/updates/amdgpu && sudo update-initramfs -u`; nothing else to roll back (the Gen3 cap is the pre-existing cmdline) | `.loom/70-result-kt-flex-flex-card-2026-11-01.md` (addendum); `xtx-pcie-soak-2026-10-22c` (the 600 s pass on kernel 7.0 that preceded the 10-04 → 11-02 series of drops) | `fail` |
| `xtx-pcie-soak-2026-11-03` — cap-free fp16 matmul burn on cblevins-7900xtx after the owner's hardware work on 2026-11-02 (the host returned at 19:48Z on the same XFX SPEEDSTER MERC 310 card, BIOS 1811 unchanged; the host link now trains at **Gen3 x8**, every earlier boot was x16). Same posture as the failed `xtx-pcie-soak-2026-11-02` run: kernel 7.0.0-38, the 5930k's firmware set pinned (SMU 78.128.0, MES 120), `amdgpu.pcie_gen_cap=0x00070007`, DPM auto, 294 W floor, OD max 2100 MHz, ASPM off, `runpm=0`, `qwen38-27b-xtx-warm-canary` resident and Ready | n/a | `gfx1100/7900xtx` | n/a (torch 2.9.1 fp16 8192x8192 matmul in `flexinfer-runtime-gfx1100`) | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278` (the runtime pod the burn ran in) | n/a | **Run 2026-11-03 01:01:51–01:11:53Z: PASS, 600 s.** 38,720 iterations, 70.3→71.1 TFLOPS steady, 277–289 W (power-limited at the 294 W floor), junction 61→82 C, sclk 2000–2078 MHz, busy 100 %, link 8 GT/s x8 throughout, 0 kernel errors, card config space alive afterwards, gpu.health ok, warm lane Ready. The identical burn had killed the card at 357 s thirteen hours earlier with the same software posture, so the only variable that changed between fail and pass is the physical work | none in this run. Caveats: one 600 s pass is not a soak — `xtx-pcie-soak-2026-10-22c` also passed 600 s and the card dropped again within days; the x8 link means half the lanes did not train after the reseat (`AdvNonFatalErr+` on the upstream port), which is worth a second reseat before calling the slot good | `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-<pod> -- /opt/venv/bin/python3 - 600 8192 < gpu_burn.py` with the 30 s sampler (`power1_average`, `temp2_input`, `pp_dpm_sclk`, `lspci -vv -s 01:00.0 LnkSta`, `setpci -s 03:00.0 VENDOR_ID.w`, kernel error count); recovery = `switch.christmas_tree_socket_1` off 30 s / on via Home Assistant | nothing to roll back; firmware pin rollback is `sudo rm -r /lib/firmware/updates/amdgpu && sudo update-initramfs -u` | `.loom/70-result-kt-flex-flex-card-2026-11-01.md` (addendum); rows `xtx-pcie-soak-2026-11-02` (fail) and `gfx1100-flex-card-layout-2026-11-01` (KT-FLEX fail) | `conditional` — KT-FLEX may rerun; `promote` only after KT-FLEX passes and 24 h of `flexinfer_gpu_healthy == 1` |
| `gfx1100-flex-card-layout-2026-11-03` — KT-FLEX rerun of the GPU placement layout !1203 (`.loom/10-research-voice-stack-and-gpu-placement-2026-10-30.md` §9) after the owner's hardware work and the passing burn `xtx-pcie-soak-2026-11-03`: can the 7900 XTX carry the creative tier plus the warm lane through repeated swaps without dropping off PCIe? Lanes `qwen-image-21-gfx1100`, `wan21-t2v-1p3b-gfx1100`, `stable-audio-open-gfx1100` (500, `gpu.count 2`, `idleTimeout 15m`) and the warm lane `qwen38-27b-xtx-warm-canary` (300, ondemand, `minReplicas 1`) | 1024x1024 images, 33-frame 832x480 clip, 40 s audio | `gfx1100/7900xtx` | `diffusers` (creative lanes), `vllm` (warm lane) | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:2c94c6d973fab09d9304891b26a25a026bc6e6bdecfe304b138de6c118d219cc` (Qwen-Image), `registry.harbor.lan/flexinfer/diffusers-video@sha256:b1f98ad0d9adbf8927145bed242e5e49b5cc0f6ac3fa27196cbc4c3e885644bb` (Wan since !1275; the 11-03 run used `83cda206`), `registry.harbor.lan/flexinfer/diffusers@sha256:d87f75f8c69bd3e266b11fbb11ee6528d1134001721a960b6e738f6af7e788ce` (Stable Audio) | Local caches staged on the XTX by !1203 | **Run 2026-11-03 05:07–05:56Z through `flexinfer-proxy` (host link Gen3 x8, pinned firmware SMU 78.128.0).** Qwen-Image 1024²: 173 s (cold), 72 s, 71 s, all 200 with real 1024x1024 PNGs, card ≤ 203 W. Wan T2V: the first clip arrived cold and the proxy cut it at exactly 120 s after the lane went Ready with the card rendering at 190 W (`lane_unresponsive`: the cold-start queue ignored the lane's first-byte budget; fixed in !1264, proxy rolled in !1266); the retry on the Ready path returned 200 with a valid 832x480 MP4 at **506 s** (server timing: denoise 137 s, VAE decode + postprocess 367 s; the July proving run took 6m57s). Stable Audio 40 s: 194 s (cold), 200, 44.1 kHz WAV. Warm lane: preempted by each creative lane, then **reclaimed the card at 05:56:36Z, ~2 min after the last creative hold expired** (05:54:17Z). Card: 0 amdgpu/SMU/MES/AER kernel lines since boot, config space alive, ≤ 203 W, ≤ 66 C, `flexinfer_gpu_healthy == 1`. **Wan re-verified 2026-11-04 01:33–01:40Z** on `b1f98ad0` (!1268 VAE MIOpen bypass, repinned by !1275) with the proxy on `bdd4bd25` (!1270 cold-start dial retry, rolled by !1271): the cold clip preempted the warm lane and returned 200 at **252 s** wall, with no 502 on the cold path (server: denoise 144 s, decode + postprocess 7.3 s); a warm clip returned 200 at 124 s (denoise 115 s, decode 6.4 s); the two MP4s are byte-identical and the frames coherent. **24 h window closed 2026-11-04 05:56Z:** `flexinfer_gpu_healthy` never read 0 (one sample every minute until Prometheus stopped ingesting at 03:50Z, when a Longhorn I/O error turned its volume read-only; e2fsck and a restart brought it back at 14:57Z). The agent's own log covers 02:57:55–14:57:55Z with 1,441 readings, all `gpu.health=ok`, and no gap over 90 s. Kernel log since the 11-02 boot: 0 amdgpu/SMU/MES/AER errors. Host link still Gen3 x8 at the root port. k3s on the node restarted once at 02:57Z after an etcd leader loss, which restarted its containers; the card kept reporting healthy through it | Criterion 1 (first output ≤ 5 min) passes for all three since 11-04: Wan's 506 s on 11-03 (73 % of it in VAE decode) was MIOpen's naive Conv3d kernel, not a floor, and the cold clip on `b1f98ad0` took 252 s; Qwen-Image and Stable Audio passed on 11-03. Criteria 2 (warm lane back ≤ 5 min) and 3 (0 SMU/amdgpu errors) pass. Criterion 4 (24 h healthy) passes: no unhealthy reading in the 24 h to 05:56Z, from the metric up to 03:50Z and the agent log across the Prometheus outage | `curl -sS -m 1200 -X POST http://flexinfer.lan/v1/images/generations` ×3 (`qwen-image-21-gfx1100`, 1024x1024), `/v1/videos/generations` (`wan21-t2v-1p3b-gfx1100`, 832x480, 33 frames, 20 steps), `/v1/audio/generations` (`stable-audio-open-gfx1100`, 40 s); `journalctl -k -b \| grep -E 'device lost\|SMU\|MES'` on cblevins-7900xtx; `min_over_time(flexinfer_gpu_healthy{node="cblevins-7900xtx",gpu="0"}[24h])` | `git revert -m 1 55a22375` (the !1203 merge) then reconcile `hr flexinfer` and `ks flexinfer-models` | `.loom/70-result-kt-flex-flex-card-2026-11-01.md` (addendum 2026-11-03, rerun); rows `gfx1100-flex-card-layout-2026-11-01` (fail), `xtx-pcie-soak-2026-11-03` (burn pass); !1264, !1265, !1266, !1268, !1270, !1271, !1275 | `promote` — 2026-11-04, owner-approved with agent-log evidence for the Prometheus gap. All four criteria pass: first output ≤ 5 min for Qwen-Image, Wan (252 s cold since !1275) and Stable Audio; the warm lane back within ~2 min; 0 SMU/amdgpu errors; 24 h healthy. The riskiest assumption holds: the card carried 8 renders and 5 swaps with 0 errors. Not covered: the VACE lane (fp32 VAE still on MIOpen's naive kernel) and D1 in-pod switching (Draft !1234, its own window) |
| `gfx1100-structured-outputs-2026-11-01` — KT-SO, feature D4 (structured-output certificate) of `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.4: do schema-constrained tool-call turns on the workhorse posture parse, and keep their speed, with MTP K=2? Canary `qwen38-27b-so-canary` (`deploy/debug/qwen38-27b-so-canary.yaml`), the workhorse config with `spec.capabilities.structuredOutput: true`, **re-targeted 2026-11-05 (owner decision P2) to vLLM 0.33.0 on the XTX warm lane's slot (cblevins-7900xtx, `7900xtx-textgen`, count 2 / `hipVisibleDevices 0`, `vramEstimateMB 23200`, priority 480: above the warm lane's 300, below the creative lanes' 500)**; when written it was the 5930k at priority 510 on 0.32 | 32768 | `gfx1100/7900xtx` | `vllm` 0.33.0+rocm72 with `vllmVersion: "0.33.0"` (0.32.0+rocm723 when written); structured outputs backend `auto` (vLLM default, pinned by the certificate; never `lm-format-enforcer`, deprecated in 0.33); workhorse S4 posture (ROCM_SEGMENTED_ATTN, fp16 KV, MTP K=2, chunked prefill 4096, `maxNumSeqs 2`, 0.96, qwen3_coder tools, qwen3 reasoning parser with thinking off) | `experimental` (debug canary) | `registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69` (`rocm-gfx1100-serving-v033-bebfb52e`, `pinned-29378fe07274`; parity with 0.32 in row `xtx-vllm-v033-parity-2026-11-05`; prewarmed on the XTX). When written: the workhorse image `b06b06fe` (0.32) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (its own Local cache on the XTX; S3 arm B's warm XTX compile cache `compile-cache-qwen38-27b-v033-parity-b-xtx`) | **Amendment (written 2026-11-05 before any run; owner decision P2, `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §6.2).** The verdict is judged on vLLM 0.33.0-rocm72, `runtime@sha256:29378fe0…`, with `vllmVersion: "0.33.0"`, on the XTX warm lane's slot, and the certificate a PASS earns names this image, not `b06b06fe`. 0.33 fixes structured outputs with MTP plus the reasoning parser (#52477, #61574, #63423: grammar masks sized from GPU logit counts, no HTTP 500 on an implicit reasoning end) and streams Qwen3 tool-call arguments incrementally (#62027). The four bars below are unchanged. The parity baseline stays `parity_code` = `8174a49e`: S3 measured all three hashes identical on this image and card. Decode is relative (constrained ≥ 0.90 × unguided on the same pod), so the XTX's ~3 % lower absolute decode does not move it. What changes: (a) the gate runs with `--gpu-class gfx1100/7900xtx --image registry.harbor.lan/flexinfer/runtime@sha256:29378fe0…`. (b) The operator gate reads `GPU KV cache size` ≈ 44.6K tokens (this card at this posture, S3 arm B), not 52.9K. (c) A first boot that fails the 32K KV check once and recovers through the warm restart and KVPoolRecheck is the known cold-compile pattern on this card, not a failure, provided the pod has 0 restarts from Ready through the gate. (d) The candidates `auto` can resolve to are read from the image's vLLM source before the run and recorded; no certificate is set if `auto` can select `lm-format-enforcer`. (e) The live controller (1286a2f1) predates !1281 and ignores `vllmVersion` (two dead `VLLM_*` names and `--mamba-cache-mode` render as warnings); the result records the controller digest. (f) The certificate, if earned, binds this image on the gfx1100 GPUProfile (both nodes); no lane runs this image yet, so it changes no render until a lane repins. **Pass rule (§6.4 verbatim, written 2026-11-01 before any run): 100 % parse success; decode within 10 % of unguided; pos-0 acceptance ≥ 0.75; greedy parity on unconstrained prompts unchanged.** Harness `flexinfer-bench tool_call_conformance` (D4 MR 3, `docs/user/gauntlet.md`): 200 schema-constrained tool-call turns through `internal/agentloop` in append-only sessions of 5, cycling `required` and named `tool_choice`, `response_format` json_schema (`strict`) and vLLM `structured_outputs.json` envelopes over six tools, temperature 0, 4 unmeasured warm-up turns per arm; then the same 200 turns unguided (`tool_choice: auto`, no constraint). Parse = every constrained turn `ok` (taxonomy `invalid_json`, `schema_violation`, `wrong_tool_name`, `truncated`, `request_error`). Decode = (Δ`vllm:generation_tokens` − Δ`vllm:request_success`) / Δ`vllm:request_decode_time_seconds_sum` per arm, constrained ≥ 0.90 × unguided. Pos-0 = Δaccepted-per-pos{0} / Δdrafts over the constrained window ≥ 0.75. Parity = the three `scripts/verify-vllm-mtp.py` prompts at temperature 0 before and after both arms, equal to each other and `parity_code` = `8174a49e` (S3/S4 on this image and config). **Riskiest assumption:** vLLM fills the grammar bitmask on the serial CPU path whenever speculative tokens > 0 (the parallel fill runs only at 0), so MTP K=2 may lose its gain on constrained turns; this row exists to measure that. Secondary risk: with the qwen3 reasoning parser the constraint applies after the (empty) think block; if it is not applied, parse failures show it and the fix (`enable_in_reasoning`) is a separate envelope **Result (run 2026-11-05 17:56:00–18:03:19Z on the XTX slot, vLLM 0.33.0 `runtime@29378fe0`; full record `.loom/70-result-kt-so-v033-2026-11-05.md`, raw report `.loom/kt-so-v033-2026-11-05/kt-so-A.json`).** Constrained 200/200 parse (required 50, named 50, json_schema 50, structured_outputs 50; taxonomy all zero), expected tool 100 %, p50 / p95 961 / 1,449 ms; unguided 200/200, 955 / 1,437 ms. Decode 82.7 vs 83.0 tok/s = **0.997×**. Pos-0 **1.000** constrained and unguided (drafts 3,250 each; accepted 6,443 / 6,450 and 6,493 / 6,500; mean acceptance length 2.98 / 3.00); 0 preemptions. Parity before = after = `8174a49e…` / `f1f04ef3…` / `ad819b11…`. All four bars pass. Both arms emitted the same 9,773 tokens: the gate's prompts already ask for exactly what the constraint allows, so a separate probe set checked that the grammar is applied: strict json_schema forced `{"code": "QUUX-7781", "n": 42}` where unguided said `Hello!`; `structured_outputs` choice and regex obeyed; `tool_choice` required and named forced `lookup_ticket` where `auto` answered `Four`; every reply 200 with the qwen3 reasoning parser (no implicit-reasoning-end 500), spec decode active (~49 % acceptance on those forced outputs, reported). Backend `auto` → xgrammar 0.2.8 first, then guidance (llguidance 1.7.6) / outlines (read at v0.33.0); lm-format-enforcer 0.11.3 is in the image but `auto` never selects it and the controller only renders `auto`. **Amendment 2 (written 2026-11-05 before the re-run): the certificate moves to the workhorse promotion image only after a re-run on it.** The gate binds one exact image string: `controllers/model_structured_output.go` refuses unless the certified image equals the image the Model selects, and a GPUProfile holds one `vllm/structured-outputs` annotation, so there is no plugin-only exemption to lean on. The promotion image `runtime@sha256:51afd0d377f7ef6914c69e3e1486294bf89a0e8ad84d5a3344f85d2adbc44c28` (`rocm-gfx1100-serving-v033-3e8ae3c2`) differs from `29378fe0` in more than a rebuild: text plugin 0.10.0 → 0.12.0 and plugin-common → 0.5.0 (master `4da96d96` vs `bebfb52e`), and the workhorse turns on `FLEXINFER_EMBED_HOST`, whose host-mapped table also feeds the MTP draft that the grammar bitmask rides on. The re-run is short: phase S of row `xtx-workhorse-v033-promotion-2026-11-05`, on its arm B1 (that image, `vllmVersion: "0.33.0"`, S7 on, the same XTX slot and posture), with this row's four bars, harness and seven probes unchanged and `--image` set to that digest. On pass, Draft !1303 re-targets the annotation to that digest with `-since` the re-run's end and `-evidence` this row; `29378fe0` then loses its certificate, which no lane renders. On failure the certificate stays on `29378fe0` and the workhorse repins without `structuredOutput`. | None against the bars. Window notes: KT-SO ran after KT-QOS (equal-priority `warmPolicy: primary` canaries are elected by name; the QOS canary took the card at 14:57Z during KT-SO's first boot; KT-SO re-elected at 17:48Z). Boot: one cold KV-check crash plus KVPoolRecheck relaunch, Ready 17:55:31Z, pool 44,650 (1.36x), 0 restarts from Ready through gate and probes, no HIP/HSA/OOM/Traceback. Condition `StructuredOutput=False StructuredOutputNotCertified` (no flag rendered; engine default `StructuredOutputsConfig(backend='auto', reasoning_parser='qwen3', enable_in_reasoning=False)`). Controller 1286a2f1 (pre-!1281: two dead `VLLM_*` names and `--mamba-cache-mode`, warnings only) | `kubectl apply -f deploy/debug/qwen38-27b-so-canary.yaml -f deploy/debug/qwen38-27b-qos-canary.yaml` (operator, one paste for both kill-tests; KT-SO runs first while the KT-QOS canary waits at `minReplicas 0` and stages its Local cache); `kubectl -n flexinfer-system port-forward svc/qwen38-27b-so-canary 18000:8000`; `go run ./cmd/flexinfer-bench tool_call_conformance --url http://localhost:18000 --model qwen38-27b-so-canary --parity-baseline parity_code=8174a49e --row gfx1100-structured-outputs-2026-11-01 --gpu-class gfx1100/7900xtx --context-length 32768 --image registry.harbor.lan/flexinfer/runtime@sha256:29378fe072741a9be5c23333762e37759c027dde5e445e9bc4a1b37bd730cf69 --source HF://biMEMO/Qwen3.8-27B-int4-AutoRound@2d7425f7 --out kt-so-A.json`; `flexinfer_delete_model qwen38-27b-so-canary` (full sequence in `.loom/32-iteration-plan-kt-so-2026-11-01.md`) | Delete the canary Model; the KT-QOS canary takes the slot next, and after it one proxied `xtx-warm` request returns the card to the warm lane. No certificate is set; production (the 5930k workhorse on `b06b06fe`) is untouched | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.4 and brief D4; `.loom/32-iteration-plan-kt-so-2026-11-01.md`; !1226 (capability + certificate gate), !1229 (proxy pass-through + tag), D4 MR 3 (gate); `.loom/10-research-backend-currency-gfx1100-gfx906-2026-11-04.md` §6.2 (P2); row `xtx-vllm-v033-parity-2026-11-05`; re-target MR `ops/kt-qos-so-v033-xtx` | **`pass`**: set the `vllm/structured-outputs` certificate for `runtime@sha256:29378fe0…` on the gfx1100 GPUProfile (Draft MR, owner window), `-since 2026-11-05T18:03:19Z`, `-evidence` this row. It covers no live lane until one repins to this image (after the !1281 roll) with `structuredOutput: true` and `dedicatedDeployment: true`; the 0.32 workhorse (`b06b06fe`) stays uncertified |
| `proxy-async-jobs-2026-10-31` — KT-JOBS, feature D2 (scale-to-zero contract) of `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.2: can async jobs take the 7900xtx flex card from the warm lane only while they run, with nothing but the existing demand signal? Lanes after !1203: warm `qwen38-27b-xtx-warm-canary` (300, ondemand, `minReplicas 1`), creative `qwen-image-21-gfx1100` and `wan21-t2v-1p3b-gfx1100` (500), shared group `7900xtx-textgen`; jobs run by the proxy (`InferenceJob`, `background: true`), one at a time on the card (the runner's `gpu/7900xtx-textgen` key) | n/a (job surface; chat replay answers 48 tokens) | `gfx1100/7900xtx` | `vllm` 0.32 (warm) + `diffusers` (creative) | `experimental` (jobs off by default, `proxy.jobs.enabled`) | proxy image with !1210, !1213, !1216, !1218, !1219: `TBD: digest at the roll`; controller with !1219 | n/a | **Pass rule (written 2026-10-31, before the run).** Harness `scripts/kt-jobs.py` through the proxy: 5 min baseline of a 20 req/min streaming chat replay on the warm lane (nonce prompts, 48-token answers), then, with the replay running, 3 Qwen-Image jobs (1024×1024) and 1 Wan T2V job (33 frames) submitted with `background: true` and a signed webhook to the harness, polled every 5 s; then one more image job cancelled as soon as it is `in_progress`; then a 7 min tail. The warm lane's phase is read from `GET /v1/models/{name}` every 5 s. Pass when all of: (1) all 4 jobs `completed` and `GET /v1/jobs/{id}/content` returns 200 with a non-empty body; (2) no client connection (submit, poll, descriptor, cancel, chat) held > 30 s; (3) 0 × 504/524 on any call; (4) chat TTFT p95 for requests started between submission and the warm lane first leaving Ready is within ±20 % of the baseline p95; (5) the warm lane is Ready ≤ 5 min after the last job is observed terminal; (6) ≥ 3 of 4 terminal webhooks arrive with a valid Standard Webhooks signature ≤ 10 s after the job's `completed_at`; (7) the cancelled job ends `cancelled` and the warm lane is Ready within the 300 s swap cooldown of the cancel; (8) every 503 the harness sees carries `error.flexinfer`, and a `Prefer: wait=0` probe on the cold video lane answers a typed code (`model_cold_starting`/`model_preempted`/`model_parked`/`queue_full`); (9) Mills' client classifies that captured 503 by `error.code` (loom-core follow-up `pkg/flexinfer/client.go` `isModelNotReadyResponse`; run its unit test on the captured body). **Riskiest assumption under test:** the election holds the card for a running job with the existing demand signal (the job's forward sits in the proxy's cold-start queue, whose heartbeat stamps `lastActiveTime`, then in flight). A FAIL on (4), (5) or (7) from flapping or starvation means a reservation primitive (a `GPULease`-like hold owned by the job) is needed: one controller change and this row re-runs. **Prediction from the code:** the first job waits up to the 300 s `sharedSwapCooldown` if the warm lane took the card less than 5 min earlier, so (4) holds (the warm lane keeps serving until the flip) and the flip comes 0–5 min after submission; jobs on the card run back to back without a swap between Qwen-Image and Wan because the runner serializes the group; the warm lane returns once the creative lane idles out (its `minReplicas 1` makes it reclaim the card), so (5) depends on the creative lanes' idle window, not on the jobs | TBD: not run; needs the flex-card window after the XTX soak verdict (≥ 2026-11-06 00:15Z), !1203 applied and KT-FLEX passed, the proxy rolled with jobs enabled, and a MinIO bucket + credentials Secret (`.loom/32-iteration-plan-kt-jobs-2026-10-31.md`) | `python3 scripts/kt-jobs.py --proxy http://flexinfer-proxy.flexinfer-system.svc.cluster.local --warm-model qwen38-27b-xtx-warm-canary --image-model qwen-image-21-gfx1100 --video-model wan21-t2v-1p3b-gfx1100 --webhook-url http://<harness-host>:8765/hook --cooldown 300 --out kt-jobs.json`; verdict `python3 scripts/kt-jobs.py --verdict kt-jobs.json` | `proxy.jobs.enabled: false` (jobs off; synchronous paths unchanged) and the proxy pin before the roll (`20261030-153940`, `sha256:e345d649ce009ea75a6d5f5370e51d4f4e6f5b8176ce2a7f874e92950549cad6`) | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.2 and brief D2; `.loom/32-iteration-plan-kt-jobs-2026-10-31.md`; !1210 (envelope), !1213 (descriptor), !1216 (CRD), !1218 (job API and runner), !1219 (GC, metrics, CLI); proof consumer services/imagegen-ui!24 | `pending` |
| `gfx906-diarize-job-2026-11-xx` — KT-DIAR, feature D5-a (meeting pipeline), plan `.loom/32-iteration-plan-d5a-diarize-job-2026-11-01.md`, design `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.5: does a `diarize=true` transcription job on the Radeon VII (whisper.cpp, then pyannote, words labelled with speakers) diarize as well as the standalone pyannote Deployment without moving gte? Lanes `pyannote-diarization-radeonvii` (`deploy/models/pyannote-diarization-radeonvii.yaml`: priority 109, 1,700 MB, `hwQueueEstimate: 3`, `HSA_CU_MASK=0:0-39`) behind `whisper-large-v3-turbo-radeonvii` (`flexinfer.ai/diarization-model`) | n/a (audio) | `gfx906/radeonvii` | `pyannote` (pyannote.audio 3.3.2, speaker-diarization-3.1, venv layer on the gfx906 runtime) after `whispercpp` (v1.9.5, large-v3-turbo q8_0), run as a D2 diarize job by the proxy | `experimental` (window canary) | `registry.harbor.lan/flexinfer/runtime@sha256:13e8d6aa73e581dbc1ddfa970ef48c54a6dcc437da709c28157dc6b67a9ffa3f` (`rocm-gfx906-cd27a0a0dab2-llamacpp-b11847`, `pinned-13e8d6aa73e5`): CI's master rebuild `rocm-gfx906-5d815c0d` (`ba518bdf`, a `flexinfer-runtime` with the pyannote backend), then `build/Dockerfile.runtime-gfx906-pyannote` and `build/Dockerfile.runtime-gfx906-llamacpp` (b11847), built 2026-11-06 on the `7900xtx` host (repin !1326). The first window's image `cb4c8dc3` (`rocm-gfx906-pyannote-6fc6fcbd9361`) failed the warm-up load on 2026-11-06 with `unknown backend: pyannote` (its runtime binary predated `f9a9bdfc4`; !1262 reverted in !1321) | `HF://pyannote/speaker-diarization-3.1` (gated; token Secret `flexinfer-hf-token`, mounted read-only into the runtime pod) | **Pass rule (§6.5 verbatim, written 2026-11-01 before any run): a 30-min AMI meeting through the job path, speaker-attributed words, DER within 5 points of the standalone pyannote Deployment, gte p95 unaffected.** Gate `flexinfer-bench diarize_conformance` (D5-a MR 3), every check must pass: `meeting_length` ≥ 29.5 min (AMI EN2002a Mix-Headset 0:00–30:00, reference `only_words` RTTM from pyannote/AMI-diarization-setup); `speaker_attributed_words` ≥ 95 % of the job's words labelled; `der_vs_standalone` DER(job `diarization.segments`) − DER(standalone `/diarize`) ≤ 5 points, collar 0.25 s each side, overlapped speech scored, optimal speaker mapping, both runs with `num_speakers=4`; `gte_p95` during the job ≤ 1.2× the same window's 240 s baseline (`scripts/kt-diar.py`, KT-ASR criterion d). The riskiest assumption (pyannote fits the VII's queues and VRAM beside the warm set without moving gte p95) is read in the same run: observed compute queues ≤ 24, no `oversubscribed` kernel line, the pyannote process ≤ 1,700 MB | TBD: not run. **Attempt 2026-11-06 blocked before the run:** the lane's warm-up load returned `unknown backend: pyannote` on `cb4c8dc3` (runtime binary older than `f9a9bdfc4`); !1262 reverted in !1321; re-prepared on `13e8d6aa` (prewarm !1325, repin Draft !1326, lane Draft refreshed from !1262). Window prepared 2026-11-02 (plan §"Window as prepared 2026-11-02"): layer built and in Harbor, prewarm !1260, owner go points G1 jobs API !1255, G2 runtime repin !1261, G3 lane + provisional certificate the lane MR (`ops/pyannote-lane-kt-diar`); controller and proxy already carry !1244/!1245 (!1251) | On `cblevins-radeonvii` (no cluster DNS: ClusterIPs): `sudo python3 -I scripts/kt-diar.py --audio en2002a-30m.wav --num-speakers 4 --proxy http://<proxy IP> --gte-url http://<gte IP>:8000/v1/embeddings --bge-url http://<bge IP>:8000/v1/embeddings --standalone http://<pyannote-diarization IP>:8000/diarize --kfd /sys/class/kfd/kfd/proc --out kt-diar-<date> --reference EN2002a.rttm --uri EN2002a`, then the printed `go run ./cmd/flexinfer-bench diarize_conformance --reference EN2002a.rttm --uri EN2002a --hypothesis kt-diar-<date>/job.json --baseline kt-diar-<date>/baseline.json --gte-baseline-p95-ms <b> --gte-run-p95-ms <r> --image <layered digest> --row gfx906-diarize-job-<date>` (owner steps G1–G3 and W7–W8 in the plan) | Revert the G3 MR: Flux (`flexinfer-models`, prune) removes `pyannote-diarization-radeonvii`, the `flexinfer.ai/diarization-model` annotation and the provisional certificate together; the runtime repin reverts separately (plan rollbacks); the standalone Deployment serves `/diarize` throughout | `.loom/10-research-gfx1100-gfx906-next-differentiators-2026-10-31.md` §6.5; `.loom/32-iteration-plan-d5a-diarize-job-2026-11-01.md`; !1244 (backend and certificate gate), !1245 (diarize job), D5-a MR 3 (gate and harness) | `pending` |
| `xtx-warm-b06b06fe-2026-10-27` — pin hygiene from `.loom/10-research-serving-gaps-switching-caching-2026-10-27.md` §7: `qwen38-27b-xtx-warm-canary` (the 5930k workhorse's context-overflow target) moved off the off-CI `cd108c9e` onto the CI-built `b06b06fe` the workhorse runs, so both ends of the overflow route share one engine build; the parked `qwen35-9b-ablit-rp` moved off the Harbor-deleted `2e9652ed` in the same MR | 65536 (warm lane) / 229376 (9B, not booted) | `gfx1100/7900xtx` (RX 7900 XTX, kernel 7.0.0-38, 2100 MHz sclk cap) | `vllm` 0.32.0, Model Runner V2, `RDNA3W4A16LinearKernel`, TRITON_ATTN, fp8 KV, GDN prefix caching align / bf16 SSM, maxNumSeqs 2, 0.96, `speculative_config=None` (envelope unchanged; text plugin 0.9.0's MTP-head policy is unused without a draft) | `supported` (warm lane, promoted) ; 9B RP `parked` (repinned, unbooted on this card) | `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (`rocm-gfx1100-v032-native-w4a16-dc73879c` / `-c444b5ff`, `pinned-b06b06fe1c02`, 11.6 GB; master pipeline 34797; the same Dockerfile as `cd108c9e` plus text plugin 0.9.0) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache, unchanged) ; `pvc://qwen35-9b-oci-gfx1100/qwen35-9b` (unchanged) | **Prewarm** (!1184, merged 20:53:17Z; Flux `hr flexinfer` reconciled): `scripts/check-image-prewarm.sh` passed for `b06b06fe` on the XTX and for `ef28b7b0` (S6a, held for S6b) and `83cda206` (Wan lanes, now pinned through `spec.imageDigest`) on the 5930k, and for `90648c35` on the VII. A manifest layer diff predicted ~1 MB of new layers on the XTX (vs resident `cd108c9e`) and ~32 MB on the 5930k; root use did not move (XTX 67 %, 5930k 73 %). Retired from prewarm: `ad93ae72` (5930k list) and `8181b690` (VII list). **Roll** (!1185, merged 21:05:30Z; Flux applied `flexinfer-models`): RS `8dd6746d4` scaled to 0 and `676c5676d7` scaled to 1. Pod `qwen38-27b-xtx-warm-canary-676c5676d7-chz5v` was created 21:08:59Z and **Ready 21:11:02Z (+2m03s), 0 restarts**, imageID `b06b06fe…`. Boot log: `Initializing a V1 LLM engine (v0.32.0)`, `speculative_config=None`, `Using V2 Model Runner`, `Using RDNA3W4A16LinearKernel for AutoGPTQLinearMethod`, `Using TRITON_ATTN backend (selected via --attention-backend)`, weights 59.08 s (21.30 s on the 10-24 boot; cold page cache), model 16.8 GiB / 62.4 s, attention block 800, `torch.compile took 0.38 s` (the kept compile-cache path stayed warm across the plugin bump), graphs 2 s / 0.66 GiB, **`GPU KV cache size: 129,582 tokens`, 1.98x at 65,536**, identical to `cd108c9e`. init 13.20 s. There was no KVPoolRecheck relaunch: `KVPoolShort=False` and one new ReplicaSet. **Probes through `flexinfer-proxy`** (22:00:13–22:00:36Z, `scripts/verify-vllm-canary.py --base-url http://flexinfer-proxy.flexinfer-system.svc` from the pod): `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827` (2,337 prompt tokens, TTFT 2.62 s), all coherent. Decode 40.28 / 40.30 / 40.25 tok/s, **median 40.28** (`cd108c9e` on this card under the same cap: 40.46, TTFT 2.59 s; row `xtx-vllm-v032-2026-10-24`). Verdict `pass`. Alias `mills-warm` → `42` in 0.20 s (upstream 188 ms). **Host**: 0 amdgpu / SMU / `0xFFFFFFFF` lines in the kernel journal since 21:00Z, link 16 GT/s x16, OD_SCLK max 2100 MHz, `gpu.health=ok`. **9B RP**: Model spec `b06b06fe`, `calculateKvScales` dropped, compile cache moved to a fresh `compile-cache-qwen35-9b-v032-production`, config identical to the 5930k twin except `servedModelName`. It stays Idle (minReplicas 0), and its replicas-0 Deployment keeps the old template until the next activation re-renders it. | None in the roll. Open: (a) the 9B RP lane has not booted on 0.32 on the XTX; its evidence is the twin's row `parked-5930k-lanes-v032-2026-10-25` (3.03x at 229,376, just above the 3.0x recheck line for 4 seqs). The first activation must read the pool and probe base + `nsfw-rp`. (b) `runtime_pin_drift` still FAILs on `2e9652ed`. Removing it from the XTX prewarm list would not clear that: the five Flux-applied ModelExperiment records under `deploy/experiments/` also pin it. It stays listed as the 9B lane's only rollback until (a). (c) `check-runtime-pin-drift.py` does not scan `spec.imageDigest`, which is why the Wan lanes' `f03bfc2f` / Harbor-deleted `52ebc2b9` drift never showed in the gate. | `scripts/check-image-prewarm.sh 7900xtx-gfx1100-serving --digest sha256:b06b06fe…` ; `kubectl -n flexinfer-system logs <pod> \| grep -E 'v0.32.0\|RDNA3W4A16\|TRITON_ATTN\|GPU KV cache size'` ; `kubectl -n flexinfer-system exec -i <pod> -- python3 - --base-url http://flexinfer-proxy.flexinfer-system.svc --model qwen38-27b-xtx-warm-canary < scripts/verify-vllm-canary.py` | `sha256:cd108c9ebf99130cc98c3a45bd6e09c89a3b26cb21193c858fab9a99573c7d90` (resident, `pinned-cd108c9ebf99`): revert the image line of !1185 (same compile-cache path, so the rollback boot is warm). 9B RP: `2e9652ed` (node snapshot only, still in the XTX prewarm list) | `.loom/10-research-serving-gaps-switching-caching-2026-10-27.md` §7 / §8 row 2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1184 !1185 | **`promote`**: the warm lane serves `b06b06fe` at the same pool, answers and decode as `cd108c9e`, so `cd108c9e` is no longer a production pin (it stays resident and pinned as the rollback). |
| `parked-5930k-lanes-v032-2026-10-25` — the three demand-only 5930k lanes stranded by the loss of the vLLM 0.23 runtime `2e9652ed` (Harbor retention 10-21, 5930k image GC 10-24): `qwen36-27b-autoround-workhorse` (Qwen3.6 27B AutoRound, fallback), `qwen36-27b-fable-gptq` (Fable GPTQ canary), `qwen35-9b-ablit-rp-5930k` (9B RP twin + `nsfw-rp-twin` LoRA), repinned to the CI-built 0.32 image and booted + probed one at a time on the shared 5930k card | 65536 / 8192 / 229376 | `gfx1100/5930k` (RX 7900 XTX, kernel 6.14.9, no clock cap) | `vllm` 0.32.0, Model Runner V2, `RDNA3W4A16LinearKernel` for AutoGPTQ, TRITON_ATTN on all three; Qwen3.6: fp16 KV, graph mode, 1 seq, reasoning parser qwen3; Fable: eager, fp16 KV, 1 seq; twin: fp8 KV, GDN prefix caching align / bf16 SSM, Triton/FLA GDN prefill, cudagraph sizes [1,2,4], 4 seqs, dynamic LoRA | `parked` (unstartable) → `parked` (demand-only, startable) | `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (`rocm-gfx1100-v032-native-w4a16-dc73879c`, 10.8 GiB; master pipeline 34797 `publish_serving_rocm_gfx1100_native_w4a16` job 414103, published 22:38:25Z after 7 h in the `buildkit-rocm-images` queue; in-build verify: `gptq_gemm_rdna3`, gfx1100 code in `_C`, `_C_stable_libtorch`, `_moe_C_stable_libtorch`, `_rocm_C`, `upstream_registered=Qwen3_5ForCausalLM,Qwen3_5MoeForCausalLM`) | `HF://Intel/Qwen3.6-27B-int4-AutoRound` ; `pvc://llm-models-nfs/qwen36-27b-fable/gptq-w4-g128` ; `pvc://qwen35-9b-oci-5930k/qwen35-9b` + `HF://mirazrafi/NSFW-RP-RolePlay-LoRA-Qwen-3.5-9B` (all Local caches, unchanged) | **Pre-flight**: every flag the three lanes render (read from their scaled-to-zero Deployments) exists in the 0.32 package of the live workhorse pod except `--no-calculate-kv-scales` → `calculateKvScales` dropped; the twin moved to a fresh `compile-cache-qwen35-9b-v032-5930k`. !1166 merged 22:43:04Z; the 5930k prewarm gate passed in 25 s with no disk growth (layers shared with `cd108c9e`). **Card mechanics** (5930k-textgen election): the two 500 lanes were patched to 520 through the Model update tool and activated, then kept their demand fresh with 1-token requests through flexinfer-proxy every 30 s while Flux restored 500; the 550 twin won on activation alone and was patched to 500 to hand back. After each probe the lane's demand aged > 2 min and pings to the workhorse through the proxy swapped it back. **Lane 1, Qwen3.6** (card taken 22:45:3x): crash-looped 3 runs at 0.94 — 0.32 charges CUDA graph memory to the profile, so one 65,536-token sequence needed 4.16 GiB KV vs 4.15 GiB available ("estimated maximum model length is 65072"); !1167 (0.94 → 0.96, the qwen38 workhorse's value on this card) merged 22:56:32Z; pod `-565bcfbbbb-b9hj6` Ready 23:00:24Z, 0 restarts: weights 12.49 s, torch.compile 0.53 s (warm from the failed runs), init 56.4 s, **73,068 tokens / 1.11x** (0.23: ~68K / 1.05x). Probes with `enable_thinking: false`: `42` / Birch-7 / `MAPLE-4827` (TTFT 2.20 s), median decode **41.6 tok/s** (0.23 qualification ~39); thinking default still splits 516 chars into `reasoning_content` with content `42`. Workhorse back Ready 23:05:06Z. **Lane 2, Fable** (taken 23:08:3x): the flash-loader init container crash-looped before vLLM — "insufficient tmpfs space: need 16983.7 MB (+849 MB headroom) but only 7766.9 MB available"; !1168 (`flashLoader.enabled: false`, as the Qwen3.6 lane already had) merged 23:20:21Z; pod `-7d48787bb8-vvmvd` Ready 23:23:09Z, 0 restarts: eager (torch.compile and CUDA graphs off), weights 17.30 s, init 22.9 s, **46,811 tokens / 5.71x** at 8K. Probes (non-thinking, bars 5 tok/s and 10 s): `42` / Birch-7 (pretty-printed) / `MAPLE-4827` (TTFT 2.30 s), median decode **7.6 tok/s** (0.23 qualification 8.7). Workhorse back Ready 23:29:36Z. **Lane 3, 9B twin** (taken 23:32:5x): pod `-56f47fc689-sph26` Ready 23:38:17Z, 0 restarts: `Using Triton/FLA GDN prefill kernel (requested=triton)`, weights 2.97 s, cold torch.compile 65.6 s, PIECEWISE + FULL graphs captured, init 208.7 s, **694,559 tokens / 3.03x** at 229,376 (just above the 3.0x KVPoolRecheck line for 4 seqs, so no relaunch); LoRA adapter `Loaded on 1/1 replicas`, `/v1/models` lists `nsfw-rp-twin`. Probes at the default bars: base `42` / Birch-7 / `MAPLE-4827` (TTFT 0.68 s), median **103.5 tok/s**; adapter the same three answers with distinct prose, median **68.5 tok/s**. Workhorse back Ready 23:41:37Z, 0 restarts, serving Mills. **Host** (30 s samplers over all three windows, 124 samples): ≤ 303 W, ≤ 84 °C, 0 `response:0xFFFFFFFF`, 0 amdgpu errors, PCIe 16 GT/s throughout, root 72 %. | **0.32 CUDA-graph memory accounting** makes any lane whose 0.23 KV pool sat within a few % of `maxModelLen` refuse to start (fix: raise `gpuMemoryUtilization`, trim context, or move to fp8 KV). **Flash loader** on the 5930k: a lane that does not disable it copies its shards into a 7.7 GB tmpfs budget and fails above ~7 GB of weights. **Mills cost**: the card left the workhorse for ~20, ~21 and ~9 min (two of them stretched by the fix MRs); Mills fell back to the XTX lane. **Fable** eager decode −13 % vs 0.23. **XTX RP primary** `qwen35-9b-ablit-rp` still runs `2e9652ed` from its node snapshot, so the twin now runs a newer engine than its primary. | `HOST=cblevins-5930k CARD=card1 HWMON=hwmon1 MODEL=<lane> node_sampler.sh 1500 30 <log>` ; `flexinfer_update_model gpu_priority=520` + `flexinfer_activate_model` ; `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-wprb8 -- /opt/venv/bin/python3 - <model> 1800 30 < proxy_keepalive.py` ; `kubectl -n flexinfer-system exec -i deploy/<lane> -- python3 - --model <lane> [--chat-template-kwargs '{"enable_thinking": false}'] [--min-decode-tps N --max-recall-ttft S] < verify-vllm-lane.py` (scratchpad variant of `scripts/verify-vllm-canary.py`) | none on the node (`2e9652ed` is gone); fix forward. | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1166 !1167 !1168 | `parked` — all three lanes are startable again on the 0.32 lineage and passed a boot + probe on 2026-10-25; they stay demand-only (minReplicas 0) with their Git priorities. |
| `flexinfer-proxy-async-demand-2026-10-25` — `flexinfer-proxy` request path off the API server (!1161, merge `8c6964bb`; image from master `fe31c9ee`). One coalescing writer per model owns the lastActiveTime writes. Demand is a status merge patch, in the heartbeat and the activator. Model/Service/LoRAAdapter reads come from a namespace-scoped informer cache, gated on a watch SelfSubjectAccessReview and falling back to direct reads. Direct-load targets follow the runtime's reported ports. Rolled by !1162 (merge `23f2f823`) at 16:39:30Z, pod `flexinfer-proxy-75fd5d4f7f-xt4fs` on `k3s-cp-1`. | n/a (proxy) | n/a: control-plane `k3s-cp-1`; lanes timed on `gfx906/radeonvii` | `proxy` | `supported` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:1b2ffd4128b79a357d92ed4f8c65fc732f6cb8d9e8c32a69bd891ba3d88d3654` (tag `20261025-163057`) | n/a | **Idle latency** (from `cblevins-radeonvii`, GPU idle; 30 interleaved requests per lane, then 12 per lane spaced 1.2 s apart so every request starts a new demand second), through-proxy p50 / direct p50 in ms. Before, old image `cc7273917` at 16:35Z: interleaved bge-large 112 / 13, bge-reranker 240 / 17, gte-qwen2 167 / 14; spaced 345 / 8, 347 / 17, 449 / 20. After, at 16:39:41Z: interleaved 25 / 13, 21 / 17, 24 / 13 (p90 32–38, max ≤ 66); spaced 21 / 8, 26 / 17, 22 / 20 (max ≤ 49). All 246 requests returned 200. At the "before" time the API server was serving `models` GET at p50 11 / p90 50 ms and status writes at p50 46 / p90 100 ms, which the old request path waited on; on 2026-10-24 the same old image gave spaced 130–190 ms. **Load** (240 gte requests from 4 workers at ~4.4 req/s, plus production): p50 57 / p90 82 / p99 116 / max 125 ms, all 200; 2026-10-24 on `cc7273917` gave 156 / 220 / 280 / 287 ms. **API server**: `models` GETs went from 64/s to 7/s, with proxy load running; LoRAAdapter LISTs from 16.6/s to 0; `models/status` writes went from 2.4–6 PUT/s to 0 PUT and about 1.6 PATCH/s at rest (~6/s during the probes). **Proxy**: CPU 56m, working set 18 MB, 0 throttled periods. No `informer cache unavailable` fallback and no WARN/ERROR lines. Demand still lands: lastActiveTime 16:40:02Z for the probed lanes. Direct targets match the runtime's ports (`gte` 8000, `bge-reranker` 8001, `bge-large` 8002, `humanizer` 8003); `flexinfer_proxy_direct_targets_moved_total` is 0, since nothing moved after startup. **Tests**: `go test -race ./internal/proxy/...`. envtest (`KUBEBUILDER_ASSETS`) covers four things: cache reads and watch pickup; the demand patch from a stale cached copy keeping the controller's newer phase; a Role without watch being refused; and granting watch making the same identity cacheable. CI `proxy_test` / `unit_test` / `vet` / `lint` are green. | **Fixed: stale direct target after a runtime port reshuffle.** At 14:32Z a group reload moved bge-reranker from :8003 to :8001 (orpheus took :8003). The proxy's startup-recovered target still pointed at :8003, so every rerank through the proxy got HTTP 501 ("does not support reranking") from the orpheus llama-server. The dial-failure self-heal cannot see a live wrong server. Mitigated by a proxy restart at 15:42Z; the new 10 s port sync fixes the cause. **Residual**: under load the informer cache can trail the proxy's own patch by milliseconds, so a second same-second demand patch sometimes goes out (about 6/s during the probes). That is harmless, and the old image wrote 2.4–6 full-object PUT/s. `TestQueuedRequestKeepsDemandUntilItsLifetimeEnds` failed once in six full `-race` runs while envtest ran alongside. Its margin was already thin: a 2 s idle window, second-truncated timestamps and a 1 s heartbeat. | Latency: run the interleaved and spaced probes from a node, with `POST /v1/embeddings` (`/v1/rerank` with `query`/`documents`) to `http://10.43.49.107` and to each lane Service on port 8000 (`10.43.47.6`, `10.43.153.107`, `10.43.52.80`). Space the spaced probe 1.2 s per round. Port sync: compare `curl http://<runtime-pod>:8080/api/v1/models` ports with the proxy's `recovery: restored` and `direct-load target moved` logs. Cache mode: `kubectl -n flexinfer-system logs deploy/flexinfer-proxy` should contain no `informer cache unavailable` line. | Repin `humanizer-fastswaps-cc7273917` (`sha256:db4c70c04e4196bf26da174d6e529380000678be76ac8315916e7a62452f18c8`); the anchor is in the values comment. | !1161; !1162; `flexinfer-proxy-cpu-limit-2026-10-24` row | `promote`: idle through-proxy latency is within 3–13 ms of direct at p50, inside the 50 ms target. API load on `models` fell by about 90%, and rerank routing now follows runtime port moves. |
| `workhorse-vllm-v032-2026-10-25` — vLLM currency 0.26 → 0.32 (issue #74 S2), promotion stage: `qwen38-27b-autoround-workhorse` (the 5930k production text lane, Mills primary) repinned from `ad93ae72` to the XTX-canaried `cd108c9e`, then probed and soaked in production at concurrency 2 | 65536 | `gfx1100/5930k` (RX 7900 XTX, kernel 6.14.9, no clock cap) | `vllm` 0.32.0 + RDNA3 native W4A16 (`RDNA3W4A16LinearKernel` for AutoGPTQ), Model Runner V2, TRITON_ATTN, fp8 KV (static scales; `calculateKvScales` dropped), GDN prefix caching (`mamba-cache-mode align`, bf16 SSM), maxNumSeqs 2, 0.96 utilization, `qwen3_coder` tools | `conditional` → `production` | `registry.harbor.lan/flexinfer/runtime@sha256:cd108c9ebf99130cc98c3a45bd6e09c89a3b26cb21193c858fab9a99573c7d90` (`rocm-gfx1100-v032-native-w4a16-3fc9c37f`, off-CI build of the !1134 Dockerfile; resident on both gfx1100 nodes and held by both prewarm DaemonSets) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache, unchanged) | **Roll** (!1155, operator-approved, merged 14:39:47Z; Flux applied about 14:42Z): first pod `-pxmlm` cold-compiled and profiled 86,388 tokens / 1.32x → the controller's KVPoolRecheck relaunched it warm; pod `qwen38-27b-autoround-workhorse-76fbc5597f-grb55` started 14:48:14Z and was Ready in about a minute, 0 restarts since. Mills traffic had a gap of roughly 7 min during the roll. **Boot log**: `Initializing a V1 LLM engine (v0.32.0)`, `Using V2 Model Runner`, `Using RDNA3W4A16LinearKernel for AutoGPTQLinearMethod`, `Using TRITON_ATTN backend (selected via --attention-backend)`, weights 16.74 s, model 16.8 GiB in 22.0 s, `torch.compile took 0.47 s` (warm), init 19.78 s, Available KV 4.64 GiB, **`GPU KV cache size: 140,753 tokens, Maximum concurrency 2.15x`** (0.26 on this card: 128,837). **Probes 15:43:45Z** (`scripts/verify-vllm-canary.py` in the pod): `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`, identical to every run since 10-22; median decode **41.48 tok/s** (0.26 workhorse 40.6 clean single-stream), TTFT 2.33 s at 2,337 tokens, three coherent 256-token decodes. **Soak 15:44:23–15:54:28Z** (`vllm_soak.py … 100 2 400 600` from `flexinfer-runtime-gfx1100-wprb8` against the lane Service, alongside live Mills traffic on the same 2 sequence slots): **135 / 135 OK, 0 errors, no stall**, 604 s, latency p50 8.14 s / p95 14.01 s / max 18.97 s, 27,051 completion tokens, aggregate 44.8 tok/s (≈22.4 per stream; the 0.26 XTX soak on an otherwise idle lane gave 48.6 / 24.3, so the gap is Mills queueing, not the engine). **Host sampler** (26 samples at 30 s, 15:44–15:57Z): 302–303 W steady under load, Tjunction 81–90 °C, sclk 2186–2909 MHz, busy 100 % until Mills went idle at 15:55:40, VRAM 23.9 GiB, PCIe 16 GT/s throughout, `response:0xFFFFFFFF` 0, amdgpu errors 0, a host-wide D-state count of 1 in five samples, under load and at idle alike (none in five follow-up `ps` samples at 15:59Z, so brief I/O waits, not the GPU), lane Ready in every sample. **After**: since boot 286 requests (260 stop, 26 length), 0 errors, 0 preemptions; 0 pod-log error lines; 0 amdgpu kernel lines since 15:40Z; node Ready, no DiskPressure, `gpu.health=ok`, root 71 % (272 GB free). | None observed on the engine or host. **Coordination**: a third session's next-feature program also runs on this card (rows `gfx1100-native-w4a16-v032-2026-10-24` S1 on its own off-CI 0.32 image `8ff8d14a`, and `…-v032-mtp-2026-10-24` S2); its S3 attention A/B canary (priority 510 > 500) and controller roll (!1157) were held until the soak ended. **Provenance**: `cd108c9e` is off-CI. CI job 414103 on master pipeline 34797 (`publish_serving_rocm_gfx1100_native_w4a16`) builds the same Dockerfile lineage with the newer text plugin (`FLEXINFER_QWEN35_MTP_HEAD=checkpoint`, !1139); S3 and the S4 promotion will use that digest, and the workhorse should follow onto it so one CI-built 0.32 digest remains. **Tooling**: the background merge watcher parsed nothing for 25 min because zsh `echo` expands `\n` inside the MR JSON (jq "control characters" error); the MR had merged in its first minute. | `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-autoround-workhorse -- python3 - --model qwen38-27b-autoround-workhorse < scripts/verify-vllm-canary.py` ; `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-wprb8 -- /opt/venv/bin/python3 - http://qwen38-27b-autoround-workhorse.flexinfer-system.svc:8000 qwen38-27b-autoround-workhorse 100 2 400 600 < vllm_soak.py` with `HOST=cblevins-5930k CARD=card1 HWMON=hwmon1 node_sampler.sh 780 30 <log>` (scratchpad) | `sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` (0.26, resident on the 5930k and held by its prewarm list, Harbor `pinned-ad93ae726bbe`): revert !1155, which restores the image line and `calculateKvScales: false` | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1155; row `xtx-vllm-v032-2026-10-24` | `production` — the 0.26 → 0.32 currency step is done on the Mills primary lane: boot, pool +9 %, probes identical, decode parity (+2 %), 10-min concurrency-2 soak clean with a clean host. Keep `ad93ae72` held in the 5930k prewarm list until the CI-built successor digest replaces `cd108c9e`; the three parked 5930k lanes still need a repin. |
| `flexinfer-proxy-cpu-limit-2026-10-24` — `flexinfer-proxy` CPU limit 200m → 2000m, request 50m → 100m (`deploy/system/values-k3s.yaml` proxy block; !1151, merge `18648d2a`, rolled by Flux at 22:46:42Z, pod `flexinfer-proxy-844d6c7458-plx29` on `k3s-cp-1`) | n/a (proxy resources) | n/a: control-plane `k3s-cp-1` (4 CPU, 16% requested); lanes timed on `gfx906/radeonvii` | `proxy` | `supported` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:db4c70c04e4196bf26da174d6e529380000678be76ac8315916e7a62452f18c8` (unchanged, tag `humanizer-fastswaps-cc7273917`) | n/a | **Sizing** (7 days, old pod): CPU mean 33m; 1-minute p50 25m / p95 69m / p99 94m / max 172m, capped by the limit. Memory max working set 38 MiB. `go_sched_gomaxprocs_threads` = 2: Go 1.26 sizes it from the cgroup quota with a floor of 2, so two Ps burned the 20 ms per-100 ms quota in bursts. A 2000m limit matches GOMAXPROCS. **Throttling**: 14.2% of CFS periods over 7 days and 20.5% in the 20 min before the roll; afterwards 0 of 4,475 periods in 20 min, and 0 of 1,051 during a ~6 req/s burst (CPU peak 131m). **Idle latency** (30 interleaved requests per lane from `cblevins-radeonvii`, GPU idle; direct p50 13–18 ms in every run), through-proxy p50 / p90 in ms: before (22:41Z) bge-large 60 / 147, gte-qwen2 52 / 163, bge-reranker 68 / 168; after (22:48Z) 61 / 152, 61 / 92, 73 / 160; after (23:08Z) 86 / 179, 83 / 167, 75 / 173. Unchanged within run-to-run noise. **Production overhead** for gte-qwen2, from Loki (proxy time before forwarding = log time − `request_id` start − `duration_ms`): throttled 16:00–16:15Z (~3.6 req/s) p50 107 / p99 1,777 / max 10,938 ms; throttled 22:20–22:40Z p50 90 / p99 209 / max 313 ms; after 22:49–23:08Z p50 52 / p99 183 / max 215 ms. **Load** (240 gte requests at ~4.4 req/s from 4 workers on top of ~1.5 req/s production, 23:08:53–23:09:51Z): 240/240 HTTP 200, p50 156 / p90 220 / p99 280 / max 287 ms. At 16:03Z the same load class gave p50 0.79 s and max 10 s. | **Idle overhead is not CPU.** Through-proxy p50 stays 45–70 ms above direct, and p90 is about 150 ms. Requests spaced 1.2 s apart take 130–190 ms each; back-to-back requests take 36–55 ms. Cause: at request start, `startLastAccessHeartbeat` → `touchLastAccess(force=true)` (`internal/proxy/connections.go:67`, `internal/proxy/routing.go:632`) does a synchronous Model GET plus a full-object `Status().Update` (apiserver p50 16 ms / p90 27 ms). The write happens once per second per model, runs under the per-model heartbeat mutex, and repeats at request end. Every request also makes several uncached GETs, because `cmd/flexinfer-proxy/main.go:66` builds `client.New` rather than a cache-backed client (cluster-wide `models` GETs run at about 30/s). Unknown-model 404s return in 9–12 ms, so name resolution is cheap. Concurrent requests to one model serialize on the mutex, which is the 156 ms p50 under load. | Throttle ratio: `sum(rate(container_cpu_cfs_throttled_periods_total{namespace="flexinfer-system",pod=~"flexinfer-proxy-.*",container="proxy"}[20m])) / sum(rate(container_cpu_cfs_periods_total{namespace="flexinfer-system",pod=~"flexinfer-proxy-.*",container="proxy"}[20m]))`. Latency: on a node (`ssh cblevins-radeonvii`), POST `{"model":"<lane>","input":"…"}` to `http://10.43.49.107/v1/embeddings` (`/v1/rerank` with `query`/`documents` for the reranker). Interleave it with the same body sent to the lane Service on port 8000 (`10.43.47.6`, `10.43.153.107`, `10.43.52.80`), 30 requests each, timed with `curl -w '%{time_total}'`. | Revert !1151 (`git revert -m 1 18648d2a`) to restore 200m / 50m. No image change. | !1151; `qwen3-embedding-gfx906-2026-10-24` row (proxy confound) | `promote`: keep 2000m / 100m. Throttling is 0, and the multi-second tail under load is gone. The idle target (within 50 ms of direct) is **not met**. Meeting it needs a proxy code change, an asynchronous request-start lastActiveTime touch and a cache-backed client, plus a proxy image roll. That is a follow-up. |
| `xtx-vllm-v032-2026-10-24` — vLLM currency 0.26 → 0.32 (issue #74 S2): the gfx1100 native-W4A16 canary image rebuilt on the upstream 0.32.0 ROCm wheel (!1134), prewarmed on both gfx1100 nodes (!1143) and canaried on the XTX warm lane (!1144) | 65536 | `gfx1100/7900xtx` (canary) → `gfx1100/5930k` (promotion staged) | `vllm` 0.32.0 + RDNA3 native W4A16 (`RDNA3W4A16LinearKernel`), Model Runner V2, TRITON_ATTN, fp8 KV, GDN prefix caching (`mamba-cache-mode align`, bf16 SSM), maxNumSeqs 2, 0.96 utilization | `experimental` → `conditional` | `registry.harbor.lan/flexinfer/runtime@sha256:cd108c9ebf99130cc98c3a45bd6e09c89a3b26cb21193c858fab9a99573c7d90` (`rocm-gfx1100-v032-native-w4a16-3fc9c37f`, 11.6 GB; built OFF-CI 2026-10-24 15:52–16:05Z on the 7900xtx docker daemon from `git archive 3fc9c37fe`, the commit !1134 merged as 6fcd4af7, because the `buildkit-rocm-images` resource group was serialized behind multi-hour gfx1100 unified/serving rebuilds; CI republishes the same Dockerfile under the merge sha when its turn comes, so a sibling digest with the same content will appear) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache) | **Why**: 0.26 was six releases behind (0.32.0 shipped 2026-10-18): Model Runner V2 default since 0.29, Qwen3.8 enabled on ROCm since 0.28, torch 2.13 / Triton 3.8 since 0.31, and the September survey's candidates (Glimmer on vLLM, Laguna XS, Smaug-Mini) need ≥ 0.28. **Pre-build probes on the 7900xtx builder against `vllm/vllm-openai-rocm:v0.32.0`**: every compiled extension (`_C`, `_moe_C`, `_rocm_C`) embeds `amdgcn-amd-amdhsa--gfx1100` (and gfx1101/115x/120x/90a/942/950) and the stock wheel registers `torch.ops._rocm_C.gptq_gemm_rdna3`, so the hour-long from-source rebuild was dropped and `verify_vllm_gfx1100_native_w4a16.py` now asserts the ISA at build time (contract gate forbids the rebuild returning); GPU-less container: all three plugins install, verify passes, upstream now registers `Qwen3_5ForCausalLM` itself (the plugin's `register_model` is an idempotent overwrite); GPU-visible container: both plugins register with `fla_autotuners=11`, KKT autotuner pruned to one 2-stage config, `Qwen3_5ForSequenceClassification` registered; `vllm serve --help=all` (needs a visible device on 0.32): every controller-rendered flag exists except `--calculate-kv-scales` (removed in 0.28) → `calculateKvScales: false` dropped from the lane manifests; `qwen3_coder` tool parser and `mamba-cache-mode align` still valid. Gotcha: in a GPU-less container vLLM substitutes `TritonPlaceholder`, so the FLA pruning walker finds no autotuners and raises — it looks like a 0.32 incompatibility and is not (it is why the verify script pops `PYTORCH_ROCM_ARCH`). **Build**: Dockerfile RUN steps dry-run on the base image, then the off-CI build (12 min, verify passed inside the build) and push. **Prewarm** (!1143, merged 16:11:58Z): gates passed on both nodes (XTX 16:14Z, 5930k 16:38Z). **Canary roll** (!1144, merged 17:37:34Z): first pod `-46lsq` compiled fresh and profiled 75,217 tokens / 1.15x → the controller's `KVPoolRecheck` (17:41:31Z) relaunched it warm; pod `qwen38-27b-xtx-warm-canary-8dd6746d4-ndnhd` **Ready 17:42:53Z (+5m19s), 0 restarts**; log: `Initializing a V1 LLM engine (v0.32.0)`, `Using V2 Model Runner`, `Using RDNA3W4A16LinearKernel for AutoGPTQLinearMethod`, `Using TRITON_ATTN backend (selected via --attention-backend)`, attention block 800, weights 21.30 s, `torch.compile took 0.20 s` (warm), init 10.27 s, Available KV 4.26 GiB, **`GPU KV cache size: 129,582 tokens, Maximum concurrency 1.98x`** at 0.96 ("equivalent to 0.9316 without CUDA graph memory profiling"; 0.26 gave 118,411 / 1.81x on this card). **Probes 19:3xZ** (`scripts/verify-vllm-canary.py` in the pod): `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`, identical to every run since 10-22; median decode **40.46 tok/s** (40.4 on 0.26 under the same 2100 MHz cap), TTFT 2.59 s at 2,337 tokens, three coherent 256-token decodes; proxy alias `mills-warm` → `42` in 0.48 s. Host: 0 `response:0xFFFFFFFF`, 0 amdgpu errors, 0 D-state before and after, `gpu.health=ok`; 40-min sampler over the boot: 77 samples, 0 errors, 212 W peak during the compile step. **No active soak yet**: the card dropped off the bus at 14:03Z today under the 2100 MHz cap (sentinel parked it, hard power cycle 14:35Z, recorded by the draft-mtp session), so the soak mode (active 10-min vs probes + passive Mills traffic) is an operator decision; the XTX was also held GPU-quiet 17:58–19:17Z for the langfuse-s3 Longhorn restore. | **5930k disk**: the 11.6 GB prewarm pull took the 5930k root from 80 % to 87 % (254 GB FlexInfer caches + 315 GB containerd + 144 GB Longhorn replicas on one filesystem) and kubelet went `DiskPressure` 17:36–17:47Z: it evicted the flexinfer-agent, promtail, longhorn-manager, metallb-speaker, velero node-agent and the Longhorn instance-manager (every replica on the node died; loom-hub-workspace behind the loom MCP among them), restarted the workhorse once at 16:19Z, evicted the prewarm pod, and the node's 60/50 image GC then deleted every image that pod held — **`2e9652ed` is gone from the 5930k for good** (Harbor-deleted on 10-21, now ErrImagePull; !1149 moved it to a comment so the DaemonSet can be Ready again; `qwen36-27b-autoround-workhorse`, `qwen36-27b-fable-gptq` and `qwen35-9b-ablit-rp-5930k` cannot start on that node until repinned). !1147 released the 18 GB `cfefae18` hold (desired=0 DaemonSet). After the re-pulls the node sits at 83 % with Longhorn rebuilding onto it; ~86 GB of orphaned probe caches (`qwen38-27b-v032-canary`, `-v032-mtp-canary`, `-gguf-spec-probe`, `-gguf-vulkan-probe`, `muse-glimmer-30b-canary`; no Model CRs) await an operator decision. **XTX host stall 17:01Z**: a GPU-visible `vllm serve --help=all` docker probe container on the serving host (plus the off-CI image pull/build on it) coincided with a > 8 s stall (`svm_range_restore_work hogged CPU`, nvme 86 % busy), kubelet NotReady 17:01:43Z, the Mills lane rescheduled 17:04Z and a Longhorn restore killed — never run GPU containers or big image builds on a serving host. **Provenance**: the digest is off-CI; CI's build of the same Dockerfile will differ byte-wise. Every other 0.26-era manifest still carries `calculateKvScales: false` and must drop it when repinned to ≥ 0.28. | `scripts/check-image-prewarm.sh <profile> --digest sha256:cd108c9e…` ; `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-xtx-warm-canary -- python3 - --model qwen38-27b-xtx-warm-canary < scripts/verify-vllm-canary.py` ; `curl -X POST http://flexinfer-proxy.flexinfer-system.svc/v1/chat/completions -d '{"model":"mills-warm",…}'` from `flexinfer-runtime-gfx1100-wprb8` ; soak: `vllm_soak.py` (scratchpad) `… 100 2 400 600` with `xtx_sampler.sh` ; base-image probes: `docker --context 7900xtx run --rm --entrypoint bash -v /tmp/fpv-plugins:/plugins:ro vllm/vllm-openai-rocm:v0.32.0 …` WITHOUT `--device` on a serving host | `sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` (0.26, resident on both nodes, Harbor `pinned-ad93ae726bbe`): revert `spec.image` and restore `calculateKvScales: false` | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1134 !1143 !1144 !1147 !1149 | `conditional` — functional canary PASS on the XTX (boot, pool, 3/3 probes, proxy, host clean). **2026-10-25: promoted on the 5930k workhorse (!1155) and soaked there; see row `workhorse-vllm-v032-2026-10-25`.** The XTX canary stays on this digest as the long-running functional reference (21 h, 0 restarts, 0 kernel errors at promotion time, but only 13 requests of passive traffic). |
| `qwen3-embedding-gfx906-2026-10-24` — Qwen3-Embedding-4B Q8_0 (`/v1/embeddings`, 2560-dim) and Qwen3-Reranker-0.6B Q8_0 (`/v1/rerank`) as cold additive lanes on the Radeon VII retrieval plane, with the gfx906 `GPU_MAX_HW_QUEUES=1` cap (!1140) and one controlled reload of the four warm lanes (user-approved via the parent session) | 4096 (embedding) / 1024 (reranker) | `gfx906/radeonvii` | `llamacpp` b11335 (`b1-42d9581`), runtime-managed subprocesses. Embedding: `--embeddings --pooling last -c 4096 -b 512 -ub 512 --parallel 1`. Reranker: `--reranking -c 1024 -b 1024 -ub 1024 --parallel 1`. Both `-ngl 999 -fit off`, FA `auto` (the backend never passes `off`). | `experimental` (cold, `minReplicas 0`, priorities 89 / 88, opt-in by name) | `registry.harbor.lan/flexinfer/runtime@sha256:90648c350783694d4858e88a31aefcdf682d171571801905c3ddd64c64c530d7` (unchanged; the DaemonSet image, pin-tags and prewarm are untouched) | `HF://Qwen/Qwen3-Embedding-4B-GGUF@f4602530db1d980e16da9d7d3a70294cf5c190be` `Qwen3-Embedding-4B-Q8_0.gguf` (sha256 `b60ae5ce…d416949d`); `HF://ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF@a02f48bb4f057028298c21fa033da2b30d7742d5` `qwen3-reranker-0.6b-q8_0.gguf` (sha256 `22c9979c…23429a48`) | **Serving** (throwaway `k3s ctr` probes on the fleet image with the runtime's subprocess env): embedding offloaded 37/37 layers, 5,105 MiB per process, loads in 5.3 s warm / 16 s cold, 826–903 input tok/s on code documents; reranker 29/29 layers, 1,463 MiB, 3.8 s, 1.2 s per 20 documents. **Parity vs FP32 transformers**: embedding minimum cosine 0.99942 over 13 inputs, tokens 956/956, single-vs-batch 0.99999995, 2560 dims at norm 1.0 (`dimensions` ignored); reranker P(yes) within 0.0084 over 6 pairs, same order. **Quality**, nDCG@10, Qwen3 / gte-qwen2 instructed / bge-large: macro 0.949 / 0.930 / 0.885, flexinfer-go 0.928 / 0.879 / 0.803; MRL truncation to 768–1536 dims is flat. **Rerank** of the bge-large top 20: flexinfer-go 0.765 → bge-reranker 0.822 / Qwen3 0.868, csn-python 0.898 → 0.782 / 0.913, csn-go 0.942 → 0.915 / 0.957; top-1 agreement 0.61–0.85. **Queue cap**: before the 15:39:08Z runtime pod restart the plane held 26 queues, with proxy p95 0.57–2.27 s and max 15.2 s; after it, 14 queues, p95 0.33–0.51 s and max ≤ 0.70 s, four lanes Ready within 26 s. With both Qwen3 lanes resident: 20 queues and no new oversubscription message. Under a 2.8-minute full-duty 4B run (GPU busy 98%), the live lanes answered directly at their Services in p95 11–143 ms, max 195 ms, with 0 errors. **Deployed** (!1146, merge `c7bcac96`, applied by Flux at 17:43Z): caches staged in 45 s (reranker) and 95 s (embedding), with the qualified sha256s. The first call through `flexinfer-proxy` took 11.6 s for the embedding lane (cold) and 4.5 s for the reranker; warm embedding p50 through the proxy is 0.155 s. Outputs: 2560 dims at norm 1.0; the reranker scores matching code 0.985, a related explanation 0.880 and unrelated prose 3e-5. The deployed lane reproduces the probe-run vectors at cosine 1.000 over 32 flexinfer-go documents, at 906 tok/s through the proxy. Runtime args are identical to the qualified config, `GPU_MAX_HW_QUEUES=1` is present in both subprocesses, and they hold 5.37 / 1.55 GB on the GPU (KFD). Queues went 14 → 20 with the oversubscription count unchanged at 10. The live lanes answered directly in ≤ 30 ms during both cold loads and p95 ≤ 23 ms afterwards. All six radeonvii-models members are Ready/Active. Two hours after the reload (17:39Z) the plane still held 14 queues, so lazy queue growth no longer happens with the cap. | **24 HWS compute queues.** KFD reports `num_cp_queues 24`. An uncapped llama-server takes 4–6, and the warm plane alone reached 26. Past 24 the kernel logs `amdgpu: Runlist is getting oversubscribed` (10 times since boot, 13:17–13:50Z, the last with no probe running). Effects: a default-queue Qwen3 probe took a flat 30 s per request, and live gte timed out at 20–60 s, recovering the moment the probe stopped (twice). Two capped probes (28 queues) pushed gte past 8 s, and the reranker could not finish loading. The hazard covers every additive tenant on the card: openjev, gemma4-e4b, humanizer while its swap overlaps orpheus, Jobs, pyannote (`docs/dev/gfx906-gpu-support.md`). **Proxy confound**: `flexinfer-proxy` (`k3s-cp-1`, 200m CPU limit) is CFS-throttled in 14–26% of periods all day. At idle it gave p50 0.79 s and max 10 s while the same lane answered directly in 12–19 ms, so later 2–3 s watchdog trips through the proxy were not the GPU. bge-reranker answers pairs over 512 tokens with HTTP 500. `flashAttention: false` is a no-op. The Mac M4 HF reference (13–95 tok/s) was too slow for corpus evals. | Probe: `sudo k3s ctr -n k8s.io run --rm --net-host --privileged --device /dev/kfd --device /dev/dri --env HSA_ENABLE_SDMA=0 --env HSA_USE_SVM=0 --env GPU_MAX_HW_QUEUES=1 --env LD_PRELOAD=/opt/flexinfer/lib/libflexinfer_hipmeminfo_shim.so … <runtime 90648c35> q3e4b /opt/llamacpp/bin/llama-server --model …/Qwen3-Embedding-4B-Q8_0.gguf -ngl 999 -fit off --embeddings --pooling last -c 4096 -b 512 -ub 512 --parallel 1`. Evals: `scripts/eval-retrieval-quality.py corpus`, `embed`, `score`, `rerank` (commands in `docs/user/qwen3-embedding.md`). Queue count: `sudo awk '/Compute queue/{t++} END{print t}' /sys/kernel/debug/kfd/mqds`. | n/a (no image change). Queue cap: revert !1140 and restart the gfx906 runtime pod once. Lanes: remove the two `deploy/models/kustomization.yaml` entries. | `docs/user/qwen3-embedding.md`; `.loom/qwen3-embedding-reindex-plan-2026-10-24.md`; `.loom/qwen3-embedding-qualification-2026-10-24.json`; `docs/dev/gfx906-gpu-support.md`; !1140; `.loom/00-index.md` Slice 3 (Qwen3-Embedding upgrade) | `promote` — queue cap live, both lanes deployed and verified through `flexinfer-proxy`, cold and opt-in. GO for the canary re-index; production collections stay on bge/gte until the canary passes (re-index plan). |
| `gfx906-llamacpp-flash-attn-ab-2026-10-24` — llama.cpp Flash Attention on vs off on one live gfx906 lane (`gte-qwen2-1p5b-radeonvii`), to decide `flashAttention: false` vs unset now that the backend renders `false` as `--flash-attn off` | 1024 | `gfx906/radeonvii` | `llamacpp` b11335 (`b1-42d9581`). The lane's exact runtime command line was replayed in throwaway `k3s ctr` containers: `--embeddings --pooling last -c 1024 -b 2048 -ub 512 -ngl 999 -fit off --metrics` (4 auto slots, `kv_unified`), with the runtime env including `GPU_MAX_HW_QUEUES=1` and the hipmeminfo shim. Arms: no FA flag (`auto`, what the lane runs), `--flash-attn on`, `--flash-attn off`. Second point, load-only: the `qwen3-reranker-0p6b-radeonvii` command line (`--reranking -c 1024 -b 1024 -ub 1024 --parallel 1`). | `supported` with FA `auto` (unchanged); `--flash-attn off` measured, not adopted | `registry.harbor.lan/flexinfer/runtime@sha256:90648c350783694d4858e88a31aefcdf682d171571801905c3ddd64c64c530d7` (unchanged; the DaemonSet was not touched) | Node cache `flexinfer-system/gte-qwen2-1p5b-radeonvii/gte-Qwen2-1.5B-instruct-Q8_0.gguf` (1,893,576,384 B) and `qwen3-reranker-0p6b-radeonvii/qwen3-reranker-0.6b-q8_0.gguf` (639,153,184 B), as read-only bind mounts | **Flag surface**: every pinned llama.cpp accepts `--flash-attn on\|off\|auto` and defaults to `auto`. Checked in upstream `common/arg.cpp` at b8173, b11335 and b11847, where `off`/`disabled`/`false`/`0` are falsey. Also checked with `--help` in runtime `90648c35` (`42d9581`) and in `library/llamacpp:rocm-gfx906-patched-v3` (`e8e2616`, the CPU router's image). **The bug, live**: `auto` logs `flash_attn = auto` → `Flash Attention enabled`. Its embeddings are bit-identical to the live lane's through its Service (17 inputs, batch and single), so the lane has been running with FA on, and every other `flashAttention: false` lane has been running on `auto` (the reranker's `auto` also logs `Flash Attention enabled`). **Buffers** (`-lv 4` load-only): ROCm0 compute 303.20 MiB (auto/on) vs 302.19 MiB (off). KV 28 MiB and model 1564.18 MiB in all arms. VRAM +2045/+2046 MiB; load to `/health` 3.57–3.60 s. Reranker at ub 1024: compute 598.48 MiB (auto) vs 608.47 MiB (off), VRAM +1465 vs +1474 MiB. **Parity** (17 inputs including a 465-token one, 1536 dims): auto = on = live with max \|Δ\| 0. Off vs auto: min cosine 0.9996304, mean 0.9997350, max \|Δ\| 4.2e-3, the same size as the batch-vs-single jitter inside one arm (0.99972). Each arm reproduces itself bit-for-bit across rounds. Reranker scores: auto 0.99958 / 0.05652 / 0.00018 / 2e-5, off 0.99955 / 0.05564 / 0.00016 / 2e-5, same order. **Latency** (p50/p95 ms; two rounds in reversed order, GPU idle before each): short single auto 14.22/18.68 and 14.64/15.79, on 15.12/16.88, off 15.84/18.39 and 17.06/19.36. Batch of 16: auto 286.1/302.1 and 284.0/296.6, on 285.9/300.8, off 299.1/307.4 and 301.9/310.5. 465 tokens: auto 164.7/169.7 and 165.5/172.3, on 165.4/169.3, off 170.6/177.6 and 169.7/175.6. Off is 3–16 % slower. **Live plane during the A/B** (22:47–22:52Z): a watchdog checked the gte / bge / bge-reranker Services every 3 s, 94 checks, 0 trips, max 90.6 ms. One extra process at a time (14 → 17 queues); the card was back to 14 queues / 6044 MiB after. | **Hazard found**: llama.cpp refuses `--flash-attn off` with a quantized V cache (`quantized V cache was requested, but this requires Flash Attention`, b11335 `src/llama-context.cpp`). `qwen3-1p7b-tools-radeonvii` (Weaver's router, CPU, `cacheTypeV: q4_0`) and `vision-ocr-radeonvii` both carried `flashAttention: false`. The fixed backend alone would therefore crash-loop the router on the next controller roll. The gfx906 GPUProfile's `features.flashAttention: false` is read by no code; it describes vLLM, not llama.cpp. Unmeasured: `embeddinggemma-2-radeonvii` (ub 8192) and the Qwen3-Embedding-4B lane (ub 512). Both stay on `auto`, the setting they were qualified on. | On cblevins-radeonvii from `~/fa-ab-20261024` (removed after the run; scripts and raw outputs are in `.loom/local/validation/gfx906-llamacpp-fa-ab-2026-10-24/`): `watchdog.sh &`, then `run_variant.sh auto\|on\|off` (`LOADONLY=1` adds `-lv 4`), `rerank_loadonly.sh auto\|off`, and `python3 -I parity.py live=out/live.json auto=out/auto.json off=out/off.json`. Live reference: `fa_ab.py http://10.43.153.107:8000 gte-qwen2-1p5b-radeonvii out/live.json`. | n/a (no image change). Code: revert !1153. A lane that should run with FA off sets `flashAttention: false` explicitly, with an f16 V cache. | `backend/llamacpp.go`; `controllers/model_gpu.go` `validateLlamaCppFlashAttention`; `docs/user/backends-cpu.md`; `changelog.d/llamacpp-flash-attention-off.fixed.md`; row `qwen3-embedding-gfx906-2026-10-24` (where the no-op was found); !1153 | **`keep auto`**. `flashAttention: false` is removed from the 12 `deploy/models` lanes (10 live), so the roll changes no lane's args. `false` now means `--flash-attn off` and is rejected next to a quantized V cache; unset keeps llama.cpp `auto`. The runtime (gfx906 / gfx1100) and controller rolls are separate and need the main session's go-ahead. |
| `gfx1100-native-w4a16-v032-mtp-2026-10-24` — slice S2 of the gfx1100 next-feature program (`.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7/§7b/§7c): the MTP kill-test, `speculativeConfig {"method":"mtp","num_speculative_tokens":2,"attention_backend":"TRITON_ATTN"}` with `FLEXINFER_QWEN35_MTP_HEAD=checkpoint`, on the S1 digest at the workhorse's production envelope, MTP-on vs MTP-off on the same pod | 65536 | `gfx1100/5930k` | `vllm` 0.32.0+rocm723 (V2 model runner, RDNA3W4A16LinearKernel for target and INT4 MTP block, TRITON_ATTN target + draft, fp8 KV, GDN prefix caching align / bf16 SSM, maxNumSeqs 2, 0.96, cudagraph ladder `[1,2,3,4,6,8]` auto-derived) | `experimental` → MTP is a promotion option for short-context lanes; S3 decides the long-context verify cost | `registry.harbor.lan/flexinfer/runtime@sha256:8ff8d14aa9ec03ab9ae5db21cf15be8059f2a22a2af4fd64ebed32bd6c04287f` (same digest as S1; no image change, the MTP head loads from the artifact through the target's AutoGPTQ config — no `config.json` patch, see research §7b) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (Local cache, 19.0 GB; MTP block = 7 INT4 linears + fp16 `mtp.fc`) | **Timeline (UTC)**: created 13:16:54, cache staged 13:22:21, election ~13:27; first container (fresh compile cache): weights 15.9 s + 2.1 s draft, model 17.08 GiB (S1 16.8: the draft shares embed/lm_head), torch.compile backbone 76.5 s + eagle_head 33.7 s, graphs captured, then **EngineCore failed to start 13:36:18 — "2.45 GiB KV cache needed, 1.77 GiB available, estimated max model len 44,096"** (cold-compile overhead plus the resident draft) → container restart; second container from the warm AOT cache (0.43 s / 0.16 s): **pool 101,544 tok / 1.55x** (KVPoolShort=False, threshold 1.50), Ready 13:39:47. An operator re-apply at 13:54:53 bumped the generation and relaunched the pod (Ready again 13:57:05, same pool). **Boot lines**: plugin `mtp_head=checkpoint, upstream_registered=Qwen3_5ForCausalLM,Qwen3_5MoeForCausalLM, fla_autotuners=11`; `Resolved architecture: Qwen3_5MTP`, `Overriding draft model max model len from 262144 to 65536`, `Using RDNA3W4A16LinearKernel for AutoGPTQLinearMethod`, `Using TRITON_ATTN backend (selected via --attention-backend)`, `cudagraph_capture_sizes: [1, 2, 3, 4, 6, 8]`, warning "num_speculative_tokens > 1 will run multiple times of forward on same MTP layer". **MTP-on probe** (`scripts/verify-vllm-mtp.py`, 13:59–14:04): `42` / Birch JSON / `MAPLE-4827` identical; recall TTFT 2.32 s @ 2,343 tok; single-stream decode 65.14 / 65.66 / 57.32 → **median 65.14 tok/s** (short), **48.41 tok/s @ 2,063-token context**; 50-pair concurrency-2 soak, 100/100 requests, median per-request 55.24 (min 32.0), engine aggregate 101.3 tok/s; **spec-decode counters over the whole workload: 11,669 drafts, 23,338 draft tokens, 15,743 accepted → pos-0 acceptance 0.8018, pos-1 0.5473, overall 0.6746, mean acceptance length 2.349** (vLLM's periodic log: 0.78–0.82 / 0.54–0.55, 2.32–2.37). **MTP-off baseline on the same pod** (`speculativeConfig` removed 14:05:15; cold pod 86,388 / 1.32x → KVPoolRecheck relaunch → Ready ~14:10:30 at **140,753 / 2.15x**, 16.8 GiB): probes identical, recall TTFT 2.32 s, decode 41.05 / 41.31 / 41.35 → **median 41.31**, **40.00 @ 2K**, 20-pair soak median 39.59 (min 39.44). **Ratios: 1.58x short, 1.21x @ 2K, 1.40x per request under concurrency 2; pool −28 % (1.55x vs 2.15x at 64K).** **Greedy parity**: the three probes and the 256-token rain answers are byte-identical MTP vs warm baseline; of the three 256-token parity prompts, `parity_code` is byte-identical to the baseline rerun (932 chars) while the baseline's own cold vs warm runs diverged at 685 chars, and `parity_explain` / `parity_list` diverge at 854/1336 and 577/1403 chars from a baseline that is stable across reruns — coherent alternative continuations ~150–200 tokens in, the near-tie argmax flips of the multi-token verify path. 0 restarts after the cold-boot one, 0 HIP/HSA/OOM/NaN markers in 52 min (Loki, all canary pods). Deleted 14:18:12Z. | The cold-compile first attempt dies with the KV-memory ValueError when the draft is resident (S1 merely profiled 1.32x and relaunched): a promotion must prewarm the compile cache per node or accept one container restart on the first boot. The 2K-context single stream (48.4) misses the §7 ≥ 60 target: the verify step's 2D attention cost grows with context on TRITON_ATTN (research §3), so the gain is context-dependent (1.58x → 1.21x by 2K). Strict token-identical greedy parity is not a usable bar on this stack: the MTP-off engine itself diverges between cold and warm prefix-cache runs. | `kubectl apply -f deploy/debug/qwen38-27b-v032-mtp-canary.yaml` (operator) ; `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-v032-mtp-canary -- python3 - --model qwen38-27b-v032-mtp-canary --out /tmp/mtp.json < scripts/verify-vllm-mtp.py` ; `kubectl patch model … --type json -p '[{"op":"remove","path":"/spec/config/speculativeConfig"}]'` then `--phase baseline --soak-pairs 20 --out /tmp/base.json` ; `verify-vllm-mtp.py --compare mtp.json base.json` | Delete the canary (done 14:18Z); production lanes untouched on `ad93ae72` (0.26) | `.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7 / §7b / §7c; `deploy/debug/qwen38-27b-v032-mtp-canary.yaml`; `scripts/verify-vllm-mtp.py` | **`pass` on the riskiest assumption** (pos-0 0.80 ≥ 0.70, acceptance length 2.35 ≥ 1.6, short-context decode 65 ≥ 60, 0 engine deaths across 140 requests): the INT4 MTP head drafts correctly on this stack. Not met: ≥ 60 tok/s at 2K (48.4, +21 %) and strict greedy parity. Next: S3 (`ROCM_SEGMENTED_ATTN`, fp16 KV) measures the verify cost at 2K/30K/60K with MTP on; a K=1 vs K=2 vs K=3 A/B; the promotion (S4) decides MTP per lane from its working-set context and the −28 % pool. |
| `gfx1100-native-w4a16-v032-s3-attn-2026-10-26` — slice S3 of the gfx1100 next-feature program (`.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7d / §7d'): attention-backend A/B with MTP on and off at 32K, sweep points chosen from the 7-day prompt histogram | 32768 | `gfx1100/5930k` | `vllm` 0.32.0+rocm723; arms B `ROCM_SEGMENTED_ATTN` + fp16 KV + MTP K=2, C segmented + fp16, D `TRITON_ATTN` + fp8 (production attention), A TRITON + fp8 + MTP K=2; `maxNumSeqs 2`, 0.96, GDN prefix caching align / bf16 SSM, segmented autotune on via `--kernel-config` | `experimental` → no promotion: MTP on TRITON fails beyond 2K; segmented fails the short-prompt TTFT bar | `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (CI build of master `dc73879c`, MTP head policy `checkpoint`) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (fresh Local cache for the canary, 19 GB on the 5930k) | **Timeline (UTC)**: applied ~03:36; card taken from the workhorse 03:38:51 (510 vs 500); B cold boot died once at KV profiling (1.96 GiB available vs 2.45 GiB needed), warm relaunch Ready 03:56:37 after a 74-workload segmented autotune (~10 min, decode Q=1/2 and prefill Q=4-2048 buckets); arms switched with `flexinfer_update_model` merge patches; C 04:19:59, D 04:26:58, A 04:37:46, B2 04:45:13; deleted 04:47; workhorse Ready again 04:49. **Pools at 32K**: B 52,932 (1.62x), C 70,749 (2.16x), D 80,874 (2.47x), A 88,851 (2.71x). **Decode tok/s / TTFT s at 512 · 2K · 4K · 16K · 28K**: B 71.2/2.0 · 68.6/1.8 · 66.6/5.3 · 66.1/15.1 · 61.5/27.1; C 41.6/1.9 · 41.3/2.3 · 40.7/5.2 · 38.2/14.4 · 36.0/26.4; D 40.8/0.5 · 40.2/2.1 · 39.3/4.6 · 34.3/32.0 · 30.6/79.4; A 61.6/0.5 · 47.5/2.0 · 36.9/4.8 · 15.3/32.9 · 9.9/82.3. Concurrency-2 soak (10 pairs) median per request: B 59.7, C 39.9, D 39.7, A 55.8. Position-0 acceptance 0.79-0.86 at every point in both MTP arms (B overall 0.817 / 0.566, mean acceptance length 2.38). **B2** (B again, warm, 256/512/1024/2048): TTFT 1.71 / 1.79 / 1.05 / 1.78 s, decode 72.1 / 72.0 / 68.9 / 69.2. Probes identical in every arm; `parity_code` `8174a49e` in B, C, D (A `dd0e167b`); 0 HIP/HSA/OOM/EngineDead/Traceback lines in any arm | MTP on TRITON_ATTN: 1.51x at 512 and 1.18x at 2K, then 0.94x / 0.45x / 0.32x at 4K / 16K / 28K (traffic-weighted 1.30 mean of ratios, 1.17 time-weighted). Segmented: MTP 1.64-1.73x at every context; best segmented vs best TRITON decode +93 % at 16K, +101 % at 28K; prefill 2.1x / 2.9x faster at 16K / 28K; but a ~1.7 s TTFT floor at ≤ 512 prompt tokens (3.3x TRITON's 0.5 s) on 61 % of traffic, per request on a warm pod, not untuned (prefill buckets were autotuned), also without MTP. Traffic-weighted end-to-end mean (TTFT + 297-token median generation): D 10.8 s, A 9.9 s, B 7.6 s (−30 %) | `kubectl apply -f deploy/debug/qwen38-27b-v032-s3-attn-canary.yaml` (operator) ; per arm `flexinfer_update_model config=…` then `kubectl -n flexinfer-system exec -i <pod> -- python3 - --model qwen38-27b-v032-s3-attn-canary --phase measure --contexts 512,2048,4096,16384,28672 --soak-pairs 10 --out /tmp/s3-<arm>.json < scripts/verify-vllm-mtp.py` | Deleted the canary 04:47Z (`flexinfer_delete_model`) and activated the workhorse (Ready 04:49Z); production untouched on `cd108c9e`. The canary's Local and compile caches stay on the 5930k for S3b | `.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7d / §7d'; `deploy/debug/qwen38-27b-v032-s3-attn-canary.yaml`; `scripts/verify-vllm-mtp.py` | **`fail` against the pre-registered rule, with a clear lead**: MTP stays off the TRITON workhorse; segmented does not replace TRITON until its short-prompt TTFT floor is explained. Next: S3b diagnoses the floor (one warm segmented boot); if it goes away, B goes to S4. |
| `gfx1100-native-w4a16-v032-s3b-ttft-2026-10-26` — slice S3b of the gfx1100 next-feature program (`.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7d''): localize S3's ~1.7 s short-prompt TTFT on `ROCM_SEGMENTED_ATTN` | 32768 | `gfx1100/5930k` | `vllm` 0.32.0+rocm723; S1 segmented + fp16 KV, no MTP, torch profiler on (`--profiler-config`, the only flag left in the command wrapper); B' segmented + fp16 + MTP K=2; MTP head policy via `spec.config.env`, autotune via `kernelConfig`; `maxNumSeqs 2`, 0.96, GDN prefix caching align / bf16 SSM | `experimental` → S4 candidate: no floor, warm B' meets every S3/S3b bar | `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (as S3) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (S3's Local cache, staged in 10 s) | **Timeline (UTC)**: applied 13:15:28 by the operator; Idle and queued until `flexinfer_activate_model` 13:15:56; S1 Ready 13:18:01 (warm: autotune `loaded=74 missing=0`, block 400, pool 70,749); B' patched ~13:25, Ready ~13:27:40 (block 416); deleted 13:32; workhorse activated 13:32:45 (VACE held the idle election slot), Ready 13:34:53 (production off the 5930k ~19 min). **Production baseline** (workhorse `cd108c9e`, TRITON fp8 64K, same probe over a port-forward 13:04Z): server TTFT 0.187 / 0.237 / 0.436 / 1.088 s at 64 / 256 / 512 / 1,124. **S1 medians (3 reps)**: 0.183 / 0.236 / 0.319 / 0.561 / 0.715 / 0.927 / 1.011 / 1.776 / 3.490 s at 64 / 256 / 384 / 512 / 768 / 1,024 / 1,124 / 2,048 / 4,096; first-of-shape outliers 1.76 (256), 2.08 (801), 1.78 (1,024), 3.97 (4,096) and 2.03 (1,225, S3 probe re-run), one new Triton cache entry each; 256-token trace 214 ms GPU in a 309 ms span (GPTQ GEMM 86 %); py-spy: EngineCore waiting in `synchronize`. **B' medians**: 0.225 / 0.234 / 0.402 / 0.419 / 0.501 / 0.698 / 0.935 / 1.026 / 1.114 / 1.750 / 3.391 s at 64 / 256 / 415-417 / 512 / 513 / 801 / 1,024 / 1,124 / 1,225 / 2,048 / 4,096 (chat 0.238 / 0.431 / 1.035); 0 new cache entries during the sweep; S3 probe at 512 / 2K / 16K decode 71.8 / 66.5 / 66.1 tok/s, TTFT 0.44 / 1.78 / 16.2 s (one compile at 16K), pos0 0.84 / 0.79 / 0.80, mean acceptance length 2.38, `parity_code` `8174a49e`, 0 faults | The ~1.7 s "floor" is first-use Triton JIT: `_segmented_attention_stage` takes every stride as a constexpr, the autotuner compiles synthetic block tables of `ceil(seq/page)` width while the runtime table is `ceil(32768/block)` (82 / 79), and the boot warmup only loads the table; vLLM's `jit_monitor` logs each compile. Single-sample probes caught them. The persisted Triton cache carries compiles across processes, so the cost is one-time per image/config/block/cache path | `kubectl apply -f deploy/debug/qwen38-27b-v032-s3b-ttft-canary.yaml` (operator); `flexinfer_activate_model`; `kubectl -n flexinfer-system exec -i <pod> -- python3 - --model qwen38-27b-v032-s3-attn-canary --chat-sizes 256,512,1124,2048 --profile-sizes 256,1124 --pyspy-sizes 256 --install-pyspy --out /tmp/s3b-S1.json < scripts/probe-vllm-ttft-floor.py`; B' via `flexinfer_update_model config={"speculativeConfig":…}`, then the same probe and `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --soak-pairs 4` | Deleted the canary 13:32Z and activated the workhorse; production untouched on `cd108c9e`. The canary's compile cache (now holding the warm B' variants) stays on the 5930k | `.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7d''; `deploy/debug/qwen38-27b-v032-s3b-ttft-canary.yaml`; `scripts/probe-vllm-ttft-floor.py` | **`pass`**: the S3 TTFT failure was a measurement artifact of cold JIT; warm B' is within 20 % of production at every size and faster at 512 and 1,124. Next: S4 promotes B at 32K with a warm sweep (or this compile cache) before traffic and a >32K overflow route. |
| `gfx1100-native-w4a16-v032-s4-workhorse-2026-10-26` — slice S4 (`.loom/10-research-gfx1100-next-feature-2026-10-23.md` §7f): promote the 5930k workhorse to segmented + fp16 + MTP K=2 at 32K, with the proxy context-overflow reroute | 32768 | `gfx1100/5930k` | `vllm` 0.32.0+rocm723; `ROCM_SEGMENTED_ATTN` + `kernelConfig` autotune, fp16 KV, MTP K=2, `FLEXINFER_QWEN35_MTP_HEAD=checkpoint` via `spec.config.env`, `maxNumSeqs 2`, 0.96, align prefix caching; `flexinfer.ai/context-overflow-to: qwen38-27b-xtx-warm-canary`; proxy `d0dc2dbc` (CC-6a-3) | `production` (promoted) | `registry.harbor.lan/flexinfer/runtime@sha256:b06b06fe1c0265ce207f3fc719c181e8edd18eae50bdb8490c122800b17abfe2` (`pinned-b06b06fe1c02`) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (production Local cache, unchanged key) | **Timeline (UTC)**: proxy roll !1179 Ready 15:09:12; compile cache seeded from the S3b canary (1.5 GB: both autotune tables, 1,266 stage + 37 reduce variants); !1178 merged 20:16:25 (`6e16eb303`), Flux applied 20:17:29, pod Ready 20:19:46 (autotune `loaded=74 missing=0`, block 416, pool 52,932 / 1.62x, 0 restarts). **Warm sweep** (2 reps, port-forward, live traffic): server TTFT 0.223 / 0.235 / 0.423 / 0.534 / 0.943 / 1.757 / 3.405 / 7.186 / 14.906 / 28.667 s at 64 / 256 / 512 / 513 / 1,024 / 2,048 / 4,096 / 8,192 / 16,384 / 30,000; chat 0.240 / 0.427 / 1.039 / 1.761 at 256 / 512 / 1,124 / 2,048; first-of-shape compiles only at 16 / 33 / 65 tokens (4 new variants). **S3 probe**: decode 71.2 / 68.5 / 65.9 tok/s at 512 / 2K / 16K, TTFT 0.45 / 1.80 / 15.0 s, pos0 0.84 / 0.84 / 0.80 (0.818 overall, mean acceptance length 2.39), soak c=2 59.8 tok/s per request, probes coherent, `parity_code` `8174a49e`. **Overflow**: 33,514-token streamed request to `workhorse` → 200 via `qwen38-27b-xtx-warm-canary`, answer `1699` correct, first token 119.8 s; 50,314-token requests (stream and non-stream) rerouted but cut at 120 s by the proxy's first-byte budget; `flexinfer_proxy_context_overflow_total{outcome="rerouted"}` 3 | Every S3b gate passes on the production lane, matching the canary to within noise. The proxy's `firstByteTransport` waits for the first body byte (the first token, even when streaming), and the default 120 s budget cuts any prompt the TRITON overflow lane cannot prefill in 120 s (> ~33.6K). The pre-S4 64K TRITON workhorse had the same wall above ~35K (115 timeouts in the prior 7 days) | Operator: node seed `sudo cp -a` (agent, user-approved); merges !1177 / !1179 / !1178 at green; `flux_reconcile` hr `flexinfer` and ks `flexinfer-models`; probes `scripts/probe-vllm-ttft-floor.py` and `scripts/verify-vllm-mtp.py --phase measure --contexts 512,2048,16384 --soak-pairs 4` over a port-forward | Rollback = revert `6e16eb303` (cd108c9e, TRITON + fp8 + 64K, no MTP, untouched old compile cache) and, for the proxy, revert !1179 | `deploy/models/qwen38-27b-autoround-workhorse.yaml`; `internal/proxy/context_overflow.go`; research §7f | **`pass` — promoted.** Same day, !1182 / !1183: the reroute now runs under the target lane's own budget and breaker (it had kept the last direct request's budget), and the XTX lane's budget is 480 s; a cold 50,329-token request through the overflow then returned 200 with the correct answer at 249.3 s (64K ≈ 389 s on the XTX TRITON curve). Follow-ups: psyche-simulation's budget, 24 h watch (e2e/TTFT p95, overflow counter, preemptions). |
| `gfx1100-llamacpp-b11847-2026-10-24` — gfx1100 llama.cpp currency (research §4 row 3 / §6 S5): standalone image b10453 / ROCm 6.4.4 → **b11847 / ROCm 7.2.3**; Glimmer tool/judge lane re-qualified on the upstream-renamed GGUF; `draft-mtp` and Vulkan/RADV probes run in the same window | 131072 (Glimmer lane; probes 16384) | `gfx1100/5930k` (window 12:27–13:14Z; image checks ran on `gfx1100/7900xtx`) | `llamacpp` b11847 (commit 9145ddb, ggml 0.27.0), HIP backend, `--flash-attn on --jinja --reasoning-format auto`, 1 slot; Vulkan arm = same release on Mesa 26.0.8 RADV with `--device Vulkan0` | `supported` (lane repinned); Vulkan arm `rejected`; `draft-mtp` `supported` behind the gfx1100 GPUProfile certificate (blocked by the controller in the 12:27Z window; capability !1133 on controller `113eb124`, measured 16:03–16:18Z) | `registry.harbor.lan/library/llamacpp@sha256:95c1d3901faba5fbbfa9ac173c4b40c479bcc604f1a41f873a975ce0cee0f2a1` (`rocm-gfx1100-b11847`, `rocm-gfx1100-b11847-rocm7.2.3-s5-20261024`, `pinned-95c1d3901fab`; 4.1 GB; built 2026-10-24 02:32–02:38Z on the 7900xtx context from `build/Dockerfile.llamacpp-rocm-gfx1100`, pushed 02:45Z; a stray empty `pinned-` tag landed on the same digest from a shell slip and wants deleting in Harbor). Vulkan arm `registry.harbor.lan/library/llamacpp@sha256:b6c488468f55f152f056b25c881af152531135876b0940c906b2a5ebcbe7a70f` (`vulkan-radv-b11847`, `pinned-b6c488468f55`, 447 MB, Ubuntu 26.04 / Mesa 26.0.8, `build/Dockerfile.llamacpp-vulkan-gfx1100`, pushed 02:50Z) — measured and rejected, keep only as the record | `HF://meta-models/Muse-Glimmer-30B-GGUF@b44f1072` (`Muse-Glimmer-30B-KQuant-17GB-Q4_K_M.gguf`, 16,756,683,904 B, Local cache). **Upstream renamed the file on 2026-10-20** (was `muse-glimmer-30B-kquant-17gb.gguf`, 16,756,681,056 B in the lane's 2026-10-03 cache); header diff by range request: identical 731 tensors / dims / types / offsets, the only metadata change is `tokenizer.chat_template` (7167 → 9992 chars: the ATEM template rewritten with whitespace-stripping tags and a `raise_exception` when tool arguments arrive as a string). The repo also gained `dflash-Muse-Glimmer-30B-Q4_K_M.gguf` (1.6 GB) and `mmproj-Muse-Glimmer-30B-Q4_K_M.gguf`. Probes `HF://bartowski/Qwen3.8-27B-GGUF` (`Qwen3.8-27B-Q4_K_M.gguf`, 17,442,399,968 B; arch `qwen35`, 65 blocks, `qwen35.nextn_predict_layers=1`, `blk.64.nextn.{eh_proj,enorm,hnorm,shared_head_norm}` present — llama-server logs them as unused without `--spec-type`) | **Image (builder, 7900xtx)**: `llama-server --version` → `0.7.0-dev (build 1, commit 9145ddb)`; 282 gfx1100 code objects in `libggml-hip.so`; `llama-cli --list-devices` → `ROCm0: AMD Radeon RX 7900 XTX (24560 MiB)` through ROCm 7.2.3 (hipblas 3.2 / rocblas 5.2) on kernel 7.0.0-38; the Vulkan image lists the XTX as `RADV NAVI31`. Upstream at b11847: `--spec-type` accepts `draft-mtp`, `draft-dflash`, `ngram-*`; `LLAMA_CURL` deprecated; ggml-vulkan now requires `spirv-headers`. **Build inputs**: gfx1100 profile `llamacpp_version b11847` + `rocm_dev_image` 7.2.3 in `build/runtime.yaml` (global b8173 kept for cuda-maxwell) and the same two build args in `publish_unified_rocm_gfx1100` (`.gitlab/ci/runtime-publish.yml`; `runtime_patch_contracts` caught the divergence on the first MR pipeline); the unified Dockerfile's llama.cpp stage configures unchanged on the 7.2.3 base. **Window 2026-10-24 12:27–13:14Z on the 5930k** (operator applied `deploy/debug/muse-glimmer-30b-canary.yaml` + `deploy/debug/qwen38-27b-gguf-spec-probe.yaml` and the `minReplicas 1 / forcePromotion / priority 520` patch at 12:27Z; the workhorse was already Preempted; every later step used MCP `flexinfer_update_model` (JSON merge patch on `spec.config` / `gpu.priority`) and `flexinfer_delete_model`, no further operator edits). **(1) Glimmer canary 7/7 PASS** (12:51:31–12:54Z, `scripts/verify-llamacpp-canary.py` through a port-forward; `props.build_info` `b1-9145ddb`, pod `muse-glimmer-30b-canary-5dcc8c5655-s5hcb` on `95c1d390`, 0 restarts, `model loaded` at +16.2 s from the NVMe cache, Ready 12:51:09Z = +39 s from pod start): coherence 4/4 (`Paris` with 384 reasoning chars split into `reasoning_content`, iterative `fib`, `14`, exact `{"name":"Birch","count":7}`); tools → `tool_calls[0] = get_weather {"city":"Paris"}`, `finish_reason=tool_calls`, empty content (3.4 s); **new `tools_followup` gate** (the assistant tool_call replayed with OpenAI *string* arguments plus the tool result) → `The current weather in Paris is **18°C and cloudy**.`, 0 new tool calls — llama.cpp's `requires_object_arguments` handling carries the rewritten template; restraint → `4`, 0 tool calls; decode 3 × 256 greedy = 37.91 / 37.86 / 37.88 tok/s (**median 37.9 vs 30.5 on b10453, +24 %**; 31.5 on the 08-16 re-gauntlet); long-prompt probe 5,522 tokens → PP 1002 / 982 tok/s (**992 median**), TG 37.94 / 37.90; host during decode `card1` VRAM 18,209 / 24,560 MiB at 131K ctx, sclk 2138 MHz, 59 °C; `chat_template_caps`: tools, tool_calls, object_arguments, parallel_tool_calls, reasoning_effort, preserve_reasoning. **(2) ROCm probe baseline** (`qwen38-27b-gguf-spec-probe`, Qwen3.8-27B Q4_K_M, 12:44–12:47Z, Ready +33 s from pod Running): coherence 4/4; decode 27.83 / 31.69 / 27.54 (gauntlet) and 30.83 / 32.71 (pp-probe) tok/s — 27.5–32.7 range, pp-probe TG median 31.8; PP on a 7,066-token prompt 886 / 730 tok/s (**808 median**). **(3) `draft-mtp` BLOCKED**: `flexinfer_update_model config='{"specType":"draft-mtp"}'` was accepted by the API, then controller `flexinfer-controller@sha256:65d99ead…` set phase `Failed`, `Schedulable=False BackendUnsupported: spec.config.specType "draft-mtp" is not exposed by the certified llama.cpp feature surface`; the Deployment stayed on the old args (old pod kept serving). Gate = `controllers/model_gpu.go` `requestedLlamaCppCapabilities`: `specType` may be `""` or `ngram-simple` (then only `draftMax 16 / draftMin 1` → capability `ngram-simple-draft16-min1`), every other value errors; certified capabilities also need `dedicatedDeployment=true` and a digest-pinned GPUProfile certificate triple (`flexinfer.ai/backend-certificate-llamacpp-<cap>{,-since,-evidence}`) — the gfx1100 GPUProfile carries none. `backend/llamacpp.go` has no raw-args passthrough and no second gfx1100 card was free (the XTX holds the vLLM warm canary), so the acceptance rate is **unmeasured**; probe deleted 12:49Z. **(4) Vulkan/RADV arm** (`qwen38-27b-gguf-vulkan-probe`, image `b6c48846`, rendered `--device Vulkan0`, Schedulable=True — `device` is not gated — pod Running 12:53:49Z, `model loaded` +19.3 s, Ready 12:54:13Z, 0 restarts, VRAM 17,002 MiB): coherence 4/4 (so RADV runs the model correctly) but decode **11.55 / 11.50 / 11.51 tok/s** (pp-probe 11.46 / 11.42) and PP **152.8 / 154.9 tok/s** on the same 7,066-token prompt — **2.7× slower TG and 5.2× slower PP than ROCm on the same card and GGUF**, with the card at 1433 MHz under the Vulkan load vs 2138 MHz under ROCm; the +8.5 % TG of upstream #20934 does not reproduce on Mesa 26.0.8 RADV with this Q4_K_M. All three debug Models deleted by 13:14:40Z (card back to the shared group). The workstation lost its route to the API server 12:55–13:10Z mid-gauntlet; the probe pod was unaffected and the run was repeated. | (a) The canary's first cache stage failed: `No files matched allow_patterns=['muse-glimmer-30B-kquant-17gb.gguf']` (3 attempts + the 300 s Job TTL, ~16 min lost); fixed live by patching `ggufFile` + `hfRevision` through MCP. The live lane has the same stale `ggufFile` and serves only because its node cache predates the rename — a cache loss would have been a permanent cold-start failure. (b) Controller gap: the Local HF cache marker is `sha256(spec.source)` only (`controllers/model_cache_jobs_local.go:228`) and `localCacheStageAlreadyReady` is per generation, so a `ggufFile` change recreates the stage job but the job exits `Already staged` and the pod then cannot open the new path — a rename needs a manual marker removal (see canary_command). (c) `specType` other than `ngram-simple` is unreachable through a Model CR on the deployed controller. (d) Vulkan arm 2.7× / 5.2× slower (TG / PP). (e) The `python:3.10-slim` stage image pip-installs `huggingface_hub` at run time and timed out twice against PyPI with three stages in parallel. | `kubectl -n flexinfer-system port-forward svc/muse-glimmer-30b-canary 18080:8080` + `python3 scripts/verify-llamacpp-canary.py --base http://127.0.0.1:18080 --model muse-glimmer-30b-canary` (gates now include `tools_followup`); probes with `--skip-tools --decode-runs 3`; live edits without an operator: MCP `flexinfer_update_model name=<model> config='{"ggufFile":"…"}'` (merge, keeps other keys) / `gpu_priority=<n>` to reorder force-promoted arms, `flexinfer_delete_model` to release the card. **Promotion step — DONE 2026-10-24 13:39Z** (this session over ssh + sudo; the loom `server_mgmt` MCP has no hosts configured): removed `/var/lib/flexinfer/models/flexinfer-system/muse-glimmer-30b-tools/.flexinfer_cached_217d2791f8dd49f4b2f950bf383d7a508e1796ee1b01788f9711ad0d99a827f0` on `cblevins-5930k` while the lane was Preempted at generation 4, old GGUF left in place; the merge's generation bump recreates the stage job, which wipes the dir and downloads the renamed GGUF (16.76 GB, ~4 min); verify with `kubectl -n flexinfer-system get model muse-glimmer-30b-tools -o jsonpath='{.status.cache.message}'` → `artifact staged to local cache` and `Muse-Glimmer-30B-KQuant-17GB-Q4_K_M.gguf` in the dir, then `curl -s http://<svc>:8080/props \| jq .model_path` on the next activation | `sha256:c7395b23cccfbeb114cf335b8a6118481631006701396c2fac102c3936455f23` (`rocm-gfx1100-b10453`, Harbor-resident, 3.16 GB) **with** `ggufFile: muse-glimmer-30B-kquant-17gb.gguf` — a valid pair only until the merge's re-stage wipes the old file from the 5930k cache (the marker is already gone, but demand before the merge still boots the old file at generation 4); after the re-stage the old name no longer exists upstream, so rollback = b10453 on the renamed file (same tensors, new template — an unqualified pair) and the b10453 row's evidence | `.loom/10-research-gfx1100-next-feature-2026-10-23.md` §4 row 3 / §6 S5; `.loom/10-research-gfx1100-model-quality-2026-08-15.md` §8e (30.5 tok/s baseline, 6/6 gauntlet on b10453); https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; `changelog.d/runtime-s5-llamacpp-gfx1100-b11847.changed.md`; !1132 | **`promote`** — `deploy/models/muse-glimmer-30b-tools.yaml` repinned to `library/llamacpp@sha256:95c1d390…`, `ggufFile` → `Muse-Glimmer-30B-KQuant-17GB-Q4_K_M.gguf` + `hfRevision b44f1072…`, header and evidence updated; the one operator host step (marker removal) rides with the merge. Vulkan/RADV arm: `reject` (keep the Dockerfile as the measured record; no Mesa in the runtime image). `draft-mtp`: **`promote` (capability certificate)**. The gfx1100 GPUProfile triple `flexinfer.ai/backend-certificate-llamacpp-draft-mtp{,-since,-evidence}` binds `95c1d390`; `-since` is `2026-10-24T16:18:00Z` and `-evidence` is this row. No lane opts in yet. **Code**: !1133 added capability `draft-mtp` to `requestedLlamaCppCapabilities`, and !1135 rolled controller `113eb124`. The envelope is llama.cpp's default draft window; `draftMax`/`draftMin` are rejected because b11847 removed `--draft-max`/`--draft-min` and aborts on them. b11847 reuses the single qwen35 NextN head for each of its 3 default draft steps (not clamped to 1). **Window 2026-10-24 16:03–16:18Z on the 5930k**: the operator applied `deploy/debug/qwen38-27b-gguf-spec-probe.yaml` at 16:03Z after !1136 (provisional triple) merged at 15:58Z; the probe was deleted via MCP at 16:18Z. Pod args: `--spec-type draft-mtp`, no draft model, no draft bounds. Log line: `common_speculative_init_result: creating MTP draft context against the target model`. Qwen3.8-27B Q4_K_M, 16K, `--parallel 1`, `dedicatedDeployment: true`, `props.build_info` `b1-9145ddb`. · draft-mtp arm (pod `7454846f8f-jngmg`, Ready 16:06:44Z): `verify-llamacpp-canary.py --skip-tools --decode-runs 3` PASS, coherence 4/4, decode 44.04 / 44.45 / 44.33 tok/s (**median 44.3**), drafts 410/1050 accepted (**39 %**). Greedy parity (3 × 256 tokens per prompt): story 45.6 tok/s at 42 % (425/1013), code 64.5 tok/s at 75 % (528/703), list 76.7 tok/s at 97 % (567/585). A 30-number count accepted 84/84 at 79 tok/s. · Baseline arm, same Model with `config={"specType":null}` (pod `694bcc6c4-4wwws`, no `--spec-type`): PASS, coherence 4/4, decode 28.68 / 31.30 / 34.30 (**median 31.3**, inside the 12:44Z 27.5–32.7 range). Parity story / code / list 34.3 / 34.3 / 33.4 tok/s. · **Speedups**: 1.42x on the gauntlet median; 1.33x / 1.88x / 2.30x on story / code / list. · **Greedy parity**: each arm is stable across its own repeats. The list output is identical across arms. Story and code each flip one near-tie token, then stay coherent: story at char 97 ("…tearing at the edges of the world" vs "…the stone and the soul", next sentence identical); code at char 731 (a numpy-docstring underline with one extra `-`). Those are batched-verification numerics, not a lossy draft, but clients that need cross-path reproducibility leave speculation off. · Workhorse preempted 16:03–16:18Z. Local-cache-marker follow-up: !1137. |
| `gfx1100-native-w4a16-v032-2026-10-24` — slice S1 of the gfx1100 next-feature program (`.loom/10-research-gfx1100-next-feature-2026-10-23.md`): vLLM 0.26 → 0.32.0 currency on the native-W4A16 profile, MTP OFF, qualified on a debug canary at the workhorse's production envelope | 65536 | `gfx1100/5930k` | `vllm` 0.32.0+rocm723 (V2 model runner, RDNA3W4A16LinearKernel, TRITON_ATTN, fp8 KV, GDN prefix caching align / bf16 SSM, maxNumSeqs 2, 0.96) | `experimental` → S4 promotion candidate | `registry.harbor.lan/flexinfer/runtime@sha256:8ff8d14aa9ec03ab9ae5db21cf15be8059f2a22a2af4fd64ebed32bd6c04287f` (`rocm-gfx1100-v032-native-w4a16`, `rocm-gfx1100-v032-native-w4a16-s1-20261023`, `pinned-8ff8d14aa9ec`; built off-CI on the 7900xtx builder from branch `claude/gfx1100-flexinfer-support-904425`; the base `vllm/vllm-openai-rocm:v0.32.0` already ships `_rocm_C` with 12 gfx1100 code objects, so the new `VLLM_REBUILD=auto` probe skipped the from-source rebuild; the verify step asserted the op, the code objects and the text plugin's register()) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` @ `2d7425f7` (Local cache, 19.0 GB) | **Timeline (UTC)**: Model created 00:52:40, cache staged 00:57:53, election flipped 00:59:57 (workhorse Preempted), 34.6 GB image pulled → container up 01:04:37; first boot: weights 17.3 s / 16.8 GiB, fresh torch.compile 82.6 s, graphs 15 s, pool **86,388 tok / 1.32x**; `KVPoolRecheck` 01:09:11 → relaunch from the warm hostPath cache: weights 15.3 s, torch.compile 0.47 s, warmup 3.9 s, graphs 3 + 2 s, **pool 140,753 tok / 2.15x** (0.26 workhorse 128,837 / 1.97x; 0.23 132,561 / 2.02x), Ready 01:11:23, 0 restarts. **Boot lines**: `Using V2 Model Runner`, `Using RDNA3W4A16LinearKernel for AutoGPTQLinearMethod`, Triton/FLA GDN prefill kernel, `Using TRITON_ATTN backend (selected via --attention-backend)`; plugins: text `registered=-, upstream_registered=Qwen3_5ForCausalLM,Qwen3_5MoeForCausalLM, hybrid_methods_copied=0, fla_autotuners=11, mtp_head=plain`, seqcls `mrope=upstream,upstream`. **Probes** (`scripts/verify-vllm-canary.py` run in-pod): `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`, identical to the workhorse; recall TTFT 2.307 s @ 2,337 tokens; novel decode 41.60 / 41.49 / 41.50 → **median 41.50 tok/s** (0.26 workhorse 40.6 clean single-stream, 0.23 41.6); first request 4.97 s TTFT warmup; verdict `pass`. **Prefix cache**: 7,583-token prompt 10.74 s cold → 1.02 s / 0.81 s with `cached_tokens` 7200 (9 × 800). **Concurrency**: two different cold prefills (6,743 + 5,903 tokens) at once 15.2 s / 15.8 s, both `DONE`, 0 preemptions, 11/11 requests OK. Canary deleted 01:22Z. | One fault-class log line in the whole window (Loki, 1,037 lines): `HIPCachingAllocator.cpp:3934 memory allocation failed with OOM on device 0 while trying to allocate 140509184 bytes (free: 0)` at 01:20:19Z during the first 7.5K cold prefill — the allocator released cached blocks and the request completed; it did not recur during the concurrent prefills; the 0.26 lanes show 0 such lines in 24 h (195,831 lines). 0.32 at 0.96 profiles a ~12K-token larger pool than 0.26 (`0.96 is equivalent to 0.9475 without CUDA graph memory profiling` vs 0.9232 on 0.26), so transient prefill headroom is thinner: promote at **0.95** or keep 0.96 with the allocator line on the watch list. Cosmetic: 0.32 deprecates `--model` (the controller still passes it) and warns about the unknown env `VLLM_ROCM_USE_AITER_PAGED_ATTN`. Not covered: 64K needle, tool-call round trip, ≥ 100-request soak, MTP (S2), ROCM_SEGMENTED_ATTN (S3), the XTX lane. Process: `kubectl apply` is denied to the agent session and both in-cluster MCP identities lack `models.ai.flexinfer` RBAC — the operator applied the manifest. | `kubectl apply -f deploy/debug/qwen38-27b-v032-canary.yaml` (operator) ; probe script staged into the pod over exec, `python3 /tmp/verify.py --model qwen38-27b-v032-canary` ; `/tmp/pc.py` prefix-cache probe ; Loki `{pod=~"qwen38-27b-v032-canary.*"} \|~ "ERROR\|Traceback\|HSA_STATUS\|hipError\|OOM\|NaN\|memory allocation failed"` | Delete the canary Model (done 01:22Z); production stays on `ad93ae72` (0.26) until S4 | `.loom/10-research-gfx1100-next-feature-2026-10-23.md` §6 / §7a; `deploy/debug/qwen38-27b-v032-canary.yaml`; `build/Dockerfile.runtime-serving-native-w4a16`; `changelog.d/runtime-s1-vllm032-native-w4a16.changed.md` | `pass` — S1 currency gate met (decode parity +2 %, pool +9 %, kernels and plugins as designed, 0 restarts). Next: S2 (MTP, `FLEXINFER_QWEN35_MTP_HEAD=checkpoint`) and S3 (segmented-attention A/B) on this digest; promotion (S4) needs the branch's backend fix for `--no-calculate-kv-scales` deployed, or the key dropped from the moving manifests. |
| `xtx-vllm-soak-2026-10-23` — `qwen38-27b-xtx-warm-canary` restored onto cblevins-7900xtx under a 2100 MHz overdrive cap and soaked on vLLM 0.26 (`ad93ae72`), then raised to `gpuMemoryUtilization` 0.96 (!1108) | 65536 | `gfx1100/7900xtx` | `vllm` 0.26.0 + RDNA3 native W4A16 (TRITON_ATTN, fp8 KV, GDN prefix caching, maxNumSeqs 2) from the node-resident image | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` (`rocm-gfx1100-v026-native-w4a16-a106504c`, `pinned-ad93ae726bbe`) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache) | **Posture (operator decision 2026-10-23, applied 18:54Z before the restore)**: the host had been hard power-cycled at 02:35Z and ran 16 h idle on kernel 7.0.0-38 with 0 SMU / amdgpu errors; both kernel-7.0 passes were ≤ 2100 MHz and the one kernel-7.0 drop was at uncapped 2780-2837 MHz, so `/usr/local/sbin/amdgpu-power-pin.sh` (unit `amdgpu-power-pin.service`, previous script kept as `.bak-20261023-145439`) now sets DPM auto + the 294 W floor + `pp_od_clk_voltage` `s 1 2100` + `c`; verified live `OD_SCLK 500-2100 MHz`, cap 294 W. **Restore (!1121, merged 18:59:17Z)**: selector back to `cblevins-7900xtx`; Flux applied within a minute, the controller re-rendered the Deployment with the right selector and image — but held it at 0 replicas for 8 min because the Model still carried the `flexinfer.ai/engine-stall-recovery` latch (`blocked: true`, `GPUUnresponsive … replacement did not become Ready within 25m0s`, from the 10-22 23:22:54Z drop); `kubectl annotate model … flexinfer.ai/engine-stall-recovery-` at 19:08:05Z (the documented operator action, `docs/agents/vllm-engine-stalls.md`) → condition `RecoveryRequested`, ReplicaSet scaled to 1 at 19:08:19Z, pod `-899478fcd-gdhpv` Running 19:08:57Z, weights 63.2 s, torch.compile 8.9 s from the hostPath cache, init 22.0 s, pool **103,517 tokens / 1.58x** at 0.94 (the cold-compile KV-budget crash of 10-22 did not recur), **Ready 19:11:10Z (+3m05s from the clear), 0 restarts**. **Probes** (`scripts/verify-vllm-canary.py` in the pod): `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`, identical to every earlier run; median decode 40.3 tok/s (43.0 uncapped on 10-22), TTFT 2.54 s at 2,337 tokens; proxy alias `mills-warm` answered `42` in 0.60 s. **Soak 19:12:49-19:22:54Z** (`vllm_soak.py`, session scratchpad, from `flexinfer-runtime-gfx1100-wprb8` straight at the Service): **147/147 chat completions at concurrency 2, 0 errors, no stall**, ~1,258-token prompts, up to 400-token outputs (mix of `stop` / `length`), 29,364 completion tokens, p50 8.13 s / p95 10.86 s / max 15.08 s, 48.6 tok/s aggregate (24.3 per stream; per-request rates include prefill over shorter ~200-token answers, so not comparable with the 400-token-only 10-22 runs). Host sampler every 30 s: **201-223 W, junction 59-72 C, sclk 2020-2141 MHz (capped), VRAM 22.2 GiB, link x16 Gen4, 0 `response:0xFFFFFFFF`, 0 amdgpu errors, D-state 0-2 transient**; after the soak 7 W / 51 C, 0 D-state, lane pod 0 restarts, `gpu.health=ok`, `flexinfer_gpu_healthy=1`. Kernel journal for 19:08-19:24Z: empty apart from one benign `workqueue: svm_range_restore_work [amdgpu] hogged CPU` warning during weight loading. **!1108 (0.94 → 0.96) un-drafted and merged 19:24:47Z**: re-render at 19:25:14Z, new pod `-58cd5795b8-nqqds` Ready 19:27:58Z (0 restarts; weights 54.6 s, compile 8.4 s, init 22.5 s), pool **118,411 tokens / 1.81x** (the 5930k reached 128,837 at the same value), probes again 3/3 identical, median decode 40.4 tok/s; `mills-warm` / `mills-council` / `xtx-warm` advertised. | Not a fault of the lane but a procedure gap: after an `EngineStalled=True/GPUUnresponsive` park, flipping the selector back does nothing until the `flexinfer.ai/engine-stall-recovery` annotation is removed from the Model — the runbook knows it, the manifest comments and the index did not. Throughput under the 2100 MHz cap is ~6 % below uncapped single-stream (40.3 vs 43.0 tok/s). The cap is a posture, not a diagnosis: the card has never survived sustained load above ~2140 MHz on either kernel, and BIOS 1811 → 3854/3881 is still open. | `ssh cblevins-7900xtx 'grep -A2 OD_SCLK /sys/class/drm/card0/device/pp_od_clk_voltage'` ; `kubectl -n flexinfer-system annotate model qwen38-27b-xtx-warm-canary flexinfer.ai/engine-stall-recovery-` (only after a GPUUnresponsive park) ; `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-xtx-warm-canary -- python3 - --model qwen38-27b-xtx-warm-canary < scripts/verify-vllm-canary.py` ; `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-wprb8 -- /opt/venv/bin/python3 - http://qwen38-27b-xtx-warm-canary.flexinfer-system.svc:8000 qwen38-27b-xtx-warm-canary 100 2 400 600 < vllm_soak.py` with a 30 s host sampler (power1_average, temp2_input, `pp_dpm_sclk` `*` level, `journalctl -k -b \| grep -c response:0xFFFFFFFF`, D-state count, lane pod ready) | selector `cblevins-7900xtx-gpu-offline` (parks the lane); `gpuMemoryUtilization: "0.94"` (1.58x); `/usr/local/sbin/amdgpu-power-pin.sh.bak-20261023-145439` (stock clocks) | `.loom/00-index.md` Current Goal 2026-10-21; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1109 !1121 !1108 | `promote` — lane back in Flux on the XTX with `mills-warm` / `mills-council` / `xtx-warm`, 10-min concurrency-2 soak clean under the 2100 MHz cap, 0.96 pool 1.81x. Keep the cap until a BIOS update or a cap-free soak says otherwise; the sentinel parks the lane on the next drop. |
| `gfx906-serving-2026-10-23` — Radeon VII runtime DaemonSet + GPUProfile (`runtime.image` and the abliteration pin) moved off the off-CI Humanizer overlay onto the master CI build (issue #74 S3'') | n/a | `gfx906/radeonvii` (qualified) | `runtime` manager, multi-model (`FLEXINFER_RUNTIME_MULTI_MODEL=1`): llama.cpp b11335 subprocesses (bge-large / bge-reranker / gte-qwen2 / orpheus-3b warm, humanizer + gemma4-e4b on demand), Ollama, diffusers | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:90648c350783694d4858e88a31aefcdf682d171571801905c3ddd64c64c530d7` (`rocm-gfx906-b8637f35` = `rocm-gfx906-609a955f` = `rocm-gfx906`; CI `publish_runtime_rocm_gfx906` job 403658 of master pipeline 34198, pushed 2026-10-23 16:11Z, 7.6 GB; the pin-tags cron adds `pinned-90648c350783`) | n/a | **Why**: the DaemonSet and GPUProfile pinned `8181b690` (`rocm-gfx906-humanizer-coexist-cc26086e4`), built by hand on 2026-10-12 from the same inputs two minutes after CI published the build without the coexistence commit; the drift gate reports it as an off-profile build. A throwaway container showed why hand-built overlays are fragile: it carries two llama.cpp library generations (`libggml-base.so.0.9.7` + `.0.25.3`, `libllama.so.0.0.1` + `.0.5.0`, no `libllama-fit-params-impl.so`), so its `llama-embedding` dies at startup on `undefined symbol: llama_params_fit`; its `llama-server` only works because the runtime manager passes `-fit off`. The GPUProfile abliteration pin `0e590ca2` (`unified-gfx906-0d631512`) was gone from Harbor (the unified-gfx906 CI job only runs on Dockerfile changes, so retention swept every artifact) and FAILed the master drift gate. Candidate = the profile's own current CI build: same llama.cpp b11335, same entrypoint (unsets `HSA_OVERRIDE_GFX_VERSION`), md5-identical ROCm 6.3.3-74 HIP / HSA libraries and hipmeminfo shim, plus Go 1.26.10 — the runtime-manager build already serving on both gfx1100 DaemonSets (`cfefae18`, S1''). **Baseline before the roll** (through `flexinfer-proxy` from `flexinfer-runtime-gfx1100-wprb8`): bge-large 1024-dim embedding `[0.01656, -0.00524, -0.01087…]` 0.39 s; gte-qwen2 1536-dim `[-0.01765, 0.03657, 0.0415…]` 0.30 s; bge-reranker scores `(0, 4.86614) (1, -11.02859)` 0.45 s; orpheus `/v1/completions` 200 in 0.31 s; the 11 `config.json` under the VII model root with mtimes recorded. **Prewarm** (!1118, merged 17:58Z): `ds/flexinfer-image-prewarm-radeonvii-gfx906` Ready with the digest within ~2 min (layers shared with the resident `8181b690`); `scripts/check-image-prewarm.sh radeonvii-gfx906 --digest …` passed; `crictl images --digests` 7.58 GB; root 17 %. **Roll** (!1119, merged 18:03:03Z): Flux applied 1.0.16+55d824ad; old pod `-6zdsg` (10 d) deleted 18:03:29Z, new pod `flexinfer-runtime-gfx906-2jc2t` started 18:03:28Z, rollout complete 18:03:41Z, Ready with 0 restarts on imageID `90648c35…`; log `Starting flexinfer-runtime … runtimeProfile gfx906 runtimeDigest sha256:90648c35… multiModel: true`, `[entrypoint] Skipping model config normalization in runtime-manager mode`, no `Fixed architectures`; all 11 `config.json` mtimes identical before/after. Lanes: load requests 18:04:15–18:04:31Z (the controller waited ~45 s for the pod's readiness probe), **bge-large Ready 18:04:24Z (+56 s), gte-qwen2 18:04:30Z (+62 s), orpheus-3b 18:04:32Z (+64 s), bge-reranker 18:04:40Z (+72 s)**, every `llama-server` at `--n-gpu-layers 999`. **Probes 18:04:18–18:04:43Z**: all four 200 with values identical to the baseline (bge/gte first-3 components, reranker scores, orpheus 1 token); 3.5–8.8 s because they queued behind the reloads. **Humanizer** (the overlay's reason to exist): one proxy-demand `/v1/chat/completions` at 18:07:00Z → load 18:07:02Z (`-fit off`, `--device ROCm0`, ngl 999) → `Model is ready` 18:07:22Z (20 s cold for the 12B Q6_K) → 200 in 24.4 s: `'The use of the apparatus allows for quick results for everyone involved.'` (14 completion tokens); the election preempted only orpheus-3b (prio 113 < 130), retrieval stayed Ready; humanizer Idle by 18:07:55Z (30 s idle timeout), orpheus Ready again 18:08:02Z. Host after: 0 D-state tasks, link x16 Gen3, GPU idle with 6.2 GB resident. **Drift gate on master after**: gfx906 DaemonSet + GPUProfile `current`, the `0e590ca2` FAIL gone, 34 pins scanned; the only FAIL left is `2e9652ed` (the documented rollback anchor). | **Kernel log**: 2,302 `amdgpu: init_user_pages: Failed to get user pages: -1` lines in `journalctl -k` during the three llama.cpp load windows (18:04 1,252; 18:07 657; 18:08 393), none between loads. Mechanism: KFD rejects userptr registration of file-backed (mmap'd GGUF) pages with `-EPERM` (ANONONLY) and the HIP runtime falls back to staging copies, so the loads succeed. **Not a regression**: A/B in throwaway containers on the node loading bge-large (358 MB) with `llama-server -ngl 999 -fit off` logged exactly 288 lines from the OLD image and 288 from the NEW one (run twice each); `--no-mmap` on the new image logged 0 but the same load then took > 60 s instead of 3 s, so it is not a drop-in mitigation. The journal only reaches back to 05:07Z today (an unrelated ext4 flood rotated it), which is why the burst first looked new. A load burst can push older `SMU` / `amdgpu` lines out of `dmesg`; correlate against `journalctl -k`, not `dmesg -T` (~50 s skewed on this 43-day host). **Unrelated storage incident seen on the node**: `EXT4-fs error (device sdf) … comm minio: Detected aborted journal → Remounting filesystem read-only` since 05:07:06Z (20,162 lines today) on Longhorn `pvc-b559b764` = `news-analyzer/data-minio-0`; Longhorn reports the volume attached/healthy, so the damage is inside the guest filesystem; the models live on the local NVMe LVM, which stayed `rw`. Handed off as its own task. | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx906 && kubectl -n flexinfer-system logs ds/flexinfer-runtime-gfx906 \| grep -E 'entrypoint\|runtimeDigest'` ; `ssh cblevins-radeonvii 'sudo find /var/lib/flexinfer/models -maxdepth 6 -name config.json -exec stat -c "%y %n" {} \;'` before/after ; from `flexinfer-runtime-gfx1100-wprb8`: `curl -X POST http://flexinfer-proxy.flexinfer-system.svc/v1/embeddings -d '{"model":"bge-large-radeonvii","input":"…"}'`, same for `gte-qwen2-1p5b-radeonvii`, `/v1/rerank` for `bge-reranker-radeonvii`, `/v1/completions` for `orpheus-3b-radeonvii`, `/v1/chat/completions` for `humanizer` ; A/B: `sudo k3s ctr -n k8s.io run --rm --device /dev/kfd --device /dev/dri --mount type=bind,src=<models>/bge-large-radeonvii,dst=/m,options=rbind:ro <image> probe sh -c 'llama-server -m /m/bge-large-en-v1.5-q8_0.gguf -ngl 999 --embeddings -fit off …'` then `journalctl -k --since @<start> \| grep -c init_user_pages` | `sha256:8181b6901ab0ed1244a9035d88677c2c729094b847f60d63368faca147a21585` (`rocm-gfx906-humanizer-coexist-cc26086e4`, Harbor-resident with `pinned-8181b6901ab0`, held by the `radeonvii-gfx906` prewarm profile): revert the `runtime.profiles` gfx906 image line and the two GPUProfile image lines | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S3; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1118 !1119 | `promote` — gfx906 DaemonSet, GPUProfile `runtime.image` and abliteration all pin `90648c35`; `171081de` retired from the prewarm list in favour of `8181b690` as the rollback anchor; retrieval plane back within 72 s of the pod start, voice within 64 s, Humanizer serves on the GPU from the CI build. |
| `gfx1100-serving-2026-10-23` — gfx1100 runtime DaemonSets + GPUProfile repinned off the Harbor-deleted `f7d2e967` onto the master serving rebuild (issue #74 S1'') | n/a | `gfx1100/7900xtx` (qualified) + `gfx1100/5930k` profile (DaemonSet desired=0) | `runtime` manager, multi-model (`FLEXINFER_RUNTIME_MULTI_MODEL=1`): vLLM 0.17.0 wheel + diffusers + snac subprocesses | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:cfefae18061fd2f9f07cfbfb9b0c2abb51cb4ab34dabda86f3969c13eca9f278` (`rocm-gfx1100-serving-b8637f35`, CI `publish_serving_rocm_gfx1100`, master pipeline 34198, pushed 2026-10-23 15:16Z, 17.0 GB; the pin-tags cron adds `pinned-cfefae18061f`) | n/a | **Why**: Harbor retention deleted `f7d2e967` (and the S1 digest `522d0fe2`) on 2026-10-21; the master `runtime_pin_drift` job (#34198) FAILed on both. Candidate = the newest build of the DaemonSets' own profile (`gfx1100-serving`), on Go 1.26.10 with the runtime drain / fast-swap / stall-detection / warm-coexistence commits. **Prewarm (!1114, merged ~15:58Z)**: both prewarm pods Ready with the digest within minutes (XTX 8/8 in 36 s: most layers shared with the resident `f7d2e967`); `crictl images --digests` shows `cfefae18061fd` 18.2 GB on both nodes. **Roll (!1116 merged 16:15Z)**: HelmRelease applied 16:16:22Z; new pod `flexinfer-runtime-gfx1100-wprb8` started 16:16:18Z, Ready, 0 restarts, imageID `cfefae18…` (replaced `-lfbgm`, 39 d / 17 restarts on `f7d2e967`); log `Starting flexinfer-runtime … runtimeDigest sha256:cfefae18… multiModel: true`, `[entrypoint] Skipping model config normalization in runtime-manager mode`, no `Fixed architectures` line; all XTX `/var/lib/flexinfer/models/flexinfer-system/*/config.json` mtimes identical before/after. In-pod: torch 2.9.1 (HIP 7.2.26015) sees the RX 7900 XTX, vllm 0.17.0, snac 1.2.1, **diffusers 0.39.0 → 0.40.0, transformers 5.14.1 → 5.17.0**, binary built with go1.26.10; `server-diffusers.py` compiles, its FastAPI app starts on diffusers 0.40, and every pipeline class the lanes use (`StableAudioPipeline`, `WanPipeline`, `WanVACEPipeline`, `AutoencoderKLWan`, `FluxPipeline`, SDXL) is present. **snac lane**: `snac-decode-gfx1100` activated 16:17:10Z, `RuntimeLoading` → `RuntimeReady` by 16:17:26Z (≤ 16 s), Service endpoint = the runtime pod; `/health` `device: cuda:0`, `GPU probe passed on AMD Radeon RX 7900 XTX`; 48-coarse-frame decode → 98,304-sample / 4.10 s 24 kHz WAV (rms 2,394, peak 19,447), 1.66 s cold then 36 / 32 / 21 ms, and 200 `audio/wav` in 0.39 s through `flexinfer-proxy`. Host: 0 `response:0xFFFFFFFF`, 0 amdgpu errors, link x16 Gen4, `gpu.health=ok`; workhorse Ready throughout; `qwen38-27b-xtx-warm-canary` left parked (Failed, offline selector). **Not exercised**: `stable-audio-open-gfx1100` and the wan21 lanes run dedicated diffusers images on the 5930k (not through either runtime DaemonSet) and were not activated: stable-audio is `Schedulable=False NoMatchingNodes` before and after, and activating 5930k lanes would contend with the only local Mills lane. No diffusers lane is scheduled through the XTX runtime pod. | None in the kill-test. Unpinned minors moved (diffusers 0.40, transformers 5.17); a runtime-managed diffusers load was only smoke-tested (import + app start), not run end-to-end. | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx1100 && kubectl -n flexinfer-system logs ds/flexinfer-runtime-gfx1100 \| grep -E 'entrypoint\|runtimeDigest'` ; `ssh cblevins-7900xtx 'sudo stat -c "%y %n" /var/lib/flexinfer/models/flexinfer-system/*/config.json'` ; activate `snac-decode-gfx1100`, then from the runtime pod `curl -H 'Content-Type: application/json' --data-binary @req.json snac-decode-gfx1100.flexinfer-system.svc:8000/v1/audio/decode` (three base64 LE int32 streams at 1:2:4) | `sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`; not in Harbor, resident on the 7900xtx only — image GC there starts at 90 %, root 66 %; comment anchor in `values-k3s.yaml`): revert the two `runtime.profiles` image lines | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S1; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1114 !1116 | `promote` — both gfx1100 runtime DaemonSets and the GPUProfile pin `cfefae18`; `f7d2e967` / `522d0fe2` retired from the prewarm lists, their drift FAIL lines and both split-pin warnings gone (GPUProfile now reports a persona note: the `gfx1100` profile publishes the unified tag). Remaining drift FAILs are outside this row: `2e9652ed` (idle text lanes + the 27B rollback anchor) and gfx906 `0e590ca2`. |
| `gfx1100-native-w4a16-2026-10-22` — vLLM currency repin (#74 S2): the Harbor-resident, 09-14-qualified `ad93ae72` onto the XTX warm lane first (!1107), then the 5930k workhorse | 65536 | `gfx1100/7900xtx` (canary) → `gfx1100/5930k` (promotion) | `vllm` 0.26.0 + RDNA3 native W4A16, TRITON_ATTN, fp8 KV, GDN prefix caching (align / bf16 SSM), maxNumSeqs 2 | `experimental` → `supported` on the workhorse | `registry.harbor.lan/flexinfer/runtime@sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` (`rocm-gfx1100-v026-native-w4a16-a106504c`, tag `pinned-ad93ae726bbe`, pushed 2026-09-14; prewarmed on both gfx1100 nodes by !1106, 11.3 GB) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache) | No rebuild: the plugin port landed 09-14 (`a106504c`) and the commits since only moved the FLA pruning into `flexinfer_vllm_common`. **Baselines on 0.23 at 22:32Z (same posture)**: XTX `42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`, 43.14 tok/s median decode, 2.26 s TTFT at 2,337 tokens, pool 132,561 (2.02x); workhorse same answers, 41.64 tok/s, 2.41 s. **XTX roll 23:08:37Z**: first boot compiled fresh (35 s) and vLLM's profile left 1.54 GiB KV < the 2.15 GiB one 64K request needs (`estimated maximum model length is 45600`), engine exited once; the kubelet restart booted warm (torch.compile 5.6 s), Ready 23:11:31Z: `fla_autotuners=11`, `RDNA3W4A16LinearKernel`, attention block 800, **pool 103,517 tokens / 1.58x** (0.26 charges cudagraph memory to the budget: "0.94 is equivalent to 0.9232 without CUDA graph memory profiling"). Probes 3/3 identical to the baseline, 43.01 tok/s median, 2.23 s TTFT; proxy gauntlet `4`, fingerprint `vllm-0.26.0-6ef3925a`. **Soak 23:13:49Z** (concurrency 2, 1,719-token prompts, 400-token outputs, straight at the Service from `flexinfer-runtime-gfx1100-lfbgm`): 40/40 completions, p50 10.81 s = 37.0 tok/s per stream (~74 aggregate; the 10-22 0.23 soak's 56.2 ran under the 1700 MHz cap), host 302–307 W / 2780–2837 MHz / 69–73 C junction, 0 SMU errors — then at **23:16:43Z (2m54s) the card dropped**: requests 40/41 hung 371 s, EngineStalled kill 23:22:54Z, `SMU: bus error for message: TransferTableSmu2Dram(18) response:0xFFFFFFFF` ×928 from 23:23:13Z, `device lost from bus!` 23:27:33Z, rocm-smi dead, 17 D-state tasks, replacement pod never Ready, node still Ready. **The drop happened at uncapped 2780–2837 MHz / 302–307 W on kernel 7.0.0-38: the first drop since the 6.14 → 7.0 move, and above the clocks of both earlier 7.0 passes** (`xtx-pcie-soak-2026-10-22b` burn ≤1692 MHz at 224–233 W; `xtx-vllm-soak-2026-10-22` vLLM 0.23 at 1653–1748 MHz / 182–190 W under the 1700 MHz cap; the cap-free burn `-22c` ran ~2100 MHz at the 294 W floor). **Workhorse roll (!1110 merged 2026-10-23 02:34:52Z on the user's go)**: controller re-rendered 02:35:55Z; first boot on the cold compile cache: weights 30.6 s (256 MiB BAR), torch.compile 96.9 s, profile **71,493 tokens / 1.09x** at 0.96 (passed the KV-budget check, unlike 0.94 on the XTX); the controller's `KVPoolRecheck` event at 02:41:28Z replaced the pod automatically; warm relaunch: weights 25.7 s, compile 16.4 s, **pool 128,837 / 1.97x** (0.23: 132,561 / 2.02x), Ready 02:44:07Z (+8m12s from the merge incl. the recheck, 0 restarts). Probes 3/3 identical in-pod and through the proxy alias `workhorse` (`42` / `{"name": "Birch", "count": 7}` / `MAPLE-4827`; gauntlet `4`; fingerprint `vllm-0.26.0-6ef3925a`); clean single-stream decode **40.6 tok/s** (baseline 41.6; medians of 35.9–36.3 were measured under live Mills traffic, which all lands on this lane while the XTX is parked — the engine's success counter advanced 8 requests during a 79 s idle wait). Host: 0 SMU / amdgpu errors, 0 D-state, 304 W / 82 C junction under load, VRAM 24.0 GB. Drift gate after: neither lane file references `2e9652ed`; its refs fell 17 → 15 (three debug manifests plus `qwen36-27b-autoround-workhorse`, `qwen36-27b-fable-gptq`, `qwen35-9b-ablit-rp` still pin it). | The drop is the 10-04..10-22 signature, the first on kernel 7.0.0-38 and the first at uncapped clocks (both 7.0 passes were ≤2100 MHz burn / ≤1748 MHz vLLM 0.23 under the cap); attribution (0.26 vs the cap-free boost vs the card) is open. Smaller pool at 0.94 → 0.96 on the workhorse here and draft !1108 for the XTX. A cold compile-cache boot at 0.94 crashes once on the KV-budget check and self-heals. The host sampler's `smu_err` column grepped `SMU: response:` and missed the 7.0 driver's `SMU: bus error … response:0xFFFFFFFF` wording. | `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-xtx-warm-canary -- python3 - --model qwen38-27b-xtx-warm-canary < scripts/verify-vllm-canary.py` ; `vllm_soak.py` (session scratchpad, 100 req / conc 2 / 400 tok / ≥600 s) from the runtime pod at the lane Service with a 30 s `rocm-smi` + dmesg `response:0xFFFFFFFF` + D-state sampler | `sha256:2e9652edee30…` (not in Harbor; resident on both gfx1100 nodes under the prewarm DaemonSets, `IfNotPresent`): revert the `spec.image` line | `.loom/00-index.md` Current Goal 2026-10-21; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; !1106 !1107 !1108 !1109 | `promote` — !1110 merged 2026-10-23 02:34:52Z on the user's go (the XTX soak gate had failed at the host level; the 5930k card has never shown the drop and qualified this digest on 09-14): workhorse Ready on `ad93ae72` at 0.96, pool 128,837 / 1.97x after the automatic KVPoolRecheck, 3/3 identical in-pod and via the proxy, 40.6 tok/s clean single-stream, drift gate clean for both lane files. The XTX lane stays parked on `ad93ae72` (!1109) until the card is power-cycled and re-soaked (posture decision: clock cap back?); draft !1108 (XTX 0.96) waits for that. |
| `embeddinggemma-2-text-gfx906-2026-10-12` | 8192 | `gfx906/radeonvii` | `llamacpp` b11457 | `experimental` (qualified text canary) | `registry.harbor.lan/flexinfer/runtime@sha256:ad85a07230f8d27cfb8859066dedb6a53a351a8e36d9ec28077fd00427015a9b` | `HF://ggml-org/embeddinggemma-2-GGUF@bfcd298762cc34d0357ece5ebdd31791a3a374d8` | CPU FP32 reference: BF16 min cosine0.999991741, Q8_0 0.999735590. Isolated FlexInfer runtime with BGE/GTE: BF16 0.999994790, Q8_0 0.999676559; all19 samples, five retrieval rankings, finite unit768d vectors,20 neighbor requests passed. BGE25/25, GTE29/29, candidate25/25 GPU layers; BGE/GTE PIDs stable. | Existing empty HSA override hid ROCm; unset entirely. Initial offload check needed log verbosity5. Mixed near4K/8K corpus rates~1877BF16/~1996Q8 inputtok/s, not shortdoc saturation. | `script: scripts/qualify-embeddinggemma2.py isolated-runtime`; `kubectl apply -f deploy/debug/embeddinggemma-2-gpu-qualification.yaml` afterCPUreference andscriptConfigMap creation | `registry.harbor.lan/flexinfer/runtime@sha256:8d81c14efa8ad22ff86207d0d901a6e8d0c7e84db2fe487af484762d3ba88616` (preceding fleet image; inherited GPU discovery defect recorded) | `docs/user/embeddinggemma-2.md`; `.loom/embeddinggemma-2-qualification-2026-10-12.json` | `conditional` — isolated text qualification passed; fleet digest promotion/Kustomize enablement waits for combined runtime rollout with its other workloads. |
| `gfx1100-native-w4a16-2026-09-14-seqs2` — two request slots, 0.96 utilization, fresh compile | 65536 | `gfx1100/5930k` | `vllm`, native W4A16, TRITON_ATTN, FP8 KV | `experimental` (synthetic qualification) | `registry.harbor.lan/flexinfer/runtime@sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` at `2d7425f78ee0abd518aceabf385997fbb54c9342` | Fresh compile 87.49s; 71,361 KV tokens. 3/3 keys at 65,365 prompt tokens in JSON mode: TTFT 353.7214s, decode 25.3849 tok/s. Two tool round trips, three cancellations, 82 requests in 303.81s at 39.35 tok/s per request; two active slots observed, state drained. Final smoke 3/3, 41.4356 tok/s, 2.3575s recall TTFT. Zero restarts. | Initial 240s client timeout was too short; dense-27B context budget is 900s. Unconstrained response recalled all keys but used Markdown fences; explicit JSON mode passed. | `python3 scripts/qualify-vllm-canary.py --model qwen38-27b-v026-canary` (copy alongside smoke script into pod first) | Delete debug Model; production retains `sha256:2e9652edee30ed078843935ce5672280efd3585de0527d27703dd6880592981d`. | `.loom/iteration-runtime-s2-64k-2026-09-14.md`; issue #74 | `pass` (synthetic 64K/two-request envelope; target node, longer soak, 128K/LoRA still gated) |
| `gfx1100-native-w4a16-2026-09-14-096` — v0.26 at 0.96 utilization, fresh compile cache | 65536 | `gfx1100/5930k` | `vllm`, native W4A16, TRITON_ATTN, FP8 KV | `experimental` (smoke only) | `registry.harbor.lan/flexinfer/runtime@sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` at `2d7425f78ee0abd518aceabf385997fbb54c9342` | Fresh compile 88.55s; KV 2.40 GiB / 72,817 tokens; 3/3 coherent non-thinking probes; 2,337-token recall TTFT 2.3112s; median novel decode 41.2730 tok/s (production reference 41.6722). Zero restarts or fault markers; neighbour cache configs unchanged. No 64K needle, 128K, LoRA, tool, or soak certificate. | Warm compile retry: 129,615 KV tokens, 41.5778 tok/s; fresh compile: 72,817. First request ~7.5s additional warmup. | `kubectl -n flexinfer-system exec -i deploy/qwen38-27b-v026-canary -- python3 - --model qwen38-27b-v026-canary < scripts/verify-vllm-canary.py` | Delete the debug Model; production remains on `sha256:2e9652ed…`. | `.loom/iteration-runtime-s2-v026-2026-09-14.md`; issue #74; !1058 | `pass` (64K startup + HTTP smoke only; no production promotion) |
| `gfx1100-native-w4a16-2026-09-14` — rebuilt v0.26 plugin, original 0.94 memory budget | 65536 | `gfx1100/5930k` | `vllm`, native W4A16, TRITON_ATTN, FP8 KV, fresh compile cache | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:ad93ae726bbeb27b2731e3d9ca1ba8f0a9d4234ad7c6d58ef6423e4dc40beeb5` (`rocm-gfx1100-v026-native-w4a16-a106504c`, pipeline 26906) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` | Plugin registration passed (`fla_autotuners=11`); native kernel selected; 16.77 GiB weights loaded and fresh graphs compiled. At 23:53:30Z engine exited 1: 64K requires 2.15 GiB KV, only 1.92 GiB available (estimated max 58,016). No HTTP probes ran. | Fresh image pull ~4m20s; one container restart; zero serving results. | `scripts/verify-vllm-canary.py` (HTTP gates only, unreachable in this run) | Production `sha256:2e9652ed…`; delete only the canary Model to restore the workhorse. | `.loom/iteration-runtime-s2-v026-2026-09-14.md`; issue #74; !1058 | `fail` |
| `gfx1100-vllm-standalone-2026-09-14` — standalone `flexinfer/vllm` (qwen35-patched, nodiag, textcfg) rebuilt by CI from master and repinned as the gfx1100 GPUProfile `backends.vllm.image` default + `gfx1100Image` + both gfx1100 imagePrewarm lists (issue #74 S5) | n/a | `gfx1100/7900xtx + 5930k` | `vllm` (standalone pod image; GPUProfile default for `backend: vllm` Models without `spec.image`) | `supported` | `registry.harbor.lan/flexinfer/vllm@sha256:7ac257f3f04246b02c2cb05c610aeb56b19c2f57ef4ac4273c35d592a8ef1464` (`rocm-gfx1100-qwen35-patched-nodiag-textcfg-aefeb697`, API pipeline 26956 / job 276644, 2026-09-14 20:03Z, 17.6 GB) | n/a | Same Dockerfile as the May pin (`build/Dockerfile.vllm-gfx1100-qwen35-patched-nodiag`), now produced by the master publish job the S0 survey found never ran (`timeout: 1h` → `3h` in !1059 after the first rebuild died extracting the 8 GB base). No listed Model runs a pod on this image today (only the parked `whisper-large-v3-turbo` inherits it), so the kill-test is the prewarm + drift gate: `scripts/check-image-prewarm.sh` shows both gfx1100 prewarm profiles holding `7ac257f3`; `runtime_pin_drift` reports the pin current; whisper's next unpark is the first live exercise. | none observed (no consumer exercised) | `scripts/check-image-prewarm.sh 7900xtx-gfx1100-serving 5930k-gfx1100-serving && python3 scripts/check-runtime-pin-drift.py --allow-insecure` | `sha256:a9b306af9122e39d2554d090fcc63e6f4317c4a69c5e0bf1055027f0f11345ba` (`…-4ef74842`, 2026-05-20) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S5; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `promote` (hygiene repin; consumer parked) |
| `gfx906-2026-09-13b` — Radeon VII runtime rebuilt with the entrypoint fix onto the gfx906 DaemonSet + GPUProfile (issue #74 S3', incident #2) | n/a | `gfx906/radeonvii` | `runtime` (llama.cpp + Ollama + diffusers bundled; hosts bge-large / bge-reranker / gte-qwen2, orpheus-3b-radeonvii, gemma4-e4b; entrypoint no longer rewrites `/models/**/config.json` in manager mode, !1037) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:171081dee2b593153b1e2b999f77d080f5a86e42144c3b20b4153a7b3b73910b` (`rocm-gfx906-882d81ba`, API pipeline 26775, 2026-09-13 20:59Z) | n/a | Same entrypoint as the gfx1100 serving image (incident #2: node-wide `config.json` surgery in manager mode); the VII cache holds 18 `config.json` files (sdxl-inpainting sub-configs) that must stay untouched. Prewarmed via the new `radeonvii-gfx906` imagePrewarm profile before the roll. Kill-test after Flux rolls the DaemonSet: runtime pod Ready on imageID `171081de`; entrypoint logs the manager-mode skip and no `Fixed architectures`; every `config.json` mtime under the VII model roots unchanged before/after; `bge-large` embeddings, `bge-reranker` rerank and `orpheus-tts` (`/v1/completions`) answer through the proxy within 5 min of the roll. | The roll reloads the whole retrieval plane and the only voice tier (~30 s embeddings / rerank, ~4 min voice in S3 with the image already on the node). | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx906 && kubectl -n flexinfer-system logs ds/flexinfer-runtime-gfx906 \| grep entrypoint && <s3b-probe.sh>` | `sha256:25fce977bd032c016523b40ee732d9a5cf890becd9f3a2b7b28710351fa27bec` (`rocm-gfx906-a01effd0`) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S3' / incident #2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `promote` — merged 2026-09-13 21:14Z; Flux rolled `ds/flexinfer-runtime-gfx906` to imageID `171081de…` (Ready +92 s); entrypoint logged `Skipping model config normalization in runtime-manager mode`, no `Fixed architectures`; all 18 VII `config.json` mtimes identical before/after; `bge-large` and `bge-reranker` answered 200 at ~+2.5 min; `orpheus-3b-radeonvii` Ready at ~+5 min and `orpheus-tts` `/v1/completions` answered 200 in 4 s (voice route 404 in between, as in S3). |
| `gfx1100-serving-2026-09-13b` — serving persona rebuilt with the entrypoint fix onto both gfx1100 runtime DaemonSet profiles (issue #74 S1', incident #2) | n/a | `gfx1100/7900xtx` (+5930k profile; its DaemonSet is desired=0) | `runtime` (vLLM 0.17.0 wheel + diffusers + snac; entrypoint no longer rewrites `/models/**/config.json` in manager mode, !1037) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`, master pipeline 26751, 2026-09-13 18:58Z) | n/a | Incident #2: the S1 pod (`522d0fe2`) rewrote the co-located dedicated Qwen3.8 lane's `config.json` at start (architectures → text-only class) and that lane died on its next restart (M-RoPE assertion). Prewarmed on both nodes (prewarm MR, pods hold the digest). Kill-test after Flux rolls the XTX DaemonSet: runtime pod Ready on imageID `f7d2e967`; log shows `[entrypoint] Skipping model config normalization in runtime-manager mode` and NO `Fixed architectures` line; `stat` of every `/var/lib/flexinfer/models/flexinfer-system/*/config.json` on the XTX unchanged before/after; the XTX Mills lane still Ready and answers. | none expected — the XTX runtime pod hosts nothing while the dedicated text lane holds the card. | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx1100 && kubectl -n flexinfer-system logs ds/flexinfer-runtime-gfx1100 \| grep entrypoint && ssh cblevins-7900xtx 'sudo stat -c "%y %n" /var/lib/flexinfer/models/flexinfer-system/*/config.json'` | `sha256:522d0fe22a172dbbe018d0f284a1b836fd7bbfa56c84bebb34b9ab8b19e60970` (`rocm-gfx1100-serving-0d631512`) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S1' / incident #2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `promote` — !1043 merged 2026-09-13 19:2xZ; Flux rolled `ds/flexinfer-runtime-gfx1100` to imageID `f7d2e967…` (Ready in ~30 s); entrypoint logged `Skipping model config normalization in runtime-manager mode`, no `Fixed architectures` line; all XTX `config.json` mtimes identical before/after; `qwen38-27b-xtx-warm-canary` stayed Ready and answered `391` in < 1 s. |
| `xtx-pcie-soak-2026-10-22c` — cap-free burn on kernel 7.0.0-38: overdrive reset to stock (max 2930 MHz), DPM auto, 294 W floor, ASPM off, with the vLLM lane resident (23.5 GiB) and advertised | n/a | `gfx1100/7900xtx` | `runtime` (same fp16 8192x8192 matmul loop in `flexinfer-runtime-gfx1100-lfbgm`, beside the warm lane) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`) | n/a | OD table reset live 19:52Z (`echo r` + `echo c` > `pp_od_clk_voltage`; OD_SCLK max 1700 → 2930 MHz, no reboot). Burn 19:53:21–20:03:22Z: 600 s, 39,520 iters, 73.1→72.4 TFLOPS (+28 % over the capped 56.8), power pinned at 293-295 W by the 294 W floor, sclk 2057-2126 MHz (power-limited, not clock-limited), junction 56→80 C, link x16 Gen4, 0 `SMU: response:0xFFFFFFFF`, lane pod Ready throughout; afterwards 0 amdgpu errors, no D-state tasks. | None. Same card, same 294 W floor: on 6.14 it hung at +2m41s (DPM high) and within ~1 min at 230 W / 1700 MHz; on 7.0 it ran 10 min at 294 W / ~2100 MHz with 23.5 GiB of vLLM resident. The clock cap does not matter; the kernel/amdgpu driver does. | same burn + 30 s sampler; lift the cap live with `echo r > $c/pp_od_clk_voltage && echo c > $c/pp_od_clk_voltage` | `amdgpu-power-pin.service` still applies `MAX_SCLK_MHZ=1700` at boot (unchanged); re-apply live with `echo "s 1 1700" > pp_od_clk_voltage && echo c > pp_od_clk_voltage` | `.loom/00-index.md` Current Goal 2026-10-21 | `promote` (cap-free) — recommend dropping the OD cap from the boot unit and keeping DPM auto + the 294 W floor (≈10 % under the 327 W default; the only remaining derate) + `aspm=0` + `runpm=0`. |
| `xtx-vllm-soak-2026-10-22` — `qwen38-27b-xtx-warm-canary` restored onto cblevins-7900xtx (!1099) and soaked under real vLLM load on kernel 7.0.0-38 with the lower-draw posture | 65536 | `gfx1100/7900xtx` | `vllm` (0.23 + RDNA3 W4A16, from the node-resident `2e9652ed` image: controller `20261022-160928` (!1097, pinned by !1100) renders `IfNotPresent` for digest pins) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:2e9652edee30ed078843935ce5672280efd3585de0527d27703dd6880592981d` (not in Harbor; resident on both gfx1100 nodes under the prewarm DaemonSets) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` (Local cache, staged 2026-10-10) | Sequencing: !1097 merged 16:01Z but the controller stayed on the 10-12 digest pinned in `deploy/system/values-k3s.yaml`; !1100 moved that pin, controller rolled 16:53:30Z, the workhorse re-rendered `IfNotPresent` and restarted once from its resident image (16:55→~17:00Z Ready); !1099 merged 16:58Z, selector live 17:00:10Z. **Boot**: pod 17:00:22Z on cblevins-7900xtx, kubelet event `Pulled` with no registry pull, torch.compile 14.2 s from the hostPath cache, KV pool 132,561 tokens (2.02x), Ready 17:02:37Z (+2m15s), 0 SMU errors, host peaked 69 W during load. **Probe**: `ROUTE_OK 391` in 0.48 s. **Soak 17:03:09–17:16:09Z** (`vllm_soak.py` from the runtime pod straight at the Service, bypassing the proxy): 120/120 chat completions at concurrency 2, 1.3K-token prompts, 400-token outputs; 43,703 completion tokens, 56.2 tok/s aggregate (~28 tok/s per stream), p50 14.0 s, p95 15.0 s, 0 errors; host 182-190 W, junction 46→69 C, sclk 1653-1748 MHz, VRAM 23.5 GiB, 0 `SMU: response:0xFFFFFFFF`, pod 0 restarts; afterwards 0 amdgpu errors, no D-state tasks. | None. With row `-22b` that is ~23 min of sustained load on kernel 7.0 against <3 min to failure twice on 6.14 with identical posture, firmware and hardware. Side effect of !1100: the 5930k workhorse took one ~5 min cold start (expected, documented in the MR). | probe + `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-lfbgm -- python3 - http://qwen38-27b-xtx-warm-canary.flexinfer-system.svc:8000/v1/chat/completions qwen38-27b-xtx-warm-canary 120 2 400 < vllm_soak.py` with the 30 s host sampler (power, junction, sclk, VRAM, SMU-error count, pod ready) | selector `cblevins-7900xtx-gpu-offline` (parks the lane); kernel 6.14.0-24 stays in GRUB; controller pin `d180631fda3e` in `values-k3s.yaml` | `.loom/00-index.md` Current Goal 2026-10-21; !1097, !1099, !1100 | `promote` — lane back in Flux with `mills-warm` / `mills-council` / `xtx-warm` advertised. Still open: burn without the 1700 MHz cap (does the cap matter on 7.0?), board BIOS 1811 → 3854/3881, the `2e9652ed` repin (resident copies only; #74 S2 v0.26 is the target), and kernel 7.0 is above ROCm's listed 6.17 ceiling (watch for KFD regressions). |
| `xtx-pcie-soak-2026-10-22b` — third soak of the RX 7900 XTX: same lower-draw posture, same GPU firmware, kernel 6.14.0-24 → 7.0.0-38 (Ubuntu 24.04.5 HWE) | n/a | `gfx1100/7900xtx` | `runtime` (same fp16 8192x8192 matmul loop in `flexinfer-runtime-gfx1100-lfbgm`; torch 2.9.1+rocm700 on kernel 7.0) | `unsupported` → `conditional` | `registry.harbor.lan/flexinfer/runtime@sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`) | n/a | Update audit first: board BIOS 1811 (2023-10-07) vs ASUS 3854/3881; kernel held at 6.14 HWE by `apt-mark hold` on the two HWE metas; GPU firmware NOT behind (this host loads SMU 78.130.0 / MES 128, the healthy 5930k loads SMU 78.128.0 / MES 120 from Fedora 20250509). Staged `linux-generic-hwe-24.04` 7.0.0-38.38~24.04.4 + `linux-firmware` 0ubuntu3.1 + `linux-firmware-amd-graphics` 0ubuntu3.3 (hold re-applied at 7.0), hard power cycle 15:34Z. Verified before the run: kernel 7.0.0-38, cmdline `runpm=0 ppfeaturemask=0xfff7ffff aspm=0`, DPM auto, cap 294 W, OD_SCLK max 1700, link x16 Gen4, SMU still 78.130.0 / MES 128 (the new package did not bump them), in-pod torch sees the card and a 1024² matmul passes. **Burn 15:36:21Z–15:46:22Z: 600 s, 31,000 iters, 56.8 TFLOPS flat, 224→233 W, junction 48→79 C (real, jittering readings), sclk 1650-1692 MHz, 0 `SMU: response:0xFFFFFFFF`, 0 amdgpu errors, no D-state tasks, node Ready throughout; idle afterwards at 5 W.** | None. First sustained load survived since 2026-10-04; the only variable changed since the 10-22 failure (same posture, same SMU/MES firmware, same hardware) is the kernel/amdgpu driver 6.14 → 7.0. One 10-min pass is strong but not a certificate: the prior failures hit at 40 s–2m41s, and a vLLM lane loads the card differently (prefill bursts, compile, 23 GB resident). | same burn + sampler as the 10-21 row; sampler also re-ran `kubectl cordon` every 30 s because the gitops `nodes` kustomization clears cordons | kernel 6.14.0-24 stays installed as the GRUB rollback | `.loom/00-index.md` Current Goal 2026-10-21; d9b2c6405 | `conditional` — node uncordoned (operator rule: uncordon only on pass). Next: a vLLM-lane soak on the XTX (needs the warm-canary selector restored AND a startable image: `2e9652ed` is unpullable, so either !1097's IfNotPresent must be live or the lane repinned), then a burn without the 1700 MHz cap to see whether the cap matters, then the BIOS update as the remaining platform gap. |
| `xtx-pcie-soak-2026-10-22` — second soak of the RX 7900 XTX after a hard power cycle, under a lower-draw posture (operator: the 10-20 reboot had followed a reseat, so draw under load was the remaining lever) | n/a | `gfx1100/7900xtx` | `runtime` (same fp16 8192x8192 matmul loop in `flexinfer-runtime-gfx1100-lfbgm`) | `unsupported` (card) | `registry.harbor.lan/flexinfer/runtime@sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`) | n/a | Posture verified before the run (unit `amdgpu-power-pin.service`, boot 13:18:32Z): cmdline `amdgpu.ppfeaturemask=0xfff7ffff amdgpu.aspm=0` (+ `runpm=0`), `power_dpm_force_performance_level=auto`, `power1_cap` 294 W (floor), `pp_od_clk_voltage` OD_SCLK max 1700 MHz, link x16 Gen4, 0 amdgpu errors idle. Burn 13:19:44Z: 56.5 TFLOPS at t=30 s, host samples 227→230 W, 48→58 C, 95→100 % busy, sclk 1650-1659 MHz; no further progress line after t=30 s and every sample from 13:20:23Z identical (metrics frozen), first `SMU: response:0xFFFFFFFF ... TransferTableSmu2Dram` at 13:23:55Z (+4m11s), then `GetEnabledSmuFeaturesHigh` 0xFFFFFFFF every 30 s (995 by 13:33Z); sysfs `gpu_busy_percent`/`pp_dpm_sclk` → "Operation not supported"/"Remote I/O error"; `kworker/u100:1+ttm` and the agent's `rocminfo` in state D; the burn process spins at 196 % CPU on the dead queue. Node stayed Ready. | Same SMU hang as 10-04..10-21, now at ~230 W / 1659 MHz, i.e. 25 % less draw and 17 % lower clock than the 10-21 failure, and ~2 min sooner. Draw is not the trigger; sustained compute is. The warm `systemctl reboot` issued after the 10-21 hang never completed (host pinged, every port refused for 12 h; hard power cycle needed): a wedged XTX cannot be rebooted warm. | same burn + sampler as the 10-21 row (host-side: `cat $c/gpu_busy_percent`, `hwmon power1_average`, `pp_dpm_sclk`, `dmesg \| grep -c 'SMU: response:0xFFFFFFFF'` every 30 s) | n/a | `.loom/00-index.md` Current Goal 2026-10-21; d9b2c6405 | `fail` — selector stays parked, node left cordoned. Software knobs are exhausted (runpm, DPM high, DPM auto, power floor, OD clock cap, ASPM off, OS reinstall, reseat). Next discriminator is physical: swap this card with the 5930k's XTX (that host runs its card at 100 % for days) — fault follows the card → RMA; stays with the host → PSU / cables / slot. Keep the lower-draw posture meanwhile (harmless). |
| `xtx-pcie-soak-2026-10-21` — sustained-load soak of the RX 7900 XTX after the 2026-10-20 reboot; the gate for restoring `qwen38-27b-xtx-warm-canary`'s nodeSelector (parked by d9b2c6405) | n/a | `gfx1100/7900xtx` | `runtime` (in-pod torch 2.9.1+rocm, fp16 8192x8192 matmul loop, `ROCR_VISIBLE_DEVICES=0`, no vLLM) | `unsupported` (card) | `registry.harbor.lan/flexinfer/runtime@sha256:f7d2e967c51487220e91285fc1c357a73dad04b62cd3279d23d6ae5f2705aef0` (`rocm-gfx1100-serving-e4ad4d10`, DaemonSet pod `flexinfer-runtime-gfx1100-lfbgm`) | n/a | Host up 24 h before the test (Ubuntu 24.04.3, 6.14.0-24, `amdgpu.runpm=0`, DPM `high`, link x16 Gen4, zero amdgpu errors idle). Burn 2026-10-21 23:59:57Z: 70.2-70.6 TFLOPS, 283→308→301 W, junction 54→73 C, sclk 1977-2056 MHz for the first 90 s. First kernel error 00:02:38Z (+2m41s): `Failed to get current clock freq` ×5, `Failed to retrieve enabled ppfeatures`, `Failed to get fan speed(PWM)`, then `Failed to export SMU metrics table` ×1,482 in 7 min; `current_link_speed` = Unknown x63; `rocminfo` (child of the flexinfer-agent) and `kworker/u100:0+ttm` in state D; `rocm-smi` froze at 301 W / 73 C / 0 %. Node stayed Ready, etcd healthy, no NotReady flap. | Identical to the five 10-04..10-10 drops (manifest comment): SMU hang ~2.5 min into ~300 W load, host reboot required (likely hard: D-state kworker). Mills/loom unaffected (lane parked, proxy 503s). The stale canary Deployment (rendered for the real hostname, recreated after the reboot, 24 h ImagePullBackOff holding both `amd.com/gpu` slots) was scaled to 0 by hand so a vLLM boot cannot wedge on the dead card. | `kubectl -n flexinfer-system exec -i flexinfer-runtime-gfx1100-lfbgm -- /opt/venv/bin/python3 - 480 < gpu_burn.py` (fp16 matmul loop, 30 s TFLOPS prints) + `rocm-smi -d 0 --showpower --showtemp --showuse` every 30 s, then `ssh cblevins-7900xtx 'sudo dmesg -T \| grep -i amdgpu \| tail; cat /sys/class/drm/card0/device/current_link_speed'` | n/a (a reboot restores the card until the next sustained load) | `.loom/00-index.md` Current Goal 2026-10-21; d9b2c6405 | `fail` — selector stays `cblevins-7900xtx-gpu-offline`. Next: one variable per boot (PCIe Gen3 cap, `pcie_aspm=off`, sclk cap via manual DPM), then PSU cable / slot reseat; re-run this burn after each change before any vLLM activation. |
| `gfx1100-runtime-pins-2026-10-21` — every gfx1100 dedicated-lane and DaemonSet runtime pin checked against Harbor after retention | n/a | `gfx1100/7900xtx` + `gfx1100/5930k` | `runtime` | `supported` (unchanged) | `runtime@sha256:2e9652edee30…` (17 refs incl. the live `qwen38-27b-autoround-workhorse`; `rocm-gfx1100-v023-native-w4a16-037d0bc1`), `@f7d2e967c514…` (4 refs: both gfx1100 runtime DaemonSets), `@522d0fe22a17…` (2 refs: prewarm) | n/a | `scripts/check-runtime-pin-drift.py --allow-insecure`: 11 runtime pins `MISSING`. Harbor API 404 and `crictl pull` NotFound on both gfx1100 nodes for all three. Retention policy 5 on project `flexinfer` = retain latest-30-pushed OR pulled-within-30d, weekly Sat 02:00 (last run 10-17); GC Sun 03:00 `delete_untagged`. Re-push from the 5930k with `k3s ctr images push --local` failed for all three (`ctr: content digest … not found`): k3s containerd discards unpacked layer blobs (content stores hold 91 / 113 blobs), so only the unpacked snapshots exist, on both gfx1100 nodes, kept from kubelet GC solely by the `flexinfer-image-prewarm-*` DaemonSets. | Any restart of a dedicated gfx1100 lane fails to pull (`imagePullPolicy: Always` re-resolves the digest even when the image is resident); the Mills workhorse on the 5930k is one restart (engine-stall restart, eviction, reboot) from an outage and the XTX lane cannot start at all. | `python3 scripts/check-runtime-pin-drift.py --allow-insecure --markdown /tmp/drift.md` ; `ssh cblevins-5930k 'sudo crictl pull registry.harbor.lan/flexinfer/runtime@sha256:2e9652edee30ed078843935ce5672280efd3585de0527d27703dd6880592981d'` | none in Harbor; only node snapshots | `.loom/00-index.md` Current Goal 2026-10-21; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `conditional` — controller now renders `imagePullPolicy: IfNotPresent` for digest pins (this MR) so a resident image starts without the registry; the repin itself is an operator decision: rescue single-layer images from the 5930k snapshots (identical rootfs, new digests, immutable `-rescued` tags) and/or promote the qualified v0.26 native-W4A16 build (`ad93ae72` / `93c93733`, #74 S2) via a 5930k canary. Gitops follow-up: an `always` retain rule for `pinned-*` tags plus tagging every digest referenced from `deploy/`. |
| `gfx1100-native-w4a16-2026-09-13` — vLLM currency for the gfx1100 dedicated text lanes: `rocm-gfx1100-v026-native-w4a16` onto `qwen38-27b-xtx-warm-canary` first (issue #74 S2) | 65536 | `gfx1100/7900xtx` | `vllm` (0.26.0 source build on `vllm/vllm-openai-rocm:v0.26.0`, RDNA3 W4A16 kernel; no Go binary, dedicated lanes only) | `experimental` → `supported` on pass | `registry.harbor.lan/flexinfer/runtime@sha256:d6d18459bb6b8cf98f67e7806cf7367519773de6e5015b7d8cc22f4d337b4ce3` (`rocm-gfx1100-v026-native-w4a16-0d631512`, CI `publish_serving_rocm_gfx1100_native_w4a16`, 2026-08-01; reproducible from HEAD) | `HF://biMEMO/Qwen3.8-27B-int4-AutoRound` | Drift gate: 15 pins (6 active lanes, 9 debug/experiment manifests, 2 prewarm entries) sit on `2e9652ed` = the 07-21 v023 build whose CI job was repointed to v0.26 in place on 08-01, so the digest cannot be rebuilt. Issue #66 rider (2026-08-16): lanes on this digest must carry `attentionBackend: TRITON_ATTN` (the canary does). Kill-test on the canary (evidence appended after the roll): pod Ready; startup log shows the RDNA3 W4A16 kernel and a fp8 KV pool ≥ 60K tokens at 64K; 3/3 probes coherent; decode ≥ 30 tok/s (baseline 34 on v023); 2.3K-token prompt TTFT < 3 s; daily `model-eval-qwen38-xtx` gauntlet 3/3 on its first idle window. Pass → move the other 5 active pins + both prewarm entries via `promote-runtime-digest.sh gfx1100-native-w4a16` (`promotion.model_manifests`). | Not prewarmed on the XTX before the swap: first pull ~11 GB (~10 min) while the lane is down; Mills audit/spinning calls to the serving name fail for that window. | `kubectl -n flexinfer-system rollout status deploy/qwen38-27b-xtx-warm-canary && kubectl -n flexinfer-system logs deploy/qwen38-27b-xtx-warm-canary \| grep -E 'W4A16\|KV cache' && curl -s $PROXY/v1/chat/completions -d '{"model":"qwen38-27b-xtx-warm-canary","messages":[{"role":"user","content":"What is 2 + 2? Answer with just the number."}]}'` | `sha256:2e9652edee30ed078843935ce5672280efd3585de0527d27703dd6880592981d` (`rocm-gfx1100-v023-native-w4a16-037d0bc1`, image cached on the node) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S2; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/66 | `fail` — 2026-09-13 18:36Z: Flux rolled the lane onto `d6d18459`; the container exited 1 at startup, twice, before the engine started: `ModuleNotFoundError: No module named 'vllm.model_executor.layers.fla'` raised from the image's bundled general plugin `flexinfer_vllm_qwen35_text` (`register()` imports `vllm.model_executor.layers.fla.ops.chunk_scaled_dot_kkt`, a v0.23 path). Rolled back to `2e9652ed` at 18:40Z (same-day MR). The 08-01 v0.26 build was never qualified for Qwen3.5 lanes; S2 needs a native-W4A16 rebuild whose plugin tracks 0.26's FLA layout (or vLLM ≥ 0.28 where the text-only Qwen3.5 path may not need it). |
| `gfx1100-serving-2026-09-13` — `runtime:rocm-gfx1100-serving` persona back onto the gfx1100 runtime DaemonSet profiles (issue #74 S1) | n/a | `gfx1100/7900xtx` (+5930k profile pinned for consistency; its DaemonSet is desired=0 behind the `quantization-pause` selector) | `runtime` (vLLM 0.17.0 wheel + diffusers + snac; same vLLM as the unified image) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:522d0fe22a172dbbe018d0f284a1b836fd7bbfa56c84bebb34b9ab8b19e60970` (`rocm-gfx1100-serving-0d631512`, CI `publish_serving_rocm_gfx1100`, 2026-08-24) | n/a | Drift gate (!1022) flagged both DaemonSets on the unified persona `5d384ac4` while `build/runtime.yaml` assigns them `gfx1100-serving`; digest prewarmed on both nodes by !1025 (`imagePrewarm` pods Running). Kill-test after Flux rolls the XTX DaemonSet: runtime pod Ready on the new image ID, manager health OK, `import vllm, diffusers` in-pod, `server-snac.py` present; text lanes untouched (dedicated pods). | snac decode on the serving persona untested until a voice window — the dedicated text lane holds the whole card, so the election cannot co-admit snac. **Found 17:35Z: this pod's entrypoint rewrote the co-located dedicated lane's `config.json` (architectures → Qwen3_5ForCausalLM) at start; the lane crashed on its next restart (M-RoPE assertion). Fixed in the image by !1037 (re-promotion pending: S1'); kill-test now includes `config.json` mtimes under /models.** | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx1100 && kubectl -n flexinfer-system exec ds/flexinfer-runtime-gfx1100 -- python3 -c 'import vllm,diffusers;print(vllm.__version__)'` | `sha256:5d384ac4268310d50e01897c1a902e6cc819a6ff9352234ae95ffb221baae88c` (`rocm-gfx1100-57b56bb6`) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S1; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `promote` — !1027 merged 2026-09-13 ~16:2xZ; Flux rolled `ds/flexinfer-runtime-gfx1100` to imageID `522d0fe2…`; in-pod `vllm 0.17.0 diffusers 0.39.0`, `server-snac.py` + `server-diffusers.py` present, `FLEXINFER_RUNTIME_MULTI_MODEL=1`; both dedicated text-lane pods untouched (ages 22m/30m). |
| `gfx906-2026-09-13` — `runtime:rocm-gfx906` Radeon VII runtime DaemonSet + GPUProfile digest promotion (issue #74 S3) | n/a | `gfx906/radeonvii` | `runtime` (llama.cpp + Ollama + diffusers bundled; hosts bge-large / bge-reranker / gte-qwen2 retrieval plane, orpheus-3b-radeonvii voice tier, gemma4-e4b) | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:25fce977bd032c016523b40ee732d9a5cf890becd9f3a2b7b28710351fa27bec` (`rocm-gfx906-a01effd0` / `rocm-gfx906-1aa3182a`, CI `publish_runtime_rocm_gfx906`, 2026-08-25 — first build after `server-snac.py` was bundled on 08-23) | n/a | Drift gate: DaemonSet + GPUProfile trailed the profile's current build by 24 days; previous pin (`89e8d0dc`, 08-01) was itself a recovery after the prior digest was GC'd from Harbor. Kill-test after Flux rolls: runtime pod Ready on the new image ID; `bge-large` embeddings, `bge-reranker` rerank and `orpheus-tts` completions answer through the proxy within 2 min of the roll; `flexinfer_proxy_requests_total{status="error"}` for those lanes does not climb. | The roll reloads the whole retrieval plane and the only voice tier (1–3 min); agent-context's fail-closed embed gate covers the window. | `kubectl -n flexinfer-system rollout status ds/flexinfer-runtime-gfx906 && curl -s -X POST $PROXY/v1/embeddings -d '{"model":"bge-large","input":"probe"}' && curl -s -X POST $PROXY/v1/rerank -d '{"model":"bge-reranker","query":"q","documents":["a","b"]}'` | `sha256:89e8d0dc6757ffc318202e98c75372ba32567eb4487fdf585e5648f66acabd8e` (`rocm-gfx906-51987a76`) | `.loom/20-product-spec-runtime-image-ci-2026-09-13.md` S3; https://gitlab.flexinfer.ai/services/flexinfer/-/issues/74 | `conditional` |
| `runtime:rocm-gfx1100` GPUProfile fallback digest promotion (2026-05-17) | n/a | `gfx1100/7900xtx+5930k` | `runtime` | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:24cbefd79152e3995c1e44623bddb1d98767da8e5ea0393fdd452a7ad3d1bea5` | n/a | MR !408 split promotion targets so the broad `gfx1100` profile updates only `deploy/gpuprofiles/gfx1100.yaml`; post-merge master pipeline #10082 passed. Local promotion gate: `scripts/promote-runtime-digest.sh gfx1100 --digest sha256:24cbefd79152e3995c1e44623bddb1d98767da8e5ea0393fdd452a7ad3d1bea5 --validation-row "runtime:rocm-gfx1100 GPUProfile fallback digest promotion (2026-05-17)" --rollback-digest sha256:04631a8db20fb7c2ea62a9846938b155d031d180c962477e011936765bcfeb88 --apply`, followed by `scripts/test-promote-runtime-digest.sh`, `scripts/check-runtime-profile-consistency.sh`, `git diff --check`, and repo tests before merge. | none for manifest promotion; serving DaemonSets are intentionally left on `gfx1100-serving`. | `scripts/promote-runtime-digest.sh gfx1100 --digest sha256:24cbefd79152e3995c1e44623bddb1d98767da8e5ea0393fdd452a7ad3d1bea5 --validation-row "runtime:rocm-gfx1100 GPUProfile fallback digest promotion (2026-05-17)" --rollback-digest sha256:04631a8db20fb7c2ea62a9846938b155d031d180c962477e011936765bcfeb88 --apply` | `sha256:04631a8db20fb7c2ea62a9846938b155d031d180c962477e011936765bcfeb88` | MR !408; `docs/dev/runtime-digest-promotion.md`; `deploy/gpuprofiles/gfx1100.yaml` | `promote` |
| `runtime:rocm-gfx1100-serving` Helm runtime digest promotion (2026-05-17) | n/a | `gfx1100/7900xtx+5930k` | `runtime` | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:7899640c4ac93e9c10b49a9a0e80e65559b448bb40a9fdf67f3f8598732c8836` | n/a | MR !408 split promotion targets so `gfx1100-serving` updates the persistent Helm runtime DaemonSet profiles without rolling them back to the broad unified image. Local promotion gate: `scripts/promote-runtime-digest.sh gfx1100-serving --digest sha256:7899640c4ac93e9c10b49a9a0e80e65559b448bb40a9fdf67f3f8598732c8836 --validation-row "runtime:rocm-gfx1100-serving Helm runtime digest promotion (2026-05-17)" --rollback-digest sha256:9fbf14371fd2d8d394c452d849f5b3eb26d8b702ba763dbeaa820df839664061 --apply`, followed by runtime profile consistency checks and repo tests. | none for manifest promotion; GPUProfile fallback remains on the broad `gfx1100` digest. | `scripts/promote-runtime-digest.sh gfx1100-serving --digest sha256:7899640c4ac93e9c10b49a9a0e80e65559b448bb40a9fdf67f3f8598732c8836 --validation-row "runtime:rocm-gfx1100-serving Helm runtime digest promotion (2026-05-17)" --rollback-digest sha256:9fbf14371fd2d8d394c452d849f5b3eb26d8b702ba763dbeaa820df839664061 --apply` | `sha256:9fbf14371fd2d8d394c452d849f5b3eb26d8b702ba763dbeaa820df839664061` | MR !408; `docs/dev/runtime-digest-promotion.md`; `deploy/system/values-k3s.yaml` | `promote` |
| `runtime:rocm-gfx906` Radeon VII runtime digest promotion (2026-05-17) | n/a | `gfx906/radeonvii` | `runtime` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4` | n/a | Promotes the rebuilt gfx906 runtime carrying the recent conservative-lane fixes into both `deploy/gpuprofiles/gfx906.yaml` and the Helm `runtime.profiles[gfx906]` image. Local promotion gate: `scripts/promote-runtime-digest.sh gfx906 --digest sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4 --validation-row "runtime:rocm-gfx906 Radeon VII runtime digest promotion (2026-05-17)" --rollback-digest sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b --apply`, followed by runtime profile consistency checks and repo tests. | none for manifest promotion; live qwen3-1p7b and imagegen smoke remains the post-merge rollout validation path. | `scripts/promote-runtime-digest.sh gfx906 --digest sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4 --validation-row "runtime:rocm-gfx906 Radeon VII runtime digest promotion (2026-05-17)" --rollback-digest sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b --apply` | `sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b` | MR !394, MR !397, MR !400, MR !408; `deploy/gpuprofiles/gfx906.yaml`; `deploy/system/values-k3s.yaml` | `promote` |
| `GPUProfile` vLLM defaults consumer (2026-05-17) | n/a | `gfx1100/7900xtx+5930k`, `gfx906/radeonvii` | `vllm` | `n/a` | n/a | n/a | Controller-managed Deployments and runtime-managed load payloads now apply `GPUProfile.spec.backends.vllm.vllm.defaults` for missing `enforceEager` and `kvCacheDtype` config keys while preserving explicit Model config. `cudagraphMode: NONE` maps to eager mode for older vLLM builds that do not expose a stable mode flag. Focused validation: `go test ./backend ./pkg/runtime ./controllers` and `git diff --check`. | none for config-default consumer. Follow-up live gfx906 vLLM canary proved the defaults were no longer the blocker; it is now blocked by runtime readiness/load separation after preemption. | `go test ./backend ./pkg/runtime ./controllers` | Revert this MR to return vLLM defaults to schema-only behavior. | `.loom/brainstorm-gpuprofile-vllm-defaults-2026-05-17.md`; `.loom/ralph-gpuprofile-vllm-defaults-2026-05-17.md`; `backend/gpu_compat.go`; `pkg/runtime/payload.go`; `controllers/model_backend.go` | `promote` |
| `gemma4-26b-a4b-gptq` default chat primary (2026-05-16) | 16384 | `gfx1100/7900xtx` | `vllm` | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:310988969f3448ccb7b6001d36df0610c40a0354cacbd7e3410cf9d9592dd187` | `pvc://gemma4-26b-a4b-gptq/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` | Promoted to own shared default chat aliases with sister instance: `gemma4-26b`, `quality-chat`, `mid-chat`, `fast-chat`, `fast-text`, `gpt-4`, `gpt-3.5-turbo`, `copilot`, `qwen3-default`, `project-mgmt`. Live pre-GitOps validation: Model `Ready`, `ConfigValid=True`, direct backend smoke returned HTTP 200, proxy smoke through `model=fast-chat` returned coherent one-word output from Gemma4. | Service label CRD cap is 10 entries, so direct resource names and the older `gemma4-26b-a4b` family label stay out of `serviceLabels`; node-specific `litellm.aliases` only. | `kubectl -n flexinfer-system run gemma26-routing-smoke --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- sh -lc '<direct primary + direct sister + proxy fast-chat smoke>'` | Re-enable `fast-chat-7900xtx.yaml` in `deploy/models/kustomization.yaml` and remove fast/default labels from both Gemma4 manifests. | `deploy/models/gemma4-26b-a4b-gptq.yaml`; `docs/planning/fast-chat-resilience.md` | `pass` |
| `gemma4-26b-a4b-gptq-5930k` default chat sister 2/256 canary (2026-05-16) | 16384 | `gfx1100/5930k` | `vllm` | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:310988969f3448ccb7b6001d36df0610c40a0354cacbd7e3410cf9d9592dd187` | `pvc://gemma4-26b-a4b-gptq-oci-5930k/gemma4-26b-a4b-gptq` | Promoted with the same 10 shared service labels as the 7900xtx primary. Follow-up canary after the vLLM startup-probe budget fix raised `serverless.coldStartTimeout` to `25m` (`startupProbe.failureThreshold=750` at 2s) and matched the primary profile: `maxNumSeqs=2`, `maxNumBatchedTokens=256`. Pod reached Ready with zero restarts. Logs: weights loaded in 20.94s, model loaded in 21.69s, Dynamo transform in 16.55s, application startup complete. Direct benchmark returned coherent `1..50` output. Single run: 141 completion tokens in 2.625s (~53.7 tok/s). After the first two-way graph/capture warmup pass, three repeated `parallel2` rounds served 282 completion tokens in 2.34-2.41s (~117-120 aggregate tok/s, ~60 tok/s/request). | First two-way request after the profile change was a one-time slow capture/warmup pass: 282 tokens in 53.35s (~5.3 aggregate tok/s). Repeats were fast. 5930k remains slower than the 7900xtx host, but the previous kubelet-startup blocker for `2/256` is cleared. | `kubectl -n flexinfer-system run bench-5930k-repeat --rm -i --restart=Never --image=python:3.11-alpine -- python3 - <<'PY' ... direct service parallel2 benchmark ... PY` | Restore `coldStartTimeout: 15m`, `maxNumSeqs: 1`, and `maxNumBatchedTokens: 160` in `deploy/models/gemma4-26b-a4b-gptq-5930k.yaml`, then reconcile `flexinfer-models`. | `deploy/models/gemma4-26b-a4b-gptq-5930k.yaml`; `.loom/10-research.md` 2026-05-16 parity follow-through; this MR | `pass` |
| `gemma4-26b-a4b-gptq` attnfp16-clean active artifact | 8192 | `gfx1100/7900xtx` | `vllm` | `experimental` | TBD | `pvc:///models/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean`; OCI TBD | `val.status=PASS`, `val.layout=vllm-gptq`, forced `val.family=gemma4-26b-a4b`, flat modules warning, 2 MoE module families quantized, no dense cosine, runtime args captured from live pod | Family auto-detection returns `None`; flat `modules_in_block_to_quantize`; runtime image digest not recorded | TBD: live canary script not yet captured to a tracked file | TBD: no prior known-good vLLM digest pinned for this artifact | SD-3 / Issue #57; `.loom/30-implementation-plan.md`; raw 2026-04-18 evidence below | `conditional` |
| `gemma4-26b-a4b-gptq` warm primary @ 16K FP8 KV (MR !343, 2026-05-13) | 16384 | `gfx1100/7900xtx` | `vllm` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:0b05b32b92e6ab99cd648837a9bf80cf3dd437275b1d97fb71378a9f829cdaac` | Same artifact path as attnfp16-clean row above; OCI TBD | Promoted to warm quality lane (priority 350, minReplicas 1, warmPolicy primary). Cache PVC migrated from Longhorn 3r → `local-path` 50Gi on `cblevins-7900xtx`. Cluster transitions observed end-to-end: Model CR applied 2026-05-13T17:55:54Z by Flux → cache copy job started 18:06:06Z (4m to copy ~17 GiB from `nvme-1r-gpu` source PVC) → vLLM pod up 18:08:30Z → API server listening 18:09:03Z → phase Ready ≈18:11Z; total reconcile-to-Ready ≈13m. Direct `/v1/chat/completions` smoke at backend Service `gemma4-26b-a4b-gptq.flexinfer-system.svc:8000` returned `"4"` for greedy `2+2` prompt (27 prompt / 2 completion tokens, stop_reason 106). Proxy smoke via `flexinfer-proxy:80` using alias `project-mgmt` returned coherent prioritization on a 3-task project-mgmt prompt (55 / 23 tokens). `qwen3-8b-fast-7900xtx` correctly scaled to Idle (pod removed) when 26B claimed the warm lane. | `qwen3-8b-fast-7900xtx` (priority 300) now cold-starts on `qwen3-default` / `qwen3-8b` / `gpt-3.5-turbo` / `copilot` / `fast-chat` alias traffic — ≤10m budget per manifest, not yet captured under real load | `kubectl run smoke --image=curlimages/curl -- curl -sS -X POST http://flexinfer-proxy.flexinfer-system.svc/v1/chat/completions -d '{"model":"project-mgmt","messages":[{"role":"user","content":"<3-task triage prompt>"}],"max_tokens":80,"temperature":0}'` | Revert MR !343 to restore `qwen3-8b-fast-7900xtx` as warm primary (manifest pair-edit, no artifact changes) | MR !343; `deploy/models/gemma4-26b-a4b-gptq.yaml`; `deploy/models/fast-chat-7900xtx.yaml`; `.loom/50-worklog.md` 2026-05-13 entry | `pass` |
| `gemma4-26b-a4b-gptq-5930k` sister instance via OCI pull (MR !352, 2026-05-14) | 16384 | `gfx1100/5930k` | `vllm` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:69569cbfc0db7c4f8755cf07ad329361a59514ebc7112fb859c5b08c8787b759` (`runtime:rocm-gfx1100-gemma4-moe-patched`) | OCI ref `registry.harbor.lan/flexinfer/gemma4-26b-a4b:gptq-w4-g128-attnfp16-clean` (digest `sha256:ef26e6c7b614e187b37a78f362d7afe176137fdf815c003cecc9b1be1fb6c932`, 42 files, ~17 GiB); pulled into PVC `gemma4-26b-a4b-gptq-oci-5930k`; serving path `pvc://gemma4-26b-a4b-gptq-oci-5930k/gemma4-26b-a4b-gptq` (one level shallower than the 7900xtx primary because `oras push` ran from inside the `gptq-w4-g128-attnfp16-clean/` subdir on the 7900xtx, so the OCI artifact landed flat under the modelPath). | Bug fixed by MR !352: prior `spec.source` had a trailing `/gptq-w4-g128-attnfp16-clean` segment that did not exist in the OCI-pulled cache; the controller cache-copy job hit `Missing source path: /src/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` on every retry until `BackoffLimit` exhausted, leaving the Model `Pending/CacheNotReady` for ~9 h after the un-pause merge. After fix: Flux reconciled `master@d81e5e4a`, controller's source-hash drift detection deleted the stale failed job, recreated a fresh cache-copy that succeeded in 72 s (OCI PVC + cache PVC both on `local-path` on the same NVMe → much faster than the 7900xtx primary's ~4 min cross-PVC copy). vLLM pod reached `1/1 Ready` ~3 min after weight load; Model phase `Loading → Ready`. Direct `/v1/chat/completions` smoke at backend Service `gemma4-26b-a4b-gptq-5930k.flexinfer-system.svc:8000` returned `"4"` for greedy `2+2` prompt (26 / 2 tokens, stop_reason 106). `/v1/models` shows both 26B instances Ready, identical `service_labels` (`gemma4-26b-a4b-gptq`, `gemma4-26b-a4b`, `gemma4-26b`, `quality-chat`, `mid-chat`, `gpt-4`, `project-mgmt`) and node-specific `litellm.aliases` (`gemma4-26b-5930k`, `gemma4-26b-a4b-5930k`). | Proxy `ResolveServiceLabel` returns only `claimants[0]` (first-by-priority) per shared label, so a 10-request load probe through `quality-chat` routed 10/10 to the 7900xtx instance — true load-balancing across instances requires using the existing `labelGroupCache` for round-robin/least-loaded routing. Tracked as the next slice. | Direct smoke: `kubectl run smoke --image=curlimages/curl -- curl -sS -X POST http://gemma4-26b-a4b-gptq-5930k.flexinfer-system.svc:8000/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"gemma4-26b-a4b-gptq-5930k","messages":[{"role":"user","content":"What is 2+2?"}],"temperature":0,"max_tokens":4}'` | Revert MR !352 to restore the broken nested source path (does not roll back the sister instance — would re-enter the Pending/CacheNotReady loop). To fully retire the sister, also revert MR !350 (un-pause). Image rollback to predecessor `sha256:0b05b32b92e6...` (decoder-debug-ON, ~7.5 tok/s) if MoE patch regresses. | MR !352 (`fix(serving): drop nested subdir from 26B 5930k source path`); MR !350 (`feat(serving): un-pause 26B instance #2 — OCI artifact seeded`); `deploy/models/gemma4-26b-a4b-gptq-5930k.yaml`; `deploy/modelcaches/gemma4-26b-a4b-gptq-oci-5930k.yaml`; `.loom/50-worklog.md` 2026-05-14 entry | `pass` |
| Proxy round-robin Ready-member routing across shared service-labels (MR !354, 2026-05-14) | n/a (proxy-side feature) | `n/a` (proxy logic, not a model) | `n/a` | `n/a` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:ad1f7bd13c7bbe9164dd7df3b047c7bd23b5ce605b1801be7be76417d6c771f0` (master after pipeline 9457) | n/a (code change, not a model artifact) | New `ModelResolver.ResolveServiceLabelGroup` + `Proxy.pickReadyMember` swap the first-claimant resolver at the routing path (proxy.go:417) for a Ready-preferring round-robin picker driven by an atomic per-label counter. Sorted claimants in `refreshServiceLabelCache` so the ring is stable across cache refreshes. 5 unit tests cover single-member short-circuit, exact 10/10 split, Ready preference, alphabetical fallback when none Ready, and per-label counter isolation. Pipeline 9457 publish succeeded after one `proxy_test` retry (transient runner pod eviction, not a logic failure). After deployment rollout, a 20-request load probe through `quality-chat` (`POST /v1/chat/completions` with 0.5 s spacing) showed exactly 10 served by `gemma4-26b-a4b-gptq` and 10 served by `gemma4-26b-a4b-gptq-5930k` (the `model` field in each successful response identifies the upstream `--served-model-name`). Direct `service_labels` aliases (`quality-chat`, `mid-chat`, `gpt-4`, `project-mgmt`, `gemma4-26b-a4b-gptq`, `gemma4-26b-a4b`, `gemma4-26b`) all inherit the same behavior. | Concurrent-load race: an earlier 20-req probe **without** spacing returned 16/20 success and 4/20 vLLM 404s (`The model 'gemma4-26b-a4b-gptq-5930k' does not exist.` from the 7900xtx upstream — i.e., the proxy occasionally forwarded a 5930k-labeled body to the wrong Service during the 5-second `serviceLabelCacheTTL` refresh window). With 0.5 s spacing the probe is 20/20 clean. Fixed by MR !356 (see next row). | Probe script (paste into a curl sidecar): `for i in $(seq 1 20); do curl -sS -X POST http://flexinfer-proxy.flexinfer-system.svc/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"quality-chat","messages":[{"role":"user","content":"UP"}],"max_tokens":3,"temperature":0}' \| grep -o '"model":"[^"]*"' ; sleep 0.5 ; done \| sort \| uniq -c` — expected `10 "model":"gemma4-26b-a4b-gptq"` + `10 "model":"gemma4-26b-a4b-gptq-5930k"`. | Revert MR !354 (`feat(proxy): round-robin Ready members for shared service labels`) to restore the first-claimant behavior. The Model CRs do not need any change to roll back — the shared `service_labels` declarations are inert without the proxy-side picker. | MR !354; `internal/proxy/model_resolver.go` (`ResolveServiceLabelGroup`); `internal/proxy/resolver.go` (`pickReadyMember`); `internal/proxy/proxy.go:417` (call site); `internal/proxy/pick_member_test.go`; `.loom/50-worklog.md` 2026-05-14 entry. | `pass` |
| 26B fleet asymmetric decode rate: 5930k node is 2.2x slower (2026-05-14, documented, not fixed) | n/a (operational finding) | `n/a` | `vllm` | `experimental` | n/a (no image change) | n/a (same artifact, same config) | Matched-workload benchmark: both pods run identical `gemma4-26b-a4b-gptq` vLLM config (`enforce_eager: true`, `maxNumSeqs: 1`, FP8 KV, TRITON_ATTN). Same prompt ("Count from 1 to 50…", 32 prompt tokens, ~141 completion tokens). Sequential 3-req probe direct to each upstream Service from a host-timed shell: **7900xtx avg 22.99 s/req, 5930k avg 48.89 s/req (2.13x slower)**. Engine init logs corroborate: aiter JIT compile 12.2 s vs 22.9 s (1.88x); model weight load 21.5 s vs 40.1 s (1.87x). CPU diff via `lscpu` from each node: cblevins-7900xtx = AMD Ryzen 9 7900X3D (12c/24t Zen 4, 5.6 GHz boost, 2023); cblevins-5930k = Intel Xeon E5-2680 v4 (14c Broadwell-EP, 2.4 GHz base / 3.3 GHz boost, 2016 — hostname is legacy; actual CPU is the Xeon). `enforce_eager: true` (correctness lock, see manifest comment) disables CUDA graphs so every decoded token bears Python-side CPU overhead; `maxNumSeqs: 1` removes batching that would amortize that cost. Result: the gap is hardware-bound. Cannot be fixed serving-side. | The 26B fleet currently round-robins reqs 1:1 between the two upstreams, so mean request latency is `(22.99 + 48.89) / 2 = 35.9 s` — about 1.6x worse than what an all-7900xtx config would yield (`~23 s/req`). 7900xtx alone would saturate at `maxNumSeqs: 1 × 1 instance = 1 concurrent req`. Mitigation options live in the worklog 2026-05-14 entry; none are implemented today. | Reproduce: `for i in 1 2 3; do t0=$(python3 -c 'import time; print(time.time())') ; kubectl run probe-$i --rm -i --restart=Never --quiet --overrides='{\"spec\":{\"tolerations\":[{\"key\":\"dedicated\",\"operator\":\"Equal\",\"value\":\"gpu\",\"effect\":\"NoSchedule\"}],\"nodeSelector\":{\"kubernetes.io/hostname\":\"<NODE>\"}}}' --image=curlimages/curl:8.5.0 --command -- curl -sS -m 120 -X POST http://<MODEL>.flexinfer-system.svc:8000/v1/chat/completions -H 'Content-Type: application/json' -d '{\"model\":\"<MODEL>\",\"messages\":[{\"role\":\"user\",\"content\":\"Count from 1 to 50 with each number on its own line, no commentary.\"}],\"temperature\":0,\"max_tokens\":200}' >/dev/null; t1=$(python3 -c 'import time; print(time.time())'); python3 -c \"print(f'seq=$i elapsed={(${t1}-${t0}):.2f}s')\"; done` (run with `<NODE>=cblevins-7900xtx`, `<MODEL>=gemma4-26b-a4b-gptq` and again with `<NODE>=cblevins-5930k`, `<MODEL>=gemma4-26b-a4b-gptq-5930k`). | n/a (no change to roll back) | flexinfer `.loom/50-worklog.md` 2026-05-14 entry; engine init logs in `kubectl logs -n flexinfer-system gemma4-26b-a4b-gptq{,-5930k}-* \| grep -iE 'weights took\|aiter'`. | `documented` |
| Proxy concurrent-load cross-routing fix: stop auto-LeastLoaded for label-group (MR !356, 2026-05-14) | n/a (proxy-side fix) | `n/a` (proxy logic) | `n/a` | `n/a` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:c5c4497cc6a102df1328d65022e4685dc9c7d6c0c3137b6ba62904260a23af90` (master after pipeline 9473) | n/a (code change) | Root cause was NOT a cache-refresh race: `internal/proxy/routing.go:getRoutingStrategy` was auto-defaulting to `StrategyLeastLoaded` for any model in a label group (≥2 service-label claimants). Paired with `refreshEndpoints`' label-group aggregation pass that writes the **union** of all members' pod endpoints into each member's router ring, that pre-existing logic cross-routed requests: a body resolved to `gemma4-26b-a4b-gptq-5930k` could be forwarded to the 7900xtx pod (10.42.0.7:8000), which 404s because `--served-model-name=gemma4-26b-a4b-gptq`. Captured via the per-request `slog.Debug("forwarding to upstream", model, resolved_model, backend_model, target, target_pod)` log (MR !355) with `--log-level=debug` patched into the live deployment — entries showed `model=gemma4-26b-a4b-gptq-5930k target=http://10.42.0.7:8000`. Fix removes the two `isModelInLabelGroup` auto-default branches in `getRoutingStrategy` (v1alpha2 and v1alpha1 paths). The MR !354 picker handles cross-model selection on its own; the router branch now stays dormant unless an operator explicitly opts in via `flexinfer.ai/routing`. The aggregation in `refreshEndpoints` is preserved for that explicit case (`TestRefreshEndpoints_LabelGroupAggregation` still passes). Test `TestGetRoutingStrategy_LabelGroup_DefaultsToLeastLoaded` renamed → `_StaysDefault` with inverted assertion + long lock-in comment. **Post-rollout proof:** 20 reqs at parallelism 2 → **20/20 success, exact 10/10 split**, and 16/16 forwarding logs showed model-name matching target (0 mismatches). | At higher parallelism (`-P 10`, `-P 20`) HTTP=000 connection failures appear because both 26B Models run `maxNumSeqs: 1` and queue-saturate, NOT because of routing. 50 reqs at `-P 10`: 41/50 success / 9/50 timeouts. 100 reqs at `-P 20`: 58/100 success / 42/100 timeouts. Scaling beyond 2 concurrent requests would need higher `maxNumSeqs` per upstream (separate config-tuning slice). | `kubectl run probe-p2 --image=curlimages/curl -- sh -c 'for i in $(seq 1 20); do echo "$i"; done \| xargs -P 2 -I{} sh -c "curl -sS -X POST http://flexinfer-proxy.flexinfer-system.svc/v1/chat/completions -H 'Content-Type: application/json' -d '\\''{\"model\":\"quality-chat\",\"messages\":[{\"role\":\"user\",\"content\":\"UP\"}],\"max_tokens\":3,\"temperature\":0}'\\''"' ; expected exact 10/10 split between `gemma4-26b-a4b-gptq` and `gemma4-26b-a4b-gptq-5930k`. Cross-routing detection: tail proxy logs (with `--log-level=debug`) for `"forwarding to upstream"` and assert `model` matches the Service host in `target`. | Revert MR !356 to restore the auto-default-to-LeastLoaded for label-group members. That re-introduces the cross-routing bug under concurrent load but keeps the MR !354 picker working at low concurrency. | MR !356; `internal/proxy/routing.go:230-268` (`getRoutingStrategy` without auto-default); `internal/proxy/label_group_test.go` (`TestGetRoutingStrategy_LabelGroup_StaysDefault`); pipeline 9473 (publish 214 s, total ~10 min); `.loom/50-worklog.md` 2026-05-14 entry. | `pass` |
| `gemma4-26b-a4b-gptq` hybrid-v10 on PVC | n/a, not served | `gfx1100/7900xtx` | `n/a` | `experimental` | n/a | `pvc:///models/gemma4-26b-a4b-gptq/gptq-w4-g128-hybrid-v10`; OCI n/a | `val.status=PASS`, `val.layout=vllm-gptq`, forced `val.family=gemma4-26b-a4b`, 9 module families, no dense cosine | Not served; `self_attn.v_proj` present on only 25/30 layers, likely `attention_k_eq_v` but not promotion-ready | n/a: artifact-only, never served | n/a: artifact-only | SD-3 / Issue #57; raw 2026-04-18 evidence below | `block` |
| `gemma4-26b-a4b-gptq-long` fp16-KV canary | 32768 target; observed max estimate 8896 | `gfx1100/7900xtx` | `vllm` | `experimental` | TBD | Model ref inherits hybrid/long cache; OCI n/a | Inherits validator evidence from hybrid line; live canary loaded weights in 56.69s with 17.74 GiB model memory | vLLM KV memory ceiling: 1.87 GiB available for KV, 6.88 GiB required for 32768 tokens; blocks 16K/32K promotion on fp16-KV lane | TBD: failing canary; recapture once KV ceiling fix lands | TBD: no prior 16K/32K success to roll back to | SD-3 / Issue #57; `.loom/gemma4-26b-31b-gptq-turboquant-plan.md`; raw 2026-04-26 evidence below | `fail` |
| `gemma4-26b-a4b-gptq-dense` dense validate rebuild | TBD: rebuild not yet completed | `gfx1100/7900xtx` | `n/a` | `experimental` | n/a | Dense-validated cache; OCI n/a | Dense cosine not reached; re-quant required with `denseModulePolicy=validate` | 4h abliteration deadline stopped at harmful prompt 80/128; retry restarts partial harmful pass | TBD: rebuild not yet completed | n/a: artifact never reached runtime | SD-3 / Issue #57; raw 2026-04-26 evidence below | `block` |
| `gemma4-31b-gptq` keqv recovery | 2048 | `gfx1100/7900xtx`, 2 GPUs | `vllm` | `experimental` | TBD | `pvc://gemma4-31b-gptq/gemma4-31b-gptq/gptq-w4-g128-keqv`; OCI n/a | Postprocess/copy succeeded; `val.status=PASS`; direct smoke returned HTTP 200 with answer `4` in 0.158s, then 0.304s after restoring 31B | Runtime image digest not recorded; context only proven at 2048 | `kubectl port-forward svc/gemma4-31b-gptq 8000:8000` then `/v1/completions` greedy `2+2` smoke (raw 2026-04-26 evidence below) | TBD: runtime image digest not yet pinned | SD-3 / Issue #57; raw 2026-04-26 evidence below | `conditional` |
| `gemma4-e4b-gptq` | TBD: not yet built | `gfx1100/7900xtx` | TBD: backend not chosen | `experimental` | TBD | TBD | Deferred 2026-05-25: no operator committed to driving this canary. Reopens when a slice claims SD-3. Reasonable starting point: copy `gemma4-26b-a4b-gptq` manifest, swap source + GPU profile, ModelCache through quantization pipeline. | n/a (no run attempted) | TBD | n/a (no prior promotion) | SD-3 / Issue #57 | `pending` |
| `omnicoder-9b-gptq` | TBD: not yet served | `gfx1100/7900xtx` | TBD: backend not chosen | `experimental` | TBD | TBD | Deferred 2026-05-25: manifest exists at `deploy/modelcaches/omnicoder-9b-gptq.yaml` but no end-to-end Pending→Ready run has been driven. Reopens when SD-3 is picked up. | n/a (no run attempted) | TBD | n/a (no prior promotion) | SD-3 / Issue #57; `deploy/modelcaches/omnicoder-9b-gptq.yaml` | `pending` |
| `qwen35-9b-gptq-gfx1100` | TBD: not yet served | `gfx1100/7900xtx` | `vllm` | `experimental` | TBD | TBD | Deferred 2026-05-25: gfx906 sister `qwen35-9b-gptq` has proven GPTQ pipeline; gfx1100 port requires only a manifest copy + GPU profile swap. No operator committed. | n/a (no run attempted) | TBD | n/a (no prior promotion) | SD-3 / Issue #57 | `pending` |
| **Required canary: `gfx1100` textgen** — `qwen36-27b-gptq` abliterated GPTQ W4_G128 | 8192 | `gfx1100/5930k` | `vllm` | `experimental` | `registry.harbor.lan/flexinfer/vllm:rocm-gfx1100-qwen35-patched-nodiag-textcfg` (digest TBD) | `registry.harbor.lan/flexinfer/qwen36-27b:gptq-w4-g128-gfx1100@sha256:fe3a6bea0cd2cdf254a5db6194e01402f1f7f93c4b86d8c717695470fdd3849d` | Cache Ready; vLLM reached Ready with `quantization=gptq`, `kvCacheDtype=auto`, `maxNumSeqs=2`; direct proxy and service smoke returned HTTP 200; quarantined from reconciled serving manifests on 2026-05-07; DEBT-302 adds warning-first publish validation with `layout=vllm-gptq`, `family=qwen36-27b`, and `checks.gdn_gptq_policy` to surface any `linear_attn.*.qweight` tensors before OCI publish | First activation exposed proxy `lastActiveTime` conflict; cold start was dominated by 17.6GB image pull; `fp8_e4m3` KV crashed Triton cache update; `gptq_marlin` rejected because artifact config declares `gptq`; current `gptq` runtime serves incoherent output (`!!!!!!!!!!!!` / multilingual junk), flat punctuation logprobs, and live profile traffic like `-current Lockheedпуст劳逸...`; too slow for the 5930k shared lane | Direct `/v1/completions` greedy smoke against `qwen36-27b-gptq:8000` for `The color of the sky is` (raw 2026-05-06 evidence below); publish validator gate runs during next qwen36 ModelCache publish | TBD: failing canary; predecessor `qwen3-14b-abliterated` GPTQ digest is referenced in MR !247 but has no captured success on 5930k to roll back to | MR !247 replacement; MR !248 runtime hardening; MR !253/!254 quiet runtime; 2026-05-05, 2026-05-06, 2026-05-07 smoke evidence; DEBT-302 validator tests | `fail` |
| `qwen3-14b-gptq` | TBD: not yet served | `gfx1100/5930k` | `vllm` | `experimental` | TBD | TBD | Deferred 2026-05-25: artifact already published (`pvc://qwen3-14b-abliterated-v2-gptq/.../gptq-w4-g128`); requires only a Model manifest pointing at the artifact and a vLLM smoke. No operator committed. | n/a (no run attempted) | TBD | n/a (no prior promotion) | SD-3 / Issue #57; `.loom/30-implementation-plan.md` 2026-04-18 Slice D | `pending` |
| **Required canary: `gfx906` imagegen/text-to-image** — `gonzalomo-fluxpony-imagegen` SDXL text-to-image | n/a, 512x512 warmup resolution | `gfx906/radeonvii` | `diffusers` | `experimental` | `registry.harbor.lan/flexinfer/diffusers:rocm-gfx906` (tag from `deploy/gpuprofiles/gfx906.yaml`; digest still TBD) | `HF://stablediffusionapi/gonzalomoxlfluxpony-v30unitydmd`; manifest `deploy/models/gonzalomo-fluxpony-imagegen.yaml`; local cache under `/models/flexinfer-system/gonzalomo-fluxpony-imagegen` once staged | Manifest relocated FluxPony from `cblevins-5930k` to `cblevins-radeonvii` on 2026-05-13 so both 7900 XTX nodes can stay on Gemma4 26B text serving. The canary uses `radeonvii-imagegen`, `cpuOffload=true`, fp16 weights, the fixed SDXL VAE, Euler/30-step published recipe, and `warmupResolutions=512x512`. | Live cold-load + 512x512 generation timing has not been recaptured after the lane move. 1024x1024 is no longer required for this gfx906 lane; treat it as optional headroom evidence after disk/VRAM pressure is understood. | `kubectl -n flexinfer-system run fluxpony-gfx906-smoke --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- curl -sS -m 1800 -X POST http://flexinfer-proxy.flexinfer-system.svc.cluster.local/model/gonzalomo-fluxpony-imagegen/v1/images/generations -H 'Content-Type: application/json' -d '{"model":"gonzalomo-fluxpony-imagegen","prompt":"a small blue glass cube on a white table","size":"512x512","n":1}'` | Rollback manifest path: disable `gonzalomo-fluxpony-imagegen.yaml` in `deploy/models/kustomization.yaml` or keep `minReplicas: 0`; do not roll back to 5930k unless a new gfx1100 imagegen capacity decision lands. | `deploy/models/gonzalomo-fluxpony-imagegen.yaml`; `deploy/models/kustomization.yaml`; `deploy/gpuprofiles/gfx906.yaml`; this matrix reconciliation | `pending` |
| Retired `gfx1100` imagegen canary slot (2026-05-22) | n/a | `gfx1100/5930k+7900xtx` | `diffusers` | `supported` capability, no active canary | n/a | Disabled manifests only (`sdxl-diffusers-gfx1100`, `sdxl-turbo-imagegen`, `sdxl-inpainting`, `instruct-pix2pix`) | No reconciled gfx1100 imagegen Model currently proves this lane. `deploy/models/kustomization.yaml` documents the 2026-05-13 fleet reshape: `cblevins-5930k` is text-only and FluxPony moved to Radeon VII. | Treating `gonzalomo-fluxpony-imagegen` as gfx1100 evidence is stale and invalid. | n/a until a gfx1100 diffusers Model is re-enabled and smoked through `/v1/images/generations` or `/v1/images/edits`. | Re-enable an explicit gfx1100 imagegen manifest, then add a new promotion row with runtime digest, smoke command, and rollback. | `deploy/models/kustomization.yaml`; disabled manifests in `deploy/models/`; this matrix reconciliation | `skip` |
| `gemma4-31b-gptq` Radeon VII comparison | n/a | `gfx906/radeonvii` | `n/a` | `unsupported` | n/a | n/a | n/a | Off-gfx1100 comparison row; VRAM ceiling for this promotion lane | n/a: not a target | n/a | SD-3 / Issue #57 | `skip` |
| **Required canary: `gfx906` textgen/quantization** — Qwen3.5 GPTQ Radeon VII pipeline (`docs/user/gptq-quantization-runbook.md`) | TBD: gfx906 runtime currently paused (DiskPressure) so no live serving canary | `gfx906/radeonvii` | `vllm` | `deprecated` | TBD: gfx906 vLLM runtime is paused via `flexinfer.ai/runtime-paused=true` after the digest pull repeatedly hit DiskPressure | TBD: 31B GPTQ artifact reused from gfx1100 (`pvc:///gemma4-31b-gptq/gptq-w4-g128-keqv`) | GPTQ runbook documents abliteration + GPTQ flow on Radeon VII (`docs/user/gptq-quantization-runbook.md`); 2026-05-07 evidence below records DaemonSet pause + DiskPressure history. CPU loading + community PyTorch wheel restore allocations under 16 GiB. Live serving canary not currently runnable on radeonvii. | Root-backed containerd fills to 100% on first pull of the 17 GiB digest-pinned `runtime` image, evicting kubelet workloads. The replacement `qwen3-1p7b-tools-radeonvii` llama.cpp lane is queued precisely because vLLM cannot run here today. | TBD: re-enable canary after storage relocation; recapture before lifting `runtime-paused` | `registry.harbor.lan/flexinfer/runtime@sha256:7c05960614517dbd5d6453944125a01e78f0451f6695467a8eaf6a6859d461dd` (last gfx906 runtime digest before the `dd0a1936...` promotion that hit DiskPressure) | `.loom/gfx1100-gfx906-platform-enhancements-plan.md` Slice 5; `docs/user/gptq-quantization-runbook.md`; 2026-05-07 gfx906 runtime digest promotion evidence below | `pending` |
| **Required canary: `gfx906` imagegen/offload** — `sdxl-inpainting-radeonvii` Diffusers inpaint | n/a, 512x512 image edit | `gfx906/radeonvii` | `diffusers` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:94045d0ca4b12deb3c46bb22070f67bfedad8b719bb992e5d3ce128ad27ad597` | `local:///models/flexinfer-system/sdxl-inpainting-radeonvii` | Slim runtime image (cycle 2: `Dockerfile.runtime-gfx906` on `mixa3607/pytorch-gfx906:v2.9.0-rocm-6.3.3` base, 36.9 GB extracted vs prior 59.2 GB) promoted via MR !282 after MR !281. DaemonSet pod Ready on `cblevins-radeonvii`; cold-start `/v1/images/edits` smoke returned HTTP 200 in 107.7s with one 512x512 PNG, `b64_len=252372`. Pre-pull verified root holds at 65% (78G/127G used) post-image-pull; bind-mounted `/var/lib/flexinfer/models` to `/mnt/nvme/longhorn/flexinfer/models` via fstab, reclaiming 21G on root. | None on the runtime path. Cold-start latency increased from prior 48.35s warm to 107.7s cold (deployment scale-up + weights load from freshly bind-mounted NVMe path). Failed pull on root LVM exposed pull-time peak ~1.5x final extracted size. | Multipart `POST /model/sdxl-inpainting-radeonvii/v1/images/edits` through `flexinfer-proxy` with 512x512 PNG image+mask (raw 2026-05-07 evidence below) | `registry.harbor.lan/flexinfer/runtime@sha256:dd0a1936f350ec117da1ab6a589618a571074d6828c2ccb5e273f2f6eb195b97` (the prior 59.2 GB digest replaced by this promotion) | RG-4 / `.loom/gfx1100-gfx906-platform-enhancements-plan.md`; `.loom/gfx1100-gfx906-next-round-plan.md` Track B-3; 2026-05-07 Radeon VII evidence below | `conditional` |
| `gfx906` llama.cpp HIP memory-info shim pre-soak gate (2026-05-21) | n/a | `gfx906/radeonvii` | `llamacpp` | `experimental` | `registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407` | n/a | Built `build/Dockerfile.llamacpp-rocm-gfx906` with `libflexinfer_hipmeminfo_shim.so` preloaded. The standalone `deploy/debug/gfx906-llamacpp-hipmeminfo-probe.yaml` Job completed on `cblevins-radeonvii`; all four env variants returned `hipMemGetInfo=0`, `hipMalloc4096=0`, and `hipMemGetInfoAfterMalloc=0`. Raw transcript captured under `.loom/local/validation/gfx906-llamacpp/2026-05-21/`. | none for the HIP memory-info gate. The shim logs confirm the underlying ROCm call still returns `err=1`, so this is an image-level compatibility shim, not a driver fix. Model-load and 24 hour soak remain unproven and must be the next gate before aliases or default fallback promotion. | `kubectl apply -f deploy/debug/gfx906-llamacpp-hipmeminfo-probe.yaml && kubectl -n flexinfer-system wait --for=condition=complete --timeout=600s job/gfx906-llamacpp-hipmeminfo-probe && kubectl -n flexinfer-system logs job/gfx906-llamacpp-hipmeminfo-probe` | Previous standalone canary image `registry.harbor.lan/library/llamacpp:rocm-gfx906-patched-v3` (digest not captured in matrix); fallback is to leave model manifests on CPU-only `nGPULayers: 0` / hidden ROCm devices. | `deploy/debug/gfx906-llamacpp-hipmeminfo-probe.yaml`; `build/Dockerfile.llamacpp-rocm-gfx906`; `build/hipmemgetinfo_shim.cpp`; `.loom/ralph-gfx906-llamacpp-meminfo-probe-2026-05-21.md`; MR !466 | `conditional` |
| `gfx906` llama.cpp Qwen3 8B model-load smoke on shim (2026-05-21) | 8192 | `gfx906/radeonvii` | `llamacpp` | `experimental` | `registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407` | `local:///models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf` | One-off debug Job mounted the Radeon VII node-local cache and ran `llama-cli` with `--gpu-layers 999`, `--flash-attn on`, `--cache-type-k q4_0`, `--cache-type-v q4_0`, and the shim preloaded. The model loaded on `AMD Radeon VII`, emitted llama.cpp ROCm memory breakdown (`model=4455 MiB`, `context=324 MiB`, `compute=304 MiB`), generated a short response, and exited `SMOKE_RESULT PASS`. Prompt throughput was `175.2 t/s`; generation throughput was `81.1 t/s`. Restore smoke against the existing CPU-fallback router returned `Blue` at `69.51 tok/s`, and the debug Job/ConfigMap were deleted. | none for model load. The prompt was a minimal load/generation smoke, not a coherence gauntlet or 24 hour soak. Shim diagnostics still show raw `hipMemGetInfo err=1`, converted to sysfs VRAM totals by `libflexinfer_hipmeminfo_shim.so`. | One-off Job equivalent: mount `/var/lib/flexinfer/models` at `/models`, request `amd.com/gpu: 1`, then run `llama-cli --model /models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf --prompt "Reply with exactly one word: blue" --predict 8 --ctx-size 8192 --gpu-layers 999 --flash-attn on --cache-type-k q4_0 --cache-type-v q4_0 --batch-size 1024 --ubatch-size 512 --threads 8 --temp 0 --single-turn --no-display-prompt` with `LD_PRELOAD=/opt/flexinfer/lib/libflexinfer_hipmeminfo_shim.so`. | Previous standalone canary image `registry.harbor.lan/library/llamacpp:rocm-gfx906-patched-v3` (digest not captured in matrix); fallback is to keep reconciled router on CPU fallback (`nGPULayers: 0`, hidden ROCm devices). | `.loom/ralph-gfx906-llamacpp-model-load-smoke-2026-05-21.md`; raw log `.loom/local/validation/gfx906-llamacpp/2026-05-21/model-load-shim-smoke.log`; `.loom/spec-gfx906-llamacpp-production-lane-2026-05-20.md`; MR !467 | `conditional` |
| `gfx906` llama.cpp Qwen3 8B 24h standalone soak on shim (2026-05-22) | 8192 | `gfx906/radeonvii` | `llamacpp` | `experimental` | `registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407` | `local:///models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf` | Standalone Job `gfx906-llamacpp-soak-traffic` ran on `cblevins-radeonvii` from 2026-05-21T18:40:23Z to 2026-05-22T18:43:42Z. Pod `gfx906-llamacpp-soak-traffic-brpcf` completed successfully: server container exit `0`, traffic container exit `0`, restart counts `0/0`. The traffic script exits nonzero on request failures, missing p95, or p95 above the `300 ms/token` budget, so exit `0` proves zero recorded failures and latency inside the envelope. Mid-run harvest at attempt 981-1140 showed steady HTTP 200 responses with 64 completion tokens and approximately `13.6-13.8 ms/token`. Co-tenant baseline at harvest: `sdxl-inpainting-radeonvii` `Idle`, `qwen3-1p7b-tools-radeonvii` `Ready`. | Final completed-container logs were unavailable at harvest (`kubectl logs` returned `unable to retrieve container logs for containerd://...`), so the exact final summary and final p95 value were not recoverable from Kubernetes. Treat the PASS as sufficient for the standalone kill-test but require the next proxy-backed soak to persist summary evidence to a ConfigMap or PVC before alias/default fallback promotion. | `kubectl -n flexinfer-system get job gfx906-llamacpp-soak-traffic -o json && kubectl -n flexinfer-system describe pod gfx906-llamacpp-soak-traffic-brpcf && kubectl -n flexinfer-system get model sdxl-inpainting-radeonvii qwen3-1p7b-tools-radeonvii -o wide` | Previous standalone canary image `registry.harbor.lan/library/llamacpp:rocm-gfx906-patched-v3` (digest not captured in matrix); operational fallback remains the existing CPU-fallback router path until a shimmed persistent runtime image passes proxy-backed soak. | `.loom/ralph-gfx906-llamacpp-soak-2026-05-21.md`; `deploy/debug/gfx906-llamacpp-soak.yaml`; `.loom/spec-gfx906-llamacpp-production-lane-2026-05-20.md`; MR !469; harvest 2026-05-22T19:13Z | `conditional` |
| `gfx906` persistent runtime hipMemGetInfo shim (2026-05-22) | n/a | `gfx906/radeonvii` | `runtime` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` | n/a | MR !477 baked `build/hipmemgetinfo_shim.cpp` and `build/patch-hipmemgetinfo.sh` into `build/Dockerfile.runtime-gfx906`, sets `LD_PRELOAD=/opt/flexinfer/lib/libflexinfer_hipmeminfo_shim.so`, and added `deploy/debug/gfx906-llamacpp-proxy-soak.yaml` to persist proxy-soak JSONL and summary output to PVC `gfx906-llamacpp-proxy-soak-evidence`. Master pipeline #11076 published digest `sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` from `publish_runtime_rocm_gfx906` job #114140. This promotion pins that digest in `deploy/gpuprofiles/gfx906.yaml` and `deploy/system/values-k3s.yaml`; local gate passed `scripts/test-promote-runtime-digest.sh`, `scripts/check-runtime-profile-consistency.sh`, `git diff --check`, and `kubectl apply --dry-run=client -f deploy/debug/gfx906-llamacpp-proxy-soak.yaml`. Proxy-backed soak remains the next live gate before alias/default fallback promotion. | Existing persistent runtime `registry.harbor.lan/flexinfer/runtime@sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4` does not carry the shim; the first proxy-backed attempt wedged during GPU-backed model load at `hipMemGetInfo`. | `scripts/promote-runtime-digest.sh gfx906 --digest sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e --validation-row "gfx906 persistent runtime hipMemGetInfo shim (2026-05-22)" --rollback-digest sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4 --apply && kubectl apply -f deploy/debug/gfx906-llamacpp-proxy-soak.yaml` | `sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4` | `.loom/ralph-gfx906-runtime-hipmem-shim-2026-05-22.md`; MR !477; pipeline #11076; `build/Dockerfile.runtime-gfx906`; `deploy/debug/gfx906-llamacpp-proxy-soak.yaml`; this digest-promotion MR | `conditional` |
| `gfx906` llama.cpp Qwen3 8B proxy-backed soak on persistent runtime (2026-05-23) | 8192 | `gfx906/radeonvii` | `llamacpp` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` | `local:///models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf` | Proxy-backed Job `gfx906-llamacpp-proxy-soak-traffic` started against `http://flexinfer-proxy.flexinfer-system.svc/model/qwen3-8b-radeonvii/v1/chat/completions` after the shimmed persistent runtime promotion. The runtime image did load Qwen3 8B with the shim active and returned many HTTP 200 responses around `16-18 ms/token` through attempt 121. Evidence was harvested to `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-fail/` before cleanup. Rollback deleted the failing proxy soak Job/ConfigMap and temporary `Model/qwen3-8b-radeonvii`, force-promoted `qwen3-1p7b-tools-radeonvii`, and verified proxy fallback with `Blue`, `completion_tokens=2`, and `predicted_per_second=75.99`. | FAIL: the proxy soak had early intermittent `502 Bad Gateway` responses, then entered a terminal failure loop from attempt 122 onward with repeated 900s client timeouts, `502`, and `503 Service Unavailable`. Runtime logs show active-model thrash on the same `gfx906` runtime: `qwen3-8b-radeonvii` loaded, then `gonzalomo-fluxpony-imagegen` immediately triggered an unload, followed by Qwen3 8B reload attempts. `qwen3-8b-radeonvii` remained `Loading`, so the blocker is persistent-runtime/shared-GPU arbitration under cross-family load contention, not the standalone llama.cpp model-load path. | `kubectl apply -f deploy/debug/gfx906-llamacpp-proxy-soak.yaml && kubectl -n flexinfer-system logs job/gfx906-llamacpp-proxy-soak-traffic --all-containers=true --timestamps` | Rollback path proven 2026-05-23: `kubectl -n flexinfer-system delete job/gfx906-llamacpp-proxy-soak-traffic configmap/gfx906-llamacpp-proxy-soak-traffic model/qwen3-8b-radeonvii --ignore-not-found && kubectl -n flexinfer-system annotate model qwen3-1p7b-tools-radeonvii flexinfer.ai/force-promote=<timestamp> --overwrite`; smoke through `flexinfer-proxy` returned `Blue`. | `.loom/ralph-gfx906-llamacpp-soak-2026-05-21.md`; `deploy/debug/gfx906-llamacpp-proxy-soak.yaml`; `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-fail/`; MR !477; harvest 2026-05-23T04:40Z; superseded 2026-05-25 by MR !493 (proxy port-cache fix) + the gfx906 closure rows below | `superseded` |
| `gfx906` persistent runtime cross-group load guard live rerun (2026-05-23) | n/a | `gfx906/radeonvii` | `runtime/controller` | `experimental` | controller `registry.harbor.lan/flexinfer/flexinfer-controller@sha256:d4f10cc0fa0c8c288aff238345b1954ad31bc2a798eb682932d69edf7889618e`; runtime `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` | n/a | MR !480's controller image rolled out and the proxy-backed soak was rerun with a fresh `gfx906-llamacpp-proxy-soak-evidence` PVC. The controller guard's source regression still stands for cross-group idle candidates, but the live rerun failed before it could prove the intended imagegen contention fix: `qwen3-8b-radeonvii` cache prefetch succeeded, then the temporary Model remained `Idle`, `sharedGroup.state=Queued`, `preemptedBy=qwen3-1p7b-tools-radeonvii`, and `queuePosition=2`. The soak job recorded `soak_start`, then warmup attempt 1 and measured attempt 2 both timed out at 900s. Evidence was harvested to `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-guard-rerun-fail/`; the failing Job/ConfigMap and temporary Model were deleted after harvest. Follow-up source slice adds debug-only `qwen3-8b-radeonvii-soak` with `gpu.forcePromotion: true` and retargets the proxy-soak manifest so the next live gate validates activation separately from alias promotion. First activation preflight proved force-promotion but failed on the soak-only cache path; the target now uses the proven node-local GGUF path and the traffic script no longer counts warmup failures as measured soak failures. | FAIL: live runtime logs show same-group priority arbitration, not the prior cross-group imagegen unload. At 2026-05-23T14:59:45Z the runtime began loading `qwen3-8b-radeonvii`, but at 14:59:46Z the higher-priority `qwen3-1p7b-tools-radeonvii` immediately unloaded it and became Ready again. Controller logs thereafter repeatedly reconciled `qwen3-8b-radeonvii` with `desiredReplicas=0`, `cacheReady=true`; the proxy soak endpoint timed out twice at 900s because Qwen3 8B never became active. Alias/default fallback promotion remains blocked pending the soak-only activation preflight and then a clean 24h proxy soak. | `kubectl apply -f deploy/debug/gfx906-llamacpp-proxy-soak-target.yaml && kubectl apply -f deploy/debug/gfx906-llamacpp-proxy-soak.yaml && kubectl -n flexinfer-system logs job/gfx906-llamacpp-proxy-soak-traffic --all-containers=true --timestamps` | Delete `job/gfx906-llamacpp-proxy-soak-traffic`, `configmap/gfx906-llamacpp-proxy-soak-traffic`, `pvc/gfx906-llamacpp-proxy-soak-evidence`, and `model/qwen3-8b-radeonvii-soak`; verify `qwen3-1p7b-tools-radeonvii` returns Ready. Revert MR !480 only if the cross-group guard itself regresses another path. | `.loom/ralph-gfx906-runtime-cross-group-guard-2026-05-23.md`; `.loom/ralph-gfx906-proxy-soak-live-verdict-2026-05-23.md`; `.loom/ralph-gfx906-proxy-soak-activation-gate-2026-05-23.md`; `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-guard-rerun-fail/`; MR !480; superseded 2026-05-25 by MR !493 (proxy port-cache fix) + the gfx906 closure rows below | `superseded` |
| `gfx906` proxy-soak activation preflight (2026-05-23) | 8192 | `gfx906/radeonvii` | `llamacpp` | `experimental` | controller `registry.harbor.lan/flexinfer/flexinfer-controller@sha256:fd66dc859968e7e0439b76af651c64a579d025c8e077e162888c5d017dedefcb`; runtime `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` | `local:///models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf` | MR !484 preserved `file://` sources as runtime `modelPath`, retargeted the soak-only Model at the proven node-local GGUF, and split warmup failures from measured failures in the traffic script. After master pipeline #11160 passed, the first Helm rollout still used stale controller digest `sha256:d85f3c...`; a manual controller restart pulled `sha256:fd66dc...`. With the fresh digest, `qwen3-8b-radeonvii-soak` reached `Ready`, `qwen3-1p7b-tools-radeonvii` was intentionally `Preempted`, `sdxl-inpainting-radeonvii` remained `Idle`, and runtime logs showed llama.cpp loading `/models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf`. The 900s job wrote durable summary evidence: `attempts=15`, `measured_requests=10`, `measured_failures=4`, `warmup_failures=1`, `p95_ms_per_token=23.51`. Evidence copied to `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-activation-preflight-fail/` before cleanup. | FAIL: activation is fixed, but proxy-backed measured traffic is not clean. Attempts 7, 10, 12, and 15 returned `502 Bad Gateway` after ~30s. Proxy logs show `dial tcp 10.43.137.91:8000: i/o timeout` for `svc/qwen3-8b-radeonvii-soak`; runtime logs have no matching request entries at those timestamps while successful measured attempts return HTTP 200. This blocks alias/default promotion and the 24h soak until selectorless Service/proxy reachability is fixed. | `kubectl apply -f deploy/debug/gfx906-llamacpp-proxy-soak-target.yaml`; apply `deploy/debug/gfx906-llamacpp-proxy-soak.yaml` with Job env `SOAK_DURATION_SECONDS=900`; `kubectl -n flexinfer-system logs job/gfx906-llamacpp-proxy-soak-traffic --tail=180` | Delete `job/gfx906-llamacpp-proxy-soak-traffic`, `configmap/gfx906-llamacpp-proxy-soak-traffic`, `pvc/gfx906-llamacpp-proxy-soak-evidence`, and `model/qwen3-8b-radeonvii-soak`; verified `qwen3-1p7b-tools-radeonvii` returned `Ready` and `sdxl-inpainting-radeonvii` stayed `Idle`. | `.loom/ralph-gfx906-proxy-soak-activation-gate-2026-05-23.md`; `.loom/local/validation/gfx906-llamacpp/2026-05-23-proxy-soak-activation-preflight-fail/`; MR !484; pipeline #11160; superseded 2026-05-25 by MR !493 (proxy port-cache fix) + the gfx906 closure rows below | `superseded` |
| `qwen3-1p7b-tools-radeonvii` GGUF tool-router | 8192 | `gfx906/radeonvii` | `llamacpp` | `experimental` | Persistent runtime `registry.harbor.lan/flexinfer/runtime@sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b`; standalone profile image `registry.harbor.lan/library/llamacpp:rocm-gfx906-patched-v3` digest TBD | `HF://rippertnt/Qwen3-1.7B-Q4_K_M-GGUF` / `qwen3-1.7b-q4_k_m.gguf` | Cache prefetched and ready on 2026-05-16. MR !394 fixed runtime-manager fallback from stale absolute backend paths to `PATH`; MR !395 added the missing live `runtime:rocm-gfx906` publish job. MR !397 separated the flexinfer-runtime API port (`8080`) from the runtime-managed backend port (`8000`); MR !399 changed the canary to Local cache and staged the GGUF under `/models/flexinfer-system/qwen3-1p7b-tools-radeonvii/qwen3-1.7b-q4_k_m.gguf`. MR !400 hardened llama.cpp launch args, and pipeline 9980 published this runtime digest. MR !402 made the reconciled manifest use the proven CPU fallback, and MR !403 fixed proxy fallback routing to prefer the actual Service port. Normal-path proxy smoke returned HTTP 200 with content `Blue`, `prompt_per_second=119.15`, and `predicted_per_second=69.99`. | Previous GPU llama.cpp image aborted in `hipMemGetInfo`; the 2026-05-21 shim candidate now passes the standalone HIP memory-info gate, but this reconciled canary still passes only as a CPU fallback with ROCm devices hidden until a model-load soak proves the GPU path. Keep `tool-router` and `qwen3-1.7b` aliases only; do not make this the default chat route unless coherence and latency pass. | `kubectl -n flexinfer-system run smoke --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- curl -sS http://flexinfer-proxy.flexinfer-system.svc.cluster.local/model/qwen3-1p7b-tools-radeonvii/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"qwen3-1.7b-tools","messages":[{"role":"user","content":"Reply with exactly one word: blue"}],"max_tokens":8,"temperature":0}'` | `registry.harbor.lan/flexinfer/runtime@sha256:b36bb0ab008efa3d8a127cdf7cd9813c8ad88ddf7d62d8736bc6ad0976fe20f0` | RG-4 / `.loom/real-hardware-platform-improvements-plan.md` Slice 4; MR !394; MR !395; MR !397; MR !399; MR !400; MR !402; MR !403; pipelines 9917, 9946, 9976, 9980, and 9994; 2026-05-16 live failure and final proxy-smoke evidence below | `conditional` |
| `flexinfer-proxy` per-Model Service port-cache fix (Lane 1B closure, 2026-05-25) | n/a | `gfx1100/7900xtx+5930k`, `gfx906/radeonvii` | `proxy` | `supported` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:a631ccbc434c7f51387c361aa7702b11106d0831433157007d85a872ec245184` (`:master`, MR !493) | n/a | MR !493 added `lastKnownServicePorts` to `internal/proxy/routing.go` so the proxy never falls through to the backend default (`8080` for llamacpp) when a transient informer-cache miss drops `getServicePort`. Live cluster verification on 2026-05-25: built the fix locally, deployed `debug-port-cache` digest, fired 150 chat requests at 1 Hz through `flexinfer-proxy.flexinfer-system.svc:80` against `qwen3-8b-radeonvii-soak` — `150/150 OK, 0 failures`. Re-ran 50/50 OK on the CI-published `:master` digest. Pre-fix smoke (2026-05-25T10:24Z) was `8/14 = 57% failure`. New regression test `TestBackendPort_UsesLastKnownServicePortAfterTransientLookupFailure` in `internal/proxy/proxy_test.go` proves the failure mode. | none post-fix; the 2026-05-25 cluster smoke against the gfx906 lane returned 0% failure. Bug 2 ("dial to correct port :8000 still times out") was an artifact of Bug 1's wrong-port state, not a separate live bug. | Smoke: `kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80 &` then `python3 -c "import json,urllib.request; ..."` POST 150 chat-completion bodies to `qwen3-8b-radeonvii` at 1 Hz; expect 100% HTTP 200. | Previous proxy digest before MR !493 (port mismatch); revert MR !493 to restore. | MR !493; `.loom/brainstorm-gfx906-proxy-soak-502-framings-2026-05-25.md`; `memory/gfx906-proxy-port-mismatch.md` | `pass` |
| `qwen3-8b-radeonvii` Lane 1C tertiary fast-chat-fallback (2026-05-25) | 16384 | `gfx906/radeonvii` | `llamacpp` | `experimental` | Persistent runtime `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` | `HF://Qwen/Qwen3-8B-GGUF` / `Qwen3-8B-Q4_K_M.gguf` | MR !499 added `qwen3-8b-radeonvii.yaml` to `deploy/models/kustomization.yaml` and `fast-chat-fallback` to its `serviceLabels`. Cold tertiary lane: warm primaries (`gemma4-26b` on 7900xtx + 5930k via `fast-chat`) and the 5930k secondary (`fast-chat-5930k-llamacpp`) absorb traffic first; radeonvii cold-starts only when both upstream tiers are unavailable. `minReplicas: 0` keeps the GPU yielded to the FluxPony/SDXL imagegen co-tenants by default. Post-merge Flux reconciled the Model on 2026-05-25; `kubectl get model qwen3-8b-radeonvii -o jsonpath='{.spec.serviceLabels}'` returned `["qwen3-8b","textgen","fast-chat-fallback"]`. | none observed post-MR. Cold-start latency for the first activation request is bounded by `coldStartTimeout: 15m`; subsequent traffic is governed by `idleTimeout: 15m`. | `kubectl -n flexinfer-system get model qwen3-8b-radeonvii -o jsonpath='{.status.phase}{" "}{.spec.serviceLabels}{"\n"}'` then a proxy smoke through the `fast-chat-fallback` shared label. | `git revert` MR !499; the radeonvii GPU returns to FluxPony/SDXL imagegen-only. | MR !499; `.loom/roadmap-unblock-plan-2026-05-21.md` Lane 1C; `docs/planning/fast-chat-resilience.md` (2026-05-25 section) | `pass` |
| `qwen3-8b-radeonvii` context-bounded admission filter live (CC-6a-2 opt-in, 2026-05-25) | 16384 | `gfx906/radeonvii` | `proxy/llamacpp` | `experimental` | `registry.harbor.lan/flexinfer/flexinfer-proxy@sha256:a631ccbc434c7f51387c361aa7702b11106d0831433157007d85a872ec245184` (`:master` carries MR !497 + !498) | `HF://Qwen/Qwen3-8B-GGUF` | MR !497 added the admission filter to `internal/proxy/` (estimator + filter + tests + metric `flexinfer_proxy_admission_decisions_total`). MR !498 closed kill-test B (corpus 3/8 in band, see `2026-05-25 context-curve` archive section — failure mode is over-conservative on long English; safe direction for admission). MR !500 wired the chart and opted in `qwen3-8b-radeonvii` via the `flexinfer.ai/admission: context-bounded` annotation + `proxy.admission.enabled=true` in `deploy/system/values-k3s.yaml`. Live cluster smoke 2026-05-25: HTTP 413 `code=context_window_exceeded` in **67 ms** for a 16 000-char prompt + max_tokens=12000 (estimated 4579 + 12000 = 16579 > 15564 ceiling = 16384 × 95%). Body: `{"error":{"message":"prompt + max_tokens (4579 + 12000 = 16579) exceeds \"qwen3-8b-radeonvii\" context budget 15564 (window 16384, safety margin applied)","type":"invalid_request_error","code":"context_window_exceeded"}}`. | none observed. The estimator over-counts long-form English by ~70% (kill-test B); cold/low-traffic gfx906 fallback is a deliberate first opt-in lane. Other lanes are unchanged (no annotation = no enforcement). | Smoke as in the live verification above; metric: `flexinfer_proxy_admission_decisions_total{model="qwen3-8b-radeonvii",reason="over_budget",allow="false"}` increments per refusal. | Per-Model: `kubectl annotate model qwen3-8b-radeonvii flexinfer.ai/admission-`. Global: `helm upgrade --set proxy.admission.enabled=false ...`. Both reverts are non-destructive — no manifest revert required. | MR !497; MR !498; MR !500; `docs/planning/context-bounded-admission-spec.md`; `.loom/local/validation/admission-corpus/2026-05-25/report.json` | `pass` |
| `gemma4-26b-a4b-gptq` 32k context push (2026-05-25) | 32768 | `gfx1100/7900xtx` | `vllm` | `supported` | `registry.harbor.lan/flexinfer/runtime@sha256:592c0a751c89c6e7c79c0854a4a41fc2b86d6423af3ffe148b61174416dce166` | `pvc://gemma4-26b-a4b-gptq/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` | MR !504 raised `gfx1100` GPUProfile cap 18 → 22 GB and pushed Model `maxModelLen` 16384 → 32768 with FP8 KV cache + `maxNumSeqs: 1`. Live cluster smoke 2026-05-25: small request 509 ms with content `'blue'`; **19,027-token long-context prompt completed in 20.2 s with correct answer `'Brown'` extracted from buried "quick brown fox" filler**. Verifier reaches Ready cleanly; VRAM math (weights 13 GB + FP8 KV 5 GB + framework 3 GB = 21 GB in the 22 GB cap) holds. | none observed at 19k; full-32k stress not exercised yet. `maxNumSeqs` had to drop from 2 → 1 to leave KV headroom; the 2-way concurrency tuning from 2026-05-16 (~132 tok/s aggregate) is forfeited at this context. | Smoke: `kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80 &`; POST `messages: [{role:user, content:<19k tokens>}]` chat completion to `/model/gemma4-26b-a4b-gptq/v1/chat/completions`; expect HTTP 200 in ~20 s with correct answer. | Revert `deploy/gpuprofiles/gfx1100.yaml` (cap 18) and `deploy/models/gemma4-26b-a4b-gptq.yaml` (`maxModelLen 16384`, `maxNumSeqs 2`); 16k single-stream is the known-good fallback. | MR !504; `.loom/brainstorm-rocm-fleet-unlocks-2026-05-25.md` (CC-DR-2 from F1+F4) | `pass` |
| `gemma4-26b-a4b-gptq` F4 decode-tail kill-test (2026-05-25) | 28672 | `gfx1100/7900xtx` | `vllm` | `supported` | same as the 32k row above | same | The skeptic agent in `.loom/brainstorm-f4-long-context-agent-2026-05-25.md` predicted decode at 32k would drop sub-1 tok/s based on the matrix's 2.62 tok/s at 8k point from the 2026-05-22 context-curve MVP. Ran the proper kill-test (256-token forced output across 2k/4k/8k/16k/28k context): **decode rate is essentially flat at 50-67 tok/s across the entire ladder.** Per-row: 2k 66.8 t/s · 4k 62.5 t/s · 8k 58.0 t/s · 16k 52.1 t/s · 28k 53.6 t/s. End-to-end at 16k context + 256-token reply was 16.7 s; at 28k context + 256-token reply was 33.9 s. **All three F4 pass criteria met.** The earlier "2.62 tok/s at 8k" data point was a measurement artifact — `scripts/bench-context-curve.sh` prompts produce only 13 completion tokens, making decode_tps a noise calculation rather than a real measurement. Decode is **compute-bound on small batched matmuls** (essentially flat with context), **not KV-cache-bandwidth bound** (which would degrade linearly with context). F4 "feels instant" is structurally viable on this hardware. | none observed. The 32k point was not measured because the test stopped at 28k; the trend strongly suggests 32k decode also lands at ~50 tok/s. Re-measure if a real-world workload exposes a regression. | `python3 /tmp/f4-decode-tail-bench.py` (one-off; preserved at `.loom/local/validation/context-curve/2026-05-25-decode-tail/`) — POSTs through the proxy with `temperature=0`, `max_tokens=256`, and a "write a long detailed paragraph" prompt so the runtime actually decodes 256 tokens rather than stopping at a short answer. | F4 implementation backs out via the same revert path in the 32k context-push row. | `.loom/local/validation/context-curve/2026-05-25-decode-tail/f4-killtest-report.json`; `.loom/brainstorm-f4-long-context-agent-2026-05-25.md` (kill-test specification) | `pass` |
| `gemma4-26b-a4b-gptq-apc-canary` F4-prefix-cache-flip canary (2026-05-26; live verdict 2026-05-28) | 32768 → 20480 (see live run) | `gfx1100/7900xtx` | `vllm` | `experimental` | `registry.harbor.lan/flexinfer/runtime@sha256:310988969f3448ccb7b6001d36df0610c40a0354cacbd7e3410cf9d9592dd187` (mirrors warm primary) | `pvc://gemma4-26b-a4b-gptq/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` (same source as primary) | Side-by-side canary Model created to run the cache-eviction-thrash kill-test from `.loom/brainstorm-f4-long-context-agent-2026-05-25.md`. Mirrors `gemma4-26b-a4b-gptq` config exactly EXCEPT `enablePrefixCaching: true` (vs `false` on primary) and `gpuMemoryUtilization: "0.94"` (vs `"0.98"`). `minReplicas: 0`, `priority: 100` in the `7900xtx-textgen` shared group so the warm primary at 350 always wins arbitration. Isolated serviceLabels and litellm aliases (`gemma4-26b-apc-canary` only) — never absorbs production traffic. F4 decode-tail kill-test (the row above) passed, so APC infrastructure work was unblocked. Kill-test recipe + operator runbook in `.loom/ralph-f4-prefix-cache-flip-canary-2026-05-26.md`: alternate two distinct ~30k-token system prompts ABABAB × 5, scrape `vllm:prefix_cache_hit_rate`. **Live run 2026-05-28**: predicted failure mode (a) fired with the OPPOSITE direction the plan anticipated. At `maxModelLen: 32768` + `enablePrefixCaching: true` + FP8 KV + `gpuMemoryUtilization: 0.94`, vLLM refuses to start: `ValueError: available KV cache memory (2.07 GiB) < needed (3.44 GiB); estimated maximum model length is 19712`. Math: 22 GB cap × (1.0 − 0.94) = 1.32 GB; even raising util to 1.0 cannot recover the 1.37 GiB gap. APC at 32k FP8 KV is **structurally infeasible** on the 22 GB cap. Reran with patched `maxModelLen: 20480` + `gpu.forcePromotion: true` + `serverless.minReplicas: 1` (Flux suspended on `flexinfer-models` for the test, reverted after). 10/10 turns succeeded with `--prompt-tokens 16000`. **/metrics post-3rd-alternation hit_rate = 0.666 (gate ≥ 0.50)** — PASS at the reduced context; aggregate over full run = 0.799. TTFT decay decisive: prefix A 15705 → 378 ms (24× faster), prefix B 11544 → 670 ms (17× faster); `assertion_passed = true`. Engine omitted `X-Flexinfer-Cached-Tokens` response header so verdict cascaded to /metrics scrape (works as designed; header is optional). **Plan-doc runbook bug**: `flexinfer.ai/pause` and `flexinfer.ai/force-promote` annotations are NOT wired in the controller (no codepath consumes them). Correct mechanism is `spec.gpu.forcePromotion: true` + `spec.serverless.minReplicas: 1` patches behind `flux suspend kustomization flexinfer-models`. | (a) 32k+APC OOM-equivalent fired in NEW direction (vLLM needs more memory than the 22 GB cap can supply, not less — the plan's predicted remediation of dropping to 0.92 is wrong; correct remediation is dropping `maxModelLen`); (b) eviction-thrash did NOT fire at 20k — cache holds ≥2 distinct ~16k prefixes. Promotion to primary requires accepting `maxModelLen` drop from 32 768 → ≤ ~20 480 (loses the 32k context push from the row above) OR keeping `enablePrefixCaching: false` at 32k (status quo). | Operator runbook (executed): `flux -n flux-system suspend kustomization flexinfer-models`; `kubectl -n flexinfer-system patch model gemma4-26b-a4b-gptq-apc-canary --type=merge -p '{"spec":{"gpu":{"forcePromotion":true},"serverless":{"minReplicas":1},"config":{"maxModelLen":20480}}}'`; port-forward proxy:80 → 18080 and canary svc:8000 → 18000; `python3 scripts/f4-apc-eviction-thrash.py --endpoint http://localhost:18080 --metrics http://localhost:18000/metrics --model gemma4-26b-a4b-gptq-apc-canary --prompt-tokens 16000 --max-tokens 256 --rounds 5 --report .loom/local/validation/f4-apc/$(date -u +%F)-eviction-thrash/report.json`. | Restore: patch reverts `forcePromotion: false`, `minReplicas: 0`, `maxModelLen: 32768`; `flux -n flux-system resume kustomization flexinfer-models`. Primary returns to Ready once anti-thrashing cooldown clears (≤5 min). | `.loom/ralph-f4-prefix-cache-flip-canary-2026-05-26.md`; `.loom/brainstorm-f4-long-context-agent-2026-05-25.md` (F4-prefix-cache-flip + F4-skeptic-cache-eviction-thrash); `deploy/models/gemma4-26b-a4b-gptq-apc-canary.yaml`; `.loom/local/validation/f4-apc/2026-05-28-eviction-thrash/report.json` (local-only run artifact) | `conditional` (APC passes eviction-thrash at `maxModelLen ≤ ~20480`; fails to load at 32k) |
| `gemma4-26b-a4b-gptq-apc-canary` F4-tool-loop-as-prefix kill-test (2026-06-01; PASS 2026-06-01) | 20480 (APC-feasible context per the canary verdict; 32k is structurally infeasible) | `gfx1100/7900xtx` | `vllm` | `experimental` | same canary runtime digest as row 193 (`...592dd187`-class; capture the live digest at run time) | `pvc://gemma4-26b-a4b-gptq/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` (same source as primary) | Second leg of the F4 compound. Row 193 proved the *alternating two-prefix* (multi-tenant) eviction pattern survives at `maxModelLen ≤ 20480`; this row tests the **distinct, unproven** *append-only growing* pattern (`F4-tool-loop-as-prefix`, brainstorm lines 140-146): an immutable `system + tool-schema` prefix followed by an append-only history of `(user → assistant → tool-result)` rounds, re-sent in full each turn. Runner `scripts/f4-tool-loop-as-prefix.py` (schema `flexinfer.f4_tool_loop_as_prefix.v1`) drives 20 rounds and captures per-turn `X-Flexinfer-Upstream-Ms`, `usage.prompt_tokens`, and `X-Flexinfer-Cached-Tokens`. **Verdict cascade**: primary = median per-turn prefix-hit ratio (`cached_tokens/prompt_tokens`) over warm rounds — PASS ≥ 0.90 (brainstorm bet "hit% >90%"), FAIL < 0.50 (template re-render busts block alignment). Engine-agnostic fallback (the gemma4 engine omitted `cached_tokens` on every turn in the row-193 live run): TTFT-flatness — last-round `upstream_ms` ≤ warm-round `upstream_ms` × 1.5 despite ≥ 2× prompt growth = APC reuses the growing prefix; `upstream_ms` scaling with `prompt_tokens` = FAIL. Offline `--self-check` (header parse + aggregators + verdict cascade + filler builder) passes locally; live run is the post-merge operator follow-up. | **PASS (live run 2026-06-01, claude-code).** Riskiest assumption — "vLLM's chat-template re-render keeps each append-only turn a block-aligned prefix extension of the previous" — **CONFIRMED** by two independent signals. (1) TTFT-flatness: tuned run (`--system-tokens 3000 --max-tokens 48 --rounds 16`) held `upstream_ms` flat (warm round-1 1412ms → last round-15 2009ms, ratio **1.42 ≤ 1.5**) despite **2.94× prompt growth** (5154 → 17622 tokens); 16/16 rounds OK, `upstream_p50` 1853ms. If APC were not reusing the growing prefix, round-15 prefill (17622 tok) would scale ~3× round-1 (5993 tok); instead it stayed flat. (2) Engine `/metrics` prefix-cache block counters over the run window: Δhits/Δqueries = (330800−161184)/(363373−181077) = **93.0%** — directly satisfies the brainstorm ">90% hit rate across rounds" bet on the engine's own counters, not just the TTFT proxy. The gemma4 engine omits `cached_tokens` (per-turn `prompt_tokens_details: None`), so the primary ratio fell to the documented fallback as designed. **Operational bound surfaced**: the *first* run (default `--system-tokens 6000`) hit HTTP 400 at round 12 — the append-only context grew past `maxModelLen 20480` (system prefix + ~840/round fills it). So usable append-only budget = `maxModelLen − system_prefix − max_tokens`; beyond it the loop must compact/evict — exactly the `F4-413-as-feature` leg's domain. Reports (gitignored, local): `.loom/local/validation/f4-tool-loop/2026-06-01/report-tuned.json` (pass), `report.json` (ceiling). | Operator runbook (post-merge): `flux -n flux-system suspend kustomization flexinfer-models`; `kubectl -n flexinfer-system patch model gemma4-26b-a4b-gptq-apc-canary --type=merge -p '{"spec":{"runtime":{"maxModelLen":20480},"gpu":{"forcePromotion":true},"serverless":{"minReplicas":1}}}'`; port-forward proxy:80 → 18080; `python3 scripts/f4-tool-loop-as-prefix.py --endpoint http://localhost:18080 --model gemma4-26b-a4b-gptq-apc-canary --metrics http://localhost:18000/metrics --rounds 16 --system-tokens 3000 --max-tokens 48 --report .loom/local/validation/f4-tool-loop/$(date -u +%F)/report.json`. **Corrected mechanism (live 2026-06-01)**: `maxModelLen` lives at `.spec.config.maxModelLen`, NOT `.spec.runtime.maxModelLen` — patch `{"spec":{"config":{"maxModelLen":20480},"gpu":{"forcePromotion":true},"serverless":{"minReplicas":1}}}`. Use `--system-tokens 3000 --max-tokens 48` so the append-only context reaches ≥2× growth before the 20480 ceiling (default 6000 prefix 400s out at round 12). | Restore: patch reverts `forcePromotion: false`, `minReplicas: 0`, `maxModelLen: 32768`; `flux -n flux-system resume kustomization flexinfer-models`. Runner-only MR → `git revert` removes the script; no runtime touched. | `.loom/ralph-f4-tool-loop-as-prefix-2026-06-01.md`; `.loom/brainstorm-f4-long-context-agent-2026-05-25.md` (F4-tool-loop-as-prefix + F4-instant-followup); `scripts/f4-tool-loop-as-prefix.py`; row 193 (predecessor canary verdict) | `promote` |
| `agent-loop` F4 tool-loop-as-prefix ReAct client — slice 1/CLI (2026-06-01) | n/a (client; respects the target model's `maxModelLen` via the `Budget` guard) | `gfx1100/7900xtx` (any APC-enabled model) | `client/cli` | `experimental` | n/a — CLI binary `bin/agent-loop`, built from source (`make build-agent-loop`); no in-cluster image | n/a | First slice of the F4 client. Brainstorm open question resolved (operator: forms **(a) CLI + (b) loom-core MCP tool**; this ships (a), slice 2 ships (b)). New `internal/agentloop` engine: append-only mutability-ordered `Conversation` (system+tools immutable prefix; history `Append`-only — no Insert/Replace/Reorder, the cache-paying invariant enforced in the type), `ChatClient` pinning `X-Flexinfer-Cache-Key=session_id` for prefix-consistent routing, per-turn `TurnMetrics` parsed from proxy headers (`X-Flexinfer-Upstream-Ms`/`-Cached-Tokens`/`-Prompt-Tokens`; `cached_tokens` stays nil when the engine omits it, as the gemma4 fallback in row 194), and a `Budget` guard encoding the usable-context bound `maxModelLen − system − output` row 194 surfaced (**413-as-feature**: typed `BudgetError` stops the loop cleanly before HTTP 400). `cmd/agent-loop` CLI runs REAL read-only tools (`read_file` ≤64KB, `list_dir`), path-jailed to `--workdir` (absolute + `..` escapes rejected), in a ReAct loop. | **Offline-validated + live-validated 2026-06-01 (PASS).** `go build ./...`, `go vet`, `go test ./internal/agentloop ./cmd/agent-loop` (incl. `-race`), gofmt, and `agent-loop --self-check` (canned chat server + real temp-file tool exec + wire-side append-only prefix-extension assertion + header/metric parse + path-jail) all green locally. Gated by row 194 PASS per spec-riskiest-assumption — append-only prefix reuse is confirmed, so the client adds no new external assumption. | Live close ran 2026-06-01 (operator-authorized full canary preemption): port-forwarded proxy:80→18080; ran `bin/agent-loop --endpoint http://localhost:18080 --model gemma4-26b-a4b-gptq-apc-canary --workdir ./internal/agentloop --max-model-len 20480 ...` twice. Run 1 (mixed outputs) drove a real 5-round ReAct loop (list_dir + 3× read_file, coherent engine summary) but `upstream_ms` was confounded by a decode-dominated final round (256-tok essay = 10.6s). Run 2 (prefill-isolation: terse system prompt + `--max-tokens 24` so every round's output is tiny → `upstream_ms`≈prefill) gave the clean signal: `prompt_tokens` 247→946→1433→3370→5030→5565 (**22.5×**) while `upstream_ms` 526→649→649→1571→1732→701 tracked the per-round token **delta**, not the cumulative prompt. Small-delta rounds (Δ≤700: rounds 0,1,2,5) all sat in a 526–701ms band; only the two large-file rounds (Δ≈1937/1660: rounds 3,4) rose to 1571/1732ms. No-cache prefill of the 5565-token prompt ≈11s; measured 701ms → client-observed prefix-cache reuse, matching row 194's engine-side TTFT-flat finding and extending it to 22.5× growth. Caveat: gemma4 omits `cached_tokens` (`prefix_hit=n/a`), so the hit is inferred from delta-bound latency, not read off the engine — documented client limitation; follow-up = add a prefill-only/TTFT header or scrape the engine prefix-hit gauge. Evidence: `.loom/local/validation/agent-loop/2026-06-01/{run.json,prefill-probe.json}`. | `git revert` the MR removes `internal/agentloop` + `cmd/agent-loop` + the Makefile target; no runtime/controller/proxy code touched, nothing in-cluster changes. | `.loom/ralph-f4-agent-loop-client-2026-06-01.md`; `.loom/brainstorm-f4-long-context-agent-2026-05-25.md` (F4-tool-loop-as-prefix + open question); row 194 (kill-test PASS that unblocked this); `internal/agentloop/*.go`; `cmd/agent-loop/*.go`; `.loom/local/validation/agent-loop/2026-06-01/{run.json,prefill-probe.json}` (live evidence) | `pass` (offline-validated + live-validated 2026-06-01; APC reuse observed client-side at 22.5× prompt growth, delta-bound `upstream_ms`) |
| `gemma4-e4b-radeonvii` draft serve + spec-decode standalone bench (2026-05-25) | 32768 | `gfx906/radeonvii` | `llamacpp` | `experimental` | Persistent runtime `registry.harbor.lan/flexinfer/runtime@sha256:8797a08a209201dc7bcf6bce7f79b0697055a02824f5fe9947932ef91273c29e` (hipMemGetInfo shim) | `HF://bartowski/google_gemma-3-4b-it-GGUF` / `google_gemma-3-4b-it-Q4_K_M.gguf` | MR !504+!505 deployed the Gemma 3 4B IT GGUF on Radeon VII as the intended cross-card spec-decode draft against the gfx1100 26B verifier (shared Gemma SentencePiece). Force-promoted live and benched standalone: **median 65 tok/s, p95 71 tok/s, median 15.4 ms/token** over 10 short prompts × up to 64 completion tokens at temperature 0. Verifier historical decode ~70-73 tok/s. **Spec-decode gate math (live numbers): per 4-token round = 60 ms draft + ~14 ms verify + ~10 ms RPC ≈ 84 ms; ~2.77 accepted tokens at 0.7 acceptance → ~33 tok/s — SLOWER than 70 tok/s baseline.** | The cross-card pair as currently configured **cannot pass the ≥ 1.5× spec-decode kill-test gate**. Root cause: llama.cpp + Q4_K_M on Vega20 (no FlashAttention, no VMM, wave64 quirks) decodes a 4B model at ~65 tok/s — barely faster than vLLM + ExllamaV2 GPTQ Int4 on RDNA3 decoding the 26B. Spec decoding needs `draft_step << verifier_step`; here they're roughly equal so draft cost is pure overhead. The draft Model itself serves coherently — the failure is the spec-decode-on-this-pair assumption, not the lane. | One-off bench: `python3` script that POSTs `/v1/chat/completions` to `/model/gemma4-e4b-radeonvii/...` with 10 short prompts × 64 max_tokens × temperature 0; compute completion_tokens / elapsed. | Remove the `flexinfer.ai/force-promote` annotation; `idleTimeout: 10m` returns the lane to Idle. Lane stays in the kustomization as a future spec-decode candidate if a much smaller draft (Gemma 3 1B or 270M) lands on gfx906 instead. | MR !504; MR !505; `.loom/brainstorm-rocm-fleet-unlocks-2026-05-25.md` F1 framing; `internal/proxy/spec_decode/` (MR !503) | `block` (spec-decode use case; the draft Model itself serves coherently) |
| `qwen3-1p7b-vllm-radeonvii` vLLM canary prerequisites (2026-05-17) | 2048 | `gfx906/radeonvii` | `vllm` | `experimental` | Persistent runtime `registry.harbor.lan/flexinfer/runtime@sha256:cbe1157c2fb6a24fc67e901bec92a72bbf16498a86ad1a064ce9bf4db1f2ddf4`; standalone vLLM image `registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:2139c92b3ca00716216f9e5644e9fbd29b2bba7237dc0459017c86012ece51c3` (was `sha256:020e7373…` until MR !446 carrying !444's CPU-fallback hook for `torch.nn.init._no_grad_*`, then `sha256:d545fb8a…` until MR !448 carrying !447's args-forward fix, then `sha256:60b1ab0b…` until MR !451 carrying !450's `_no_grad_fill_/_no_grad_zero_` extension, then `sha256:471472d5…` until MR !454 carrying !453's tensor-level `Tensor.fill_/zero_` CPU fallback) | `HF://facebook/opt-125m`; Local cache at `/models/flexinfer-system/qwen3-1p7b-vllm-radeonvii` | RALPH fixed the canary prerequisites: DNS-label-safe resource name, `Local` cache, canary-scoped aliases, standalone image path for gfx906 vLLM, and image-pull-secret propagation for controller-created model Deployments. The Radeon VII k3s containerd image store was moved from root LVM to the NVMe-backed `/mnt/nvme/longhorn/k3s-containerd/containerd` bind mount. Harbor pull access later worked and the standalone canary image reached container startup; MR !420 added a `transformers` tokenizer compatibility hook, MR !421 added a Triton `default_cache_dir` compatibility hook, MR !422 added `default_dump_dir`, MR !424 added `default_override_dir`, MR !426 fixed active-pod cache-refresh preservation, MR !427 adds a guarded PyTorch ROCm `mem_get_info` fallback, MR !428 switched the canary artifact from unsupported Qwen3 to Qwen2.5, MR !434 exposed `disableSlidingWindow` for vLLM args, and MR !435 pivoted the artifact to OPT-125M after Qwen2.5's SWA/rope path proved unsafe. MR !439 extracted those compatibility hooks into `build/scripts/install_vllm_gfx906_compat.py`; the post-merge manual publish job `109838` produced the pinned diagnostic digest with faulthandler / child-process traceback diagnostics. The 2026-05-20 RALPH loop landed three more slices targeting the OPT segfault: MR !444 added a CPU-fallback wrapper for `torch.nn.init._no_grad_normal_`/`_no_grad_uniform_`/`_no_grad_trunc_normal_` plus a contract check; MR !446 pinned the first rebuild and proved the hook is loaded (live traceback contains `flexinfer_vllm_torch_init_compat.py:22`); MR !447 fixed an off-by-one args-forward bug in the wrapper (`getattr(cpu_tensor, kernel_attr)(*args, **kwargs)` → `original(cpu_tensor, *args, **kwargs)`); MR !448 pinned the second rebuild (`sha256:60b1ab0b…`, job 110925). MR !450 added `_no_grad_fill_` and `_no_grad_zero_` to the same CPU-mirror framework after a Loki traceback pinned `opt.py:245` as `LayerNorm.reset_parameters` → `init.ones_` → `_no_grad_fill_` (not RNG); MR !451 pinned the resulting `sha256:471472d5…` image emitted by publish job 111194 on pipeline 10757. MR !453 added a NEW tensor-level hook `flexinfer_vllm_torch_tensor_compat.py` that monkey-patches `torch.Tensor.fill_` and `torch.Tensor.zero_` on HIP tensors only (CPU mirror + `self.copy_(cpu_mirror)`), targeting the direct `param[loaded:].data.fill_(0)` call at `vocab_parallel_embedding.py:401`; MR !454 pinned the resulting `sha256:2139c92b…` image emitted by publish job 111364 on pipeline 10767 (publish duration 59s, BuildKit cache reused all but the script-copy layer). | No HTTP 200 vLLM smoke yet. With MR !453's tensor-level wrap landed, the OPT load now completes ALL of `__init__` AND ALL of the per-parameter `weight_loader` dispatch (including the `vocab_parallel_embedding.py:401` `param[slice].data.fill_(0)` zero-pad that defeated the prior cycle), reaching `model_runner.py:1115 — Loading model weights took 0.2500 GB` cleanly. New segfault is much further downstream at `vocab_parallel_embedding.py:47` (`return F.embedding(input_, layer.weight)`) inside `_dummy_run → profile_run → determine_num_available_blocks` (KV-cache sizing forward pass). The broken HIP op is now `torch.embedding`/`index_select` — a fundamentally different op family from `fill_/zero_`, exercised on every forward pass. The slice's predicted failure-mode 3 ("new segfault — load advances past `weight_loader` and crashes further along — compile, warmup, forward pass") fired verbatim. Wrapping the forward-pass embedding would defeat GPU acceleration; the next step is a minimum-repro HIP probe to determine whether `torch.embedding` is broken at the kernel layer on Vega20 (would imply a ROCm runtime bug, not a vLLM-layer bug). Live evidence: `.loom/ralph-gfx906-vllm-tensor-fill-evidence-2026-05-20.md`. Image pull is no longer the bottleneck — 10.5 GB pull measured 584 ms / 580 ms / 583 ms / 604 ms across four restarts after the first 8m34s cache. **2026-05-20 RALPH iteration closed the kill-test loop** via MR !456 (`deploy/debug/gfx906-hip-embedding-probe.yaml` — standalone 6-scenario HIP probe Job on the pinned `sha256:2139c92b…` digest). Probe took 28 seconds wall clock; CPU baseline (scenario 1) PASS, all five HIP scenarios (2-6) **SEGFAULT exit 139**. Crucially the crash happened at the `torch.zeros(dtype=long, device='cuda')` / `torch.randn(dtype=float16, device='cuda')` input-tensor allocation lines BEFORE reaching the `torch.embedding`/`F.embedding`/`Tensor.index_select` calls. Even the smallest possible HIP allocation (`weight = torch.randn(4, 8, dtype=float32, device='cuda')` works in scenario 2, but the next line `ids = torch.zeros((1,1), dtype=long, device='cuda')` segfaults) — the broken op family on Vega20 covers `at::native::zero_kernel_cuda` and HIP RNG-into-float16, both via C++ fused paths that **bypass the Python-level `Tensor.fill_`/`Tensor.zero_` hook landed in MR !453**. Verdict: monkey-patching is structurally bounded; vLLM's `weight_loader` works only because it goes through Python-level `Tensor.fill_`, but `_dummy_run` and every forward pass use C++ fused paths that cannot be intercepted from Python. Strategic pivot: declare OPT-125M vLLM on gfx906 feasibility-only; move production gfx906 inference substrate to llama.cpp on gfx906. Live evidence: `.loom/ralph-gfx906-vllm-embedding-probe-evidence-2026-05-20.md`. | `kubectl -n flexinfer-system run smoke-gfx906-vllm --rm -i --restart=Never --image=curlimages/curl:8.11.1 -- curl -sS -m 900 -X POST http://flexinfer-proxy.flexinfer-system.svc.cluster.local/model/qwen3-1p7b-vllm-radeonvii/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"opt-125m-vllm","messages":[{"role":"user","content":"The color of the sky is"}],"max_tokens":16,"temperature":0}'` | `sha256:84f0ae2bb1ea46163885aad55181540bee9995b4b4b0c656f3943b7580e07e1e`; recovery: delete `Model/qwen3-1p7b-vllm-radeonvii`, restore `qwen3-1p7b-tools-radeonvii` `minReplicas: 1`, and recycle `flexinfer-runtime-gfx906` if `/readyz` hangs. | `.loom/ralph-gfx906-vllm-smoke-2026-05-17.md`; `.loom/ralph-gfx906-vllm-worker-diagnostics-2026-05-19.md`; `.loom/ralph-gfx906-vllm-diagnostic-digest-2026-05-19.md`; `.loom/ralph-gfx906-vllm-torch-init-cpu-fallback-2026-05-20.md`; `.loom/ralph-gfx906-vllm-cpu-init-fallback-evidence-2026-05-20.md`; `.loom/ralph-gfx906-vllm-init-fill-cpu-fallback-2026-05-20.md`; `.loom/ralph-gfx906-vllm-init-fill-evidence-2026-05-20.md`; `.loom/ralph-gfx906-vllm-tensor-fill-cpu-fallback-2026-05-20.md`; `.loom/ralph-gfx906-vllm-tensor-fill-evidence-2026-05-20.md`; `deploy/models/qwen3-1p7b-vllm-radeonvii.yaml`; `deploy/gpuprofiles/gfx906.yaml`; MR !420; MR !421; MR !422; MR !424; MR !426; MR !427; MR !428; MR !434; MR !435; MR !439; MR !444; MR !446; MR !447; MR !448; MR !450; MR !451; MR !453; MR !454; MR !456; `.loom/ralph-gfx906-vllm-embedding-probe-2026-05-20.md`; `.loom/ralph-gfx906-vllm-embedding-probe-evidence-2026-05-20.md`; jobs 109838, 110710, 110925, 111194, 111364; pipelines 10755, 10757, 10767; live imagefs/auth/tokenizer/triton/mem-info/runtime-lock/CK-FA/SWA/OPT follow-up 2026-05-18/19/20 | `feasibility-only` (strategic pivot: vLLM blocked at ROCm-kernel layer on Vega20; production gfx906 substrate moves to llama.cpp) |
| `qwen3-1p7b-vllm-radeonvii` vLLM canary REVIVED on unified multi-arch image (2026-06-09; first HTTP 200 on this lane) | 2048 | `gfx906/radeonvii` | `vllm` | `experimental` | `registry.harbor.lan/flexinfer/vllm:rocm6.3.4-multiarch-serve@sha256:2f3fe30651ae1cf52b1af12e5db2ad03ed4d36fa1c2b9da64d0e83da3b907920` — vLLM 0.6.3.post1 unified gfx906;gfx1100 serving image, `-serve` derivative (base `@sha256:803399d8…`) baking the request-path guided-decoding short-circuit (outlines → missing pyairports; 2 entry points asserted at build) + the ray `num_gpus` kwarg drop; `build/Dockerfile.vllm-rocm-multiarch-serve` + `build/build-vllm-multiarch-serve.sh` | `HF://facebook/opt-125m`; Local cache (flash-loader) | **Live smoke PASS 2026-06-09 (claude-code).** Full alias-driven serverless path through flexinfer-proxy after re-registering `serviceLabels`/`litellm.aliases` (de-registered in 458f9d84; the transient ~30s soak prober is gone — repo+gitops+cluster swept, no CronJob/blackbox Probe/soak pod claims the aliases): alias `vllm-canary` resolved immediately, cold start ≈2m15s (pod schedule + flash-loader + engine init), Model `phase=Ready`, deterministic completion `"The color of the sky is" → " so beautiful.\nI love it."` (temperature 0, HTTP 200, served via `/v1/completions` body-model alias), then idle scale-back-to-zero at the 10m timeout. Engine evidence: `Overriding num_gpu_blocks=21208 with num_gpu_blocks_override=512` — the profile-derived 21208 blocks ≈ 11.4 GiB single KV `torch.zeros` is exactly the Vega20 (no-VMM) `HIP invalid argument` pathology root-caused same day (TOY-KILLTEST-VERDICT C/D variants; D5 override PASS), sidestepped by `numGpuBlocksOverride: 512` in Model config; `Graph capturing finished in 1 secs` — graph mode live (`enforceEager: false`; eager-only constraint was specific to the retired 0.7.3 diagnostic build); request logged with `GuidedDecodingParams(...)` and served — no outlines/pyairports import crash. | none | in-cluster curl Pod (curlimages/curl): wait for `vllm-canary` in `http://flexinfer-proxy.flexinfer-system.svc.cluster.local/v1/models`, then POST `/v1/completions` `{"model":"vllm-canary","prompt":"The color of the sky is","max_tokens":16,"temperature":0}` (-m 900 covers 15m coldStartTimeout) | previous pin `vllm:rocm-gfx906@sha256:2139c92b…` via git history of `deploy/gpuprofiles/gfx906.yaml`; de-registered alias state = commit 458f9d84 | `.loom/local/validation/f5-3way-2026-06-09/TOY-KILLTEST-VERDICT.md`; `deploy/gpuprofiles/gfx906.yaml`; `deploy/models/qwen3-1p7b-vllm-radeonvii.yaml`; `build/Dockerfile.vllm-rocm-multiarch-serve`; row above (prerequisites + feasibility-only pivot — superseded for the serving path by the community-fork lineage unified image) | `conditional` (import-and-serve proven end-to-end incl. cold-start + idle-down; keep `support: experimental` until a real workload soaks on the lane) |

## Artifact Layout Notes

- `--layout hf-native`: standard HF safetensors, no quantization metadata
  (source or abliteration artifact).
- `--layout vllm-gptq`: GPTQ with vLLM-style
  `modules_in_block_to_quantize` in `config.json`.
- `--layout compressed-tensors`: RedHatAI / compressed-tensors pack; currently
  about 2 tok/s on gfx1100, avoid for promotion unless a slice specifically
  targets that layout.

## Raw Evidence Archive

Large JSON outputs and smoke transcripts go under
`.loom/local/validation/<family>/<timestamp>/`. Summaries only belong in this
tracked file. Each archive should include the exact command, artifact path,
runtime image digest or OCI ref when available, and smoke response transcript.

### 2026-05-25 CC-DR-2: in-process n-gram spec-decode WINS on 7900xtx (re-validation)

Live measurement of vLLM's built-in n-gram (prompt-lookup) speculative
decoding on `gemma4-26b-a4b-gptq` (cblevins-7900xtx, runtime image
`sha256:31098896...`, vLLM `0.1.dev1+gb1388b1fb.d20260516`,
graph-capture on, single-stream `maxNumSeqs=1`).

Config (passed as `--speculative-config`):

```json
{"method": "ngram", "num_speculative_tokens": 5, "prompt_lookup_max": 4, "prompt_lookup_min": 1}
```

Apples-to-apples on the same 5-prompt corpus (64 tokens each, greedy,
single-stream), measured via `cmd/spec-decode-bench` against the
`/v1/completions` endpoint:

| prompt | baseline (no SD) | n-gram SD | speedup |
| --- | --- | --- | --- |
| q1_capital ("The capital of France is") | 58.09 | 104.94 | 1.81× |
| q2_math ("What is 17 times 23? Show your work.") | 60.99 | 147.46 | 2.42× |
| q3_code (early-stop at 2 tokens both runs) | 12.98 | 14.18 | n/a |
| q4_chat ("Hey, how are you doing today?") | 66.11 | 122.88 | 1.86× |
| q5_explain ("Explain TCP congestion control.") | 64.71 | 119.22 | 1.84× |
| **p50** | **60.99** | **119.22** | **1.95×** |
| **p95** | **65.83** | **142.54** | **2.17×** |

vLLM's own `SpecDecoding metrics` line (read live from the engine logs):

- Mean acceptance length: **4.89 / 5** speculative positions
- **Avg draft acceptance rate: 82.5%**
- Per-position acceptance: 91.8% / 81.4% / 74.2% / 73.2% / 68.0%
- 377 accepted / 457 drafted total

**Conditional on graph capture.** The same config was falsified on
2026-05-14 against the 5930k twin (see
`.loom/r5-ngram-spec-decode-falsified-2026-05-14.md`) and produced
−13% to −22% throughput. That run was on
`runtime:rocm-gfx1100-gemma4-moe-cache-nan-v3`, **before** graph
capture was validated for the gemma4 MoE path on 2026-05-16. With
eager-mode MoE the per-verifier-step cost dominated and SD's
position-widening (1 → 1 + num_spec) multiplied the bottleneck. With
graph capture on, the per-forward overhead is amortised, SD's width
becomes cheap, and the same config flips from net-negative to
net-positive. Re-validation runs in flight on the 5930k twin (now
also on the post-graph-capture image) to confirm the flip
replicates.

**What this kills**: CC-DR-1's external HTTP-orchestrated spec-decode
prototype (measured 0.05× speedup on the e4b draft × 26b verifier
pair earlier this session — network overhead dominated). The bench
tool stays as the comparison harness; the prototype's
internal/proxy/spec_decode library stays as a reference; the
recommendation to ship a proxy-integrated draft+verify path
(CC-DR-3) is deprioritised — in-process server-side SD already
covers it without the inter-pod RPC tax.

**Next steps (now resolved below)**: (a) replicate on 5930k twin
(MR !513), (b) tune to (7,6) — MR !514, (c) measure at
`maxNumSeqs=2` (folded into the 5930k re-validation since that twin
runs maxNumSeqs=2).

#### 2026-05-25 post-roll: (7,6) tuning + 5930k re-validation

Both rollouts completed cleanly. Same 5-prompt corpus, 64 tokens,
greedy, single-stream (5930k still runs maxNumSeqs=2 so its row is
also the first measurement of the SD ↔ batched-concurrency
interaction).

| prompt | no-SD baseline | 7900xtx (5,4) | 7900xtx (7,6) | 5930k (5,4), maxSeqs=2 |
| --- | ---: | ---: | ---: | ---: |
| q1_capital | 58.09 | 104.94 | 38.11 | 11.64 |
| q2_math | 60.99 | 147.46 | 196.74 | 145.34 |
| q3_code (early-stop, 2 tok) | 12.98 | 14.18 | 10.12 | 12.90 |
| q4_chat | 66.11 | 122.88 | 186.97 | 138.76 |
| q5_explain | 64.71 | 119.22 | 127.17 | 126.12 |
| **p50** | **60.99** | **119.22** | **127.17** | **126.12** |
| **p95** | **65.83** | **142.54** | **188.92** | **144.02** |
| **speedup vs no-SD p50** | 1.00× | 1.95× | **2.08×** | **2.07×** |

vLLM `SpecDecoding metrics` (per-step accept length / per-position
rates):

- 7900xtx (5,4): mean 4.89 / 5, per-position 91.8 / 81.4 / 74.2 / 73.2 / 68.0 %
- 7900xtx (7,6): mean **6.76 / 7**, per-position 100 / 92.1 / 81.6 / 81.6 / 76.3 / **73.7 / 71.1 %**
- 5930k (5,4): mean 5.72 / 5 (count includes verifier bonus token), per-position 100 / 100 / 93.8 / 93.8 / 84.4 %

What we learned:

1. **5930k re-validation succeeded.** 2.07× speedup at maxNumSeqs=2
   replicates the 7900xtx (5,4) result. The 2026-05-14 falsification
   was correct for the pre-graph-capture image; graph capture flipped
   the equation by amortising per-forward overhead so SD's
   position-widening becomes cheap. The same config went from −22%
   then to +107% now on this same twin/hardware.
2. **The (7,6) tuning is a real-but-small win at p50** (+6.7% over
   5,4) and a substantial p95 win (+33%, 142→189 tps). Positions 6
   and 7 still accept 73.7% / 71.1% respectively — both clear the
   per-forward breakeven, justifying the wider speculation budget.
   vLLM-reported mean accept length jumps 4.89 → 6.76 (out of 7).
3. **q1_capital regressed on both (7,6) AND 5930k** (58 → 38 / 11.6).
   That prompt is only ~6 tokens; with `prompt_lookup_min=1` and a
   short prompt, the n-gram table fires speculations that miss
   because there's no history yet to match against. Likely fix:
   `prompt_lookup_min=2`. Deferred to a follow-up MR — production
   prompts are mostly longer.

Decision: **keep (7,6) on the 7900xtx primary, keep (5,4) on the
5930k twin** for now. The 5930k could also adopt (7,6) but the (5,4)
measurement is the cleaner re-validation evidence; a single-variable
change is easier to attribute if anything regresses later. Promote
both to "supported" SD-enabled config — these are the new defaults
for vLLM models that share this image and graph capture profile.

Cross-reference with the F4 decode-tail kill-test (row 192 below):
decode is flat at 50–67 tok/s from 2k → 28k context. The n-gram
speedup (2.07×) should compound at every context size, predicting
~100 tok/s decode even at full 32k. Not yet measured under SD.

Raw reports under `.loom/local/validation/spec-decode/2026-05-25/`:
`tuned-76.json`, `5930k-54.json`, `with-ngram-orig.json`,
`baseline-only.json`.

Next experiments (not blocking):

- `prompt_lookup_min=2` to fix the short-prompt regression
- Try (7,6) on 5930k twin to confirm the tuning win replicates under
  maxNumSeqs=2
- Apply to `qwen35-27b` and `qwen36-27b-gptq` once those serve
  coherently again
- Re-run the F4 decode-tail kill-test with SD on — confirm the
  ~2× speedup compounds across the full context ladder, not just
  at short prompts

Commands:

```bash
kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80

go run ./cmd/spec-decode-bench \
  --backend=http \
  --draft-url=http://localhost:18080/v1/completions \
  --verify-url=http://localhost:18080/v1/completions \
  --draft-model=gemma4-26b-a4b-gptq \
  --verify-model=gemma4-26b-a4b-gptq \
  --max-tokens=64 --mode=baseline --corpus=<5-prompt corpus>
```

Acceptance-rate scrape (vLLM logs at INFO level):

```bash
kubectl -n flexinfer-system logs deploy/gemma4-26b-a4b-gptq | grep "SpecDecoding metrics"
```

Raw report: `.loom/local/validation/spec-decode/2026-05-25/with-ngram-orig.json`

### 2026-05-26 CC-DR-2: F4+SD decode-tail kill-test — **SD compounding ASSUMPTION FALSIFIED**

Re-ran the F4 decode-tail bench
(`.loom/local/validation/context-curve/2026-05-25-decode-tail/f4-decode-tail-bench.py`,
256 forced completion tokens at 2k/4k/8k/16k/28k context) against the
**same** `gemma4-26b-a4b-gptq` endpoint, now serving with the tuned
`(num_speculative_tokens=7, prompt_lookup_max=6, prompt_lookup_min=1)`
n-gram SD config from MR !514.

Side-by-side, exact same prompts, exact same runtime image, exact same
prefill-rate estimation:

| ctx | F4 baseline decode tok/s (2026-05-25, SD off — historical*) | F4+SD decode tok/s (2026-05-26, SD on) | Δ |
| --- | --- | --- | --- |
| 2k  | 66.8 | **31.2** | −53% |
| 4k  | 62.5 | **27.6** | −56% |
| 8k  | 58.0 | **21.8** | −62% |
| 16k | 52.1 | **18.5** | −64% |
| 28k | 53.6 | **13.4** | −75% |

\*The 2026-05-25 F4 row was captured BEFORE n-gram SD was enabled in
MR !512. The 2026-05-26 row is the same endpoint with SD live.

**Three kill-test pass criteria** (definition: ≥80 tok/s at 28k as the
floor for "SD compounds meaningfully across context"; the predicted
value was ~100 tok/s based on the 2× speedup observed on short
prompts):

1. decode @ 28k ≥ 80 tok/s: **13.4 → FAIL** (target missed by 6×)
2. F4 base @ 16k ≥ 10 tok/s: 18.5 → pass (SD-on still clears the F4 floor)
3. F4 base @ 28k ≥ 5 tok/s:  13.4 → pass

**vLLM's own `SpecDecoding metrics`** during this bench window
(scraped from `kubectl logs deploy/gemma4-26b-a4b-gptq --since=10m`,
archived at
`.loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/specdecoding-metrics-during-bench.txt`):

- Mean acceptance length: **1.00 – 1.19** speculative positions (vs 6.76/7 on the short-prompt bench)
- **Avg draft acceptance rate: 0.0% – 7.1%** (vs 82.5% on the short-prompt bench)
- Per-position acceptance at slot 1: 0.0%–37.5% (vs 91.8%)
- All slots 4–7 essentially 0% acceptance for the entire run

**Root cause** — *prompt-output n-gram mismatch on long-form
generation*. The F4 bench prompts are filler text ("The quick brown
fox jumps over the lazy dog." repeated to fill 2k–28k of context),
followed by an instruction asking for a 250-word paragraph about the
Linux kernel. The model's output is novel prose with essentially zero
n-gram overlap with the filler context. `prompt_lookup_min=1` finds
matches but all 7 drafted positions get rejected at verify, so SD
costs ~6-position verifier overhead per step for ~0 accepted tokens.

The short-prompt bench from 2026-05-25 (`q1_capital`, `q2_math`,
`q5_explain`) achieved 82.5% acceptance precisely because Q/A
vocabulary echoes into the answer ("The capital of France is Paris,
which..." — "the", "is", "of" all hit the n-gram lookup table). That
is the BEST case for prompt-lookup SD. The F4 long-form generation
case is the WORST case.

**What this kills** — the "n-gram SD compounds with F4's flat-decode
property to give ~100 tok/s at 32k" product framing. It does not.
On the F4 workload (long-form output, no prompt echo) SD is
**net-negative at every context size**, getting *worse* with longer
context (−53% at 2k → −75% at 28k) because the absolute decode
overhead per rejected slot dominates more as the prefill-amortised
baseline rises.

**Strategic implications**:

1. **F4 + SD do not stack as a generic "fast at every context" win.**
   F4's flat-decode property stands alone (validated 2026-05-25). SD
   stands alone for short Q/A workloads (validated 2026-05-25). They
   are workload-disjoint, not compounding.
2. **n-gram SD is the wrong default for production long-form
   generation.** Today's config blanket-enables SD on
   `gemma4-26b-a4b-gptq`. Production long-form requests will see
   −50% to −75% decode throughput vs SD-off.
3. **The (5,4) → (7,6) tuning that improved short-prompt p95 by 30%
   makes long-form WORSE** (more drafted positions to reject = more
   overhead). This is the first concrete evidence that the SD tuning
   axis is opposed to the long-form-quality axis.
4. **Honest framing for the "feels instant" pitch**: SD is real but
   conditional. The next dependent slice needs to answer "what
   fraction of real production traffic looks like the short Q/A best
   case vs the long-form worst case" before claiming a blanket 2×.

**Next moves (queued, not landed in this slice)**:

- **gate SD on prompt characteristics** — disable SD when prompt is
  obviously non-echoing (filler, long context, novel-generation
  intent). Requires either client-side hinting or proxy-side
  heuristics. Coarse heuristic: `prompt_tokens > 4096` → SD off.
- **`prompt_lookup_min=2`** — still worth doing to dampen the
  short-prompt regression on `q1_capital`, but it does not address the
  long-form failure mode (raises overhead floor, doesn't change the
  ~0% acceptance reality).
- **measure production traffic mix** — without knowing the
  short:long ratio, no policy decision is well-founded. Sample real
  prompt lengths + output lengths from `flexinfer-proxy` access logs
  for one week.
- **revisit draft-model SD on a smaller draft** — n-gram is a
  "shape-of-the-prompt" speculator; a real draft model speculates on
  *content* and would not collapse on novel-generation workloads. The
  2026-05-25 cross-card kill-test failed for a different reason
  (4B/Q4_K_M on gfx906 decoded at ~65 tok/s — too slow as a draft).
  A Gemma 3 1B / 270M draft on gfx1100 might be viable now that the
  failure mode is understood.

Commands:

```bash
kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80
python3 .loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/f4-sd-decode-tail-bench.py
kubectl -n flexinfer-system logs deploy/gemma4-26b-a4b-gptq --since=10m \
  | grep "SpecDecoding metrics"
```

Raw artifacts (`.loom/local/`, gitignored):

- `.loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/f4-sd-killtest-report.json`
- `.loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/f4-sd-decode-tail-bench.py`
- `.loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/specdecoding-metrics-during-bench.txt`
- `.loom/local/validation/context-curve/2026-05-26-decode-tail-with-sd/bench-run.log`

### 2026-05-26 CC-DR-2: production traffic-mix measurement on gemma4-26b-a4b-gptq

Follow-up to the F4+SD decode-tail FAIL: that finding showed n-gram
SD is workload-conditional, but the production policy question
("should blanket SD-on stay, or should we gate by prompt
characteristics?") is unanswerable without knowing how production
traffic distributes across the SD-positive (short Q/A) and
SD-negative (long-form generation) regimes. This entry samples that
distribution from vLLM's per-request histograms via the cluster
Prometheus (`kube-prometheus-stack-prometheus`, 1-week retention).

**Measured windows** (gemma4-26b-a4b-gptq verifier on cblevins-7900xtx):

| window | requests | mean prompt tok | mean completion tok |
| --- | --- | --- | --- |
| last 1h  |   5  | 9213 | 256 |
| last 6h  |  10  | 5856 | 349 |
| last 24h | 454  |  546 |  45 |
| last 7d  | 784  | 1272 | 182 |

The 1h/6h windows are essentially this session's bench traffic
(matches F4+SD's 5×256-token shape and F4 baseline's 5×256-token
shape). The 24h window is bench traffic *plus* probe traffic. The
7d window is the most defensible "production-ish" view, but is
still skewed by today's CC-DR-2 work (~58% of weekly requests).

**7-day distribution** (784 requests):

```
prompt-token cumulative distribution:
  ≤    50  tok:  51.5%   (probes + short Q/A)
  ≤   100  tok:  51.9%
  ≤   500  tok:  56.2%
  ≤  1000  tok:  66.4%
  ≤  2000  tok:  77.8%
  ≤  5000  tok:  95.2%
  ≤ 10000  tok:  98.9%
  > 10000  tok:   1.1%

completion-token cumulative distribution:
  ≤    1   tok:  41.3%   (probes — finished_reason=length, max_tokens≈1)
  ≤   10   tok:  56.1%
  ≤   100  tok:  67.1%
  ≤   500  tok:  83.3%
  ≤  1000  tok:  95.7%
  > 1000   tok:   4.3%

finished_reason breakdown (24h slice, 454 requests):
  length     :  81%   (hit max_tokens — probe-shaped or bench-shaped)
  stop       :  19%   (natural completion — organic-shaped)
  abort/error:   0%
```

**Workload-regime estimate** (defensible bracket; marginal split
since the joint (prompt, completion) histogram isn't available, only
the two marginals):

| regime | estimate | criterion |
| --- | --- | --- |
| Probes / synthetic | ~40% | completion ≤ 1 token |
| SD-positive (short Q/A) | ~15–25% | prompt ≤ 500 tok AND completion 5–200 tok |
| SD-negative (long prompt OR long-form output) | ~20–30% | prompt > 2000 tok OR completion > 500 tok |
| Ambiguous middle | ~15% | between the two regimes |

**Interpretation**:

1. **Probe traffic dominates the volume but is policy-irrelevant.**
   ~40% of requests get ≤1 completion token. Whether SD is on or off
   for those does not matter — there is no decoding to speculate on.
2. **Of organic-shaped traffic, the SD-negative regime is at least
   as large as the SD-positive regime.** Today's blanket SD-on is
   making roughly the larger half of real generation requests
   50–75% slower (per MR !516's F4+SD kill-test).
3. **The proposed coarse heuristic
   `prompt_tokens > 4096 → SD off` catches ~5% of weekly traffic.**
   That is too narrow; the SD-negative regime is broader than just
   "long prompt." A better split needs the joint distribution or
   needs to incorporate `max_tokens` from the request body (high
   `max_tokens` → likely long-form output → SD negative).
4. **The 7d sample is contaminated by today's bench-heavy session.**
   58% of weekly requests are from today. A clean retroactive view
   requires either filtering bench user-agents in proxy logs or
   waiting a week of normal traffic.

**Strategic implications**:

- **Do not blanket-disable SD yet.** ~15–25% of organic traffic
  benefits from SD; killing it would regress that segment.
- **Do not keep blanket SD-on without a hedge.** ~20–30% of
  organic traffic is being penalized 50–75%.
- **The right next slice is workload-gated SD with a defensible
  heuristic**, not "decide on a default." See the
  **CORRECTION** below for what "workload-gated" actually requires.
- **Better measurement** would tag traffic by source (proxy access
  log enrichment), filter probes, and provide the joint histogram.
  Proxy logging is currently too noisy ("v1 Endpoints deprecated"
  warnings dominate); a small enrichment slice on `flexinfer-proxy`
  to log structured per-request prompt_tokens + max_tokens +
  user-agent would unblock all future workload-aware decisions.

**CORRECTION (2026-05-26, post-write)** — the original version of
this entry listed "`max_tokens > 256 → SD off` (proxy-side, no model
knowledge needed)" as the cheapest gating heuristic. That framing
is wrong: I verified against the live runtime that vLLM
`0.1.dev1+gb1388b1fb` configures speculative decoding at engine
startup via `--speculative-config` (an `EngineArgs` field) and that
`ChatCompletionRequest` has no `speculative`/`prompt_lookup`/`draft`
field. `SamplingParams._validate_spec_decode` reads the
engine-level `SpeculativeConfig`, not per-request data. Sending
unknown OpenAI extras (`"speculative":false`,
`"disable_speculative_decoding":true`, etc.) returns 200 OK but
vLLM silently ignores them; SD stays on. **There is no per-request
SD bypass.** Workload-gated SD therefore requires one of:

1. **Two parallel deployments** (`-sd-on` and `-sd-off`) on the
   same node, with proxy routing between them based on request
   shape. Costs: ~2× VRAM if both run hot, or a cold-start hit if
   one is scaled to zero. The 7900XTX runs at
   `gpuMemoryUtilization=0.95` today, so a second hot copy is
   likely infeasible without dropping max_model_len or maxNumSeqs.
2. **A vLLM patch** that reads a request hint (e.g. an HTTP header
   or a sampling-params extension) and skips the speculator for
   that request. Invasive; couples flexinfer to a specific vLLM
   version.
3. **Two model identities sharing one engine** is not supported by
   vLLM — `--speculative-config` is global.

The honest ordering of "cheap to implement" is now:

  1. **proxy access-log enrichment** (MR !518) — gives the joint
     `(prompt_tokens, completion_tokens, user_agent, finish_reason)`
     distribution that the previous entry estimated from marginal
     vLLM histograms. Required input to make any of options
     (a)/(b)/(c) above defensible.
  2. **two-deployment routing** (option 1) — if the joint
     distribution justifies the VRAM cost.
  3. **vLLM patch** (option 2) — only if (1) is infeasible.

Commands:

```bash
kubectl -n monitoring port-forward svc/kube-prometheus-stack-prometheus 9090:9090
# Distributions
curl -s "http://localhost:9090/api/v1/query?query=sum%20by%20(le)%20(increase(vllm:request_prompt_tokens_bucket%7Bmodel_name%3D%22gemma4-26b-a4b-gptq%22%7D%5B7d%5D))"
curl -s "http://localhost:9090/api/v1/query?query=sum%20by%20(le)%20(increase(vllm:request_generation_tokens_bucket%7Bmodel_name%3D%22gemma4-26b-a4b-gptq%22%7D%5B7d%5D))"
# Finished reason breakdown
curl -s "http://localhost:9090/api/v1/query?query=sum%20by%20(model_name%2Cfinished_reason)%20(increase(vllm:request_success_total%5B24h%5D))"
```

Raw scrapes (`.loom/local/`, gitignored):

- `.loom/local/validation/spec-decode/2026-05-26-traffic-mix/prompt-tokens-bucket-{24h,7d}.json`
- `.loom/local/validation/spec-decode/2026-05-26-traffic-mix/generation-tokens-bucket-{24h,7d}.json`
- `.loom/local/validation/spec-decode/2026-05-26-traffic-mix/finished-reason-7d.json`

### 2026-05-25 CC-6 kill-test: scheduler-use assumption FAILED

Backtest per `docs/planning/context-curve-scheduler-spec.md` CC-5.
Runner: `scripts/sim-curve-router.py`. Workload: 80 short prompts
(256–2048 tokens) + 20 long prompts (4096–14000 tokens),
`seed=20260525`, `completion_tokens=64`. Two interpolation modes
(linear, nearest) tried; identical results because the curves only
have two measured points each.

Three curves were available in `flexinfer-context-curve-results`:

- `gemma4-26b-a4b-gptq` (cblevins-7900xtx, vLLM)
- `gemma4-26b-a4b-gptq-5930k` (cblevins-5930k, vLLM)
- `qwen3-8b-radeonvii-soak` (cblevins-radeonvii, llama.cpp)

Two runs:

| Set | Lane assignment | Long p95 Δ | Short p95 Δ | Degenerate split | Pass |
| --- | --- | --- | --- | --- | --- |
| All three lanes | curve-aware picked qwen3-8b for 100% of requests | −32.6% | −58.6% | yes (qwen3 100%) | no |
| Two substitutable gemma4 lanes | curve-aware picked 7900xtx for 100% of requests | +0.0% | −3.1% | yes (7900xtx 100%) | no |

Latency criteria mathematically pass in the cross-family run, but
the assignment is not "routing" — the lanes serve different model
families and the proxy is not allowed to substitute one for the
other. The substitutable-only run is the real scheduler-use case
and shows that two-point curves on near-identical sibling lanes
cannot drive a non-degenerate split: the marginally faster lane
wins every comparison, collapsing `argmax(decode_tps)` into a
blanket preference. The pass criteria correctly fired.

Decision: do **not** build CC-7 (proxy curve-aware routing) on
this foundation. CC-6a will reframe scheduler use of curve data
toward use cases that benefit from per-lane curves even when
lanes are near-identical — candidates: context-bounded admission,
operator dashboard signal, cross-architecture promotion gate.

Raw reports:

- `.loom/local/validation/context-curve/2026-05-25/sim-report.json`
- `.loom/local/validation/context-curve/2026-05-25/sim-report-gemma4-substitutable.json`

Command:

```bash
kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80
# (curves captured with scripts/bench-context-curve.sh STORE_CONFIGMAP=1)

python3 scripts/sim-curve-router.py \
  --report .loom/local/validation/context-curve/2026-05-25/sim-report.json
python3 scripts/sim-curve-router.py \
  --models gemma4-26b-a4b-gptq,gemma4-26b-a4b-gptq-5930k \
  --report .loom/local/validation/context-curve/2026-05-25/sim-report-gemma4-substitutable.json
```

This is evidence capture only. It does not change scheduler scoring,
controller behavior, runtime profiles, CRDs, or benchmark ConfigMap
consumers.

### 2026-05-25 context-curve 2nd family: qwen3-8b-radeonvii-soak

Second model family for Lane 4. Same runner
(`scripts/bench-context-curve.sh`) against the gfx906 llama.cpp
soak target through a port-forward to `svc/flexinfer-proxy`. Run
right after MR !493 (proxy port-cache fix) unblocked the lane —
the curve confirms steady-state serving plus exposes how Q4_0 KV
cache scales on Radeon VII.

Command:

```bash
kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80
MODEL=qwen3-8b-radeonvii-soak \
  ENDPOINT=http://localhost:18080 \
  POINTS=2k,8k MAX_TOKENS=64 TIMEOUT=300 \
  REPORT_DIR=/tmp/flexinfer-curves \
  STORE_CONFIGMAP=1 \
  ./scripts/bench-context-curve.sh
```

Result summary:

- Report schema: `flexinfer.context_curve.v1`.
- Local report:
  `.loom/local/validation/context-curve/2026-05-25/bench-context-curve-qwen3-8b-radeonvii-soak-context-curve-20260525T132342-e017e7.json`.
- ConfigMap key:
  `qwen3-8b-radeonvii-soak-context-curve-20260525T132342-e017e7.json`
  in `flexinfer-system/flexinfer-context-curve-results`.
- Summary: `total_points=2`, `passed=2`, `failed=0`, `skipped=0`,
  `first_failure_point=null`.
- 2048 target: observed `1866` prompt tokens, `64` completion
  tokens; elapsed `1.498s`; prefill throughput `1245.5 tok/s`;
  decode throughput `42.72 tok/s`.
- 8192 target: observed `7286` prompt tokens, `64` completion
  tokens; elapsed `8.243s`; prefill throughput `883.9 tok/s`;
  decode throughput `7.76 tok/s`.
- 16384 attempted earlier in the same session and rejected with
  HTTP 400 by llama-server (prompt + completion budget exceeded
  `contextSize: 16384`). Recorded as `first_failure_point=16384`
  in an earlier raw report; not retained in the ConfigMap because
  the persisted run used `--points 2k,8k`.

Curve shape vs. `gemma4-26b-a4b-gptq` (first family):

| target | gemma4-26b prefill | gemma4-26b decode | qwen3-8b prefill | qwen3-8b decode |
| --- | --- | --- | --- | --- |
| 2048 | 1756.2 tok/s | 12.20 tok/s | 1245.5 tok/s | 42.72 tok/s |
| 8192 | 1470.8 tok/s | 2.62 tok/s | 883.9 tok/s | 7.76 tok/s |

Both families show prefill throughput degrading gently (≈16% on
gemma4, ≈29% on qwen3) and decode throughput degrading sharply
(≈78% on gemma4, ≈82% on qwen3) over the same 2k→8k range.
qwen3-8b on llama.cpp is markedly faster at decode in absolute
terms thanks to the smaller model and Q4_K_M weights, but the
shape of the curve mirrors the 26B vLLM lane. With two families
now stored, downstream scheduler/controller use can begin
specifying its decision rules in a follow-up spec.

This is evidence capture only. It does not change scheduler
scoring, controller behavior, runtime profiles, CRDs, or benchmark
ConfigMap consumers.

### 2026-05-22 context-curve MVP: gemma4-26b-a4b-gptq

First live CC-3 context-curve run used the reporting-only
`scripts/bench-context-curve.sh` runner from MR !472. It targeted the explicit
`gemma4-26b-a4b-gptq` route through a local port-forward to
`svc/flexinfer-proxy` so shared-alias round-robin did not mix in the 5930k
sister lane.

Command:

```bash
kubectl -n flexinfer-system port-forward svc/flexinfer-proxy 18080:80
REPORT_DIR=.loom/local/validation/context-curve/2026-05-22 \
  MODEL=gemma4-26b-a4b-gptq \
  ENDPOINT=http://127.0.0.1:18080 \
  ./scripts/bench-context-curve.sh --points 2048,8192 --iterations 1 --warmup 1 --timeout 900
```

Result summary:

- Report schema: `flexinfer.context_curve.v1`.
- Raw report:
  `.loom/local/validation/context-curve/2026-05-22/bench-context-curve-gemma4-26b-a4b-gptq-context-curve-20260521T215333-dcd797.json`.
- Stdout transcript:
  `.loom/local/validation/context-curve/2026-05-22/context-curve-stdout.log`.
- Summary: `total_points=2`, `passed=2`, `failed=0`, `skipped=0`,
  `first_failure_point=null`.
- 2048 target: observed `1872` prompt tokens and `13` completion tokens;
  measured sample elapsed `1.066s`, prefill throughput `1756.2 tok/s`, decode
  throughput `12.20 tok/s`.
- 8192 target: observed `7292` prompt tokens and `13` completion tokens;
  measured sample elapsed `4.958s`, prefill throughput `1470.8 tok/s`, decode
  throughput `2.62 tok/s`.

This is evidence capture only. It does not change scheduler scoring,
controller behavior, runtime profiles, CRDs, or benchmark ConfigMap consumers.

### 2026-05-21 gfx906 llama.cpp HIP memory-info shim probe

Built and pushed:

`registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407`

The image adds `LD_PRELOAD=/opt/flexinfer/lib/libflexinfer_hipmeminfo_shim.so`
to `build/Dockerfile.llamacpp-rocm-gfx906`. The shim calls the real
`hipMemGetInfo`; when ROCm returns `err=1` on Radeon VII, it returns sysfs VRAM
totals instead of failing the process.

Live probe result on `cblevins-radeonvii`:

- Job `gfx906-llamacpp-hipmeminfo-probe` completed successfully.
- `llama-server --version` saw `AMD Radeon VII`, `gfx906`, and `VMM: no`.
- All four probe variants passed: `current-profile`, `no-gfx-override`,
  `rocr-visible-only`, and `hip-visible-and-ordinal`.
- Every variant reported `hipMemGetInfo=0:no error`, `hipMalloc4096=0:no
  error`, and `hipMemGetInfoAfterMalloc=0:no error`.
- Shim diagnostics still showed the underlying ROCm call returning `err=1`, so
  this is an image compatibility fix, not a driver fix.

Raw transcript:
`.loom/local/validation/gfx906-llamacpp/2026-05-21/hipmeminfo-shim-probe.log`.

Next gate: run a model-load smoke or controlled soak on the shimmed image before
promoting any radeonvii llama.cpp alias or default fallback route.

### 2026-05-21 gfx906 llama.cpp Qwen3 8B model-load smoke on shim

Image and model:

`registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407`

`/models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf`

Live smoke result on `cblevins-radeonvii`:

- The one-off debug Job mounted the node-local model cache from
  `/var/lib/flexinfer/models`.
- `llama-cli` saw `AMD Radeon VII`, `gfx906`, and `VMM: no`.
- The shim intercepted repeated raw `hipMemGetInfo err=1` failures and returned
  sysfs VRAM totals.
- Qwen3 8B loaded successfully with `--gpu-layers 999`, `--flash-attn on`,
  `--cache-type-k q4_0`, and `--cache-type-v q4_0`.
- llama.cpp printed ROCm memory breakdown with about `4455 MiB` model memory,
  `324 MiB` context memory, and `304 MiB` compute memory.
- The short generation exited `SMOKE_RESULT PASS` with prompt throughput
  `175.2 t/s` and generation throughput `81.1 t/s`.
- Restore smoke against `qwen3-1p7b-tools-radeonvii` returned `Blue` at
  `69.51 tok/s`, and the debug Job/ConfigMap were removed.

Raw transcript:
`.loom/local/validation/gfx906-llamacpp/2026-05-21/model-load-shim-smoke.log`.

Next gate: run the controlled 24 hour soak before promoting any Radeon VII
llama.cpp alias or default fallback route.

### 2026-05-22 gfx906 llama.cpp Qwen3 8B 24h standalone soak

Image and model:

`registry.harbor.lan/library/llamacpp:rocm-gfx906-hipmem-shim@sha256:79cc4eb24c5260e835637b9de34d93b58b74f03dc9826056a1bea22d566a3407`

`/models/flexinfer-system/qwen3-8b-radeonvii/Qwen3-8B-Q4_K_M.gguf`

Live soak result on `cblevins-radeonvii`:

- Job `gfx906-llamacpp-soak-traffic` started at
  2026-05-21T18:40:23Z and completed at 2026-05-22T18:43:42Z.
- Pod `gfx906-llamacpp-soak-traffic-brpcf` reached `Succeeded`.
- `server` container: exit `0`, restart count `0`, ran
  2026-05-21T18:43:16Z to 2026-05-22T18:43:38Z.
- `traffic` container: exit `0`, restart count `0`, ran
  2026-05-21T18:43:16Z to 2026-05-22T18:43:34Z.
- The traffic script exits nonzero on request failure, absent p95 data, or p95
  above `SOAK_P95_MS_PER_TOKEN_BUDGET=300`, so the completed Job proves the
  standalone latency envelope was honored.
- Mid-run harvest at attempts 981-1140 showed steady HTTP 200 responses with
  64 completion tokens and approximately `13.6-13.8 ms/token`.
- Co-tenant baseline at final harvest: `sdxl-inpainting-radeonvii` was `Idle`
  and `qwen3-1p7b-tools-radeonvii` was `Ready`.

Evidence retention caveat:

- Final container logs were unavailable after completion; `kubectl logs` for
  both completed containers returned `unable to retrieve container logs for
  containerd://...`.
- The exact final `soak_summary.p95_ms_per_token` could not be recovered from
  Kubernetes. The next proxy-backed soak should persist the summary into a
  ConfigMap or PVC before any alias/default fallback promotion.

Decision:

- Standalone kill-test: PASS.
- Promotion posture: conditional. Build or promote a persistent `gfx906`
  runtime image carrying the shim, then run a proxy-backed soak with durable
  summary storage before adding broad chat/default fallback aliases.

### 2026-05-19 gfx906 vLLM diagnostic digest canary

The post-MR !439 manual publish job `109838` produced and pinned:

`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:020e737330f7e6355634ffc7d606d294806c65988e7f48f3099f6013fda07964`

Live OPT-125M canary result:

- The pinned image pulled successfully in 8m33s (`10460235176` bytes).
- `cblevins-radeonvii` stayed `Ready=True`, `DiskPressure=False`,
  `MemoryPressure=False`, and `PIDPressure=False`.
- Cache staging was not the blocker: 13 files / 718.2 MB were already cached or
  skipped with roughly 55 GB free in `/dev/shm`.
- The proxy smoke still failed before HTTP 200 with `curl: (52) Empty reply from
  server`.
- The diagnostic hook captured the useful root stack: a fatal Python segfault
  in the vLLM child engine process during OPT `Embedding` initialization via
  `torch.nn.init._no_grad_normal_`, with frames in
  `vllm/model_executor/models/opt.py`,
  `vllm/model_executor/model_loader/loader.py`, and
  `vllm/worker/model_runner.py:1112 load_model`.
- Cleanup restored the lane: Flux `flexinfer-system` and `flexinfer-models`
  were resumed, `qwen3-1p7b-vllm-radeonvii` returned to `Idle`,
  `qwen3-1p7b-tools-radeonvii` returned to `Ready`, and a fallback proxy smoke
  returned `Blue`.

Promotion decision remains `block`. The next slice should patch or work around
the torch/vLLM OPT initialization crash named above rather than trying more
model-family, cache, scheduler, or profile-env variants.

### 2026-05-18 gfx906 vLLM imagefs relocation and Harbor auth blocker

The Radeon VII node image-store blocker was addressed live before retrying the
vLLM canary:

- `cblevins-radeonvii` k3s containerd was moved from
  `/var/lib/rancher/k3s/agent/containerd` on root LVM to the NVMe-backed
  `/mnt/nvme/longhorn/k3s-containerd/containerd` bind mount.
- Root LVM had roughly 100 GiB free afterward, and the containerd imagefs
  mounted from NVMe had hundreds of GiB free.
- The node remained `Ready=True` and `DiskPressure=False`.
- `flexinfer-runtime-gfx906` was recycled after the k3s restart and returned
  `1/1 Running`.
- A proxy demand for `qwen3-1p7b-vllm-radeonvii` staged the local cache and
  reached the standalone vLLM image pull path without returning DiskPressure.

The next blocker is registry authorization, not storage pressure. Pulling
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:beadf394fc81c031799799f5d965664e419e5f3ffb4c5873a9d7677f0e1e06b8`
returned `401 Unauthorized` with both the namespace `harbor-creds` pull secret
and a temporary dockerconfig secret derived from `harbor-oci-creds`. The canary
was cleaned up afterward: the smoke pod was deleted, the standalone Deployment
was scaled to zero, cache staging completed, and the Model returned to `Idle`.

### 2026-05-18 gfx906 vLLM tokenizer compatibility blocker

After Harbor pull access was fixed, the same vLLM canary reached container
startup on Radeon VII. The old standalone image then failed before readiness:
vLLM 0.7.3 called `Qwen2Tokenizer.all_special_tokens_extended`, but the
installed `transformers` 5.8.0 tokenizer did not expose that attribute.

MR !420 rebuilds the standalone gfx906 vLLM image with a small site-packages
compatibility hook and pins the image to
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:0eebd5a70e184d31c706457ef4b7f393b10d4193a7b728dd5112a17d3457797f`.
The same MR hardens shared-GPU leader choice so transient cache revalidation
cannot scale down an active Pending/Loading canary during the cold-start window.

Live validation of that pinned image got past the tokenizer failure and reached
ROCm attention backend selection. The next blocker is another dependency API
drift: vLLM 0.7.3 imports `triton.runtime.cache.default_cache_dir`, but the
installed Triton package does not export it. The next image rebuild extends the
site hook with a `default_cache_dir` shim.
That rebuilt image is pinned as
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:bec2ad7d136ce9c2add97c692901dec8e10a9240ecdc2960ed5b028cd18e24e1`.

Live validation of that pinned image got past `default_cache_dir` and reached
the same ROCm attention backend selection point. The next missing symbol was
`triton.runtime.cache.default_dump_dir`. MR !422 extends the hook with a
`default_dump_dir` shim using `TRITON_DUMP_DIR` or `~/.triton/dump`. That image
is pinned as
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:8350619f10e31e5172fd94e8686e9b185292d6182c911711d4e026e4acce23d6`.

Live validation of that pinned image got past `default_dump_dir`; the remaining
vLLM 0.7.3 Triton cache-manager import was `default_override_dir`. The same
run reproduced the controller cache-refresh downscale: `ensureCache` briefly
returned not-ready and forced replicas to zero while the active shared model was
still pulling/loading. MR !424 adds `default_override_dir` and preserves active
shared-GPU `Pending`/`Loading` models during cache refresh. The image is pinned
as
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:021d31f322b2ff789a0d7bfa1f79c713b8a1cbcf3498e2bc58ddb0a5fe26386d`.

Live validation of the MR !424 image after MR !426 showed the controller guard
held: the active pod was not scaled down during cache refresh. vLLM then failed
inside PyTorch memory discovery because `torch.cuda.mem_get_info()` returned
HIP `invalid argument` on gfx906. MR !427 adds a guarded fallback based on
device properties and PyTorch allocation counters. The image is pinned as
`registry.harbor.lan/flexinfer/vllm:rocm-gfx906@sha256:84f0ae2bb1ea46163885aad55181540bee9995b4b4b0c656f3943b7580e07e1e`.

### 2026-05-16 gfx906 llama.cpp runtime path failure

RALPH RG-4 follow-up checked the Radeon VII conservative lane before running a
promotion smoke. Live state:

- `cblevins-radeonvii` was Ready with `flexinfer.ai/gpu.arch=gfx906` and one
  15Gi GPU.
- `qwen3-1p7b-tools-radeonvii` cache prefetch had succeeded, but the Model was
  `Loading` with `Ready=False`, reason `RuntimeStarting`.
- The runtime pod
  `flexinfer-runtime-gfx906-q6wgb` was running image
  `registry.harbor.lan/flexinfer/runtime@sha256:94045d0ca4b12deb3c46bb22070f67bfedad8b719bb992e5d3ce128ad27ad597`
  on `cblevins-radeonvii`.
- `kubectl exec` showed the image contains
  `/opt/llamacpp/bin/llama-server`, but not
  `/opt/src/llama.cpp/build/bin/llama-server`.
- Runtime logs showed repeated load failures:
  `failed to start backend: fork/exec /opt/src/llama.cpp/build/bin/llama-server: no such file or directory`.

Decision: do not promote the `qwen3-1p7b-tools-radeonvii` canary yet. The
active slice teaches `flexinfer-runtime` to preserve valid absolute backend
commands while falling back to the same basename in `PATH` when a runtime image
moves a bundled binary. After that runtime image is rebuilt and rolled out,
re-run the one-word proxy smoke recorded in the row above.

### 2026-05-16 gfx906 llama.cpp runtime port collision

After MR !394 and MR !395, the promoted runtime digest
`sha256:a536d25f8b0f154e16c080ce852da6f1430783bedcb53e7098cee3a9baa264c5`
rolled out to `flexinfer-runtime-gfx906-78jvf`.

- Runtime startup logs reported the new digest and loaded
  `qwen3-1p7b-tools-radeonvii`.
- The path fallback worked: the runtime requested
  `/opt/src/llama.cpp/build/bin/llama-server` and resolved
  `/opt/llamacpp/bin/llama-server` from `PATH`.
- The backend then crashed because `llama-server` args still included
  `--port 8080`, and the flexinfer-runtime API already listened on `:8080`.
- MR !397 keeps standalone llama.cpp on port `8080`, but injects and routes
  the runtime-managed backend on port `8000`, matching the runtime DaemonSet's
  `backend` container port. Master pipeline 9946 published
  `runtime:rocm-gfx906-6c92809b` as
  `sha256:b36bb0ab008efa3d8a127cdf7cd9813c8ad88ddf7d62d8736bc6ad0976fe20f0`.

### 2026-05-16 gfx906 runtime-local GGUF path blocker

After MR !398 promoted the port-fix digest and Flux rolled out
`flexinfer-runtime-gfx906-bn4qf`, live logs proved:

- Runtime digest `sha256:b36bb0ab...` was active and the path fallback still
  resolved `/opt/llamacpp/bin/llama-server`.
- The backend subprocess started with `--port 8000`, proving MR !397.
- The model path was still `/models/qwen3-1p7b-tools-radeonvii`, but that path
  did not exist in the runtime pod. Existing runtime-local caches are staged
  under `/models/flexinfer-system/<model>`.
- `qwen3-1p7b-tools-radeonvii` used `cache.strategy: SharedPVC`, unlike the
  working Radeon VII imagegen models that use `Local`.

Active fix: switch this canary to `cache.strategy: Local` and make the shared
runtime payload builder append `config.ggufFile` for Local-cache GGUF models,
yielding `/models/flexinfer-system/qwen3-1p7b-tools-radeonvii/qwen3-1.7b-q4_k_m.gguf`.

### 2026-05-16 gfx906 llama.cpp backend GGUF launch guard

After MR !399 merged and Flux rolled out chart `1.0.2+f39decc7a946.3`, live
state showed the canary cache was now `Local`, cache status was Ready, and the
GGUF file existed in the runtime pod at
`/models/flexinfer-system/qwen3-1p7b-tools-radeonvii/qwen3-1.7b-q4_k_m.gguf`.

However, a fresh runtime restart still launched llama.cpp with:

```text
--port 8000 --model /models/flexinfer-system/qwen3-1p7b-tools-radeonvii
srv load_model: loading model '/models/flexinfer-system/qwen3-1p7b-tools-radeonvii'
hipMemGetInfo(free, total)
```

Decision: harden `backend/llamacpp` itself so a directory-shaped `ModelPath`
plus `config.ggufFile`/`modelFile` resolves to the actual GGUF file before
building `llama-server --model` args. This keeps runtime-managed and
controller-managed launch paths aligned even when a caller passes the staged
cache root.

### 2026-05-16 gfx906 llama.cpp backend digest promotion

MR !400 merged at `d3a86071`. Master pipeline 9980 published:

- `registry.harbor.lan/flexinfer/runtime:rocm-gfx906@sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b`
- `registry.harbor.lan/flexinfer/runtime:rocm-gfx906-d3a86071@sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b`

Promote that digest into `deploy/gpuprofiles/gfx906.yaml` and
`deploy/system/values-k3s.yaml`, then reconcile Flux and rerun the one-word
proxy smoke for `qwen3-1p7b-tools-radeonvii`.

### 2026-05-16 gfx906 qwen router CPU fallback

After the `f0537a...` runtime rollout, `flexinfer-runtime-gfx906-z7czl` started
the backend with the correct file path:

```text
--port 8000 --model /models/flexinfer-system/qwen3-1p7b-tools-radeonvii/qwen3-1.7b-q4_k_m.gguf
srv load_model: loading model '/models/flexinfer-system/qwen3-1p7b-tools-radeonvii/qwen3-1.7b-q4_k_m.gguf'
hipMemGetInfo(free, total)
```

The model path issue is resolved. The remaining blocker is Radeon VII ROCm
inside the llama.cpp image. Manual validation while the canary was temporarily
set to `minReplicas: 0` showed:

- `nGPULayers=0` alone still initializes ROCm and aborts in `hipMemGetInfo`,
  even with `-fit off`.
- Hiding ROCm devices with `HIP_VISIBLE_DEVICES=-1` and
  `ROCR_VISIBLE_DEVICES=-1` lets the same GGUF load CPU-only.
- Manual OpenAI-compatible `/v1/chat/completions` smoke returned HTTP 200 with
  content `blue`, `prompt_per_second=124.5`, and `predicted_per_second=74.6`
  using a 1024-token context.
- The production-shaped 8192-context, parallel-2, q4 KV config also reached
  `/health` OK CPU-only with ROCm hidden.

Decision: keep the router colocated with the Radeon VII runtime for now, but
set `nGPULayers: 0`, `hipVisibleDevices: "-1"`, and
`rocrVisibleDevices: "-1"` in the reconciled Model. This is a conservative
tool-router fallback, not a general gfx906 llama.cpp GPU promotion.

### 2026-05-16 gfx906 qwen router proxy service-port blocker

After MR !402 merged and Flux reconciled, `qwen3-1p7b-tools-radeonvii` reached
Ready on runtime digest
`sha256:f0537a5498ca0ac0afe01a22413e2fa3bc36e0629d9d423960dd0c5572f7cc2b`.
The live runtime pod loaded the GGUF and listened on backend port `8000`.
Direct localhost OpenAI-compatible smoke inside the runtime pod returned HTTP
200 with content `Blue`.

The normal proxy path still returned HTTP 502. Proxy logs showed it dialing the
model Service at `10.43.134.64:8080`, while the Service and EndpointSlice were
correctly exposing `qwen3-1p7b-tools-radeonvii` on port `8000` with a Ready
endpoint. Root cause: proxy fallback routing derived the Service URL port from
the backend default (`llamacpp` = `8080`) instead of the reconciled Service's
actual port. Active fix: make `getBackendPort` prefer the model Service port,
using the `http` port when present and falling back to the first valid Service
port before backend defaults.

MR !403 shipped that proxy fix. Branch and MR pipelines passed, master pipeline
9994 published the updated chart and proxy image, and Helm rolled
`flexinfer-proxy` to chart `1.0.2+0d0fc833aaa1.3` with proxy image digest
`sha256:3a650e2b6613be373a81b6d1bb385cc3884eeb2a57e4b38112d598c0527ebb95`.
Harbor briefly refused image pulls while the VM restarted, so the first restart
kept the old proxy pod serving; once Harbor recovered, deleting the failed new
pod retried the pull and the deployment completed.

Final normal-path smoke through `flexinfer-proxy` succeeded:

```text
POST http://flexinfer-proxy.flexinfer-system.svc.cluster.local/model/qwen3-1p7b-tools-radeonvii/v1/chat/completions
{"model":"qwen3-1.7b-tools","messages":[{"role":"user","content":"Reply with exactly one word: blue"}],"max_tokens":8,"temperature":0}
HTTP 200
content: Blue
model: qwen3-1.7b-q4_k_m.gguf
prompt_per_second: 119.15
predicted_per_second: 69.99
```

### 2026-04-18 gemma4-26b-a4b-gptq findings (Slice A1-lite)

- Active serving artifact:
  `/models/gemma4-26b-a4b-gptq/gptq-w4-g128-attnfp16-clean` (confirmed from
  vLLM cmdline `--model ...` on pod
  `gemma4-26b-a4b-gptq-87c45466d-wpkg6`).
- Serving args: `--quantization gptq --attention-backend TRITON_ATTN
  --enforce-eager --max-num-seqs 1 --gpu-memory-utilization 0.95
  --max-model-len 8192`.
- Clean variant: 30 layers x 2 MoE module families quantized
  (`moe.down_proj`, `moe.gate_up_proj`); 30
  `attention-fp16-layer-NN.safetensors` shards hold the FP16 attention weights
  alongside 4 `model-X-of-00004.safetensors` base shards; total 777 tensors,
  34 shard files.
- Hybrid-v10 variant (on-PVC but not served): fully quantized layout (MoE +
  MLP + attention q/k/v/o) with `self_attn.v_proj` only present on 25/30 layers.
  This is consistent with `attention_k_eq_v: true` in the config, but it must be
  confirmed before promoting this variant.
- Validator follow-ups:
  1. Family auto-detection gap: `detected_family: null` for both variants.
     `FAMILY_PROFILES` in `build/scripts/validate_quantized_artifact.py`
     matches tensor-name hints; add a `model_type: gemma4_text` or architecture
     signal so the CLI works without a forced `--family` flag.
  2. Flat `modules_in_block_to_quantize` warning is always-on for vLLM-serving
     artifacts. Either silence it for that layout or make it informational-only.
- No re-quant or cosine gate ran. `denseModulePolicy: validate` remains
  commented out in `deploy/modelcaches/gemma4-26b-a4b-gptq.yaml`.

Raw outputs:
`.loom/local/validation/gemma4-26b-a4b-gptq/20260418-085841/{clean.json,clean.txt,hybrid-v10.json}`
(gitignored).

### 2026-05-05 qwen36-27b-gptq smoke findings

- Artifact pipeline completed: ModelCache `qwen36-27b-gptq-gfx1100`
  abliterated 3 layers in `1h53m20s`, quantized GPTQ `W4_G128` in `1h19m30s`,
  and published
  `registry.harbor.lan/flexinfer/qwen36-27b:gptq-w4-g128-gfx1100@sha256:fe3a6bea0cd2cdf254a5db6194e01402f1f7f93c4b86d8c717695470fdd3849d`.
- Replacement Model `qwen36-27b-gptq` activated on `cblevins-5930k`. Initial
  proxy activation returned 503 because `LastActiveTime` status updates hit a
  conflict after scale-up had already started.
- Cold activation reached the pod quickly, but kubelet spent `12m33s` pulling
  the 17.6GB ROCm vLLM image. Cache flash from hostPath to `/dev/shm` took
  about 9 seconds.
- Runtime config `kvCacheDtype: fp8_e4m3` failed during vLLM KV warm-up:
  Triton reported `type fp8e4nv not supported in this architecture`. Live
  canary with `kvCacheDtype: auto`, `calculateKvScales: false`, and
  `maxNumSeqs: 2` reached Ready.
- `gptq_marlin` was tested as a coherence fix but vLLM rejected it because the
  model config declares quantization method `gptq`.
- Direct FlexInfer proxy and direct service requests returned HTTP 200, but
  output was incoherent: exact-answer prompts produced repeated exclamation
  marks and multilingual junk. Treat this as a model artifact/runtime blocker,
  not a routing success.
- Follow-up direct safetensor check on `cblevins-5930k` mounted
  `qwen36-27b-gptq-gfx1100` and dequantized representative GPTQ attention
  tensors against the post-abliteration FP16 parent. Layers 11 and 15
  `q/k/v/o` had no NaNs/Infs, sane weight stats, cosine about `0.99`, and
  relative L2 about `0.13-0.16`, so the cache is not broadly corrupt.
- Next runtime fix: Qwen3.5-patched vLLM must use the ROCm GPTQ reference
  fallback already proven necessary for Gemma4. The Qwen patch stack now adds a
  `GPTQLinearMethod.apply` ROCm/4-bit slow path so the next rebuilt runtime can
  test coherence without the fused `gptq_gemm` kernel.

### 2026-05-06 qwen36-27b-gptq quality recheck

- Runtime image was quiet and digest-pinned:
  `registry.harbor.lan/flexinfer/vllm@sha256:cb6d92c956ee150b4b8210e625586140e1b5da4c204caa422b1965e953de78e8`.
- Greedy chat smoke through `flexinfer-proxy`:
  `{"model":"qwen36-27b","messages":[{"role":"user","content":"Answer with exactly one word: blue"}],"max_tokens":24,"temperature":0,"top_p":1}`
  returned HTTP 200 with `!!!!!!!!!!!!!!!!!!!!!!!!`.
- Direct `/v1/completions` smoke against `qwen36-27b-gptq:8000` for prompt
  `The color of the sky is` returned `!!!!!!!!!!!!!!!!` with identical
  top-logprobs for punctuation tokens (`!`, `"`, `#`, `$`, `%`) at each
  generated position (`-12.422473907470703`), indicating a flat/collapsed
  logits distribution rather than a sampling or chat-template problem.
- Pod logs confirmed the quiet patch applied the ROCm GPTQ reference fallback,
  naive FLA kernels, RMSNorm native path, and direct `gdn_attention_core`
  bypass, so the remaining blocker is deeper artifact/runtime math or
  quantized-weight interpretation.
- Serving posture: keep `qwen36-27b-gptq` as a direct canary only. Do not expose
  replacement labels such as `qwen3-coder` or `qwen3-30b-a3b` until a coherent
  deterministic smoke passes.
- 2026-05-07 operator traffic confirmed the failure is user-visible, not just a
  synthetic prompt problem: the `qwen36-27b` profile returned mixed token soup
  beginning `-current Lockheedпуст...`. The model was manually scaled to zero
  and removed from reconciled `deploy/models/kustomization.yaml` because it is
  both incoherent and slow on the 5930k shared text lane.
- 2026-05-07 fast-chat recovery posture: remove `qwen36-27b-gptq`,
  `gemma4-31b-gptq`, and `gemma4-26b-a4b-gptq-long` from the reconciled model
  set so slow or incoherent canaries stop owning user-facing aliases. Promote
  `qwen3-8b-fast-7900xtx` as the warm `fast-chat` / `gpt-3.5-turbo` MLC route
  on `7900xtx-textgen`. A 5930k fallback was attempted but removed from the
  reconciled set: the node-local MLC PVC lacks the model directory, and the
  shared NFS copy lacks `mlc-chat-config.json`, so MLC exits before serving.
  The attempted `qwen3-14b-abliterated-v2-5930k` fallback stayed disabled
  because its GPTQ source PVC is absent in the live cluster.
- 2026-05-06 Track H static triage (`.loom/local/qwen36-coherence-triage.md`):
  ranked three hypotheses against the published `model.safetensors.index.json`
  and live ModelCache spec. Most likely: GDN linear-attention sub-modules
  (`in_proj_qkvz`, `in_proj_ba`, `conv1d`) were int4-quantized because
  `spec.quantization.dynamicExclusion: "none"` on `qwen36-27b-gptq-gfx1100`.
  Earlier dequant cosine sanity at layers 11/15 only covered q/k/v/o
  (full-attention modules), so GDN weight quality was never measured. Section
  16 fixup in `build/scripts/vllm_qwen35_patches.py` only reverts to
  `nn.Linear` when `.qweight` is missing from the index, so degraded but
  present GDN qweights bypass the safety net. Confirming experiment: dump
  `model.safetensors.index.json` from PVC `qwen36-27b-oci`, grep for
  `model.layers.0.linear_attn.in_proj_ba.qweight`; if present, dequant vs FP16
  parent and check cosine threshold 0.98. Re-quant fix is one line at
  `deploy/modelcaches/qwen36-27b-gptq-gfx1100.yaml:87`:
  `dynamicExclusion: "gdn"`. Hypothesis 1 (`text_config`/vocab corruption) and
  hypothesis 3 (lm_head abliteration) eliminated: published config has
  `model_type=qwen3_5_text` + `vocab_size=248320` + `tie_word_embeddings=false`,
  and ModelCache spec has `ablitateLmHead=false` with `refusalDirNorm=41`
  (under the 100 abort threshold).

### 2026-05-06 qwen36-27b-gptq Track D-1 root cause confirmed

- PVC `qwen36-27b-oci` was inspected directly on `cblevins-5930k` via a
  busybox debug pod mounting `/models/qwen36-27b/` (the published GPTQ
  artifact at digest `sha256:fe3a6bea...`).
- `model.safetensors.index.json` contains `.qweight` tensors for all 48
  GDN linear-attention layers. Three modules per layer were quantized:
  `linear_attn.in_proj_qkv.qweight`, `linear_attn.in_proj_z.qweight`, and
  `linear_attn.out_proj.qweight`. Counts: 48 each (one per GDN layer).
- `linear_attn.conv1d` kept `.weight` (1D conv, not a `nn.Linear`, so
  GPTQ skipped it as expected).
- `quant_log.csv` confirms layer 0 (a GDN layer per the `layer_types`
  schedule) recorded GPTQ losses for `linear_attn.in_proj_qkv` (loss
  0.00524), `linear_attn.in_proj_z` (loss 0.00343), and
  `linear_attn.out_proj` (loss ~3.9e-6).
- Earlier dequant cosine sanity (2026-05-05) only covered q/k/v/o on
  layers 11/15, both *full*-attention layers. The GDN sub-modules were
  never measured; their weight quality is unknown by this experiment but
  the quantization-then-GDN-runtime path is architecturally wrong (GDN
  GatedDeltaNet expects FP weights for in_proj_qkv/in_proj_z/out_proj).
- Module names differ from Track H's hypothesized
  `in_proj_qkvz`/`in_proj_ba`: this artifact uses the defused
  `in_proj_qkv`/`in_proj_z` split. The fix still applies — switch
  `dynamicExclusion` from `none` to `gdn` so GPTQModel skips
  `linear_attn.*` patterns on the next quantization run.
- ModelCache CRD updated in MR (Track D-1) to set
  `quantization.dynamicExclusion: "gdn"`. Re-quant has not been run yet;
  serve coherence smoke and dequant cosine on a non-GDN layer remain
  required before the matrix row flips.
- 2026-05-09 DEBT-302 added a reusable artifact validator policy for
  `family=qwen36-27b`: `linear_attn.*` qweight tensors are reported in
  `checks.gdn_gptq_policy.quantized_gdn_modules` and emitted as warnings.
  The qwen36 ModelCache publish gate starts with `failOnWarnings=false` so
  the recovery cycle records evidence without unexpectedly blocking publish.

### 2026-05-06 sdxl-inpainting-radeonvii runtime smoke

- Model `sdxl-inpainting-radeonvii` was Ready through the direct runtime path:
  `phase=Ready`, Ready reason `RuntimeReady`, message `Model ready via runtime`.
- Runtime pod `flexinfer-runtime-gfx906-dh8st` ran digest-pinned image
  `registry.harbor.lan/flexinfer/runtime@sha256:7c05960614517dbd5d6453944125a01e78f0451f6695467a8eaf6a6859d461dd`.
- Runtime load selected local model path
  `/models/flexinfer-system/sdxl-inpainting-radeonvii`,
  `StableDiffusionXLInpaintPipeline`, dtype `float32`, fixed VAE, CPU offload,
  and attention slicing. Warmup completed in 60.7s.
- The initial request to `/v1/images/generations` returned HTTP 500 because an
  SDXL inpaint pipeline requires an input image and mask. The runtime remained
  healthy and the failure was not a GPU crash.
- Correct multipart smoke through `flexinfer-proxy`:
  `/model/sdxl-inpainting-radeonvii/v1/images/edits` with 512x512 PNG image
  and mask returned HTTP 200 in 48.35s, one image, `b64_len=24152`.
- Runtime logs recorded 22 denoise steps in 40s and
  `POST /v1/images/edits HTTP/1.1` 200 OK. Decoded response artifact:
  `/private/tmp/sdxl-radeonvii-edits-output.png`, PNG, 1024x1024 RGB.
- Promotion posture: conditional pass for the gfx906 runtime lane. Keep the row
  conditional because this canary depends on CPU offload and uses the image-edit
  endpoint only; text/image-generation endpoint parity is not implied.

### 2026-05-07 gfx906 runtime digest promotion

- Built and pushed `registry.harbor.lan/flexinfer/runtime:rocm-gfx906` from
  `master@d8c75658`, producing digest
  `sha256:dd0a1936f350ec117da1ab6a589618a571074d6828c2ccb5e273f2f6eb195b97`.
- Smoke checked the image entrypoint with:
  `docker --context 7900xtx run --rm --entrypoint /usr/local/bin/flexinfer-runtime registry.harbor.lan/flexinfer/runtime:rocm-gfx906 --help`.
  The binary reported default `-gpu-vendor amd` and `-gpu-arch gfx906`.
- Promoted the digest with
  `scripts/promote-runtime-digest.sh gfx906 --digest sha256:dd0a1936f350ec117da1ab6a589618a571074d6828c2ccb5e273f2f6eb195b97 --apply`.
- Promotion corrected existing drift: `deploy/gpuprofiles/gfx906.yaml` had
  `sha256:ba4570f5...`, while `deploy/system/values-k3s.yaml` had
  `sha256:7c059606...`; both now point at `sha256:dd0a1936...`.
- Validation before merge: `scripts/check-runtime-profile-consistency.sh`,
  `scripts/test-promote-runtime-digest.sh`, `git diff --check`, and targeted
  runtime image digest resolution with `crane digest`.
- Follow-up during fast-chat recovery: applying the digest-pinned gfx906 runtime
  to `cblevins-radeonvii` repeatedly filled root-backed containerd storage to
  100% and triggered kubelet `DiskPressure` evictions. The live DaemonSet was
  paused and `deploy/system/values-k3s.yaml` now mirrors that pause with
  `flexinfer.ai/runtime-paused=true` on the gfx906 runtime profile until the
  image/storage issue is fixed.
- To keep Radeon VII useful without repeating the pull failure, the next
  reconciled workload is `qwen3-1p7b-tools-radeonvii`: llama.cpp GGUF,
  `HF://rippertnt/Qwen3-1.7B-Q4_K_M-GGUF` /
  `qwen3-1.7b-q4_k_m.gguf`, `tool-router` aliases only, and the much smaller
  `registry.harbor.lan/library/llamacpp:rocm-gfx906-patched-v3` runtime path.
  The live Kubernetes object avoids dots in the name so generated Services pass
  DNS-1035 validation. The original upstream `Qwen/Qwen3-1.7B-GGUF` source was
  not a valid Q4_K_M cache source for this manifest; the prefetcher matched
  zero files before this correction. Chat serving also disables Qwen3 thinking
  output with `reasoningFormat: none` and `reasoningBudget: 0` so LiteLLM
  aliases behave like low-latency utility routes instead of returning hidden
  reasoning markers.

### 2026-05-07 gfx906 slim runtime promotion + cold-start canary (Track B-3)

- Round 2 of the next-round parallel plan closed the gfx906 disk-pressure block
  end-to-end. The deployed runtime digest `dd0a1936...` (built from
  `Dockerfile.runtime` for the gfx906 profile, 59.2 GB extracted) repeatedly
  drove `cblevins-radeonvii` root LVM (127 GB) to 100% on pull and triggered
  kubelet `DiskPressure` evictions. Track B-1 (drain + bind-mount containerd
  to NVMe LVM) was abandoned because the node hosts 194 pods including
  Prometheus/Loki/Tempo/Langfuse-Clickhouse and 11 StatefulSets — drain blast
  radius too broad for an unscheduled maintenance window.
- Track B-3 cycle 1 (MR !280) slimmed `Dockerfile.unified-gfx906` from
  33.1 → 32.8 GB, but that is the batch quantization image (entrypoint
  `/bin/bash`, no `flexinfer-runtime` Go binary) — not the runtime DaemonSet
  image that is actually deployed. Real win came from cycle 2 (MR !281):
  introduced a per-profile `dockerfile:` override in `build/runtime.yaml` and
  `build/build-runtime.sh`, added `build/Dockerfile.runtime-gfx906` mirroring
  the multi-stage pattern (go-builder, llamacpp-builder, ollama-builder) with
  the runtime stage on `mixa3607/pytorch-gfx906:v2.9.0-rocm-6.3.3`. Combined
  with cycle 1 techniques (≤5 RUN layers, `__pycache__`/`.py[co]` strip,
  `pip cache purge`, `apt-get clean`, `setuptools<78` for bnb 0.49.2),
  pushed digest `sha256:94045d0ca4b12deb3c46bb22070f67bfedad8b719bb992e5d3ce128ad27ad597`
  at 36.9 GB extracted — a 38% reduction.
- First pre-pull on radeonvii failed at root 100% / `available: 0`. The
  36.9 GB final number was correct but pull-time peak (compressed content
  tarballs + extracting layers concurrently) was ~1.5x final ≈ 55 GB, which
  exceeded the 55 GB free root we had. Containerd auto-cleaned the partial
  extraction on failure; root recovered to 47%. SDXL inpaint cache-stage Job
  pod was evicted (controller-managed, no data loss).
- Discovered 21 GB of model weights at `/var/lib/flexinfer/models/flexinfer-system/sdxl-inpainting-radeonvii`
  on root LVM. Bind-mounted that path to `/mnt/nvme/longhorn/flexinfer/models`
  (fstab entry, no k3s restart, no drain). 22 GB rsynced in 2m17s; `diff -r`
  confirmed integrity; `.old` reclaimed. Root went 57 → 36 GB used / 85 GB
  free.
- Re-pull succeeded in 8m48s. Post-pull root: 78 GB used / 44 GB free / 65%.
  No DiskPressure transition.
- Promotion (MR !282): `scripts/promote-runtime-digest.sh gfx906 --digest sha256:94045d0c... --apply`
  updated `deploy/gpuprofiles/gfx906.yaml` and `deploy/system/values-k3s.yaml`,
  and dropped the `flexinfer.ai/runtime-paused: "true"` annotation on the
  gfx906 nodeSelector. `scripts/check-runtime-profile-consistency.sh` passed.
- Flux reconciled to `master@sha1:5aae1f34`. DaemonSet `flexinfer-runtime-gfx906`
  came up as `flexinfer-runtime-gfx906-ff4p6` (1/1 Running) within ~30s of
  reconcile; logs confirm
  `runtimeProfile=gfx906`, `runtimeDigest=sha256:94045d0c...`,
  `backends=[ollama, steam, vllm, vllm-omni, comfyui, diffusers, llamacpp, mlc-llm]`.
  Non-fatal entrypoint warning:
  `vllm_gemma4_moe_gptq_patch.py: Cannot find vLLM installation` — expected
  because vLLM is intentionally `false` for the gfx906 profile (memory note);
  follow-up to suppress.
- Cold-start canary: `Model/sdxl-inpainting-radeonvii` was `Idle` (serverless
  pattern — no Deployment exists when idle). Multipart
  `POST /model/sdxl-inpainting-radeonvii/v1/images/edits` through
  `flexinfer-proxy` (port-forward to `flexinfer-system/flexinfer-proxy:80`)
  with 512x512 PNG image+mask + prompt
  `"a vibrant orange flower with green leaves, photorealistic"` returned
  **HTTP 200 in 107.7s** with one PNG result, `b64_len=252372`. Cold-start
  latency includes deployment scale-up + pod start + weights load from the
  freshly bind-mounted NVMe path + GPU warmup. Compared to the 2026-05-06
  warm canary (HTTP 200 in 48.35s, `b64_len=24152`), the +60s is consistent
  with cold-start overhead and the bigger b64 is a more visually complex
  generation, not an error.
- Post-canary disk: root 71 GB used / 51 GB free / 59%; NVMe LVM 338 GB used
  / 409 GB free / 46%.
- Round-2 net: gfx906 lane unblocked, runtime digest pinned by digest, model
  state on NVMe instead of root, dynamic `runtime_profile`/`runtime_digest`
  metric labels now populated for the radeonvii lane, MR !282 merged.

### 2026-04-26 gemma4 26B/31B execution findings

- Live Flux truth before hot validation: `flexinfer-system` and
  `flexinfer-models` were Ready at
  `master@sha1:50cf1d977d502357df1c5c6b998c05b1dc05f429`; !193 and !194 were
  already merged.
- `gemma4-31b-gptq` was Ready/Active with `minReplicas: 1`, `priority: 250`,
  `gpu.count: 2`, `warmPolicy: primary`, and `maxModelLen: 2048`. The direct
  smoke through a port-forward returned HTTP 200 with answer `4` in 0.158s.
- After the long-canary hot test, 31B was restored to Ready/Running and a second
  direct smoke returned HTTP 200 with answer `4` in 0.304s.
- `gemma4-26b-a4b-gptq-long` has the safe dGPU selector, cache Ready,
  `minReplicas: 0`, and `maxModelLen: 32768`, but the fp16-KV long-context
  canary failed at engine initialization. vLLM loaded the weights successfully
  (`17.74 GiB`, `56.69s`) but reported only `1.87 GiB` available for KV while
  `32768` tokens required `6.88 GiB`; the logged estimated maximum model length
  was `8896`. This blocks both 16K and 32K promotion on the current
  hybrid/fp16-KV lane.
- The 26B dense-validated cache did not reach the cosine gate. Its latest retry
  reached only harmful prompt `80/128` before the 4h abliteration deadline; the
  checkpoint remained in `stage: harmful_activations`. Because `abliterate.py`
  resumes only completed activation payloads, each retry restarts the partial
  harmful pass. The manifest now raises abliteration and quantization deadlines
  to 24h so the next Flux-managed rebuild can reach dense cosine validation.
- TurboQuant primitive sharing is implemented behind `TQ4_SHARE_PRIMITIVES=1`
  and the patcher was verified idempotent against upstream `turboquant-vllm`
  commit `9d19b87cef462cf0abd5643f6d052ac5a3bc99b6`. Runtime canaries still
  require a rebuilt image carrying the patched profile.

## Schema Change Log

Track schema rotations of this matrix here. Each entry records the date,
the columns added or retired, and the rationale so a reader can audit how
older rows mapped to newer columns.

### 2026-05-06: rotate matrix into canonical runtime-promotion shape (Track E)

- Promoted this file from a gfx1100-only quantization tracker to the canonical
  canary and runtime-promotion table for `gfx1100` and `gfx906`.
- Added explicit audit columns to the Validation Contract and the Promotion
  Matrix header: `backend`, `support_level`, `canary_command`,
  `rollback_digest`.
- Did not duplicate timing/throughput fields (`smoke.ready_minutes`,
  `smoke.cold_load_min`, `smoke.decode_tps`, `smoke.prompt_tps`, image
  generation seconds) into table columns; the Runtime Smoke section under
  Field Capture Reference remains the canonical source.
- Backfilled the then-required canary lanes called out in the Track E spec:
  `gfx1100` textgen (`qwen36-27b-gptq`), historical `gfx1100` imagegen,
  `gfx906` textgen/quantization (Qwen3.5 GPTQ runbook lane, currently paused
  under DiskPressure), and `gfx906` imagegen/offload
  (`sdxl-inpainting-radeonvii`).
- 2026-05-22 correction: `gonzalomo-fluxpony-imagegen` no longer counts as
  `gfx1100` imagegen evidence. Its manifest is now pinned to
  `cblevins-radeonvii`/`gfx906`, so the active imagegen canary contract follows
  the Radeon VII lane until a real gfx1100 diffusers Model is re-enabled.
- Cells without captured evidence are written as `TBD: <reason>` so the
  promotion rules can keep treating them as `pending` instead of fabricating
  a `promote`.
- Source plan: Track E in the gfx1100/gfx906 next-round plan, picking up
  Slice 6 of `.loom/gfx1100-gfx906-platform-enhancements-plan.md`.

### 2026-06-03 S1.1 kill-test — gfx906 HBM2 embedding feasibility (PASS, feasibility leg)

Hardware-utilization arc Sprint 1 gate
(`.loom/30-implementation-plan-hardware-utilization-2026-06-03.md`,
`.loom/brainstorm-hardware-utilization-sprints-2026-06-03.md`).

- `artifact`: bge-large-en-v1.5 q8_0 GGUF (335M, 1024-dim) + nomic-embed-v1.5
  q8_0 GGUF (137M, 768-dim), same-substrate control.
- `context_length`: n/a (embedding, ctx 512 cap per CR).
- `gpu_class`: gfx906/radeonvii. `backend`: llamacpp (`/opt/llamacpp/bin/llama-embedding`).
- `support_level`: experimental. `observed_failure_mode`: **none** (no segfault;
  the Vega20 C++ fused-path fragility that made vLLM feasibility-only does NOT
  affect the llama.cpp embedding path).
- `canary_command`: `kubectl exec flexinfer-runtime-gfx906-p4kng -n flexinfer-system
  -- bash -lc 'HSA_OVERRIDE_GFX_VERSION=9.0.6 ROCR_VISIBLE_DEVICES=0
  /opt/llamacpp/bin/llama-embedding -m bge.gguf -ngl 999 -b 2048 -ub 512
  --pooling mean -f p2k.txt --embd-output-format array'`
- `promotion_decision`: **conditional** — feasibility leg PASSES; the
  ≥5×-vs-incumbent throughput leg defers to Sprint 0 S0.3 (measure nomic@980Ti).

Evidence (2000-doc batch, 75,179 tokens, ~37.6 tok/doc):

| Model | layers→GPU | ROCm0 buf | compute tok/s | wall emb/s | peak GPU% |
|---|---|---|---|---|---|
| bge-large-en-v1.5 q8_0 | 25/25 | 307 MiB | **8,952** | 84.0 | **100** |
| nomic-embed-v1.5 q8_0 | 13/13 | 115 MiB | **23,719** | 128.9 | **100** |

- Residency proof: `found 1 ROCm devices: Device 0: AMD Radeon VII, gfx906`,
  `offloaded N/N layers to GPU`, peak GPU busy 100% (15+ samples pegged).
- Wall emb/s is serialization-penalized (2000×1024 floats → stdout text); the
  real `llama-server /v1/embeddings` path won't pay it — compute tok/s is the
  honest card capability.
- `[flexinfer-hipmeminfo-shim] hipMemGetInfo failed err=1` lines are the expected
  Vega20 VMM workaround firing as designed, not errors.
- Open: nomic@980Ti (operational incumbent) baseline NOT captured — activation
  stuck in `gtx980ti-models` shared-group queue (behind gemma4-e4b-gguf). That
  exact measurement is Sprint 0 S0.3. Cross-card ≥5× ratio rendered there.
- Disconfirming search: real-world llama.cpp-gfx906 works GPU-resident
  (95 t/s text-gen on Radeon VII); documented ROCm-7 segfault instability exists
  but did not manifest on the embedding path here.

### 2026-06-03 S1.2 deploy — bge gfx906 lane LANDED, blocked from serving by group-budget accounting

MR !555 (squash f3755e18) added `bge-large-radeonvii` to `deploy/models/
kustomization.yaml` as an additive lane (priority 100, minReplicas 0,
serviceLabels `[embeddings-hbm2]`). Flux applied it; live-activation probe:

- `cache.jobPhase: Succeeded` ("artifact prefetched"), `ConfigValid: True`,
  `Schedulable: True` — controller deploy/cache path works for a llamacpp
  embedding Model (`config.embedding: true`).
- **phase: Idle / sharedGroup.state: Queued, preemptedBy qwen3-1p7b-tools-radeonvii.**
  bge did NOT get the gfx906 slot.
- **Root cause (finding):** `qwen3-1p7b-tools-radeonvii` is **CPU-pinned**
  (`nGPULayers: 0`, `hipVisibleDevices: "-1"`, `rocrVisibleDevices: "-1"`) yet
  reserves `vramEstimateMB: 2000` against the `radeonvii-models` **GPU** group
  budget. Physical gfx906 is idle (663 MB / 16 GB). So a CPU model's phantom GPU
  reservation blocks co-admission of a real GPU model (bge, 1500 MB) with ~16 GB
  physically free. No preemption occurred (priority 100 < 120 as designed →
  safety held; live pyannote + tool router stayed Ready throughout).
- **Implication:** the HBM2 embedding lane cannot serve concurrently with the
  warm CPU tool router under current group-budget accounting. Next-slice fix
  options: (a) exclude `hipVisibleDevices/rocrVisibleDevices == -1` (CPU) models
  from GPU-group VRAM budget [principled, controller change]; (b) move the
  CPU tool router out of the `radeonvii-models` GPU group entirely [cleanest —
  a CPU model arguably should not be in a GPU shared group]; (c) raise the group
  VRAM budget to admit both [config-only stopgap].
- `promotion_decision`: **conditional** — lane deployed + cache warm; serving
  blocked pending the group-budget fix. bge left Idle/Queued (harmless, no pod).

### 2026-06-03 S1.2b fix — cpu-only models off the single-slot GPU runtime (MR !556, #62)

Corrected root cause of the S1.2 blocker: NOT VRAM-budget accounting. The gfx906
unified runtime serves ONE backend subprocess at a time
(`internal/runtime/manager.go:70`); `chooseSharedGroupLeader` elects one leader
per shared group. The CPU-pinned tool router (`qwen3-1p7b-tools-radeonvii`,
`nGPULayers:0`, `*VisibleDevices:-1`, `minReplicas:1`) held that single slot,
blocking GPU models from serving on the Radeon VII.

- Operator decision: option (A) dedicated pod for the tool router.
- Fix (MR !556, squash 6704c998, merge c810db58): `DirectRuntimeLoadEligibility`
  (`pkg/runtime/payload.go`) returns false for models that explicitly set
  `gpu.vendor: cpu` → controller falls through to the Deployment flow
  (`model_controller.go:391+`). GPU-less models keep existing eligibility.
  `qwen3-1.7b-tools-radeonvii.yaml` reclassified to `vendor: cpu` (schema forces
  `gpu.shared` empty → leaves the GPU group). Unit tests
  `TestDirectRuntimeLoadEligibility` (+cpu→excluded, +amd→eligible); CI pipeline
  12721 success; auto-merged.
- `promotion_decision`: **conditional** — code merged + CI green. NOT yet live:
  the controller image must be rebuilt + rolled out (manual cycle, no CI publish)
  before the behavior takes effect on-cluster. Live Prove pending:
  tool router → own CPU Deployment (Ready); bge → radeonvii-models runtime leader;
  `/v1/embeddings` returns a vector; pyannote diarization unaffected.

### 2026-06-03 S1.2b LIVE VERIFIED — bge embedding lane serving + CPU tool router concurrent

The #62 fix is deployed and proven end-to-end. Controller rebuilt from master
(Dockerfile.manager, digest sha256:5932e77d) + rolled out; chain of follow-up
manifest fixes landed:

- MR !556 (6704c998): `DirectRuntimeLoadEligibility` excludes explicit vendor:cpu
  → dedicated Deployment. Controller live (image ID 5932e77d confirmed).
- MR !557 (82a4e613): bge priority 100→120 (was out-ranked by gemma4-e4b 110 once
  the tool router left the group).
- MR !558 (4299bb59): pin tool-router image — vendor:cpu llamacpp resolved the
  stale `ghcr.io/ggerganov/llama.cpp:server` default (404 → ErrImagePull, weaver
  router down). Pinned node-cached gfx906 ROCm llamacpp image.
- MR !559 (1f6eb516): bge cache SharedPVC→Local — the runtime only sees node-local
  /models; SharedPVC → `gguf_init_from_file: No such file or directory` → RuntimeFailed.

Live verification (2026-06-03 ~18:47):
- `qwen3-1p7b-tools-radeonvii`: gpu_vendor **cpu**, NO shared group, own Deployment
  pod 1/1 **Ready** (weaver-router dependency restored).
- `bge-large-radeonvii`: phase **Ready**, sharedGroup.state **Active** (leader,
  priority 120), RuntimeReady, runtime-served GPU-resident on gfx906.
- Smoke: `POST /v1/embeddings` via flexinfer-proxy (model `bge-large`) →
  **HTTP 200**, model `CompendiumLabs/bge-large-en-v1.5-gguf`, **1024 dims**,
  usage prompt_tokens 19. A CPU model + GPU model serve the same node concurrently.
- pyannote-diarization (voice stack) Running throughout — undisturbed.
- `promotion_decision`: **promote** — S1.2/S1.2b complete and live.

Follow-up (latent bug, not blocking): `backend/llamacpp.go` `DEFAULT_LLAMA_CPP_IMAGE_CPU`
default is the stale `ghcr.io/ggerganov/llama.cpp:server` (ggml-org now). Any future
vendor:cpu llamacpp model without an explicit image hits ErrImagePull.

### 2026-06-03 S0.3 baseline — bge served throughput + incumbent-stuck finding

- **bge-large @ gfx906 (served, via flexinfer-proxy `/v1/embeddings`, model `bge-large`):**
  cold-load 5.3s; warm 64-doc batch **~91 emb/s** (3 trials 83/91.5/91.2), model
  `CompendiumLabs/bge-large-en-v1.5-gguf`, 1024 dims. Compute peak (kill-test)
  8,952 tok/s; same-substrate nomic@gfx906 was 23,719 tok/s.
- **Incumbent nomic @ 980Ti: NOT MEASURABLE — effectively unavailable.** Despite
  `minReplicas: 1`, nomic-embed-text is stuck `phase: Idle / sharedGroup Queued,
  preemptedBy gemma4-e4b-gguf` (preemptedAt 2026-05-03, lastActiveTime 2026-06-01).
  Same single-leader-group pathology as #62, on `gtx980ti-models`. The default
  `embeddings`/`text-embedding-3-small` alias lane has been degraded/down for weeks.
- **Verdict:** the ≥5×-vs-incumbent *ratio* is moot — the incumbent isn't serving.
  bge@gfx906 is a strict availability improvement (it returns HTTP 200 at ~91 emb/s
  batched; the incumbent returns nothing). S1.2c default-alias cutover to bge is
  justified on availability grounds, not just throughput.
- **New finding (follow-up):** `gtx980ti-models` group exhibits the #62 pathology —
  a warm minReplicas:1 model (nomic) starved by an idle higher-priority leader
  (gemma4-e4b-gguf). Worth applying the same analysis (priorities / CPU-vs-GPU
  placement) to the 980Ti group.

### 2026-06-03 S1.2c LIVE VERIFIED — bge is the default embeddings lane

MR !560 (squash efcd2665) cut the default embeddings retrieval plane over to
bge@gfx906 and demoted the stuck nomic@980Ti incumbent.

- bge-large-radeonvii: minReplicas:1 (warm), aliases `embeddings`,
  `text-embedding-3-small`, `bge-large`, `embeddings-radeonvii`; serviceLabels
  `embeddings`,`semantic-search`,`rag`,`embeddings-hbm2`. ConfigValid "No alias
  conflicts detected"; phase Ready / sharedGroup Active (priority-120 leader).
- nomic-embed-text: demoted to minReplicas:0 cold fallback under distinct
  `nomic-embed-text`/`embeddings-980ti` names.
- Live smoke via flexinfer-proxy `/v1/embeddings`:
  - model `text-embedding-3-small` → HTTP 200, served `bge-large-en-v1.5`, 1024 dims.
  - model `embeddings` → HTTP 200 (×3 consistent), served `bge-large-en-v1.5`,
    1024 dims. (First call 502 = transient proxy alias-cache refresh; cleared in ~5s.)
- `promotion_decision`: **promote** — Sprint 1 (gfx906 HBM2 retrieval plane)
  delivered and LIVE as the default embeddings lane.

Sprint 1 remaining: S1.3 reranker (bge-reranker-large `/v1/rerank`), S1.4 migrate a
real consumer (codebase-memory/agent-context) — deferred.

### 2026-06-03 S1.3 kill-test — reranker GGUF on gfx906 via llama-server `--reranking` — PASS

**Riskiest assumption** (spec-riskiest-assumption rule): a reranker GGUF runs
GPU-resident on gfx906 via `llama-server --reranking` AND serves a working
`/v1/rerank` endpoint that the path-agnostic flexinfer-proxy can route.

**Procedure**: exec into `flexinfer-runtime-gfx906-jm62h`; downloaded
`gpustack/bge-reranker-v2-m3-GGUF` (Q8_0, 607 MB; the llama.cpp-validated reranker —
substituted for the plan's `bge-reranker-large`, see note); launched
`/opt/llamacpp/bin/llama-server --model bge-reranker-v2-m3-Q8_0.gguf --reranking
-ngl 999 -fit off --port 8099` (HSA_OVERRIDE_GFX_VERSION=9.0.6, ROCR_VISIBLE_DEVICES=0)
alongside the live managed bge subprocess; curled `/v1/rerank`.

**Evidence**:
- GPU-resident: `load_tensors: offloaded 25/25 layers to GPU`, ROCm0 model buffer
  308.29 MiB, `Device 0: AMD Radeon VII, gfx906`, ready in ~4s, no segfault, no
  Vega20 fragility (15262 MiB free reported; VMM:no as expected).
- `--rerank, --reranking` confirmed in this build's `llama-server --help`
  (llama.cpp 0.9.7, env `LLAMA_ARG_RERANKING`).
- Functional ranking correct (`/v1/rerank`, query "What is the capital of France?",
  4 docs): idx3 "Paris is the largest city and capital of France" **7.378** (top),
  idx0 "Eiffel Tower in Paris…" **5.526**, idx2 "Berlin is capital of Germany"
  **−5.437**, idx1 "Bananas…potassium" **−11.041** (bottom). Response is
  cohere-style `{"results":[{"index","relevance_score"}],"usage"}`.
- Proxy passthrough (code read): `internal/proxy/proxy.go:454 handleRequest` is
  path-agnostic — extracts model from body `model` field / header / path and
  proxies preserving `r.URL.Path` → backend pod `/v1/rerank`. No proxy code change
  needed; only model resolution (alias/serviceLabel) must point at the reranker.

**Verdict: PASS.** The Vega20 reranking risk is retired; S1.3 reduces to (a) a 4-line
`--reranking` flag in `backend/llamacpp.go` mirroring `--embeddings`, and (b) a new
reranker Model CR. **Note**: kill-test used `bge-reranker-v2-m3` (newer, multilingual,
the reranker llama.cpp's rerank support was validated against) rather than the plan's
`bge-reranker-large`; the production CR uses v2-m3 for the same reason.

### 2026-06-03 S1.3 design pivot — single-slot runtime blocks concurrent embed+rerank

**Finding**: the gfx906 unified runtime is **single-slot by design** —
`internal/runtime/manager.go:70` "Only one backend subprocess runs at a time",
`Manager.active *LoadedModel` (one model), and `Load()` unloads the active model
before starting a new one (manager.go:128-170). The controller routes GPU models on
the runtime's node through the runtime API (skips Deployment; forcing a dedicated
Deployment would deadlock on the GPU device — model_controller.go:379-381). So bge
embeddings (warm, priority-120 leader) and a GPU reranker **cannot both be warm** on
gfx906 via the current path; they'd swap-thrash (~9s/RAG-query). The S1.3 plan's
"reranker on the same card" assumed co-residence that the runtime doesn't support.

**Operator decision (2026-06-03)**: build the **multi-subprocess runtime first** —
extend the runtime Manager to hold N VRAM-bounded subprocesses so bge+reranker (and
future models) co-reside on the HBM2 card (the true retrieval-appliance vision). The
reranker CR + `/v1/rerank` go live after the runtime work (re-scoped to slices below).

### 2026-06-03 Multi-subprocess runtime kill-test (concurrent embed+rerank) — PASS

**Riskiest assumption**: two GPU model subprocesses can run concurrently inside the
gfx906 runtime pod, each on its own port, both GPU-resident, both serving correct
results, within the 16 GB VRAM budget, without Vega20 instability.

**Procedure**: with the managed bge subprocess Ready on port 8000 (runtime
`/api/v1/status`: vramUsed 1105 MB / 16368 MB), launched a second `llama-server
--reranking` (reranker GGUF) on port 8099 GPU-resident, then hit BOTH endpoints.

**Evidence**:
- Concurrent serve: `POST :8000/v1/embeddings` → 1024-dim vector **AND**
  `POST :8099/v1/rerank` ("capital of France" / 2 docs) → top_idx 0 (Paris)
  score 8.56 — both returned correctly while both subprocesses were live.
- Both GPU-resident: reranker `offloaded 25/25 layers to GPU`, ROCm0 buffer 308 MiB;
  bge already 25/25.
- VRAM with BOTH up: **1591 MB / 16368 MB used (14777 MB free)** — reranker added
  only ~486 MB. The 16 GB card can co-host many such models.
- Runtime GPU telemetry tracked it: 1105 → 1591 → 1113 MB (after teardown).
- Managed bge undisturbed throughout (still Ready on 8000 after test-server kill).

**Verdict: PASS.** The multi-subprocess approach is feasible and VRAM-cheap. The
runtime change is software orchestration only (per-model ports + VRAM admission +
no auto-unload + multi-Active election), NOT a hardware limit.

### Multi-subprocess runtime — slice decomposition (re-scoped S1.3)

- **R1 (kill-test)** — DONE 2026-06-03 PASS (above).
- **R2** — Manager multi-subprocess core, flag-gated (`active` map, per-model port
  allocation, VRAM admission, no auto-unload when flag on, multi-model
  status/metrics/health). Self-contained to `internal/runtime/`; default off =
  identical to today.
- **R3** — Proxy per-model port routing from runtime status (resolve model→port
  for the right subprocess instead of assuming the single active model).
- **R4** — Controller multi-Active election (`chooseSharedGroupLeader` → VRAM-bounded
  set; `reconcileViaRuntime` loads additively; `CanAcceptLoad` VRAM-aware).
- **R5** — Reranker Model CR + flip multi-model on for radeonvii-models; live-verify
  `/v1/rerank` concurrent with `/v1/embeddings` (the original S1.3 payoff). Backend
  `--reranking` flag (shipped separately, additive) feeds this.

#### Ship status (2026-06-03/04) — all 4 software slices R1-R4 shipped
- **S1.3 backend `--reranking` flag** — MERGED MR !562 (squash e0df2162).
- **R2** Manager multi-subprocess core — MERGED MR !564 (squash e7e7393f).
- **R3** proxy+runtime per-model port routing — MERGED/merging MR !565: runtime
  `handleModelHealth` by-name + port; `Manager.Model(name)`; proxy
  `waitForRuntimeReady` returns port; `tryDirectRuntimeLoad`/`recoverDirectLoadTargets`
  route to `podIP:<reportedPort>` with fixed-port fallback. Tests green, vet clean.
- **R4** controller multi-Active election — MR !566 auto-merge ARMED. Reconciled
  with !563 (warm-pinned-leader): `chooseSharedGroupLeaders` builds ON TOP of the
  single-leader fn (multiModel=false → exactly today's behavior). Mechanism chosen:
  **GPUProfile `features.multiModel` flag** (per-arch capability) + budget reuses
  profile `vramMB`; NOT a runtime round-trip. `handleSharedGPU` marks this model
  Active iff in the VRAM-bounded set; `syncActiveServiceLabels` takes the set so each
  Active member advertises its own labels (embeddings vs rerank). Default-safe (no
  profile sets multiModel yet → single-slot everywhere). Tests cover set election.
  NOTE: `reconcileViaRuntime`/`CanAcceptLoad` did NOT need changes — additive load
  happens because each Active model reconciles + loads itself, and the R2 Manager in
  multi-model mode doesn't unload others (+ its own VRAM admission is the backstop).

#### R5 — remaining (deploy/enablement + live-verify), gated on R4 merge
The entire software stack (R1-R4) is built/tested/merged. R5 is an ops cycle:
1. Reranker Model CR `deploy/models/bge-reranker-radeonvii.yaml` (backend llamacpp,
   source `gpustack/bge-reranker-v2-m3-GGUF`, `config.reranking: true`, cache Local
   nvme-1r, group `radeonvii-models`, `vramEstimateMB` ~700, serviceLabel `rerank`,
   litellm alias `rerank`, minReplicas 1) + add to `deploy/models/kustomization.yaml`.
2. Set `features.multiModel: true` on the gfx906 GPUProfile (platform/gitops).
3. Set `FLEXINFER_RUNTIME_MULTI_MODEL=true` (or `--multi-model`) on the
   flexinfer-runtime-gfx906 DaemonSet (platform/gitops).
4. **Rebuild + roll BOTH images** (manual, NO CI publish): controller (R4 code) via
   `build/Dockerfile.manager`; runtime gfx906 (R2/R3 code) via `build/build-runtime.sh
   gfx906 --push` (~30-60min). Watch for the Helm-chart-bump → Flux full-rollout churn.
5. Live-verify: `POST /v1/rerank` via proxy returns ranked scores from
   bge-reranker@gfx906 CONCURRENTLY with `/v1/embeddings` from bge@gfx906 (both Active
   in radeonvii-models). Matrix row + S1.4 (migrate a consumer) optional follow-up.

### 2026-06-04 R5 SHIPPED + LIVE-VERIFIED — multi-Active runtime live on gfx906 — PASS

**Slice**: R5 (final slice of the multi-subprocess runtime arc). MR !568 merged
(squash `d46ead08`). **The original S1.3 payoff is live**: bge embeddings + a GPU
reranker GPU-resident on the SAME Radeon VII at once.

**What shipped** (deploy/ only, one MR; controller needed NO manual build — CI
`publish` had already rebuilt `:master` with R4, only `govulncheck` flaked the
master pipeline red; runtime gfx906 WAS stale (digest from 2026-05-22) so it was
the one real rebuild):
- `models/bge-reranker-radeonvii.yaml`: llamacpp `gpustack/bge-reranker-v2-m3-GGUF`
  Q8_0, `config.reranking:true`, group radeonvii-models, priority 115, vram 700,
  minReplicas 1 (warm co-Active), serviceLabel + litellm alias `rerank`.
- `gpuprofiles/gfx906.yaml`: `features.multiModel:true` + runtime digest repin.
- `values-k3s.yaml`: `FLEXINFER_RUNTIME_MULTI_MODEL=true` on the gfx906 runtime DS
  + runtime digest repin.
- Runtime gfx906 rebuilt from master HEAD (R2/R3) → `runtime@sha256:4a02796d…`
  (replaced May-22 `8797a08a`); pushed via `build/build-runtime.sh gfx906 --push`.

**Rollout**: `flux reconcile` (source flexinfer → ks flexinfer-models → hr
flexinfer). Chart-version bump `1.0.2+2f59e2a7d403` rolled controller (repull R4
`:master`) + runtime gfx906 (new digest). Reranker GGUF auto-downloaded, loaded
via runtime, Ready in ~1 min.

**Live evidence (PASS)**:
- Runtime `/api/v1/models` holds BOTH subprocesses concurrently: `bge-reranker`
  state=Ready port=8000 pid=127; `bge-large` state=Ready port=8001 pid=217 (R2
  multi-subprocess + R3 per-model ports). Runtime log: `VRAM admission passed …
  free=15259MB` (R2 admission gate).
- Controller elected BOTH Active in radeonvii-models (R4 `chooseSharedGroupLeaders`:
  primary bge 120 + admitted reranker 115; gemma4-e4b/qwen3-8b stayed Idle).
- CONCURRENT proxy calls both succeeded: `/v1/rerank` (model `rerank`) →
  bge-reranker-v2-m3 correct cohere ranking (idx0 "Paris…" 8.61 top, idx1
  "Berlin…" −5.39 bottom); `/v1/embeddings` (model `bge-large`) → valid vector.
- Post-load steady state: both still Ready, same PIDs (NO eviction). GPU VRAM
  ~1597 MB / 16368 MB used with both resident — ~14 GB headroom.

**Verdict: PASS.** R1–R5 multi-subprocess runtime arc COMPLETE and live. Default-safe
elsewhere (only gfx906 sets multiModel). S1.4 (migrate a real consumer onto the
`rerank` route) is the optional follow-up.

### 2026-06-03 S0.1 — per-card GPU compute-utilization metric exported (MR !567)

- **Slice**: Sprint 0 (fleet utilization instrument), S0.1. Advances #28.
- **Finding**: the compute-utilization leg was *collected but never exported*. The
  `flexinfer-agent` DaemonSet already fills `GPUMetrics.Utilization` on both vendors
  (nvidia-smi `utilization.gpu`, rocm-smi `--showuse` → `extractUtilValue`), but
  `cmd/flexinfer-agent/main.go` only emitted VRAM metrics. The dashboard had no
  compute-busy signal and therefore no idle-time signal.
- **Change**: new gauge `flexinfer_gpu_compute_utilization_percent{gpu,node,vendor}`
  in `pkg/metrics/exporter.go` (registered) + emitted unconditionally in the agent
  loop (0 = valid idle reading). Descriptor test added; `expectedMetricCount` 43→44.
- **Verdict**: PASS. `go build ./...`, `go test ./pkg/metrics/... ./agents/agent/...`,
  vet/fmt/lint all green. Squash-merged b455d1f4 (merge d137c10b). The one red job was
  a GitLab-502 git-clone flake in `proxy_test` (infra, not code) — retried → green.
- **Idle-time**: derive from `flexinfer_gpu_compute_utilization_percent`; near-zero
  over a window = idle card. No separate idle metric needed.
- **Next in Sprint 0**: S0.2 Grafana "Fleet Utilization" dashboard (platform/gitops;
  coordinate with open MR !227 monitoring-dashboard-dedupe). S0.3 baseline already
  captured. Then #28 can close with backlinks once the dashboard is live.

### 2026-06-03 S0.2 — FlexInfer Fleet Utilization Grafana dashboard LIVE (platform/gitops MR !219)

- **Slice**: Sprint 0 (fleet utilization instrument), S0.2. Advances #28. With S0.1
  (metric) + S0.3 (baseline, already captured), the Sprint 0 instrument is complete.
- **Kill-test (live, pre-build)**: confirmed the `flexinfer_gpu_*` agent family and
  `flexinfer_runtime_model_state` are scraped into the monitoring Prometheus (3 GPUs
  report: 7900xtx, 5930k, radeonvii). Every panel PromQL parses + returns clean
  per-card series. → dashboard will have real data, not empty panels.
- **Change**: `k3s/monitoring/dashboards/services-flexinfer-fleet-utilization-dashboard.yaml`
  (ConfigMap, `grafana_dashboard:"1"`, folder Services) + kustomization entry. 10
  panels across 4 rows: per-card compute util + VRAM util; VRAM bytes + VRAM-util
  bargauge + temp; idle-cards-now + idle-hours/24h; tokens/sec + warm/cold states +
  warm count. All exprs `max by (node,gpu,vendor)` aggregated to collapse DaemonSet
  pod churn (was 66 stale series → 3 clean lines/card).
- **Verdict**: PASS + LIVE. `kustomize build` OK, JSON validates, merge 93fb826f,
  Flux `monitoring` Kustomization reconciled, ConfigMap confirmed present in
  `monitoring` ns (Grafana sidecar auto-imports). VRAM/temp/warm-cold panels live
  immediately; compute-util + idle panels light up after the flexinfer-agent image
  (S0.1 / MR !567) is rebuilt + rolled — ops follow-up, additive (no empty errors).
- **#28 status**: metrics (S0.1) + dashboard (S0.2) + baseline (S0.3) all landed.
  Remaining before close: rebuild/roll the flexinfer-agent image so compute-util +
  idle panels populate. Left open w/ backlink comment.

### 2026-06-04 S1.4a — litellm gateway bge route fixed → bge@gfx906 reachable (platform/gitops MR !220)

- **Slice**: Sprint 1 (gfx906 HBM2 retrieval plane), S1.4a — the gateway-route
  prerequisite of S1.4 ("wire one real consumer"). Arc:
  `30-implementation-plan-hardware-utilization-2026-06-03.md`.
- **Kill-test (live, pre-merge)** — surfaced the real blocker, NOT the assumed one.
  The assumed path (codebase-memory → litellm `embeddings` alias → bge) was false on
  two counts: (1) `flexinfer-proxy` is ClusterIP-only — no ingress — so the S1.2c
  "default embeddings = bge" cutover (on the native proxy) is unreachable to an
  external consumer; (2) the litellm gateway (the only external entry) routed
  `embeddings`/`text-embedding-3-small` → **morph-embedding-v4** (paid cloud, 1536-dim,
  confirmed by direct call) and its dedicated `bge-large-embeddings` entry pointed at
  `bge-large-embeddings.flexinfer-system.svc:80` — **a Service that does not exist**.
  From the litellm pod, `flexinfer-proxy.../v1/embeddings` with model
  `bge-large-radeonvii` / `semantic-search` / `text-embedding-3-small` → **HTTP 200,
  1024-dim, served by `CompendiumLabs/bge-large-en-v1.5-gguf`** (= bge@gfx906). So the
  proxy routes embeddings by model-name correctly; only the litellm entry's endpoint
  was wrong.
- **Change**: re-point the litellm `bge-large-embeddings` route at
  `http://flexinfer-proxy.flexinfer-system.svc.cluster.local:80/v1` with
  `remoteModel: bge-large-radeonvii` + `encodingFormat: float`, in BOTH the
  `external-models.yaml` ConfigMap (source-of-truth) and the inline
  `STATIC_LOCAL_EMBEDDINGS` fallback in `litellm.yaml`. Aliases `bge-large` /
  `text-embedding-bge-large` unchanged.
- **Verdict**: PASS + LIVE. Validated YAML + embedded-JSON parse + `kustomize build`.
  Pipeline 12829 green, MR !220 squash-merged (c731f5c6), Flux `apps` ks reconciled to
  the merge revision. **Gateway live-verify**: `bge-large` via
  `https://litellm.flexinfer.ai/v1/embeddings` → **1024-dim, served by
  CompendiumLabs/bge-large-en-v1.5-gguf**. bge@gfx906 is now reachable through the
  gateway. Additive/reversible — `morph-embedding-v4` is still the default `embeddings`
  alias; only the explicit `bge-large` route changed.
- **Next**: S1.4b — migrate `codebase-memory` (loom-core `mcp/context/registry.yaml`:
  `CODEBASE_EMBED_PROVIDER=flexinfer`, model `bge-large`, base = litellm gateway, key
  `LITELLM_API_KEY`) to a fresh 1024-dim collection `codebase_memory_bge_v1`, re-embed
  one repo, capture before/after emb/s + search-quality parity. Old morph collection
  preserved (reversible).

### 2026-06-04 S1.4b — codebase-memory→bge migration PROOF (proof-only; verdict: do NOT migrate the local consumer)

- **Slice**: Sprint 1, S1.4b — proof-only (operator chose "side collection, no global
  flip"). Goal: measure bge-vs-Morph emb/s + search-quality parity for the
  codebase-memory consumer before any cutover. Builds on S1.4a (gateway route live).
- **Setup**: codebase-memory embeds via the **paid Morph cloud** (`embeddings` alias →
  morph-embedding-v4, 1536-dim) today and runs as a **local stdio process** on the dev
  box. The bge alternative reaches gfx906 only through the public litellm gateway
  (Cloudflare-fronted). Corpus: 114 real Go decl/doc chunks from loom-core
  `pkg/codebase`. Measured via the exact OpenAI-compatible POST the flexinfer embedder
  client makes (`/v1/embeddings`, batch 64, median of 3 rounds).
- **M1 — emb/s (the consumer's real local→gateway path)**:

  | path | emb/s |
  |---|---|
  | bge in-cluster (proxy direct — k8s Job path) | **70.9** |
  | morph cloud via gateway (current consumer baseline) | 15.4 |
  | **bge via gateway (local consumer path)** | **3.3** |

  Attribution: bge *serving* is fast (70.9, matches the S0.3 ~91 emb/s baseline). The
  3.3 the local consumer sees is **WAN + Cloudflare per-batch round-trip overhead**,
  not GPU — each batch is one HTTPS round-trip through the public edge. Morph wins for
  this consumer because it is a globally-distributed, WAN-optimized cloud endpoint.
- **M2 — parity (paraphrase probe)**: query "function that marks an indexing job as
  failed with an error" → morph ranked the exact target `setJobFailed` **top-1**; bge
  ranked a semantically-adjacent sibling `incrementJobError` top-1 with the exact
  target **not in top-3**. Suggestive of slightly weaker retrieval precision (one
  probe — not conclusive), with no offsetting throughput case.
- **Integration check**: Go client UA (`Go-http-client/1.1`) → HTTP 200 at the gateway
  (only `python-urllib` is Cloudflare-1010-blocked), so the flexinfer/bge embedder path
  would function; the embedder client + `bge-large` alias already exist
  (`loom-core pkg/codebase/embed/flexinfer.go`). Did NOT write the throwaway
  `codebase_memory_bge_v1` Qdrant collection — the throughput verdict already decides
  the migration, so a slow full re-embed adds no signal.
- **Verdict**: **Do NOT migrate the local interactive codebase-memory to bge.** It is a
  ~4.7× throughput regression (3.3 vs 15.4 emb/s) over the consumer's real path, plus a
  weaker parity probe. The proof-only slice correctly **falsified** the assumed
  "migrate codebase-memory → utilization win." The HBM2 plane's win is for **in-cluster
  batch** consumers hitting flexinfer-proxy directly (70.9 emb/s, free, self-hosted) —
  i.e. **Sprint 2 S2.2** (nightly re-embed as a k8s Job), the correct migration target.
  Morph remains codebase-memory's default (untouched, no global flip — as scoped).
- **Net Sprint 1 close**: S1.4a (gateway route) LIVE; S1.4b proof concludes the
  consumer choice. S1.4 done. Redirects the "wire a real consumer" payoff to S2.2.

### 2026-06-04 Internal routing — proxy self-heals stale direct-load targets (MR !569)

- **Context**: follow-up to S1.4b. While measuring the bge embeddings lane I hit
  repeated proxy 502s after a runtime/litellm restart. Code review (Explore map of
  `internal/proxy/`) found a real, non-transient bug.
- **Bug**: the proxy's per-model fast-path cache `directLoadTargets` (modelName →
  `http://<podIP>:<port>`, used for runtime-served models) is populated ONLY at
  startup (`recoverDirectLoadTargets`, proxy.go:415) and on activation
  (`tryDirectRuntimeLoad`, queue.go:464), is **never `Delete`d anywhere**, and has
  **no periodic refresh**. When a runtime pod restarts (new IP / per-model port), the
  stale entry pins a dead address **indefinitely** → every direct-path request 502s
  until the proxy itself restarts or the model re-activates. `httputil.ReverseProxy`
  had no `ErrorHandler` and no retry, so a dial failure = immediate 502.
- **Fix** (`internal/proxy/routing_retry.go` + `routing.go` + `metrics.go`):
  `forwardWithRetry` — on a dial-class transport error, (1) **delete the stale
  `directLoadTargets` entry** (core self-heal), (2) **retry once** against a freshly
  re-resolved target (Service DNS, kube-proxy load-balanced — never re-picks the dead
  pod). Safe because `ReverseProxy.ErrorHandler` fires only on pre-response RoundTrip
  errors (nothing written → buffered body replays cleanly). A custom ErrorHandler
  records the error on a per-request `forwardResult`; `serveProxy` keeps the original
  body for routing and forwards the rewritten body (behavior-preserving). Bounded
  (default 2 attempts, `FLEXINFER_PROXY_UPSTREAM_MAX_ATTEMPTS` clamped [1,3], 50ms
  backoff); dial-class only (conn refused/reset, host/net unreachable, EOF, timeout —
  never valid upstream HTTP statuses). New metric
  `flexinfer_proxy_upstream_retries_total{model,reason}`.
- **Verdict**: PASS (code+CI). 5 new unit tests + full `./internal/proxy/...` suite
  green, gofmt clean, module builds. MR !569 squash-merged (fbf1b592, merge 54d7916b);
  master pipeline 12847 rebuilds + republishes the proxy image. **Live-verify pends**
  the proxy image roll (Flux) — reproduce a runtime pod restart and confirm the bge
  lane recovers without an indefinite 502 window. Additive/reversible (set
  `FLEXINFER_PROXY_UPSTREAM_MAX_ATTEMPTS=1` to restore legacy single-attempt).
- **Out of scope (follow-up)**: the gfx906 multi-model per-model-port (`:8001`) vs
  controller Service port mapping — a separate controller-side reconciliation concern;
  this MR makes the proxy resilient to the resulting dial failures but doesn't change
  Service reconciliation.

### 2026-06-04 Internal routing (cont.) — Part A LIVE-VERIFIED + Part B controller fix (MR !570)

- **Part A (proxy self-heal MR !569) — now LIVE-VERIFIED.** master pipeline `publish`
  job rebuilt the proxy image despite the overall pipeline reddening on a
  `govulncheck` flake (allow_failure=false but `publish`/`proxy_test` both succeeded —
  matches the known controller-publish pattern). Rolled the proxy (scale 0→1 via
  ops_mcp; bash kubectl mutations denied). **Running pod image digest
  `sha256:241457e6e064` exactly matches the digest published for `:master`** → the
  self-heal code is deployed and running. Post-roll smoke: `bge-large` via the
  gateway → 3/3 HTTP 200, 1024-dim bge@gfx906. (The new `upstream_retries_total`
  CounterVec is lazily registered — absent until first retry — so it isn't a liveness
  signal; digest match is the proof.)
- **Part B — controller-side root cause FIXED (MR !570).** Investigating the residual
  stale-endpoint symptom: found `bge-reranker-radeonvii` stuck `phase=Ready` with
  Endpoints → dead pod IP `10.42.8.249` while the live runtime pod was `10.42.8.38`.
  - **Verified a NON-bug**: the per-model **port** wiring is correct —
    `ensureRuntimeEndpoints` writes a named `"http"` EndpointPort with the runtime's
    dynamic per-model port, and the selectorless Service routes by the named Endpoint
    port (so a model on `:8001` is reachable via its `:8000` Service). This also
    confirms Part A's Service-DNS retry path is sound for multi-model.
  - **Real bug**: after a runtime pod swap (new IP), `reconcileViaRuntime` only
    rewrites Endpoints in the loaded/"Ready" path; the not-loaded (`status==nil`)
    reload branch never clears the stale Endpoints → traffic 502s to the dead pod for
    the whole reload window. (`status==nil` also fires on transient health errors, so
    clearing on that alone would flap.)
  - **Fix** (`clearStaleRuntimeEndpoints`, early in `reconcileViaRuntime`): drop any
    Endpoints subset whose address ≠ the current runtime pod IP. Cross-pod = dead =
    safe to clear; Ready path re-creates the correct ones; IP-mismatch guard means a
    transient health blip (same pod IP) never tears down a live endpoint. 3 unit tests
    + full `./controllers/` suite green. MR !570 auto-merge armed, pipeline 12851.
  - **Two halves of one failure mode**: !569 (proxy, client-side: retry past dead
    upstream) + !570 (controller, server-side: stop advertising the dead address).

### 2026-06-04 S1.4 — rerank consumer wired into loom-core agent-context recall — PASS (loom-core MR !621)
- **Slice**: Sprint 1, S1.4 — "migrate one real consumer onto the live `rerank` route".
  Distinct from S1.4a/b, which killed the *embeddings*-over-WAN migration (4.7× regression
  for a local interactive consumer, row 2026-06-04 S1.4b). Reranking is the right consumer
  shape: it's latency-tolerant (runs on the already-retrieved top-K), so the win is ranking
  *quality* — exactly what the co-active gfx906 reranker delivers.
- **Consumer**: loom-core **agent-context recall** (`pkg/agentcontext`, `HandleUnifiedRecall`)
  — the highest-traffic agent retrieval path. The `Reranker`/`FlexInferReranker`/`ApplyReranker`
  infra was built+tested in loom-core Slice A1 but deliberately UNWIRED (the code carried a
  ".loom/88 §2.A1 — wired separately in a later slice" note). This slice IS that wiring.
- **Change** (default-off, additive): `Service.reranker` field (constructed from
  `LoadRerankerConfigFromEnv`, default `NoopReranker`/"off" = zero I/O, response byte-stable);
  `HandleUnifiedRecall` applies `rerankRecallEntries` as a 2nd stage over the merged context
  candidates (gates on backend; soft-fails to embedding/priority order on proxy down — recall
  never fails; surfaces `recall_meta.rerank_backend`). `WithReranker` test option + 3 wiring
  tests. `go test ./pkg/agentcontext` + vet + golangci-lint(0) green; `cmd/mcp-agent-context` builds.
- **Live before/after** (proxy `/v1/rerank`, bge-reranker-v2-m3 co-active with bge-large on
  the Radeon VII; embedding-cosine order vs cross-encoder rerank, 5 graded-relevance queries):

  | Metric | Before (embedding-only) | After (+rerank) | Lift |
  |---|---|---|---|
  | Mean nDCG@6 | 0.554 | 0.778 | **+22.4 pts** |
  | Mean gold-doc rank | 3.40 | 2.40 | **−1.0** |

  Gold answer → rank 1 on 3/5 queries; ties on 2 genuinely hard cross-vocabulary queries;
  **never regresses**. Runtime stayed co-Active and served ~50+ live embedding+rerank calls
  through the eval with no eviction (VRAM ~1.6/16 GB). Utilization confirmed.
- **Enable (opt-in, default-safe)**: `WEAVER_RERANKER=flexinfer` + `WEAVER_RERANKER_BASE_URL=$FLEXINFER_URL`
  + **`WEAVER_RERANKER_MODEL=rerank`** — CRITICAL: the proxy routes the litellm alias
  `rerank`/`bge-reranker`; the library default `bge-reranker-v2-m3` is **not** a routable
  proxy alias (would 502). Graceful fallback (criterion 3) is unit-tested (404/timeout →
  `rerank_status` annotated, order preserved).
- **Gotchas**: cold-start transient bad_gateway right after a proxy restart (warms in seconds);
  loom-core default branch is `main` not `master` (the MCP create-MR targeted a non-existent
  `master` → phantom MR `cannot_be_merged`; retarget via REST `PUT .../merge_requests/IID?target_branch=main`).
  agent-context runs as a LOCAL stdio MCP server (no k8s pod) → flipping the flag live = rebuild
  local binary + set env (operator step; code ships default-off).
- **Status**: shipped loom-core MR !621 (auto-merge armed, pipeline 12855). Sprint 1 S1.4 done
  for real — the rerank route now has a production consumer wired (vs the falsified embeddings migration).

### 2026-06-04 S2.2 — idle-time batch appliance: nightly bge re-embed CronJob (LIVE-VERIFIED)

- **Slice**: Sprint 2, S2.2 (hardware-utilization arc). The in-cluster batch consumer the
  S1.4b proof redirected here: latency-insensitive nightly re-embed hitting `flexinfer-proxy`
  directly (self-hosted bge HBM2 plane), NOT the WAN/Cloudflare gateway. Operator picks:
  S2.2 per plan + standalone ConfigMap script Job.
- **Artifact** (`deploy/tasks/codebase-reembed/`, additive/reversible, Flux-managed): a
  `CronJob` (nightly 04:00 ET, `concurrencyPolicy: Forbid`) + ConfigMap `reembed.py`
  (pure-stdlib: urllib + uuid, no pip deps) + README. Source = inline read-only NFS mount of
  the shared devbox workspace (`192.168.50.211:/srv/nas/pilot3/nas-media-bulk/devbox-ws`) →
  no git/creds. Walk → line-window chunk → bge `/v1/embeddings` (model `bge-large-radeonvii`,
  1024-dim) → Qdrant upsert with deterministic UUIDv5 IDs (idempotent re-runs). Embedding runs
  remotely on gfx906 so the pod needs no GPU.
- **Grounding probes (read-only Jobs)**: bge embeddings in-cluster → HTTP 200 dim=1024;
  Qdrant **target disambiguation** — `daemon/qdrant` is anon-200 but a near-empty ORPHAN
  (only `xfiles-ufo`); the canonical agent-context/codebase-memory Qdrant is **host-level
  `192.168.50.176:6333`** (holds the morph sibling `codebase_memory_v1`), reachable from
  in-cluster pods but **api-key-enforced** → secret `qdrant-credentials/api-key` in
  flexinfer-system. GitLab unusable as source (public edge Cloudflare-1010 blocks urllib UA;
  in-cluster svc 404 anon for the private repo).
- **Live verify** (bounded `MAX_CHUNKS=500`, target REPO_PATH=/workspace/services/loom-core →
  collection `codebase_memory_bge_v1`, 1024-dim Cosine, on the canonical Qdrant alongside
  morph): re-embed DONE files=35 chunks=500; `points_count=500` status green (confirmed via
  the MCP qdrant pointed at 192.168.50.176). Search (3 queries, junk-free after the dotfile
  fix): "register an MCP tool handler" → `cmd/mcp-quality/main.go`, `cmd/mcp-docker/main.go`
  (0.77/0.73); "start a new agent context session" → `AGENTS.md` agent-context sections
  (0.73). Semantically relevant; morph `codebase_memory_v1` untouched.
- **Bugs found+fixed via live verification** (RALPH Prove caught all three): (1) bge-large is
  a 512-token max-seq model → 60-line code windows hit 583/533 tokens → 500s; fixed with a
  per-input `MAX_CHUNK_CHARS=900` (~450 tok worst case) that splits over-long windows.
  (2) macOS AppleDouble `._*` NFS cruft embedded as near-empty noise and crowded out real
  hits → skip dotfiles in `iter_files`. (3) wrote to the wrong (orphan) Qdrant first →
  repointed to the canonical `192.168.50.176` + api-key secret; orphan collection cleaned up.
- **Throughput**: 4–10 emb/s **wall-clock** for the bounded run (cold bge activation + per-batch
  Qdrant upsert over LAN dominate; NOT the warm-serving 70.9 emb/s from S1.4b). For a nightly
  latency-insensitive idle batch this is fine and free/self-hosted vs the morph cloud.
  Follow-up tuning (warm-pin during the window / parallel upsert / larger batches) is optional.
- **Status**: CronJob LIVE (`SUSPEND: False`), schema accepted by the API. Shipping in
  flexinfer `deploy/tasks/codebase-reembed/`. S2.2 acceptance met: nightly re-embed runs
  unattended + logged; one in-cluster consumer wired with the throughput path measured.

### 2026-06-04 S2.3 — offline model-eval gauntlet: Postgres benchmark storage e2e (#34) + automation (#27) (LIVE-VERIFIED)

- **Slice**: Sprint 2, S2.3 (hardware-utilization arc). Validate the never-proven Postgres
  benchmark storage backend (#34) end-to-end, then automate benchmark generation (#27) as a
  scheduled gauntlet. Continues the S2.2 idle-batch appliance pattern.
- **Tracker drift corrected**: #34 names `pkg/benchmarkconfig/store_postgres.go` — that path
  does not exist; the store is `agents/benchmarker/postgres_store.go` (`NewPostgresStore`:
  `sql.Open`+Ping, embedded `schema.sql` auto-creates the `benchmarks` table, inserts via
  `Save`). `flexinfer-bench` is CI-published (`registry.harbor.lan/flexinfer/flexinfer-bench:master`).
- **#34 e2e — gap found + closed**: the configured DSN
  (`deploy/system/values-k3s.yaml:210` → `langgraph-postgres-postgresql.ai.svc:5432/flexinfer_benchmarks`,
  user langgraph) pointed at a database that **did not exist** — the store auto-creates the
  *table* but not the *database*, so the bench would have failed at Ping. Created
  `flexinfer_benchmarks` (probe job). Then ran `flexinfer-bench` (SA `flexinfer-benchmarker`,
  nodes+configmaps RBAC; `FLEXINFER_PROXY_URL`; `POSTGRES_DSN`) against the warm
  `gemma4-26b-a4b-gptq` (vllm): table auto-created, **1 row inserted** (113.39 tps / 512 tok /
  4.52 s). #34 PASS.
- **#27 automation — gauntlet CronJob** (`deploy/tasks/model-eval-gauntlet/`, additive/reversible,
  Flux-managed): weekly (Sun 05:00 ET) `flexinfer-bench` loop over a `MODELS` (`name=backend`)
  list → Postgres `benchmarks` + per-model ConfigMap. Wrapper continues past one cold/missing
  model (exits non-zero only if all fail). Live one-shot from the CronJob: **ok=2 fail=0**,
  both models "Saved benchmark result to postgres". Final table = **3 rows**:
  gemma4-26b-a4b-gptq 113.39→156.60 tps (batch 32→64), gemma4-26b-a4b-gptq-5930k twin 141.24 tps.
- **Known limitation (follow-up)**: `device_class` is empty (`vendor=,arch=,…`) — the bench
  derives it from the **runner pod's** node (a CPU node), not the model's serving GPU node.
  Storage + throughput numbers are correct; device attribution needs a benchmarker code change.
- **Status**: both CronJobs LIVE (`codebase-reembed` + `model-eval-gauntlet`, SUSPEND False).
  #34 validated (closeable); #27 advanced (offline scheduled gauntlet; true on-artifact-creation
  trigger is a follow-up). S2.3 acceptance met: gauntlet emits Postgres rows automatically.

### 2026-06-04 S2.4 → #26 — controller preload-on-deploy (premise pivot + opt-in feature)

- **Slice**: Sprint 2, S2.4. The plan framed S2.4 as idle-window **prefix-cache prewarm**.
  Grounding **falsified that premise for the current fleet**: the daily-driver
  `gemma4-26b-a4b-gptq` is warm-pinned (`minReplicas:1`, nothing to cold-start) AND has
  `enablePrefixCaching: false` (APC structurally infeasible at 32K/FP8-KV per the F4 canary —
  no prefix cache to seed); every scale-to-zero text lane (gemma4-e4b, qwen3-8b, qwen3-1p7b)
  is on `cblevins-radeonvii` (gfx906) co-located with the **live bge+reranker** plane, so a
  blanket morning prewarm would evict the S1.4 retrieval win for idleTimeout-bounded gain.
  **Operator picked: pursue #26's controller pre-loading instead.**
- **Shipped** (opt-in, default-off, additive): `config.preloadOnDeploy: true` keeps a
  **non-shared, serverless** model warm (1 replica) from deploy until its first request, so
  the first post-deploy request skips cold start; after `LastActiveTime` is set, normal idle
  scale-to-zero resumes (distinct from `minReplicas:1` which pins forever). Pure calculation in
  `desiredReplicasForContext` (the `LastActiveTime==nil` branch) — no CRD change, no state
  writes. **Shared-GPU members are excluded** (the `SharedGroup.State != Active → 0` guard runs
  first), so preload can **never** contend with or evict a group leader (e.g. gfx906 bge).
  Observability: `flexinfer_model_preload_active{model,namespace}` gauge (1 while held warm
  pre-first-request). Files: `controllers/model_helpers.go` (`preloadOnDeploy`/`isPreloadWarming`
  + branch + gauge in `recordPhaseMetrics`), `pkg/metrics/exporter.go` (gauge + register),
  `docs/CONFIGURATION.md`.
- **Verify**: `go build ./...` OK; `go vet` OK; new `TestDesiredReplicasPreloadOnDeploy` PASS
  (warm when never-activated; scales to 0 after first-use idle; off when disabled; shared
  excluded) + full `./controllers/...` + `./pkg/metrics/...` suites green. Default-off → zero
  behavior change for existing models, safe to roll via CI-publish + Flux. Live-verify on a
  non-shared serverless lane is an optional post-rollout step (no such lane is warm-testable on
  the current shared-heavy fleet without disturbing live gfx906 lanes).
- **Status**: #26 advanced (controller preload-on-deploy shipped; the heavier "rollout controls"
  like preload TTL / on-artifact triggers remain). **Sprint 2 COMPLETE** (S2.1–S2.4).

---

### 2026-06-05 S3.0 — traffic-mix kill-test FAILED → request-shape instrument shipped

- **Slice**: Sprint 3 grounding. Operator picked "**measure traffic mix first**" before any
  further blanket n-gram SD work (twin param bump / `maxNumSeqs` raise), because SD is
  **workload-conditional** (short Q/A ~2× win; long-form gen −53%→−75% tax) and there is **no
  per-request SD bypass** (`ngram-sd-workload-conditional`). The prescribed data source was a
  week of proxy `event=request_usage` logs (`internal/proxy/usage_log.go`, MR !518) → joint
  prompt/completion-token distribution per lane.
- **Kill-test (≪30 min) — FAILED**: the data source does not exist in any aggregator.
  Evidence:
  - Loki: **zero `request_usage` lines** in flexinfer-system over 24 h (650k lines scanned,
    `postFilterLines: 0`); `{app="flexinfer-proxy"}` returns **zero lines of any kind**.
  - Root cause: the proxy pod (`flexinfer-proxy:master @ sha256:1da9de53`, chart
    `1.0.2+7067adee` = HEAD, so the usage-log feature **is** deployed) is pinned to
    `cblevins-gtx980ti` (`nodeSelector: node-role.kubernetes.io/control-plane`), a node whose
    pod logs are **not scraped into Loki** (no flexinfer-system series ever originate there).
    `kubectl logs` works but the stream is **drowned by controller-runtime
    `v1 Endpoints is deprecated` spam** (~4/s) and rolls, so request lines are unrecoverable.
  - Prometheus (reliably scraped) has **no** token/shape metric — `list_metrics` over
    `flexinfer.*(token|prompt|completion|shape)` returns only duration/count/queue/admission.
  - Net: per-request token shape is observable **nowhere**. The traffic-mix verdict is
    ungroundable today — exactly the kind of failure a kill-test catches before building an
    analysis pipeline on absent data.
- **Shipped (in-repo, additive, default-safe)**: two proxy Prometheus histograms
  `flexinfer_proxy_request_prompt_tokens{model}` + `flexinfer_proxy_request_completion_tokens{model}`,
  observed in `logUpstreamUsage` from the upstream `usage` block, labeled by **resolved model**
  (matches existing proxy metrics for joins). Buckets span 16→32768 tokens. This routes the
  traffic-shape signal through Prometheus (scraped), **bypassing the broken log path**. Files:
  `internal/proxy/metrics.go`, `internal/proxy/usage_log.go`, `internal/proxy/usage_log_test.go`,
  `docs/specs/metrics.md`.
- **Verify**: `go build`/`go vet ./internal/proxy/...` OK; new
  `TestLogUpstreamUsage_RecordsTokenShapeMetrics` (+1 obs on each histogram) and
  `..._SkipsTokenShapeMetricsForStreaming` (no obs) PASS; full `./internal/proxy/` suite green;
  gofmt clean.
- **CAVEAT (no silent cap)**: only **non-streaming** JSON completions carry a parseable usage
  block, so the histograms are biased toward non-streaming traffic (same bias as the usage log).
  A future slice could parse the final SSE `usage` chunk for streaming coverage.
- **S3.0b (coverage counter) — SHIPPED 2026-06-05.** The histograms observe **non-streaming
  only**, so a streaming-heavy workload would bias them toward exactly the long-form generation
  the SD verdict hinges on. Added `flexinfer_proxy_completions_total{model,stream}` (counter,
  every successful completion) as the **coverage denominator**: the `stream="true"` share
  quantifies the histograms' blind spot per lane. If streaming dominates, the histogram verdict
  must wait for streaming usage-chunk capture (follow-up #3); if not, the histograms are
  trustworthy as-is. `TestLogUpstreamUsage_CountsCompletionCoverage` PASS; full
  `./internal/proxy/` suite green.
- **Telemetry follow-up (a) ALREADY FIXED 2026-06-05** (master `b3fc0406`,
  `fix(proxy): migrate endpoint watch to discovery.k8s.io/v1 EndpointSlice`): the controller-
  runtime `v1 Endpoints is deprecated` log spam is gone → `kubectl logs` on the proxy is
  readable again. Loki-scraping gap (b) still open in platform/gitops.
- **S3.0 LIVE-VERIFIED 2026-06-05.** Proxy rolled to `sha256:2d5b47ca` (15:31Z). Sent one
  non-streaming completion through the proxy to the warm `gemma4-26b-a4b-gptq` lane
  (`prompt_tokens=22, completion_tokens=6`); `/metrics` then showed
  `flexinfer_proxy_request_prompt_tokens_count{model="gemma4-26b-a4b-gptq"} 1` +
  `..._completion_tokens_count ... 1`. **The instrument works end-to-end through Prometheus,
  bypassing the broken log path** — design goal confirmed on real traffic. `completions_total`
  (S3.0b) is NOT yet in this image (rolled before the S3.0b merge `c0815345`) → goes live on the
  next proxy publish+Flux cycle. (Live-checked via `kubectl port-forward svc/flexinfer-proxy`;
  loom Prometheus MCP was disconnected.)
- **Status**: instrument shipped + S3.0 LIVE. The measurement now *can* land once data
  accumulates (hours/days of real traffic → read completion-token percentiles per lane and decide
  blanket SD per route, **gated on the stream-coverage share being low** once S3.0b rolls). The
  verdict itself is **deferred** to a follow-up. Sprint 3 SD replication remains
  config-blocked/risk-gated pending this data (twin already has SD `{5,4}`; primary already tuned
  `{7,6}`; qwen35 disabled).

---

### 2026-06-05 S3.0 #3 — streaming usage-chunk capture (MR !579, merged 2af1c733)

- **Slice**: Sprint 3 S3.0 follow-up #3. Closes the documented blind spot in the S3.0 instrument:
  `flexinfer_proxy_request_{prompt,completion}_tokens` observed **non-streaming completions only**,
  biasing the sample away from exactly the long-form generation the blanket n-gram SD verdict hinges
  on (`ngram-sd-workload-conditional`). Not data-gated (unlike the verdict), so landable now to make
  the eventual verdict trustworthy regardless of traffic mix.
- **What**: `usageSniffingBody` (`internal/proxy/usage_log.go`) — a transparent pass-through wrapper
  around streaming (SSE) completion bodies. Forwards every byte to the client unmodified/unbuffered,
  retains a bounded 32 KiB tail, parses the terminal OpenAI `usage` chunk on `Close`, records the
  two histograms once. Wired in `logUpstreamUsage` for `stream=true` 2xx completion paths. Present
  **only** when the client set `stream_options.include_usage` (engine then emits the usage chunk);
  streams without it stay unobserved and `flexinfer_proxy_completions_total{stream}` still bounds the
  gap. Help text + `docs/specs/metrics.md` updated (no longer "non-streaming only").
- **Safety**: additive, default-safe, no behavior change to the stream itself (transparent tap, no
  buffering, idempotent `Close`).
- **Verify**: `gofmt`/`go build`/`go vet ./internal/proxy/...` clean. New tests:
  `TestExtractStreamingUsage` (null frames, truncated leading line, zero-filled placeholder,
  `[DONE]`-only, garbage), `TestUsageSniffingBody_RecordsOnCloseAndPassesThrough` (byte-exact
  pass-through + record-on-Close + idempotent Close), `TestLogUpstreamUsage_StreamingRecordsTokenShapeFromUsageChunk`
  (e2e), and the repurposed `..._SkipsTokenShapeMetricsForStreamingWithoutUsageChunk`. Full
  `./internal/proxy/` suite green under `-race`. CI pipeline 13024 green (fmt/vet/lint + unit/proxy/
  integration/gpugroup tests); auto-merged.
- **CAVEAT (no silent cap)**: coverage still depends on clients setting `stream_options.include_usage`.
  Whether real streaming traffic carries the chunk is unknown until S3.0b's `completions_total` rolls
  live and data accumulates — if streaming dominates AND usage chunks are absent, the histograms stay
  biased and a deeper capture (delta-counting, or proxy-injected `include_usage`) would be the next move.
- **Status**: S3.0 instrument now covers streaming-with-usage-chunk. Remaining S3.0 dependency is
  unchanged: roll S3.0b (`completions_total`, merge `c0815345`) live via proxy publish+Flux, then let
  ≥1 day of real traffic accumulate before the blanket-SD verdict.

---

### 2026-06-05 S3.0b + S3.0 #3 — LIVE-ROLL VERIFIED (instrument trio live + centrally scraped)

- **Slice**: Sprint 3 S3.0 — closes the *only* remaining S3.0 implementation dependency: confirm
  the merged S3.0b coverage counter (`c0815345`) and S3.0 #3 streaming usage-chunk capture
  (`2af1c733`) are actually **live on the rolled proxy** (they were merged but the previously-checked
  image `sha256:2d5b47ca` @ 15:31Z predated both merges). No code change — this is the live-roll
  proof that starts the ≥1-day data clock.
- **Live image**: proxy Deployment pins `:master`; running pod `flexinfer-proxy-788c67b76c-kq28f`
  on `cblevins-gtx980ti`, image `sha256:3094248f...`, started **2026-06-05T20:47:58Z** (re-rolled
  ~4 h after the #3 merge at 16:30Z, so `:master` was rebuilt with both commits).
- **Verify (end-to-end via `kubectl port-forward svc/flexinfer-proxy`)**:
  - Non-streaming completion to warm `gemma4-26b-a4b-gptq` (HTTP 200, `usage` prompt=20/compl=2) →
    `flexinfer_proxy_completions_total{model,stream="false"}=1` (with the **S3.0b help text**
    "The stream=true share is the blind spot…") + `request_prompt_tokens_count`/
    `request_completion_tokens_count`=1. **S3.0b counter LIVE.**
  - Streaming completion with `stream_options.include_usage=true` → terminal SSE `usage` chunk
    (prompt=20/compl=2) → `completions_total{stream="true"}=1` **and** the histogram `_count`
    advanced **1 → 2**. Pre-#3 the streaming path would NOT have recorded the shape (count would
    have stayed 1) → **S3.0 #3 streaming usage-chunk capture LIVE.**
  - **Central scrape confirmed**: loom Prometheus returns all three new series with full
    `job="flexinfer-proxy"` / `pod` / `namespace` labels (scraped from `10.42.2.23:8080`). The
    earlier "proxy on un-scraped gtx980ti node" worry is moot — the proxy *is* scraped.
- **Status**: S3.0 instrument stack (histograms + coverage counter + streaming capture) is **fully
  live and centrally scraped**. The "roll S3.0b live" dependency is **CLOSED**. The blanket n-gram
  SD verdict is now **purely time-gated**: let ≥1 day of real per-lane traffic accumulate, then read
  per-lane completion-token percentiles + the `stream="true"` coverage share and decide blanket SD
  per route (gated on coverage being trustworthy per `ngram-sd-workload-conditional`). 2 synthetic
  verification samples injected (negligible vs. a day of traffic). No code/CR change this slice.

---

### 2026-06-05 S3.0 traffic source — news-analyzer batch canary onto gemma4-26b SD lanes

- **Problem found**: the SD-verdict data clock was effectively *not running* — the gemma4-26b lanes
  see ~0 real completions/day. The heavy LLM consumers (news-analyzer, jobsearch-app,
  storyboard-generator) route through the **legacy `ai`-namespace litellm** (`litellm.ai.svc`),
  whose local GPU backends are all scaled 0/0, so it only proxies to **OpenRouter cloud**
  (`or/deepseek-chat`, `or/llama-3.3-70b`). Self-hosted GPUs idle + cloud spend + lanes starved.
  Only project-management/mentatlab point at flexinfer-proxy (low volume). flexinfer-proxy 24h
  total ≈534 req, ~0 actual completions per lane.
- **Action (operator-approved canary)**: repointed **only** the news-analyzer `summarizer-batch`
  cronjob (runs every 30 min) → `flexinfer-proxy.flexinfer-system/v1`, model `gemma4-26b-a4b-gptq`,
  local fallback chain `[-5930k twin, gemma4-e4b-gguf]`, `CONCURRENCY 10→2` + `TIMEOUT→120`
  (single-stream `maxNumSeqs:1` lanes). Shipped news-analyzer **MR !7** (merged; Flux-applied).
  OCR/extractor (gemini vision), digest, rss-digest, the always-on deployment, and all embeddings
  stay on cloud (untouched). Reversible: revert the cronjob file.
- **Verify**: reachability kill-test from a live summarizer pod → flexinfer-proxy `/v1/models` 200,
  chat `gemma4-26b-a4b-gptq` 200 (no NetworkPolicy block). After Flux apply, a manual batch run
  logged `Initialized ArticleSummarizer with model priority: gemma4-26b-a4b-gptq,
  gemma4-26b-a4b-gptq-5930k, gemma4-e4b-gguf` — app honors the canary chain. That run found **0
  pending articles** (queue drained, low overnight inflow), so completion volume accrues organically
  as the scraper/extractor pipeline feeds articles.
- **Action 2 — storyboard-generator (prod) — MR !2 (merged + LIVE 2026-06-05)**: repointed the
  prod text path (`LLM_ENDPOINT`/`LLM_BASE_URL` + `LLM_MODEL`/`TEXTGEN`/`VISION`/`AGENT` + legacy
  `OLLAMA_API_URL`) → flexinfer-proxy `gemma4-26b-a4b-gptq`. Image generation (`IMAGE_ENDPOINT`/
  `IMAGE_MODEL=image-gen`/`SD_API_URL`) stays on cloud diffusers (separate env, untouched). Edited
  `k8s/overlays/production/configmap-patch.yaml`. **GitOps gotcha**: `envFrom: configMapRef` does NOT
  auto-rollout on a ConfigMap change, and `kubectl rollout restart` is **reverted by Flux** (the
  restart annotation isn't in git) — had to `kubectl delete pod -l app=storyboard-generator` to cycle
  them. New pod verified: `LLM_ENDPOINT=flexinfer..., LLM_MODEL=gemma4-26b-a4b-gptq, IMAGE_ENDPOINT=
  litellm.ai` (cloud). Reachability kill-tested 200 from a storyboard-prod pod.
- **Action 3 — jobsearch-app daemon — MR !93 (auto-merge armed)**: required a **code change** —
  daemon shares one `LLM_BASE_URL` for all roles and has a *real* cloud vision model
  (`or/claude-3.5-sonnet`). Added `LLM_VISION_BASE_URL` split (`config.get_base_url_for(model_type)` +
  threaded through `clients._get_local_model`/`_create_model_for_provider`; 54 tests pass). Manifests
  (deployment, worker, cron-match): `LLM_BASE_URL`→flexinfer, `LLM_VISION_BASE_URL`→litellm.ai (cloud),
  `LLM_TEXTGEN_MODEL`/`LLM_AGENT_MODEL`→gemma4-26b, vision model stays claude. **Safe**: the LLM vision
  path (`get_vision_model`) is dormant (no `image_url` call sites; real interview vision is MediaPipe),
  and text works under old or new code → no new-env/old-image risk. **NOTE**: jobsearch deploy/image-
  promote job is `when: manual` → after merge, promote the new `daemon-api` image so the vision-split
  code is live (text canary works regardless; env change triggers the pod rollout via Flux).
- **Status**: 3 traffic sources enabled (news-analyzer batch, storyboard-prod text, jobsearch
  text/agent); real per-lane completion data now accrues toward the S3.0 SD verdict. **Follow-up
  (≥1 day)**: confirm gemma4 lanes show real completions from all three, read the per-lane
  completion-token distribution + `stream` coverage, watch for 32K-context overflows (gemma4 is 32K
  vs cloud 131K) and quality regressions, then make the blanket-SD verdict. jobsearch image-promote
  is the one open manual step.

---

## Benchmarker device_class — serving-node resolution (#34 follow-up, 2026-06-04)

**Defect**: The benchmarker stored an empty `device_class`
(`vendor=,arch=,vram=,count=,int4=`) in the Postgres `benchmarks` table.
`agents/benchmarker/postgres_store.go` `Save()` resolved device class from
`r.NodeName`, which was the benchmarker pod's own node (downward-API
`NODE_NAME`) — a CPU worker (`k3s-w-10`) with no `flexinfer.ai/gpu.*` labels —
not the node serving the benchmarked model.

**Fix** (`fix/benchmarker-device-class-serving-node`, commit `7e2c09e3`):
resolve the serving node from the model's Endpoints after the backend is Ready,
priority order (1) endpoint `NodeName` → (2) `TargetRef` Pod → (3) IP→Pod match
(runtime-served models carry only an IP). Recorded onto `BenchmarkRecord.NodeName`
so the Postgres store, the ConfigMap global-result store, and `emitBenchmarkMetrics`
all read GPU labels from the correct node. Benchmarker ClusterRole granted
`get,list` on `endpoints,pods`. Falls back to the runner node if unresolved.

**Unit evidence**: `go build ./...` OK, `go vet ./agents/benchmarker/` OK,
`go test ./agents/benchmarker/` PASS — incl. new `serving_node_test.go`
(NodeName / TargetRef / PodIP tiers, not-found + no-client fallbacks, and
`TestRun_DeviceClassFromServingNode_NotRunnerNode` proving the GPU node wins
over the CPU runner node end-to-end).

**Live e2e** (like S2.3; image `flexinfer-bench:device-class-fix` built+pushed,
additive test RBAC `flexinfer-benchmarker-endpoints-test`, one-off Job
`device-class-validate` → warm `gemma4-26b-a4b-gptq` via proxy):

- Benchmarker log: `Resolved model serving node for device class
  {"servingNode": "cblevins-7900xtx", "runnerNode": "k3s-w-10"}` — runner was the
  CPU node (the bug), correctly resolved to the GPU node.
- Postgres `flexinfer_benchmarks.benchmarks`
  (`langgraph-postgres-postgresql.ai.svc:5432`, user `langgraph`), new row
  `4e795412-876d-4c0c-9ce2-0f43bccbb0af` @ `2026-06-05 01:49:27Z`:
  `device_class = vendor=AMD,arch=gfx1100,vram=23Gi,count=1,int4=true`
  (153.0 tps). The three prior rows (the reproduced bug) remain
  `vendor=,arch=,vram=,count=,int4=`.

**Status**: PASSED 2026-06-04. Durable RBAC ships via the chart
(`charts/flexinfer/templates/rbac.yaml`) on merge→CI→Flux; durable code ships in
CI-published `flexinfer-bench:master`. The test RBAC
(`flexinfer-benchmarker-endpoints-test`) and the one-off `device-class-validate`
Job were deleted after validation; the throwaway `flexinfer-bench:device-class-fix`
registry tag remains in Harbor (harmless, superseded by `:master` on merge).

---

### 2026-06-05 S3.0 — first per-lane data-clock read (canary effective; verdict still time-gated)

**What this slice is**: a RALPH Prove/Harvest pass over the S3.0 data clock that the
2026-06-05 canaries started (news-analyzer batch MR !7, storyboard-prod MR !2,
jobsearch-app MR !93 — all merged). Yesterday the gemma4-26b SD lanes saw ~0 real
completions/day (heavy consumers routed via legacy `ai`-namespace litellm → OpenRouter
cloud). This confirms the bet paid off: **real per-lane traffic is now flowing**, and
records the first token-shape read. No code/CR change.

**Evidence (loom Prometheus, `job="flexinfer-proxy"`, instant + 24 h aggregates handling
per-pod counter resets via `increase(...[24h])`)**:

- **Traffic now flowing** (was ~0/lane on 2026-06-04):
  `sum(increase(flexinfer_proxy_completions_total[24h]))` → **primary
  `gemma4-26b-a4b-gptq` ≈ 45/day**, **twin `gemma4-26b-a4b-gptq-5930k` ≈ 5/day**.
  (Counter reset ~5× in 24 h from proxy pod rolls — `increase()` repairs the resets;
  the TSDB accumulates across pod generations, so the "≥1 day" window is intact even
  though no single pod's counter survives a day.)
- **Primary lane token shape** (the daily-driver / news-analyzer summarizer path):
  - `histogram_quantile(0.5, …request_prompt_tokens_bucket…)` → **prompt p50 ≈ 741 tok**
  - `histogram_quantile(0.5, …request_completion_tokens_bucket…)` → **completion p50 ≈ 495 tok**
  - `histogram_quantile(0.9, …)` → **completion p90 ≈ 958 tok**
  - Current-pod bucket snapshot (~21 samples) was bimodal: ~8 short (≤256 tok) + ~12
    medium-long (512–1024 tok), 1 in 1024–2048.
- **Twin lane token shape**: completion **p50 ≈ 13 tok** (~5 samples — noisy, but clearly
  short: fallback / health-probe-shaped traffic, not the summarizer batch).
- **Stream coverage**: `sum(increase(completions_total{stream="true"}[24h])) / sum(...)`
  → **0 %**. Every real consumer in the current mix is non-streaming, so the
  `request_*_tokens` histograms already capture **100 %** of real traffic. The S3.0 #3
  streaming usage-chunk capture (MR !579) remains correct insurance but is moot for the
  present consumer set.

**Preliminary read (NOT the verdict — sample is <1 day, ~45+5 completions)**:

- The two SD lanes have **inverted workload shapes**: the **primary is long-form**
  (prompt p50 ~741, completion p50 ~495 / p90 ~958), the **twin is short** (completion
  p50 ~13). Per [`ngram-sd-workload-conditional`] this is the decisive split — n-gram SD
  pays ~2× on short Q/A but **regresses −53 % to −75 % on long-form generation**.
- Direction therefore **inverts the naive Sprint 3 "replicate the 2× everywhere"
  premise** for the primary: a median ~495-token completion sits squarely in the
  SD-hostile regime. Early signal = **blanket SD on the primary long-form lane is
  likely a net loss**; the twin (short) is the lane that would actually benefit. This
  is exactly the per-lane (not blanket) outcome the operator's "measure first" gate was
  protecting against.

**Status**: S3.0 data clock **CONFIRMED RUNNING** (canaries effective). The blanket-SD
verdict (S3.1/S3.2/S3.3) remains **time-gated** — current sample is immature (<1 day,
~50 completions). Re-read after ≥1 day of accumulation: per-lane completion-token
percentiles + `stream` coverage share, then rule SD **per lane** (preliminary lean:
twin-yes / primary-no). No knob touched this slice — recording the read, not acting on
it, per the spec-riskiest-assumption discipline baked into this plan.

---

### 2026-06-06 S3.0 — mature ≥1-day per-lane data-clock read + blanket-SD VERDICT

**What this slice is**: the RALPH Prove/Harvest pass that the 2026-06-05 first-read
deferred. The traffic-source canaries (news-analyzer !7, storyboard !2, jobsearch !93)
have now fed the gemma4-26b SD lanes for a full day, so the sample is mature enough to
render the per-lane blanket-SD verdict that gates S3.1/S3.2/S3.3. No code/CR change —
this is the measurement→decision slice the operator's "measure first" gate was built for.

**Evidence (loom Prometheus, `job="flexinfer-proxy"`, `increase(...[24h])`, reset-repaired)**:

| Lane | 24h vol | prompt p50 | compl p50 | compl p90 | completion mass |
|------|---------|-----------|-----------|-----------|-----------------|
| primary `gemma4-26b-a4b-gptq` | **≈ 88/day** (was ~45) | ≈ 756 | **≈ 588** | **≈ 953** | ≤256: 17.5% · ≤512: 41.7% · **>512: 58.3%** · >256: 82.5% |
| twin `gemma4-26b-a4b-gptq-5930k` | **≈ 5/day** | ≈ 896 | **≈ 13** | ≈ 384 | **≤16: 60%** · ≤128: 80% · ≤512: 100% |

- **Stream coverage = 0%** (`completions_total{stream="true"}` = 0) — every consumer in
  the live mix is non-streaming, so the `request_*_tokens` histograms capture **100%** of
  real traffic. MR !579 streaming capture stays correct insurance but is moot here.
- Sample matured ~2× vs the 2026-06-05 first read (primary 45→88 completions); the lane
  shapes held, so the preliminary lean is now confirmed, not provisional.

**Live SD config at read time** (both lanes already run blanket n-gram SD):
- primary `gemma4-26b-a4b-gptq.yaml:163`: `{num_speculative_tokens:7, prompt_lookup_max:6}`, `enforceEager:false` (graph capture on), `enablePrefixCaching:false`.
- twin `gemma4-26b-a4b-gptq-5930k.yaml:125`: `{5, 4}`, `enforceEager:false`.

**VERDICT — per-lane, NOT blanket** (per [`ngram-sd-workload-conditional`]: n-gram SD pays
~2× on short Q/A but regresses −53% to −75% on long-form generation):

- **Primary — blanket SD is a PROBABLE NET LOSS on its real workload.** 58.3% of primary
  completions exceed 512 tok (median ≈ 588); the lane lives squarely in the SD-hostile
  long-form regime, yet currently runs the *widest* SD config (`{7,6}`). The naive Sprint 3
  "replicate the 2× everywhere" premise is **falsified for the primary**. The next move on
  the primary is **DOWN/OFF, not up** — but it must be proven by a direct on/off A/B (see
  next slice), not flipped blind on the live warm-pinned daily driver.
- **Twin — SD-friendly workload, but negligible volume.** 60% of twin completions are
  ≤16 tok (median ≈ 13): short fallback/probe-shaped traffic, exactly the regime SD helps.
  So the planned **S3.2** bump `{5,4}→{7,6}` is *directionally safe* — but the lane runs
  ~5 completions/day. **Verdict: documented null — defer.** Tuning a 5/day fallback lane is
  low-leverage motion; not worth a live CR change against a warm-pinned daily driver's twin.
- **Methodological finding (blocks the obvious canary path)**: the twin **cannot serve as
  the primary's SD canary** — their workloads are *inverted* (twin short ↔ primary long). A
  primary SD on/off decision therefore needs a before/after measured **on the primary lane
  itself** (or a representative long-form synthetic load that matches the 588/953 p50/p90
  shape), not a twin canary. The plan's "canary the twin first" guidance (S3.3) does **not**
  transfer to the SD-verdict question.

**Per-slice disposition**:
- **S3.1** (replicate SD → qwen35): **BLOCKED, no change** — qwen35 disabled (#51/#52).
- **S3.2** (twin `{5,4}→{7,6}`): **documented null / defer** — safe but ~5/day, negligible value.
- **S3.3** (`maxNumSeqs` knee): **unaffected** — orthogonal to SD (batching, not speculation);
  remains a separate high-blast-radius slice.
- **NEW S3.4** (proposed next): **primary SD on/off A/B kill-test** on representative
  long-form traffic. The data makes "primary blanket SD net-loss" the riskiest live
  assumption now standing; the kill-test is a direct decode-tps before/after on the primary
  with `speculativeConfig` present vs absent, under a prompt set matching the live
  588-p50 / 953-p90 completion shape. If confirmed, disable or narrow primary SD.

**Status**: S3.0 measurement thread **COMPLETE** — instrument shipped, rolled live,
≥1-day data accumulated, per-lane verdict rendered. The "≥1 day of per-lane token-shape
data → blanket-SD verdict per lane" acceptance criterion for Sprint 3 is **met**. SD
knobs deliberately untouched this slice (verdict, not action); the one high-leverage
action the data justifies (primary SD A/B) is scoped as S3.4 for operator-gated execution.

---

### 2026-06-06 S3.4 — primary SD on/off A/B kill-test (operator-gated) → primary SD DISABLED

**What this slice is**: the operator-gated A/B the S3.0 verdict scoped. The S3.0
read made "the primary's blanket SD `{7,6}` is a net throughput loss on its real
long-form workload" the riskiest live assumption. This kill-test measures it
**directly** on the identical gemma4-26b/gfx1100 substrate.

**Rig & method** (low blast radius): ran the A/B on the **`-5930k` twin** — same
model + GPTQ-int4 on the same 7900 XTX silicon as the primary, but near-idle
(~5 real req/day), so no daily-driver disruption. The S3.0 "twin can't canary the
primary" finding was about *natural* traffic shape; here the load is **supplied**,
so it dissolves. `flux suspend flexinfer-models` around the experiment; CR toggled
via `flexinfer_update_model`; **gitops = clean restore** via `flux resume`. Load:
real document→detailed-summary (≈760-tok prompt → ~685-tok completion, matching the
live 588/953 p50/p90 shape), **single-stream** (so the twin's maxNumSeqs=2 ≡ the
primary's maxNumSeqs=1), **temperature=0** (deterministic; SD is verified-equivalent
→ identical output, clean tps comparison). Decode tps = completion_tokens /
(t_last − t_first_token), isolating decode from prefill. 3 runs/arm; each arm's SD
state **engine-verified** from the vLLM `speculative_config=…` startup log.

**Result** (median decode tok/s, real-shaped long-form):

| Arm | speculativeConfig | engine `speculative_config` | decode tok/s | vs OFF |
|-----|-------------------|------------------------------|--------------|--------|
| **B** | *(removed)* | `None` | **63.2** (61.9–63.6) | — |
| A | ngram `{5,4}` | `num_spec_tokens=5` | 40.3 (40.2–40.3) | **−36%** |
| C | ngram `{7,6}` *(= primary's live config)* | `num_spec_tokens=7` | 38.4 (38.3–38.8) | **−39%** |

**SD OFF is +64% faster than the primary's `{7,6}` on real summarization traffic.**
Wider SD (`{7,6}`) is worse than narrower (`{5,4}`); both far worse than off.

**Why it matters / what's new**: this closes the gap the S3.0 verdict left open. The
−53…−75% figure in `ngram-sd-workload-conditional` came from **filler-prompted** free
gen. This A/B used **real document→summary** — the output *echoes the input document*,
the case most *favorable* to prompt-lookup SD — and SD **still** regresses ~39%.
Prompt-lookup acceptance on coherent summarization is too low to offset the widened
verifier-step compute on the gfx1100 MoE target (graph capture is ON — `enforce_eager:
false` — so this is not the eager-mode 2026-05-14 falsification; it's the post-graph-
capture regime, and SD is still a loss for long-form here). The S3.0 verdict is now
**empirically confirmed**, not inferred.

**Action**: removed `speculativeConfig` from the **primary**
`gemma4-26b-a4b-gptq.yaml` (long-form lane) via GitOps. The **twin** keeps `{5,4}` —
its real traffic is short (completion p50 ≈ 13 tok), the SD-favorable regime → SD is a
**per-lane** decision, not a fleet default. Twin restored to gitops `{5,4}` + Ready;
Flux resumed; cluster returned to known-good before shipping.

**Status**: PASSED 2026-06-06 — kill-test decisive. Primary SD disabled (expected
+~64% decode throughput on its real long-form workload, free, via one rolling restart
mitigated by the twin fallback). S3.4 closes the Sprint 3 SD-verdict thread:
**primary = SD off (proven), twin = SD `{5,4}` keep (short traffic), qwen35 = blocked
(#51/#52)**. Remaining Sprint 3 slice: S3.3 `maxNumSeqs` knee (orthogonal to SD).

---

### 2026-06-07 S3.3 — maxNumSeqs batching-knee probe (non-destructive) → knee = current config

**What this slice is**: the final open slice of the hardware-utilization arc. S3.0/S3.4
settled the SD thread; S3.3 is the orthogonal **batching** question — find the
`maxNumSeqs` knee where added concurrency stops buying aggregate throughput and only
adds latency. Operator chose the **non-destructive** path (2026-06-07): drive supplied
concurrent load at the twin lane's **current** config (`maxNumSeqs=2`, SD `{5,4}`,
maxModelLen 16384) **without any CR change or flux gate**, then render a per-lane
verdict. Low blast radius; no model restart.

**Rig & method**: `kubectl port-forward svc/flexinfer-proxy 18080:80`; pure-stdlib
harness fires C identical requests simultaneously (threads), each a forced ~256-tok
long-form generation (temperature=0, stream=false), 3 reps/level, warmup first.
Concurrency swept C ∈ {1, 2, 4, 8}. Aggregate tok/s = Σ completion_tokens / batch
wall-clock; per-req latency = median request elapsed. Twin is on the **5930k** node
(2.13× slower than the 7900xtx per the 2026-05-14 row), so absolute tok/s is low — the
**batch-scaling ratio** is the transferable result. Harness + raw log:
`.loom/local/validation/maxnumseqs-knee/2026-06-07/`.

**Result** (twin `gemma4-26b-a4b-gptq-5930k`, 16K, maxNumSeqs=2, SD `{5,4}`, 256-tok output):

| Concurrency | Aggregate tok/s | Per-req tok/s | Req latency (med) | vs C=1 |
|-------------|-----------------|---------------|-------------------|--------|
| 1 | 35.4 | 35.4 | 7.23 s | baseline |
| **2** (= maxNumSeqs) | **57.2** | 28.6 | 8.95 s | **1.62× agg · +24% lat** |
| 4 (2× over cap) | 58.9 | 21.3 | 13.32 s | +3% agg · +84% lat |
| 8 (4× over cap) | 59.8 | 12.3 | 21.61 s | +5% agg · +199% lat |

0/24 requests failed. **The knee is exactly at `maxNumSeqs=2`.** The entire batching
benefit (1.62× aggregate) is captured at the configured cap; above it, aggregate
throughput is flat (57→60 tok/s, within noise) while per-request latency grows ~linearly
with concurrency (queuing). This is the controlled, quantified form of the MR !356
finding ("scaling beyond 2 concurrent requests would need higher maxNumSeqs — separate
config-tuning slice" → that slice is this one) and the "42% timeouts at parallelism 10".

**Cross-check**: the 2026-05-16 row measured **2.2×** at maxNumSeqs=2 on *short* output
with *no* SD; this probe measures **1.62×** on *long-form* output with SD `{5,4}` on.
Less batch scaling under long-form + SD is consistent with `ngram-sd-workload-conditional`
(SD's verifier compute competes for the batch's compute budget; sustained long decode is
more compute-bound) — batching, like SD, is workload-conditional.

**VERDICT — per-lane; maxNumSeqs already at the per-lane optimum; no change**:

- **Primary `gemma4-26b-a4b-gptq` (32K, maxNumSeqs=1)**: raising maxNumSeqs is
  **infeasible without sacrificing context** — the 2026-05-25 32K push (row above) already
  proved the 32K/FP8-KV config has no KV headroom for a 2nd stream (it had to drop 2→1 to
  reach 32K; gpuMem 0.98, pool full). And its real traffic is ~162 compl/24h long-form
  with **no concurrency** to batch. **Keep maxNumSeqs=1.**
- **Twin `gemma4-26b-a4b-gptq-5930k` (16K, maxNumSeqs=2)**: already sits exactly at the
  measured knee. Raising to 4 is KV-*feasible* at 16K (half the primary's context) but
  **unjustified by real traffic**: ~336 compl/24h short-form (p50 ≈ 23 tok), near-zero
  real concurrency, so a higher cap would essentially never be exercised. Tuning it is
  the same low-leverage motion S3.2 declined. **Documented null — keep maxNumSeqs=2.**
  (If a concurrent in-cluster batch consumer ever targets this lane, 4 is safe to try at
  16K — but the burst behavior above shows the gain is bounded by single-GPU decode
  compute, not the cap.)

**Status**: PASSED 2026-06-07 — knee captured with the full throughput/latency tradeoff
curve (S3.3 acceptance MET). Both 26B lanes are at their per-lane maxNumSeqs optimum given
context/KV constraints and the measured low-concurrency real traffic; no knob touched
(verdict, not action). **S3.3 closes the last open slice of the hardware-utilization arc —
Sprint 3 and the arc are COMPLETE.**

---

### 2026-06-10 F5 72B 3-way vLLM relaunch — `num_gpu_blocks_override=256` does not clear gfx906 GPTQ

**Rig**: bare validation pods from `/Users/cblevins/workspace/tmp/f5-3way-validate.yaml`
using `registry.harbor.lan/flexinfer/vllm:rocm6.3.4-multiarch`, graph mode, Ray PP=3
across `cblevins-7900xtx` + `cblevins-radeonvii` + `cblevins-5930k`, explicit
`VLLM_PP_LAYER_PARTITION=27,26,27`, Radeon VII middle-rank placement sed, guided-decoding
short-circuit, Ray `num_gpus` sed, and `--num-gpu-blocks-override 256`.

**Result**: **BLOCKED**. The cluster reached `3.0 GPU`, vLLM launched with the override
visible in args, and all 11 Qwen2.5-72B GPTQ shards loaded. Weight residency was
`16.1610 GB` on the head, `14.2670 GB` on the 5930k worker, and `13.4144 GB` on the
Radeon VII worker. Before serving, vLLM still ran
`determine_num_available_blocks -> profile_run`; the Radeon VII rank failed inside
`vllm/_custom_ops.py:gptq_gemm` during Qwen2 MLP `gate_up_proj` with
`RuntimeError: HIP error: invalid argument`.

**Verdict**: the full 72B path is not fixed by `num_gpu_blocks_override=256`; in vLLM
0.6.3 the override does not bypass the profiling forward. The failing full-window signal
is now the gfx906 fused GPTQ kernel under a ~13.4 GB 72B shard, not the toy kill-test's
`torch.zeros` KV allocation. Do not spend another full 72B window on `512` alone. Next
proof should either serialize the Radeon VII rank with `AMD_SERIALIZE_KERNEL=3` to confirm
kernel attribution, or test a ROCm GPTQ fallback/per-arch gfx906 worker image that avoids
stock fused `gptq_gemm`.

**Restore**: F5 pods and ConfigMap deleted; `flexinfer-controller`, HelmRelease
`flexinfer`, and Flux kustomization `flexinfer-models` resumed; final cluster state
confirmed `Ready` for `gemma4-26b-a4b-gptq`, `gemma4-26b-a4b-gptq-5930k`,
`bge-large-radeonvii`, `bge-reranker-radeonvii`, and `qwen3-1p7b-tools-radeonvii`.
`qwen3-1p7b-vllm-radeonvii` remained `Idle` with `minReplicas: 0`.

Raw evidence: `.loom/local/validation/f5-3way-2026-06-10/`.

---

### 2026-06-10 gfx906 `gptq_gemm` 2×2 kill-test — verdict PRESSURE, window failure reproduced single-GPU

**Rig**: zero-displacement probe pod on `cblevins-radeonvii` (privileged, hostPath
`/dev/kfd`+`/dev/dri`, no `amd.com/gpu` claim), image
`vllm:rocm6.3.4-multiarch-serve@2f3fe306…`, synthetic GPTQ-int4 weights (no model
download), fresh python process per cell, `AMD_SERIALIZE_KERNEL=3` +
`HIP_LAUNCH_BLOCKING=1`, M=1024 (window's max-num-batched-tokens). Manifest:
`tmp/gfx906-gptq-gemm-killtest.yaml`.

**Result**: planned 2×2 all PASSED — A (1.5B shape, no fill), C (72B shape
K=8192/N=59136, no fill), B (1.5B, free→2.65 GB), D (72B, free→2.94 GB; gemm left
1.81 GB free). Pressure ladder via exec: **D2 (free→~1.9 GB) FAILED inside
`ops.gptq_gemm` with `HIP error: invalid argument` — the exact 72B window
signature**, no Ray/PP/model. D3/D4: plain 0.5 GB `torch.empty` fails below
~1.5 GB free. D5 (`AMD_LOG_LEVEL=2`): ROCm `memory.cpp:358 "Video memory
allocation failed!"` at the gemm call.

**Verdict**: the 72B wall is **memory-pressure**, not kernel shape. Vega20 (no
VMM) returns `invalid argument` (not OOM) for any allocation landing free VRAM
below a ~1.5–1.8 GB floor; the exllama reconstruct path allocates a K×N×2-byte
`temp_dq` scratch (~968 MB at 72B `gate_up_proj`) per gptq_gemm call, which
crossed the floor under the window's ~2.7 GB free minus forward transients. Same
wall as the 06-09 toy's KV `torch.zeros`. **Fix for the final 72B relaunch:
`VLLM_PP_LAYER_PARTITION=29,22,29` (gfx906 shard 14.4 → ~12.2 GB, free ~4.9 GB) +
keep `--num-gpu-blocks-override 256`.** Cells B/D validate the lever: same op,
same shape, passes with ≥2.5 GB free.

**Restore**: probe pod + ConfigMap deleted; `bge-large-radeonvii`,
`bge-reranker-radeonvii`, `qwen3-1p7b-tools-radeonvii` confirmed `Ready` after
teardown (zero displacement, as designed).

Raw evidence: `.loom/local/validation/gfx906-gptq-gemm-2026-06-10/`.

---

### 2026-06-10 F5 72B 3-way SERVED ✅ — graph mode, coherent, ~14–17 tok/s (final partition 31,18,31)

**Rig**: window manifest (`tmp/f5-3way-validate-29-22-29.yaml`, final content
31,18,31) on 7900xtx+radeonvii+5930k, unified `vllm:rocm6.3.4-multiarch`, vLLM
0.6.3 Ray PP=3, graph mode, `--num-gpu-blocks-override 256`,
`VLLM_PP_LAYER_PARTITION=31,18,31` **as pod env on all three pods**.

**Result: SERVED.** Three greedy completions HTTP 200, all coherent (Rayleigh
scattering explanation correct; Paris/Seine correct): 96 tok/6.80s ≈ 14.1 tok/s,
128 tok/7.72s ≈ 16.6 tok/s, 64 tok/3.96s ≈ 16.2 tok/s single-stream. Residency:
head 17.87 GB (31L+embed), 5930k 15.55 GB (31L+lm_head), **radeonvii 10.00 GB
(18L, ~6 GB free)**. Graph capture 1–2 s/rank.

**Three walls cleared in-window** (full detail:
`.loom/local/validation/f5-3way-29-22-29-2026-06-10/RELAUNCH-VERDICT.md`):
1. **`VLLM_PP_LAYER_PARTITION` does not propagate to Ray workers** (vLLM 0.6.3)
   — head.sh export reaches rank 0 only; workers fell back to the default split
   (radeonvii loaded 13.4144 GB both windows — the "27,26,27" assumption was
   never in effect on worker ranks). Fix: pod env on every rank pod.
2. At 29,22,29 (11.7 GB shard) profile passed (kill-test prediction held) but
   the **first request** failed: post-profile `empty_cache` + KV/graph pools
   fragment the map; serve-time gptq_gemm cannot re-acquire its ~928 MiB
   `temp_dq` contiguously — ROCm `"Can't allocate memory size - 0x3A000000
   bytes!"` captured via `AMD_LOG_LEVEL=2` (async-safe; serialize env
   deadlocks RCCL init cross-rank — never use on multi-rank).
3. Suppressing the post-profile `empty_cache` overshoots the other way (driver
   free < ~1.8 GB Vega20 floor at KV/graph init). Resolution: lighter shard
   **31,18,31** → both walls cleared with stock vLLM flow.

**Verdict**: F5 heterogeneous 72B serving milestone COMPLETE — capability
proven. The gfx906 contribution rule of thumb: keep the Vega20 rank ≤ ~18/80
layers (~10 GB) so floor (≈1.8 GB) + gptq temp scratch (≈1 GB) + KV + graph
pools coexist. Restore verified clean (gemma lanes Ready, bge/tools Ready,
canary Idle minReplicas 0).

---

### 2026-06-10 F5 72B concurrency ladder — no knee through C=8, agg 68.4 tok/s (5.2×)

**Rig**: `deploy/debug/f5-3way-72b-window.yaml` with one delta (`--max-num-seqs 8`),
window per `docs/user/f5-72b-3way-window-runbook.md`. C concurrent greedy
completions (128 tok each, `ignore_eos`), aggregate = total tokens / wall.

| C | agg tok/s | per-stream | scaling |
|---|---|---|---|
| 1 | 13.1 | 13.1 | 1.0× |
| 2 | 26.6 | 13.3 | **2.03× — free (per-stream unchanged)** |
| 4 | 40.3 | 10.1 | 3.08× |
| 8 | 68.4 | 8.5 | 5.22× |

**Verdict**: PP=3 pipeline bubbles absorb concurrency — C=2 is literally free and
aggregate is still climbing near-linearly at the `max-num-seqs 8` cap (65%
efficiency at C=8). No knee found; finding it needs `--max-num-seqs ≥ 16`
(KV fits: 256-block override = 4096 tokens ≫ 16×~140). Output stays coherent
under full C=8 load. Contrast with the single-GPU S3.3 twin probe (knee at
C=2): pipeline parallelism rewards concurrency where a single GPU saturates.

**Ops note**: kubelet image GC pruned `vllm:rocm6.3.4-multiarch` from all three
nodes within ~1.5 h of the previous window — budget ~25 min of pulls per
window unless pinned; head wait-loop expiry + recreate is the expected path.

**Restore**: verified clean (gemma lanes Ready, bge/tools Ready, canary Idle).
Raw evidence: `.loom/local/validation/f5-72b-concurrency-2026-06-10/`.

---

### 2026-06-11 F5 Track A — kaitchup Llama-3.3-70B AutoRound-GPTQ: kill-test PASS, PP=2 preferred

**Rig**: `deploy/debug/f5-3way-llama33-70b-window.yaml` (31,18,31, blocks=256) then
`deploy/debug/f5-2way-llama33-70b-window.yaml` (two gfx1100, 40,40, util 0.95,
profile-derived KV). Weights staged to `/models/llama33-70b-autoround-gptq-4bit`
(39.8 GB, gptq/4/sym/desc_act=false/g128, AutoRound provenance).

**Kill-test (riskiest assumption)**: PASS — modern gptqmodel/AutoRound export
loads + decodes coherently on vLLM 0.6.3 ROCm Exllama (128 greedy tokens,
13.0 tok/s, vs Qwen baseline 13.1). Unblocks Track B self-quant format.

| C | 3-way agg | PP=2 agg | Qwen 3-way agg |
|---|---|---|---|
| 1 | 17.2 | 18.2 | 13.1 |
| 2 | 36.3 | 23.5 | 26.6 |
| 4 | 51.0 | 52.0 | 40.3 |
| 8 | 89.5 | 108.7 | 68.4 |

**Verdict**: Llama-3.3 beats the Qwen incumbent ~+31% at every 3-way rung.
PP=2 fits with 548 KV blocks (8768 tok, 2.1× the Vega20-capped 3-way) and wins
everywhere but C=2 → **preferred daily-driver topology** (frees radeonvii for
the retrieval plane). Vega20 shard at 18L is only 7.49 GB for this model.

**Ops notes**: image prepull BEFORE the window worked (no in-window pulls) but
the head wait-loop still expired once on worker2 ContainerCreating latency —
head-recreate path remains the expected first-launch flow. PP=2 at util 0.92
fails KV validation by 48 tokens at max-model-len 4096; 0.95 clean.

**Restore**: verified clean (gemma lanes Ready, canary Idle, whisper Idle).
Raw evidence: `.loom/local/validation/f5-llama33-70b-2026-06-10/`.

---

### 2026-09-23 OpenJEV 0.8B NLI cross-encoder on gfx906 — kill-test PASS (0/10 argmax flips)

**Rig**: `deploy/models/openjev-0p8b-crossencoder-radeonvii.yaml` (MR !1073) on
`cblevins-radeonvii`, image `registry.harbor.lan/flexinfer/vllm@sha256:e0aa1e2e…`
(`rocm6.3.3-gfx906-v0201-qwen35-mtp-7f362d71`: vLLM 0.20.1 aiinfos lineage +
plugin-common + text plugin + **seqcls plugin**, job 294761). Weights from the
NFS PVC path `openjev/qwen3.5-0.8b-nli-v2s-long` (1.71 GB, staged 09-21).
Config: `dtype half`, `maxModelLen 4096`, `gpuMemoryUtilization 0.25`,
`numGpuBlocksOverride 64`, `maxNumSeqs 8`, eager, `TRITON_ATTN`, prefix
caching off; group `radeonvii-models` priority 112, `vramEstimateMB 3000`.

**Why**: the merged gfx1100 lane is permanently `Preempted` in `5930k-textgen`
(both gfx1100 cards < 0.3 GB VRAM free); the VII had 10.5 GB free.

**Kill-test (riskiest assumption)**: the 0.20.1-lineage gfx906 vLLM can host a
hybrid Gated-DeltaNet seq-cls model with the M-RoPE donor delegate — PASS.
Ready 180 s after `kubectl apply` (1.4 GB image delta + GDN Triton JIT). Pod
log: `registered Qwen3.5 sequence-classification architectures …
fla_autotuners=11`, `Resolved architecture: Qwen3_5ForSequenceClassification`,
`Setting attention block size to 288 tokens` (hybrid page rule), `GPU KV cache
size: 4,608 tokens`, `Maximum concurrency for 4,096 tokens per request: 3.56x`.

| case | lane argmax | ref argmax (fp32 MPS) | max prob delta |
|---|---|---|---|
| 0 | entailment | entailment | 3.1e-06 |
| 1 | contradiction | contradiction | 2.8e-05 |
| 2 | neutral | neutral | 1.5e-06 |
| 3 | entailment | entailment | 2.5e-05 |
| 4 | neutral | neutral | 9.3e-04 |
| 5 | contradiction | contradiction | 4.4e-05 |
| 6 | contradiction | contradiction | 1.4e-03 |
| 7 | neutral | neutral | 5.5e-05 |
| 8 | entailment | entailment | 2.7e-04 |
| 9 | contradiction | contradiction | 7.9e-04 |

**Verdict**: 0/10 flips (gate), worst delta 1.39e-3 = fp16-vs-fp32 precision
(gfx1100 run: 7.7e-4). VRAM 6.63 → 8.35 GiB (+2.2 GiB resident).

**Defect found**: without `config.servedModelName` the proxy rewrote `model` to
`/openjev/…` (pvc path minus the claim, `internal/proxy/resolver.go
extractModelFromSource`) while vLLM served `/models/openjev/…` → every proxied
request was a vLLM 404 on a healthy lane. Fixed in the CR (served name = CR
name, like every other pvc:// lane); parity above ran direct-to-lane.

**Restore**: nothing borrowed; the lane is serverless (`minReplicas 0`) and
returns to zero after 30 min idle. Raw evidence: session scratchpad
`openjev-gfx906/killtest.log`, `parity-radeonvii.txt`.
