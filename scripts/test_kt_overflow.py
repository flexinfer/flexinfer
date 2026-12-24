"""KT-OVERFLOW driver: header and metrics parsing, summaries, the compare bars, and a run against a fake proxy."""

import contextlib
import http.server
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import threading
import unittest

spec = importlib.util.spec_from_file_location(
    "ktoverflow", Path(__file__).with_name("kt-overflow.py")
)
kt = importlib.util.module_from_spec(spec)
spec.loader.exec_module(kt)

SRC, TGT = "qwen38-27b-autoround-workhorse", "qwen38-27b-xtx-warm-canary"

METRICS_BEFORE = f"""# HELP flexinfer_proxy_overflow_route_total Overflow routing.
# TYPE flexinfer_proxy_overflow_route_total counter
flexinfer_proxy_overflow_route_total{{outcome="rerouted",reason="none",source="{SRC}",target="{TGT}"}} 3
flexinfer_proxy_lane_seats{{model="{SRC}"}} 2
flexinfer_proxy_lane_seats{{model="{TGT}"}} 2
flexinfer_proxy_lane_seats{{model="bge-large-radeonvii"}} 0
flexinfer_proxy_lane_arrivals_total{{class="interactive",model="{SRC}",seat="free"}} 10
flexinfer_proxy_lane_full_seconds_total{{model="{SRC}"}} 1.5
flexinfer_proxy_lane_full_episodes_total{{model="{SRC}"}} 1
flexinfer_proxy_requests_total{{model="{SRC}",status="success"}} 99
"""
METRICS_AFTER = f"""flexinfer_proxy_overflow_route_total{{outcome="rerouted",reason="none",source="{SRC}",target="{TGT}"}} 5
flexinfer_proxy_overflow_route_total{{outcome="skipped",reason="target_no_seat",source="{SRC}",target="{TGT}"}} 1
flexinfer_proxy_standby_wake_total{{label="{SRC}",outcome="requested",standby="other-lane"}} 1
flexinfer_proxy_lane_seats{{model="{SRC}"}} 2
flexinfer_proxy_lane_seats{{model="{TGT}"}} 2
flexinfer_proxy_lane_seats{{model="bge-large-radeonvii"}} 0
flexinfer_proxy_lane_arrivals_total{{class="interactive",model="{SRC}",seat="free"}} 12
flexinfer_proxy_lane_arrivals_total{{class="interactive",model="{SRC}",seat="full"}} 3
flexinfer_proxy_lane_full_seconds_total{{model="{SRC}"}} 9.25
flexinfer_proxy_lane_full_episodes_total{{model="{SRC}"}} 1
flexinfer_proxy_lane_full_seconds_total{{model="bge-large-radeonvii"}} 4
flexinfer_proxy_requests_total{{model="{SRC}",status="success"}} 120
"""


def rec(i, served=SRC, route="", ttft=1.0, status=200, done=True, c=3):
    return {
        "index": i, "concurrency": c, "status": status, "done": done, "error": None,
        "served_by": served, "overflow_route": kt.parse_overflow_route(route),
        "ttft_content_s": ttft, "total_s": ttft + 4.0, "decode_tps": 60.0,
    }  # fmt: skip


def run_of(levels):
    out = {"plan": {"model": SRC}, "levels": []}
    for c, records in levels.items():
        out["levels"].append(
            {
                "concurrency": c,
                "summary": kt.summarize_level(records, SRC),
                "records": records,
            }
        )
    return out


