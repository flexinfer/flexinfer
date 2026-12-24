#!/usr/bin/env python3
"""KT-OVERFLOW harness: drive a named lane past its seats and see where requests go.

Load driver for flexinfer.ai/overflow-to (internal/proxy/overflow_route.go).
Stdlib only; it only sends chat completions to the proxy and reads its
/metrics. It never applies anything, and it is not a gate until the owner
accepts the KT-OVERFLOW bars.

Two subcommands:

  run       at each concurrency level, keep that many streaming
            /v1/chat/completions requests in flight on --model (the source lane,
            named directly) until --requests have finished; record per request
            the status, the X-FlexInfer-* response headers (the overflow route
            and the lane that served it), time to first byte, time to first
            content token, total time, completion tokens, decode tokens/s and
            whether the stream ended with [DONE]. With --metrics-url, scrape the
            proxy before and after each level and report the deltas of the
            overflow, standby-wake and lane-saturation series for the lanes
            involved.
  compare   read a baseline run (no overflow-to), a test run and an unloaded run
            on the target lane, and evaluate the proposed KT-OVERFLOW bars that
            the driver can see (pods are checked outside it)

The proxy serves /metrics on its API port (proxy.go newServeMux), so
--metrics-url is normally <proxy-url>/metrics. Seats are counted per proxy
replica: with more than one replica, scrape each or the deltas are partial.

run writes OUT/result.json and OUT/level-<c>.txt, and prints each level's
summary. Exit codes: 0 every request answered 200 and ended with [DONE];
1 at least one did not (or, for compare, a bar failed); 2 a usage error, an
unreachable proxy or a failed scrape.
"""

import argparse
import json
import os
import re
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from concurrent.futures import ThreadPoolExecutor

DEFAULT_PROMPT = (
    "Explain, step by step, how a Kubernetes operator reconciles a custom resource: "
    "the watch, the work queue, the reconcile loop, status updates, requeues and what "
    "happens when the operator restarts in the middle of a change. Use plain prose."
)

HEADER_OVERFLOW_ROUTE = "X-FlexInfer-Overflow-Route"
HEADER_SERVED_BY = "X-FlexInfer-Served-By"

# Series names from internal/proxy/metrics.go and lane_saturation.go.
OVERFLOW_ROUTE = (
    "flexinfer_proxy_overflow_route_total"  # {source,target,outcome,reason}
)
STANDBY_WAKE = "flexinfer_proxy_standby_wake_total"  # {label,standby,outcome}
LANE_SEATS = "flexinfer_proxy_lane_seats"  # gauge {model}
LANE_ARRIVALS = "flexinfer_proxy_lane_arrivals_total"  # {model,class,seat}
LANE_FULL_SECONDS = "flexinfer_proxy_lane_full_seconds_total"  # {model}
LANE_FULL_EPISODES = "flexinfer_proxy_lane_full_episodes_total"  # {model}
TRACKED = (
    OVERFLOW_ROUTE,
    STANDBY_WAKE,
    LANE_SEATS,
    LANE_ARRIVALS,
    LANE_FULL_SECONDS,
    LANE_FULL_EPISODES,
)
GAUGES = {LANE_SEATS}
# Labels that name a lane in the tracked series.
LANE_LABELS = ("model", "source", "target", "label", "standby")


def log(msg):
    print(time.strftime("%H:%M:%S"), msg, flush=True)


# ── pure functions ───────────────────────────────────────────────────────


def pctl(vals, q):
    """Nearest-rank percentile (as kt-diar.py); None for no values."""
    vals = [v for v in vals if v is not None]
    if not vals:
        return None
    s = sorted(vals)
    k = max(0, min(len(s) - 1, int(round(q * (len(s) - 1)))))
    return s[k]


def parse_levels(text):
    """'1,2,3' -> [1, 2, 3]; ValueError on anything but positive integers."""
    levels = []
    for part in text.split(","):
        part = part.strip()
        if not part:
            continue
        n = int(part)
        if n <= 0:
            raise ValueError(f"concurrency level {n} is not positive")
        levels.append(n)
    if not levels:
        raise ValueError("no concurrency levels")
    return levels


