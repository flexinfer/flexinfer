#!/usr/bin/env bash
# KT-TTS-STREAM harness (matrix row gfx906-tts-stream-2026-12-01, feature E2a).
#
# Runs on cblevins-radeonvii against the proxy's ClusterIP. It changes nothing
# in the cluster: it sends speech requests through the proxy, probes the gte
# lane at its Service, and samples the card's compute queues.
#
#   GOOS=linux GOARCH=amd64 GOWORK=off CGO_ENABLED=0 go build -o voice-loop ./cmd/voice-loop
#   scp voice-loop scripts/kt-tts-stream.sh cblevins-radeonvii:~/kt-tts/
#   ssh cblevins-radeonvii '~/kt-tts/kt-tts-stream.sh ~/kt-tts/out-$(date -u +%H%M)'
#
# Bars (written before any run; see the row):
#   B1 first audio byte <= 0.8 s p50, 20-word sentence, 20 requests after 1 discarded
#   B2 real-time factor >= 1.2 (median of 3) over a passage of >= 60 s, no underrun in any run
#   B3 gte p95 during B2 <= 1.2 x its p95 in the 60 s before
#   B4 compute queues <= 24 in every 1 s sample, no new "oversubscribed" kernel line
set -euo pipefail

OUT=${1:?usage: kt-tts-stream.sh <output dir>}
PROXY=${PROXY:-http://10.43.49.107}
SPEECH_MODEL=${SPEECH_MODEL:-orpheus-3b-radeonvii}
VOICE=${VOICE:-leo}
GTE=${GTE:-http://10.43.153.107:8000}
GTE_MODEL=${GTE_MODEL:-gte-qwen2-1p5b-radeonvii}
VOICE_LOOP=${VOICE_LOOP:-$(dirname "$0")/voice-loop}
SENTENCE='The quick brown fox jumps over the lazy dog, and then it trots home along the quiet river before dusk.'

mkdir -p "$OUT"
cat >"$OUT/passage.txt" <<'TXT'
The ferry left the island a little after six, when the water was still the color of slate and the gulls had not yet decided to wake. Mara stood at the rail with a paper cup of coffee and watched the harbor lights go out one by one. She had made this crossing every week for eleven years, and she still counted the buoys as they passed. There were nine of them between the breakwater and the open channel. The fourth one leaned a little to the west, the way it always had. Behind her the engine settled into its long, even note, and the deck began to hum under her shoes. A man in a yellow coat was explaining the tide tables to his daughter, who was more interested in the wake. Somewhere below, a kettle whistled in the galley. By the time the sun cleared the far ridge, the mainland had turned from a gray line into a row of roofs and chimneys, and Mara could pick out the bakery by its blue door. She finished her coffee and folded the cup flat. The crossing took fifty minutes on a calm day. Today it would take fifty minutes exactly, and she found that she was glad of it. When the ramp came down she was the first one off, walking quickly, already thinking about bread.
TXT

queues() {
	local n=0 f
	for f in /sys/class/kfd/kfd/proc/*/queues/*/type; do
		[ "$(sudo -n cat "$f" 2>/dev/null)" = 0 ] && n=$((n + 1))
	done
	echo "$n"
}
oversubscribed() { sudo -n dmesg | grep -ci oversubscribed || true; }

echo "== preflight"
for lane in "$SPEECH_MODEL"; do
	curl -sf -m 10 "$PROXY/v1/models/$lane" >"$OUT/descriptor-$lane.json"
done
python3 - "$OUT" "$SPEECH_MODEL" "$PROXY" <<'PY'
import json, sys, urllib.request
out, lane, proxy = sys.argv[1:4]
d = json.load(open(f"{out}/descriptor-{lane}.json"))["flexinfer"]
speech = d.get("speech")
assert speech, f"{lane} is not a speech lane (no flexinfer.speech in its descriptor)"
assert d["ready"], f"{lane} is not Ready (phase {d['phase']})"
dec = json.load(urllib.request.urlopen(f"{proxy}/v1/models/{speech['decode_model']}", timeout=10))["flexinfer"]
assert dec["ready"], f"decode lane {speech['decode_model']} is not Ready (phase {dec['phase']})"
print("speech lane", lane, "voices", speech["voices"], "decode lane", speech["decode_model"])
PY
Q0=$(queues)
O0=$(oversubscribed)
echo "compute queues before: $Q0, oversubscribed lines before: $O0"
[ "$Q0" -le 24 ] || { echo "card already over its queue budget; not starting"; exit 2; }

(while :; do echo "$(date -u +%s) $(queues)"; sleep 1; done) >"$OUT/queues.txt" &
SAMPLER=$!
PROBE=""
trap 'kill $SAMPLER ${PROBE:-} 2>/dev/null || true' EXIT

# gte probe: one short embedding every 0.5 s at the lane's Service, until its
# time is up or it is told to stop (SIGTERM); it writes its figures either way.
cat >"$OUT/gte_probe.py" <<'PY'
import json, signal, sys, time, urllib.request
base, model, seconds, out = sys.argv[1], sys.argv[2], float(sys.argv[3]), sys.argv[4]
stop = []
signal.signal(signal.SIGTERM, lambda *_: stop.append(1))
body = json.dumps({"model": model, "input": "ferry schedule for the morning crossing"}).encode()
lat, errors, end = [], 0, time.time() + seconds
while time.time() < end and not stop:
    t = time.perf_counter()
    try:
        urllib.request.urlopen(urllib.request.Request(base + "/v1/embeddings", data=body, headers={"Content-Type": "application/json"}), timeout=30).read()
        lat.append((time.perf_counter() - t) * 1000)
    except Exception:
        errors += 1
    time.sleep(max(0, 0.5 - (time.perf_counter() - t)))
lat.sort()
json.dump({"n": len(lat), "errors": errors, "p50_ms": lat[len(lat) // 2] if lat else None,
           "p95_ms": lat[int(len(lat) * 0.95)] if lat else None, "max_ms": lat[-1] if lat else None}, open(out, "w"))
PY
gte_probe() { python3 "$OUT/gte_probe.py" "$GTE" "$GTE_MODEL" "$1" "$2"; }

echo "== gte baseline (60 s)"
gte_probe 60 "$OUT/gte-baseline.json"
cat "$OUT/gte-baseline.json"; echo

echo "== B1: first audio, 20-word sentence (1 discarded + 20)"
"$VOICE_LOOP" -proxy "$PROXY" -tts-model "$SPEECH_MODEL" -voice "$VOICE" -format pcm -speak "$SENTENCE" -repeat 1 -json -out "" >"$OUT/b1-warmup.jsonl"
"$VOICE_LOOP" -proxy "$PROXY" -tts-model "$SPEECH_MODEL" -voice "$VOICE" -format pcm -speak "$SENTENCE" -repeat 20 -json -out "$OUT/sentence.pcm" >"$OUT/b1.jsonl"
tail -1 "$OUT/b1.jsonl"

echo "== B2-B4: passage, 3 runs, gte probed throughout"
python3 "$OUT/gte_probe.py" "$GTE" "$GTE_MODEL" 600 "$OUT/gte-during.json" &
PROBE=$!
"$VOICE_LOOP" -proxy "$PROXY" -tts-model "$SPEECH_MODEL" -voice "$VOICE" -format wav -speak-file "$OUT/passage.txt" -repeat 3 -json -out "$OUT/passage.wav" >"$OUT/b2.jsonl"
tail -1 "$OUT/b2.jsonl"
kill -TERM $PROBE 2>/dev/null || true
wait $PROBE 2>/dev/null || true
kill $SAMPLER 2>/dev/null || true
O1=$(oversubscribed)

python3 - "$OUT" "$O0" "$O1" <<'PY'
import json, statistics, sys
out, o0, o1 = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
rows = lambda name: [json.loads(l) for l in open(f"{out}/{name}") if l.strip()]
b1 = [r for r in rows("b1.jsonl") if "run" in r]
b2 = [r for r in rows("b2.jsonl") if "run" in r]
base = json.load(open(f"{out}/gte-baseline.json"))
during = json.load(open(f"{out}/gte-during.json"))
queues = [int(l.split()[1]) for l in open(f"{out}/queues.txt") if len(l.split()) == 2]
first_p50 = statistics.median(r["first_audio_ms"] for r in b1)
rtf = statistics.median(r["realtime_factor"] for r in b2)
underruns = sum(r["underruns"] for r in b2) + sum(int(r.get("server", {}).get("underruns", 0)) for r in b2)
audio = min(r["audio_seconds"] for r in b2)
v = {
    "b1_first_audio_p50_ms": first_p50, "b1_pass": first_p50 <= 800,
    "b2_realtime_factor_median": rtf, "b2_underruns_client_plus_server": underruns,
    "b2_passage_audio_seconds_min": audio, "b2_valid": audio >= 60, "b2_pass": rtf >= 1.2 and underruns == 0,
    "b3_gte_p95_baseline_ms": base["p95_ms"], "b3_gte_p95_during_ms": during["p95_ms"],
    "b3_gte_errors": base["errors"] + during["errors"],
    "b3_pass": during["p95_ms"] is not None and during["errors"] == 0 and during["p95_ms"] <= 1.2 * base["p95_ms"],
    "b4_queues_max": max(queues), "b4_oversubscribed_new_lines": o1 - o0, "b4_pass": max(queues) <= 24 and o1 == o0,
    "lanes": sorted({(r.get("model"), r.get("decode_model")) for r in b1 + b2}),
}
v["all_pass"] = all(v[k] for k in ("b1_pass", "b2_valid", "b2_pass", "b3_pass", "b4_pass"))
json.dump(v, open(f"{out}/verdict.json", "w"), indent=1)
print(json.dumps(v, indent=1))
PY
