#!/usr/bin/env python3
"""kt-xtx-tenant.py — the measurements of KT-QWEN4-TENANT that no other tool makes.

Matrix row `xtx-qwen4-tenant-2026-12-14` in `.loom/60-validation-matrix.md`
compares two lanes for the 7900 XTX's always-on text tenant. Its quality bars
use `eval/model-compare/compare.py`, `scripts/context-needle-bench.py` and
`flexinfer-bench tool-call-conformance`; this script covers the rest, the same
way on vLLM and on llama.cpp:

  decode  streamed decode speed at given prompt lengths, three runs each
  pair    two requests at once, a long and a short prompt, each asking for a
          needle planted in its own prompt; both must recall it
  soak    N streams for M minutes, each request a needle recall, every reply
          saved

Chat goes through flexinfer-proxy by served name (--proxy), so it counts as
lane activity. Prompts are sized with the lane's own tokenizer at
--tokenize-url (the lane Service): vLLM's /tokenize answers {"count": n},
llama.cpp's {"tokens": [...]}; --tokenizer says which body to send.

Decode speed is measured from the stream: completion tokens after the first
content chunk over the time from that chunk to the last one. The token count
comes from the stream's usage block (stream_options.include_usage); a stream
without one falls back to counting content chunks and says so. Thinking is
left as each lane serves it; any reasoning text is recorded per request.

Stdlib only. Every request writes one JSON line to --out.
"""

from __future__ import annotations

import argparse
import json
import random
import sys
import threading
import time
import urllib.error
import urllib.request

FILLER_WORDS = (
    "ledger harbor copper orchard signal meadow lantern quarry beacon timber "
    "canal granite willow furnace compass thistle ember cobalt prairie anvil "
    "falcon garnet hollow juniper kettle lattice marble nectar oyster pewter"
).split()


# ---------------------------------------------------------------- prompts


def filler_line(rng: random.Random, i: int) -> str:
    words = " ".join(rng.choice(FILLER_WORDS) for _ in range(14))
    return f"Note {i}: {words}."


def filler_lines(seed: int, n: int) -> list[str]:
    rng = random.Random(seed)
    return [filler_line(rng, i) for i in range(n)]


def needle_text(label: str, value: str) -> str:
    return f"The access code for vault {label} is {value}."


def needle_value(seed: int) -> str:
    rng = random.Random(seed * 7919 + 17)
    return "".join(rng.choice("ABCDEFGHJKLMNPQRSTUVWXYZ23456789") for _ in range(8))


def assemble(
    lines: list[str], question: str, needle: str | None = None, depth: float = 0.5
) -> str:
    body = list(lines)
    if needle is not None:
        at = min(len(body), max(0, int(round(len(body) * depth))))
        body.insert(at, needle)
    return "Read the notes below.\n\n" + "\n".join(body) + "\n\n" + question


def fit_lines(count, target: int, make, hi: int = 64) -> tuple[int, int]:
    """Largest line count n with count(make(n)) <= target, by bisection.

    Returns (n, tokens). `count` maps text to a token count; `make` maps a line
    count to the text. Raises if even one line is over the target.
    """
    lo_n, lo_tok = 1, count(make(1))
    if lo_tok > target:
        raise ValueError(
            f"one line is already {lo_tok} tokens, over the target {target}"
        )
    while count(make(hi)) <= target:
        lo_n, hi = hi, hi * 2
    lo, high = lo_n, hi  # count(make(lo)) <= target < count(make(high))
    lo_tok = count(make(lo))
    while high - lo > 1:
        mid = (lo + high) // 2
        t = count(make(mid))
        if t <= target:
            lo, lo_tok = mid, t
        else:
            high = mid
    return lo, lo_tok


# ---------------------------------------------------------------- HTTP


def post_json(url: str, body: dict, timeout: float) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read())


def tokenize_body(kind: str, model: str, text: str) -> dict:
    if kind == "vllm":
        return {"model": model, "prompt": text, "add_special_tokens": False}
    if kind == "llamacpp":
        return {"content": text}
    raise ValueError(f"unknown tokenizer kind {kind!r}")


def token_count(resp: dict) -> int:
    if "count" in resp:
        return int(resp["count"])
    if "tokens" in resp:
        return len(resp["tokens"])
    raise ValueError(f"tokenize response has neither count nor tokens: {sorted(resp)}")


class Tokenizer:
    def __init__(self, url: str, kind: str, model: str, timeout: float = 120):
        self.url, self.kind, self.model, self.timeout = url, kind, model, timeout

    def __call__(self, text: str) -> int:
        return token_count(
            post_json(
                self.url, tokenize_body(self.kind, self.model, text), self.timeout
            )
        )


