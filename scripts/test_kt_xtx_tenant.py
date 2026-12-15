"""KT-QWEN4-TENANT driver: prompt sizing, stream timing and the three modes
against a fake lane that speaks both tokenizer dialects."""

import http.server
import importlib.util
import json
import tempfile
import threading
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "kttenant", Path(__file__).with_name("kt-xtx-tenant.py")
)
kt = importlib.util.module_from_spec(spec)
spec.loader.exec_module(kt)


def words(text):
    return len(text.split())


class Prompts(unittest.TestCase):
    def test_filler_is_deterministic(self):
        self.assertEqual(kt.filler_lines(7, 20), kt.filler_lines(7, 20))
        self.assertNotEqual(kt.filler_lines(7, 20), kt.filler_lines(8, 20))

    def test_needle_depth(self):
        lines = [f"l{i}" for i in range(100)]
        first = kt.assemble(lines, "Q?", "NEEDLE", 0.0).split("\n")
        last = kt.assemble(lines, "Q?", "NEEDLE", 1.0).split("\n")
        self.assertEqual(first[2], "NEEDLE")
        self.assertEqual(last[-3], "NEEDLE")

    def test_fit_lines_is_largest_under_target(self):
        def make(n):
            return kt.assemble(kt.filler_lines(1, n), "Q?")

        for target in (50, 1000, 30_000):
            n, tokens = kt.fit_lines(words, target, make)
            self.assertLessEqual(tokens, target)
            self.assertEqual(tokens, words(make(n)))
            self.assertGreater(words(make(n + 1)), target)

    def test_fit_lines_refuses_an_impossible_target(self):
        with self.assertRaises(ValueError):
            kt.fit_lines(words, 3, lambda n: kt.assemble(kt.filler_lines(1, n), "Q?"))

    def test_targets(self):
        self.assertEqual(kt.parse_targets("2k, 16k,120000"), [2000, 16000, 120000])


class Wire(unittest.TestCase):
    def test_tokenize_dialects(self):
        self.assertEqual(kt.tokenize_body("vllm", "m", "x")["prompt"], "x")
        self.assertEqual(kt.tokenize_body("llamacpp", "m", "x"), {"content": "x"})
        self.assertEqual(kt.token_count({"count": 5}), 5)
        self.assertEqual(kt.token_count({"tokens": [1, 2, 3]}), 3)
        with self.assertRaises(ValueError):
            kt.token_count({"n": 1})

    def test_sse_lines(self):
        self.assertEqual(kt.parse_sse_line(b"data: [DONE]\n"), "[DONE]")
        self.assertEqual(kt.parse_sse_line(b'data: {"a": 1}\n'), {"a": 1})
        self.assertIsNone(kt.parse_sse_line(b": keepalive\n"))
        self.assertIsNone(kt.parse_sse_line(b"data: {bad\n"))

    def test_decode_rate(self):
        # 11 tokens, first chunk at t=1, last at t=3: 10 tokens in 2 s.
        self.assertAlmostEqual(kt.decode_rate(11, [1.0, 1.5, 3.0]), 5.0)
        self.assertAlmostEqual(kt.decode_rate(None, [0.0, 1.0, 2.0]), 1.0)
        self.assertIsNone(kt.decode_rate(5, [1.0]))
        self.assertIsNone(kt.decode_rate(5, []))


