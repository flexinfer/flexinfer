#!/usr/bin/env python3
"""Stdlib unit tests for compare.py: the --extra-body merge, reasoning
splitting, finish_reason capture, the verbatim score mode, and the shape of
every prompt set.

    python3 -m unittest discover -s eval/model-compare -p 'test_*.py'
"""
import glob
import http.server
import json
import os
import threading
import unittest

import compare

HERE = os.path.dirname(os.path.abspath(__file__))

# Keep the harness's per-item progress lines out of the test output.
compare.print = lambda *a, **k: None


def _sse(chunks, finish="stop", usage=7):
    """An OpenAI-style SSE stream: one delta per chunk, then finish + usage."""
    lines = []
    for delta in chunks:
        lines.append({"choices": [{"index": 0, "delta": delta}]})
    lines.append({"choices": [{"index": 0, "delta": {}, "finish_reason": finish}]})
    lines.append({"choices": [], "usage": {"completion_tokens": usage}})
    out = "".join("data: " + json.dumps(j) + "\n\n" for j in lines)
    return (out + "data: [DONE]\n\n").encode()


class FakeServer:
    """A one-thread HTTP server that records request bodies and answers each
    POST with the next canned SSE stream (the last one repeats)."""

    def __init__(self, streams):
        self.streams = list(streams)
        self.bodies = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):  # noqa: N802
                n = int(self.headers.get("Content-Length", "0"))
                outer.bodies.append(self.rfile.read(n))
                payload = outer.streams[min(len(outer.bodies), len(outer.streams)) - 1]
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def log_message(self, *args):
                pass

        self.httpd = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        self.url = "http://127.0.0.1:%d/v1/chat/completions" % self.httpd.server_port
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, *exc):
        self.httpd.shutdown()
        self.httpd.server_close()


MSGS = [{"role": "user", "content": "2+2?"}]


class ExtraBodyTest(unittest.TestCase):
    def test_no_extra_is_byte_identical_to_legacy_body(self):
        legacy = json.dumps(
            {
                "model": "m",
                "messages": MSGS,
                "max_tokens": 64,
                "temperature": 0,
                "stream": True,
                "stream_options": {"include_usage": True},
            }
        ).encode()
        self.assertEqual(compare.build_body("m", MSGS, 64), legacy)
        self.assertEqual(compare.build_body("m", MSGS, 64, None), legacy)
        self.assertEqual(compare.build_body("m", MSGS, 64, {}), legacy)

    def test_extra_merges_and_overrides(self):
        extra = {
            "chat_template_kwargs": {"enable_thinking": True},
            "reasoning_effort": "low",
            "temperature": 0.6,
            "top_p": 0.95,
        }
        body = json.loads(compare.build_body("m", MSGS, 64, extra))
        self.assertEqual(body["chat_template_kwargs"], {"enable_thinking": True})
        self.assertEqual(body["reasoning_effort"], "low")
        self.assertEqual(body["temperature"], 0.6)
        self.assertEqual(body["top_p"], 0.95)
        self.assertEqual(body["max_tokens"], 64)
        self.assertIs(body["stream"], True)
        self.assertEqual(body["stream_options"], {"include_usage": True})

    def test_parse_extra_body(self):
        self.assertIsNone(compare.parse_extra_body(None))
        self.assertEqual(
            compare.parse_extra_body('{"reasoning_effort":"high"}'),
            {"reasoning_effort": "high"},
        )
        for bad in (
            "[1]",
            '"x"',
            "{not json",
            '{"stream":false}',
            '{"model":"x"}',
            '{"max_tokens":9}',
            '{"messages":[]}',
            '{"stream_options":{}}',
        ):
            with self.assertRaises(ValueError, msg=bad):
                compare.parse_extra_body(bad)

    def test_quality_and_perf_requests_carry_extra(self):
        extra = {
            "chat_template_kwargs": {"enable_thinking": True},
            "reasoning_effort": "low",
        }
        stream = _sse([{"reasoning_content": "think"}, {"content": "4"}])
        items = [
            {
                "id": "q1",
                "category": "c",
                "prompt": "2+2?",
                "mode": "exact",
                "expect": ["4"],
            }
        ]
        with FakeServer([stream]) as srv:
            q = compare.run_quality(srv.url, "m", items, 128, 10, extra)
            perf = compare.run_perf(srv.url, "m", "go", 32, 2, 10, extra)
        self.assertTrue(q[0]["correct"])
        self.assertTrue(perf["ok"])
        # 1 quality + 1 warm + 2 perf requests.
        self.assertEqual(len(srv.bodies), 4)
        budgets = []
        for raw in srv.bodies:
            body = json.loads(raw)
            self.assertEqual(body["chat_template_kwargs"], {"enable_thinking": True})
            self.assertEqual(body["reasoning_effort"], "low")
            budgets.append(body["max_tokens"])
        self.assertEqual(budgets, [128, 16, 32, 32])

    def test_without_extra_the_wire_bytes_are_legacy(self):
        stream = _sse([{"content": "4"}])
        items = [
            {
                "id": "q1",
                "category": "c",
                "prompt": "2+2?",
                "mode": "exact",
                "expect": ["4"],
            }
        ]
        with FakeServer([stream]) as srv:
            compare.run_quality(srv.url, "m", items, 128, 10)
        legacy = json.dumps(
            {
                "model": "m",
                "messages": MSGS,
                "max_tokens": 128,
                "temperature": 0,
                "stream": True,
                "stream_options": {"include_usage": True},
            }
        ).encode()
        self.assertEqual(srv.bodies, [legacy])


