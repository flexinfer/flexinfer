#!/usr/bin/env python3
"""KT-EMBED-WINDOW: the retrieval input contract on the Radeon VII embedding lanes.

Matrix row `gfx906-embed-window-2026-12-01` in `.loom/60-validation-matrix.md`;
its bars were written before any run. Feature: `docs/specs/proxy-api.md`
("Retrieval input window"), `internal/proxy/input_window.go`.

Run from `cblevins-radeonvii`, where the lane Services and the proxy's
ClusterIP answer. Standard library only: `python3 -I kt-embed-window.py`.

  --target lanes   Phase 1, before the proxy carries the change. Against each
                   lane Service: the engine's own boundary (limit accepted,
                   limit + 1 refused), what it answers to an over-window input
                   alone and inside a batch (the "before"), and the truncation
                   method itself: the cut the proxy makes (head of the lane's
                   tokenization, closed by its closing special tokens, sent as
                   a token array) against client-side truncation.
  --target proxy   Phase 2, through flexinfer-proxy on a build with the change.
                   B1 no 5xx on over-window and mixed batches; B2 each refusal
                   is 400 input_too_long naming the planted index and the
                   lane's limit, equal to the descriptor's; B3 with truncate,
                   cosine >= 0.98 per cut item against client-side truncation
                   and >= 0.9999 for the items that fit.

Client-side truncation is the longest whitespace-word prefix whose /tokenize
count fits the limit: what a careful consumer does today.

The inputs are synthetic English sentences; nothing here is anyone's data.
A lane that does not answer /health is skipped and reported as such.

Shared context. A `--pooling last` lane with no `parallel` (gte today) runs
its four slots over one KV pool: inputs in flight together must fit the
context together, or llama-server fails every one of them, other callers'
included, with HTTP 500 "Context size has been exceeded." (phase 1,
2026-12-01). On such a lane this script sends no input near the limit, the
proxy refuses `truncate`, and B3 stays open until the lane has a context per
slot; `--per-slot NAME` says a lane has been fixed.
"""

import argparse
import json
import math
import random
import sys
import time
import urllib.error
import urllib.request

LANES = {
    # name: (lane Service, max_input_tokens on the descriptor, slots share one context)
    "bge-large-radeonvii": ("http://10.43.47.6:8000", 512, False),
    "gte-qwen2-1p5b-radeonvii": ("http://10.43.153.107:8000", 1023, True),
    "qwen3-embedding-4b-radeonvii": ("http://10.43.227.159:8000", 4095, False),
}
PROXY = "http://10.43.49.107"

COS_CUT = 0.98
COS_SAME = 0.9999

SUBJECTS = [
    "The harbour pilot",
    "A retired cartographer",
    "The night baker",
    "Our village librarian",
    "A travelling tinsmith",
    "The lighthouse keeper",
    "An apprentice glassblower",
    "The ferry captain",
]
VERBS = [
    "catalogued",
    "repaired",
    "measured",
    "described",
    "carried",
    "sketched",
    "weighed",
    "counted",
]
OBJECTS = [
    "seven copper kettles",
    "the tide tables for March",
    "a crate of winter pears",
    "the old survey maps",
    "three bolts of sailcloth",
    "a ledger of grain prices",
    "the clock in the square",
    "a basket of river stones",
]
PLACES = [
    "beside the mill pond",
    "on the northern quay",
    "under the market arcade",
    "at the edge of the orchard",
    "behind the chandlery",
    "near the stone bridge",
    "in the loft above the stables",
    "along the canal path",
]
TAILS = [
    "before the rain arrived",
    "while the bells were ringing",
    "long after the lamps were lit",
    "as the fog rolled in",
    "without saying a word",
    "and wrote it down twice",
    "for the second time that week",
    "though nobody had asked",
]


def sentence(rng):
    return "%s %s %s %s %s." % (
        rng.choice(SUBJECTS),
        rng.choice(VERBS),
        rng.choice(OBJECTS),
        rng.choice(PLACES),
        rng.choice(TAILS),
    )


