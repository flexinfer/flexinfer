Staged lane `qwen4-35b-a3b-workhorse`: Qwen4-35B-A3B on the 5930k through llama.cpp, the candidate to replace
the always-on workhorse. It runs the one spec chosen for both 7900 XTX cards and certified by kill test
KT-QWEN4-MTP-FIT64 (row `xtx-qwen4-mtp-fit64-2026-12-17`, `pass`): llama.cpp b13335, the GGUF revision with the
retrained MTP draft head, `specType: draft-mtp` with `draftMax: 2`, one slot of 131,072 tokens, q8_0 KV for the main
and the draft context, a draft micro-batch of 64 (`LLAMA_ARG_SPEC_DRAFT_N_UBATCH`), thinking off by default (a request
can opt in). At priority 850, on demand with `minReplicas: 0` and no labels or aliases, it is statically parked behind
the 900 workhorse, which keeps serving everything. Merging it stages a ~30 GiB cache on the 5930k and holds the b13335
image there. The swap is a later MR that depends on gate KT-QWEN4-WORKHORSE (matrix row
`gfx1100-5930k-workhorse-qwen4-2026-12-15`, pending; the owner accepted its bars).