class ReasoningTest(unittest.TestCase):
    def _run(self, chunks, finish="stop", expect="42"):
        items = [
            {
                "id": "r",
                "category": "c",
                "prompt": "?",
                "mode": "exact",
                "expect": [expect],
            }
        ]
        with FakeServer([_sse(chunks, finish=finish)]) as srv:
            return compare.run_quality(srv.url, "m", items, 64, 10)[0]

    def test_reasoning_content_field(self):
        r = self._run(
            [
                {"reasoning_content": "six "},
                {"reasoning_content": "sevens"},
                {"content": "42"},
            ]
        )
        self.assertTrue(r["correct"])
        self.assertEqual(r["answer"], "42")
        self.assertEqual(r["reasoning_chars"], len("six sevens"))
        self.assertEqual(r["finish_reason"], "stop")

    def test_reasoning_field(self):
        r = self._run([{"reasoning": "six sevens"}, {"content": " 42\n"}])
        self.assertTrue(r["correct"])
        self.assertEqual(r["answer"], "42")
        self.assertEqual(r["reasoning_chars"], len("six sevens"))

    def test_inline_think(self):
        r = self._run(
            [
                {"content": "<think>six "},
                {"content": "sevens</think>"},
                {"content": "\n\n42"},
            ]
        )
        self.assertTrue(r["correct"])
        self.assertEqual(r["answer"], "42")
        self.assertEqual(r["reasoning_chars"], len("six sevens"))

    def test_finish_reason_length(self):
        r = self._run([{"reasoning_content": "still going"}], finish="length")
        self.assertEqual(r["finish_reason"], "length")
        self.assertFalse(r["correct"])
        agg = compare.aggregate([r])
        self.assertEqual(agg["truncated_length"], 1)

    def test_final_answer_forms(self):
        fa = compare.final_answer
        self.assertEqual(fa("42", "long reasoning"), "42")
        self.assertEqual(fa("<think>a\nb</think>42", ""), "42")
        self.assertEqual(fa("<THINK>a</THINK> 42 ", None), "42")
        # Template opened <think> in the prompt: only the close tag is seen.
        self.assertEqual(fa("work it out</think>\n42", ""), "42")
        # Budget ran out inside an inline thought: the tail line is the fallback.
        self.assertEqual(fa("<think>step one\nstep two", ""), "step two")
        # Only separated reasoning, no content: tail of the reasoning.
        self.assertEqual(fa("", "first\nanswer: 42"), "answer: 42")
        self.assertEqual(fa("", ""), "")

    def test_split_answer_collects_all_reasoning(self):
        ans, reasoning = compare.split_answer("<think>inline</think>42", "separate")
        self.assertEqual(ans, "42")
        self.assertIn("separate", reasoning)
        self.assertIn("inline", reasoning)


