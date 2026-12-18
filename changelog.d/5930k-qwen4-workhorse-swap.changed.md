- The 5930k's always-on workhorse is now `qwen4-35b-a3b-workhorse` (Qwen4-35B-A3B on llama.cpp b13335 with
  the MTP draft head, one slot at 131,072 tokens, q8_0 KV, thinking off by default), the swap (C0) of gate
  KT-QWEN4-WORKHORSE (row `gfx1100-5930k-workhorse-qwen4-2026-12-15`, pending: its bars W1 to W8 run after the
  swap). It moves to priority 900, `warmPolicy: primary` and `minReplicas: 1`, and takes the `workhorse`,
  `loom-workhorse` and `reasoning` labels and LiteLLM aliases and route-priority 100; its serving spec is
  unchanged. `qwen38-27b-autoround-workhorse` (Qwen3.8-27B on vLLM) is parked at 850, `ondemand`,
  `minReplicas: 0`, with no labels, aliases, route-priority or context-overflow target, and keeps its Model and
  Local cache; a request that names it gets 503 (parked behind the primary). Its pod template is unchanged, so a
  revert boots the same lane. The `qwen38-27b` label and alias are dropped. The weekly `model-eval-gauntlet`
  CronJob and the 5930k ModelBackfill (`model-eval-qwen38-5930k`, terminal Failed since 2026-09-22, which the
  spec change resets) target the Qwen4 lane on llama.cpp.
