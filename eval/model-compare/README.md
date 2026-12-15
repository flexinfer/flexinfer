# model-compare — quality + performance eval for served LLMs

A focused, **deterministically-scored** comparison harness for two (or more)
OpenAI-compatible models served by flexinfer. It fills the gap left by
`cmd/flexinfer-bench` (throughput + substring coherence only): it measures
**answer quality** across categories AND **performance** (TTFT, decode tok/s)
in one side-by-side run — with **no LLM judge** (every item is checkable).

## What it measures

- **Quality** — `prompts.json` is a set of objective items across
  `arithmetic, factual, reasoning, logic, instruction, code`. Each item declares
  `expect` + a `mode` (`contains` / `all` / `exact` / `verbatim`). The model's **final answer
  is scored after stripping reasoning** (`reasoning_content` is taken from the
  stream when the backend separates it, and any residual `<think>…</think>` is
  removed), so reasoning and non-reasoning models are judged on the same ground.
- **Performance** — a fixed-length streamed generation gives p50 **TTFT** and
  **decode tok/s** (over `--perf-iters`), plus the p50 per-item quality latency.

Output: `<out-prefix>.json` (full per-item detail) + `<out-prefix>.md`
(summary + per-category + per-item ✓/✗ tables). The JSON records the run's
`max_tokens` and `extra_body`, and per item `reasoning_chars` (reasoning text
length, whether the server separated it or the model left it inline in
`<think>…</think>`) and `finish_reason`. An item with `finish_reason: length`
ran out of budget; the summary counts them as "Cut off at max tokens".

Score modes:

- `contains` / `all` — any / every expected string appears as whole words in
  the normalized answer (lower-cased, punctuation dropped).
- `exact` — the answer equals an expected string once both are reduced to
  lower-case letters and digits. Signs, decimal points and spaces are dropped,
  so `-4 1` and `41` match; use it for plain integers.
- `verbatim` — for program output: case, punctuation and signs count. Only
  outer whitespace, one wrapping code fence or pair of backticks, and runs of
  whitespace are normalized.
- `json` — the answer is parsed as JSON (one wrapping code fence is removed;
  any other text around it is a parse failure, as it would be for a caller
  that hands the reply to `json.loads`). `expect` is then a list of checks,
  each `{"op", "value", "path"}`, and every one must hold. `path` is
  dot-separated object keys and list indexes, with `*` for every element of a
  list (`action_items.*.owner`). Ops: `eq` (strings compared after the
  `contains` normalization, numbers numerically, booleans and `null` exactly,
  lists in order), `in`, `num` (a number or numeric string such as `"$1,200"`,
  within `tol`, default 0), `keys` (exactly these keys), `set`, `len`,
  `contains` / `not_contains` (whole words), `max_words`, `bullets`.
  A parse failure is a miss and is also counted on its own: per item
  `json_parse_error`, and in the summary "JSON parse failures" (shown only
  when the set has json items).
- `checks` — the same checks, applied to the answer text (no `path`): for
  example planted facts with `contains`, a length limit with `max_words`, and
  `bullets` for "exactly N bullet points and nothing else".

An item may also carry what its caller would send: `system` (a system
message before the user message), `max_tokens` (its own budget, which wins
over `--max-tokens`) and `response_format` (added to the body; an
`--extra-body` key of the same name still wins). An item without them is sent
exactly as before. The summary's "Cut off share" row gives the items that
ended with `finish_reason: length` as a share of the set.

## Running it (in-cluster, zero-dep)

Runs with only the Python standard library, so it works inside any vLLM pod.
Targets the flexinfer proxy, which routes `/model/{name}/…` to each backend:

```bash
python3 compare.py \
  --base-url http://flexinfer-proxy.flexinfer-system.svc:80 \
  --url-template '{base}/model/{model}/v1/chat/completions' \
  --models gemma4-26b-a4b-gptq,qwen35-moe-reasoning-5930k \
  --dataset prompts.json --out-prefix results --perf-iters 3
```

The model name is used both for proxy routing and as the OpenAI `model` field.
The proxy also serves `{base}/v1/chat/completions` and routes on the `model`
field, which is the form the KT-QWEN4-TENANT row used.

