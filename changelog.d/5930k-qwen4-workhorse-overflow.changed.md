- `qwen4-35b-a3b-workhorse`, the 5930k workhorse with one slot, sets `flexinfer.ai/overflow-to: qwen4-35b-a3b-xtx`:
  a request that finds its slot busy is served by the 7900 XTX's tenant (same model and spec) when the tenant is
  Ready with a free slot, else it waits in the lane's queue. Depends on prerequisite (5) of gate
  KT-QWEN4-WORKHORSE (row `gfx1100-5930k-workhorse-qwen4-2026-12-15`): the tenant on this spec with its gate
  verdict.
