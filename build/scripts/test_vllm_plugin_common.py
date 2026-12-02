#!/usr/bin/env python3
"""Unit contract for flexinfer_vllm_common's opt-in ROCm tuning paths.

Covers the FlexInfer changes that sit behind env flags: the relaxed FLA
autotune pruning (``FLEXINFER_FLA_AUTOTUNE``), the segmented-attention
autotune at the runtime block-table width
(``FLEXINFER_SEGMENTED_RUNTIME_TABLES``), the input-embedding table in mapped
host memory (``FLEXINFER_EMBED_HOST``), fp8 KV on segmented attention for
gfx11 (``FLEXINFER_SEGMENTED_FP8_GFX11``), that fp8 KV converted through a
table (``FLEXINFER_SEGMENTED_FP8_LUT``) and the scheduler's prefill chunk
sizing (``FLEXINFER_PREFILL_SOLO_CAP``, ``FLEXINFER_PREFILL_CAP_EXEMPT``).
Neither vLLM nor torch is needed:
the tests drive fake vLLM modules whose functions call each other through
module globals, as upstream's do, so each patch is exercised on the same call
path the engine takes.
"""

from __future__ import annotations

import contextlib
import importlib.util
import inspect
import math
import os
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

COMMON_SRC = Path(__file__).parents[1] / "vllm-plugin-common" / "src"
sys.path.insert(0, str(COMMON_SRC))

from flexinfer_vllm_common import (  # noqa: E402
    embed_host,
    prefill_sched,
    rocm,
    segmented,
    segmented_fp8,
    segmented_fp8_lut,
)

SCRIPTS = Path(__file__).parents[2] / "scripts"