### Thinking settings and sampling: `--extra-body`

`--extra-body JSON` is a JSON object merged into every request body, the
quality items and the perf requests alike. Its top-level keys are added or
override the defaults (`temperature: 0`, for example). It may not set `model`,
`messages`, `stream`, `stream_options` or `max_tokens`: use `--max-tokens` and
`--perf-tokens` for budgets. Without the flag the request bytes are exactly
what the harness sent before the flag existed.

Thinking is a per-request switch on the two XTX text lanes:

- Qwen4-35B-A3B (llama.cpp, `qwen4-35b-a3b-xtx`):
  `{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"low"}`.
  `reasoning_effort` takes `low`, `high` or `xhigh`; the template rejects
  `minimal`, `medium` and `max`.
- Qwen3.8-27B (vLLM, `qwen38-27b-xtx-warm-canary`):
  `{"chat_template_kwargs":{"enable_thinking":true}}`. vLLM returns the
  reasoning in `reasoning` / `reasoning_content`, which the harness reads.

Because the two lanes take different bodies, run one invocation per lane and
compare the two JSON files. A thinking-on comparison through the proxy:

```bash
PROXY=http://flexinfer-proxy.flexinfer-system.svc:80
for SET in code-hard math-hard; do
  python3 compare.py --base-url $PROXY --url-template '{base}/v1/chat/completions' \
    --models qwen4-35b-a3b-xtx --dataset prompts-$SET.json \
    --out-prefix $SET-qwen4-think --max-tokens 16384 --timeout 900 \
    --extra-body '{"chat_template_kwargs":{"enable_thinking":true},"reasoning_effort":"high"}'
  python3 compare.py --base-url $PROXY --url-template '{base}/v1/chat/completions' \
    --models qwen38-27b-xtx-warm-canary --dataset prompts-$SET.json \
    --out-prefix $SET-qwen38-think --max-tokens 16384 --timeout 900 \
    --extra-body '{"chat_template_kwargs":{"enable_thinking":true}}'
done
```

`--url-template '{base}/model/{model}/v1/chat/completions'` works the same way.
Calling a lane by name starts it if it is parked, and that can park another
lane on the same GPU; on the XTX that needs the owner's go. Give thinking a
large budget: an item cut off mid-thought scores the reasoning's last line,
and its `finish_reason` shows `length`. Thinking runs also take minutes per
item, so raise `--timeout`.
To hit a model's Service directly instead of the proxy, pass e.g.
`--base-url http://qwen35-moe-reasoning-5930k.flexinfer-system.svc:8000`
`--url-template '{base}/v1/chat/completions'`.

## Datasets / tiers

- `prompts.json` — **easy/objective** tier (basic arithmetic, factual, simple
  reasoning). Run with the default `--max-tokens 1024`.
- `prompts-hard.json` — **hard** tier (multi-step word problems, combinatorics,
  number theory, counting, logic traps). Run with `--max-tokens 2048` (hard
  items legitimately need more reasoning):
  `python3 compare.py ... --dataset prompts-hard.json --out-prefix hard --max-tokens 2048`

- `prompts-code.json` — **code-reading** tier, 27 items: what a short Python
  program prints (mode `exact`). Written for KT-QWEN4-TENANT (2026-12-14).
- `prompts-code-hard.json` and `prompts-math-hard.json` — **hard tiers for
  thinking on**, below.
- `prompts-code-hard-2.json` and `prompts-math-hard-2.json` — **held-out
  hard sets** for a pre-registered gate, below. Do not run them against a lane
  outside that gate.
- `prompts-workhorse.json` — **workhorse-shaped work**, thinking off, below.

### Hard tiers for thinking-on comparisons

With thinking on, Qwen4-35B-A3B scored 107/107 and Qwen3.8-27B 106/107 over
`prompts.json`, `prompts-hard.json`, `prompts-heldout.json` and
`prompts-code.json`, so those sets no longer separate strong models. Two sets
were written fresh on 2026-12-14 for that case. Both are built by scripts in
`gen/`, and no expected answer is written by hand:

| set | items | mode | what it asks | sha256 of the file |
|---|---|---|---|---|
| `prompts-code-hard.json` | 31 | `verbatim` | the one-line output of a 15 to 40 line Python 3 program: closures, generators and `send`, mutation through aliases, recursion, `__eq__`/`__hash__`, dict order, int and float edges, `finally`, string formatting | `87a2c8f30a2a545603082620107d31274d60888d5b6ce896a3aa33511b28f739` |
| `prompts-math-hard.json` | 32 | `exact` | multi-step counting, number theory, combinatorics, calendar, search and logic puzzles, each with one integer answer of at least 3 | `a1ec2b91c1d2e1495a6c93c54a53759f8b0361e19dea54403e10cb56c3d68239` |

- `gen/build_code_hard.py` runs each program under Python 3.12 with
  `python3 -I` from an empty scratch directory, three times, and takes its
  stdout as the answer. A program must print one line of at most 72
  characters, write nothing to stderr, and print the same thing every run.
  None depends on hash seeds, time or the platform.
- `gen/build_math_hard.py` computes each answer by brute force or exhaustive
  search, asserts that each logic puzzle has exactly one solution, and refuses
  any answer below 3.
- A set file cannot hold its own sha256, so each set's `description` gives the
  sha256 of its `items` array as canonical JSON (`sort_keys`, no spaces,
  ASCII). The whole file's sha256 is in the table above.

### Held-out hard sets (set 2)

Once both XTX lanes had run the first hard sets with thinking on, Qwen4's
thinking default was tuned from those results, so they can no longer serve as
an unbiased gate. Two more sets were written on 2026-12-14 for the
pre-registered gate KT-QWEN4-TENANT-THINK, under the same rules. No program or
problem in them is a rewording or variant of an item in the first sets, and
the unit tests check that the pairs share no id, slug or prompt. Keep them
unseen: run them only as part of that gate.

| set | items | mode | what it asks | sha256 of the file |
|---|---|---|---|---|
| `prompts-code-hard-2.json` | 31 | `verbatim` | the one-line output of a 15 to 40 line Python 3 program: slice assignment, MRO and `super()`, descriptors, `__getattr__`, context managers, decorator order, chained comparisons, `collections`/`heapq`/`bisect`/`itertools`, `Fraction`, dataclasses, enums, `lru_cache`, unpacking order, `except*`, `match`, `int()` parsing, bytes, `re`, `copy`, and small interpreters | `0d959b8b846e3e8e4c3a2af79e3e46f3086bf37debf83ff4cfdfb8597df7dbfc` |
| `prompts-math-hard-2.json` | 32 | `exact` | harder multi-step problems: Burnside counting, exact expectations, card hands, BFS puzzles (knight, four-peg Hanoi, sliding tiles, a grid where the cheapest path must double back), graph colourings and spanning trees, games, a cryptarithm and a logic grid, each with one integer answer of at least 3 | `72db124769e17a2baa24cbde1db7281d7b70bf22b58c58693d136dd02f5cb4f0` |

`gen/build_code_hard_2.py` reuses the runner in `gen/build_code_hard.py`, and
`gen/build_math_hard_2.py` the uniqueness check in `gen/build_math_hard.py`.
Item ids are `codeh2-NN` and `mathh2-NN`.

Rebuild a set, or prove the checked-in file matches a fresh build:

```bash
python3 gen/build_code_hard.py --check     # needs Python 3.12
python3 gen/build_math_hard.py --check
python3 gen/build_code_hard_2.py --check   # needs Python 3.12
python3 gen/build_math_hard_2.py --check
python3 gen/build_workhorse.py --check
python3 -m unittest discover -s . -p 'test_*.py'
```

CI's `model_compare_test` job runs all of these on every change under
`eval/model-compare/`. If you change a program or a problem, rebuild without
`--check` and update the tables above. Changing a held-out set after its gate
is frozen breaks the gate's pinned sha256.

### Workhorse set (thinking off)