def parse_overflow_route(value):
    """Parse X-FlexInfer-Overflow-Route (overflow_route.go headerOverflowRoute).

    <source>-><target>                    kind rerouted
    <source>-><target>;fallback=<status>  kind fallback (the source served it)
    <source>;stayed=<reason>              kind stayed (the source served it)
    absent                                kind None (the lane had a free seat)

    A request the proxy held for a free seat ends any of the three with
    ;waited=<ms> (overflow_wait.go); it is dropped here.
    """
    out = {"kind": None, "source": None, "target": None, "status": None, "reason": None}
    value = (value or "").strip()
    if not value:
        return out
    head, _, tail = value.partition(";waited=")[0].partition(";")
    key, _, arg = tail.partition("=")
    if "->" in head:
        out["source"], _, out["target"] = head.partition("->")
        if key == "fallback":
            out["kind"], out["status"] = "fallback", arg
        else:
            out["kind"] = "rerouted"
    else:
        out["source"] = head
        out["kind"] = "stayed" if key == "stayed" else "unknown"
        out["reason"] = arg or None
    return out


def flexinfer_headers(headers):
    """The X-FlexInfer-* response headers, by canonical name."""
    out = {}
    for k, v in headers:
        if k.lower().startswith("x-flexinfer-"):
            out[
                "-".join(p.capitalize() for p in k.split("-")).replace(
                    "Flexinfer", "FlexInfer"
                )
            ] = v
    return out


def served_lane(hdrs, source):
    """The lane that answered: X-FlexInfer-Served-By, else what the route header implies."""
    if hdrs.get(HEADER_SERVED_BY):
        return hdrs[HEADER_SERVED_BY]
    route = parse_overflow_route(hdrs.get(HEADER_OVERFLOW_ROUTE))
    if route["kind"] == "rerouted":
        return route["target"]
    return source


def parse_sse_line(line):
    """One SSE line -> ('done', None) | ('chunk', dict) | ('error', text) | (None, None)."""
    line = line.strip()
    if not line.startswith("data:"):
        return None, None
    data = line[5:].strip()
    if data == "[DONE]":
        return "done", None
    try:
        doc = json.loads(data)
    except ValueError:
        return "error", data[:200]
    if isinstance(doc, dict) and doc.get("error"):
        return "error", json.dumps(doc["error"])[:200]
    return "chunk", doc


def chunk_has_content(doc):
    """Whether a chat.completion.chunk carries generated text (content, reasoning or a tool call)."""
    for choice in (doc or {}).get("choices") or []:
        delta = choice.get("delta") or {}
        if (
            delta.get("content")
            or delta.get("reasoning_content")
            or delta.get("reasoning")
        ):
            return True
        if delta.get("tool_calls"):
            return True
        if choice.get("text"):
            return True
    return False


_SAMPLE = re.compile(r"^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})?\s+(\S+)")
_LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')


def parse_metrics(text, names=TRACKED):
    """Prometheus text exposition -> {(name, ((label, value), ...)): float}, for names only."""
    out = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        m = _SAMPLE.match(line)
        if not m or (names and m.group(1) not in names):
            continue
        labels = tuple(
            sorted(
                (k, v.replace('\\"', '"').replace("\\n", "\n").replace("\\\\", "\\"))
                for k, v in _LABEL.findall(m.group(3) or "")
            )
        )
        try:
            value = float(m.group(4))
        except ValueError:
            continue
        out[(m.group(1), labels)] = value
    return out


def involved_lanes(source, targets, after):
    """source, the given targets and every target the source overflowed to in after."""
    lanes = {source, *targets}
    for (name, labels), _ in after.items():
        d = dict(labels)
        if name == OVERFLOW_ROUTE and d.get("source") == source and d.get("target"):
            lanes.add(d["target"])
        if name == STANDBY_WAKE and d.get("label") == source and d.get("standby"):
            lanes.add(d["standby"])
    return lanes


