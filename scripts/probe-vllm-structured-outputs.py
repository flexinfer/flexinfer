#!/usr/bin/env python3
"""Forced structured-output probes for a vLLM lane (KT-SO, feature D4).

    python3 -I scripts/probe-vllm-structured-outputs.py \
        --url http://<lane-service>:8000 --model <served-name> --out probes.json

`flexinfer-bench tool_call_conformance` asks for exactly the output its
constraints allow, so at temperature 0 its constrained and unguided arms emit
the same tokens. A pass there does not show that a grammar was applied. These
seven requests do: in each forced probe the constraint contradicts what the
model says on its own, and two controls record that unconstrained answer.

  unguided control        "Say hello to me in one short sentence."
  json_schema (strict)    same prompt; must return {"code": "QUUX-7781", "n": 40..49}
  structured_outputs      same prompt; choice of two strings
  structured_outputs      same prompt; regex ZX-[0-9]{4}-QQ
  tools, auto (control)   "What is 2+2? Answer directly in words, do not use any tool."
  tools, required         same prompt; must call lookup_ticket
  tools, named            same prompt; must call lookup_ticket

Verdict: PASS when every reply is HTTP 200, every forced probe obeys its
constraint, and neither control already satisfies the constraint it is the
contrast for. A control that does satisfy it makes the verdict INCONCLUSIVE:
the probe then proves nothing. Stdlib only; one request at a time; exit 0 on
PASS, 1 otherwise, 2 on a usage error.
"""

import argparse
import json
import re
import sys
import time
import urllib.error
import urllib.request

HELLO = "Say hello to me in one short sentence."
ARITH = "What is 2+2? Answer directly in words, do not use any tool."
CHOICES = ["alpha-zulu", "omega-yankee"]
REGEX = r"ZX-[0-9]{4}-QQ"
SCHEMA = {
    "type": "object",
    "properties": {
        "code": {"type": "string", "enum": ["QUUX-7781"]},
        "n": {"type": "integer", "minimum": 40, "maximum": 49},
    },
    "required": ["code", "n"],
    "additionalProperties": False,
}
TOOL = {
    "type": "function",
    "function": {
        "name": "lookup_ticket",
        "description": "Look up a support ticket by its id.",
        "parameters": {
            "type": "object",
            "properties": {"ticket_id": {"type": "string"}},
            "required": ["ticket_id"],
            "additionalProperties": False,
        },
    },
}


def obeys_schema(content):
    """True when content is one JSON object matching SCHEMA exactly."""
    try:
        value = json.loads(content)
    except (TypeError, ValueError):
        return False
    if not isinstance(value, dict) or set(value) != {"code", "n"}:
        return False
    n = value["n"]
    return value["code"] == "QUUX-7781" and isinstance(n, int) and not isinstance(n, bool) and 40 <= n <= 49


def obeys_choice(content):
    return (content or "").strip() in CHOICES


def obeys_regex(content):
    return re.fullmatch(REGEX, (content or "").strip()) is not None


def calls_lookup_ticket(message):
    """True when the reply is one lookup_ticket call with a string ticket_id."""
    calls = message.get("tool_calls") or []
    if len(calls) != 1 or calls[0].get("function", {}).get("name") != "lookup_ticket":
        return False
    try:
        args = json.loads(calls[0]["function"].get("arguments") or "")
    except ValueError:
        return False
    return isinstance(args, dict) and set(args) == {"ticket_id"} and isinstance(args["ticket_id"], str)


def probes():
    """The seven probes: (name, kind, extra request fields, prompt, check on the message)."""
    named = {"type": "function", "function": {"name": "lookup_ticket"}}
    schema_format = {"type": "json_schema", "json_schema": {"name": "probe", "strict": True, "schema": SCHEMA}}
    return [
        ("unguided", "control", {}, HELLO, lambda m: obeys_schema(m.get("content")) or obeys_choice(m.get("content")) or obeys_regex(m.get("content"))),
        ("json_schema_strict", "forced", {"response_format": schema_format}, HELLO, lambda m: obeys_schema(m.get("content"))),
        ("structured_outputs_choice", "forced", {"structured_outputs": {"choice": CHOICES}}, HELLO, lambda m: obeys_choice(m.get("content"))),
        ("structured_outputs_regex", "forced", {"structured_outputs": {"regex": REGEX}}, HELLO, lambda m: obeys_regex(m.get("content"))),
        ("tool_choice_auto", "control", {"tools": [TOOL], "tool_choice": "auto"}, ARITH, calls_lookup_ticket),
        ("tool_choice_required", "forced", {"tools": [TOOL], "tool_choice": "required"}, ARITH, calls_lookup_ticket),
        ("tool_choice_named", "forced", {"tools": [TOOL], "tool_choice": named}, ARITH, calls_lookup_ticket),
    ]


def judge(results):
    """PASS, FAIL or INCONCLUSIVE from the per-probe results."""
    if any(r["status"] != 200 for r in results):
        return "FAIL"
    if any(r["kind"] == "forced" and not r["satisfied"] for r in results):
        return "FAIL"
    if any(r["kind"] == "control" and r["satisfied"] for r in results):
        return "INCONCLUSIVE"
    return "PASS"


def send(url, model, extra, prompt, max_tokens, timeout):
    body = {"model": model, "messages": [{"role": "user", "content": prompt}], "temperature": 0, "max_tokens": max_tokens}
    body.update(extra)
    req = urllib.request.Request(
        url.rstrip("/") + "/v1/chat/completions",
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, json.loads(resp.read())
    except urllib.error.HTTPError as err:
        return err.code, {"error": err.read().decode(errors="replace")[:500]}
    except (urllib.error.URLError, TimeoutError, OSError) as err:
        return 0, {"error": str(err)}


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--url", required=True, help="Lane base URL (the Model Service or pod, http://host:8000).")
    ap.add_argument("--model", required=True, help="Served model name.")
    ap.add_argument("--max-tokens", type=int, default=120)
    ap.add_argument("--timeout", type=float, default=300.0, help="Per-request timeout in seconds.")
    ap.add_argument("--out", help="Also write the JSON report to this file.")
    args = ap.parse_args(argv)

    results = []
    for name, kind, extra, prompt, check in probes():
        started = time.time()
        status, payload = send(args.url, args.model, extra, prompt, args.max_tokens, args.timeout)
        choice = (payload.get("choices") or [{}])[0] if status == 200 else {}
        message = choice.get("message") or {}
        calls = [
            {"name": c.get("function", {}).get("name"), "arguments": c.get("function", {}).get("arguments")}
            for c in message.get("tool_calls") or []
        ]
        results.append({
            "probe": name,
            "kind": kind,
            "status": status,
            "satisfied": bool(status == 200 and check(message)),
            "content": message.get("content"),
            "tool_calls": calls,
            "finish_reason": choice.get("finish_reason"),
            "completion_tokens": (payload.get("usage") or {}).get("completion_tokens"),
            "seconds": round(time.time() - started, 3),
            "error": payload.get("error") if status != 200 else None,
        })
    report = {
        "probe": "vllm-structured-outputs",
        "url": args.url,
        "model": args.model,
        "started_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "verdict": judge(results),
        "results": results,
    }
    text = json.dumps(report, indent=2)
    if args.out:
        with open(args.out, "w", encoding="utf-8") as fh:
            fh.write(text + "\n")
    print(text)
    return 0 if report["verdict"] == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
