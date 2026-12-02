#!/usr/bin/env bash
# KT-TTS-STREAM harness (matrix row gfx906-tts-stream-2026-12-01, feature E2a).
#
# Runs on cblevins-radeonvii against the proxy's ClusterIP. It changes nothing in the cluster: it
# sends speech requests through the proxy, probes the gte lane at its Service, reads the proxy's
# request counters and samples the card's compute queues. Tools: kt-tts-stream.py, beside it.
#
#   GOOS=linux GOARCH=amd64 GOWORK=off CGO_ENABLED=0 go build -o voice-loop ./cmd/voice-loop
#   scp voice-loop scripts/kt-tts-stream.sh scripts/kt-tts-stream.py cblevins-radeonvii:~/kt-tts/
#   ssh -f cblevins-radeonvii 'cd ~/kt-tts && nohup ./kt-tts-stream.sh run-$(date -u +%H%M) > run.log 2>&1'
#
# Phases, smallest first. PHASES picks them (default: all), e.g. PHASES="0" for the preflight only.
#   0  preflight, no load: both Models Ready, the proxy serves the lane as a speech lane, queues,
#      kernel log
#   b  baseline only (not in the default set): gte probed for four 60 s windows with no speech,
#      to see whether its p95 is steady enough to read B3 at all
#   1  canary: one two-word request
#   2  one 20-word sentence (also the request B1 discards)
#   3  B1: 20 sentences
#   4  B2-B4: gte probed throughout; 60 s off, then three passages with 60 s off after each
#   5  control: the passage's first segment as tokens only, three times, gte still probed
#
# Bars, and how they are read (the row has the full text):
#   B1 first audio byte <= 0.8 s p50 over the 20 sentences of phase 3
#   B2 real-time factor >= 1.2 (median of the 3 passages), each passage >= 60 s, no underrun in any
#   B3 gte p95 while a passage plays <= 1.2 x its p95 in the off windows around the passages, both
#      read on samples in which no other lane of the card served a request
#   B4 compute queues <= 24 in every 1 s sample, no new "oversubscribed" kernel line
#
# Stop between steps: touch ~/kt-tts/abort
set -euo pipefail

