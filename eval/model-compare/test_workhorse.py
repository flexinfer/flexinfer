#!/usr/bin/env python3
"""Offline checks for prompts-workhorse.json: every item is well formed, its
reference answer scores as a hit, the keys that can be recomputed from the
prompt text alone (election sums, incident order, HL7 fields) are recomputed
here without the generator's code, and for each kind of item a hand-written
right answer hits and a plausible wrong one misses. No model is called.

    python3 -m unittest discover -s eval/model-compare -p 'test_*.py'
"""
import json
import os
import re
import sys
import unittest

import compare

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(HERE, "gen"))
import setfile  # noqa: E402

with open(os.path.join(HERE, "prompts-workhorse.json")) as f:
    DS = json.load(f)
ITEMS = DS["items"]
BY_SLUG = {it["slug"]: it for it in ITEMS}

CAPS = {256, 300, 500, 600, 700, 1024, 2048}
THINKING_KEYS = (
    "chat_template_kwargs",
    "enable_thinking",
    "reasoning_effort",
    "thinking",
    "reasoning",
)
OPS = {
    "eq",
    "in",
    "num",
    "keys",
    "set",
    "len",
    "contains",
    "not_contains",
    "max_words",
    "bullets",
}
BANDS = {
    "lt1k": (0, 1000),
    "1k-5k": (1000, 5000),
    "5k-15k": (5000, 15000),
    "20k-50k": (20000, 50000),
}


def strict_schema_problems(s, where="schema"):
    """Problems with a JSON Schema as strict structured output accepts it:
    known types, every object closed with all properties required, arrays
    with an items schema, enums of strings."""
    out = []
    types = s.get("type")
    tl = types if isinstance(types, list) else [types]
    known = {"object", "array", "string", "integer", "number", "boolean", "null"}
    if not tl or any(t not in known for t in tl):
        out.append(f"{where}: bad type {types!r}")
    if "object" in tl:
        props = s.get("properties")
        if not isinstance(props, dict) or not props:
            out.append(f"{where}: object without properties")
            props = {}
        if sorted(s.get("required", [])) != sorted(props):
            out.append(f"{where}: required must list every property")
        if s.get("additionalProperties") is not False:
            out.append(f"{where}: additionalProperties must be false")
        for k, v in props.items():
            out += strict_schema_problems(v, f"{where}.{k}")
    if "array" in tl:
        if not isinstance(s.get("items"), dict):
            out.append(f"{where}: array without items")
        else:
            out += strict_schema_problems(s["items"], f"{where}[]")
    if "enum" in s:
        if not s["enum"] or not all(isinstance(e, str) for e in s["enum"]):
            out.append(f"{where}: enum must be non-empty strings")
    return out


def conforms(s, v):
    tl = s["type"] if isinstance(s["type"], list) else [s["type"]]
    for t in tl:
        if t == "null" and v is None:
            return True
        if t == "string" and isinstance(v, str):
            return "enum" not in s or v in s["enum"]
        if t == "integer" and isinstance(v, int) and not isinstance(v, bool):
            return True
        if t == "boolean" and isinstance(v, bool):
            return True
        if t == "array" and isinstance(v, list):
            return all(conforms(s["items"], x) for x in v)
        if t == "object" and isinstance(v, dict):
            return set(v) == set(s["properties"]) and all(
                conforms(s["properties"][k], v[k]) for k in v
            )
    return False