`prompts-workhorse.json` is for one decision: on the work the always-on
workhorse lane actually does, is Qwen4-35B-A3B with thinking off at least as
good as Qwen3.8-27B with thinking off? The sets above are general (arithmetic,
logic, code reading) and either at the ceiling or off the lane's profile; the
workhorse does almost no code reading. Its 7-day traffic: prompt tokens p50
740, p90 4.4K, p99 13.6K; answers p50 307 tokens; most requests cap
`max_tokens` at 300 to 700, 18 % end on `length`, 9 % send a `json_schema`
`response_format`, and most send no thinking field.

Each item is a job of the shape one of the lane's callers sends, with that
caller's system prompt, its own `max_tokens` and, where the caller uses one,
a `response_format` (`json_object`, or `json_schema` with `strict: true`). No
item sets a thinking field. Scoring needs no judge: `json` items check named
fields, `checks` items check planted facts plus a length or format rule (never
style), and router items must answer with the label alone (`exact`).

| shape (`category`) | items | what it asks |
|---|---|---|
| `router` | 10 | one route label from six, label only, `max_tokens` 256; tempting wrong routes are settled by rules in the system prompt |
| `news` | 10 | article summary as a JSON object with fixed keys (decision date versus publication and later dates; amount versus earlier figures); a digest with exactly one bullet per item; the final vote on a named motion from council minutes (amendment votes, deferrals, defeated motions; strict schema) |
| `jobs` | 10 | posting to a strict schema (work-mode enum, base pay without bonuses or company averages, required versus preferred skills, minimum versus preferred years); fit classification by stated rules; short tailored text with required and banned words and a word limit |
| `operator` | 12 | backlog triage label and priority (a security issue that looks like a feature); pass/fail against numbered criteria with the first failed criterion; grounding: is the claim supported (close but unsupported claims, one support buried mid-document) |
| `hud` | 9 | summarise an event stream in 2 or 3 sentences (planted service, count and version); action items with owners and resolved due dates (done, declined and handed-over tasks); incident order by severity then start time |
| `health` | 9 | HL7 v2 ADT message to a strict schema: MRN versus account number, admit time versus message time and discharge time, allergy codes and severities; four items pick one message out of a batch by control ID |
| `election` | 8 | winner, margin, totals and turnout from tables of results (`max_tokens` 700); the large tables need the sum of one district's 3 to 6 precincts |
| `persona` | 4 | a 23K to 41K-token journal with a question about a fact stated once near the start, and a near-miss distractor stated once near the end |

| prompt size (estimated tokens) | items |
|---|---|
| under 1K | 38 |
| 1K to 5K | 23 |
| 5K to 15K | 7 |
| 20K to 50K | 4 |

72 items, 47 `json` (17 with a strict `json_schema`, 26 with `json_object`,
4 asked for JSON in the prompt only), 15 `checks`, 10 `exact`. File sha256
`9f187569b52b011d32c57a159101cb73cd7c9dc2fed95b45204bace574e668b1`
(`9f187569b52b`); the description holds the sha256 of the items array.
It has never been run on a lane.

`gen/build_workhorse.py` writes the set. Every name, place and organisation
is invented, every fact a check depends on is planted by the script, and long
prompts are seeded filler from `gen/babble.py` with no digits, no number words
and none of the item's key terms. Sizes are estimated without a tokenizer
(digits count one token each, other punctuation a half, the rest a quarter)
with margins inside each band. Each item carries `reference_answer`, a
known-good reply the tests score as a hit; the harness never sends or scores
it. `test_workhorse.py` checks every item's shape and schema, recomputes the
election sums, incident orders and HL7 fields from the prompt text alone, and
scores a hand-written right and wrong answer for each kind.

Run it once per lane with thinking off, through the proxy. Leave
`--max-tokens` alone: each item's own budget wins.

```bash
PROXY=http://flexinfer-proxy.flexinfer-system.svc:80
for LANE in qwen4-35b-a3b-xtx qwen38-27b-xtx-warm-canary; do
  python3 compare.py --base-url $PROXY --url-template '{base}/v1/chat/completions' \
    --models $LANE --dataset prompts-workhorse.json \
    --out-prefix workhorse-$LANE-nothink --timeout 600 \
    --extra-body '{"chat_template_kwargs":{"enable_thinking":false}}'
done
```