def _load_script(filename: str, name: str):
    spec = importlib.util.spec_from_file_location(name, SCRIPTS / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class Config:
    def __init__(self, warps: int, stages: int | None = None) -> None:
        self.num_warps = warps
        if stages is not None:
            self.num_stages = stages


def _fla_module(name: str, *kernels):
    module = types.ModuleType(name)
    for index, kernel in enumerate(kernels):
        setattr(module, f"kernel_{index}", kernel)
    return module


class FlaAutotunePolicyTest(unittest.TestCase):
    PREFIX = "fake_fla_ops."

    def _prune(self, policy, *kernels) -> int:
        module = _fla_module(self.PREFIX + "chunk", *kernels)
        with mock.patch.dict(sys.modules, {module.__name__: module}):
            return rocm.select_rocm_safe_fla_configs((self.PREFIX,), policy)

    def test_single_keeps_the_lowest_stage_and_warp_config(self) -> None:
        kernel = types.SimpleNamespace(
            configs=[Config(4, 3), Config(2, 2), Config(2, 4), Config(1, 2)]
        )
        self.assertEqual(self._prune("single", kernel), 1)
        self.assertEqual(
            [(c.num_warps, c.num_stages) for c in kernel.configs], [(1, 2)]
        )

    def test_relaxed_drops_only_four_plus_stage_configs(self) -> None:
        kernel = types.SimpleNamespace(
            fn=types.SimpleNamespace(
                configs=[
                    Config(2, 2),
                    Config(4, 3),
                    Config(8, 4),
                    Config(2, 5),
                    Config(16, 2),
                ]
            )
        )
        self.assertEqual(self._prune("relaxed", kernel), 1)
        self.assertEqual(
            [(c.num_warps, c.num_stages) for c in kernel.fn.configs],
            [(2, 2), (4, 3), (16, 2)],
        )

    def test_relaxed_keeps_configs_on_triton_default_stages(self) -> None:
        """A Config without num_stages gets Triton's default, 3: it stays."""
        kernel = types.SimpleNamespace(configs=[Config(w) for w in (1, 2, 4, 8)])
        self._prune("relaxed", kernel)
        self.assertEqual([c.num_warps for c in kernel.configs], [1, 2, 4, 8])

    def test_relaxed_falls_back_to_single_when_every_config_stalls(self) -> None:
        kernel = types.SimpleNamespace(configs=[Config(4, 5), Config(2, 4)])
        self._prune("relaxed", kernel)
        self.assertEqual(
            [(c.num_warps, c.num_stages) for c in kernel.configs], [(2, 4)]
        )

    def test_policy_comes_from_the_environment_and_defaults_to_single(self) -> None:
        self.assertEqual(rocm.fla_autotune_policy({}), "single")
        self.assertEqual(
            rocm.fla_autotune_policy({rocm.FLA_AUTOTUNE_ENV: "relaxed"}), "relaxed"
        )
        with self.assertRaises(RuntimeError) as ctx:
            rocm.fla_autotune_policy({rocm.FLA_AUTOTUNE_ENV: "all"})
        self.assertIn(rocm.FLA_AUTOTUNE_ENV, str(ctx.exception))

    def test_invalid_policy_fails_even_off_hip(self) -> None:
        cuda_torch = types.SimpleNamespace(version=types.SimpleNamespace(hip=None))
        with mock.patch.dict(os.environ, {rocm.FLA_AUTOTUNE_ENV: "loose"}):
            with self.assertRaises(RuntimeError):
                rocm.prune_fla_configs_if_needed(cuda_torch)

    def test_wrapper_passes_the_policy_through(self) -> None:
        kernel = types.SimpleNamespace(configs=[Config(2, 2), Config(4, 3)])
        module = _fla_module(self.PREFIX + "chunk", kernel)
        hip_torch = types.SimpleNamespace(version=types.SimpleNamespace(hip="7.2"))
        with (
            mock.patch.dict(sys.modules, {module.__name__: module}),
            mock.patch.dict(
                os.environ,
                {"PYTORCH_ROCM_ARCH": "gfx1100", rocm.FLA_AUTOTUNE_ENV: "relaxed"},
            ),
        ):
            self.assertEqual(
                rocm.prune_fla_configs_if_needed(hip_torch, (self.PREFIX,)), 1
            )
        self.assertEqual(len(kernel.configs), 2)


class FakeTable:
    """A 2-D int32 table: just enough of torch.Tensor for the patch."""

    def __init__(self, rows) -> None:
        self.rows = [list(row) for row in rows]

    @property
    def shape(self):
        return (len(self.rows), len(self.rows[0]) if self.rows else 0)

    def stride(self, dim=None):
        strides = (self.shape[1], 1)
        return strides if dim is None else strides[dim]

    def new_zeros(self, shape):
        rows, columns = shape
        return FakeTable([[0] * columns for _ in range(rows)])

    def __setitem__(self, key, value) -> None:
        rows, columns = key
        for index in range(len(self.rows))[rows]:
            self.rows[index][columns] = value.rows[index]


class FakeTorch:
    float32 = "float32"
    OutOfMemoryError = type("OutOfMemoryError", (RuntimeError,), {})
    accelerator = types.SimpleNamespace(empty_cache=lambda: None)

    @staticmethod
    def inference_mode():
        return contextlib.nullcontext()

    @staticmethod
    def empty(shape, dtype=None, device=None):
        return ("workspace", tuple(shape))

    @staticmethod
    def empty_like(tensor):
        return ("output", tensor)

    @staticmethod
    def linspace(*args, **kwargs):
        return "sinks"


def _fake_warmup(workloads=((1, 1, 2048), (1, 512, 32768), (2, 1, 32768))):
    """Mimic upstream's warmup module: same names, same global call chain."""
    m = types.ModuleType(segmented.SEGMENTED_WARMUP_MODULE)
    m.torch = FakeTorch
    m._TABLES = {}
    m.tuned_widths = []
    m.compiled = []
    m.compiled_kv = []

    def _key(
        device,
        dtype,
        kv_dtype,
        heads,
        kv_heads,
        dim,
        page,
        scale,
        sliding_window=-1,
        causal=True,
        has_sinks=False,
    ):
        return (device, dtype, kv_dtype, heads, kv_heads, dim, page, scale)

    def _make_inputs(
        device,
        dtype,
        kv_dtype,
        heads,
        kv_heads,
        dim,
        page,
        max_tokens,
        workload,
        physical_seq_len=None,
    ):
        batch, _, seq_len = workload
        columns = math.ceil(max(seq_len, physical_seq_len or seq_len) / page)
        table = FakeTable(
            [[row * columns + col for col in range(columns)] for row in range(batch)]
        )
        return ("q", "k", "v", "kc", "vc", table, "starts", "lengths", "kv_scale")

    def segmented_query_capacity(query_len):
        return 1 << (query_len - 1).bit_length()

    def segmented_workspace_shapes(batch, qcap, heads, kv_heads, dim, splits):
        return None if splits == 1 else ((batch, splits), (batch, splits, 1))

    def compile_segmented_attention(
        q,
        out,
        kc,
        vc,
        table,
        starts,
        lengths,
        max_query_len,
        k_scale,
        v_scale,
        scale,
        config,
        workspace,
        *,
        sliding_window=-1,
        causal=True,
        sinks=None,
    ):
        m.compiled.append((table.shape[1], max_query_len, config["bm"], workspace))
        m.compiled_kv.append((kc, vc, k_scale, v_scale))

    def warmup_segmented_attention(
        device,
        dtype,
        heads,
        kv_heads,
        dim,
        page,
        scale,
        max_tokens,
        max_len,
        max_seqs,
        *,
        memory_budget_bytes=None,
        cache_layouts=(),
        cache_budget_bytes=None,
        kv_dtype="bf16",
        sliding_window=-1,
        causal=True,
        max_query_len=8192,
        has_sinks=False,
        physical_max_len=None,
    ):
        key = m._key(device, dtype, kv_dtype, heads, kv_heads, dim, page, scale)
        if key in m._TABLES:
            return
        for workload in workloads:
            inputs = m._make_inputs(
                device,
                dtype,
                kv_dtype,
                heads,
                kv_heads,
                dim,
                page,
                max_tokens,
                workload,
            )
            m.tuned_widths.append(inputs[5].shape[1])
        m._TABLES[key] = {
            "records": [
                {"workload": list(w), "best": {"bm": 16 * (i + 1), "splits": i + 1}}
                for i, w in enumerate(workloads)
            ]
        }

    def _warmup_segmented_attention(layer, device, **limits):
        m.warmup_segmented_attention(
            device,
            "fp16",
            24,
            4,
            256,
            layer.page,
            0.0625,
            2048,
            32768,
            2,
            kv_dtype="fp16",
            physical_max_len=32768,
            **limits,
        )

    def rocm_segmented_attn_autotune_warmup(worker):
        context = worker.vllm_config.compilation_config.static_forward_context
        for layer in context.values():
            if getattr(layer, "segmented", False):
                m._warmup_segmented_attention(layer, "cuda:0", memory_budget_bytes=1)

    for function in (
        _key,
        _make_inputs,
        segmented_query_capacity,
        segmented_workspace_shapes,
        compile_segmented_attention,
        warmup_segmented_attention,
        _warmup_segmented_attention,
        rocm_segmented_attn_autotune_warmup,
    ):
        setattr(m, function.__name__, function)
    return m


class Stride:
    def __init__(self, width: int) -> None:
        self.width = width

    def stride(self, dim):
        return (self.width, 1)[dim]


class FakeStorage:
    def __init__(self, nbytes: int) -> None:
        self.nbytes = nbytes

    def size(self) -> int:
        return self.nbytes


class FakeKV:
    """One K or V view of a bound KV cache: its storage size and dtype."""

    def __init__(self, name, nbytes, dtype="fp16", itemsize=2) -> None:
        self.name = name
        self.nbytes = nbytes
        self.dtype = dtype
        self.itemsize = itemsize

    def untyped_storage(self):
        return FakeStorage(self.nbytes)

    def element_size(self) -> int:
        return self.itemsize

    def view(self, dtype):
        return FakeKV(f"{self.name}:{dtype}", self.nbytes, dtype, self.itemsize)

    def __repr__(self) -> str:
        return self.name


class FakeDtype(str):
    itemsize = 1


class FakeCache:
    def __init__(self, nbytes, dtype="fp16", itemsize=2, numel=1) -> None:
        self.nbytes = nbytes
        self.dtype = dtype
        self.itemsize = itemsize
        self._numel = numel

    def numel(self) -> int:
        return self._numel


def _live_layer(nbytes, *, dtype="fp16", itemsize=2, scales=True, tag="live"):
    """An attention layer whose backend splits a bound cache like upstream's."""
    cache = FakeCache(nbytes, dtype, itemsize)

    def _split_kv_cache(kv_cache):
        assert kv_cache is cache
        return (
            FakeKV(f"{tag}-k", nbytes, dtype, itemsize),
            FakeKV(f"{tag}-v", nbytes, dtype, itemsize),
        )

    layer = types.SimpleNamespace(
        page=400,
        segmented=True,
        kv_cache=cache,
        impl=types.SimpleNamespace(_split_kv_cache=_split_kv_cache),
    )
    if scales:
        layer._k_scale = f"{tag}-k-scale"
        layer._v_scale = f"{tag}-v-scale"
    return layer


GIB = 2**30


def _worker(group_widths, *, runner="v2", layers=None):
    """A worker whose runner holds one attention group and one mamba group.

    Both groups use block size 400, as Qwen3.5's hybrid layout does, but the
    attention table is aligned to 128 tokens (88 columns at 32K) and the mamba
    table is not (82): a block-size key could not tell them apart.
    """
    layers = layers or {
        "model.layers.3.self_attn.attn": types.SimpleNamespace(
            page=400, segmented=True
        ),
        "model.layers.7.self_attn.attn": types.SimpleNamespace(
            page=400, segmented=True
        ),
        "model.layers.0.linear_attn": types.SimpleNamespace(page=400),
    }
    groups = [
        types.SimpleNamespace(
            layer_names=[name for name in layers if "self_attn" in name]
        ),
        types.SimpleNamespace(
            layer_names=[name for name in layers if "linear_attn" in name]
        ),
    ]
    if runner == "v2":
        model_runner = types.SimpleNamespace(
            block_tables=types.SimpleNamespace(
                block_sizes=[400] * len(group_widths),
                input_block_tables=[Stride(width) for width in group_widths],
            )
        )
    elif runner == "v1":
        model_runner = types.SimpleNamespace(
            input_batch=types.SimpleNamespace(
                block_table=types.SimpleNamespace(
                    block_tables=[
                        types.SimpleNamespace(
                            block_size=400,
                            block_table=types.SimpleNamespace(gpu=Stride(width)),
                        )
                        for width in group_widths
                    ]
                )
            )
        )
    else:
        model_runner = types.SimpleNamespace()
    model_runner.kv_cache_config = types.SimpleNamespace(kv_cache_groups=groups)
    return types.SimpleNamespace(
        model_runner=model_runner,
        vllm_config=types.SimpleNamespace(
            compilation_config=types.SimpleNamespace(static_forward_context=layers)
        ),
    )


class SegmentedRuntimeTablesTest(unittest.TestCase):
    def setUp(self) -> None:
        segmented._state.__init__()

    def _installed(self, **kwargs):
        warmup = _fake_warmup(**kwargs)
        segmented.install_segmented_runtime_tables(warmup)
        return warmup

    def test_flag_is_strict_and_off_by_default(self) -> None:
        self.assertFalse(segmented.segmented_runtime_tables_enabled({}))
        env = segmented.SEGMENTED_RUNTIME_TABLES_ENV
        self.assertTrue(segmented.segmented_runtime_tables_enabled({env: "1"}))
        self.assertFalse(segmented.segmented_runtime_tables_enabled({env: "0"}))
        with self.assertRaises(RuntimeError) as ctx:
            segmented.segmented_runtime_tables_enabled({env: "true"})
        self.assertIn(env, str(ctx.exception))

    def test_unset_flag_imports_nothing(self) -> None:
        with mock.patch.object(segmented.importlib, "import_module") as importer:
            self.assertFalse(segmented.install_segmented_runtime_tables_if_enabled({}))
        importer.assert_not_called()

    def test_flag_on_a_vllm_without_the_warmup_module_is_fatal(self) -> None:
        env = {segmented.SEGMENTED_RUNTIME_TABLES_ENV: "1"}
        with mock.patch.dict(sys.modules, {segmented.SEGMENTED_WARMUP_MODULE: None}):
            with self.assertRaises(RuntimeError) as ctx:
                segmented.install_segmented_runtime_tables_if_enabled(env)
        self.assertIn(segmented.SEGMENTED_RUNTIME_TABLES_ENV, str(ctx.exception))

    def test_flag_installs_into_the_imported_module(self) -> None:
        warmup = _fake_warmup()
        env = {segmented.SEGMENTED_RUNTIME_TABLES_ENV: "1"}
        with mock.patch.dict(sys.modules, {warmup.__name__: warmup}):
            self.assertTrue(segmented.install_segmented_runtime_tables_if_enabled(env))
        self.assertTrue(getattr(warmup, segmented.PATCH_MARKER))

    def test_a_reshaped_warmup_module_is_fatal(self) -> None:
        warmup = _fake_warmup()
        del warmup._make_inputs
        with self.assertRaises(RuntimeError) as ctx:
            segmented.install_segmented_runtime_tables(warmup)
        self.assertIn("_make_inputs", str(ctx.exception))

        warmup = _fake_warmup()
        original = warmup.warmup_segmented_attention
        warmup.warmup_segmented_attention = lambda device, dtype, page: original
        with self.assertRaises(RuntimeError) as ctx:
            segmented.install_segmented_runtime_tables(warmup)
        self.assertIn("kv_dtype", str(ctx.exception))

    def test_install_is_idempotent(self) -> None:
        warmup = self._installed()
        patched = warmup._make_inputs
        segmented.install_segmented_runtime_tables(warmup)
        self.assertIs(warmup._make_inputs, patched)

    def test_layer_widths_follow_the_layers_kv_cache_group(self) -> None:
        for runner in ("v2", "v1"):
            with self.subTest(runner=runner):
                worker = _worker([88, 82], runner=runner)
                widths = segmented.runtime_layer_widths(worker)
                context = worker.vllm_config.compilation_config.static_forward_context
                self.assertEqual(
                    {name: widths[id(layer)] for name, layer in context.items()},
                    {
                        "model.layers.3.self_attn.attn": 88,
                        "model.layers.7.self_attn.attn": 88,
                        "model.layers.0.linear_attn": 82,
                    },
                )

    def test_unknown_runner_layout_resolves_no_widths(self) -> None:
        self.assertEqual(segmented.runtime_layer_widths(_worker([88], runner="x")), {})
        # A table list that does not line up with the groups is not guessed at.
        self.assertEqual(segmented.runtime_layer_widths(_worker([88])), {})

    def test_tuning_and_winners_use_the_runtime_width(self) -> None:
        warmup = self._installed()
        warmup.rocm_segmented_attn_autotune_warmup(_worker([88, 82]))

        # Upstream would build 6- and 82-column tables (2048 and 32768 / 400).
        self.assertEqual(warmup.tuned_widths, [88, 88, 88])
        # One compile per tuned record, at the runtime width and with the
        # record's winner; the second layer shares the key and adds nothing.
        self.assertEqual(
            warmup.compiled,
            [
                (88, 1, 16, None),
                (88, 512, 32, (("workspace", (1, 2)), ("workspace", (1, 2, 1)))),
                (88, 1, 48, (("workspace", (2, 3)), ("workspace", (2, 3, 1)))),
            ],
        )
        # Outside the autotune call nothing is widened.
        table = warmup._make_inputs(
            "cuda:0", "fp16", "fp16", 24, 4, 256, 400, 2048, (1, 1, 2048)
        )[5]
        self.assertEqual(table.shape, (1, 6))

    def test_widened_table_keeps_the_upstream_entries(self) -> None:
        warmup = self._installed(workloads=((2, 1, 1200),))
        seen = []
        tune_inputs = warmup._make_inputs

        def record(*args, **kwargs):
            inputs = tune_inputs(*args, **kwargs)
            seen.append(inputs[5].rows)
            return inputs

        warmup._make_inputs = record
        warmup.rocm_segmented_attn_autotune_warmup(_worker([8, 3]))
        self.assertEqual(seen[0], [[0, 1, 2, 0, 0, 0, 0, 0], [3, 4, 5, 0, 0, 0, 0, 0]])

    def test_layers_without_a_runtime_table_keep_upstream_width(self) -> None:
        warmup = self._installed()
        stdout = []
        with mock.patch("builtins.print", side_effect=lambda *a, **k: stdout.append(a)):
            warmup.rocm_segmented_attn_autotune_warmup(_worker([88], runner="x"))
        self.assertEqual(warmup.tuned_widths, [6, 82, 82])
        self.assertEqual(warmup.compiled, [])
        self.assertEqual(len(stdout), 1)
        self.assertIn("no runtime block table", stdout[0][0])

    def test_a_failing_winner_compile_does_not_stop_the_rest(self) -> None:
        warmup = self._installed()
        compile_one = warmup.compile_segmented_attention

        def flaky(*args, **kwargs):
            if args[7] == 512:
                raise FakeTorch.OutOfMemoryError("HIP out of memory")
            return compile_one(*args, **kwargs)

        warmup.compile_segmented_attention = flaky
        with mock.patch("builtins.print"):
            warmup.rocm_segmented_attn_autotune_warmup(_worker([88, 82]))
        self.assertEqual([entry[1] for entry in warmup.compiled], [1, 1])

    def test_winners_compile_against_the_live_kv_cache(self) -> None:
        # S4 Q2: a 3.2 GiB cache launches K/V without pointer_range 32 ('D'),
        # the synthetic one with it ('DS'). The compile must see the live views.
        warmup = self._installed()
        layers = {
            "model.layers.3.self_attn.attn": _live_layer(int(3.2 * GIB)),
            "model.layers.7.self_attn.attn": _live_layer(int(3.2 * GIB), tag="l7"),
            "model.layers.0.linear_attn": types.SimpleNamespace(page=400),
        }
        stdout = []
        with mock.patch("builtins.print", side_effect=lambda *a, **k: stdout.append(a)):
            warmup.rocm_segmented_attn_autotune_warmup(_worker([88, 82], layers=layers))
        # One compile per record: the second layer has the same key and the
        # same pointer class, so it adds nothing.
        self.assertEqual(len(warmup.compiled), 3)
        for kc, vc, k_scale, v_scale in warmup.compiled_kv:
            self.assertEqual((repr(kc), repr(vc)), ("live-k", "live-v"))
            self.assertEqual((k_scale, v_scale), ("live-k-scale", "live-v-scale"))
        self.assertEqual(len(stdout), 1)
        self.assertIn("live KV cache (3.20 GiB storage", stdout[0][0])
        self.assertIn("pointer_range_32=no", stdout[0][0])

    def test_layers_whose_caches_differ_in_pointer_class_compile_separately(
        self,
    ) -> None:
        warmup = self._installed()
        layers = {
            "model.layers.3.self_attn.attn": _live_layer(int(3.2 * GIB)),
            "model.layers.7.self_attn.attn": _live_layer(GIB, tag="small"),
        }
        with mock.patch("builtins.print"):
            warmup.rocm_segmented_attn_autotune_warmup(_worker([88, 82], layers=layers))
        self.assertEqual(
            [repr(kc) for kc, _, _, _ in warmup.compiled_kv],
            ["live-k"] * 3 + ["small-k"] * 3,
        )

    def test_layers_without_a_bound_cache_compile_against_the_synthetic_one(
        self,
    ) -> None:
        warmup = self._installed()
        unbound = _live_layer(int(3.2 * GIB))
        unbound.kv_cache = FakeCache(0, numel=0)  # upstream's torch.tensor([])
        stdout = []
        with mock.patch("builtins.print", side_effect=lambda *a, **k: stdout.append(a)):
            warmup.rocm_segmented_attn_autotune_warmup(
                _worker([88, 82], layers={"model.layers.3.self_attn.attn": unbound})
            )
        self.assertEqual(warmup.compiled_kv, [("kc", "vc", "kv_scale", "kv_scale")] * 3)
        self.assertIn("synthetic KV cache", stdout[0][0])

    def test_quantized_live_cache_is_viewed_as_the_kernel_dtype(self) -> None:
        fp8 = FakeDtype("fp8e4m3")
        layer = _live_layer(int(1.6 * GIB), dtype="uint8", itemsize=1, scales=False)
        kc, vc, k_scale, v_scale = segmented.live_kv_cache(layer, fp8)
        self.assertEqual((repr(kc), repr(vc)), ("live-k:fp8e4m3", "live-v:fp8e4m3"))
        self.assertEqual((k_scale, v_scale), (None, None))
        # A dtype of another width cannot be viewed: keep the synthetic cache.
        wide = FakeDtype("fp32")
        wide.itemsize = 4
        self.assertIsNone(segmented.live_kv_cache(layer, wide))

    def test_live_cache_falls_back_on_a_layer_without_the_split_helper(self) -> None:
        layer = types.SimpleNamespace(kv_cache=FakeCache(GIB))
        self.assertIsNone(segmented.live_kv_cache(layer, "fp16"))
        listed = _live_layer(GIB)
        listed.kv_cache = [listed.kv_cache]  # pre-0.32 per-virtual-engine list
        self.assertEqual(repr(segmented.live_kv_cache(listed, "fp16")[0]), "live-k")

    def test_unpatched_module_tunes_at_upstream_width(self) -> None:
        warmup = _fake_warmup()
        warmup.rocm_segmented_attn_autotune_warmup(_worker([88, 82]))
        self.assertEqual(warmup.tuned_widths, [6, 82, 82])
        self.assertEqual(warmup.compiled, [])


# --- embed_host (FLEXINFER_EMBED_HOST) ---------------------------------------


class _Storage:
    def __init__(self, ptr: int) -> None:
        self.ptr = ptr

    def data_ptr(self) -> int:
        return self.ptr


class EmbedTensor:
    """Just enough of a torch tensor for embed_host: rows are plain values."""

    _next_ptr = 1000

    def __init__(self, rows, *, cuda=True, dtype="torch.float16", storage=None):
        self.rows = list(rows)
        self.shape = (len(self.rows), 4)
        self.dtype = dtype
        self.is_cuda = cuda
        self.device = "cuda:0" if cuda else "cpu"
        if storage is None:
            EmbedTensor._next_ptr += 1
            storage = _Storage(EmbedTensor._next_ptr)
        self._storage = storage

    def untyped_storage(self):
        return self._storage

    def is_floating_point(self) -> bool:
        return "float" in self.dtype

    def numel(self) -> int:
        return self.shape[0] * self.shape[1]

    def element_size(self) -> int:
        return 2

    def to(self, device):
        assert device == "cpu"
        return EmbedTensor(self.rows, cuda=False, dtype=self.dtype)

    def index_select(self, dim, rows):
        assert dim == 0
        return [self.rows[row] for row in rows]


class EmbedParam:
    """A Parameter whose tensor attributes follow ``.data``, as torch's do."""

    def __init__(self, data) -> None:
        self.data = data

    def __getattr__(self, name):
        return getattr(self.data, name)


class FakeEmbedTorch:
    long = "long"

    def __init__(self) -> None:
        self.allocated = 20 * 2**30
        self.empty_cache_calls = 0
        torch = self

        class _Cuda:
            @staticmethod
            def memory_allocated():
                return torch.allocated

            @staticmethod
            def synchronize():
                return None

            @staticmethod
            def empty_cache():
                torch.empty_cache_calls += 1

        self.cuda = _Cuda()
        self.accelerator = types.SimpleNamespace(empty_cache=_Cuda.empty_cache)

    @staticmethod
    def equal(a, b) -> bool:
        return a == b

    @staticmethod
    def tensor(values, dtype=None, device=None):
        return list(values)

    @staticmethod
    def zeros(count, dtype=None, device=None):
        return [0] * count


class Embedding:
    def __init__(self, weight) -> None:
        self.weight = weight


class LMHead(Embedding):
    pass


class Visual:
    pass


class EmbedModel:
    def __init__(self, modules) -> None:
        self._modules = modules

    def named_modules(self):
        return list(self._modules)


def _embed_model(*, tied=False, cuda=True, extra=()):
    table = EmbedParam(EmbedTensor(range(40), cuda=cuda))
    head = EmbedParam(table.data if tied else EmbedTensor(range(100, 140)))
    embed = Embedding(table)
    modules = [
        ("", None),
        ("language_model.model.embed_tokens", embed),
        ("language_model.lm_head", LMHead(head)),
        ("visual.patch_embed", Visual()),
        *extra,
    ]
    return EmbedModel(modules), embed


class _Mapper:
    """Stand-in for get_accelerator_view_from_cpu_tensor."""

    def __init__(self, corrupt: bool = False) -> None:
        self.calls = []
        self.corrupt = corrupt

    def __call__(self, cpu):
        assert not cpu.is_cuda, "the op must receive a host tensor"
        self.calls.append(cpu)
        rows = [-1] * len(cpu.rows) if self.corrupt else cpu.rows
        mapped = EmbedTensor(rows, cuda=True, dtype=cpu.dtype)
        mapped.mapped = True
        return mapped


def _embed_loader(model):
    module = types.ModuleType("fake_base_loader")

    class BaseModelLoader:
        def __init__(self) -> None:
            self.loads = []

        def load_model(self, vllm_config, model_config, prefix=""):
            self.loads.append((model_config, prefix))
            return model

    module.BaseModelLoader = BaseModelLoader
    return module


class EmbedHostTest(unittest.TestCase):
    def setUp(self) -> None:
        embed_host._state = embed_host._State()
        self.torch = FakeEmbedTorch()

    def _install(self, model, mapper=None):
        loader = _embed_loader(model)
        mapper = mapper or _Mapper()
        embed_host.install_embed_host(loader, self.torch, Embedding, LMHead, mapper)
        return loader, mapper

    def test_flag_is_strict(self) -> None:
        self.assertFalse(embed_host.embed_host_enabled({}))
        self.assertTrue(embed_host.embed_host_enabled({"FLEXINFER_EMBED_HOST": "1"}))
        with self.assertRaises(RuntimeError):
            embed_host.embed_host_enabled({"FLEXINFER_EMBED_HOST": "yes"})
        self.assertFalse(embed_host.install_embed_host_if_enabled({}))

    def test_selects_the_untied_input_table_only(self) -> None:
        model, embed = _embed_model()
        found = list(embed_host.embedding_tables(model, Embedding, LMHead))
        self.assertEqual(found, [("language_model.model.embed_tokens", embed)])

    def test_a_table_tied_to_the_lm_head_stays_on_the_device(self) -> None:
        model, _ = _embed_model(tied=True)
        with mock.patch("builtins.print") as printed:
            found = list(embed_host.embedding_tables(model, Embedding, LMHead))
        self.assertEqual(found, [])
        self.assertIn("tied to an lm_head", printed.call_args[0][0])

    def test_other_embeddings_and_host_tables_are_ignored(self) -> None:
        other = Embedding(EmbedParam(EmbedTensor(range(8))))
        model, _ = _embed_model(cuda=False, extra=[("visual.pos_embed", other)])
        self.assertEqual(
            list(embed_host.embedding_tables(model, Embedding, LMHead)), []
        )

    def test_target_load_swaps_in_the_mapped_view(self) -> None:
        model, embed = _embed_model()
        original = embed.weight.data
        loader, mapper = self._install(model)
        vllm_config = types.SimpleNamespace(model_config=object())
        with mock.patch("builtins.print") as printed:
            loaded = loader.BaseModelLoader().load_model(
                vllm_config=vllm_config, model_config=vllm_config.model_config
            )
        self.assertIs(loaded, model)
        self.assertEqual(len(mapper.calls), 1)
        self.assertTrue(getattr(embed.weight.data, "mapped", False))
        self.assertEqual(embed.weight.data.rows, original.rows)
        self.assertEqual(self.torch.empty_cache_calls, 1)
        record = embed_host._state.moved[0]
        self.assertEqual(record["name"], "language_model.model.embed_tokens")
        self.assertEqual(record["bytes"], 40 * 4 * 2)
        lines = [call[0][0] for call in printed.call_args_list]
        self.assertTrue(
            any("moved language_model.model.embed_tokens" in line for line in lines)
        )
        self.assertTrue(any("device allocated" in line for line in lines))

    def test_draft_loads_are_left_alone(self) -> None:
        model, embed = _embed_model()
        original = embed.weight.data
        loader, mapper = self._install(model)
        vllm_config = types.SimpleNamespace(model_config=object())
        loader.BaseModelLoader().load_model(vllm_config, object(), prefix="draft")
        self.assertEqual(mapper.calls, [])
        self.assertIs(embed.weight.data, original)
        self.assertEqual(embed_host._state.loads, 0)

    def test_a_target_without_an_eligible_table_fails_the_boot(self) -> None:
        model, _ = _embed_model(tied=True)
        loader, _ = self._install(model)
        vllm_config = types.SimpleNamespace(model_config=object())
        with mock.patch("builtins.print"), self.assertRaises(RuntimeError):
            loader.BaseModelLoader().load_model(vllm_config, vllm_config.model_config)

    def test_a_view_that_reads_back_wrong_is_refused(self) -> None:
        model, embed = _embed_model()
        original = embed.weight.data
        loader, _ = self._install(model, _Mapper(corrupt=True))
        vllm_config = types.SimpleNamespace(model_config=object())
        with self.assertRaises(RuntimeError):
            loader.BaseModelLoader().load_model(vllm_config, vllm_config.model_config)
        self.assertIs(embed.weight.data, original)

    def test_install_is_idempotent_and_checks_the_loader(self) -> None:
        model, _ = _embed_model()
        loader, mapper = self._install(model)
        wrapped = loader.BaseModelLoader.load_model
        embed_host.install_embed_host(loader, self.torch, Embedding, LMHead, mapper)
        self.assertIs(loader.BaseModelLoader.load_model, wrapped)
        with self.assertRaises(RuntimeError):
            embed_host.install_embed_host(
                types.ModuleType("empty"), self.torch, Embedding, LMHead, mapper
            )

    def test_spot_rows_span_the_table(self) -> None:
        rows = embed_host._spot_rows(FakeEmbedTorch(), 248320, "cuda:0")
        self.assertEqual(rows[0], 0)
        self.assertEqual(rows[-1], 248319)
        self.assertEqual(len(rows), 8)


# --- segmented_fp8 (FLEXINFER_SEGMENTED_FP8_GFX11) --------------------------


def _fake_segmented(arch: str = "gfx11"):
    """Fake platform, ops and backend modules with upstream's three gates."""
    platform = types.ModuleType("fake_platforms_rocm")
    platform.on_gfx11 = lambda: arch == "gfx11"
    platform.on_gfx1x = lambda: arch in ("gfx11", "gfx12")
    platform.on_gfx12x = lambda: arch == "gfx12"
    fp8 = ("fp8", "fp8_e4m3")

    ops = types.ModuleType("fake_ops_segmented_attention")
    ops.launched = []
    ops.eligible = True

    def run_segmented_attention(*args, **kwargs):
        ops.launched.append(kwargs.get("tag"))
        return "segmented"

    def segmented_attention(query=None, *, kv_cache_dtype, tag=None):
        # Upstream reads the platform at call time, then calls the runner
        # through its module global.
        is_fp8 = kv_cache_dtype in fp8
        if ops.eligible and (platform.on_gfx12x() if is_fp8 else platform.on_gfx1x()):
            return ops.run_segmented_attention(tag=tag)
        return "unified"

    ops.run_segmented_attention = run_segmented_attention
    ops.segmented_attention = segmented_attention

    backend_module = types.ModuleType("fake_rocm_segmented_attn")

    class RocmSegmentedAttentionBackend:
        @classmethod
        def supports_combination(
            cls, head_size, dtype, kv_cache_dtype, block_size, use_mla
        ):
            if kv_cache_dtype in fp8 and not platform.on_gfx12x():
                return "FP8 segmented attention requires gfx12"
            return None

    class RocmSegmentedAttentionImpl:
        def __init__(self, num_heads, head_size, kv_cache_dtype, sinks=None):
            supported = (
                platform.on_gfx12x() if kv_cache_dtype in fp8 else platform.on_gfx1x()
            )
            if not supported:
                raise ValueError("ROCM_SEGMENTED_ATTN requires gfx12 for FP8")
            self.kv_cache_dtype = kv_cache_dtype

        def forward(self, query):
            return backend_module.segmented_attention(
                query, kv_cache_dtype=self.kv_cache_dtype, tag="forward"
            )

    backend_module.RocmSegmentedAttentionBackend = RocmSegmentedAttentionBackend
    backend_module.RocmSegmentedAttentionImpl = RocmSegmentedAttentionImpl
    backend_module.segmented_attention = segmented_attention
    return platform, ops, backend_module


class SegmentedFp8Test(unittest.TestCase):
    def setUp(self) -> None:
        segmented_fp8._state = segmented_fp8._State()

    def _installed(self, arch="gfx11"):
        platform, ops, backend = _fake_segmented(arch)
        active = segmented_fp8.install_segmented_fp8(backend, ops, platform)
        return active, platform, ops, backend

    def test_flag_is_strict(self) -> None:
        env = segmented_fp8.SEGMENTED_FP8_ENV
        self.assertFalse(segmented_fp8.segmented_fp8_enabled({}))
        self.assertTrue(segmented_fp8.segmented_fp8_enabled({env: "1"}))
        with self.assertRaises(RuntimeError):
            segmented_fp8.segmented_fp8_enabled({env: "true"})
        self.assertFalse(segmented_fp8.install_segmented_fp8_if_enabled({}))

    def test_upstream_gates_fp8_to_gfx12(self) -> None:
        platform, ops, backend = _fake_segmented("gfx11")
        b, impl = (
            backend.RocmSegmentedAttentionBackend,
            backend.RocmSegmentedAttentionImpl,
        )
        self.assertIsNotNone(b.supports_combination(256, "half", "fp8_e4m3", 16, False))
        with self.assertRaises(ValueError):
            impl(24, 256, "fp8_e4m3")
        self.assertEqual(
            backend.segmented_attention(kv_cache_dtype="fp8_e4m3"), "unified"
        )

    def test_gfx11_fp8_takes_the_segmented_kernel(self) -> None:
        active, platform, ops, backend = self._installed()
        self.assertTrue(active)
        b = backend.RocmSegmentedAttentionBackend
        self.assertIsNone(b.supports_combination(256, "half", "fp8_e4m3", 16, False))
        self.assertIsNone(
            b.supports_combination(
                head_size=256,
                dtype="half",
                kv_cache_dtype="fp8",
                block_size=16,
                use_mla=False,
            )
        )
        layer = backend.RocmSegmentedAttentionImpl(24, 256, "fp8_e4m3")
        with mock.patch("builtins.print") as printed:
            self.assertEqual(layer.forward("q"), "segmented")
        self.assertEqual(ops.launched, ["forward"])
        self.assertEqual(
            segmented_fp8.fp8_dispatch_counts(), {"segmented": 1, "fallback": 0}
        )
        self.assertIn("segmented=1 fallback=0", printed.call_args[0][0])
        # The scope closes: everything else still sees a gfx11 host.
        self.assertFalse(platform.on_gfx12x())
        self.assertIs(ops.run_segmented_attention.__name__, "run_segmented_attention")

    def test_fp16_paths_are_untouched(self) -> None:
        _, platform, ops, backend = self._installed()
        layer = backend.RocmSegmentedAttentionImpl(24, 256, "auto")
        self.assertEqual(layer.forward("q"), "segmented")
        self.assertEqual(
            segmented_fp8.fp8_dispatch_counts(), {"segmented": 0, "fallback": 0}
        )
        self.assertIsNone(
            backend.RocmSegmentedAttentionBackend.supports_combination(
                256, "half", "auto", 16, False
            )
        )

    def test_an_ineligible_fp8_shape_is_counted_as_fallback(self) -> None:
        _, platform, ops, backend = self._installed()
        ops.eligible = False
        layer = backend.RocmSegmentedAttentionImpl(24, 256, "fp8")
        with mock.patch("builtins.print"):
            self.assertEqual(layer.forward("q"), "unified")
        self.assertEqual(
            segmented_fp8.fp8_dispatch_counts(), {"segmented": 0, "fallback": 1}
        )

    def test_the_gate_closes_when_the_call_raises(self) -> None:
        _, platform, ops, backend = self._installed()

        def boom(*args, **kwargs):
            raise RuntimeError("kernel failed")

        ops.run_segmented_attention = boom
        layer = backend.RocmSegmentedAttentionImpl(24, 256, "fp8_e4m3")
        with self.assertRaises(RuntimeError):
            layer.forward("q")
        self.assertFalse(platform.on_gfx12x())
        self.assertIs(ops.run_segmented_attention, boom)

    def test_counts_print_at_powers_of_ten(self) -> None:
        self.assertEqual(
            [n for n in range(1, 1001) if segmented_fp8._is_power_of_ten(n)],
            [1, 10, 100, 1000],
        )

    def test_gfx12_and_non_rdna_hosts_are_not_patched(self) -> None:
        for arch in ("gfx12", "cdna"):
            active, platform, ops, backend = self._installed(arch)
            self.assertFalse(active)
            self.assertFalse(hasattr(backend, segmented_fp8.PATCH_MARKER))

    def test_install_is_idempotent(self) -> None:
        _, platform, ops, backend = self._installed()
        wrapped = backend.segmented_attention
        self.assertTrue(segmented_fp8.install_segmented_fp8(backend, ops, platform))
        self.assertIs(backend.segmented_attention, wrapped)

    def test_a_reshaped_vllm_fails_the_boot(self) -> None:
        platform, ops, backend = _fake_segmented()
        del ops.run_segmented_attention
        with self.assertRaises(RuntimeError):
            segmented_fp8.install_segmented_fp8(backend, ops, platform)


class _Device(str):
    """A device name that also answers ``.index`` like torch.device."""

    @property
    def index(self):
        return int(self.rsplit(":", 1)[1]) if ":" in self else None


class _Kernel:
    """A Triton JITFunction's compiled-kernel cache, per device index."""

    def __init__(self, name) -> None:
        self.name = name
        self.device_caches = {0: ({},)}


class _LutTorch:
    def __init__(self) -> None:
        self.capturing = False
        self.synchronized = []
        self.cuda = types.SimpleNamespace(
            is_current_stream_capturing=lambda: self.capturing
        )
        self.accelerator = types.SimpleNamespace(
            current_device_index=lambda: 0,
            synchronize=self.synchronized.append,
        )

    @staticmethod
    def device(device):
        return _Device(device)

    @staticmethod
    def empty(size, device=None):
        # torch normalizes "cuda" to the current device on the tensor.
        return types.SimpleNamespace(device=_Device("cuda:0"))


def _cache(itemsize):
    return types.SimpleNamespace(element_size=lambda: itemsize)


def _fake_lut_modules(directory, arch="gfx11", source=None):
    """Fake platform, ops and warmup modules for the table-kernel install.

    ``ops`` sits on a real file, as the install reads vLLM's source from
    ``ops.__file__``. Its functions reach the launcher through the module
    attribute, the way upstream's reach it through their module globals.
    """
    platform = types.ModuleType("fake_platforms_rocm")
    platform.on_gfx11 = lambda: arch == "gfx11"

    ops = types.ModuleType("fake_ops_segmented_attention")
    path = Path(directory) / "segmented_attention.py"
    path.write_text(LUT_FIXTURE if source is None else source, encoding="utf-8")
    ops.__file__ = str(path)
    ops.launched = []
    ops._segmented_attention_stage = _Kernel("stock stage")
    ops._segmented_attention_reduce = _Kernel("stock reduce")

    def _launch_segmented_attention(q, out, kc, vc, *, compile_only):
        ops.launched.append(("stock", compile_only))

    def run_segmented_attention(q, out, kc, vc):
        ops._launch_segmented_attention(q, out, kc, vc, compile_only=False)

    def compile_segmented_attention(q, out, kc, vc):
        ops._launch_segmented_attention(q, out, kc, vc, compile_only=True)

    ops._launch_segmented_attention = _launch_segmented_attention
    ops.run_segmented_attention = run_segmented_attention
    ops.compile_segmented_attention = compile_segmented_attention

    warmup = types.ModuleType("fake_segmented_warmup")
    warmup.torch = _LutTorch()
    warmup.events = []

    def _identity(device, dtype, kv_dtype, heads):
        return {"schema": 5, "kv_dtype": str(kv_dtype), "heads": heads}

    @contextlib.contextmanager
    def _temporary_tuning_kernels(device):
        cache = ops._segmented_attention_stage.device_caches[0][0]
        existing = set(cache)
        warmup.events.append("upstream enter")
        try:
            yield
        finally:
            for key in cache.keys() - existing:
                del cache[key]
            warmup.events.append("upstream exit")

    def rocm_segmented_attn_autotune_warmup(worker):
        warmup.events.append("autotune")

    warmup._identity = _identity
    warmup._temporary_tuning_kernels = _temporary_tuning_kernels
    warmup.rocm_segmented_attn_autotune_warmup = rocm_segmented_attn_autotune_warmup
    return platform, ops, warmup


def _fake_variant(ops):
    """What importing the rewritten file yields, minus Triton."""

    def load(rewritten):
        variant = types.ModuleType("fake_variant")
        variant.__file__ = "/tmp/fake/flexinfer_segmented_attention_fp8_lut.py"
        variant.rewritten = rewritten
        variant.tables = []
        variant._fx_lut_cache = {}
        variant._segmented_attention_stage = _Kernel("table stage")
        variant._segmented_attention_reduce = _Kernel("table reduce")

        def _fx_lut(device):
            if device not in variant._fx_lut_cache:
                variant.tables.append(device)
                variant._fx_lut_cache[device] = f"table@{device}"
            return variant._fx_lut_cache[device]

        def _launch_segmented_attention(q, out, kc, vc, *, compile_only):
            ops.launched.append(("table", compile_only))

        variant._fx_lut = _fx_lut
        variant._launch_segmented_attention = _launch_segmented_attention
        load.variant = variant
        return variant

    return load


class SegmentedFp8LutTest(unittest.TestCase):
    def setUp(self) -> None:
        segmented_fp8_lut._state = segmented_fp8_lut._State()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        known = mock.patch.dict(
            segmented_fp8_lut.KNOWN_SOURCES,
            {segmented_fp8_lut.source_sha256(LUT_FIXTURE): "test fixture"},
        )
        known.start()
        self.addCleanup(known.stop)

    def _installed(self, arch="gfx11"):
        platform, ops, warmup = _fake_lut_modules(self.tmp.name, arch)
        load = _fake_variant(ops)
        with contextlib.redirect_stdout(None):
            active = segmented_fp8_lut.install_segmented_fp8_lut(
                ops, warmup, platform, load_variant=load
            )
        return active, ops, warmup, getattr(load, "variant", None)

    def test_flag_is_strict(self) -> None:
        env = segmented_fp8_lut.SEGMENTED_FP8_LUT_ENV
        self.assertFalse(segmented_fp8_lut.segmented_fp8_lut_enabled({}))
        self.assertTrue(segmented_fp8_lut.segmented_fp8_lut_enabled({env: "1"}))
        with self.assertRaises(RuntimeError):
            segmented_fp8_lut.segmented_fp8_lut_enabled({env: "lut"})
        self.assertFalse(segmented_fp8_lut.install_segmented_fp8_lut_if_enabled({}))

    def test_the_table_is_stock_vllm_s_conversion_for_every_code(self) -> None:
        table = segmented_fp8_lut.lut_table()
        self.assertEqual(len(table), 256)
        self.assertEqual(table[0x00], 0x0000)
        self.assertEqual(table[0x80], 0x8000)
        self.assertEqual(table[0x38], 0x3C00)  # 1.0
        self.assertEqual(table[0x7E], 0x5F00)  # 448.0, the largest value
        self.assertEqual((table[0x7F], table[0xFF]), (0x7E00, 0xFE00))
        # The constants read out of Triton's own lowering (2026-11-24) are
        # held by the variants script's stock model.
        self.assertEqual(table, [FX_VARIANTS.stock_bits(c) for c in range(256)])

    def test_the_rewrite_is_the_text_the_kill_test_ran(self) -> None:
        self.assertEqual(
            segmented_fp8_lut.rewrite_source(LUT_FIXTURE),
            FX_VARIANTS.rewrite_source(LUT_FIXTURE, "lut"),
        )
        # Every vLLM source the plugin accepts is one the bench was run on.
        self.assertLessEqual(set(SHIPPED_KNOWN_SOURCES), set(FX_VARIANTS.KNOWN_SOURCES))
        for digest in SHIPPED_KNOWN_SOURCES:
            self.assertEqual(len(digest), 64)

    def test_a_changed_source_is_not_rewritten(self) -> None:
        for missing in (
            "k.to(q.dtype), scores",
            "v_low.to(prob.dtype)",
            "v.to(Q.dtype.element_ty), acc",
            "def _segmented_attention_stage(",
            "        q.stride(0),\n",
        ):
            with self.assertRaises(segmented_fp8_lut.RewriteError, msg=missing):
                segmented_fp8_lut.rewrite_source(LUT_FIXTURE.replace(missing, "X"))

    def test_an_unknown_vllm_source_fails_the_boot(self) -> None:
        platform, ops, warmup = _fake_lut_modules(
            self.tmp.name, source=LUT_FIXTURE + "\n# one upstream edit\n"
        )
        launcher = ops._launch_segmented_attention
        with self.assertRaisesRegex(RuntimeError, "sha256 [0-9a-f]{64}"):
            segmented_fp8_lut.install_segmented_fp8_lut(
                ops, warmup, platform, load_variant=_fake_variant(ops)
            )
        self.assertIs(ops._launch_segmented_attention, launcher)
        self.assertFalse(hasattr(ops, segmented_fp8_lut.PATCH_MARKER))

    def test_fp8_caches_launch_the_table_kernel_and_fp16_the_stock_one(self) -> None:
        active, ops, warmup, variant = self._installed()
        self.assertTrue(active)
        q = types.SimpleNamespace(device=_Device("cuda:0"))
        with contextlib.redirect_stdout(None):
            ops.run_segmented_attention(q, "out", _cache(2), _cache(2))
            ops.run_segmented_attention(q, "out", _cache(1), _cache(1))
            ops.compile_segmented_attention(q, "out", _cache(1), _cache(1))
            ops.compile_segmented_attention(q, "out", _cache(2), _cache(2))
        self.assertEqual(
            ops.launched,
            [("stock", False), ("table", False), ("table", True), ("stock", True)],
        )
        self.assertEqual(
            segmented_fp8_lut.fp8_lut_launch_counts(),
            {"launches": 1, "compiles": 1},
        )
        self.assertEqual(
            variant.rewritten, FX_VARIANTS.rewrite_source(LUT_FIXTURE, "lut")
        )

    def test_the_reduce_kernel_stays_upstream_s(self) -> None:
        _, ops, _, variant = self._installed()
        self.assertIs(
            variant._segmented_attention_reduce, ops._segmented_attention_reduce
        )
        self.assertIsNot(
            variant._segmented_attention_stage, ops._segmented_attention_stage
        )

    def test_fp8_gets_a_tuning_table_of_its_own(self) -> None:
        _, ops, warmup, _ = self._installed()
        fp8 = types.SimpleNamespace(itemsize=1)
        fp16 = types.SimpleNamespace(itemsize=2)
        tagged = warmup._identity("cuda:0", "fp16", fp8, heads=24)
        self.assertEqual(
            tagged[segmented_fp8_lut.IDENTITY_KEY],
            "lut:" + getattr(ops, segmented_fp8_lut.PATCH_MARKER),
        )
        self.assertEqual(len(getattr(ops, segmented_fp8_lut.PATCH_MARKER)), 64)
        self.assertEqual(tagged["heads"], 24)
        self.assertNotIn(
            segmented_fp8_lut.IDENTITY_KEY,
            warmup._identity("cuda:0", "fp16", kv_dtype=fp16, heads=24),
        )

    def test_the_tuner_unloads_table_kernels_it_compiled_while_tuning(self) -> None:
        _, ops, warmup, variant = self._installed()
        table_cache = variant._segmented_attention_stage.device_caches[0][0]
        stock_cache = ops._segmented_attention_stage.device_caches[0][0]
        table_cache["resident"] = "captured by a graph"
        with self.assertRaises(ValueError):
            with warmup._temporary_tuning_kernels("cuda"):
                table_cache["candidate"] = "tuning only"
                stock_cache["candidate"] = "tuning only"
                raise ValueError("a candidate failed")
        self.assertEqual(table_cache, {"resident": "captured by a graph"})
        self.assertEqual(stock_cache, {})
        self.assertEqual(warmup.events, ["upstream enter", "upstream exit"])
        self.assertEqual(warmup.torch.synchronized, ["cuda"])

    def test_the_table_exists_before_anything_can_capture(self) -> None:
        _, ops, warmup, variant = self._installed()
        self.assertEqual(variant.tables, [])
        warmup.rocm_segmented_attn_autotune_warmup(types.SimpleNamespace(device="cuda"))
        self.assertEqual(variant.tables, ["cuda:0"])
        self.assertEqual(warmup.events, ["autotune"])
        warmup.torch.capturing = True
        q = types.SimpleNamespace(device=_Device("cuda:0"))
        with contextlib.redirect_stdout(None):
            ops.run_segmented_attention(q, "out", _cache(1), _cache(1))
        self.assertEqual(ops.launched, [("table", False)])
        self.assertEqual(variant.tables, ["cuda:0"])

    def test_a_table_first_needed_inside_a_capture_is_refused(self) -> None:
        _, ops, warmup, variant = self._installed()
        q = types.SimpleNamespace(device=_Device("cuda:0"))
        warmup.torch.capturing = True
        with self.assertRaisesRegex(RuntimeError, "inside a graph capture"):
            ops.run_segmented_attention(q, "out", _cache(1), _cache(1))
        self.assertEqual(ops.launched, [])
        # An fp16 cache needs no table and is not held up.
        ops.run_segmented_attention(q, "out", _cache(2), _cache(2))
        warmup.torch.capturing = False
        with contextlib.redirect_stdout(None):
            ops.run_segmented_attention(q, "out", _cache(1), _cache(1))
        self.assertEqual(ops.launched, [("stock", False), ("table", False)])

    def test_other_hosts_are_not_patched(self) -> None:
        for arch in ("gfx12", "cdna"):
            active, ops, warmup, variant = self._installed(arch)
            self.assertFalse(active)
            self.assertIsNone(variant)
            self.assertFalse(hasattr(ops, segmented_fp8_lut.PATCH_MARKER))

    def test_install_is_idempotent(self) -> None:
        platform, ops, warmup = _fake_lut_modules(self.tmp.name)
        load = _fake_variant(ops)
        with contextlib.redirect_stdout(None):
            segmented_fp8_lut.install_segmented_fp8_lut(
                ops, warmup, platform, load_variant=load
            )
            launcher, identity = ops._launch_segmented_attention, warmup._identity
            self.assertTrue(
                segmented_fp8_lut.install_segmented_fp8_lut(
                    ops, warmup, platform, load_variant=load
                )
            )
        self.assertIs(ops._launch_segmented_attention, launcher)
        self.assertIs(warmup._identity, identity)

    def test_a_reshaped_vllm_fails_the_boot(self) -> None:
        for module_index, name in (
            (1, "_launch_segmented_attention"),
            (2, "_identity"),
        ):
            modules = _fake_lut_modules(self.tmp.name)
            delattr(modules[module_index], name)
            platform, ops, warmup = modules
            with self.assertRaisesRegex(RuntimeError, name):
                segmented_fp8_lut.install_segmented_fp8_lut(
                    ops, warmup, platform, load_variant=_fake_variant(ops)
                )
        platform, ops, warmup = _fake_lut_modules(self.tmp.name)
        warmup._identity = lambda device, dtype, cache_dtype, heads: {}
        with self.assertRaisesRegex(RuntimeError, "kv_dtype"):
            segmented_fp8_lut.install_segmented_fp8_lut(
                ops, warmup, platform, load_variant=_fake_variant(ops)
            )
        self.assertFalse(hasattr(ops, segmented_fp8_lut.PATCH_MARKER))

    def test_the_rewritten_file_imports_with_the_table_wired_in(self) -> None:
        """The real loader, with Triton and torch stubbed to bare decorators."""

        class Tensor(list):
            def view(self, dtype):
                return ("view", dtype, list(self))

        torch = types.ModuleType("torch")
        torch.int16, torch.float16 = "int16", "float16"
        torch.tensor = lambda values, dtype, device: Tensor(values)
        triton_utils = types.ModuleType("vllm.triton_utils")
        triton_utils.triton = types.SimpleNamespace(jit=lambda fn: fn)
        triton_utils.tl = types.SimpleNamespace(constexpr=int)
        stubs = {
            "torch": torch,
            "vllm": types.ModuleType("vllm"),
            "vllm.triton_utils": triton_utils,
        }
        with mock.patch.dict(sys.modules, stubs):
            variant = segmented_fp8_lut.load_variant_module(
                segmented_fp8_lut.rewrite_source(LUT_FIXTURE)
            )
            self.addCleanup(os.remove, variant.__file__)
            self.assertIs(sys.modules[segmented_fp8_lut.VARIANT_MODULE], variant)
        self.assertNotIn(segmented_fp8_lut.VARIANT_MODULE, sys.modules)
        parameters = list(
            inspect.signature(variant._segmented_attention_stage).parameters
        )
        self.assertEqual(parameters[3:6], ["OUT", "FXLUT", "Q0"])
        self.assertNotIn(
            "FXLUT", inspect.signature(variant._segmented_attention_reduce).parameters
        )
        q = types.SimpleNamespace(device="cuda:0", stride=lambda dim: 7)
        stage_args = variant._launch_segmented_attention(q, "out", "kc", "vc")
        table = variant._fx_lut("cuda:0")
        self.assertEqual(stage_args, (q, "kc", "vc", "out", table, 7))
        self.assertIs(variant._fx_lut("cuda:0"), table)
        kind, dtype, values = table
        self.assertEqual((kind, dtype), ("view", "float16"))
        self.assertEqual(
            [bits & 0xFFFF for bits in values], segmented_fp8_lut.lut_table()
        )
        with open(variant.__file__, encoding="utf-8") as handle:
            self.assertEqual(
                handle.read(), segmented_fp8_lut.rewrite_source(LUT_FIXTURE)
            )

    def test_a_file_that_fails_to_import_leaves_no_module_behind(self) -> None:
        with self.assertRaises(SyntaxError):
            segmented_fp8_lut.load_variant_module("def broken(:\n")
        self.assertNotIn(segmented_fp8_lut.VARIANT_MODULE, sys.modules)


# A stand-in for vLLM 0.33.0's scheduler.py: the three sites the rewrite
# touches, verbatim and at their indentation, inside a schedule() small enough
# to run. Requests are dicts with an id and the tokens they have left.
FAKE_SCHEDULER = '''\
"""Stand-in scheduler."""

SchedulerInterface = object


class Scheduler(SchedulerInterface):
    def __init__(self, threshold, budget, running=(), waiting=()):
        self.scheduler_config = type(
            "Config", (), {"long_prefill_token_threshold": threshold}
        )()
        self.max_num_scheduled_tokens = budget
        self.running = list(running)
        self.waiting = list(waiting)

    def get_request_counts(self):
        return len(self.running), len(self.waiting)

    def schedule(self, throttle_prefills: bool = False):
        token_budget = self.max_num_scheduled_tokens
        scheduled = {}
        num_running, num_waiting = self.get_request_counts()
        num_eligible_reqs = num_running + num_waiting
        long_prefill_token_threshold = (
            self.scheduler_config.long_prefill_token_threshold
            if num_eligible_reqs > 1
            else 0
        )
        req_index = 0
        while req_index < len(self.running) and token_budget > 0:
            request = self.running[req_index]
            num_new_tokens = request["left"]
            if 0 < long_prefill_token_threshold < num_new_tokens:
                num_new_tokens = long_prefill_token_threshold
            num_new_tokens = min(num_new_tokens, token_budget)
            scheduled[request["id"]] = num_new_tokens
            token_budget -= num_new_tokens
            req_index += 1
        if not throttle_prefills:
            while self.waiting and token_budget > 0:
                request = self.waiting[0]
                if request["left"] > 0:
                    num_new_tokens = request["left"]
                    if 0 < long_prefill_token_threshold < num_new_tokens:
                        num_new_tokens = long_prefill_token_threshold
                    num_new_tokens = min(num_new_tokens, token_budget)
                    scheduled[request["id"]] = num_new_tokens
                    token_budget -= num_new_tokens
                self.running.append(self.waiting.pop(0))
        return scheduled
'''


def _req(name, left):
    return {"id": name, "left": left}


def _schedule_with(source, threshold, running=(), waiting=(), budget=4096):
    namespace = {}
    exec(compile(source, "fake_scheduler", "exec"), namespace)
    return namespace["Scheduler"](threshold, budget, running, waiting).schedule()


def _fake_scheduler_modules(directory, source=FAKE_SCHEDULER, override=False):
    """vllm.v1.core.sched.scheduler and async_scheduler, with a file on disk."""
    path = os.path.join(directory, "scheduler.py")
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(source)
    scheduler = types.ModuleType(prefill_sched.SCHEDULER_MODULE)
    scheduler.__file__ = path
    exec(compile(source, path, "exec"), scheduler.__dict__)
    async_scheduler = types.ModuleType(prefill_sched.ASYNC_SCHEDULER_MODULE)
    body = {"schedule": lambda self, throttle_prefills=False: {}} if override else {}
    async_scheduler.AsyncScheduler = type(
        "AsyncScheduler", (scheduler.Scheduler,), body
    )
    return scheduler, async_scheduler


class PrefillSchedTest(unittest.TestCase):
    def setUp(self) -> None:
        self.directory = tempfile.mkdtemp(prefix="fx-prefill-sched-test-")
        known = mock.patch.dict(
            prefill_sched.KNOWN_SOURCES,
            {prefill_sched.source_sha256(FAKE_SCHEDULER): "test stand-in"},
        )
        known.start()
        self.addCleanup(known.stop)
        self.addCleanup(sys.modules.pop, prefill_sched.VARIANT_MODULE, None)

    # --- the rewrite ---------------------------------------------------------

    def test_zero_values_make_the_stock_decisions(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 0, 0)
        self.assertNotEqual(rewritten, FAKE_SCHEDULER)
        cases = (
            dict(threshold=416, running=[_req("long", 56000)]),
            dict(
                threshold=416, running=[_req("long", 56000)], waiting=[_req("s", 2080)]
            ),
            dict(threshold=416, running=[_req("long", 56000), _req("s", 300)]),
            dict(threshold=0, running=[_req("long", 56000)], waiting=[_req("s", 2080)]),
            dict(threshold=416, waiting=[_req("s", 2080)]),
        )
        for case in cases:
            with self.subTest(case=case):
                self.assertEqual(
                    _schedule_with(
                        rewritten,
                        **{
                            k: list(v) if isinstance(v, list) else v
                            for k, v in case.items()
                        },
                    ),
                    _schedule_with(
                        FAKE_SCHEDULER,
                        **{
                            k: list(v) if isinstance(v, list) else v
                            for k, v in case.items()
                        },
                    ),
                )

    def test_a_lone_request_is_capped_at_the_solo_cap(self) -> None:
        lone = dict(threshold=416, running=[_req("long", 56000)])
        self.assertEqual(_schedule_with(FAKE_SCHEDULER, **lone), {"long": 4096})
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 0)
        lone = dict(threshold=416, running=[_req("long", 56000)])
        self.assertEqual(_schedule_with(rewritten, **lone), {"long": 832})
        # Admitted from the waiting queue alone: the same cap.
        lone = dict(threshold=416, waiting=[_req("long", 56000)])
        self.assertEqual(_schedule_with(rewritten, **lone), {"long": 832})
        # With company the configured threshold applies, not the solo cap.
        both = dict(
            threshold=416, running=[_req("long", 56000)], waiting=[_req("s", 2080)]
        )
        self.assertEqual(_schedule_with(rewritten, **both), {"long": 416, "s": 416})

    def test_the_solo_cap_does_not_need_a_configured_threshold(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 0)
        lone = dict(threshold=0, running=[_req("long", 56000)])
        self.assertEqual(_schedule_with(rewritten, **lone), {"long": 832})

    def test_a_request_with_few_tokens_left_is_not_capped(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 0, 2080)
        # Waiting short beside a running long prompt.
        both = dict(
            threshold=416, running=[_req("long", 56000)], waiting=[_req("s", 2080)]
        )
        self.assertEqual(_schedule_with(rewritten, **both), {"long": 416, "s": 2080})
        # One token over the exemption is capped like any other.
        over = dict(
            threshold=416, running=[_req("long", 56000)], waiting=[_req("s", 2081)]
        )
        self.assertEqual(_schedule_with(rewritten, **over), {"long": 416, "s": 416})
        # A running request (a prompt on its last stretch) is exempt too.
        running = dict(threshold=416, running=[_req("long", 56000), _req("s", 1664)])
        self.assertEqual(_schedule_with(rewritten, **running), {"long": 416, "s": 1664})

    def test_the_exemption_also_lifts_the_solo_cap(self) -> None:
        capped = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 0)
        lone = dict(threshold=416, waiting=[_req("s", 2080)])
        self.assertEqual(_schedule_with(capped, **lone), {"s": 832})
        both = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 2080)
        lone = dict(threshold=416, waiting=[_req("s", 2080)])
        self.assertEqual(_schedule_with(both, **lone), {"s": 2080})

    def test_an_exempt_chunk_still_fits_the_step_budget(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 0, 4096)
        both = dict(
            threshold=416,
            budget=2496,
            running=[_req("long", 56000)],
            waiting=[_req("s", 4000)],
        )
        self.assertEqual(_schedule_with(rewritten, **both), {"long": 416, "s": 2080})

    def test_a_missing_site_fails_the_rewrite_by_name(self) -> None:
        for what, old in (
            ("solo threshold", "            else 0\n"),
            (
                "running-request cap",
                "            if 0 < long_prefill_token_threshold < num_new_tokens:\n                num",
            ),
            (
                "waiting-request cap",
                "                    if 0 < long_prefill_token_threshold < num_new_tokens:\n",
            ),
            ("Scheduler class", "class Scheduler(SchedulerInterface):"),
        ):
            with self.subTest(what=what):
                self.assertIn(old, FAKE_SCHEDULER)
                broken = FAKE_SCHEDULER.replace(
                    old,
                    old.replace("0", "1").replace(
                        "class Scheduler(", "class Scheduler2("
                    ),
                    1,
                )
                with self.assertRaises(prefill_sched.RewriteError) as ctx:
                    prefill_sched.rewrite_source(broken, 832, 2080)
                self.assertIn(what, str(ctx.exception))

    def test_a_schedule_that_cannot_move_is_refused(self) -> None:
        helper = FAKE_SCHEDULER + "\n\ndef helper():\n    return 1\n"
        with self.assertRaises(prefill_sched.RewriteError) as ctx:
            prefill_sched.rewrite_source(helper, 832, 2080)
        self.assertIn("only the Scheduler class", str(ctx.exception))
        for name, line in (
            ("super", "        token_budget = super().budget()\n"),
            ("Scheduler", "        token_budget = Scheduler.BUDGET\n"),
        ):
            with self.subTest(name=name):
                source = FAKE_SCHEDULER.replace(
                    "        token_budget = self.max_num_scheduled_tokens\n", line
                )
                with self.assertRaises(prefill_sched.RewriteError) as ctx:
                    prefill_sched.rewrite_source(source, 832, 2080)
                self.assertIn(repr(name), str(ctx.exception))

    def test_values_must_be_non_negative_ints(self) -> None:
        for solo, exempt in ((-1, 0), (0, -1), (True, 0), (0, 1.5), ("832", 0)):
            with self.subTest(solo=solo, exempt=exempt):
                with self.assertRaises(ValueError):
                    prefill_sched.rewrite_source(FAKE_SCHEDULER, solo, exempt)
        twice = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 2080)
        with self.assertRaises(prefill_sched.RewriteError):
            prefill_sched.rewrite_source(twice, 832, 2080)

    # --- the settings --------------------------------------------------------

    def test_settings_default_to_off_and_are_strict(self) -> None:
        self.assertEqual(prefill_sched.prefill_sched_settings({}), (0, 0))
        env = {
            prefill_sched.PREFILL_SOLO_CAP_ENV: "832",
            prefill_sched.PREFILL_CAP_EXEMPT_ENV: "2080",
        }
        self.assertEqual(prefill_sched.prefill_sched_settings(env), (832, 2080))
        for raw in ("", "on", "-1", "1.5", " 832", "8e2", "\u0663", str((1 << 20) + 1)):
            for name in (
                prefill_sched.PREFILL_SOLO_CAP_ENV,
                prefill_sched.PREFILL_CAP_EXEMPT_ENV,
            ):
                with self.subTest(name=name, raw=raw):
                    with self.assertRaises(RuntimeError) as ctx:
                        prefill_sched.prefill_sched_settings({name: raw})
                    self.assertIn(name, str(ctx.exception))

    # --- the install ---------------------------------------------------------

    def test_install_replaces_schedule_for_both_classes(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory)
        stock = vars(scheduler.Scheduler)["schedule"]
        with contextlib.redirect_stdout(open(os.devnull, "w")):
            self.assertTrue(
                prefill_sched.install_prefill_sched(
                    scheduler, async_scheduler, 832, 2080
                )
            )
        replaced = vars(scheduler.Scheduler)["schedule"]
        self.assertIsNot(replaced, stock)
        self.assertIs(replaced.__wrapped__, stock)
        self.assertIs(async_scheduler.AsyncScheduler.schedule, replaced)
        self.assertEqual(getattr(scheduler, prefill_sched.PATCH_MARKER), (832, 2080))
        # The engine's class, built by the stock module, takes the new decisions.
        engine = async_scheduler.AsyncScheduler(416, 4096, [_req("long", 56000)])
        self.assertEqual(engine.schedule(), {"long": 832})
        engine = async_scheduler.AsyncScheduler(
            416, 4096, [_req("long", 56000)], [_req("s", 2080)]
        )
        self.assertEqual(engine.schedule(), {"long": 416, "s": 2080})
        # Every other method is still the stock class's own.
        self.assertEqual(engine.get_request_counts(), (2, 0))
        self.assertIs(type(engine).__mro__[1], scheduler.Scheduler)

    def test_install_reports_what_it_installed(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory)
        import io

        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            prefill_sched.install_prefill_sched(scheduler, async_scheduler, 832, 0)
        line = out.getvalue()
        self.assertIn("solo cap=832 tokens", line)
        self.assertIn("cap-exempt<=off tokens", line)
        self.assertIn(prefill_sched.source_sha256(FAKE_SCHEDULER)[:12], line)

    def test_second_install_is_a_noop_or_an_error(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory)
        loads = []

        def load(rewritten):
            loads.append(rewritten)
            return prefill_sched.load_variant_module(rewritten)

        with contextlib.redirect_stdout(open(os.devnull, "w")):
            prefill_sched.install_prefill_sched(
                scheduler, async_scheduler, 832, 2080, load_variant=load
            )
            first = vars(scheduler.Scheduler)["schedule"]
            self.assertTrue(
                prefill_sched.install_prefill_sched(
                    scheduler, async_scheduler, 832, 2080, load_variant=load
                )
            )
        self.assertEqual(len(loads), 1)
        self.assertIs(vars(scheduler.Scheduler)["schedule"], first)
        with self.assertRaises(RuntimeError) as ctx:
            prefill_sched.install_prefill_sched(scheduler, async_scheduler, 416, 2080)
        self.assertIn("already installed", str(ctx.exception))

    def test_unknown_source_fails_and_leaves_the_class_alone(self) -> None:
        source = FAKE_SCHEDULER.replace("Stand-in scheduler.", "Another vLLM.")
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory, source)
        stock = vars(scheduler.Scheduler)["schedule"]
        with self.assertRaises(RuntimeError) as ctx:
            prefill_sched.install_prefill_sched(scheduler, async_scheduler, 832, 2080)
        self.assertIn(prefill_sched.source_sha256(source), str(ctx.exception))
        self.assertIn(prefill_sched.PREFILL_SOLO_CAP_ENV, str(ctx.exception))
        self.assertIs(vars(scheduler.Scheduler)["schedule"], stock)
        self.assertFalse(hasattr(scheduler, prefill_sched.PATCH_MARKER))

    def test_an_async_scheduler_with_its_own_schedule_is_refused(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(
            self.directory, override=True
        )
        stock = vars(scheduler.Scheduler)["schedule"]
        with self.assertRaises(RuntimeError) as ctx:
            prefill_sched.install_prefill_sched(scheduler, async_scheduler, 832, 2080)
        self.assertIn("AsyncScheduler overrides schedule", str(ctx.exception))
        self.assertIs(vars(scheduler.Scheduler)["schedule"], stock)

    def test_a_vllm_without_the_classes_is_refused(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory)
        del async_scheduler.AsyncScheduler
        with self.assertRaises(RuntimeError) as ctx:
            prefill_sched.install_prefill_sched(scheduler, async_scheduler, 832, 2080)
        self.assertIn("lacks AsyncScheduler", str(ctx.exception))

    def test_if_enabled_does_nothing_when_both_are_off(self) -> None:
        missing = {
            prefill_sched.SCHEDULER_MODULE: None,
            prefill_sched.ASYNC_SCHEDULER_MODULE: None,
        }
        with mock.patch.dict(sys.modules, missing):
            self.assertEqual(prefill_sched.install_prefill_sched_if_enabled({}), (0, 0))
            env = {prefill_sched.PREFILL_CAP_EXEMPT_ENV: "2080"}
            with self.assertRaises(RuntimeError) as ctx:
                prefill_sched.install_prefill_sched_if_enabled(env)
        self.assertIn(prefill_sched.PREFILL_CAP_EXEMPT_ENV, str(ctx.exception))
        self.assertIn(prefill_sched.SCHEDULER_MODULE, str(ctx.exception))

    def test_if_enabled_installs_from_sys_modules(self) -> None:
        scheduler, async_scheduler = _fake_scheduler_modules(self.directory)
        present = {
            prefill_sched.SCHEDULER_MODULE: scheduler,
            prefill_sched.ASYNC_SCHEDULER_MODULE: async_scheduler,
        }
        env = {
            prefill_sched.PREFILL_SOLO_CAP_ENV: "832",
            prefill_sched.PREFILL_CAP_EXEMPT_ENV: "2080",
        }
        with mock.patch.dict(sys.modules, present):
            with contextlib.redirect_stdout(open(os.devnull, "w")):
                self.assertEqual(
                    prefill_sched.install_prefill_sched_if_enabled(env), (832, 2080)
                )
        self.assertEqual(getattr(scheduler, prefill_sched.PATCH_MARKER), (832, 2080))

    def test_a_file_that_fails_to_import_leaves_no_module_behind(self) -> None:
        with self.assertRaises(SyntaxError):
            prefill_sched.load_variant_module("def broken(:\n")
        self.assertNotIn(prefill_sched.VARIANT_MODULE, sys.modules)

    def test_the_shipped_source_hashes_are_the_known_releases(self) -> None:
        """0.33.0: read from both live serving images on 2026-11-25.
        0.34.0: read from upstream tag v0.34.0 on 2026-12-02 (E5)."""
        self.assertEqual(
            sorted(SHIPPED_PREFILL_KNOWN_SOURCES),
            [
                "8f5bd5d0a4ee344d23466fdb842716042673f6c9a081d5c80bae565a9d514b41",
                "d76cc22257550972137df9c893505d0bd0f5d482374691e6eca4372772de501a",
            ],
        )

    # --- vLLM 0.34's solo site ----------------------------------------------

    def test_v034_rewrite_with_both_off_decides_like_stock(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER_V034, 0, 0)
        for chunked in (True, False):
            source = _chunked(FAKE_SCHEDULER_V034, chunked)
            patched = _chunked(rewritten, chunked)
            for case in (
                {"threshold": 416, "running": [_req("long", 56000)]},
                {
                    "threshold": 416,
                    "running": [_req("long", 56000)],
                    "waiting": [_req("s", 2000)],
                },
            ):
                with self.subTest(chunked=chunked, case=case):
                    self.assertEqual(
                        _schedule_with(patched, **case),
                        _schedule_with(source, **case),
                    )

    def test_v034_solo_cap_applies_only_with_chunked_prefill(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER_V034, 832, 0)
        solo = {"threshold": 416, "running": [_req("long", 56000)]}
        self.assertEqual(
            _schedule_with(_chunked(rewritten, True), **solo), {"long": 832}
        )
        # Without chunked prefill 0.34 never caps, and neither does the patch.
        self.assertEqual(
            _schedule_with(_chunked(rewritten, False), **solo), {"long": 4096}
        )

    def test_v034_exemption_works_as_on_v033(self) -> None:
        both = {
            "threshold": 416,
            "budget": 2496,
            "running": [_req("long", 56000)],
            "waiting": [_req("s", 2000)],
        }
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER_V034, 832, 2080)
        self.assertEqual(
            _schedule_with(_chunked(rewritten, True), **both),
            _schedule_with(prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 2080), **both),
        )

    def test_a_source_with_both_solo_forms_is_refused(self) -> None:
        both = FAKE_SCHEDULER.replace(
            "    def get_request_counts(self):\n",
            "    def other(self):\n"
            + prefill_sched._SOLO_SITE_V034
            + "\n    def get_request_counts(self):\n",
        )
        with self.assertRaises(prefill_sched.RewriteError) as ctx:
            prefill_sched.rewrite_source(both, 832, 2080)
        self.assertIn("solo threshold", str(ctx.exception))

    def test_v033_rewrite_text_is_unchanged_by_the_v034_support(self) -> None:
        rewritten = prefill_sched.rewrite_source(FAKE_SCHEDULER, 832, 2080)
        self.assertIn(
            f"            else {prefill_sched.SOLO_CAP_NAME}\n", rewritten
        )
        self.assertNotIn("enable_chunked_prefill", rewritten)


