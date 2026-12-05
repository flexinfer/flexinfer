#!/usr/bin/env python3
"""Tests for verify_vllm_upstream_image.py (bare Python, no torch or vLLM needed)."""

from __future__ import annotations

import importlib.util
import tempfile
import unittest
from pathlib import Path


def _load(name: str):
    spec = importlib.util.spec_from_file_location(
        name, Path(__file__).with_name(f"{name}.py")
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


upstream = _load("verify_vllm_upstream_image")
base = upstream.load_base_verifier()
# The ELF and offload-bundle builders of the shared verifier's tests.
fixtures = _load("test_verify_vllm_gfx1100_native_w4a16")

RDNA4_ONLY = [f"hipv4-amdgcn-amd-amdhsa--{isa}" for isa in ("gfx1200", "gfx1201")]
GFX1151_ONLY = ["host-x86_64-unknown-linux-gnu-", "hipv4-amdgcn-amd-amdhsa--gfx1151"]


def _check(root: Path, isa: str = "gfx1100"):
    return upstream.verify_device_code(
        base, root, isa, list_compressed=fixtures._fake_list
    )


class DeviceCodeTest(unittest.TestCase):
    def test_accepts_a_wheel_with_the_target_in_every_bundle(self) -> None:
        """0.34.0 layout: nothing to skip, no notes."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ("_C.abi3.so", "_moe_C.abi3.so", "_rocm_C.abi3.so"):
                fixtures._write_extension(
                    root / name, fixtures._plain_bundle(fixtures.ALL_TARGETS)
                )
            checked, notes = _check(root)

        self.assertEqual(checked, ["_C.abi3.so", "_moe_C.abi3.so", "_rocm_C.abi3.so"])
        self.assertEqual(notes, [])

    def test_skips_bundles_built_for_another_gpu_family_only(self) -> None:
        """0.35 nightly layout: RDNA4-only and gfx1151-only units beside the rest."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fixtures._write_extension(
                root / "_C.abi3.so",
                fixtures._plain_bundle(RDNA4_ONLY)
                + fixtures._plain_bundle(RDNA4_ONLY)
                + fixtures._plain_bundle(fixtures.ALL_TARGETS),
            )
            fixtures._write_extension(
                root / "_rocm_C.abi3.so",
                fixtures._compressed_bundle(fixtures.ALL_TARGETS)
                + fixtures._compressed_bundle(GFX1151_ONLY),
            )
            checked, notes = _check(root)

        self.assertEqual(checked, ["_C.abi3.so", "_rocm_C.abi3.so"])
        self.assertEqual(
            notes,
            [
                "_C.abi3.so: 2 of 3 bundles are built for gfx1200/gfx1201 only",
                "_rocm_C.abi3.so: 1 of 2 bundles are built for gfx1151 only",
            ],
        )

    def test_rejects_a_single_family_bundle_that_is_not_listed(self) -> None:
        """gfx942-only, or a mix across two listed sets, still fails the build."""
        mixed = [f"hipv4-amdgcn-amd-amdhsa--{isa}" for isa in ("gfx1151", "gfx1200")]
        cdna = ["hipv4-amdgcn-amd-amdhsa--gfx942"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fixtures._write_extension(
                root / "_rocm_C.abi3.so",
                fixtures._plain_bundle(fixtures.ALL_TARGETS)
                + fixtures._plain_bundle(mixed)
                + fixtures._plain_bundle(cdna),
            )
            with self.assertRaisesRegex(
                RuntimeError,
                r"lack gfx1100 device code: "
                r"\['_rocm_C.abi3.so \(bundles \[1, 2\] of 3\)'\]",
            ):
                _check(root)

    def test_rejects_an_extension_built_for_other_families_only(self) -> None:
        """Skipped bundles do not count: the extension needs gfx1100 code somewhere."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fixtures._write_extension(
                root / "_rocm_C.abi3.so",
                fixtures._plain_bundle(GFX1151_ONLY)
                + fixtures._plain_bundle(GFX1151_ONLY),
            )
            with self.assertRaisesRegex(
                RuntimeError,
                r"lack gfx1100 device code: \['_rocm_C.abi3.so \(all 2 bundles\)'\]",
            ):
                _check(root)

    def test_a_listed_family_as_the_target_is_satisfied_by_its_own_bundles(
        self,
    ) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fixtures._write_extension(
                root / "_rocm_C.abi3.so",
                fixtures._plain_bundle(GFX1151_ONLY)
                + fixtures._plain_bundle(RDNA4_ONLY),
            )
            checked, notes = _check(root, isa="gfx1151")

        self.assertEqual(checked, ["_rocm_C.abi3.so"])
        self.assertEqual(
            notes,
            ["_rocm_C.abi3.so: 1 of 2 bundles are built for gfx1200/gfx1201 only"],
        )

    def test_rejects_an_extension_without_bundles_and_a_tree_without_extensions(
        self,
    ) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(RuntimeError, "no compiled vLLM extensions"):
                _check(root)
            fixtures._write_extension(root / "_C.abi3.so", b"")
            with self.assertRaisesRegex(
                RuntimeError, r"_C.abi3.so \(no offload bundles\)"
            ):
                _check(root)


class ArchitecturesTest(unittest.TestCase):
    def test_accepts_listed_names(self) -> None:
        upstream.verify_architectures_registered(
            ["Qwen4MoeForConditionalGeneration"],
            ["Qwen3_5ForCausalLM", "Qwen4MoeForConditionalGeneration"],
        )

    def test_rejects_a_base_that_predates_one(self) -> None:
        """Nightly 9bf39207 lists Qwen4Exp* but not the released Qwen4 MoE name."""
        with self.assertRaisesRegex(
            RuntimeError,
            r"does not list \['Qwen4MoeForConditionalGeneration'\]; "
            r"the base image predates",
        ):
            upstream.verify_architectures_registered(
                [
                    "Qwen4MoeForConditionalGeneration",
                    "Qwen4ExpForConditionalGeneration",
                ],
                ["Qwen4ExpForCausalLM", "Qwen4ExpForConditionalGeneration"],
            )

    def test_parse_args_reads_repeated_architectures(self) -> None:
        self.assertEqual(upstream.parse_args([]).require_architecture, [])
        args = upstream.parse_args(
            [
                "--require-architecture",
                "Qwen4MoeForConditionalGeneration",
                "--require-architecture",
                "Qwen4ExpMTP",
            ]
        )
        self.assertEqual(
            args.require_architecture,
            ["Qwen4MoeForConditionalGeneration", "Qwen4ExpMTP"],
        )


if __name__ == "__main__":
    unittest.main()