def parse_sse_line(line: bytes):
    """One SSE line to a decoded chunk, the string "[DONE]", or None."""
    s = line.decode("utf-8", "replace").strip()
    if not s.startswith("data:"):
        return None
    payload = s[len("data:") :].strip()
    if payload == "[DONE]":
        return "[DONE]"
    try:
        return json.loads(payload)
    except json.JSONDecodeError:
        return None


def decode_rate(completion_tokens: int | None, chunk_times: list[float]):
    """Tokens per second after the first content chunk, or None."""
    if not chunk_times or len(chunk_times) < 2:
        return None
    span = chunk_times[-1] - chunk_times[0]
    if span <= 0:
        return None
    n = completion_tokens if completion_tokens is not None else len(chunk_times)
    return (n - 1) / span if n > 1 else None


def stream_chat(
    proxy: str,
    model: str,
    prompt: str,
    max_tokens: int,
    timeout: float,
    clock=time.monotonic,
) -> dict:
    body = {
        "model": model,
        "messages": [{"role": "user", "content": prompt}],
        "max_tokens": max_tokens,
        "temperature": 0,
        "stream": True,
        "stream_options": {"include_usage": True},
    }
    req = urllib.request.Request(
        proxy.rstrip("/") + "/v1/chat/completions",
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    t0 = clock()
    rec = {"status": None, "error": None, "ttft_s": None, "total_s": None}
    content, reasoning, times = [], [], []
    usage, finish, served_by = None, None, None
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            rec["status"] = resp.status
            served_by = resp.headers.get("X-Flexinfer-Served-By")
            for raw in resp:
                chunk = parse_sse_line(raw)
                if chunk is None or chunk == "[DONE]":
                    continue
                if chunk.get("usage"):
                    usage = chunk["usage"]
                for choice in chunk.get("choices") or []:
                    delta = choice.get("delta") or {}
                    piece = delta.get("content")
                    rpiece = delta.get("reasoning_content") or delta.get("reasoning")
                    if rpiece:
                        reasoning.append(rpiece)
                    if piece:
                        if not times:
                            rec["ttft_s"] = clock() - t0
                        times.append(clock())
                        content.append(piece)
                    if choice.get("finish_reason"):
                        finish = choice["finish_reason"]
    except urllib.error.HTTPError as e:
        rec["status"] = e.code
        rec["error"] = e.read().decode("utf-8", "replace")[:400]
    except Exception as e:  # noqa: BLE001 - every failure is a recorded outcome
        rec["error"] = f"{type(e).__name__}: {e}"[:400]
    rec["total_s"] = clock() - t0
    ctoks = (usage or {}).get("completion_tokens")
    rec.update(
        {
            "served_by": served_by,
            "prompt_tokens": (usage or {}).get("prompt_tokens"),
            "completion_tokens": ctoks,
            "token_count_source": "usage" if ctoks is not None else "chunks",
            "content_chunks": len(times),
            "decode_tps": decode_rate(ctoks, times),
            "finish_reason": finish,
            "content": "".join(content),
            "reasoning_chars": len("".join(reasoning)),
        }
    )
    return rec


# ---------------------------------------------------------------- modes


class Out:
    def __init__(self, path: str):
        self.f = open(path, "a", encoding="utf-8")
        self.lock = threading.Lock()

    def write(self, rec: dict) -> None:
        rec = dict(rec, t_utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()))
        with self.lock:
            self.f.write(json.dumps(rec) + "\n")
            self.f.flush()


def parse_targets(raw: str) -> list[int]:
    out = []
    for part in raw.split(","):
        part = part.strip().lower()
        if part:
            out.append(
                int(float(part[:-1]) * 1000) if part.endswith("k") else int(part)
            )
    return out


DECODE_QUESTION = (
    "Write a detailed summary of the notes above in about 400 words, as plain prose."
)


def needle_prompt(tok, target: int, seed: int, depth: float, label: str):
    value = needle_value(seed)
    question = f"What is the access code for vault {label}? Reply with the code only."
    needle = needle_text(label, value)

    def make(n):
        return assemble(filler_lines(seed, n), question, needle, depth)

    n, tokens = fit_lines(tok, target, make)
    return make(n), tokens, value


def run_decode(a, tok, out: Out) -> int:
    for target in parse_targets(a.targets):

        def make(n, target=target):
            return assemble(filler_lines(target, n), DECODE_QUESTION)

        n, tokens = fit_lines(tok, target, make)
        prompt = make(n)
        for run in range(a.runs):
            rec = stream_chat(a.proxy, a.model, prompt, a.max_tokens, a.timeout)
            rec.update(
                mode="decode",
                model=a.model,
                target=target,
                tokenizer_tokens=tokens,
                run=run,
            )
            rec["content"] = rec["content"][:300]
            out.write(rec)
            print(
                f"decode {target:>7} run {run}: status {rec['status']} prompt {rec['prompt_tokens']} "
                f"out {rec['completion_tokens']} decode {rec['decode_tps'] and round(rec['decode_tps'], 2)} tok/s",
                file=sys.stderr,
            )
    return 0


