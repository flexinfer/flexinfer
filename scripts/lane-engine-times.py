#!/usr/bin/env python3
"""Engine-side request times of a llama.cpp lane, read from its log in Loki.

llama-server logs each task's launch and release with its own microsecond
clock, so the time a request spent inside the engine can be rebuilt after the
fact for any window Loki still holds, without a probe that kept its samples.
`kt-diar.py` keeps only p50 and p95; this gives the whole distribution and
splits it by phase.

  scripts/lane-engine-times.py --lane gte-qwen2-1p5b-radeonvii \
      --baseline 2026-12-02T23:04:35Z,2026-12-02T23:08:39Z \
      --window pyannote=2026-12-02T23:09:38Z,2026-12-02T23:10:27Z

Prints, per window: n, median, p90, p95, max and the deltas against the
baseline median. `--max-tokens` keeps only short inputs (the probe's), so live
traffic of other sizes does not blur the figure. `--pyannote-windows` lists
the diarization lane's requests from the proxy's log instead, as ready-made
`--window` arguments.

Reads Loki through the Kubernetes API service proxy (`kubectl get --raw`), so
it needs a kubeconfig and nothing on the node. Standard library only. Loki
returns at most 5,000 lines a query: keep a pull under about 25 minutes of a
one-request-a-second probe.
"""

import argparse
import datetime
import json
import re
import statistics
import subprocess
import sys
import urllib.parse

LOKI = "/api/v1/namespaces/logging/services/loki:3100/proxy/loki/api/v1/query_range?"
ENGINE_CLOCK = re.compile(r"\t(\d+)\.(\d\d)\.(\d\d\d)\.(\d\d\d) [IWE] ")
SLOT_TASK = re.compile(r"id\s+(\d+) \| task (\d+) \|")


def ts(text):
    return datetime.datetime.fromisoformat(text.replace("Z", "+00:00")).timestamp()


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.UTC).strftime(
        "%Y-%m-%dT%H:%M:%SZ"
    )


def loki(kubeconfig, query, start, end):
    qs = urllib.parse.urlencode(
        {
            "query": query,
            "start": start,
            "end": end,
            "limit": 5000,
            "direction": "forward",
        }
    )
    cmd = ["kubectl", "get", "--raw", LOKI + qs]
    if kubeconfig:
        cmd[1:1] = ["--kubeconfig", kubeconfig]
    out = subprocess.run(
        cmd, capture_output=True, text=True, timeout=180, check=True
    ).stdout
    rows = []
    for stream in json.loads(out)["data"]["result"]:
        rows += [(int(t), line) for t, line in stream["values"]]
    rows.sort()
    if len(rows) >= 5000:
        print(
            "warning: 5,000 lines returned, the pull is cut short; narrow it",
            file=sys.stderr,
        )
    return rows


def engine_seconds(line):
    m = ENGINE_CLOCK.search(line)
    if not m:
        return None
    return int(m[1]) * 60 + int(m[2]) + int(m[3]) / 1e3 + int(m[4]) / 1e6


def tasks(kubeconfig, namespace, pod, lane, start, end):
    """One record per task: wall time of its launch, engine ms, slot, tokens."""
    query = '{namespace="%s", pod=~"%s"} |= "%s" |~ "launch_slot_|release:"' % (
        namespace,
        pod,
        lane,
    )
    launched, out = {}, []
    for wall_ns, line in loki(kubeconfig, query, start, end):
        m, clock = SLOT_TASK.search(line), engine_seconds(line)
        if not m or clock is None:
            continue
        slot, task = int(m[1]), int(m[2])
        if "launch_slot_" in line:
            launched[task] = (wall_ns / 1e9, clock, slot)
        elif task in launched:
            wall, clock0, slot0 = launched.pop(task)
            tokens = re.search(r"n_tokens = (\d+)", line)
            out.append(
                {
                    "wall": wall,
                    "ms": (clock - clock0) * 1e3,
                    "slot": slot0,
                    "task": task,
                    "n_tokens": int(tokens[1]) if tokens else None,
                }
            )
    return out