OUT=${1:?usage: kt-tts-stream.sh <output dir>}
HERE=$(cd "$(dirname "$0")" && pwd)
PROXY=${PROXY:-http://10.43.49.107}
SPEECH_MODEL=${SPEECH_MODEL:-orpheus-3b-radeonvii}
VOICE=${VOICE:-leo}
GTE=${GTE:-http://10.43.153.107:8000}
GTE_MODEL=${GTE_MODEL:-gte-qwen2-1p5b-radeonvii}
ORPHEUS=${ORPHEUS:-http://10.43.13.8:8000}
# Lanes whose requests do not disqualify a gte sample: gte itself and the small encoder.
TOLERATED=${TOLERATED:-gte-qwen2-1p5b-radeonvii bge-large-radeonvii}
PHASES=${PHASES:-0 1 2 3 4 5}
OFF_SECONDS=${OFF_SECONDS:-60}
VOICE_LOOP=${VOICE_LOOP:-$HERE/voice-loop}
TOOLS="python3 -I $HERE/kt-tts-stream.py"
KUBECTL=${KUBECTL:-sudo -n k3s kubectl}
ABORT=$HERE/abort
SENTENCE='The quick brown fox jumps over the lazy dog, and then it trots home along the quiet river before dusk.'

mkdir -p "$OUT"
cat >"$OUT/passage.txt" <<'TXT'
The ferry left the island a little after six, when the water was still the color of slate and the gulls had not yet decided to wake. Mara stood at the rail with a paper cup of coffee and watched the harbor lights go out one by one. She had made this crossing every week for eleven years, and she still counted the buoys as they passed. There were nine of them between the breakwater and the open channel. The fourth one leaned a little to the west, the way it always had. Behind her the engine settled into its long, even note, and the deck began to hum under her shoes. A man in a yellow coat was explaining the tide tables to his daughter, who was more interested in the wake. Somewhere below, a kettle whistled in the galley. By the time the sun cleared the far ridge, the mainland had turned from a gray line into a row of roofs and chimneys, and Mara could pick out the bakery by its blue door. She finished her coffee and folded the cup flat. The crossing took fifty minutes on a calm day. Today it would take fifty minutes exactly, and she found that she was glad of it. When the ramp came down she was the first one off, walking quickly, already thinking about bread.
TXT
# The passage's first two sentences: one segment for the pipeline, and the control's text.
cat >"$OUT/segment.txt" <<'TXT'
The ferry left the island a little after six, when the water was still the color of slate and the gulls had not yet decided to wake. Mara stood at the rail with a paper cup of coffee and watched the harbor lights go out one by one.
TXT

PROBE=""
SAMPLER=""
stop_children() {
	# Each child by its own pid. A bare `wait` would also wait for anything else this shell started.
	for pid in $PROBE $SAMPLER; do
		kill -TERM "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	done
	PROBE=""
	SAMPLER=""
}
trap stop_children EXIT

want() { case " $PHASES " in *" $1 "*) return 0 ;; esac; return 1; }
now() { date +%s.%N; }
# KT_TTS_DRY=1 is for trying the script against stub servers off the node: the two readings that
# need root on the node answer a fixed value instead.
queues() {
	if [ -n "${KT_TTS_DRY:-}" ]; then echo 18; return; fi
	sudo -n sh -c 'for f in /sys/class/kfd/kfd/proc/*/queues/*/type; do read t < "$f"; echo "$t"; done' | grep -c '^0$' || true
}
oversubscribed() {
	if [ -n "${KT_TTS_DRY:-}" ]; then echo 0; return; fi
	sudo -n dmesg | grep -ci oversubscribed || true
}
check() {
	# Between steps: the abort file, the queue budget and the kernel log.
	if [ -e "$ABORT" ]; then echo "abort file present: stopping"; exit 3; fi
	local q o
	q=$(queues); o=$(oversubscribed)
	if [ "$q" -gt 24 ] || [ "$o" -gt "$O0" ]; then
		echo "ABORT: compute queues $q, oversubscribed lines $o (was $O0)"; exit 4
	fi
}
speak() { # label, text flag, text, format, output audio -> appends the client's JSON line to $5
	local label=$1 flag=$2 text=$3 fmt=$4 log=$5 audio=${6:-} s e out
	s=$(now)
	# The whole output is taken before its first line is cut: a pipe into `head` would end the
	# client with SIGPIPE while it prints its summary, and fail the step.
	out=$("$VOICE_LOOP" -proxy "$PROXY" -tts-model "$SPEECH_MODEL" -voice "$VOICE" -format "$fmt" "$flag" "$text" \
		-repeat 1 -json -out "$audio")
	e=$(now)
	printf '%s\n' "$out" | sed -n 1p >>"$log"
	printf '%s\t%s\t%s\n' "$label" "$s" "$e" >>"$OUT/runs.tsv"
	tail -1 "$log"
}
off() { # label: nothing is sent to the speech lanes for OFF_SECONDS
	local s; s=$(now); sleep "$OFF_SECONDS"
	printf '%s\t%s\t%s\n' "$1" "$s" "$(now)" >>"$OUT/runs.tsv"
}

rm -f "$ABORT"
: >>"$OUT/runs.tsv"
Q0=$(queues)
O0=$(oversubscribed)

if want 0; then
	echo "== phase 0: preflight (no load)"
	# The lanes are read from their Models on the node, not from GET /v1/models/{name}: both are
	# de-advertised (spec.litellm.enabled false), and the proxy answers 404 for such a lane's
	# descriptor even while it serves.
	$KUBECTL -n flexinfer-system get models.ai.flexinfer "$SPEECH_MODEL" -o json >"$OUT/speech-model.json"
	DECODE_MODEL=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["metadata"].get("annotations", {}).get("flexinfer.ai/speech-decode-model", ""))' "$OUT/speech-model.json")
	[ -n "$DECODE_MODEL" ] || { echo "ABORT: $SPEECH_MODEL has no flexinfer.ai/speech-decode-model annotation: the lane MR is not applied"; exit 2; }
	$KUBECTL -n flexinfer-system get models.ai.flexinfer "$DECODE_MODEL" -o json >"$OUT/decode-model.json"
	for f in speech-model decode-model; do
		phase=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get("status", {}).get("phase", ""))' "$OUT/$f.json")
		[ "$phase" = Ready ] || { echo "ABORT: $f is $phase, not Ready"; exit 2; }
	done
	# The live proxy must see the lane as a speech lane. A voice it does not have is refused before
	# any lane is called, so this generates nothing.
	code=$(curl -s -m 10 "$PROXY/v1/audio/speech" -H 'Content-Type: application/json' \
		-d "{\"model\":\"$SPEECH_MODEL\",\"input\":\"x\",\"voice\":\"kt-preflight\"}" |
		python3 -I -c 'import json,sys; print((json.load(sys.stdin).get("error") or {}).get("code", ""))' 2>/dev/null || true)
	[ "$code" = voice_not_found ] || { echo "ABORT: the proxy does not serve $SPEECH_MODEL as a speech lane (expected 400 voice_not_found, got ${code:-another answer})"; exit 2; }
	# GitLab CI job pods run on this node and take its CPUs in bursts (load average 10-15 on
	# 2026-12-02); the decoder runs on the same CPUs. ALLOW_CI=1 runs anyway.
	CI_PODS=$($KUBECTL -n ci-jobs get pods --field-selector "spec.nodeName=$(hostname)" --no-headers 2>/dev/null | grep -c Running || true)
	LOAD1=$(cut -d' ' -f1 /proc/loadavg 2>/dev/null || echo 0)
	if [ "$CI_PODS" -gt 0 ] && [ -z "${ALLOW_CI:-}" ]; then
		echo "ABORT: $CI_PODS CI job pod(s) running on this node (1-minute load $LOAD1); wait for the pipelines to finish"; exit 2
	fi
	echo "CI job pods on the node: $CI_PODS, 1-minute load $LOAD1"
	echo "speech lane $SPEECH_MODEL, decode lane $DECODE_MODEL, compute queues $Q0, oversubscribed lines $O0"
	[ "$Q0" -le 21 ] || { echo "ABORT: the card holds $Q0 compute queues before the run; expected 18 with every on-demand lane idle"; exit 2; }
	python3 -I - "$OUT/meta.json" "$SPEECH_MODEL" "$DECODE_MODEL" "$O0" "$Q0" $TOLERATED <<'PY'