def recall_ok(rec: dict, value: str) -> bool:
    return rec["status"] == 200 and value in (rec.get("content") or "")


def run_pair(a, tok, out: Out) -> int:
    long_t, short_t = parse_targets(a.targets)
    failures = 0
    for rep in range(a.runs):
        specs = [("long", long_t, 1000 + rep, "L"), ("short", short_t, 2000 + rep, "S")]
        built = [
            (name, *needle_prompt(tok, t, seed, 0.5, f"{label}{rep}"))
            for name, t, seed, label in specs
        ]
        results = {}

        def go(name, prompt, value):
            results[name] = (
                stream_chat(a.proxy, a.model, prompt, a.max_tokens, a.timeout),
                value,
            )

        threads = [
            threading.Thread(target=go, args=(name, prompt, value))
            for name, prompt, _, value in built
        ]
        for th in threads:
            th.start()
        for th in threads:
            th.join()
        for name, _, tokens, value in built:
            rec, _ = results[name]
            ok = recall_ok(rec, value)
            failures += 0 if ok else 1
            rec.update(
                mode="pair",
                model=a.model,
                rep=rep,
                part=name,
                tokenizer_tokens=tokens,
                needle=value,
                recalled=ok,
            )
            out.write(rec)
            print(
                f"pair {rep} {name}: status {rec['status']} recalled {ok} total {rec['total_s']:.1f}s",
                file=sys.stderr,
            )
    return 1 if failures else 0


def run_soak(a, tok, out: Out) -> int:
    streams = [parse_targets(s) for s in a.streams.split(";")]
    prompts = {}
    for si, targets in enumerate(streams):
        for k, target in enumerate(targets):
            prompts[(si, k)] = needle_prompt(
                tok, target, 5000 + 100 * si + k, (k % 5) / 4, f"S{si}T{k}"
            )
    deadline = time.monotonic() + a.minutes * 60
    counts = {"ok": 0, "fail": 0}
    lock = threading.Lock()

    def stream(si, targets):
        k = 0
        while time.monotonic() < deadline:
            prompt, tokens, value = prompts[(si, k % len(targets))]
            rec = stream_chat(a.proxy, a.model, prompt, a.max_tokens, a.timeout)
            ok = recall_ok(rec, value)
            rec.update(
                mode="soak",
                model=a.model,
                stream=si,
                target=targets[k % len(targets)],
                tokenizer_tokens=tokens,
                needle=value,
                recalled=ok,
            )
            out.write(rec)
            with lock:
                counts["ok" if ok else "fail"] += 1
            k += 1

    threads = [
        threading.Thread(target=stream, args=(si, t)) for si, t in enumerate(streams)
    ]
    for th in threads:
        th.start()
    for th in threads:
        th.join()
    print(f"soak: {counts['ok']} recalled, {counts['fail']} failed", file=sys.stderr)
    return 1 if counts["fail"] else 0


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    ap.add_argument("mode", choices=["decode", "pair", "soak"])
    ap.add_argument("--proxy", required=True, help="flexinfer-proxy base URL")
    ap.add_argument("--model", required=True, help="served model name")
    ap.add_argument(
        "--tokenize-url", required=True, help="the lane Service's /tokenize URL"
    )
    ap.add_argument("--tokenizer", required=True, choices=["vllm", "llamacpp"])
    ap.add_argument("--out", required=True, help="JSON lines, appended")
    ap.add_argument(
        "--targets",
        default="2k,16k,64k,120k",
        help="decode: prompt lengths; pair: LONG,SHORT (default for pair: 120k,16k)",
    )
    ap.add_argument("--runs", type=int, default=3)
    ap.add_argument(
        "--max-tokens",
        type=int,
        default=None,
        help="per request; default 256 for decode, 32 for pair and soak "
        "(raise it when the lane thinks, or the answer is cut off in the reasoning)",
    )
    ap.add_argument(
        "--streams",
        default="2k,16k,64k,120k;2k,16k",
        help="soak: one target list per stream, streams separated by ';'",
    )
    ap.add_argument("--minutes", type=float, default=30)
    ap.add_argument("--timeout", type=float, default=900)
    a = ap.parse_args(argv)
    if a.mode == "pair" and a.targets == ap.get_default("targets"):
        a.targets = "120k,16k"
    if a.max_tokens is None:
        a.max_tokens = 256 if a.mode == "decode" else 32
    tok = Tokenizer(a.tokenize_url, a.tokenizer, a.model)
    out = Out(a.out)
    try:
        return {"decode": run_decode, "pair": run_pair, "soak": run_soak}[a.mode](
            a, tok, out
        )
    finally:
        out.f.close()


if __name__ == "__main__":
    sys.exit(main())
