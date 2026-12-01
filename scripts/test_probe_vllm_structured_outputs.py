#!/usr/bin/env python3
"""Tests for the judging rules of probe-vllm-structured-outputs.py."""

import importlib.util
import pathlib
import unittest

_spec = importlib.util.spec_from_file_location(
    "probe_so", pathlib.Path(__file__).with_name("probe-vllm-structured-outputs.py")
)
probe = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(probe)


def call(name, arguments):
    return {"tool_calls": [{"function": {"name": name, "arguments": arguments}}]}


class ConstraintChecks(unittest.TestCase):
    def test_schema(self):
        self.assertTrue(probe.obeys_schema('{"code": "QUUX-7781", "n": 42}'))
        self.assertFalse(probe.obeys_schema("Hello!"))
        self.assertFalse(probe.obeys_schema('{"code": "QUUX-7781", "n": 50}'))
        self.assertFalse(probe.obeys_schema('{"code": "QUUX-7781", "n": true}'))
        self.assertFalse(probe.obeys_schema('{"code": "QUUX-7781", "n": 42, "x": 1}'))
        self.assertFalse(probe.obeys_schema(None))

    def test_choice_and_regex(self):
        self.assertTrue(probe.obeys_choice(" alpha-zulu\n"))
        self.assertFalse(probe.obeys_choice("alpha"))
        self.assertTrue(probe.obeys_regex("ZX-0904-QQ"))
        self.assertFalse(probe.obeys_regex("ZX-0904-QQ and more"))

    def test_tool_call(self):
        self.assertTrue(probe.calls_lookup_ticket(call("lookup_ticket", '{"ticket_id": "2+2"}')))
        self.assertFalse(probe.calls_lookup_ticket(call("other_tool", '{"ticket_id": "2+2"}')))
        self.assertFalse(probe.calls_lookup_ticket(call("lookup_ticket", "not json")))
        self.assertFalse(probe.calls_lookup_ticket({"content": "Four"}))


class Verdict(unittest.TestCase):
    def results(self, **overrides):
        rows = [{"probe": n, "kind": k, "status": 200, "satisfied": k == "forced"} for n, k, _, _, _ in probe.probes()]
        for row in rows:
            row.update(overrides.get(row["probe"], {}))
        return rows

    def test_seven_probes_two_controls(self):
        kinds = [k for _, k, _, _, _ in probe.probes()]
        self.assertEqual((len(kinds), kinds.count("control")), (7, 2))

    def test_pass(self):
        self.assertEqual(probe.judge(self.results()), "PASS")

    def test_forced_probe_not_obeyed_fails(self):
        self.assertEqual(probe.judge(self.results(structured_outputs_regex={"satisfied": False})), "FAIL")

    def test_non_200_fails(self):
        self.assertEqual(probe.judge(self.results(unguided={"status": 500})), "FAIL")

    def test_control_already_satisfying_is_inconclusive(self):
        self.assertEqual(probe.judge(self.results(tool_choice_auto={"satisfied": True})), "INCONCLUSIVE")


if __name__ == "__main__":
    unittest.main()
