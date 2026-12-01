"""KT-ASR-PARITY harness: scoring, clip building and the field checks against fake lanes."""

import importlib.util
import io
from pathlib import Path
import tempfile
import unittest
import wave

spec = importlib.util.spec_from_file_location(
    "ktasr", Path(__file__).with_name("kt-asr-parity.py")
)
ktasr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ktasr)

OPTS = {
    "model": "asr", "language": "en", "language_names": {"en", "english"},
    "other_language": "de", "other_language_names": {"de", "german"},
    "prompt": "Umm, like.", "prompt_expect": None, "expect_vad": "auto",
}  # fmt: skip


def fields_of(fields):
    return dict(fields)


def refuse(code, param):
    return (
        400,
        {"error": {"type": "invalid_request_error", "code": code, "param": param}},
        b"",
    )


class Lane:
    """A fake whisper lane. contract=True refuses like the proxy; vad says whether it has a VAD model."""

    def __init__(self, contract=True, vad=True):
        self.contract, self.vad = contract, vad

    def __call__(self, fields, audio):
        f = fields_of(fields)
        granular = "timestamp_granularities[]" in f
        fmt = f.get("response_format", "json")
        if self.contract:
            for name in ("hotwords", "kt_asr_parity_unknown"):
                if name in f:
                    return refuse("unsupported_parameter", name)
            if granular and fmt != "verbose_json":
                return refuse("invalid_field_value", "timestamp_granularities[]")
            if f.get("vad_filter") == "true" and not self.vad:
                return refuse("unsupported_parameter", "vad_filter")
        language = {"en": "english", "de": "german"}[f.get("language", "en")]
        text = "hello there general" if language == "english" else "hallo da general"
        if f.get("prompt"):
            text = "um, hello there, like, general"
        if f.get("temperature") == "1.0":
            text = "hello their general"
        segments = [
            {"start": 0.0, "end": 12.0, "text": " hello"},
            {"start": 12.0, "end": 40.0, "text": " there general"},
        ]
        if f.get("vad_filter") == "true" and self.vad and self.contract:
            segments = [
                {"start": 0.5, "end": 9.5, "text": " hello"},
                {"start": 25.2, "end": 34.0, "text": " there general"},
            ]
        doc = {"text": text, "language": language}
        if fmt == "verbose_json":
            doc["segments"] = segments
            doc["words"] = [
                {"word": "hello", "start": 0.1, "end": 0.4},
                {"word": "there", "start": 0.5, "end": 0.8},
            ]
        return 200, doc, b""


def by_name(checks):
    return {c["name"]: c["pass"] for c in checks}


class Scoring(unittest.TestCase):
    def test_normalize(self):
        self.assertEqual(
            ktasr.normalize(
                "Um, OKAY — the 2nd colour is 25% [BLANK_AUDIO] done, uh-huh. It's all-right."
            ),
            "ok the two color is twenty five percent done its all right".split(),
        )

    def test_edit_counts(self):
        ref = "the quick brown fox jumps".split()
        self.assertEqual(ktasr.edit_counts(ref, ref), (0, 0, 0))
        self.assertEqual(
            ktasr.edit_counts(ref, "the quick fox jumps".split()), (0, 1, 0)
        )
        self.assertEqual(
            ktasr.edit_counts(ref, "the quick brown red fox jumps".split()), (0, 0, 1)
        )
        self.assertEqual(
            ktasr.edit_counts(ref, "the slow brown fox jumps".split()), (1, 0, 0)
        )
        self.assertEqual(sum(ktasr.edit_counts(ref, [])), 5)

    def test_parity_bar_is_ten_percent_relative(self):
        base = {"wer": 0.200}
        self.assertTrue(ktasr.parity_check({"wer": 0.220}, base)["pass"])
        self.assertFalse(ktasr.parity_check({"wer": 0.221}, base)["pass"])
        self.assertTrue(ktasr.parity_check({"wer": 0.150}, base)["pass"])

    def test_a_looping_candidate_fails_and_a_looping_baseline_warns(self):
        talk = {
            "segments": [
                {"text": " Yeah."},
                {"text": " Okay."},
                {"text": " Yeah."},
                {"text": ""},
                {"text": " Yeah."},
            ]
        }
        loop = {"segments": [{"text": " Hi."}] + [{"text": " 0455565."}] * 40}
        self.assertEqual(ktasr.longest_repeat(talk), (2, "Yeah."))
        self.assertEqual(ktasr.longest_repeat(loop), (40, "0455565."))
        self.assertTrue(ktasr.repetition_check(talk, 25)["pass"])
        self.assertFalse(ktasr.repetition_check(loop, 25)["pass"])
        warn = ktasr.baseline_check(loop, 25)
        self.assertFalse(warn["pass"])
        self.assertFalse(warn["gate"])
        self.assertIn("longest run 40", warn["detail"])
        self.assertEqual(
            ktasr.verdict_of([ktasr.repetition_check(talk, 25), warn]), "PASS"
        )
        self.assertEqual(
            ktasr.verdict_of(
                [ktasr.repetition_check(loop, 25), ktasr.baseline_check(talk, 25)]
            ),
            "FAIL",
        )

    def test_wer_row(self):
        row = ktasr.wer_row("we ship on friday".split(), "We ship on, um, Monday!")
        self.assertEqual(
            (row["substitutions"], row["deletions"], row["insertions"]), (1, 0, 0)
        )
        self.assertAlmostEqual(row["wer"], 0.25)

    def test_ami_reference(self):
        with tempfile.TemporaryDirectory() as d:
            Path(d, "EN1.A.words.xml").write_text(
                '<nite:root xmlns:nite="http://nite.sourceforge.net/">'
                '<w starttime="1.0" endtime="1.2">Hello</w><w starttime="1.2" endtime="1.2" punc="true">,</w>'
                '<w starttime="40.0" endtime="40.2">late</w><vocalsound starttime="2" endtime="3" type="laugh"/></nite:root>'
            )
            Path(d, "EN1.B.words.xml").write_text(
                '<nite:root xmlns:nite="http://nite.sourceforge.net/"><w starttime="0.5" endtime="0.9">Well</w></nite:root>'
            )
            self.assertEqual(ktasr.ami_reference(d, "EN1", 0, 30), "Well Hello")


