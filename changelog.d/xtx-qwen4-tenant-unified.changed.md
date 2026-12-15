- Window-gated: the 7900 XTX's always-on text tenant `qwen4-35b-a3b-xtx` moves to the unified spec both
  gfx1100 cards are to run: one slot at 131,072 tokens instead of two unified slots over 163,840
  (`LLAMA_ARG_KV_UNIFIED` dropped, q8_0 KV kept), thinking off by default with callers opting in per request
  through `chat_template_kwargs.enable_thinking: true` (the 8,192-token budget caps an opt-in; a top-level
  `reasoning_effort` alone does not opt in), and the GGUF pinned at `3260a77d` (retrained MTP head). Merging
  re-stages about 30 GiB and holds the tenant down for the download and a load. The b13335 image and the MTP
  draft keys join before the MR leaves Draft, once KT-QWEN4-MTP passes. Gate row:
  `xtx-qwen4-tenant-unified-2026-12-15` (pending).
