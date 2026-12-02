#!/usr/bin/env python3
"""KT-ASR-PARITY harness: whisper.cpp on the Radeon VII against CPU faster-whisper.

Kill-test KT-ASR-PARITY of E2b (December round design, section 6.3; row
gfx906-asr-parity-<date> in .loom/60-validation-matrix.md). Stdlib only; runs
anywhere that reaches the lane and the baseline (a node shell with ClusterIPs,
or a one-shot pod). It only sends transcription requests; it never applies
anything.

Three subcommands:

  reference   build a reference transcript from AMI manual word annotations
              (EN2002a.*.words.xml), for trying the harness on an AMI clip
  run         transcribe the fixture on the candidate lane and on the baseline,
              score both against the reference, then run the field checks on a
              short clip cut from the fixture
  score       score two saved transcripts again, offline

The fixture is any 16 kHz mono 16-bit WAV with a plain-text reference
transcript. The gate, every check must pass:

  fixture_length     the fixture is at least --min-minutes long (60 for the verdict)
  wer_parity         WER(candidate) <= 1.10 x WER(baseline), both against the
                     reference, same normalization (case, punctuation, digits,
                     fillers, a few spelling pairs)
  no_repetition_loop the candidate does not repeat one segment more than
                     --max-repeat times in a row
  field_language     `language` sets the language the answer reports
  field_prompt       `prompt` changes the transcript (or yields --prompt-expect)
  field_temperature  temperature=0 repeats exactly; temperature=1 differs
  field_vad          `vad_filter=true` drops the inserted silence and changes the
                     segmentation; on a lane without a VAD model it is refused
                     (--expect-vad no), never ignored
  field_word_timestamps  verbose_json carries top-level `words`; asking for word
                     timestamps without verbose_json is refused
  refuse_hotwords    `hotwords` answers 400 unsupported_parameter
  refuse_unknown     an unknown field answers 400 unsupported_parameter

One check is reported and does not gate:

  baseline_usable    the baseline does not loop either. CPU faster-whisper looped
                     on an AMI clip in three settings on 2026-12-01 (WER 71-305 %);
                     wer_parity against a looping baseline is met for nothing, so
                     the verdict then needs a reading of the candidate's own WER

Send the whole fixture to the lane's Service (--asr-url), not through the proxy:
a 60-minute WAV is 115 MB and the proxy holds an upload in memory. The field
checks use a clip of --field-clip-s seconds and go through the proxy
(--fields-url), because the refusals are the proxy's.

Writes OUT/candidate.json, OUT/baseline.json, OUT/fields.json and
OUT/summary.json; exits 0 on PASS, 1 on FAIL, 2 on a usage or transport error.
"""

import argparse
import glob
import io
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
import uuid
import wave
import xml.etree.ElementTree as ET

RELATIVE_WER_BAR = 1.10

FILLERS = {
    "uh", "um", "hmm", "mm", "mhm", "mmm", "ah", "eh", "er", "erm", "hm", "uhm", "huh",
    "uh-huh", "um-hum",
}  # fmt: skip
ONES = (
    "zero one two three four five six seven eight nine ten eleven twelve thirteen fourteen "
    "fifteen sixteen seventeen eighteen nineteen".split()
)
TENS = "_ _ twenty thirty forty fifty sixty seventy eighty ninety".split()
SPELL = {
    "colour": "color", "behaviour": "behavior", "favourite": "favorite", "organise": "organize",
    "realise": "realize", "recognise": "recognize", "centre": "center", "okay": "ok",
    "alright": "all right", "programme": "program", "analyse": "analyze", "labelled": "labeled",
    "modelling": "modeling",
}  # fmt: skip


def log(msg):
    print(time.strftime("%H:%M:%S"), msg, flush=True)


# ── scoring ──────────────────────────────────────────────────────────────