def metric_deltas(before, after, lanes):
    """Rows for the tracked series that name one of lanes; counters as deltas, gauges as values."""
    rows = []
    for key in sorted(set(before) | set(after)):
        name, labels = key
        d = dict(labels)
        if not any(d.get(k) in lanes for k in LANE_LABELS):
            continue
        b, a = before.get(key), after.get(key)
        row = {"series": name, "labels": d, "before": b, "after": a}
        if name not in GAUGES:
            row["delta"] = (a or 0.0) - (b or 0.0)
            if row["delta"] == 0:
                continue
        rows.append(row)
    return rows


def is_error(rec):
    return rec.get("status") != 200 or not rec.get("done") or bool(rec.get("error"))


def summarize_level(records, source):
    """Per-level counts and latency by the lane that served each request."""
    by_lane = {}
    for r in records:
        by_lane.setdefault(r.get("served_by") or source, []).append(r)
    kinds = {}
    for r in records:
        k = (r.get("overflow_route") or {}).get("kind") or "none"
        kinds[k] = kinds.get(k, 0) + 1
    lanes = {}
    for lane, rs in sorted(by_lane.items()):
        ok = [r for r in rs if not is_error(r)]
        lanes[lane] = {
            "role": "source" if lane == source else "target",
            "served": len(rs),
            "errors": sum(1 for r in rs if is_error(r)),
            "ttft_p50_s": pctl([r.get("ttft_content_s") for r in ok], 0.5),
            "ttft_p95_s": pctl([r.get("ttft_content_s") for r in ok], 0.95),
            "total_p50_s": pctl([r.get("total_s") for r in ok], 0.5),
            "decode_tps_p50": pctl([r.get("decode_tps") for r in ok], 0.5),
        }
    return {
        "requests": len(records),
        "served_source": len(by_lane.get(source, [])),
        "served_overflow": sum(
            len(rs) for lane, rs in by_lane.items() if lane != source
        ),
        "errors": sum(1 for r in records if is_error(r)),
        "status_5xx": sum(1 for r in records if (r.get("status") or 0) >= 500),
        "route_kinds": kinds,
        "lanes": lanes,
    }


def fmt_s(v):
    return "-" if v is None else f"{v:.2f}s"


def render_level(level, summary, deltas):
    """A short text summary of one level."""
    lines = [
        f"concurrency {level}: {summary['requests']} requests, "
        f"{summary['served_source']} on the source, {summary['served_overflow']} overflowed, "
        f"{summary['errors']} errors ({summary['status_5xx']} 5xx)",
        "  overflow header: "
        + ", ".join(f"{k} {v}" for k, v in sorted(summary["route_kinds"].items())),
    ]
    for lane, s in summary["lanes"].items():
        lines.append(
            f"  {s['role']:6} {lane}: {s['served']} served, {s['errors']} errors, "
            f"TTFT p50 {fmt_s(s['ttft_p50_s'])} p95 {fmt_s(s['ttft_p95_s'])}, "
            f"total p50 {fmt_s(s['total_p50_s'])}, decode p50 "
            + (
                "-"
                if s["decode_tps_p50"] is None
                else f"{s['decode_tps_p50']:.1f} tok/s"
            )
        )
    for row in deltas or []:
        labels = ",".join(f"{k}={v}" for k, v in sorted(row["labels"].items()))
        value = f"= {row['after']:g}" if "delta" not in row else f"+{row['delta']:g}"
        lines.append(f"  {row['series']}{{{labels}}} {value}")
    return "\n".join(lines) + "\n"


def check(name, ok, detail, gate=True):
    return {"name": name, "pass": bool(ok), "gate": gate, "detail": detail}


def level_map(result):
    return {str(lv["concurrency"]): lv for lv in result.get("levels", [])}


