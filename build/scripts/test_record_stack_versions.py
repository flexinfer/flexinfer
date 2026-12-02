#!/usr/bin/env python3
"""Tests for record_stack_versions.py (bare Python, no torch or ROCm needed)."""

from __future__ import annotations

import importlib.metadata
import importlib.util
import tempfile
import unittest
from pathlib import Path

_SPEC = importlib.util.spec_from_file_location(
    "record_stack_versions", Path(__file__).with_name("record_stack_versions.py")
)
rsv = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(rsv)


class RecordStackVersionsTest(unittest.TestCase):
    def test_header_version_reads_major_minor_patch(self) -> None:
        text = (
            "#define MIOPEN_VERSION_MAJOR 3\n"
            "#define MIOPEN_VERSION_MINOR 6\n"
            "#define MIOPEN_VERSION_PATCH 2\n"
            "#define MIOPEN_VERSION_TWEAK abc\n"
        )
        self.assertEqual(rsv.header_version(text, "MIOPEN_VERSION_"), "3.6.2")
        self.assertIsNone(rsv.header_version("#define X 1\n", "MIOPEN_VERSION_"))

    def test_include_dirs_put_rocm_path_first_and_keep_opt_rocm(self) -> None:
        dirs = rsv.include_dirs({"ROCM_PATH": "/sdk/devel", "SDK_CORE": "/sdk/core"})
        self.assertEqual(
            dirs,
            [
                Path("/sdk/devel/include"),
                Path("/sdk/core/include"),
                Path("/opt/rocm/include"),
            ],
        )

    def test_library_versions_search_every_dir_and_say_not_found(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            first, second = Path(tmp, "a"), Path(tmp, "b")
            (second / "miopen").mkdir(parents=True)
            (second / "miopen" / "version.h").write_text(
                "#define MIOPEN_VERSION_MAJOR 3\n#define MIOPEN_VERSION_MINOR 5\n"
                "#define MIOPEN_VERSION_PATCH 1\n"
            )
            found = rsv.library_versions([first, second])
        self.assertTrue(found["miopen"].startswith("3.5.1 ("))
        self.assertEqual(found["hipblaslt"], rsv.NOT_FOUND)

    def test_distribution_version_tries_names_in_order(self) -> None:
        def version(name):
            if name == "pytorch-triton-rocm":
                return "3.9.0"
            raise importlib.metadata.PackageNotFoundError(name)

        self.assertEqual(
            rsv.distribution_version(("triton", "pytorch-triton-rocm"), version),
            "3.9.0",
        )
        self.assertEqual(rsv.distribution_version(("nope",), version), rsv.NOT_FOUND)


if __name__ == "__main__":
    unittest.main(verbosity=2)
