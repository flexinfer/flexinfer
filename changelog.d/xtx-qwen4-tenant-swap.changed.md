- The 7900 XTX's always-on text tenant is now `qwen4-35b-a3b-xtx` (Qwen4-35B-A3B on llama.cpp b13034, two
  slots on one 163,840-token pool, thinking on by default and capped at 8,192 tokens), after
  KT-QWEN4-TENANT-THINK passed on C2 (row `xtx-qwen4-tenant-think-c2-2026-12-15`). It moves to priority
  300 with `minReplicas: 1` and takes the `mills-warm`, `mills-council` and `xtx-warm` labels and aliases,
  the workhorse failover labels (`workhorse`, `loom-workhorse`, `reasoning`) and the 5930k workhorse's
  context-overflow target. `qwen38-27b-xtx-warm-canary`, the 128K Qwen3.8-27B lane, becomes an on-demand
  lane at 400 with `minReplicas: 0`, reached only by its served name; its pod template is unchanged. The
  daily XTX eval (`model-eval-qwen38-xtx`) follows the tenant, with a 1,024-token probe so the answer
  arrives after the thinking. Canary row: `xtx-qwen4-tenant-swap-2026-12-15`.
