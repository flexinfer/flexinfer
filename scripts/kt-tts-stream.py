#!/usr/bin/env python3
"""Tools of the KT-TTS-STREAM harness (scripts/kt-tts-stream.sh). Standard library only.

  probe    one short gte embedding every --period seconds at the lane's Service, a line per sample
  context  what else the card and node are doing: compute queues every second, and every
           --scrape seconds the proxy's per-lane request counters
  tokens   one streamed Orpheus completion at the lane's Service, without the pipeline (control)
  baseline read phase b: whether gte's p95 is steady enough to read B3 at all
  verdict  read a run directory and judge the four bars
"""
import argparse
import json
import os
import re
import signal
import statistics
import subprocess
import time
import urllib.request

QUEUES_CMD = ["sudo", "-n", "sh", "-c",
              'for f in /sys/class/kfd/kfd/proc/*/queues/*/type; do read t < "$f"; echo "$t"; done']
REQUESTS_RE = re.compile(r'^flexinfer_proxy_requests_total\{model="([^"]+)",status="([^"]+)"\} (\S+)')

_stop = []


def _on_term(*_):
    _stop.append(1)


def _post(url, body, timeout):
    req = urllib.request.Request(url, data=json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    return urllib.request.urlopen(req, timeout=timeout)


def cmd_probe(a):
    signal.signal(signal.SIGTERM, _on_term)
    body = {"model": a.model, "input": "ferry schedule for the morning crossing"}
    end = time.time() + a.seconds if a.seconds else None
    with open(a.out, "a", buffering=1) as out:
        while not _stop and (end is None or time.time() < end):
            t, c = time.time(), time.perf_counter()
            row = {"t": round(t, 3)}
            try:
                _post(a.base + "/v1/embeddings", body, 30).read()
                row["ms"] = round((time.perf_counter() - c) * 1000, 2)
            except Exception as e:  # every failure is a sample too
                row["err"] = str(e)[:120]
            out.write(json.dumps(row) + "\n")
            time.sleep(max(0.0, a.period - (time.perf_counter() - c)))


def _queues():
    if os.environ.get("KT_TTS_DRY"):
        return 18
    try:
        out = subprocess.run(QUEUES_CMD, capture_output=True, text=True, timeout=5).stdout
        return sum(1 for line in out.split() if line == "0")
    except Exception:
        return None


def _load1():
    try:
        return float(open("/proc/loadavg").read().split()[0])
    except Exception:
        return None


def _requests(proxy):
    counts = {}
    with urllib.request.urlopen(proxy + "/metrics", timeout=5) as resp:
        for line in resp.read().decode().splitlines():
            m = REQUESTS_RE.match(line)
            if m:
                counts[m.group(1)] = counts.get(m.group(1), 0) + float(m.group(3))
    return counts


def cmd_context(a):
    signal.signal(signal.SIGTERM, _on_term)
    last_scrape = 0.0
    with open(a.out, "a", buffering=1) as out:
        while not _stop:
            c = time.perf_counter()
            row = {"t": round(time.time(), 3), "queues": _queues(), "load1": _load1()}
            if time.time() - last_scrape >= a.scrape:
                last_scrape = time.time()
                try:
                    row["requests"] = _requests(a.proxy)
                except Exception as e:
                    row["scrape_err"] = str(e)[:120]
            out.write(json.dumps(row) + "\n")
            time.sleep(max(0.0, 1.0 - (time.perf_counter() - c)))


def cmd_tokens(a):
    text = open(a.text_file).read().strip()
    body = {"model": a.model, "prompt": f"<|audio|>{a.voice}: {text}<|eot_id|>", "max_tokens": min(3500, 600 + 30 * len(text)),
            "temperature": 0.6, "top_p": 0.9, "repeat_penalty": 1.1, "stop": ["<custom_token_2>"], "stream": True}
    t0, stamps = time.perf_counter(), []
    with _post(a.base + "/v1/completions", body, 300) as resp:
        for raw in resp:
            line = raw.decode().strip()
            if not line.startswith("data:") or line[5:].strip() == "[DONE]":
                continue
            piece = (json.loads(line[5:]).get("choices") or [{}])[0].get("text") or ""
            for n in re.findall(r"<custom_token_(\d+)>", piece):
                if int(n) >= 10:
                    stamps.append(time.perf_counter() - t0)
    n = len(stamps)
    rate = (n - 1) / (stamps[-1] - stamps[0]) if n > 1 else 0.0
    print(json.dumps({"audio_tokens": n, "audio_seconds": round(n // 7 * 2048 / 24000, 2),
                      "first_token_ms": round(stamps[0] * 1000, 1) if n else None,
                      "wall_ms": round((time.perf_counter() - t0) * 1000, 1),
                      "tokens_per_second": round(rate, 1), "token_realtime_factor": round(rate * 2048 / 24000 / 7, 3)}))


def _jsonl(path):
    try:
        return [json.loads(line) for line in open(path) if line.strip()]
    except FileNotFoundError:
        return []


def _p95(values):
    values = sorted(values)
    return values[min(len(values) - 1, int(len(values) * 0.95))] if values else None


def contended_intervals(context, own, tolerated, guard):
    """Intervals in which another lane of this proxy served a request.

    own lanes (the test's) and tolerated lanes (gte itself, small encoder traffic) do not count.
    Each interval is widened by guard seconds on both sides.
    """
    scrapes = [(r["t"], r["requests"]) for r in context if "requests" in r]
    out, seen = [], {}
    for (t0, a), (t1, b) in zip(scrapes, scrapes[1:]):
        busy = {m: b[m] - a.get(m, 0) for m in b if b[m] - a.get(m, 0) > 0 and m not in own and m not in tolerated}
        if busy:
            lo, hi = t0 - guard, t1 + guard
            if out and lo <= out[-1][1]:
                out[-1] = (out[-1][0], hi)
            else:
                out.append((lo, hi))
            for m, n in busy.items():
                seen[m] = seen.get(m, 0) + n
    return out, seen


def _inside(t, intervals):
    return any(lo <= t <= hi for lo, hi in intervals)


def cmd_baseline(a):
    """Phase b: is gte's own p95 steady enough, with nothing of this test running, to read B3 at all?"""
    d = a.dir
    meta = json.load(open(f"{d}/meta.json"))
    runs = [line.split("\t") for line in open(f"{d}/runs.tsv").read().splitlines() if line.strip()]
    probe, context = _jsonl(f"{d}/gte-probe.jsonl"), _jsonl(f"{d}/context.jsonl")
    contended, others = contended_intervals(context, {meta["speech_model"], meta["decode_model"]},
                                            set(meta["tolerated_lanes"]), a.guard)
    p95s, raw = [], []
    for label, start, end in ((r[0], float(r[1]), float(r[2])) for r in runs):
        if not label.startswith("base:"):
            continue
        window = [p for p in probe if start <= p["t"] <= end]
        clean = [p["ms"] for p in window if "ms" in p and not _inside(p["t"], contended)]
        raw.append(_p95([p["ms"] for p in window if "ms" in p]))
        if len(clean) >= a.min_window:
            p95s.append(_p95(clean))
    out = {"window_p95s_clean_ms": p95s, "window_p95s_unfiltered_ms": raw, "other_lane_requests": others,
           "contended_seconds": round(sum(hi - lo for lo, hi in contended), 1),
           "probe_errors": sum(1 for p in probe if "err" in p)}
    if len(p95s) >= 2:
        out["spread"] = round(max(p95s) / min(p95s), 3)
        out["b3_readable"] = out["spread"] <= 1.2 and out["probe_errors"] == 0
    else:
        out["b3_readable"] = False
    json.dump(out, open(f"{d}/baseline.json", "w"), indent=1)
    print(json.dumps(out, indent=1))


def cmd_verdict(a):
    d = a.dir
    meta = json.load(open(f"{d}/meta.json"))
    runs = [line.split("\t") for line in open(f"{d}/runs.tsv").read().splitlines() if line.strip()]
    windows = {}
    for label, start, end in ((r[0], float(r[1]), float(r[2])) for r in runs):
        windows.setdefault(label.split(":")[0], []).append((start, end, label))
    b1 = [r for r in _jsonl(f"{d}/b1.jsonl") if "run" in r]
    b2 = [r for r in _jsonl(f"{d}/b2.jsonl") if "run" in r]
    probe = _jsonl(f"{d}/gte-probe.jsonl")
    context = _jsonl(f"{d}/context.jsonl")
    own = {meta["speech_model"], meta["decode_model"]}
    tolerated = set(meta["tolerated_lanes"])
    contended, others = contended_intervals(context, own, tolerated, a.guard)

    v = {"row": "gfx906-tts-stream-2026-12-01", "proxy_image": meta.get("proxy_image"), "lanes": sorted(own)}
    # B1
    if b1:
        v["b1_first_audio_p50_ms"] = statistics.median(r["first_audio_ms"] for r in b1)
        v["b1_runs"] = len(b1)
        v["b1_pass"] = len(b1) >= 20 and v["b1_first_audio_p50_ms"] <= 800
    # B2: as written, every run counts
    if b2:
        v["b2_realtime_factors"] = [r["realtime_factor"] for r in b2]
        v["b2_realtime_factor_median"] = statistics.median(v["b2_realtime_factors"])
        v["b2_underruns_client"] = sum(r["underruns"] for r in b2)
        v["b2_underruns_server"] = sum(int(r.get("server", {}).get("underruns", 0)) for r in b2)
        v["b2_passage_audio_seconds_min"] = min(r["audio_seconds"] for r in b2)
        v["b2_valid"] = len(b2) >= 3 and v["b2_passage_audio_seconds_min"] >= 60
        v["b2_pass"] = (v["b2_realtime_factor_median"] >= 1.2 and v["b2_underruns_client"] == 0
                        and v["b2_underruns_server"] == 0)
        v["b2_runs_overlapping_other_traffic"] = [label for s, e, label in windows.get("on", [])
                                                  if any(lo <= e and s <= hi for lo, hi in contended)]
    # B3: clean samples only, speech on against speech off around it
    def samples(kind, clean):
        out = []
        for s, e, _ in windows.get(kind, []):
            out.append([p for p in probe if s <= p["t"] <= e and (not clean or not _inside(p["t"], contended))])
        return out
    off, on, control = samples("off", True), samples("on", True), samples("control", True)

    def flat(groups):
        return [p for g in groups for p in g]

    def ms(ps):
        return [p["ms"] for p in ps if "ms" in p]

    off_p95s = [_p95(ms(g)) for g in off if len(ms(g)) >= a.min_window]
    v["b3_clean_samples"] = {"off": len(flat(off)), "on": len(flat(on)), "control": len(flat(control))}
    v["b3_probe_errors_clean"] = sum(1 for p in flat(off) + flat(on) if "err" in p)
    v["b3_off_p95_ms"], v["b3_on_p95_ms"] = _p95(ms(flat(off))), _p95(ms(flat(on)))
    v["b3_control_p95_ms"] = _p95(ms(flat(control)))
    v["b3_off_window_p95s_ms"] = off_p95s
    v["b3_unfiltered_p95_ms"] = {k: _p95(ms(flat(samples(k, False)))) for k in ("off", "on", "control")}
    v["b3_other_lane_requests"] = others
    v["b3_contended_seconds"] = round(sum(hi - lo for lo, hi in contended), 1)
    stable = len(off_p95s) >= 2 and max(off_p95s) <= 1.2 * min(off_p95s)
    v["b3_baseline_stable"] = stable
    v["b3_valid"] = (stable and len(flat(off)) >= a.min_off and len(flat(on)) >= a.min_on
                     and v["b3_probe_errors_clean"] == 0)
    if v["b3_off_p95_ms"] and v["b3_on_p95_ms"]:
        v["b3_ratio"] = round(v["b3_on_p95_ms"] / v["b3_off_p95_ms"], 3)
        v["b3_pass"] = v["b3_ratio"] <= 1.2
        if v["b3_control_p95_ms"]:
            v["b3_control_ratio"] = round(v["b3_control_p95_ms"] / v["b3_off_p95_ms"], 3)
    # B4
    queues = [r["queues"] for r in context if r.get("queues") is not None]
    if queues:
        v["b4_queues_max"], v["b4_queues_min"] = max(queues), min(queues)
        v["b4_oversubscribed_new_lines"] = meta["oversubscribed_after"] - meta["oversubscribed_before"]
        v["b4_pass"] = v["b4_queues_max"] <= 24 and v["b4_oversubscribed_new_lines"] == 0
        v["b4_queue_count_changed"] = v["b4_queues_max"] != v["b4_queues_min"]
    loads = [r["load1"] for r in context if r.get("load1") is not None]
    if loads:
        # The decoder runs on this node's CPU, beside whatever else the node is doing.
        v["node_load1_max"], v["node_load1_median"] = max(loads), statistics.median(loads)
    bars = [v.get(k) for k in ("b1_pass", "b2_pass", "b3_pass", "b4_pass")]
    valid = v.get("b2_valid") and v.get("b3_valid") and not v.get("b4_queue_count_changed")
    v["verdict"] = "skip (validity)" if not valid else ("pass" if all(bars) else "fail")
    json.dump(v, open(f"{d}/verdict.json", "w"), indent=1)
    print(json.dumps(v, indent=1))


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("probe")
    s.add_argument("--base", required=True)
    s.add_argument("--model", required=True)
    s.add_argument("--out", required=True)
    s.add_argument("--period", type=float, default=0.5)
    s.add_argument("--seconds", type=float, default=0)
    s.set_defaults(fn=cmd_probe)
    s = sub.add_parser("context")
    s.add_argument("--proxy", required=True)
    s.add_argument("--out", required=True)
    s.add_argument("--scrape", type=float, default=5)
    s.set_defaults(fn=cmd_context)
    s = sub.add_parser("tokens")
    s.add_argument("--base", required=True)
    s.add_argument("--model", required=True)
    s.add_argument("--voice", default="leo")
    s.add_argument("--text-file", required=True)
    s.set_defaults(fn=cmd_tokens)
    s = sub.add_parser("baseline")
    s.add_argument("dir")
    s.add_argument("--guard", type=float, default=5)
    s.add_argument("--min-window", type=int, default=40)
    s.set_defaults(fn=cmd_baseline)
    s = sub.add_parser("verdict")
    s.add_argument("dir")
    s.add_argument("--guard", type=float, default=5, help="seconds added on both sides of a contended interval")
    s.add_argument("--min-off", type=int, default=200)
    s.add_argument("--min-on", type=int, default=150)
    s.add_argument("--min-window", type=int, default=40, help="clean samples an off window needs to count for stability")
    s.set_defaults(fn=cmd_verdict)
    a = p.parse_args()
    a.fn(a)


if __name__ == "__main__":
    main()
