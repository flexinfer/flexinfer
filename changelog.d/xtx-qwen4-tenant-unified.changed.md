- Window-gated: the 7900 XTX's always-on text tenant `qwen4-35b-a3b-xtx` moves to the unified spec both
  gfx1100 cards are to run: one slot at 131,072 tokens instead of two unified slots over 163,840
  (`LLAMA_ARG_KV_UNIFIED` dropped, q8_0 KV kept), thinking off by default with callers opting in per request
  through `chat_template_kwargs.enable_thinking: true` (the 8,192-token budget caps an opt-in; a top-level
  `reasoning_effort` alone does not opt in), the GGUF pinned at `3260a77d` (retrained MTP head), and the MTP
  draft head on llama.cpp b13335 (`llamacpp@sha256:2b732c7c`): `specType: draft-mtp`, `draftMax: 2`, draft
  p-min 0, q8_0 draft KV and a draft micro-batch of 64 (`LLAMA_ARG_SPEC_DRAFT_N_UBATCH`), the spec certified
  by row `xtx-qwen4-mtp-fit64-2026-12-17`. `gpu.vramEstimateMB` goes from 23,400 to 24,064, from that row's
  peak (24,000 MiB measured); no co-residency on the card changes. The b13335 digest joins the XTX image
  prewarm list beside b13034, which stays as the rollback. Merging re-stages about 30 GiB and holds the tenant
  down for the download and a load. Gate row: `xtx-qwen4-tenant-unified-2026-12-15` (pending).