class WellFormedTest(unittest.TestCase):
    def test_size_and_ids(self):
        self.assertGreaterEqual(len(ITEMS), 60)
        self.assertLessEqual(len(ITEMS), 80)
        for key in ("id", "slug"):
            vals = [it[key] for it in ITEMS]
            self.assertEqual(len(vals), len(set(vals)), key)
        self.assertEqual(
            [it["id"] for it in ITEMS],
            [f"wh-{i:02d}" for i in range(1, len(ITEMS) + 1)],
        )

    def test_items_hash_in_description(self):
        self.assertIn(f"items sha256 {setfile.items_sha256(ITEMS)}", DS["description"])

    def test_every_item(self):
        for it in ITEMS:
            w = it["id"]
            self.assertIn(it["mode"], ("json", "checks", "exact"), w)
            self.assertTrue(it["expect"], w)
            self.assertIn(it["max_tokens"], CAPS, w)
            self.assertTrue(it["system"].strip() and it["prompt"].strip(), w)
            self.assertIsInstance(it["reference_answer"], str, w)
            blob = json.dumps(
                {
                    k: v
                    for k, v in it.items()
                    if k not in ("prompt", "system", "reference_answer")
                }
            )
            for k in THINKING_KEYS:
                self.assertNotIn(f'"{k}"', blob, w)
            if it["mode"] in ("json", "checks"):
                for c in it["expect"]:
                    self.assertIn(c["op"], OPS, w)
                    if it["mode"] == "checks":
                        self.assertNotIn("path", c, w)
            rf = it.get("response_format")
            if rf is not None:
                self.assertEqual(it["mode"], "json", w)
                self.assertIn(rf["type"], ("json_object", "json_schema"), w)
                if rf["type"] == "json_schema":
                    js = rf["json_schema"]
                    self.assertIs(js["strict"], True, w)
                    self.assertRegex(js["name"], r"^[a-z_]+$", w)
                    self.assertEqual(strict_schema_problems(js["schema"]), [], w)

    def test_reference_answers_hit_and_fit_their_schema(self):
        for it in ITEMS:
            ok, parse_failed = compare.score_detail(it, it["reference_answer"])
            self.assertTrue(ok, it["id"])
            self.assertFalse(parse_failed, it["id"])
            rf = it.get("response_format") or {}
            if rf.get("type") == "json_schema":
                self.assertTrue(
                    conforms(
                        rf["json_schema"]["schema"], json.loads(it["reference_answer"])
                    ),
                    it["id"],
                )

    def test_bands_follow_the_traffic(self):
        bands = {}
        for it in ITEMS:
            lo, hi = BANDS[it["band"]]
            self.assertTrue(lo <= it["approx_prompt_tokens"] < hi, it["id"])
            bands[it["band"]] = bands.get(it["band"], 0) + 1
        n = len(ITEMS)
        self.assertTrue(0.4 <= bands["lt1k"] / n <= 0.6, bands)
        self.assertTrue(0.25 <= bands["1k-5k"] / n <= 0.4, bands)
        self.assertTrue(4 <= bands["5k-15k"] <= 10, bands)
        self.assertIn(bands["20k-50k"], (3, 4), bands)

    def test_every_caller_shape_is_present(self):
        cats = {it["category"] for it in ITEMS}
        self.assertEqual(
            cats,
            {
                "news",
                "jobs",
                "operator",
                "hud",
                "router",
                "health",
                "election",
                "persona",
            },
        )
        for it in ITEMS:
            if it["category"] == "router":
                self.assertEqual((it["mode"], it["max_tokens"]), ("exact", 256))
            if it["category"] == "election":
                self.assertEqual(it["max_tokens"], 700)