class FakeLane(http.server.BaseHTTPRequestHandler):
    """Tokenizes by whitespace; chat answers the vault code it finds in the
    prompt, as a stream of one-word chunks with a usage block."""

    usage = True
    fail_status = None
    max_tokens_seen: list = []

    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path == "/tokenize":
            text = body.get("prompt", body.get("content"))
            out = (
                {"count": words(text)}
                if "prompt" in body
                else {"tokens": list(range(words(text)))}
            )
            data = json.dumps(out).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        if self.fail_status:
            self.send_response(self.fail_status)
            self.end_headers()
            self.wfile.write(b'{"error":"model_parked"}')
            return
        FakeLane.max_tokens_seen.append(body.get("max_tokens"))
        prompt = body["messages"][0]["content"]
        answer = "none"
        for line in prompt.split("\n"):
            if line.startswith("The access code for vault"):
                label = line.split()[5]
                if f"vault {label}?" in prompt:
                    answer = line.split()[-1].rstrip(".")
        pieces = [answer] + ["word"] * 9
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("X-Flexinfer-Served-By", "fake-lane")
        self.end_headers()
        for p in pieces:
            chunk = {
                "choices": [{"delta": {"content": p + " "}, "finish_reason": None}]
            }
            self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
        last = {"choices": [{"delta": {}, "finish_reason": "stop"}]}
        self.wfile.write(b"data: " + json.dumps(last).encode() + b"\n\n")
        if self.usage:
            u = {
                "choices": [],
                "usage": {
                    "prompt_tokens": words(prompt),
                    "completion_tokens": len(pieces),
                },
            }
            self.wfile.write(b"data: " + json.dumps(u).encode() + b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")


class Modes(unittest.TestCase):
    def setUp(self):
        FakeLane.usage, FakeLane.fail_status = True, None
        FakeLane.max_tokens_seen = []
        self.srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), FakeLane)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.base = f"http://127.0.0.1:{self.srv.server_address[1]}"
        self.tmp = tempfile.TemporaryDirectory()
        self.out = str(Path(self.tmp.name) / "out.jsonl")

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()
        self.tmp.cleanup()

    def args(self, mode, tokenizer="vllm", *extra):
        return [
            mode,
            "--proxy",
            self.base,
            "--model",
            "m",
            "--tokenize-url",
            self.base + "/tokenize",
            "--tokenizer",
            tokenizer,
            "--out",
            self.out,
            *extra,
        ]

    def records(self):
        return [json.loads(line) for line in Path(self.out).read_text().splitlines()]

    def test_decode_both_dialects(self):
        for tokenizer in ("vllm", "llamacpp"):
            Path(self.out).unlink(missing_ok=True)
            rc = kt.main(
                self.args("decode", tokenizer, "--targets", "300,900", "--runs", "2")
            )
            self.assertEqual(rc, 0)
            recs = self.records()
            self.assertEqual(
                [(r["target"], r["run"]) for r in recs],
                [(300, 0), (300, 1), (900, 0), (900, 1)],
            )
            for r in recs:
                self.assertEqual(r["status"], 200)
                self.assertLessEqual(r["prompt_tokens"], r["target"])
                self.assertEqual(r["prompt_tokens"], r["tokenizer_tokens"])
                self.assertEqual(r["token_count_source"], "usage")
                self.assertEqual(r["served_by"], "fake-lane")
                self.assertIsNotNone(r["decode_tps"])

    def test_decode_without_usage_counts_chunks(self):
        FakeLane.usage = False
        kt.main(self.args("decode", "vllm", "--targets", "300", "--runs", "1"))
        rec = self.records()[0]
        self.assertEqual(rec["token_count_source"], "chunks")
        self.assertIsNone(rec["completion_tokens"])

    def test_pair_recalls_both_needles(self):
        rc = kt.main(
            self.args("pair", "llamacpp", "--targets", "2000,400", "--runs", "2")
        )
        self.assertEqual(rc, 0)
        recs = self.records()
        self.assertEqual(
            sorted((r["rep"], r["part"]) for r in recs),
            [(0, "long"), (0, "short"), (1, "long"), (1, "short")],
        )
        self.assertTrue(all(r["recalled"] for r in recs))
        self.assertTrue(all(r["needle"] in r["content"] for r in recs))

    def test_pair_fails_on_an_error_status(self):
        FakeLane.fail_status = 404
        rc = kt.main(self.args("pair", "vllm", "--targets", "800,300", "--runs", "1"))
        self.assertEqual(rc, 1)
        recs = self.records()
        self.assertTrue(all(r["status"] == 404 and not r["recalled"] for r in recs))
        self.assertIn("model_parked", recs[0]["error"])

    def test_soak_runs_every_stream(self):
        rc = kt.main(
            self.args("soak", "vllm", "--streams", "300,900;300", "--minutes", "0.02")
        )
        self.assertEqual(rc, 0)
        recs = self.records()
        self.assertEqual({r["stream"] for r in recs}, {0, 1})
        self.assertTrue(all(r["recalled"] for r in recs))

    def test_max_tokens_defaults_per_mode(self):
        kt.main(self.args("decode", "vllm", "--targets", "300", "--runs", "1"))
        kt.main(self.args("pair", "vllm", "--targets", "800,300", "--runs", "1"))
        self.assertEqual(FakeLane.max_tokens_seen, [256, 32, 32])

    def test_max_tokens_reaches_pair_and_soak(self):
        # A thinking lane spends the 32-token default inside its reasoning.
        kt.main(
            self.args(
                "pair",
                "vllm",
                "--targets",
                "800,300",
                "--runs",
                "1",
                "--max-tokens",
                "8704",
            )
        )
        kt.main(
            self.args(
                "soak",
                "vllm",
                "--streams",
                "300",
                "--minutes",
                "0.01",
                "--max-tokens",
                "8704",
            )
        )
        self.assertTrue(FakeLane.max_tokens_seen)
        self.assertEqual(set(FakeLane.max_tokens_seen), {8704})


if __name__ == "__main__":
    unittest.main()
