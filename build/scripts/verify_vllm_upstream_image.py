#!/usr/bin/env python3
"""Fail an image build on an upstream vLLM ROCm base that cannot serve this GPU.

For images that carry vLLM exactly as upstream built it, with none of
FlexInfer's vLLM plugins (the Qwen4 nightly canary vehicle). The ELF and
offload-bundle readers, the RDNA3 kernel source check and the compiled-operator
check come from verify_vllm_gfx1100_native_w4a16.py, which must sit beside
this file. Two things differ from that verifier:

* No plugin is checked: there is none in the image.
* A device bundle built only for another GPU family is allowed. That verifier
  requires the target ISA in every bundle, which held through 0.34.0. The 0.35
  nightlies add translation units compiled for one family only, and a wheel
  with those is still complete for gfx1100.

A 0.35 serving persona will need the same rule; move it into the shared
verifier when that image is built, since any edit there rebuilds the personas
the live lanes run.
"""

from __future__ import annotations

import argparse
import importlib.metadata
import importlib.util
import os
import pathlib
import sys
from typing import Any, Callable

BASE_VERIFIER_FILE = "verify_vllm_gfx1100_native_w4a16.py"

# Translation units upstream compiles for one other GPU family only. Read on
# nightly 9bf39207 (0.35.0rc1.dev208, 2026-12-05): 4 of _C's 10 bundles are the
# RDNA4 Octave kernels (gfx1200/gfx1201) and 30 of _rocm_C's 73 are the gfx1151
# decode-attention kernels. A bundle whose device targets all fall inside one
# of these sets is another card's code: printed, not failed. Any other bundle
# without the target ISA still fails the build, so a new single-family unit
# gets looked at (does this card's path call that kernel?) before its set is
# added here.
OTHER_GPU_ONLY_TARGET_SETS = (
    frozenset({"gfx1200", "gfx1201"}),
    frozenset({"gfx1151"}),
)


def load_base_verifier(directory: pathlib.Path | None = None) -> Any:
    """Import the shared verifier from the directory this file is in."""
    path = (directory or pathlib.Path(__file__).resolve().parent) / BASE_VERIFIER_FILE
    spec = importlib.util.spec_from_file_location(path.stem, path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load the shared verifier from {path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def verify_device_code(
    base: Any,
    vllm_root: pathlib.Path,
    isa: str,
    list_compressed: Callable[[bytes], list[str]] | None = None,
) -> tuple[list[str], list[str]]:
    """Require ``isa`` device code in every bundle not built for another family.

    Returns the extension file names checked and one note per group of
    skipped bundles. An extension with no bundle for ``isa`` at all fails,
    whatever its other bundles target.
    """
    lister = list_compressed or base.clang_offload_bundler_list
    checked: list[str] = []
    missing: list[str] = []
    notes: list[str] = []
    for pattern in base.ISA_EXTENSION_GLOBS:
        for path in sorted(vllm_root.glob(pattern)):
            checked.append(path.name)
            fatbin = base.elf_section(path.read_bytes(), base.HIP_FATBIN_SECTION)
            bundles = base.offload_bundle_triples(fatbin or b"", lister)
            if not bundles:
                missing.append(f"{path.name} (no offload bundles)")
                continue
            lacking: list[int] = []
            other_gpu: dict[tuple[str, ...], int] = {}
            for index, triples in enumerate(bundles):
                isas = {base._triple_isa(triple) for triple in triples} - {None}
                if isa in isas:
                    continue
                if isas and any(isas <= known for known in OTHER_GPU_ONLY_TARGET_SETS):
                    key = tuple(sorted(isas))
                    other_gpu[key] = other_gpu.get(key, 0) + 1
                else:
                    lacking.append(index)
            if len(lacking) + sum(other_gpu.values()) == len(bundles):
                missing.append(f"{path.name} (all {len(bundles)} bundles)")
                continue
            if lacking:
                missing.append(f"{path.name} (bundles {lacking} of {len(bundles)})")
            notes.extend(
                f"{path.name}: {count} of {len(bundles)} bundles are built for "
                f"{'/'.join(targets)} only"
                for targets, count in sorted(other_gpu.items())
            )
    if not checked:
        raise RuntimeError(
            f"no compiled vLLM extensions matching {base.ISA_EXTENSION_GLOBS} "
            f"under {vllm_root}"
        )
    if missing:
        raise RuntimeError(
            f"compiled vLLM extensions lack {isa} device code: {missing}; "
            "the base wheel was not built for this GPU"
        )
    return checked, notes


def verify_architectures_registered(required: list[str], supported: Any) -> None:
    """Fail unless vLLM's ModelRegistry lists every architecture in ``required``.

    A base that predates a model family imports and boots, then refuses the
    checkpoint at load. ``supported`` is ``ModelRegistry.get_supported_archs()``
    of the vLLM in the image.
    """
    missing = sorted(set(required) - set(supported))
    if missing:
        raise RuntimeError(
            f"vLLM's ModelRegistry does not list {missing}; the base image "
            "predates them"
        )


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--require-architecture",
        action="append",
        default=[],
        metavar="NAME",
        help="fail unless vLLM's ModelRegistry lists NAME (repeatable)",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    import torch
    import vllm

    args = parse_args(argv)
    base = load_base_verifier()
    version = importlib.metadata.version("vllm")
    vllm_root = pathlib.Path(vllm.__file__).resolve().parent
    isa = os.environ.get("GPU_ARCH", "gfx1100")
    base.verify_source_contract(vllm_root, version)
    checked, notes = verify_device_code(base, vllm_root, isa)
    if args.require_architecture:
        from vllm import ModelRegistry

        verify_architectures_registered(
            args.require_architecture, ModelRegistry.get_supported_archs()
        )
    # Image assembly has no GPU, so vLLM does not import its ROCm extension by
    # itself; the shared check loads it and looks for the RDNA3 operator.
    base.verify_compiled_contract(torch)
    for note in notes:
        print(f"note: {note}; not required to carry {isa}")
    print(
        "verified upstream vLLM",
        version,
        f"for {isa}: device code in {', '.join(checked)};",
        "torch.ops._rocm_C.gptq_gemm_rdna3 registered;",
        "architectures registered: "
        + (", ".join(args.require_architecture) or "none required"),
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