class RecomputeTest(unittest.TestCase):
    """Keys recomputed from the prompt text, independently of the generator."""

    def expect(self, it, path):
        for c in it["expect"]:
            if c.get("path") == path:
                return c["value"]
        raise KeyError(path)

    def test_election_district_sums(self):
        for slug in (
            "election-district-sum-40",
            "election-district-sum-60",
            "election-district-sum-250",
        ):
            it = BY_SLUG[slug]
            dist = re.search(r"For the (\w+) district only", it["prompt"]).group(1)
            lines = [ln.split(" | ") for ln in it["prompt"].splitlines() if " | " in ln]
            head, rows = lines[0], lines[1:]
            names = head[4:]
            mine = [r for r in rows if r[1] == dist]
            self.assertGreaterEqual(len(mine), 3, slug)
            votes = {n: sum(int(r[4 + i]) for r in mine) for i, n in enumerate(names)}
            ranked = sorted(votes, key=lambda n: -votes[n])
            self.assertEqual(self.expect(it, "leader"), ranked[0], slug)
            self.assertEqual(self.expect(it, "leader_votes"), votes[ranked[0]], slug)
            self.assertEqual(self.expect(it, "second"), ranked[1], slug)
            self.assertEqual(
                self.expect(it, "ballots_cast"), sum(int(r[3]) for r in mine), slug
            )

    def test_incident_order(self):
        for slug in ("hud-rank-six", "hud-rank-seven-days", "hud-rank-long"):
            it = BY_SLUG[slug]
            rows = []
            for ln in it["prompt"].splitlines():
                m = re.match(
                    r"(INC-\d+) \| sev(\d) \| started ([\d-]+ [\d:]+) UTC "
                    r"\| (open|resolved)",
                    ln,
                )
                if m and m.group(4) == "open":
                    rows.append((int(m.group(2)), m.group(3), m.group(1)))
            self.assertEqual(
                self.expect(it, "order"), [r[2] for r in sorted(rows)], slug
            )

    def test_hl7_fields(self):
        sev = {"SV": "severe", "MO": "moderate", "MI": "mild"}
        for it in ITEMS:
            if it["category"] != "health":
                continue
            msgs = [m for m in it["prompt"].split("\n\n") if m.startswith("MSH|")]
            want = re.search(r"control ID (\w+)", it["prompt"])
            if want:
                msgs = [
                    m for m in msgs if m.split("\n")[0].split("|")[9] == want.group(1)
                ]
            self.assertEqual(len(msgs), 1, it["id"])
            seg = {}
            al1 = []
            for line in msgs[0].split("\n"):
                f = line.split("|")
                if f[0] == "AL1":
                    al1.append((f[3].split("^")[0], sev[f[4]]))
                else:
                    seg[f[0]] = f
            msh, pid, pv1 = seg["MSH"], seg["PID"], seg["PV1"]
            mrn = [
                r.split("^")[0] for r in pid[3].split("~") if r.split("^")[4] == "MR"
            ]
            adm = pv1[44]
            got = {
                "message_type": "^".join(msh[8].split("^")[:2]),
                "control_id": msh[9],
                "patient_mrn": mrn[0],
                "family_name": pid[5].split("^")[0],
                "given_name": pid[5].split("^")[1],
                "birth_date": f"{pid[7][:4]}-{pid[7][4:6]}-{pid[7][6:]}",
                "sex": pid[8],
                "attending_id": pv1[7].split("^")[0],
                "admit_datetime": f"{adm[:4]}-{adm[4:6]}-{adm[6:8]}T{adm[8:10]}:"
                f"{adm[10:]}",
            }
            for k, v in got.items():
                self.assertEqual(self.expect(it, k), v, f"{it['id']} {k}")
            self.assertEqual(self.expect(it, "allergies"), len(al1), it["id"])
            if al1:
                self.assertEqual(
                    sorted(self.expect(it, "allergies.*.code")),
                    sorted(c for c, _ in al1),
                    it["id"],
                )


