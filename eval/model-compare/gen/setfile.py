"""Shared writer for generated prompt sets.

A set file cannot hold its own sha256, so each description names the sha256 of
its `items` array in a canonical form (`items_sha256`, below). The README lists
the whole file's sha256. `--check` rebuilds the file in memory and compares it
byte for byte with the one on disk, so a stale or hand-edited set fails.
"""

import argparse
import hashlib
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
SET_DIR = os.path.dirname(HERE)


def items_sha256(items):
    canon = json.dumps(items, sort_keys=True, separators=(",", ":"), ensure_ascii=True)
    return hashlib.sha256(canon.encode()).hexdigest()


def render(description, perf_prompt, items):
    """The file's exact bytes. `description` may contain {items_sha256}."""
    ds = {
        "description": description.format(items_sha256=items_sha256(items)),
        "perf_prompt": perf_prompt,
        "items": items,
    }
    return (json.dumps(ds, indent=2, ensure_ascii=True) + "\n").encode()


def main(filename, build):
    """CLI shared by the generators. `build()` returns the file's bytes."""
    ap = argparse.ArgumentParser(description=f"Build or check {filename}.")
    ap.add_argument(
        "--check",
        action="store_true",
        help="rebuild in memory and fail if the file on disk differs",
    )
    ap.add_argument("--out", default=os.path.join(SET_DIR, filename))
    a = ap.parse_args()
    data = build()
    file_sha = hashlib.sha256(data).hexdigest()
    if a.check:
        try:
            with open(a.out, "rb") as f:
                disk = f.read()
        except FileNotFoundError:
            print(f"FAIL {a.out}: missing", file=sys.stderr)
            return 1
        if disk != data:
            print(
                f"FAIL {a.out}: differs from a fresh build "
                f"(disk {hashlib.sha256(disk).hexdigest()}, fresh {file_sha})",
                file=sys.stderr,
            )
            return 1
        print(f"OK {filename} sha256 {file_sha}")
        return 0
    with open(a.out, "wb") as f:
        f.write(data)
    print(f"wrote {a.out} sha256 {file_sha}")
    return 0