import json, sys
out, speech, decode, o0, q0, *tolerated = sys.argv[1:]
json.dump({"speech_model": speech, "decode_model": decode, "tolerated_lanes": tolerated,
           "oversubscribed_before": int(o0), "oversubscribed_after": int(o0), "queues_before": int(q0)}, open(out, "w"))
PY
fi
[ -e "$OUT/meta.json" ] || { echo "run phase 0 first"; exit 2; }

if want b; then
	echo "== phase b: gte baseline only, four windows of $OFF_SECONDS s, no speech"
	check
	$TOOLS probe --base "$GTE" --model "$GTE_MODEL" --out "$OUT/gte-probe.jsonl" >>"$OUT/probe.log" 2>&1 &
	PROBE=$!
	$TOOLS context --proxy "$PROXY" --out "$OUT/context.jsonl" >>"$OUT/context.log" 2>&1 &
	SAMPLER=$!
	for i in 1 2 3 4; do off "base:$i"; done
	stop_children
	$TOOLS baseline "$OUT"
fi
if want 1; then
	echo "== phase 1: canary, one two-word request"
	check
	speak canary -speak 'Hello there.' wav "$OUT/canary.jsonl" "$OUT/canary.wav"
fi
if want 2; then
	echo "== phase 2: one 20-word sentence (discarded by B1)"
	check
	speak warmup -speak "$SENTENCE" wav "$OUT/warmup.jsonl" "$OUT/sentence.wav"
fi
if want 3; then
	echo "== phase 3 (B1): 20 sentences"
	for i in $(seq 1 20); do
		check
		speak "b1:$i" -speak "$SENTENCE" pcm "$OUT/b1.jsonl" "" >/dev/null
	done
	python3 -I -c "import json,statistics,sys; r=[json.loads(l) for l in open(sys.argv[1])]; print('first audio ms: p50 %.0f max %.0f over %d' % (statistics.median(x['first_audio_ms'] for x in r), max(x['first_audio_ms'] for x in r), len(r)))" "$OUT/b1.jsonl"
fi
if want 4 || want 5; then
	check
	$TOOLS probe --base "$GTE" --model "$GTE_MODEL" --out "$OUT/gte-probe.jsonl" >>"$OUT/probe.log" 2>&1 &
	PROBE=$!
	$TOOLS context --proxy "$PROXY" --out "$OUT/context.jsonl" >>"$OUT/context.log" 2>&1 &
	SAMPLER=$!
fi
if want 4; then
	echo "== phase 4 (B2-B4): $OFF_SECONDS s off, then three passages with $OFF_SECONDS s off after each"
	off off:0
	for i in 1 2 3; do
		check
		speak "on:$i" -speak-file "$OUT/passage.txt" wav "$OUT/b2.jsonl" "$OUT/passage-$i.wav"
		off "off:$i"
	done
fi
if want 5; then
	echo "== phase 5 (control): the first segment as tokens only, three times"
	for i in 1 2 3; do
		check
		s=$(now)
		$TOOLS tokens --base "$ORPHEUS" --model "$SPEECH_MODEL" --voice "$VOICE" --text-file "$OUT/segment.txt" | tee -a "$OUT/control.jsonl"
		printf 'control:%s\t%s\t%s\n' "$i" "$s" "$(now)" >>"$OUT/runs.tsv"
		sleep 20
	done
fi
stop_children

python3 -I - "$OUT/meta.json" "$(oversubscribed)" "$($KUBECTL -n flexinfer-system get deploy flexinfer-proxy -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)" <<'PY'
import json, sys
m = json.load(open(sys.argv[1])); m["oversubscribed_after"] = int(sys.argv[2]); m["proxy_image"] = sys.argv[3] or None
json.dump(m, open(sys.argv[1], "w"))
PY
if want 4; then
	$TOOLS verdict "$OUT"
fi
touch "$OUT/done"