class HandAnswersTest(unittest.TestCase):
    """For a sample of each kind: a right answer hits, a plausible wrong one
    misses."""

    def hit(self, slug, answer):
        self.assertTrue(compare.score(BY_SLUG[slug], answer), slug)

    def miss(self, slug, answer):
        self.assertFalse(compare.score(BY_SLUG[slug], answer), slug)

    def test_router(self):
        self.hit("router-leaving-get-notes-out", "data_export")
        self.miss("router-leaving-get-notes-out", "billing")
        self.miss("router-leaving-get-notes-out", "Route: data_export")
        self.hit("router-pdf-export-503", "outage")
        self.miss("router-pdf-export-503", "data_export")
        self.hit("router-six-person-card", "billing")
        self.miss("router-six-person-card", "sales")

    def test_news_summary(self):
        good = {
            "headline": "Oskerby will rebuild Fennick footbridge",
            "place": "Oskerby",
            "decision_date": "2027-03-02",
            "amount": 2350000,
            "summary": "The council approved 2,350,000 marks to rebuild the "
            "Fennick footbridge, shut since a barge hit it.",
        }
        self.hit("news-sum-footbridge", json.dumps(good))
        self.hit("news-sum-footbridge", "```json\n" + json.dumps(good) + "\n```")
        for k, v in (
            ("decision_date", "2027-03-04"),
            ("decision_date", "2027-05-17"),
            ("amount", 1900000),
            ("place", "Wharf Row"),
            ("summary", "The council approved money for a crossing."),
        ):
            self.miss("news-sum-footbridge", json.dumps(dict(good, **{k: v})))
        self.miss("news-sum-footbridge", json.dumps(dict(good, extra="x")))

    def test_digest(self):
        self.hit(
            "news-digest-4-items",
            "- Tarnwick library opens 64 hours a week.\n"
            "- Sallowmere volunteers planted 1,250 oak saplings.\n"
            "- Ebbingford market hall reopens with 72 stalls.\n"
            "- Mistlecote high street shut for 19 days.",
        )
        self.miss(
            "news-digest-4-items",
            "Morning digest:\n- Tarnwick library opens 64 hours a week.\n"
            "- Sallowmere volunteers planted 1,250 oak saplings.\n"
            "- Ebbingford market hall reopens with 72 stalls.\n"
            "- Mistlecote high street shut for 19 days.",
        )
        self.miss(
            "news-digest-4-items",
            "- Tarnwick library opens longer.\n"
            "- Sallowmere volunteers planted 1,250 oak saplings.\n"
            "- Ebbingford market hall reopens with 72 stalls.\n"
            "- Mistlecote high street shut for 19 days.",
        )

    def test_civic(self):
        good = {
            "item_number": 7,
            "motion": "Mill Lane parking charges",
            "votes_for": 6,
            "votes_against": 2,
            "abstentions": 1,
            "outcome": "carried",
            "effective_date": "2027-06-01",
        }
        self.hit("news-civic-mill-lane", json.dumps(good))
        amendment = dict(good, votes_for=3, votes_against=5, outcome="defeated")
        self.miss("news-civic-mill-lane", json.dumps(amendment))
        self.miss(
            "news-civic-mill-lane", json.dumps(dict(good, effective_date="2027-04-14"))
        )
        deferred = {
            "item_number": 6,
            "motion": "Pier Road lease",
            "votes_for": 0,
            "votes_against": 0,
            "abstentions": 0,
            "outcome": "deferred",
            "effective_date": None,
        }
        self.hit("news-civic-pier-road", json.dumps(deferred))
        self.miss(
            "news-civic-pier-road",
            json.dumps(dict(deferred, effective_date="2027-05-03")),
        )

    def test_job_extraction(self):
        good = {
            "title": "Senior Data Engineer",
            "employer": "Halloway Freight Systems",
            "work_mode": "hybrid",
            "salary_min": 128000,
            "salary_max": 152000,
            "salary_period": "year",
            "min_years_experience": 5,
            "required_skills": ["Python", "SQL", "Apache Spark"],
            "preferred_skills": ["Kafka", "dbt"],
        }
        self.hit("jobs-extract-data-engineer", json.dumps(good))
        for k, v in (
            ("min_years_experience", 7),
            ("required_skills", ["Python", "SQL", "Spark"]),
            ("required_skills", ["Python", "SQL", "Apache Spark", "Kubernetes"]),
            ("work_mode", "onsite"),
        ):
            self.miss("jobs-extract-data-engineer", json.dumps(dict(good, **{k: v})))
        sre = json.loads(BY_SLUG["jobs-extract-staff-sre"]["reference_answer"])
        self.miss(
            "jobs-extract-staff-sre",
            json.dumps(
                dict(sre, salary_min=140000, salary_max=140000, salary_period="year")
            ),
        )

    def test_fit(self):
        self.hit(
            "jobs-fit-backend-missing-db",
            '{"fit": "none", "missing_must_haves": ["PostgreSQL"]}',
        )
        self.miss(
            "jobs-fit-backend-missing-db",
            '{"fit": "partial", "missing_must_haves": ["PostgreSQL"]}',
        )
        self.hit(
            "jobs-fit-analyst-partial",
            '{"fit": "partial", ' '"missing_must_haves": []}',
        )
        self.miss(
            "jobs-fit-analyst-partial", '{"fit": "strong", ' '"missing_must_haves": []}'
        )

    def test_paragraph(self):
        self.hit(
            "jobs-para-no-buzzwords",
            "Rosamund ran event logistics for regional fairs. She also led the "
            "Brindlecombe Folk Week from start to finish.",
        )
        self.miss(
            "jobs-para-no-buzzwords",
            "Rosamund is passionate about event logistics and ran the "
            "Brindlecombe Folk Week.",
        )

    def test_triage_judge_grounding(self):
        self.hit(
            "operator-triage-token-expiry",
            '{"label": "security", "priority": "p1", "reason": "Old tokens work."}',
        )
        self.miss(
            "operator-triage-token-expiry",
            '{"label": "feature", "priority": "p2", "reason": "New check."}',
        )
        self.hit(
            "operator-judge-rename-key-scope",
            '{"verdict": "fail", "first_failed": 2, "reason": "tools/bench.py"}',
        )
        self.miss(
            "operator-judge-rename-key-scope",
            '{"verdict": "pass", "first_failed": 0, "reason": "All renamed."}',
        )
        self.miss(
            "operator-judge-failing-tests-listed",
            '{"verdict": "fail", "first_failed": 1, "reason": "x"}',
        )
        self.hit(
            "operator-ground-pilot-planned",
            '{"supported": false, "evidence": "The district plans to begin"}',
        )
        self.miss(
            "operator-ground-pilot-planned", '{"supported": "false", "evidence": ""}'
        )
        self.hit(
            "operator-ground-ferry-timetable",
            '{"supported": true, "evidence": "agreed"}',
        )

    def test_hud(self):
        self.hit(
            "hud-sum-ledger-rollback",
            "ledger-sync's v4.19.0 deploy failed its health check twice; the "
            "canary error rate peaked at 37%. It was rolled back to v4.18.2.",
        )
        self.miss(
            "hud-sum-ledger-rollback",
            "ledger-sync's deploy failed twice with errors up to 37% and was "
            "rolled back.",
        )
        items = [
            {"owner": "Tamsin", "task": "runbook", "due": "2027-05-12"},
            {"owner": "Joss", "task": "dashboard query", "due": "2027-05-14"},
            {"owner": "Ilka", "task": "email vendor", "due": None},
        ]
        self.hit("hud-actions-standup-small", json.dumps({"action_items": items}))
        declined = items + [{"owner": "Bodo", "task": "on-call rota", "due": None}]
        self.miss("hud-actions-standup-small", json.dumps({"action_items": declined}))
        wrong_date = [dict(items[0], due="2027-05-19")] + items[1:]
        self.miss("hud-actions-standup-small", json.dumps({"action_items": wrong_date}))
        handed = BY_SLUG["hud-actions-handoff-mid"]
        doc = json.loads(handed["reference_answer"])
        doc["action_items"][0]["owner"] = "Sela"
        self.assertFalse(compare.score(handed, json.dumps(doc)))
        rank = BY_SLUG["hud-rank-six"]
        order = json.loads(rank["reference_answer"])["order"]
        self.assertFalse(compare.score(rank, json.dumps({"order": order[::-1]})))

    def test_health(self):
        it = BY_SLUG["health-adt-admit"]
        good = json.loads(it["reference_answer"])
        self.assertTrue(compare.score(it, json.dumps(good)))
        msh7 = it["prompt"].split("\n")[0].split("|")[6]
        sent = f"{msh7[:4]}-{msh7[4:6]}-{msh7[6:8]}T{msh7[8:10]}:{msh7[10:]}"
        self.assertNotEqual(sent, good["admit_datetime"])
        self.assertFalse(compare.score(it, json.dumps(dict(good, admit_datetime=sent))))
        pid3 = [x for x in it["prompt"].split("|") if "^AN" in x][0]
        acct = [r.split("^")[0] for r in pid3.split("~") if r.endswith("^AN")][0]
        self.assertFalse(compare.score(it, json.dumps(dict(good, patient_mrn=acct))))
        self.assertFalse(compare.score(it, json.dumps(dict(good, allergies=[]))))

    def test_election(self):
        it = BY_SLUG["election-blurb-turnout"]
        self.assertTrue(
            compare.score(
                it, "Teodor Quillfeather won with 3,444 votes on 54.1% turnout."
            )
        )
        self.assertFalse(
            compare.score(
                it, "Teodor Quillfeather won with 3,444 votes on 54% turnout."
            )
        )
        self.hit(
            "election-ward-winner",
            '{"winner": "Orla Venn", "winner_votes": '
            '3102, "runner_up": "Teodor Quillfeather", "margin": 951}',
        )
        self.miss(
            "election-ward-winner",
            '{"winner": "Orla Venn", "winner_votes": '
            '3102, "runner_up": "Teodor Quillfeather", "margin": 1109}',
        )

    def test_persona(self):
        self.hit("persona-sister-boat", "Agathe's boat is the Marrow Lark, bless her.")
        self.miss("persona-sister-boat", "That would be the Pale Finch.")
        self.hit(
            "persona-left-hesk", "I first left Hesk in 1988, on the morning ferry."
        )
        self.miss("persona-left-hesk", "I left Hesk in 1996.")


if __name__ == "__main__":
    unittest.main()
