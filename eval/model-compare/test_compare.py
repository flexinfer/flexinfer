#!/usr/bin/env python3
"""Stdlib unit tests for compare.py: the --extra-body merge, reasoning
splitting, finish_reason capture, the verbatim, json and checks score modes,
per-item request fields, and the shape of every prompt set.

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


class ItemRequestTest(unittest.TestCase):
    """Per-item system prompt, max_tokens and response_format."""

    legacy_item = {"id": "q", "category": "c", "prompt": "2+2?", "mode": "exact",
                   "expect": ["4"]}

    def test_item_without_new_fields_is_the_legacy_request(self):
        for extra in (None, {}, {"top_p": 0.9}):
            msgs, budget, req_extra = compare.item_request(self.legacy_item, 128, extra)
            self.assertEqual(msgs, MSGS)
            self.assertEqual(budget, 128)
            self.assertIs(req_extra, extra)

    def test_item_fields_reach_the_wire(self):
        item = dict(self.legacy_item, system="Be brief.", max_tokens=256,
                    response_format={"type": "json_object"})
        extra = {"chat_template_kwargs": {"enable_thinking": False}}
        with FakeServer([_sse([{"content": "4"}])]) as srv:
            q = compare.run_quality(srv.url, "m", [item], 1024, 10, extra)
        body = json.loads(srv.bodies[0])
        self.assertEqual(body["messages"], [
            {"role": "system", "content": "Be brief."},
            {"role": "user", "content": "2+2?"}])
        self.assertEqual(body["max_tokens"], 256)
        self.assertEqual(body["response_format"], {"type": "json_object"})
        self.assertEqual(body["chat_template_kwargs"], {"enable_thinking": False})
        self.assertEqual(q[0]["max_tokens"], 256)
        self.assertNotIn("json_parse_error", q[0])

    def test_extra_body_wins_over_item_response_format(self):
        item = dict(self.legacy_item, response_format={"type": "json_object"})
        _, _, req_extra = compare.item_request(
            item, 64, {"response_format": {"type": "text"}})
        self.assertEqual(req_extra, {"response_format": {"type": "text"}})

    def test_legacy_result_keys_unchanged(self):
        with FakeServer([_sse([{"content": "4"}])]) as srv:
            q = compare.run_quality(srv.url, "m", [self.legacy_item], 64, 10)
        self.assertEqual(set(q[0]), {
            "id", "category", "correct", "latency_s", "ttft_s", "completion_tokens",
            "reasoning_tokens_approx", "reasoning_chars", "finish_reason", "answer",
            "error"})
        agg = compare.aggregate(q)
        self.assertNotIn("json_items", agg)
        self.assertEqual(agg["truncated_length_pct"], 0.0)


def _json_item(*checks):
    return {"id": "j", "category": "c", "prompt": "?", "mode": "json",
            "expect": list(checks)}


class JsonScoreTest(unittest.TestCase):
    item = _json_item(
        {"op": "keys", "value": ["place", "date", "amount", "tags", "ok", "note"]},
        {"op": "eq", "path": "place", "value": "Fennick Cross"},
        {"op": "eq", "path": "date", "value": "2027-03-02"},
        {"op": "num", "path": "amount", "value": 2350000},
        {"op": "set", "path": "tags", "value": ["Bridge", "budget"]},
        {"op": "eq", "path": "ok", "value": True},
        {"op": "eq", "path": "note", "value": None},
    )
    good = {"place": "fennick cross", "date": "2027-03-02", "amount": 2350000,
            "tags": ["budget", "bridge"], "ok": True, "note": None}

    def detail(self, doc):
        text = doc if isinstance(doc, str) else json.dumps(doc)
        return compare.score_detail(self.item, text)

    def test_hit(self):
        self.assertEqual(self.detail(self.good), (True, False))
        self.assertTrue(compare.score(self.item, json.dumps(self.good)))

    def test_fenced_json_is_parsed(self):
        self.assertEqual(
            self.detail("```json\n" + json.dumps(self.good) + "\n```"), (True, False))

    def test_parse_failure_is_reported(self):
        self.assertEqual(self.detail("Here it is: " + json.dumps(self.good)),
                         (False, True))
        self.assertEqual(self.detail(""), (False, True))
        self.assertEqual(self.detail("{'place': 'x'}"), (False, True))

    def test_each_wrong_field_misses(self):
        for key, bad in (("place", "Fennick"), ("date", "2027-03-04"),
                         ("amount", 2350001), ("tags", ["bridge"]), ("ok", 1),
                         ("ok", "true"), ("note", "")):
            doc = dict(self.good, **{key: bad})
            self.assertEqual(self.detail(doc), (False, False), key)
        extra_key = dict(self.good, summary="x")
        self.assertEqual(self.detail(extra_key), (False, False))
        missing = dict(self.good)
        del missing["note"]
        self.assertFalse(self.detail(missing)[0])

    def test_num_accepts_numeric_strings_and_tolerance(self):
        item = _json_item({"op": "num", "path": "a", "value": 54.0, "tol": 0.05})
        for ok in ('{"a": 54}', '{"a": 54.04}', '{"a": "54.0%"}', '{"a": "$54"}'):
            self.assertTrue(compare.score(item, ok), ok)
        for bad in ('{"a": 54.1}', '{"a": "about 54"}', '{"a": true}', '{"a": null}'):
            self.assertFalse(compare.score(item, bad), bad)
        exact = _json_item({"op": "num", "path": "a", "value": 1250})
        self.assertTrue(compare.score(exact, '{"a": "1,250"}'))
        self.assertFalse(compare.score(exact, '{"a": 1251}'))

    def test_paths_wildcards_and_lists(self):
        item = _json_item(
            {"op": "len", "path": "items", "value": 2},
            {"op": "set", "path": "items.*.owner", "value": ["Tove", "Brann"]},
            {"op": "eq", "path": "items.0.due", "value": "2027-06-18"},
            {"op": "eq", "path": "order", "value": ["INC-1", "INC-2"]},
            {"op": "in", "path": "label", "value": ["p1", "p2"]},
        )
        doc = {"items": [{"owner": "Tove", "due": "2027-06-18"},
                         {"owner": "brann", "due": None}],
               "order": ["INC-1", "INC-2"], "label": "p2"}
        self.assertTrue(compare.score(item, json.dumps(doc)))
        for mutate in (
            lambda d: d["items"].append({"owner": "Sela", "due": None}),
            lambda d: d["items"][1].pop("owner"),
            lambda d: d.update(order=["INC-2", "INC-1"]),
            lambda d: d.update(label="p3"),
            lambda d: d.update(items={"owner": "Tove"}),
        ):
            bad = json.loads(json.dumps(doc))
            mutate(bad)
            self.assertFalse(compare.score(item, json.dumps(bad)))

    def test_text_ops_on_a_field(self):
        item = _json_item(
            {"op": "contains", "path": "summary", "value": "footbridge"},
            {"op": "max_words", "path": "summary", "value": 5},
        )
        self.assertTrue(compare.score(item, '{"summary": "The Footbridge reopens."}'))
        self.assertFalse(compare.score(item, '{"summary": "The bridge reopens."}'))
        self.assertFalse(compare.score(
            item, '{"summary": "the footbridge will reopen in May"}'))
        self.assertFalse(compare.score(item, '{"summary": 5}'))

    def test_unknown_op_is_an_error(self):
        with self.assertRaises(ValueError):
            compare.score(_json_item({"op": "near", "value": 1}), "1")

    def test_run_quality_counts_parse_failures(self):
        streams = [_sse([{"content": '{"a": 1}'}]),
                   _sse([{"content": "Sure! {\"a\": 1}"}]),
                   _sse([{"content": "```json\n{\"a\": 2}\n```"}], finish="length")]
        items = [dict(_json_item({"op": "num", "path": "a", "value": 1}), id=f"j{i}")
                 for i in range(3)]
        with FakeServer(streams) as srv:
            q = compare.run_quality(srv.url, "m", items, 64, 10)
        self.assertEqual([r["correct"] for r in q], [True, False, False])
        self.assertEqual([r["json_parse_error"] for r in q], [False, True, False])
        agg = compare.aggregate(q)
        self.assertEqual(agg["json_items"], 3)
        self.assertEqual(agg["json_parse_failures"], 1)
        self.assertEqual(agg["truncated_length"], 1)
        self.assertEqual(agg["truncated_length_pct"], 33.3)

    def test_request_error_is_not_a_parse_failure(self):
        item = _json_item({"op": "num", "path": "a", "value": 1})
        q = compare.run_quality("http://127.0.0.1:9/none", "m", [item], 64, 2)
        self.assertIsNotNone(q[0]["error"])
        self.assertFalse(q[0]["json_parse_error"])


class ChecksScoreTest(unittest.TestCase):
    def item(self, *checks):
        return {"id": "t", "category": "c", "prompt": "?", "mode": "checks",
                "expect": list(checks)}

    def test_contains_and_not_contains(self):
        it = self.item({"op": "contains", "value": ["Marrow Lark", "18.2"]},
                       {"op": "not_contains", "value": "Pale Finch"})
        self.assertTrue(compare.score(it, "It was the marrow-lark; v4.18.2 runs."))
        self.assertFalse(compare.score(it, "It was the Marrow Lark."))
        self.assertFalse(compare.score(it, "Marrow Lark, not the Pale Finch, 4.18.2"))
        # Whole words only: 37 is not found inside 370.
        self.assertFalse(compare.score(self.item({"op": "contains", "value": "37"}),
                                       "peak 370"))

    def test_bullets(self):
        it = self.item({"op": "bullets", "value": 3})
        self.assertTrue(compare.score(it, "- a\n- b\n\n- c"))
        self.assertTrue(compare.score(it, "1. a\n2) b\n* c"))
        self.assertTrue(compare.score(it, "• a\n• b\n• c"))
        self.assertFalse(compare.score(it, "- a\n- b"))
        self.assertFalse(compare.score(it, "Digest:\n- a\n- b\n- c"))
        self.assertFalse(compare.score(it, "- a\n- b\n- c\n- d"))

    def test_max_words(self):
        it = self.item({"op": "max_words", "value": 3})
        self.assertTrue(compare.score(it, "one two three"))
        self.assertFalse(compare.score(it, "one two three four"))


class MarkdownTest(unittest.TestCase):
    def _out(self, quality):
        agg = compare.aggregate(quality)
        return {"base_url": "b", "dataset": "d", "max_tokens": 64, "extra_body": None,
                "models": {"m": {"quality": quality, "aggregate": agg,
                                 "perf": {"ok": False}}}}

    def _render(self, out):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "r.md")
            compare.write_markdown(out, path)
            with open(path) as f:
                return f.read()

    def test_cut_off_share_and_json_rows(self):
        base = {"category": "c", "latency_s": 1.0}
        legacy = [dict(base, id="a", correct=True, finish_reason="length"),
                  dict(base, id="b", correct=False, finish_reason="stop")]
        md = self._render(self._out(legacy))
        self.assertIn("| Cut off at max tokens | 1 |", md)
        self.assertIn("| Cut off share | 50.0% |", md)
        self.assertNotIn("JSON parse failures", md)
        js = [dict(r, json_parse_error=(r["id"] == "b")) for r in legacy]
        self.assertIn("| JSON parse failures | 1/2 |", self._render(self._out(js)))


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
                self.assertIn(it["mode"], compare.SCORE_MODES)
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