class Audio(unittest.TestCase):
    def test_vad_clip_inserts_silence_between_the_halves(self):
        buf = io.BytesIO()
        with wave.open(buf, "wb") as w:
            w.setnchannels(1)
            w.setsampwidth(2)
            w.setframerate(16000)
            w.writeframes(b"\x01\x00" * 16000 * 4)
        path = Path(tempfile.mkdtemp(), "a.wav")
        path.write_bytes(buf.getvalue())
        params, frames = ktasr.read_wav(str(path))
        clip, start, end = ktasr.vad_clip(params, frames, 2, 3)
        self.assertEqual((start, end), (2, 5))
        with wave.open(io.BytesIO(clip), "rb") as w:
            self.assertEqual(w.getnframes(), 16000 * 7)
            data = w.readframes(w.getnframes())
        self.assertEqual(data[16000 * 2 * 2 : 16000 * 5 * 2], b"\x00" * 16000 * 3 * 2)
        self.assertEqual(data[: 16000 * 2 * 2], b"\x01\x00" * 16000 * 2)


class FieldChecks(unittest.TestCase):
    def run_checks(self, lane, **opts):
        return by_name(
            ktasr.field_checks(lane, b"clip", (b"vad", 10.0, 25.0), {**OPTS, **opts})
        )

    def test_a_lane_with_the_contract_and_vad_passes(self):
        got = self.run_checks(Lane(), expect_vad="yes")
        self.assertTrue(all(got.values()), got)
        self.assertEqual(
            sorted(got),
            ["field_language", "field_prompt", "field_temperature", "field_vad", "field_word_timestamps",
             "refuse_hotwords", "refuse_unknown"],
        )  # fmt: skip

    def test_a_lane_without_a_vad_model_must_refuse_not_ignore(self):
        self.assertTrue(self.run_checks(Lane(vad=False), expect_vad="no")["field_vad"])
        self.assertFalse(
            self.run_checks(Lane(vad=False), expect_vad="yes")["field_vad"]
        )

    def test_a_lane_that_ignores_fields_fails_exactly_the_refusal_checks(self):
        got = self.run_checks(Lane(contract=False))
        self.assertEqual(
            {k for k, ok in got.items() if not ok},
            {"field_vad", "field_word_timestamps", "refuse_hotwords", "refuse_unknown"},
        )

    def test_prompt_expectation(self):
        self.assertTrue(self.run_checks(Lane(), prompt_expect="like")["field_prompt"])
        self.assertFalse(self.run_checks(Lane(), prompt_expect="FHIR")["field_prompt"])


class Multipart(unittest.TestCase):
    def test_repeated_fields_are_kept_in_order(self):
        body, ct = ktasr.multipart(
            [("a", "1"), ("g[]", "word"), ("g[]", "segment")], "x.wav", b"RIFF"
        )
        self.assertIn("boundary=", ct)
        self.assertEqual(body.count(b'name="g[]"'), 2)
        self.assertTrue(body.rstrip().endswith(b"--"))
        self.assertIn(b"RIFF", body)


if __name__ == "__main__":
    unittest.main()
