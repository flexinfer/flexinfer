#!/usr/bin/env python3
"""Write what a serving image carries: vLLM, torch, ROCm and plugin versions.

The ROCm 10 base (vllm/vllm-openai-rocm:v0.34.0) installs ROCm as TheRock pip
wheels under site-packages, not /opt/rocm, so the ROCm library versions are
read from the headers under $ROCM_PATH (and the core SDK beside it). Nothing
here fails the build: a value it cannot find is written as ``not found``, so
the record says what is missing instead of hiding it. The output is
``key=value`` lines; the matrix row for an image quotes them.
"""

from __future__ import annotations

import argparse
import importlib.metadata
import os
import re
import sys
from pathlib import Path

# (key, distribution names tried in order)
DISTRIBUTIONS = (
    ("vllm", ("vllm",)),
    ("torch", ("torch",)),
    ("triton", ("triton", "pytorch-triton-rocm", "triton-rocm")),
    ("transformers", ("transformers",)),
    ("rocm_sdk", ("rocm", "rocm-sdk", "rocm-sdk-core")),
    ("diffusers", ("diffusers",)),
    ("flexinfer-vllm-plugin-common", ("flexinfer-vllm-plugin-common",)),
    ("flexinfer-vllm-qwen35-text", ("flexinfer-vllm-qwen35-text",)),
    ("flexinfer-vllm-qwen35-seqcls", ("flexinfer-vllm-qwen35-seqcls",)),
    ("flexinfer-vllm-rdna3-w4a16", ("flexinfer-vllm-rdna3-w4a16",)),
)

# (key, header path below an include/ directory, macro prefix)
HEADERS = (
    ("miopen", "miopen/version.h", "MIOPEN_VERSION_"),
    ("hipblaslt", "hipblaslt/hipblaslt-version.h", "HIPBLASLT_VERSION_"),
    ("rocblas", "rocblas/internal/rocblas-version.h", "ROCBLAS_VERSION_"),
    ("hip", "hip/hip_version.h", "HIP_VERSION_"),
)

# Image environment that changes what the libraries do.
ENVIRONMENT = (
    "PYTORCH_ROCM_ARCH",
    "ROCM_PATH",
    "MIOPEN_DEBUG_CONV_DIRECT",
    "MIOPEN_DEBUG_CONV_GEMM",
    "HSA_OVERRIDE_GFX_VERSION",
    "HSA_NO_SCRATCH_RECLAIM",
    "VLLM_ROCM_USE_AITER",
)

NOT_FOUND = "not found"


def distribution_version(names, version=importlib.metadata.version) -> str:
    for name in names:
        try:
            return version(name)
        except importlib.metadata.PackageNotFoundError:
            continue
    return NOT_FOUND


def header_version(text: str, prefix: str) -> str | None:
    """``MAJOR.MINOR.PATCH`` from ``#define <prefix>MAJOR 3`` style lines."""
    parts = []
    for field in ("MAJOR", "MINOR", "PATCH"):
        match = re.search(rf"#define\s+{prefix}{field}\s+(\d+)", text)
        if match is None:
            return None
        parts.append(match.group(1))
    return ".".join(parts)


def include_dirs(environ=os.environ) -> list[Path]:
    """Include directories to search: $ROCM_PATH, the TheRock core SDK, /opt/rocm."""
    roots = []
    for key in ("ROCM_PATH", "SDK_DEV", "SDK_CORE"):
        value = environ.get(key)
        if value:
            roots.append(Path(value))
    roots.append(Path("/opt/rocm"))
    seen = []
    for root in roots:
        include = root / "include"
        if include not in seen:
            seen.append(include)
    return seen


def library_versions(dirs) -> dict[str, str]:
    found = {}
    for key, relative, prefix in HEADERS:
        value = NOT_FOUND
        for directory in dirs:
            path = directory / relative
            if path.is_file():
                parsed = header_version(path.read_text(errors="replace"), prefix)
                if parsed:
                    value = f"{parsed} ({path})"
                    break
        found[key] = value
    return found


def torch_details() -> dict[str, str]:
    try:
        import torch
    except Exception as error:  # noqa: BLE001 - recorded, never fatal
        return {"torch.version.hip": f"{NOT_FOUND}: {error}"}
    return {"torch.version.hip": str(getattr(torch.version, "hip", None))}


def collect(environ=os.environ) -> list[tuple[str, str]]:
    lines = [(key, distribution_version(names)) for key, names in DISTRIBUTIONS]
    lines += list(torch_details().items())
    lines += list(library_versions(include_dirs(environ)).items())
    lines += [(f"env.{key}", environ.get(key, "unset")) for key in ENVIRONMENT]
    return lines


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", required=True, help="file to write")
    args = parser.parse_args(argv)
    text = "".join(f"{key}={value}\n" for key, value in collect())
    Path(args.out).write_text(text)
    sys.stdout.write(text)
    return 0


if __name__ == "__main__":
    sys.exit(main())