def compare_runs(
    baseline,
    test,
    target_unloaded,
    source,
    seats,
    ttft_multiple,
    source_margin,
    target_seats=2,
):
    """The KT-OVERFLOW bars the driver can evaluate (bar 1, pods, is checked outside).

    Above seats + target_seats the target is full too, so a request that
    stays with reason target_no_seat there is expected, not a miss.
    """
    checks = []
    tl, bl = level_map(test), level_map(baseline)

    fivexx = sum(lv["summary"]["status_5xx"] for lv in tl.values())
    errors = sum(lv["summary"]["errors"] for lv in tl.values())
    checks.append(
        check(
            "no_5xx",
            fivexx == 0,
            f"{fivexx} 5xx, {errors} errors of any kind in the test run",
        )
    )

    unmoved, rerouted, below, target_full = 0, 0, 0, 0
    for key, lv in tl.items():
        c = int(key)
        for r in lv["records"]:
            route = r.get("overflow_route") or {}
            kind = route.get("kind")
            if c <= seats:
                below += 1 if kind else 0
            elif kind == "rerouted":
                rerouted += 1
            elif (
                kind == "stayed"
                and route.get("reason") == "target_no_seat"
                and c > seats + target_seats
            ):
                target_full += 1
            elif kind is not None:
                unmoved += 1
    checks.append(
        check(
            "extra_on_target",
            unmoved == 0 and rerouted > 0,
            f"above {seats} seats: {rerouted} requests found the source full and were rerouted, "
            f"{unmoved} found it full and stayed or fell back, {target_full} stayed because the "
            f"target was full too (concurrency above {seats + target_seats}, not a miss)",
        )
    )
    checks.append(
        check(
            "no_overflow_within_seats",
            below == 0,
            f"{below} requests carried the overflow header at concurrency <= {seats}",
            gate=False,
        )
    )

    tgt_ttft = []
    for lv in target_unloaded.get("levels", []):
        tgt_ttft += [r["ttft_content_s"] for r in lv["records"] if not is_error(r)]
    tgt_p95 = pctl(tgt_ttft, 0.95)
    over_ttft = [
        r["ttft_content_s"]
        for lv in tl.values()
        for r in lv["records"]
        if not is_error(r) and (r.get("served_by") or source) != source
    ]
    over_p95 = pctl(over_ttft, 0.95)
    ok = (
        tgt_p95 is not None
        and over_p95 is not None
        and over_p95 <= ttft_multiple * tgt_p95
    )
    checks.append(
        check(
            "overflow_ttft",
            ok,
            f"overflowed TTFT p95 {fmt_s(over_p95)} over {len(over_ttft)} requests; target unloaded "
            f"p95 {fmt_s(tgt_p95)}; bar {ttft_multiple:g}x",
        )
    )

    worst = []
    for key, lv in sorted(tl.items(), key=lambda kv: int(kv[0])):
        if key not in bl:
            continue
        t = (lv["summary"]["lanes"].get(source) or {}).get("ttft_p95_s")
        b = (bl[key]["summary"]["lanes"].get(source) or {}).get("ttft_p95_s")
        if t is None or b is None:
            continue
        worst.append((key, t, b, t <= b * (1 + source_margin)))
    ok = bool(worst) and all(w[3] for w in worst)
    checks.append(
        check(
            "source_ttft",
            ok,
            "source TTFT p95 test/baseline by level: "
            + (
                ", ".join(f"c={k} {fmt_s(t)}/{fmt_s(b)}" for k, t, b, _ in worst)
                or "no common level"
            )
            + f"; bar +{100 * source_margin:.0f} %",
        )
    )
    verdict = "PASS" if all(c["pass"] for c in checks if c["gate"]) else "FAIL"
    return checks, verdict


# ── HTTP ─────────────────────────────────────────────────────────────────


def request_body(model, prompt, max_tokens, nonce):
    content = f"[kt-overflow {nonce}]\n{prompt}" if nonce else prompt
    return {
        "model": model,
        "messages": [{"role": "user", "content": content}],
        "max_tokens": max_tokens,
        "temperature": 0,
        "stream": True,
        "stream_options": {"include_usage": True},
    }