Compare overall accuracy, accuracy by `category`, "JSON parse failures" and
"Cut off share" across the two JSON files. Calling a parked lane by name
starts it, which on the XTX needs the owner's go.

See `results/` for the 2026-06-17 runs and `FINDINGS-*.md` for the two-tier
takeaway (short version: the fast lane wins easy/objective work outright; on hard
work the two lanes tie overall but are *complementary* — reasoning wins logic
traps + multi-step, the fast lane wins direct-recall/enumeration — so **route by
task** rather than picking one).

## Task-router (`router.py`) + offline validation (`route_analysis.py`)

The "route by task" finding is actualized as a zero-dependency, **content-only**
classifier — no model call, ~no added latency:

```bash
python3 router.py "How many seconds are there in 2.5 hours?"   # -> fast
python3 router.py "If 4 hens lay 4 eggs in 4 days, how many do 8 hens lay in 8?"  # -> reasoning
python3 router.py --selftest          # pins intended routings (10/10)
python3 router.py --dataset prompts-hard.json   # routing table for a dataset
```

Rules (derived from the observed failure modes, fast→reasoning escalation only
where it pays): counting/enumeration & unit-conversion → **fast** (reasoning
over-enumerates / misreads units); abstract symbolic syllogisms → **fast**
(reasoning over-thinks them); concrete multi-step / trap word problems →
**reasoning**; everything else → **fast** (default).

`route_analysis.py` measures the router **offline** against the real per-item
correctness (`results/per-item-2026-06-17.json`) — no model calls:

```bash
python3 route_analysis.py --out results/FINDINGS-router-2026-06-17.md
```

On the 2026-06-17 set the two lanes' errors are not just disjoint but
**content-separable**, so the router recovers the full oracle:

| strategy | accuracy (56 items) | mean answer latency |
|---|---|---|
| fast-only | 94.6% | 0.14s |
| reasoning-only | 92.9% | 4.92s |
| **routed** | **100.0%** | **1.46s** (25% → reasoning) |
| oracle | 100.0% | — |

That table is an *in-sample* fit (the rules encode failure modes seen on that
set), so it was validated on a held-out tier:

### Held-out validation (the generalization kill-test) — PASSED 2026-06-17

`prompts-heldout.json` is **24 fresh items written after `router.py` was frozen**
(MR !635) and never used to tune it. Run live on both lanes, then analyzed
out-of-sample:

```bash
python3 route_analysis.py --peritem results/per-item-heldout-2026-06-17.json \
  --out results/FINDINGS-router-heldout-2026-06-17.md
```

| strategy | accuracy (24 unseen items) | mean answer latency |
|---|---|---|
| fast-only | 95.8% | 0.13s |
| reasoning-only | 91.7% | 4.44s |
| **routed** | **100.0%** | **1.57s** (33% → reasoning) |
| oracle | 100.0% | — |

The frozen router routed **every** unseen item to a correct lane — including the
three discriminators: `wp-7` (overtime, fast slipped) → reasoning ✓; `cnt-1`
(digit count, reasoning over-enumerated 40.9s) → fast ✓; `cmb-1` (LEVEL
arrangements, reasoning answered 60) → fast ✓. So the content-separability of the
two lanes' errors **generalizes out of sample** — it is not an artifact of
fitting the tuning set. See `results/FINDINGS-router-heldout-2026-06-17.md`.

**Remaining caveat:** still a small set written by the same author who knows the
rules. A larger third-party / adversarial held-out set is the next confidence
step before wiring the router into the proxy for production traffic.

## Notes & caveats

- This is an **as-deployed** comparison: each model runs at its production config
  (context length, batching, spec-decoding, quant), which is the meaningful
  real-world signal — not an isolated apples-to-apples kernel benchmark.
- Reasoning models spend tokens "thinking", so their **per-answer latency is
  higher** even at equal decode tok/s; the harness reports both so the trade-off
  is visible (`reasoning_tokens_approx` per item in the JSON).
- The item set is intentionally small and objective (fast, reproducible, no
  judge). Extend `prompts.json` to add categories; scoring stays deterministic.
- `mode: exact` is strict (the normalized answer must equal the expected token) —
  it doubles as an instruction-following test.
