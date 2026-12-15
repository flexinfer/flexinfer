Staged lane `qwen4-35b-a3b-workhorse`: Qwen4-35B-A3B on the 5930k through llama.cpp b13034, the candidate to
replace the always-on workhorse. It has two slots of 65,536 tokens with separate f16 KV, thinking off by default
(a request can opt in), and batch equal to ubatch (512). At priority 850, on demand with `minReplicas: 0` and no
labels or aliases, it is statically parked behind the 900 workhorse, which keeps serving everything. Merging it
stages a 30 GiB cache on the 5930k and holds the b13034 image there. The swap is a later MR that depends on gate
KT-QWEN4-WORKHORSE (matrix row `gfx1100-5930k-workhorse-qwen4-2026-12-15`, pending; the owner sets the bars).