def stream_one(url, body, headers, timeout):
    """One streaming chat completion; returns the per-request record (no exception escapes)."""
    rec = {
        "status": None, "headers": {}, "ttfb_s": None, "ttft_content_s": None, "total_s": None,
        "completion_tokens": None, "tokens_source": None, "decode_tps": None, "done": False,
        "error": None,
    }  # fmt: skip
    data = json.dumps(body).encode()
    req = urllib.request.Request(
        url, data=data, headers={"Content-Type": "application/json", **headers}
    )
    t0 = time.monotonic()
    rec["started"] = time.time()
    chunks = 0
    try:
        resp = urllib.request.urlopen(req, timeout=timeout)
    except urllib.error.HTTPError as e:
        rec["status"] = e.code
        rec["headers"] = flexinfer_headers(e.headers.items())
        rec["error"] = e.read()[:300].decode("utf-8", "replace")
        rec["total_s"] = time.monotonic() - t0
        return rec
    except Exception as e:  # transport: refused, reset, timeout
        rec["error"] = f"{type(e).__name__}: {e}"
        rec["total_s"] = time.monotonic() - t0
        return rec
    with resp:
        rec["status"] = resp.status
        rec["headers"] = flexinfer_headers(resp.headers.items())
        try:
            while True:
                line = resp.readline()
                if not line:
                    break
                if rec["ttfb_s"] is None:
                    rec["ttfb_s"] = time.monotonic() - t0
                kind, doc = parse_sse_line(line.decode("utf-8", "replace"))
                if kind == "done":
                    rec["done"] = True
                    break
                if kind == "error":
                    rec["error"] = doc
                elif kind == "chunk":
                    if chunk_has_content(doc):
                        chunks += 1
                        if rec["ttft_content_s"] is None:
                            rec["ttft_content_s"] = time.monotonic() - t0
                    usage = doc.get("usage") or {}
                    if usage.get("completion_tokens") is not None:
                        rec["completion_tokens"] = usage["completion_tokens"]
                        rec["tokens_source"] = "usage"
        except Exception as e:
            rec["error"] = f"{type(e).__name__}: {e}"
    rec["total_s"] = time.monotonic() - t0
    if rec["completion_tokens"] is None and chunks:
        # Without a usage chunk count content chunks; with MTP a chunk can hold
        # several tokens, so this undercounts.
        rec["completion_tokens"], rec["tokens_source"] = chunks, "chunks"
    if rec["completion_tokens"] and rec["ttft_content_s"] is not None:
        decode = rec["total_s"] - rec["ttft_content_s"]
        if decode > 0 and rec["completion_tokens"] > 1:
            rec["decode_tps"] = (rec["completion_tokens"] - 1) / decode
    return rec


def scrape(url, timeout=15):
    with urllib.request.urlopen(url, timeout=timeout) as resp:
        return parse_metrics(resp.read().decode("utf-8", "replace"))


# ── subcommands ──────────────────────────────────────────────────────────


def validate_url(ap, name, value):
    if value is None:
        return
    u = urllib.parse.urlparse(value)
    if u.scheme not in ("http", "https") or not u.netloc:
        ap.error(f"{name} must be an http(s) URL, got {value!r}")


def plan_of(args, levels):
    return {
        "proxy_url": args.proxy_url,
        "endpoint": args.proxy_url.rstrip("/") + "/v1/chat/completions",
        "model": args.model,
        "targets": args.targets,
        "concurrency": levels,
        "requests_per_level": args.requests,
        "total_requests": args.requests * len(levels),
        "max_tokens": args.max_tokens,
        "prompt_chars": len(args.prompt),
        "cache_bust": not args.no_cache_bust,
        "stagger_s": args.stagger_s,
        "settle_s": args.settle_s,
        "timeout_s": args.timeout,
        "headers": dict(args.headers),
        "metrics_url": args.metrics_url,
        "out": args.out,
        "tag": args.tag,
    }