class VerbatimScoreTest(unittest.TestCase):
    item = {"mode": "verbatim", "expect": ["[('a', -1), ('n', 6)] -4"]}

    def test_exact_text(self):
        self.assertTrue(compare.score(self.item, "[('a', -1), ('n', 6)] -4"))

    def test_fences_and_whitespace(self):
        self.assertTrue(compare.score(self.item, "```\n[('a', -1), ('n', 6)] -4\n```"))
        self.assertTrue(
            compare.score(self.item, "```text\n[('a', -1),  ('n', 6)] -4```")
        )
        self.assertTrue(compare.score(self.item, "`[('a', -1), ('n', 6)] -4`"))

    def test_punctuation_and_sign_matter(self):
        self.assertFalse(compare.score(self.item, "[('a', 1), ('n', 6)] -4"))
        self.assertFalse(compare.score(self.item, "[('a', -1), ('n', 6)] 4"))
        self.assertFalse(compare.score(self.item, '[("a", -1), ("n", 6)] -4'))
        self.assertFalse(compare.score(self.item, "Output: [('a', -1), ('n', 6)] -4"))

    def test_exact_mode_unchanged(self):
        item = {"mode": "exact", "expect": ["-4 1"]}
        self.assertTrue(compare.score(item, "-4 1"))
        self.assertTrue(compare.score(item, "4 1"))  # exact drops signs, as before


class PromptSetsTest(unittest.TestCase):
    def test_every_set_is_well_formed(self):
        paths = sorted(glob.glob(os.path.join(HERE, "prompts*.json")))
        self.assertGreaterEqual(len(paths), 6)
        for path in paths:
            with open(path) as f:
                ds = json.load(f)
            self.assertIn("perf_prompt", ds, path)
            ids = [it["id"] for it in ds["items"]]
            self.assertEqual(len(ids), len(set(ids)), path)
            for it in ds["items"]:
                for key in ("id", "category", "prompt", "mode", "expect"):
                    self.assertIn(key, it, f"{path}:{it.get('id')}")
                self.assertIn(it["mode"], ("contains", "all", "exact", "verbatim"))
                self.assertTrue(it["expect"], f"{path}:{it['id']}")

    HARD_SETS = (
        "prompts-code-hard.json",
        "prompts-math-hard.json",
        "prompts-code-hard-2.json",
        "prompts-math-hard-2.json",
    )

    def test_new_sets_have_slugs_and_size(self):
        for name in self.HARD_SETS:
            with open(os.path.join(HERE, name)) as f:
                ds = json.load(f)
            self.assertGreaterEqual(len(ds["items"]), 28, name)
            for it in ds["items"]:
                self.assertTrue(it.get("slug"), f"{name}:{it['id']}")

    def test_held_out_sets_share_nothing_with_first_sets(self):
        def load(name):
            with open(os.path.join(HERE, name)) as f:
                return json.load(f)["items"]

        for first, second in (
            ("prompts-code-hard.json", "prompts-code-hard-2.json"),
            ("prompts-math-hard.json", "prompts-math-hard-2.json"),
        ):
            a, b = load(first), load(second)
            for key in ("id", "slug", "prompt"):
                shared = {it[key] for it in a} & {it[key] for it in b}
                self.assertFalse(shared, f"{first} and {second} share {key}s")


if __name__ == "__main__":
    unittest.main()