class PureFunctions(unittest.TestCase):
    def test_overflow_route_header(self):
        self.assertEqual(kt.parse_overflow_route("")["kind"], None)
        self.assertEqual(kt.parse_overflow_route(None)["kind"], None)
        r = kt.parse_overflow_route(f"{SRC}->{TGT}")
        self.assertEqual((r["kind"], r["source"], r["target"]), ("rerouted", SRC, TGT))
        r = kt.parse_overflow_route(f"{SRC}->{TGT};fallback=503")
        self.assertEqual(
            (r["kind"], r["target"], r["status"]), ("fallback", TGT, "503")
        )
        r = kt.parse_overflow_route(f"{SRC}->{TGT};fallback=503;waited=12")
        self.assertEqual((r["kind"], r["status"]), ("fallback", "503"))
        r = kt.parse_overflow_route(f"{SRC}->{TGT};waited=12")
        self.assertEqual((r["kind"], r["target"]), ("rerouted", TGT))
        r = kt.parse_overflow_route(f"{SRC};stayed=target_no_seat;waited=12")
        self.assertEqual((r["kind"], r["reason"]), ("stayed", "target_no_seat"))
        r = kt.parse_overflow_route(f"{SRC};stayed=target_no_seat")
        self.assertEqual(
            (r["kind"], r["source"], r["target"], r["reason"]),
            ("stayed", SRC, None, "target_no_seat"),
        )

    def test_flexinfer_headers_and_served_lane(self):
        h = kt.flexinfer_headers(
            [("x-flexinfer-overflow-route", f"{SRC}->{TGT}"), ("Content-Type", "text/event-stream"),
             ("X-FlexInfer-Served-By", TGT)]
        )  # fmt: skip
        self.assertEqual(
            set(h), {"X-FlexInfer-Overflow-Route", "X-FlexInfer-Served-By"}
        )
        self.assertEqual(kt.served_lane(h, SRC), TGT)
        # Without Served-By the route header decides; a fallback is the source's.
        self.assertEqual(
            kt.served_lane({"X-FlexInfer-Overflow-Route": f"{SRC}->{TGT}"}, SRC), TGT
        )
        self.assertEqual(
            kt.served_lane(
                {"X-FlexInfer-Overflow-Route": f"{SRC}->{TGT};fallback=429"}, SRC
            ),
            SRC,
        )
        self.assertEqual(kt.served_lane({}, SRC), SRC)

    def test_sse_lines(self):
        self.assertEqual(kt.parse_sse_line("data: [DONE]\n"), ("done", None))
        self.assertEqual(kt.parse_sse_line(": keep-alive\n"), (None, None))
        kind, doc = kt.parse_sse_line('data: {"choices":[{"delta":{"content":"hi"}}]}')
        self.assertEqual(kind, "chunk")
        self.assertTrue(kt.chunk_has_content(doc))
        self.assertFalse(
            kt.chunk_has_content({"choices": [{"delta": {"role": "assistant"}}]})
        )
        self.assertTrue(
            kt.chunk_has_content({"choices": [{"delta": {"reasoning_content": "x"}}]})
        )
        self.assertEqual(
            kt.parse_sse_line('data: {"error":{"message":"boom"}}')[0], "error"
        )

    def test_parse_levels(self):
        self.assertEqual(kt.parse_levels("1, 2,3,"), [1, 2, 3])
        for bad in ("", "0", "1,-2", "x"):
            with self.assertRaises(ValueError):
                kt.parse_levels(bad)

    def test_pctl(self):
        self.assertIsNone(kt.pctl([], 0.5))
        self.assertIsNone(kt.pctl([None], 0.5))
        vals = list(range(1, 21))
        self.assertEqual(kt.pctl(vals, 0.5), 11)
        self.assertEqual(kt.pctl(vals, 0.95), 19)
        self.assertEqual(kt.pctl([3.0], 0.95), 3.0)

    def test_metrics_parse_and_deltas(self):
        before, after = kt.parse_metrics(METRICS_BEFORE), kt.parse_metrics(
            METRICS_AFTER
        )
        self.assertNotIn("flexinfer_proxy_requests_total", {k[0] for k in after})
        key = ("flexinfer_proxy_lane_full_seconds_total", (("model", SRC),))
        self.assertEqual(after[key], 9.25)
        lanes = kt.involved_lanes(SRC, [], after)
        self.assertEqual(lanes, {SRC, TGT, "other-lane"})
        rows = kt.metric_deltas(before, after, lanes)
        got = {
            (r["series"], tuple(sorted(r["labels"].items()))): r.get(
                "delta", r["after"]
            )
            for r in rows
        }
        self.assertEqual(got[("flexinfer_proxy_overflow_route_total",
                              (("outcome", "rerouted"), ("reason", "none"), ("source", SRC), ("target", TGT)))], 2)  # fmt: skip
        self.assertEqual(got[("flexinfer_proxy_overflow_route_total",
                              (("outcome", "skipped"), ("reason", "target_no_seat"), ("source", SRC), ("target", TGT)))], 1)  # fmt: skip
        self.assertEqual(
            got[
                (
                    "flexinfer_proxy_lane_arrivals_total",
                    (("class", "interactive"), ("model", SRC), ("seat", "full")),
                )
            ],
            3,
        )
        self.assertEqual(
            got[("flexinfer_proxy_lane_full_seconds_total", (("model", SRC),))], 7.75
        )
        self.assertEqual(got[("flexinfer_proxy_lane_seats", (("model", TGT),))], 2)
        # Unchanged counters and lanes not involved are left out.
        self.assertNotIn(
            ("flexinfer_proxy_lane_full_episodes_total", (("model", SRC),)), got
        )
        self.assertFalse(any("bge-large-radeonvii" in str(k) for k in got))

    def test_summary_and_render(self):
        records = [rec(0), rec(1, ttft=2.0), rec(2, TGT, f"{SRC}->{TGT}", ttft=3.0),
                   rec(3, SRC, f"{SRC};stayed=target_no_seat", status=502, done=False)]  # fmt: skip
        s = kt.summarize_level(records, SRC)
        self.assertEqual(
            (s["requests"], s["served_source"], s["served_overflow"]), (4, 3, 1)
        )
        self.assertEqual((s["errors"], s["status_5xx"]), (1, 1))
        self.assertEqual(s["route_kinds"], {"none": 2, "rerouted": 1, "stayed": 1})
        self.assertEqual(
            s["lanes"][SRC]["ttft_p95_s"], 2.0
        )  # the 502 is not a latency sample
        self.assertEqual(s["lanes"][TGT]["role"], "target")
        text = kt.render_level(
            3,
            s,
            [
                {
                    "series": "x_total",
                    "labels": {"model": SRC},
                    "before": 1,
                    "after": 3,
                    "delta": 2,
                }
            ],
        )
        self.assertIn(
            "concurrency 3: 4 requests, 3 on the source, 1 overflowed, 1 errors (1 5xx)",
            text,
        )
        self.assertIn(f"target {TGT}: 1 served", text)
        self.assertIn(f"x_total{{model={SRC}}} +2", text)