def run_level(args, level, endpoint, headers):
    records, lock = [], threading.Lock()
    run_id = uuid.uuid4().hex[:8]

    def one(i):
        if i < level and args.stagger_s:
            # Space the first wave: the proxy's seat check and forward are not
            # atomic, so simultaneous arrivals can all see the last seat.
            time.sleep(i * args.stagger_s)
        nonce = None if args.no_cache_bust else f"{run_id}-{level}-{i}"
        rec = stream_one(endpoint, request_body(args.model, args.prompt, args.max_tokens, nonce),
                         headers, args.timeout)  # fmt: skip
        rec["index"], rec["concurrency"] = i, level
        rec["overflow_route"] = parse_overflow_route(
            rec["headers"].get(HEADER_OVERFLOW_ROUTE)
        )
        rec["served_by"] = served_lane(rec["headers"], args.model)
        with lock:
            records.append(rec)

    with ThreadPoolExecutor(max_workers=level) as pool:
        list(pool.map(one, range(args.requests)))
    return sorted(records, key=lambda r: r["index"])


def cmd_run(args, ap):
    try:
        levels = parse_levels(args.concurrency)
    except ValueError as e:
        ap.error(f"--concurrency: {e}")
    if args.requests < max(levels):
        ap.error(
            f"--requests {args.requests} is below the highest concurrency {max(levels)}"
        )
    validate_url(ap, "--proxy-url", args.proxy_url)
    validate_url(ap, "--metrics-url", args.metrics_url)
    if args.prompt_file:
        args.prompt = open(args.prompt_file).read()
    args.targets = [t.strip() for t in (args.targets or "").split(",") if t.strip()]
    args.headers = [("X-FlexInfer-Caller", args.caller)] if args.caller else []
    if args.qos:
        args.headers.append(("X-FlexInfer-QoS", args.qos))
    plan = plan_of(args, levels)
    if args.dry_run:
        print(json.dumps(plan, indent=1))
        print("dry run: nothing sent")
        return 0

    os.makedirs(args.out, exist_ok=True)
    endpoint = plan["endpoint"]
    result = {"plan": plan, "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
              "levels": []}  # fmt: skip
    for n, level in enumerate(levels):
        if n and args.settle_s:
            time.sleep(args.settle_s)
        before = {}
        if args.metrics_url:
            try:
                before = scrape(args.metrics_url)
            except Exception as e:
                print(f"metrics scrape failed: {e}", file=sys.stderr)
                return 2
        log(f"concurrency {level}: {args.requests} requests on {args.model}")
        t0 = time.monotonic()
        records = run_level(args, level, endpoint, dict(args.headers))
        wall = time.monotonic() - t0
        if all(r["status"] is None for r in records):
            print(
                f"no request reached the proxy: {records[0]['error']}", file=sys.stderr
            )
            return 2
        deltas = None
        if args.metrics_url:
            try:
                after = scrape(args.metrics_url)
            except Exception as e:
                print(f"metrics scrape failed: {e}", file=sys.stderr)
                return 2
            served = {r["served_by"] for r in records if r.get("served_by")}
            lanes = involved_lanes(args.model, args.targets, after) | served
            deltas = metric_deltas(before, after, lanes)
        summary = summarize_level(records, args.model)
        text = render_level(level, summary, deltas)
        with open(os.path.join(args.out, f"level-{level}.txt"), "w") as f:
            f.write(text)
        print(text, end="", flush=True)
        result["levels"].append({"concurrency": level, "wall_s": round(wall, 2), "summary": summary,
                                 "metrics": deltas, "records": records})  # fmt: skip
        with open(os.path.join(args.out, "result.json"), "w") as f:
            json.dump(result, f, indent=1)
    errors = sum(lv["summary"]["errors"] for lv in result["levels"])
    log(f"wrote {args.out}/result.json; {errors} errors")
    return 1 if errors else 0