def num_words(n):
    if n < 20:
        return ONES[n]
    if n < 100:
        return TENS[n // 10] + ("" if n % 10 == 0 else " " + ONES[n % 10])
    if n < 1000:
        return (
            ONES[n // 100]
            + " hundred"
            + ("" if n % 100 == 0 else " " + num_words(n % 100))
        )
    if n < 1_000_000:
        return (
            num_words(n // 1000)
            + " thousand"
            + ("" if n % 1000 == 0 else " " + num_words(n % 1000))
        )
    return str(n)


def normalize(text):
    """Words of text as scored: lower case, digits spelled, punctuation and fillers dropped."""
    t = text.lower()
    t = re.sub(r"\[[^\]]*\]|\([^)]*\)", " ", t)  # [BLANK_AUDIO], (laughs)
    t = t.replace("%", " percent ")
    t = re.sub(r"(\d+)(st|nd|rd|th)\b", r"\1", t)
    t = re.sub(r"(\d),(\d)", r"\1\2", t)
    t = re.sub(r"\d+", lambda m: " " + num_words(int(m.group())) + " ", t)
    words = [w for w in re.split(r"\s+", t) if w.strip("'’.,;:!?\"") not in FILLERS]
    t = " ".join(words).replace("-", " ").replace("'", "").replace("’", "")
    t = re.sub(r"[^a-z ]+", " ", t)
    t = t.replace("isation", "ization")
    out = []
    for w in t.split():
        if w in FILLERS:
            continue
        out.extend(SPELL.get(w, w).split())
    return out


def edit_counts(ref, hyp):
    """(substitutions, deletions, insertions) of the cheapest word alignment."""
    # Row DP over (cost, s, d, i); ties keep the first candidate.
    prev = [(j, 0, 0, j) for j in range(len(hyp) + 1)]
    for i, r in enumerate(ref, 1):
        cur = [(i, 0, i, 0)]
        for j, h in enumerate(hyp, 1):
            c, s, d, n = prev[j - 1]
            best = (c, s, d, n) if r == h else (c + 1, s + 1, d, n)
            c, s, d, n = prev[j]
            if c + 1 < best[0]:
                best = (c + 1, s, d + 1, n)
            c, s, d, n = cur[j - 1]
            if c + 1 < best[0]:
                best = (c + 1, s, d, n + 1)
            cur.append(best)
        prev = cur
    _, s, d, n = prev[-1]
    return s, d, n


def wer_row(ref_words, text):
    hyp = normalize(text)
    s, d, i = edit_counts(ref_words, hyp)
    return {
        "ref_words": len(ref_words),
        "hyp_words": len(hyp),
        "substitutions": s,
        "deletions": d,
        "insertions": i,
        "wer": (s + d + i) / max(1, len(ref_words)),
    }


def parity_check(candidate, baseline, bar=RELATIVE_WER_BAR):
    limit = baseline["wer"] * bar
    return {
        "name": "wer_parity",
        "pass": candidate["wer"] <= limit,
        "detail": "candidate WER %.2f %%, baseline %.2f %%, bar %.2f %% (%.0f %% relative)"
        % (100 * candidate["wer"], 100 * baseline["wer"], 100 * limit, 100 * (bar - 1)),
    }


def longest_repeat(doc):
    """(run length, text) of the longest run of identical consecutive segments."""
    best, best_text, run, last = 0, "", 0, None
    for seg in (doc or {}).get("segments") or []:
        text = (seg.get("text") or "").strip()
        if not text:
            continue
        run = run + 1 if text == last else 1
        last = text
        if run > best:
            best, best_text = run, text
    return best, best_text


def repetition_check(candidate_doc, limit):
    run, text = longest_repeat(candidate_doc)
    return {
        "name": "no_repetition_loop",
        "pass": run <= limit,
        "detail": f"candidate: longest run {run} x {text[:40]!r} (bar {limit})",
    }


def baseline_check(baseline_doc, limit):
    """Not a gate: a looping baseline is the baseline's failure, but wer_parity against it says nothing."""
    run, text = longest_repeat(baseline_doc)
    detail = f"baseline: longest run {run} x {text[:40]!r} (bar {limit})"
    if run > limit:
        detail += "; the baseline looped, so wer_parity is met for nothing: read the candidate's own WER"
    return {
        "name": "baseline_usable",
        "pass": run <= limit,
        "gate": False,
        "detail": detail,
    }


def verdict_of(checks):
    return "PASS" if all(c["pass"] for c in checks if c.get("gate", True)) else "FAIL"


def ami_reference(words_dir, meeting, start, end):
    """Reference text of an AMI meeting window from the manual word annotations."""
    toks = []
    for path in sorted(glob.glob(os.path.join(words_dir, f"{meeting}.*.words.xml"))):
        for el in ET.parse(path).getroot():
            if el.tag != "w" or el.get("punc") == "true" or el.text is None:
                continue
            st = el.get("starttime")
            if st is None:
                continue
            st = float(st)
            if start <= st < end:
                toks.append((st, el.text))
    toks.sort()
    return " ".join(w for _, w in toks)


# ── audio ────────────────────────────────────────────────────────────────


def read_wav(path):
    with wave.open(path, "rb") as w:
        params = w.getparams()
        frames = w.readframes(w.getnframes())
    return params, frames


def wav_bytes(params, frames):
    buf = io.BytesIO()
    with wave.open(buf, "wb") as w:
        w.setnchannels(params.nchannels)
        w.setsampwidth(params.sampwidth)
        w.setframerate(params.framerate)
        w.writeframes(frames)
    return buf.getvalue()


def cut(params, frames, start_s, end_s):
    size = params.nchannels * params.sampwidth
    return frames[
        int(start_s * params.framerate) * size : int(end_s * params.framerate) * size
    ]


def silence(params, seconds):
    return b"\x00" * (
        int(seconds * params.framerate) * params.nchannels * params.sampwidth
    )


def vad_clip(params, frames, speech_s, gap_s):
    """speech, digital silence, speech; returns (wav bytes, gap start, gap end)."""
    a = cut(params, frames, 0, speech_s)
    b = cut(params, frames, speech_s, 2 * speech_s)
    return wav_bytes(params, a + silence(params, gap_s) + b), speech_s, speech_s + gap_s


# ── HTTP ─────────────────────────────────────────────────────────────────


def multipart(fields, filename, data):
    boundary = uuid.uuid4().hex
    out = []
    for k, v in fields:
        out.append(
            f'--{boundary}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode()
        )
    out.append(
        f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{filename}"\r\n'
        "Content-Type: audio/wav\r\n\r\n".encode()
    )
    out.append(data)
    out.append(f"\r\n--{boundary}--\r\n".encode())
    return b"".join(out), f"multipart/form-data; boundary={boundary}"


def transcribe(url, fields, audio, timeout, filename="audio.wav"):
    """POST a transcription; returns (status, parsed JSON or None, raw body)."""
    body, ct = multipart(fields, filename, audio)
    req = urllib.request.Request(
        url.rstrip("/") + "/v1/audio/transcriptions",
        data=body,
        headers={"Content-Type": ct},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            status, raw = resp.status, resp.read()
    except urllib.error.HTTPError as e:
        status, raw = e.code, e.read()
    try:
        return status, json.loads(raw), raw
    except ValueError:
        return status, None, raw


def error_of(doc):
    err = (doc or {}).get("error")
    return err if isinstance(err, dict) else {}


# ── field checks ─────────────────────────────────────────────────────────


def check(name, ok, detail):
    return {"name": name, "pass": bool(ok), "detail": detail}


def text_of(doc):
    return ((doc or {}).get("text") or "").strip()


def segments_in(doc, start, end):
    """Segments with speech text that start inside (start, end)."""
    hits = []
    for seg in (doc or {}).get("segments") or []:
        text = re.sub(r"\[[^\]]*\]", "", seg.get("text") or "").strip()
        if text and start < float(seg.get("start", 0)) < end:
            hits.append(seg)
    return hits


def refusal(status, doc, code, param):
    err = error_of(doc)
    return status == 400 and err.get("code") == code and err.get("param") == param


def field_checks(post, clip, vad, opts):
    """post(fields, audio) -> (status, doc, raw). Returns the list of checks."""
    out = []
    base = [("model", opts["model"]), ("response_format", "verbose_json")]
    lang = opts["language"]

    status, plain, _ = post(base + [("language", lang)], clip)
    if status != 200 or not text_of(plain):
        return [
            check("field_baseline_request", False, f"plain request answered {status}")
        ]
    plain_text = text_of(plain)

    # language
    status, other, _ = post(base + [("language", opts["other_language"])], clip)
    reported, other_reported = (
        str(plain.get("language", "")).lower(),
        str((other or {}).get("language", "")).lower(),
    )
    out.append(
        check(
            "field_language",
            status == 200
            and reported in opts["language_names"]
            and other_reported in opts["other_language_names"]
            and text_of(other) != plain_text,
            f"language={lang} reports {reported!r}; language={opts['other_language']} reports {other_reported!r}"
            f" and {'changes' if text_of(other) != plain_text else 'does not change'} the text",
        )
    )

    # prompt
    status, prompted, _ = post(
        base + [("language", lang), ("prompt", opts["prompt"])], clip
    )
    expect = opts.get("prompt_expect")
    if expect:
        ok = status == 200 and expect in text_of(prompted) and expect not in plain_text
        detail = f"{expect!r} in the prompted text: {expect in text_of(prompted)}; in the plain text: {expect in plain_text}"
    else:
        ok = status == 200 and text_of(prompted) != plain_text
        detail = "the prompted text %s the plain text" % (
            "differs from" if ok else "equals"
        )
    out.append(check("field_prompt", ok, detail))

    # temperature
    s0, t0, _ = post(base + [("language", lang), ("temperature", "0")], clip)
    s0b, t0b, _ = post(base + [("language", lang), ("temperature", "0")], clip)
    s1, t1, _ = post(base + [("language", lang), ("temperature", "1.0")], clip)
    repeat, differs = text_of(t0) == text_of(t0b), text_of(t1) != text_of(t0)
    out.append(
        check(
            "field_temperature",
            (s0, s0b, s1) == (200, 200, 200) and repeat and differs,
            f"temperature=0 twice: {'identical' if repeat else 'different'}; temperature=1.0: "
            f"{'differs' if differs else 'identical'}",
        )
    )

    # vad_filter
    vad_audio, gap_start, gap_end = vad
    s_on, on, _ = post(base + [("language", lang), ("vad_filter", "true")], vad_audio)
    s_off, off, _ = post(
        base + [("language", lang), ("vad_filter", "false")], vad_audio
    )
    if refusal(s_on, on, "unsupported_parameter", "vad_filter"):
        out.append(
            check(
                "field_vad",
                opts["expect_vad"] in ("no", "auto"),
                "vad_filter=true refused with 400 unsupported_parameter: the lane has no VAD model",
            )
        )
    elif s_on != 200 or s_off != 200:
        out.append(
            check(
                "field_vad",
                False,
                f"vad_filter=true answered {s_on}, vad_filter=false {s_off}",
            )
        )
    else:
        in_gap = segments_in(on, gap_start + 1.0, gap_end - 1.0)
        after = [
            s
            for s in (on.get("segments") or [])
            if float(s.get("start", 0)) >= gap_end - 1.0
        ]
        changed = [
            (s.get("start"), s.get("end")) for s in on.get("segments") or []
        ] != [(s.get("start"), s.get("end")) for s in off.get("segments") or []]
        out.append(
            check(
                "field_vad",
                opts["expect_vad"] != "no" and not in_gap and after and changed,
                f"vad_filter=true: {len(in_gap)} speech segments start inside the {gap_end - gap_start:.0f} s of silence, "
                f"{len(after)} start after it, segmentation {'differs from' if changed else 'equals'} vad_filter=false"
                + ("" if changed else " (the field was ignored)"),
            )
        )

    # word timestamps
    s_w, with_words, _ = post(
        base + [("language", lang), ("timestamp_granularities[]", "word")], clip
    )
    words = (with_words or {}).get("words") or []
    starts = [float(w.get("start", 0)) for w in words]
    s_j, as_json, _ = post(
        [("model", opts["model"]), ("response_format", "json"), ("language", lang)],
        clip,
    )
    s_r, refused, _ = post(
        [
            ("model", opts["model"]),
            ("response_format", "json"),
            ("language", lang),
            ("timestamp_granularities[]", "word"),
        ],
        clip,
    )
    out.append(
        check(
            "field_word_timestamps",
            s_w == 200
            and len(words) > 0
            and starts == sorted(starts)
            and s_j == 200
            and "words" not in (as_json or {})
            and refusal(
                s_r, refused, "invalid_field_value", "timestamp_granularities[]"
            ),
            f"verbose_json: {len(words)} words, starts {'ordered' if starts == sorted(starts) else 'out of order'}; "
            f"json: {'no' if 'words' not in (as_json or {}) else 'has'} words; word timestamps with json answered "
            f"{s_r} {error_of(refused).get('code', '')}".rstrip(),
        )
    )

    # refusals
    for name, field in (
        ("refuse_hotwords", "hotwords"),
        ("refuse_unknown", "kt_asr_parity_unknown"),
    ):
        status, doc, _ = post(
            base + [("language", lang), (field, "Kubernetes FHIR")], clip
        )
        out.append(
            check(
                name,
                refusal(status, doc, "unsupported_parameter", field),
                f"{field} answered {status} {error_of(doc).get('code', '')}".rstrip()
                + ("" if status != 200 else " (the field was ignored)"),
            )
        )
    return out


# ── subcommands ──────────────────────────────────────────────────────────


def cmd_reference(args):
    text = ami_reference(args.ami_words, args.meeting, args.start, args.end)
    if not text:
        print(f"no words for {args.meeting} in {args.ami_words}", file=sys.stderr)
        return 2
    with open(args.out, "w") as f:
        f.write(text + "\n")
    log(f"{args.out}: {len(text.split())} tokens, {len(normalize(text))} scored words")
    return 0


def cmd_score(args):
    ref = normalize(open(args.reference).read())
    cand_doc, base_doc = json.load(open(args.candidate)), json.load(open(args.baseline))
    cand = wer_row(ref, text_of(cand_doc))
    base = wer_row(ref, text_of(base_doc))
    checks = [
        parity_check(cand, base),
        repetition_check(cand_doc, args.max_repeat),
        baseline_check(base_doc, args.max_repeat),
    ]
    print(
        json.dumps(
            {
                "candidate": cand,
                "baseline": base,
                "checks": checks,
                "verdict": verdict_of(checks),
            },
            indent=1,
        )
    )
    return 0 if verdict_of(checks) == "PASS" else 1


def cmd_run(args):
    os.makedirs(args.out, exist_ok=True)
    params, frames = read_wav(args.audio)
    if (params.framerate, params.nchannels, params.sampwidth) != (16000, 1, 2):
        print("the fixture must be 16 kHz mono 16-bit PCM WAV", file=sys.stderr)
        return 2
    minutes = len(frames) / 2 / 16000 / 60
    ref_words = normalize(open(args.reference).read())
    checks = [
        check(
            "fixture_length",
            minutes >= args.min_minutes,
            f"{minutes:.1f} min (bar {args.min_minutes:g}), {len(ref_words)} reference words",
        )
    ]
    summary = {
        "audio": args.audio,
        "minutes": round(minutes, 2),
        "started": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
    }
    audio = wav_bytes(params, frames)
    extra = [tuple(f.split("=", 1)) for f in args.candidate_field]

    log(f"candidate: {args.asr_model} at {args.asr_url}")
    t0 = time.monotonic()
    status, cand_doc, raw = transcribe(
        args.asr_url, [("model", args.asr_model), ("response_format", "verbose_json"), ("language", args.language)] + extra,
        audio, args.timeout,
    )  # fmt: skip
    summary["candidate_s"] = round(time.monotonic() - t0, 1)
    open(os.path.join(args.out, "candidate.json"), "wb").write(raw)
    if status != 200 or not text_of(cand_doc):
        print(f"candidate answered {status}: {raw[:300]!r}", file=sys.stderr)
        return 2
    cand = wer_row(ref_words, text_of(cand_doc))
    log("candidate WER %.2f %% in %.1f s" % (100 * cand["wer"], summary["candidate_s"]))
    summary["candidate"] = cand

    # The field checks run before the baseline: it takes about as long as the
    # fixture on CPU, and fields.json is on disk before it starts.
    field_results = []
    if not args.skip_fields:
        clip_s = min(args.field_clip_s, minutes * 60)
        clip = wav_bytes(params, cut(params, frames, 0, clip_s))
        vad = vad_clip(params, frames, clip_s / 2, args.vad_gap_s)
        url = args.fields_url or args.asr_url
        log(f"field checks on a {clip_s:.0f} s clip at {url}")
        fields = field_checks(
            lambda f, a: transcribe(url, f, a, args.timeout),
            clip,
            vad,
            {
                "model": args.asr_model,
                "language": args.language,
                "language_names": {args.language, args.language_name},
                "other_language": args.other_language,
                "other_language_names": {args.other_language, args.other_language_name},
                "prompt": args.prompt,
                "prompt_expect": args.prompt_expect,
                "expect_vad": args.expect_vad,
            },
        )
        json.dump(fields, open(os.path.join(args.out, "fields.json"), "w"), indent=1)
        field_results = fields

    if args.baseline_json:
        base_doc = json.load(open(args.baseline_json))
    else:
        log(f"baseline: {args.baseline_model} at {args.baseline_url}")
        t0 = time.monotonic()
        status, base_doc, raw = transcribe(
            args.baseline_url,
            [("model", args.baseline_model), ("response_format", "verbose_json"), ("language", args.language)]
            + [tuple(f.split("=", 1)) for f in args.baseline_field],
            audio, args.baseline_timeout,
        )  # fmt: skip
        summary["baseline_s"] = round(time.monotonic() - t0, 1)
        open(os.path.join(args.out, "baseline.json"), "wb").write(raw)
        if status != 200 or not text_of(base_doc):
            print(f"baseline answered {status}: {raw[:300]!r}", file=sys.stderr)
            return 2
    base = wer_row(ref_words, text_of(base_doc))
    log("baseline WER %.2f %%" % (100 * base["wer"]))
    summary["baseline"] = base
    checks.append(parity_check(cand, base))
    checks.append(repetition_check(cand_doc, args.max_repeat))
    checks.append(baseline_check(base_doc, args.max_repeat))
    checks.extend(field_results)

    summary["checks"] = checks
    summary["verdict"] = verdict_of(checks)
    summary["warnings"] = [
        c["name"] for c in checks if not c["pass"] and not c.get("gate", True)
    ]
    json.dump(summary, open(os.path.join(args.out, "summary.json"), "w"), indent=1)
    for c in checks:
        state = "pass" if c["pass"] else ("FAIL" if c.get("gate", True) else "WARN")
        log("%-22s %s  %s" % (c["name"], state, c["detail"]))
    log(
        f"verdict {summary['verdict']}"
        + (
            f" (warnings: {', '.join(summary['warnings'])})"
            if summary["warnings"]
            else ""
        )
    )
    return 0 if summary["verdict"] == "PASS" else 1


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)

    ref = sub.add_parser(
        "reference", help="reference transcript from AMI word annotations"
    )
    ref.add_argument(
        "--ami-words",
        required=True,
        help="directory with <meeting>.<speaker>.words.xml",
    )
    ref.add_argument("--meeting", required=True)
    ref.add_argument("--start", type=float, default=0.0)
    ref.add_argument("--end", type=float, required=True)
    ref.add_argument("--out", required=True)
    ref.set_defaults(func=cmd_reference)

    score = sub.add_parser("score", help="score saved transcripts")
    score.add_argument("--reference", required=True)
    score.add_argument("--candidate", required=True)
    score.add_argument("--baseline", required=True)
    score.add_argument("--max-repeat", type=int, default=25)
    score.set_defaults(func=cmd_score)

    run = sub.add_parser("run", help="transcribe, score and run the field checks")
    run.add_argument("--audio", required=True, help="16 kHz mono 16-bit WAV")
    run.add_argument(
        "--reference", required=True, help="plain-text reference transcript"
    )
    run.add_argument(
        "--asr-url",
        required=True,
        help="candidate lane (its Service, for the whole fixture)",
    )
    run.add_argument("--asr-model", required=True)
    run.add_argument(
        "--fields-url", help="where the field checks go (the proxy); default --asr-url"
    )
    run.add_argument("--baseline-url", help="CPU faster-whisper")
    run.add_argument("--baseline-model", default="Systran/faster-whisper-large-v3")
    run.add_argument(
        "--baseline-json",
        help="a saved baseline verbose_json instead of a baseline run",
    )
    run.add_argument("--out", required=True)
    run.add_argument("--min-minutes", type=float, default=59.5)
    run.add_argument("--language", default="en")
    run.add_argument("--language-name", default="english")
    run.add_argument("--other-language", default="de")
    run.add_argument("--other-language-name", default="german")
    run.add_argument(
        "--prompt",
        default="Umm, let me think like, hmm... Okay, here's what I'm, like, thinking.",
    )
    run.add_argument(
        "--prompt-expect",
        help="a spelling the prompt must produce and the plain run must not",
    )
    run.add_argument("--expect-vad", choices=("yes", "no", "auto"), default="auto")
    run.add_argument("--candidate-field", action="append", default=[], metavar="NAME=VALUE",
                     help="extra field for the candidate's fixture run, e.g. vad_filter=true")  # fmt: skip
    run.add_argument("--baseline-field", action="append", default=[], metavar="NAME=VALUE",
                     help="extra field for the baseline's fixture run, as the consumers send it, e.g. vad_filter=true")  # fmt: skip
    run.add_argument(
        "--max-repeat",
        type=int,
        default=25,
        help="longest run of one repeated segment a transcript may have",
    )
    run.add_argument("--field-clip-s", type=float, default=60.0)
    run.add_argument("--vad-gap-s", type=float, default=15.0)
    run.add_argument("--skip-fields", action="store_true")
    run.add_argument("--timeout", type=float, default=900.0)
    run.add_argument("--baseline-timeout", type=float, default=7200.0)
    run.set_defaults(func=cmd_run)

    args = ap.parse_args(argv)
    if args.cmd == "run" and not (args.baseline_url or args.baseline_json):
        ap.error("run needs --baseline-url or --baseline-json")
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())