class Compare(unittest.TestCase):
    def runs(self, test_overrides=None):
        baseline = run_of({1: [rec(i, ttft=1.0, c=1) for i in range(4)],
                           3: [rec(i, ttft=1.5) for i in range(6)]})  # fmt: skip
        test_levels = {
            1: [rec(i, ttft=1.0, c=1) for i in range(4)],
            3: [rec(0, ttft=1.4), rec(1, ttft=1.5), rec(2, TGT, f"{SRC}->{TGT}", ttft=2.5),
                rec(3, TGT, f"{SRC}->{TGT}", ttft=2.0)],
            6: [rec(0, ttft=1.6, c=6), rec(1, TGT, f"{SRC}->{TGT}", ttft=2.4, c=6),
                rec(2, SRC, f"{SRC};stayed=target_no_seat", ttft=1.7, c=6)],
        }  # fmt: skip
        test_levels.update(test_overrides or {})
        target = run_of({1: [rec(i, TGT, ttft=1.5, c=1) for i in range(4)]})
        return baseline, run_of(test_levels), target

    def verdict(self, *runs):
        checks, verdict = kt.compare_runs(*runs, SRC, 2, 2.0, 0.20, target_seats=2)
        return {c["name"]: c["pass"] for c in checks}, verdict

    def test_pass(self):
        checks, verdict = self.verdict(*self.runs())
        self.assertEqual(verdict, "PASS", checks)

    def test_stayed_below_target_capacity_fails(self):
        over = {
            3: [
                rec(0),
                rec(1),
                rec(2, SRC, f"{SRC};stayed=target_breaker_open", ttft=1.0),
            ]
        }
        checks, verdict = self.verdict(*self.runs(over))
        self.assertFalse(checks["extra_on_target"])
        self.assertEqual(verdict, "FAIL")

    def test_5xx_and_slow_overflow_fail(self):
        over = {
            3: [
                rec(0),
                rec(1),
                rec(2, TGT, f"{SRC}->{TGT}", ttft=9.0),
                rec(3, status=503, done=False),
            ]
        }
        checks, verdict = self.verdict(*self.runs(over))
        self.assertFalse(checks["no_5xx"])
        self.assertFalse(checks["overflow_ttft"])  # 9.0 s > 2 x 1.5 s

    def test_source_regression_fails(self):
        over = {
            3: [
                rec(0, ttft=3.0),
                rec(1, ttft=3.0),
                rec(2, TGT, f"{SRC}->{TGT}", ttft=2.0),
            ]
        }
        checks, _ = self.verdict(*self.runs(over))
        self.assertFalse(checks["source_ttft"])  # 3.0 s > 1.2 x 1.5 s