def cmd_compare(args, ap):
    runs = []
    for path in (args.baseline, args.test, args.target_unloaded):
        with open(path) as f:
            runs.append(json.load(f))
    source = args.model or runs[1]["plan"]["model"]
    checks, verdict = compare_runs(
        *runs,
        source,
        args.seats,
        args.ttft_multiple,
        args.source_margin,
        target_seats=args.target_seats,
    )
    for c in checks:
        state = "pass" if c["pass"] else ("FAIL" if c["gate"] else "WARN")
        print("%-26s %s  %s" % (c["name"], state, c["detail"]))
    print(
        f"verdict {verdict} (bar 1, no new or restarted pods, is checked outside the driver)"
    )
    if args.out:
        with open(args.out, "w") as f:
            json.dump({"checks": checks, "verdict": verdict}, f, indent=1)
    return 0 if verdict == "PASS" else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)

    run = sub.add_parser("run", help="drive a lane at each concurrency level")
    run.add_argument(
        "--proxy-url",
        required=True,
        help="the flexinfer proxy, e.g. http://<ClusterIP>",
    )
    run.add_argument(
        "--model", required=True, help="the source lane, named directly (not a label)"
    )
    run.add_argument("--targets", default="",
                     help="its overflow-to lanes, comma-separated, for the metric filter (the "
                          "targets the proxy reports are added)")  # fmt: skip
    run.add_argument(
        "--concurrency", default="1,2,3,4,6", help="levels, comma-separated"
    )
    run.add_argument("--requests", type=int, default=12, help="requests per level")
    run.add_argument("--prompt", default=DEFAULT_PROMPT)
    run.add_argument("--prompt-file", help="read the prompt from a file instead")
    run.add_argument("--max-tokens", type=int, default=256)
    run.add_argument("--no-cache-bust", action="store_true",
                     help="send the identical prompt every time (default: a unique first line "
                          "per request, so no request rides another's prefix cache)")  # fmt: skip
    run.add_argument(
        "--metrics-url",
        help="the proxy's Prometheus endpoint, e.g. <proxy-url>/metrics",
    )
    run.add_argument("--out", default="kt-overflow-out")
    run.add_argument(
        "--tag", default="", help="free text stored in the plan (baseline, test, ...)"
    )
    run.add_argument(
        "--caller", default="kt-overflow", help="X-FlexInfer-Caller ('' to omit)"
    )
    run.add_argument("--qos", choices=("interactive", "background", "batch"),
                     help="send X-FlexInfer-QoS (default: none, the caller map decides)")  # fmt: skip
    run.add_argument("--stagger-s", type=float, default=0.25,
                     help="spacing of the first wave's starts within a level")  # fmt: skip
    run.add_argument(
        "--settle-s", type=float, default=10.0, help="pause between levels"
    )
    run.add_argument(
        "--timeout", type=float, default=900.0, help="per request, seconds"
    )
    run.add_argument(
        "--dry-run",
        action="store_true",
        help="validate and print the plan; send nothing",
    )
    run.set_defaults(func=cmd_run)

    cmp_ = sub.add_parser(
        "compare", help="evaluate the proposed KT-OVERFLOW bars over saved runs"
    )
    cmp_.add_argument(
        "--baseline", required=True, help="result.json of the run without overflow-to"
    )
    cmp_.add_argument(
        "--test", required=True, help="result.json of the run with overflow-to"
    )
    cmp_.add_argument("--target-unloaded", required=True,
                      help="result.json of a concurrency-1 run on the target lane")  # fmt: skip
    cmp_.add_argument("--model", help="the source lane (default: the test run's)")
    cmp_.add_argument("--seats", type=int, default=2, help="the source lane's seats")
    cmp_.add_argument(
        "--target-seats", type=int, default=2, help="the target lane's seats"
    )
    cmp_.add_argument("--ttft-multiple", type=float, default=2.0)
    cmp_.add_argument("--source-margin", type=float, default=0.20)
    cmp_.add_argument("--out", help="write the checks as JSON")
    cmp_.set_defaults(func=cmd_compare)

    args = ap.parse_args(argv)
    return args.func(args, ap)


if __name__ == "__main__":
    sys.exit(main())
