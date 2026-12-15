Staged lane `qwen4-35b-a3b-workhorse`: Qwen4-35B-A3B on the 5930k through llama.cpp, the candidate to replace
the always-on workhorse. It runs the one spec chosen for both 7900 XTX cards: one slot of 131,072 tokens with
q8_0 KV, at the GGUF revision that carries the retrained MTP draft head, thinking off by default (a request can opt
in). The swap requires the MTP head, so the lane takes the llama.cpp b13335 image, `specType: draft-mtp` and
`draftMax: 2` only after kill test KT-QWEN4-MTP (row `xtx-qwen4-mtp-killtest-2026-12-15`) certifies them; until
then it carries the b13034 image and no speculative settings. At priority 850, on demand with `minReplicas: 0` and
no labels or aliases, it is statically parked behind the 900 workhorse, which keeps serving everything. Merging it
stages a ~30 GiB cache on the 5930k and holds the b13034 image there. The swap is a later MR that depends on gate
KT-QWEN4-WORKHORSE (matrix row `gfx1100-5930k-workhorse-qwen4-2026-12-15`, pending; the owner sets the bars).