def http(method, url, body=None, timeout=300):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(
        url, data=data, method=method, headers={"Content-Type": "application/json"}
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as err:
        return err.code, dict(err.headers), err.read()
    except Exception as err:  # connection refused, timeout
        return 0, {}, str(err).encode()


def as_json(raw):
    try:
        return json.loads(raw)
    except Exception:
        return {"raw": raw[:300].decode("utf-8", "replace")}


def cosine(a, b):
    dot = sum(x * y for x, y in zip(a, b))
    return dot / math.sqrt(sum(x * x for x in a) * sum(y * y for y in b))


class Lane:
    def __init__(self, name, base, limit, shared):
        self.name, self.base, self.limit = name, base.rstrip("/"), limit
        self.shared = shared
        self._suffix = None

    def healthy(self):
        status, _, _ = http("GET", self.base + "/health", timeout=10)
        return status == 200

    def tokens(self, text, special=True):
        status, _, raw = http(
            "POST", self.base + "/tokenize", {"content": text, "add_special": special}
        )
        if status != 200:
            raise RuntimeError("tokenize on %s: HTTP %s" % (self.name, status))
        return json.loads(raw)["tokens"]

    def suffix(self):
        """The special tokens this tokenizer closes every input with."""
        if self._suffix is None:
            full, bare = self.tokens("a", True), self.tokens("a", False)
            self._suffix = []
            for at in range(len(full) - len(bare) + 1):
                if full[at : at + len(bare)] == bare:
                    self._suffix = full[at + len(bare) :]
                    break
        return self._suffix

    def text_of(self, rng, target):
        """A text of exactly target tokens, special tokens included."""
        words = []
        while len(self.tokens(" ".join(words))) < target:
            words.extend(sentence(rng).split())
        while len(self.tokens(" ".join(words))) > target:
            words.pop()
        n = len(self.tokens(" ".join(words)))
        for filler in ("and", "the", "of", "a", "in"):
            while n < target and len(self.tokens(" ".join(words + [filler]))) == n + 1:
                words.append(filler)
                n += 1
        if n != target:
            raise RuntimeError(
                "no text of exactly %d tokens on %s (got %d)" % (target, self.name, n)
            )
        return " ".join(words)

    def client_truncate(self, text):
        """Longest whitespace-word prefix that fits the limit."""
        words = text.split()
        lo, hi = 1, len(words)
        while lo < hi:
            mid = (lo + hi + 1) // 2
            if len(self.tokens(" ".join(words[:mid]))) <= self.limit:
                lo = mid
            else:
                hi = mid - 1
        return " ".join(words[:lo])

    def proxy_cut(self, text):
        """The cut internal/proxy/input_window.go makes, as a token array."""
        full, suffix = self.tokens(text), self.suffix()
        if len(full) <= self.limit:
            return text
        if suffix and len(suffix) < self.limit and full[-len(suffix) :] == suffix:
            return full[: self.limit - len(suffix)] + suffix
        return full[: self.limit]


def embed(base, model, inputs, extra=None):
    body = {"model": model, "input": inputs}
    body.update(extra or {})
    status, headers, raw = http("POST", base + "/v1/embeddings", body)
    parsed = as_json(raw)
    vectors = None
    if status == 200:
        vectors = [
            d["embedding"] for d in sorted(parsed["data"], key=lambda d: d["index"])
        ]
    return status, headers, parsed, vectors


def mixed_batch(lane, rng):
    """Eight inputs, two of them over the window at indices 2 and 5.

    On a shared context the inputs that fit stay small, so the batch cannot
    fill the pool while a live caller's input is in flight.
    """
    limit = lane.limit
    half, full, quarter = limit // 2, limit, max(8, limit // 4)
    if lane.shared:
        half, full, quarter = limit // 16, limit // 8, limit // 16
    batch = [
        sentence(rng),
        lane.text_of(rng, half),
        lane.text_of(rng, limit + max(8, limit // 10)),
        sentence(rng) + " " + sentence(rng),
        lane.text_of(rng, full),
        lane.text_of(rng, limit + limit // 2),
        lane.text_of(rng, quarter),
        sentence(rng),
    ]
    return batch, [2, 5]


def run_lanes(lane, rng, out):
    """Phase 1: the engine alone."""
    checks = out["checks"]
    limit = lane.limit
    if lane.shared:
        # A near-limit input on a shared context can fail a live caller.
        over_limit = lane.text_of(rng, limit + 1)
        s_over, _, body_over, _ = embed(lane.base, lane.name, over_limit)
        checks["boundary"] = {
            "tokens_over": len(lane.tokens(over_limit)),
            "status_over": s_over,
            "engine_message": (body_over.get("error") or {}).get("message"),
            "note": "the limit itself is not sent: shared context",
            "pass": s_over == 400,
        }
        checks["truncation_method"] = {
            "skipped": "shared context: two cut inputs cannot be held at once",
            "pass": False,
        }
        return

    at_limit, over_limit = lane.text_of(rng, limit), lane.text_of(rng, limit + 1)
    n_at, n_over = len(lane.tokens(at_limit)), len(lane.tokens(over_limit))
    s_at, _, _, _ = embed(lane.base, lane.name, at_limit)
    s_over, _, body_over, _ = embed(lane.base, lane.name, over_limit)
    checks["boundary"] = {
        "tokens_at": n_at,
        "status_at": s_at,
        "tokens_over": n_over,
        "status_over": s_over,
        "engine_message": (body_over.get("error") or {}).get("message"),
        "pass": n_at == limit
        and n_over == limit + 1
        and s_at == 200
        and s_over in (400, 500),
    }

    batch, planted = mixed_batch(lane, rng)
    s_mixed, _, body_mixed, _ = embed(lane.base, lane.name, batch)
    checks["before_mixed_batch"] = {
        "status": s_mixed,
        "engine_message": (body_mixed.get("error") or {}).get("message"),
        "note": "the engine's own answer; 5xx here is what the proxy change removes",
    }

    cut_batch = [lane.proxy_cut(text) for text in batch]
    s_cut, _, body_cut, v_cut = embed(lane.base, lane.name, cut_batch)
    s_client, _, _, v_client = embed(
        lane.base, lane.name, [lane.client_truncate(batch[i]) for i in planted]
    )
    fitting = [i for i in range(len(batch)) if i not in planted]
    s_solo, _, _, v_solo = embed(lane.base, lane.name, [batch[i] for i in fitting])
    result = {"status_cut": s_cut, "status_client": s_client, "status_solo": s_solo}
    if s_cut == 200 and s_client == 200 and s_solo == 200:
        result["cut_tokens"] = [len(cut_batch[i]) for i in planted]
        result["cos_cut_vs_client"] = [
            round(cosine(v_cut[i], v_client[k]), 6) for k, i in enumerate(planted)
        ]
        result["cos_fitting_vs_solo"] = [
            round(cosine(v_cut[i], v_solo[k]), 6) for k, i in enumerate(fitting)
        ]
        result["pass"] = (
            min(result["cos_cut_vs_client"]) >= COS_CUT
            and min(result["cos_fitting_vs_solo"]) >= COS_SAME
            and all(n == limit for n in result["cut_tokens"])
        )
    else:
        result["error"] = (
            (body_cut.get("error") or body_cut)
            if s_cut != 200
            else "client or solo call failed"
        )
        result["pass"] = False
    checks["truncation_method"] = result


def run_proxy(lane, rng, out, proxy):
    """Phase 2: through flexinfer-proxy."""
    checks = out["checks"]
    limit = lane.limit
    statuses = []

    status, _, raw = http("GET", "%s/v1/models/%s" % (proxy, lane.name))
    descriptor = (as_json(raw).get("flexinfer") or {}) if status == 200 else {}
    truncates = descriptor.get("truncate") is True
    checks["descriptor"] = {
        "status": status,
        "max_input_tokens": descriptor.get("max_input_tokens"),
        "max_batch": descriptor.get("max_batch"),
        "truncate": descriptor.get("truncate"),
        "pass": descriptor.get("max_input_tokens") == limit
        and bool(descriptor.get("max_batch")),
    }

    def refusal(inputs, planted):
        status, _, body, _ = embed(proxy, lane.name, inputs)
        statuses.append(status)
        err = body.get("error") or {}
        window = (err.get("flexinfer") or {}).get("input_window") or {}
        want_tokens = [
            len(lane.tokens(inputs[i] if isinstance(inputs, list) else inputs))
            for i in planted
        ]
        return {
            "status": status,
            "code": err.get("code"),
            "param": err.get("param"),
            "index": window.get("index"),
            "tokens": window.get("tokens"),
            "max_input_tokens": window.get("max_input_tokens"),
            "over": window.get("over"),
            "pass": status == 400
            and err.get("code") == "input_too_long"
            and err.get("param")
            == ("input[%d]" % planted[0] if isinstance(inputs, list) else "input")
            and window.get("index") == planted[0]
            and window.get("max_input_tokens") == limit
            and window.get("over")
            == [{"index": i, "tokens": n} for i, n in zip(planted, want_tokens)],
        }

    over = lane.text_of(rng, limit + 1)
    checks["refuse_single_limit_plus_1"] = refusal(over, [0])
    checks["refuse_single_double"] = refusal([lane.text_of(rng, 2 * limit)], [0])
    batch, planted = mixed_batch(lane, rng)
    checks["refuse_mixed_batch"] = refusal(batch, planted)

    if not truncates:
        # The lane's slots share one context: truncate is refused, typed, and
        # no input near the limit is sent. B3 is open on this lane.
        s_cut, _, body_cut, _ = embed(proxy, lane.name, batch, {"truncate": True})
        statuses.append(s_cut)
        code = (body_cut.get("error") or {}).get("code")
        checks["truncate"] = {
            "status": s_cut,
            "code": code,
            "typed_refusal": s_cut == 400 and code == "truncate_unsupported",
            "blocked": "no truncate on the descriptor (shared context); B3 needs a context per slot",
            "pass": False,
        }
        checks["no_5xx"] = {
            "statuses": statuses,
            "pass": all(0 < s < 500 for s in statuses),
        }
        return

    at_limit = lane.text_of(rng, limit)
    s_at, _, _, _ = embed(proxy, lane.name, at_limit)
    statuses.append(s_at)
    checks["accept_at_limit"] = {
        "status": s_at,
        "tokens": len(lane.tokens(at_limit)),
        "pass": s_at == 200,
    }

    s_cut, headers, body_cut, v_cut = embed(proxy, lane.name, batch, {"truncate": True})
    statuses.append(s_cut)
    s_client, _, _, v_client = embed(
        proxy, lane.name, [lane.client_truncate(batch[i]) for i in planted]
    )
    fitting = [i for i in range(len(batch)) if i not in planted]
    s_solo, _, _, v_solo = embed(proxy, lane.name, [batch[i] for i in fitting])
    statuses.extend([s_client, s_solo])
    truncated = {k.lower(): v for k, v in headers.items()}.get(
        "x-flexinfer-truncated-inputs"
    )
    result = {"status": s_cut, "truncated_header": truncated}
    if s_cut == 200 and s_client == 200 and s_solo == 200:
        result["cos_cut_vs_client"] = [
            round(cosine(v_cut[i], v_client[k]), 6) for k, i in enumerate(planted)
        ]
        result["cos_fitting_vs_solo"] = [
            round(cosine(v_cut[i], v_solo[k]), 6) for k, i in enumerate(fitting)
        ]
        result["pass"] = (
            truncated == str(len(planted))
            and min(result["cos_cut_vs_client"]) >= COS_CUT
            and min(result["cos_fitting_vs_solo"]) >= COS_SAME
        )
    else:
        result["error"] = body_cut.get("error") or body_cut
        result["pass"] = False
    checks["truncate"] = result

    s_single, headers, _, v_single = embed(proxy, lane.name, over, {"truncate": True})
    statuses.append(s_single)
    s_ref, _, _, v_ref = embed(proxy, lane.name, lane.client_truncate(over))
    statuses.append(s_ref)
    single = {"status": s_single}
    if s_single == 200 and s_ref == 200:
        single["cos_cut_vs_client"] = round(cosine(v_single[0], v_ref[0]), 6)
    single["pass"] = single.get("cos_cut_vs_client", 0) >= COS_CUT
    checks["truncate_single_string"] = single

    checks["no_5xx"] = {
        "statuses": statuses,
        "pass": all(0 < s < 500 for s in statuses),
    }


def main():
    ap = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    ap.add_argument("--target", choices=["lanes", "proxy"], required=True)
    ap.add_argument("--proxy", default=PROXY)
    ap.add_argument(
        "--lane",
        action="append",
        metavar="NAME=URL=LIMIT",
        help="override or add a lane; default: the three Radeon VII embedding lanes",
    )
    ap.add_argument("--only", action="append", help="run only this lane (repeatable)")
    ap.add_argument(
        "--per-slot",
        action="append",
        default=[],
        metavar="NAME",
        help="this lane now has a context per slot: send it near-limit inputs",
    )
    ap.add_argument("--seed", type=int, default=20261201)
    ap.add_argument("--out", default="kt-embed-window-results.json")
    args = ap.parse_args()

    lanes = dict(LANES)
    for spec in args.lane or []:
        name, url, limit = spec.split("=")
        lanes[name] = (url, int(limit), False)

    results = {
        "target": args.target,
        "seed": args.seed,
        "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "proxy": args.proxy if args.target == "proxy" else None,
        "lanes": {},
    }
    ok = True
    for name, (url, limit, shared) in lanes.items():
        if args.only and name not in args.only:
            continue
        lane = Lane(name, url, limit, shared and name not in args.per_slot)
        out = {"service": url, "max_input_tokens": limit, "checks": {}}
        results["lanes"][name] = out
        if not lane.healthy():
            out["skipped"] = "the lane Service does not answer /health (not loaded)"
            print("KT_ROW %s skipped: lane not serving" % name)
            ok = False
            continue
        rng = random.Random(args.seed)
        try:
            if args.target == "lanes":
                run_lanes(lane, rng, out)
            else:
                run_proxy(lane, rng, out, args.proxy.rstrip("/"))
        except Exception as err:
            out["error"] = repr(err)
        verdicts = {k: v["pass"] for k, v in out["checks"].items() if "pass" in v}
        out["pass"] = bool(verdicts) and all(verdicts.values()) and "error" not in out
        ok = ok and out["pass"]
        print(
            "KT_ROW %s %s %s"
            % (
                name,
                "pass" if out["pass"] else "FAIL",
                json.dumps(out["checks"], sort_keys=True),
            )
        )
    results["pass"] = ok
    with open(args.out, "w") as fh:
        json.dump(results, fh, indent=2, sort_keys=True)
    print("KT_VERDICT %s (%s)" % ("pass" if ok else "FAIL", args.out))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