def pct(values, p):
    values = sorted(values)
    k = (len(values) - 1) * p
    lo = int(k)
    hi = min(lo + 1, len(values) - 1)
    return values[lo] + (values[hi] - values[lo]) * (k - lo)


def describe(name, values, base_median=None):
    if not values:
        print(f"{name:14s} n=0")
        return None
    med = statistics.median(values)
    line = (
        f"{name:14s} n={len(values):4d} median {med:6.1f}  p90 {pct(values, 0.9):6.1f}  "
        f"p95 {pct(values, 0.95):6.1f}  max {max(values):6.1f} ms"
    )
    if base_median is not None:
        line += f"   median {med - base_median:+5.1f}  p95 {pct(values, 0.95) - base_median:+5.1f} vs baseline"
    print(line)
    return med


def pyannote_windows(args):
    query = '{namespace="%s", pod=~"flexinfer-proxy.*"} |= "request_usage" |= "%s"' % (
        args.namespace,
        args.diarization_lane,
    )
    for wall_ns, line in loki(args.kubeconfig, query, args.start, args.end):
        try:
            record = json.loads(line)
        except ValueError:
            continue
        end = wall_ns / 1e9
        start = end - record.get("duration_ms", 0) / 1e3
        print(
            f"--window pyannote={iso(start)},{iso(end)}   # {end - start:.1f} s, HTTP {record.get('status')}"
        )


def main():
    ap = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    ap.add_argument("--kubeconfig", default=None)
    ap.add_argument("--namespace", default="flexinfer-system")
    ap.add_argument(
        "--pod",
        default="flexinfer-runtime-gfx906.*",
        help="pod name regex of the runtime",
    )
    ap.add_argument(
        "--lane", help="Model name as it appears in the runtime's log lines"
    )
    ap.add_argument("--baseline", metavar="START,END", help="RFC 3339 times")
    ap.add_argument("--window", action="append", default=[], metavar="NAME=START,END")
    ap.add_argument(
        "--max-tokens",
        type=int,
        default=32,
        help="keep inputs up to this many tokens (0: all)",
    )
    ap.add_argument(
        "--json", metavar="FILE", help="also write the per-task records here"
    )
    ap.add_argument(
        "--pyannote-windows",
        action="store_true",
        help="list the diarization lane's requests",
    )
    ap.add_argument("--diarization-lane", default="pyannote-diarization-radeonvii")
    ap.add_argument("--start", help="with --pyannote-windows")
    ap.add_argument("--end", help="with --pyannote-windows")
    args = ap.parse_args()

    if args.pyannote_windows:
        if not (args.start and args.end):
            ap.error("--pyannote-windows needs --start and --end")
        pyannote_windows(args)
        return 0
    if not (args.lane and args.baseline and args.window):
        ap.error("--lane, --baseline and at least one --window are required")

    base_start, base_end = (ts(t) for t in args.baseline.split(","))
    windows = []
    for spec in args.window:
        name, span = spec.split("=", 1)
        start, end = (ts(t) for t in span.split(","))
        windows.append((name, start, end))
    first = min([base_start] + [w[1] for w in windows])
    last = max([base_end] + [w[2] for w in windows])
    records = tasks(
        args.kubeconfig,
        args.namespace,
        args.pod,
        args.lane,
        iso(first - 2),
        iso(last + 2),
    )
    if args.json:
        with open(args.json, "w") as fh:
            json.dump(records, fh)
    kept = [
        r
        for r in records
        if not args.max_tokens or (r["n_tokens"] or 0) <= args.max_tokens
    ]
    print(
        f"{args.lane}: {len(records)} tasks, {len(kept)} of at most {args.max_tokens} tokens"
    )
    base = describe(
        "baseline", [r["ms"] for r in kept if base_start <= r["wall"] < base_end]
    )
    for name, start, end in windows:
        describe(name, [r["ms"] for r in kept if start <= r["wall"] < end], base)
    return 0


if __name__ == "__main__":
    sys.exit(main())