class FakeProxy(http.server.BaseHTTPRequestHandler):
    """Streams a chat completion; every third request is 'overflowed'; /metrics counts them."""

    calls = 0
    lock = threading.Lock()

    def log_message(self, *a):
        pass

    def do_GET(self):
        body = (
            f'flexinfer_proxy_overflow_route_total{{outcome="rerouted",reason="none",source="{SRC}",'
            f'target="{TGT}"}} {FakeProxy.calls // 3}\n'
            f'flexinfer_proxy_lane_seats{{model="{SRC}"}} 2\n'
        ).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        assert req["stream"] and req["model"] == SRC
        with FakeProxy.lock:
            FakeProxy.calls += 1
            n = FakeProxy.calls
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        lane = SRC
        if n % 3 == 0:
            lane = TGT
            self.send_header("X-FlexInfer-Overflow-Route", f"{SRC}->{TGT}")
        self.send_header("X-FlexInfer-Served-By", lane)
        self.end_headers()
        chunks = [{"choices": [{"delta": {"role": "assistant"}}]}]
        chunks += [{"choices": [{"delta": {"content": f"t{i} "}}]} for i in range(5)]
        chunks.append({"choices": [], "usage": {"completion_tokens": 5}})
        for c in chunks:
            self.wfile.write(f"data: {json.dumps(c)}\n\n".encode())
            self.wfile.flush()
        self.wfile.write(b"data: [DONE]\n\n")


class RunAgainstFake(unittest.TestCase):
    def test_run_and_dry_run(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), FakeProxy)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        url = f"http://127.0.0.1:{server.server_address[1]}"
        try:
            with tempfile.TemporaryDirectory() as out:
                buf = io.StringIO()
                with contextlib.redirect_stdout(buf):
                    rc = kt.main(["run", "--proxy-url", url, "--model", SRC, "--concurrency", "1,3",
                                  "--requests", "6", "--metrics-url", url + "/metrics", "--out", out,
                                  "--settle-s", "0", "--stagger-s", "0"])  # fmt: skip
                self.assertEqual(rc, 0, buf.getvalue())
                result = json.loads((Path(out) / "result.json").read_text())
                self.assertEqual([lv["concurrency"] for lv in result["levels"]], [1, 3])
                lv = result["levels"][0]
                self.assertEqual(
                    (lv["summary"]["served_source"], lv["summary"]["served_overflow"]),
                    (4, 2),
                )
                r = lv["records"][0]
                self.assertTrue(r["done"])
                self.assertEqual(
                    (r["completion_tokens"], r["tokens_source"]), (5, "usage")
                )
                self.assertLessEqual(r["ttfb_s"], r["ttft_content_s"])
                self.assertEqual(r["headers"]["X-FlexInfer-Served-By"], r["served_by"])
                deltas = {
                    m["series"]: m.get("delta", m["after"]) for m in lv["metrics"]
                }
                self.assertEqual(deltas["flexinfer_proxy_overflow_route_total"], 2)
                self.assertTrue((Path(out) / "level-3.txt").exists())

            calls = FakeProxy.calls
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc = kt.main(["run", "--proxy-url", url, "--model", SRC, "--dry-run"])
            self.assertEqual(rc, 0)
            self.assertEqual(FakeProxy.calls, calls)  # nothing sent
            self.assertIn('"total_requests": 60', buf.getvalue())
        finally:
            server.shutdown()
            server.server_close()

    def test_usage_errors(self):
        for argv in (
            ["run", "--proxy-url", "flexinfer-proxy", "--model", SRC, "--dry-run"],
            [
                "run",
                "--proxy-url",
                "http://x",
                "--model",
                SRC,
                "--concurrency",
                "4",
                "--requests",
                "2",
                "--dry-run",
            ],
            [
                "run",
                "--proxy-url",
                "http://x",
                "--model",
                SRC,
                "--concurrency",
                "0",
                "--dry-run",
            ],
        ):
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(
                SystemExit
            ) as e:
                kt.main(argv)
            self.assertEqual(e.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