# vLLM 0.34.0's scheduler differs at the solo site only: the threshold is also
# off with chunked prefill off. CHUNKED stands in for the config value.
FAKE_SCHEDULER_V034 = FAKE_SCHEDULER.replace(
    '{"long_prefill_token_threshold": threshold}',
    '{"long_prefill_token_threshold": threshold, "enable_chunked_prefill": CHUNKED}',
).replace(
    "            if num_eligible_reqs > 1\n",
    "            if self.scheduler_config.enable_chunked_prefill and num_eligible_reqs > 1\n",
).replace("SchedulerInterface = object\n", "SchedulerInterface = object\nCHUNKED = True\n")
assert FAKE_SCHEDULER_V034.count("enable_chunked_prefill") == 2


def _chunked(source, chunked):
    return source.replace("CHUNKED = True\n", f"CHUNKED = {chunked}\n")


class UpstreamSourceTest(unittest.TestCase):
    """The two sha-keyed rewrites against real vLLM sources (opt-in).

    Set FLEXINFER_TEST_VLLM_SOURCES to one or more vLLM checkouts' ``vllm``
    package directories, separated by ``os.pathsep``. CI's bare image has no
    vLLM, so the test skips there; the image build runs the same rewrites
    through verify_vllm_gfx1100_native_w4a16.py.
    """

    def _roots(self):
        raw = os.environ.get("FLEXINFER_TEST_VLLM_SOURCES", "")
        roots = [Path(p) for p in raw.split(os.pathsep) if p]
        if not roots:
            self.skipTest("FLEXINFER_TEST_VLLM_SOURCES is not set")
        return roots

    def test_known_sources_rewrite_and_stay_portable(self) -> None:
        for root in self._roots():
            with self.subTest(root=str(root)):
                sched = (root / "v1/core/sched/scheduler.py").read_text()
                self.assertIn(
                    prefill_sched.source_sha256(sched), prefill_sched.KNOWN_SOURCES
                )
                for values in ((0, 0), (832, 2080)):
                    rewritten = prefill_sched.rewrite_source(sched, *values)
                    compile(rewritten, "scheduler_rewritten", "exec")
                ops = (root / "v1/attention/ops/segmented_attention.py").read_text()
                self.assertIn(
                    segmented_fp8_lut.source_sha256(ops), segmented_fp8_lut.KNOWN_SOURCES
                )
                compile(segmented_fp8_lut.rewrite_source(ops), "lut_rewritten", "exec")


SHIPPED_PREFILL_KNOWN_SOURCES = dict(prefill_sched.KNOWN_SOURCES)


# The lines of vLLM 0.33.0's segmented_attention.py the rewrite touches, and
# the variants module whose `lut` output passed the kill test on the XTX.
_VARIANTS_TEST = _load_script("test_fp8_convert_variants.py", "_fx_variants_test")
LUT_FIXTURE = _VARIANTS_TEST.FIXTURE
FX_VARIANTS = _VARIANTS_TEST.fx
SHIPPED_KNOWN_SOURCES = dict(segmented_fp8_lut.KNOWN_SOURCES)


if __name__ == "__main__":
    unittest.main(verbosity=2)
