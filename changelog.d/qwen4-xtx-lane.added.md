Proposed lane `qwen4-35b-a3b-xtx`: Qwen4-35B-A3B on the 7900 XTX through llama.cpp b13034, 131,072 context,
on demand and called by name (`qwen4`). It sits at priority 400, between the 128K lane and the creative tier,
and uses the typed `overrideTensor`, `loadMode`, `lazyMode` and `reasoning` keys, so it needs a controller built
from `2308eeb9` or later. It stays only if matrix row `xtx-qwen4-35b-a3b-lane-2026-12-13` (KT-QWEN4-LANE) holds.
