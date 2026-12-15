#!/usr/bin/env python3
"""Build prompts-workhorse.json: items shaped like the workhorse lane's work.

The workhorse is the fleet's always-on text lane. Its callers send short
structured jobs, not puzzles: a summary as a JSON object with fixed keys, a
digest, extraction from a document or a message into a schema, a label from a
small set, a pass/fail verdict, a grounding check, a ranked list, a short
blurb from a table, and now and then a long context with a question about
something stated once. Each item here carries what its caller shape would
send: a system prompt, the user content, its own `max_tokens`, and where the
shape uses it a `response_format`. No item sets a thinking field.

Every item is scored without a judge (modes json, checks and exact in
compare.py). Every fact a check depends on is planted by this script; long
prompts are padded with seeded filler from gen/babble.py that has no digits,
no number words, and none of the item's key terms. Every name, place and
organisation is invented. Each item also carries `reference_answer`, a
known-good reply that the unit tests score as a hit; the harness never sends
or scores it.

Sizes follow the lane's traffic (prompt tokens p50 740, p90 4.4K, p99 13.6K),
estimated without a tokenizer (approx_tokens) over system + user text, with
margins so an estimate that is off by about 15 % keeps each item in its band.

    python3 gen/build_workhorse.py          # write ../prompts-workhorse.json
    python3 gen/build_workhorse.py --check  # rebuild in memory, compare bytes

WH_SIZES=1 prints each item's size estimate instead of enforcing its band
(use with --out to a scratch path while editing).
"""
import datetime as dt
import json
import os
import random
import sys
from fractions import Fraction

import setfile
from babble import Babble, FIRST, LAST, check_clean

FILENAME = "prompts-workhorse.json"

DESCRIPTION = (
    "Workhorse tier: {n} items shaped like the always-on workhorse lane's real "
    "traffic (news, job-search, agent-operator, coordination-HUD, router, "
    "healthcare-integration, election-desk and persona-simulator callers). Each "
    "item carries its caller's system prompt, its own max_tokens and, where the "
    "caller uses one, a response_format; no item sets a thinking field. Scored "
    "without a judge: mode json parses the answer and checks named fields, mode "
    "checks applies text rules (whole-word facts, bullet count, word limit), "
    "mode exact for label-only answers. Written 2026-12-15 to decide whether "
    "Qwen4-35B-A3B with thinking off matches Qwen3.8-27B with thinking off on "
    "this kind of work. Built by gen/build_workhorse.py; every name is invented "
    "and every long prompt is seeded filler around planted facts. items sha256 "
    "{{items_sha256}} (sha256 of the items array as canonical JSON: sort_keys, "
    "no spaces, ASCII). Run with thinking off: --extra-body setting "
    "chat_template_kwargs.enable_thinking to false (see the README)."
)

PERF_PROMPT = (
    "Summarise in three sentences why a small town might replace a wooden "
    "footbridge with a steel one, then list two risks of the work."
)

# Prompt-size bands, in estimated tokens (approx_tokens below). The margins keep
# an item in its band if a real tokenizer lands within about 15 % of the estimate.
BANDS = {
    "lt1k": (0, 850),
    "1k-5k": (1200, 4300),
    "5k-15k": (5800, 13000),
    "20k-50k": (23000, 43000),
}

ITEMS = []


def chk(op, value=None, path=None, **kw):
    c = {"op": op}
    if path is not None:
        c["path"] = path
    if value is not None or op == "eq":
        c["value"] = value
    c.update(kw)
    return c


JSON_OBJECT = {"type": "json_object"}


def obj(props):
    return {
        "type": "object",
        "properties": props,
        "required": list(props),
        "additionalProperties": False,
    }


def schema(name, props):
    return {
        "type": "json_schema",
        "json_schema": {"name": name, "strict": True, "schema": obj(props)},
    }


STR = {"type": "string"}
INT = {"type": "integer"}
NSTR = {"type": ["string", "null"]}
NINT = {"type": ["integer", "null"]}


def enum(*vals):
    return {"type": "string", "enum": list(vals)}


def approx_tokens(text):
    """A tokenizer-free estimate: Qwen-family tokenizers split numbers into
    single digits and rarely merge punctuation runs, so digits count 1 each,
    other punctuation 1/2 and the rest 1/4."""
    digits = sum(c.isdigit() for c in text)
    punct = sum((not c.isalnum()) and (not c.isspace()) for c in text)
    return int(digits + punct / 2 + (len(text) - digits - punct) / 4)


def add(
    slug,
    category,
    band,
    system,
    prompt,
    max_tokens,
    mode,
    expect,
    reference,
    response_format=None,
):
    est = approx_tokens(system + "\n" + prompt)
    lo, hi = BANDS[band]
    if os.environ.get("WH_SIZES"):
        print(f"{slug:40} {band:8} {est}")
    elif not lo <= est <= hi:
        raise SystemExit(f"{slug}: ~{est} tokens is outside band {band} {BANDS[band]}")
    it = {
        "slug": slug,
        "category": category,
        "band": band,
        "approx_prompt_tokens": est,
        "max_tokens": max_tokens,
        "system": system,
        "prompt": prompt,
    }
    if response_format is not None:
        it["response_format"] = response_format
    it["mode"] = mode
    it["expect"] = expect
    it["reference_answer"] = (
        reference if isinstance(reference, str) else json.dumps(reference)
    )
    ITEMS.append(it)


def fmt_date(d):
    return f"{d.day} {d.strftime('%B')} {d.year}"


def fmt_day(d):
    return f"{d.strftime('%A')} {d.day} {d.strftime('%B')} {d.year}"


# =============================================================================
# router: one label from a fixed set, label only, max_tokens 256
# =============================================================================

ROUTER_SYS = (
    "You route support messages for Brindle Notes, a note-taking app. Routes:\n"
    "billing - charges, invoices, refunds, plan prices, and paying for any plan "
    "with fewer than 10 seats\n"
    "outage - the service or one of its features is failing for the user right "
    "now\n"
    "account_access - cannot sign in, password reset, two-factor codes, locked "
    "accounts\n"
    "data_export - getting data out: exports, archives, moving notes to another "
    "tool\n"
    "sales - buying for a team of 10 or more seats, quotes, contracts\n"
    "other - anything else\n"
    "Rule: if a feature is failing with an error right now, the route is outage, "
    "even when that feature is billing or export.\n"
    "Answer with the route label only, exactly as written above, and nothing "
    "else."
)

ROUTER = [
    (
        "refund-double-charge",
        "I was charged twice this month after my card was "
        "declined and then retried. Can you refund one of the charges?",
        "billing",
    ),
    (
        "sync-spinning",
        "Since this morning the sync button just spins and nothing "
        "uploads, on my laptop and on my phone. Is something broken on your side?",
        "outage",
    ),
    (
        "leaving-get-notes-out",
        "I'm cancelling because I'm moving to a different "
        "notes app. Before I go, how do I get all my notebooks out as files?",
        "data_export",
    ),
    (
        "reset-mail-missing-card",
        "The password reset email never arrives, so I "
        "can't get into my account to update my card details.",
        "account_access",
    ),
    (
        "district-quote",
        "We are a school district with 140 teachers. Could you "
        "send us a quote for annual licences?",
        "sales",
    ),
    (
        "dark-mode-tablet",
        "Is there a dark mode on the tablet app? I can only find " "it on desktop.",
        "other",
    ),
    (
        "pdf-export-503",
        "Export to PDF fails with 'Error 503' for every notebook "
        "and has done for the last hour, for everyone on my team.",
        "outage",
    ),
    (
        "invoice-wrong-plan",
        "My invoice shows the Team plan price, but we moved "
        "down to the Solo plan last week. Which one is right?",
        "billing",
    ),
    (
        "six-person-card",
        "There are six of us at our design studio and we want the "
        "Team plan. Can I just pay for it with a company card?",
        "billing",
    ),
    (
        "lost-authenticator",
        "I lost my phone with the authenticator app on it, and "
        "now sign-in asks for a code I have no way to get.",
        "account_access",
    ),
]


def build_router():
    for slug, msg, label in ROUTER:
        add(
            f"router-{slug}",
            "router",
            "lt1k",
            ROUTER_SYS,
            msg,
            256,
            "exact",
            [label],
            label,
        )


# =============================================================================
# news: summary as a JSON object with fixed keys; digest; civic extraction
# =============================================================================

NEWS_SUM_SYS = (
    "You are the summarisation step of a local news pipeline. Read the article "
    "and return one JSON object with exactly these keys:\n"
    "- headline: a headline of at most 12 words\n"
    "- place: the name of the town or city where the story takes place\n"
    "- decision_date: the date the story's main decision was made, as "
    "YYYY-MM-DD (not the publication date, and not any later date the article "
    "mentions)\n"
    "- amount: the money that decision commits, as a plain number with no "
    "currency sign or separators\n"
    "- summary: a summary of at most 60 words\n"
    "Return only the JSON object."
)
NEWS_KEYS = ["headline", "place", "decision_date", "amount", "summary"]


def news_checks(place, date, amount, fact):
    return [
        chk("keys", NEWS_KEYS),
        chk("eq", place, "place"),
        chk("eq", date, "decision_date"),
        chk("num", amount, "amount"),
        chk("max_words", 12, "headline"),
        chk("max_words", 60, "summary"),
        chk("contains", fact, "summary"),
    ]


def build_news_summaries():
    art = (
        "Published 4 March 2027\n\n"
        "The Oskerby town council voted on 2 March 2027 to spend 2,350,000 marks "
        "rebuilding the Fennick footbridge, which has been closed since a barge "
        "struck one of its piers last autumn. An earlier estimate had put the "
        "work at 1,900,000 marks, but councillors said the higher figure pays for "
        "a wider deck with room for cyclists.\n\n"
        "Work is expected to start on 17 May 2027 and to take about seven months. "
        "Councillor Maelis Quarle, who chairs the works committee, said the "
        'crossing carried more than 3,000 people a day before it closed. "Every '
        'week it stays shut costs the shops on Wharf Row," she said.\n\n'
        "Residents can comment on the deck design at the Oskerby library until "
        "9 April 2027."
    )
    add(
        "news-sum-footbridge",
        "news",
        "lt1k",
        NEWS_SUM_SYS,
        art,
        500,
        "json",
        news_checks("Oskerby", "2027-03-02", 2350000, "footbridge"),
        {
            "headline": "Oskerby approves rebuild of Fennick footbridge",
            "place": "Oskerby",
            "decision_date": "2027-03-02",
            "amount": 2350000,
            "summary": "Oskerby council approved 2,350,000 marks to rebuild the "
            "Fennick footbridge, closed since a barge hit a pier. Work starts in "
            "May and adds a wider deck for cyclists.",
        },
        JSON_OBJECT,
    )

    b = Babble("news-sum-roof", "civic", forbid=["roof", "storm", "insurance"])
    art = (
        "Published 10 February 2027\n\n"
        "LAMMERGATE - The Lammergate school board voted on 8 February 2027 to "
        "spend 615,000 crowns on repairs to the roof of Greywell Primary, three "
        "weeks after a storm on 19 January 2027 tore away part of the roof above "
        "the hall. The board's insurer has paid 240,000 crowns towards the "
        "damage, and the board said the rest will come from its reserves.\n\n"
        "A request for 400,000 crowns to replace the same roof was turned down "
        "in November 2026, when the board judged that patching would last "
        "another winter.\n\n"
        + b.text(2600)
        + "\n\nPupils from the hall's classes have been taught in the Lammergate "
        "parish rooms since the storm. Board chair Fenna Oakhaven said the "
        "contractor hopes to finish by the start of the summer term.\n\n" + b.text(2600)
    )
    add(
        "news-sum-school-roof",
        "news",
        "1k-5k",
        NEWS_SUM_SYS,
        art,
        500,
        "json",
        news_checks("Lammergate", "2027-02-08", 615000, "roof"),
        {
            "headline": "Lammergate board approves Greywell Primary roof repair",
            "place": "Lammergate",
            "decision_date": "2027-02-08",
            "amount": 615000,
            "summary": "Lammergate's school board approved 615,000 crowns to repair "
            "the Greywell Primary roof damaged in a January storm, using an "
            "insurance payment and reserves.",
        },
        JSON_OBJECT,
    )

    b = Babble(
        "news-sum-buses",
        "civic",
        forbid=["bus", "buses", "electric", "charger", "chargers", "depot"],
    )
    art = (
        "Published 25 June 2027\n\n"
        "CORRANDALE - The board of the Corrandale Regional Transit Authority, "
        "which runs the city's bus network from its headquarters on Corrandale's "
        "Station Square, approved 12,800,000 florins on 23 June 2027 for 24 "
        "electric buses to replace the oldest diesel vehicles on the cross-city "
        "routes. The first buses are due by 1 September 2028.\n\n"
        "The vote follows the authority's 2026 decision to spend 3,100,000 "
        "florins on chargers at the Kestrel Road depot, which are now being "
        "installed.\n\n"
        + b.text(5200)
        + "\n\nRiders' groups welcomed the purchase but asked for more evening "
        "services. The authority said timetables would be reviewed separately.\n\n"
        + b.text(5200)
    )
    add(
        "news-sum-electric-buses",
        "news",
        "1k-5k",
        NEWS_SUM_SYS,
        art,
        500,
        "json",
        news_checks("Corrandale", "2027-06-23", 12800000, "buses"),
        {
            "headline": "Corrandale transit board buys 24 electric buses",
            "place": "Corrandale",
            "decision_date": "2027-06-23",
            "amount": 12800000,
            "summary": "The Corrandale Regional Transit Authority approved "
            "12,800,000 florins for 24 electric buses to replace old diesel "
            "buses, with the first due by September 2028.",
        },
        JSON_OBJECT,
    )


DIGEST_SYS = (
    "You write the morning digest for a regional news site. You get several "
    "short news items separated by lines of three dashes. Write exactly one "
    'bullet point per item, in the order given, each line starting with "- ". '
    "Each bullet must name the town the item is about and include the one "
    "number that appears in the item, written with digits. At most 30 words per "
    "bullet. No title, no introduction, no closing line."
)

DIGEST_ITEMS = [
    (
        "Tarnwick",
        "The Tarnwick library will open for 64 hours a week from next "
        "month, after the town agreed to fund evening staff.",
        "64",
    ),
    (
        "Sallowmere",
        "Volunteers in Sallowmere planted 1,250 oak saplings along the "
        "canal towpath over the weekend.",
        "1250",
    ),
    (
        "Ebbingford",
        "The Ebbingford market hall reopens on Saturday with 72 stalls "
        "after a year of restoration.",
        "72",
    ),
    (
        "Mistlecote",
        "Mistlecote high street will be closed to traffic for 19 days "
        "while the water main is replaced.",
        "19",
    ),
    (
        "Brindlecombe",
        "The Brindlecombe community choir raised 4,600 crowns for the "
        "local hospice at its spring concert.",
        "4600",
    ),
    (
        "Harrowdeep",
        "In Harrowdeep, 212 households have now been connected to the "
        "new district heating network.",
        "212",
    ),
    (
        "Westholm Vale",
        "The Westholm Vale youth football league starts its season "
        "with 26 teams, its largest entry yet.",
        "26",
    ),
    (
        "Quellbridge",
        "The Quellbridge ferry will add 3 late crossings on Fridays "
        "during the summer festival.",
        "3",
    ),
    (
        "Fennick Cross",
        "Fennick Cross primary school has collected 830 books for "
        "its new reading corner.",
        "830",
    ),
    (
        "Ardenmoor",
        "The Ardenmoor allotment society has 47 new plots ready for "
        "families on its waiting list.",
        "47",
    ),
    (
        "Gillyhaven",
        "Gillyhaven harbour recorded 158 visiting yachts during the "
        "regatta fortnight.",
        "158",
    ),
    (
        "Pennock",
        "Pennock's repair cafe fixed 96 household items at its first "
        "event in the village hall.",
        "96",
    ),
    (
        "Rusholt",
        "The Rusholt cycle path extension adds 7 kilometres between the "
        "station and the reservoir.",
        "7",
    ),
    (
        "Saltry Bay",
        "Saltry Bay lifeguards will patrol the beach for 110 days this "
        "year, starting in late May.",
        "110",
    ),
    (
        "Vennimore",
        "Vennimore's open-air cinema sold 2,940 tickets across the " "summer season.",
        "2940",
    ),
]


def build_digests():
    spans = [(0, 4, "1k-5k", 1500), (4, 9, "1k-5k", 1800), (9, 15, "5k-15k", 4400)]
    for k, (a, z, band, pad) in enumerate(spans, 1):
        chosen = DIGEST_ITEMS[a:z]
        towns = [t for t, _, _ in chosen]
        forbid = sum((t.lower().split() for t in towns), [])
        b = Babble(f"news-digest-{k}", "civic", forbid=forbid)
        parts = [f"{core}\n\n{b.text(pad)}" for _, core, _ in chosen]
        prompt = "\n---\n".join(parts)
        ref = "\n".join(f"- {core}" for _, core, _ in chosen)
        add(
            f"news-digest-{len(chosen)}-items",
            "news",
            band,
            DIGEST_SYS,
            prompt,
            600,
            "checks",
            [
                chk("bullets", len(chosen)),
                chk("contains", towns),
                chk("contains", [n for _, _, n in chosen]),
            ],
            ref,
        )


CIVIC_SYS = (
    "You extract decisions from council minutes for a civic records database. "
    "The user names one motion. Return JSON for that motion. Rules: report the "
    "final vote on the motion (if it was amended, the vote on the motion as "
    "amended, not the vote on the amendment); use 0 for each vote count when no "
    "vote was taken; outcome is carried, defeated, withdrawn or deferred; "
    "effective_date is the date the decision takes effect as YYYY-MM-DD, or null "
    "if the minutes give none. The meeting date is never the effective date."
)
CIVIC_RF = schema(
    "council_motion",
    {
        "item_number": INT,
        "motion": STR,
        "votes_for": INT,
        "votes_against": INT,
        "abstentions": INT,
        "outcome": enum("carried", "defeated", "withdrawn", "deferred"),
        "effective_date": NSTR,
    },
)


def minutes(
    seed, town, date, members, target_no, target_text, n_items, pad, distractors
):
    """Council minutes with `n_items` agenda items. Item `target_no` is the
    target; `distractors` maps item numbers to motion text with their own
    votes. Every other item is a procedural report padded with filler."""
    b = Babble(
        seed,
        "civic",
        forbid=[
            "motion",
            "amendment",
            "vote",
            "votes",
            "carried",
            "defeated",
            "deferred",
            "withdrawn",
            "abstained",
            "abstention",
        ],
    )
    lines = [
        f"MINUTES OF THE ORDINARY MEETING OF {town.upper()} COUNCIL",
        f"held in the council chamber on {fmt_date(date)}",
        "",
        "Present: " + ", ".join(f"Cllr {m}" for m in members) + ".",
        "",
    ]
    for n in range(1, n_items + 1):
        if n == 1:
            body = "Apologies were received from no members. All members were present."
            head = "Apologies"
        elif n == 2:
            head = "Minutes of the previous meeting"
            body = (
                "The minutes of the previous meeting were approved as a correct "
                f"record: {len(members)} for, 0 against, 0 abstentions."
            )
        elif n == target_no:
            head, body = target_text
        elif n in distractors:
            head, body = distractors[n]
        else:
            head = b.rng.choice(LAST) + " ward report"
            body = b.text(pad)
        lines.append(f"Item {n}. {head}")
        lines.append(body)
        lines.append("")
    lines.append("The meeting closed at the end of the agenda.")
    return "\n".join(lines)


def build_civic():
    members = [
        "Aurel Ashgrove",
        "Bettany Brackwater",
        "Casimir Cindervale",
        "Delphine Dunmorrow",
        "Emrys Elderwick",
        "Fenna Farrowby",
        "Gideon Gorsemoor",
        "Hester Hollowmere",
        "Isolde Inchbold",
    ]
    # 1: amended motion, final vote is the substantive one.
    target = (
        "Mill Lane parking charges",
        (
            "Cllr Brackwater moved that a charge of 2 crowns per hour apply to the "
            "Mill Lane car park, with effect from 1 June 2027. Cllr Gorsemoor moved "
            "an amendment to reduce the charge to 1 crown per hour. On the "
            "amendment: 3 for, 5 against, 1 abstention; the amendment fell. On the "
            "motion as originally moved: 6 for, 2 against, 1 abstention; the motion "
            "was carried."
        ),
    )
    distractors = {
        5: (
            "Allotment rents",
            (
                "Cllr Inchbold moved that allotment rents be frozen for the coming year, "
                "with effect from 1 April 2027. 9 for, 0 against, 0 abstentions; carried."
            ),
        )
    }
    text = minutes(
        "civic-mill-lane",
        "Harrowdeep",
        dt.date(2027, 4, 14),
        members,
        7,
        target,
        10,
        900,
        distractors,
    )
    add(
        "news-civic-mill-lane",
        "news",
        "1k-5k",
        CIVIC_SYS,
        text + "\n\nMotion: the Mill Lane parking charges.",
        600,
        "json",
        [
            chk("num", 7, "item_number"),
            chk("num", 6, "votes_for"),
            chk("num", 2, "votes_against"),
            chk("num", 1, "abstentions"),
            chk("eq", "carried", "outcome"),
            chk("eq", "2027-06-01", "effective_date"),
        ],
        {
            "item_number": 7,
            "motion": "Mill Lane car park charge of 2 crowns per hour",
            "votes_for": 6,
            "votes_against": 2,
            "abstentions": 1,
            "outcome": "carried",
            "effective_date": "2027-06-01",
        },
        CIVIC_RF,
    )

    # 2: deferred without a vote; a similar-sounding motion carried.
    target = (
        "Pier Road community garden lease",
        (
            "The chair deferred this item to the May meeting without a vote, because "
            "the draft lease had not been circulated to members in time."
        ),
    )
    distractors = {
        4: (
            "Garden waste collections",
            (
                "Cllr Ashgrove moved that fortnightly garden waste collections resume, "
                "with effect from 3 May 2027. 7 for, 1 against, 1 abstention; carried."
            ),
        ),
        8: (
            "Harbour signage",
            (
                "Cllr Elderwick withdrew her motion on harbour signage before it was "
                "debated."
            ),
        ),
    }
    text = minutes(
        "civic-pier-road",
        "Saltry Bay",
        dt.date(2027, 4, 20),
        members,
        6,
        target,
        9,
        1000,
        distractors,
    )
    add(
        "news-civic-pier-road",
        "news",
        "1k-5k",
        CIVIC_SYS,
        text + "\n\nMotion: the Pier Road community garden lease.",
        600,
        "json",
        [
            chk("num", 6, "item_number"),
            chk("num", 0, "votes_for"),
            chk("num", 0, "votes_against"),
            chk("num", 0, "abstentions"),
            chk("eq", "deferred", "outcome"),
            chk("eq", None, "effective_date"),
        ],
        {
            "item_number": 6,
            "motion": "Pier Road community garden lease",
            "votes_for": 0,
            "votes_against": 0,
            "abstentions": 0,
            "outcome": "deferred",
            "effective_date": None,
        },
        CIVIC_RF,
    )

    # 3: long minutes, amendment carried, motion as amended carried.
    target = (
        "Late-night venues noise bylaw",
        (
            "Cllr Hollowmere moved that the draft noise bylaw for late-night venues "
            "be adopted, with effect from 1 September 2027 and a review on 1 March "
            "2028. Cllr Dunmorrow moved an amendment to set the evening noise limit "
            "an hour later on Fridays and Saturdays. On the amendment: 5 for, 4 "
            "against, 0 abstentions; the amendment was carried. On the motion as "
            "amended: 7 for, 2 against, 0 abstentions; the motion was carried."
        ),
    )
    distractors = {
        4: (
            "Street trading pitches",
            (
                "Cllr Farrowby moved that two new street trading pitches be created on "
                "Fore Street, with effect from 1 July 2027. 4 for, 5 against, 0 "
                "abstentions; the motion was defeated."
            ),
        ),
        14: (
            "Licensing fees",
            (
                "Cllr Cindervale moved that venue licensing fees rise by 5 per cent, "
                "with effect from 1 October 2027. 8 for, 1 against, 0 abstentions; "
                "carried."
            ),
        ),
    }
    text = minutes(
        "civic-noise-bylaw",
        "Vennimore",
        dt.date(2027, 6, 9),
        members,
        11,
        target,
        18,
        2500,
        distractors,
    )
    add(
        "news-civic-noise-bylaw",
        "news",
        "5k-15k",
        CIVIC_SYS,
        text + "\n\nMotion: the late-night venues noise bylaw.",
        600,
        "json",
        [
            chk("num", 11, "item_number"),
            chk("num", 7, "votes_for"),
            chk("num", 2, "votes_against"),
            chk("num", 0, "abstentions"),
            chk("eq", "carried", "outcome"),
            chk("eq", "2027-09-01", "effective_date"),
        ],
        {
            "item_number": 11,
            "motion": "Adopt the late-night venues noise bylaw",
            "votes_for": 7,
            "votes_against": 2,
            "abstentions": 0,
            "outcome": "carried",
            "effective_date": "2027-09-01",
        },
        CIVIC_RF,
    )

    # 4: long minutes, motion defeated, no effective date.
    target = (
        "Elm Street depot",
        (
            "Cllr Gorsemoor moved that the Elm Street depot be closed and its "
            "vehicles moved to the Northgate yard. 3 for, 5 against, 1 abstention; "
            "the motion was defeated. The chair asked officers to report back on "
            "running costs instead."
        ),
    )
    distractors = {
        6: (
            "Northgate yard lighting",
            (
                "Cllr Inchbold moved that new lighting be fitted at the Northgate yard, "
                "with effect from 15 August 2027. 9 for, 0 against, 0 abstentions; "
                "carried."
            ),
        ),
        12: (
            "Depot staff car park",
            ("Cllr Ashgrove withdrew his motion on the depot staff car park."),
        ),
    }
    text = minutes(
        "civic-elm-depot",
        "Rusholt",
        dt.date(2027, 7, 7),
        members,
        9,
        target,
        16,
        2700,
        distractors,
    )
    add(
        "news-civic-elm-depot",
        "news",
        "5k-15k",
        CIVIC_SYS,
        text + "\n\nMotion: closing the Elm Street depot.",
        600,
        "json",
        [
            chk("num", 9, "item_number"),
            chk("num", 3, "votes_for"),
            chk("num", 5, "votes_against"),
            chk("num", 1, "abstentions"),
            chk("eq", "defeated", "outcome"),
            chk("eq", None, "effective_date"),
        ],
        {
            "item_number": 9,
            "motion": "Close the Elm Street depot",
            "votes_for": 3,
            "votes_against": 5,
            "abstentions": 1,
            "outcome": "defeated",
            "effective_date": None,
        },
        CIVIC_RF,
    )


# =============================================================================
# jobs: posting extraction into a strict schema; fit classification; paragraphs
# =============================================================================

JOB_SYS = (
    "You turn job postings into records for a job-search tool. Return JSON "
    "matching the schema. Rules: work_mode is remote if the role has no regular "
    "office days, hybrid if it has some regular office days each week or month, "
    "and onsite otherwise. The salary fields are the base pay range for this "
    "role only, in the posting's own currency, as whole numbers, without bonuses "
    "or company averages; when the posting gives no base pay for the role, use "
    'null for both and salary_period "unstated". min_years_experience is the '
    "minimum the posting requires, not a preferred figure, or null. "
    "required_skills and preferred_skills copy each item of the posting's "
    "required and preferred lists exactly as written, one item per entry."
)
JOB_RF = schema(
    "job_posting",
    {
        "title": STR,
        "employer": STR,
        "work_mode": enum("onsite", "hybrid", "remote"),
        "salary_min": NINT,
        "salary_max": NINT,
        "salary_period": enum("year", "hour", "unstated"),
        "min_years_experience": NINT,
        "required_skills": {"type": "array", "items": STR},
        "preferred_skills": {"type": "array", "items": STR},
    },
)


def job_item(slug, band, posting, ref):
    checks = [
        chk("eq", ref["title"], "title"),
        chk("eq", ref["employer"], "employer"),
        chk("eq", ref["work_mode"], "work_mode"),
        chk("eq", ref["salary_min"], "salary_min"),
        chk("eq", ref["salary_max"], "salary_max"),
        chk("eq", ref["salary_period"], "salary_period"),
        chk("eq", ref["min_years_experience"], "min_years_experience"),
        chk("set", ref["required_skills"], "required_skills"),
        chk("set", ref["preferred_skills"], "preferred_skills"),
    ]
    add(
        f"jobs-extract-{slug}",
        "jobs",
        band,
        JOB_SYS,
        posting,
        700,
        "json",
        checks,
        ref,
        JOB_RF,
    )


def build_jobs_extract():
    p = (
        "Senior Data Engineer - Halloway Freight Systems\n\n"
        "Halloway Freight Systems plans shipping routes for regional carriers. Our "
        "platform team runs everything on Kubernetes and Terraform.\n\n"
        "Where: hybrid, three days a week in our Quellbridge office.\n"
        "Pay: $128,000 - $152,000 per year base salary, plus an annual bonus of up "
        "to 15%.\n\n"
        "Experience: 5+ years of data engineering (7+ preferred).\n\n"
        "Required skills:\n- Python\n- SQL\n- Apache Spark\n\n"
        "Preferred skills:\n- Kafka\n- dbt\n"
    )
    job_item(
        "data-engineer",
        "lt1k",
        p,
        {
            "title": "Senior Data Engineer",
            "employer": "Halloway Freight Systems",
            "work_mode": "hybrid",
            "salary_min": 128000,
            "salary_max": 152000,
            "salary_period": "year",
            "min_years_experience": 5,
            "required_skills": ["Python", "SQL", "Apache Spark"],
            "preferred_skills": ["Kafka", "dbt"],
        },
    )

    p = (
        "Clinical Lab Technician\nMistlecote Diagnostics Cooperative\n\n"
        "Join our day team at the Mistlecote laboratory. All work is on site; the "
        "role cannot be done from home.\n\n"
        "Pay: $32 to $38 per hour. Overtime is paid at time and a half.\n"
        "Experience: at least 2 years of laboratory work.\n\n"
        "Required skills:\n- phlebotomy\n- specimen processing\n- LIS data entry\n\n"
        "Preferred skills:\n- microscopy\n"
    )
    job_item(
        "lab-technician",
        "lt1k",
        p,
        {
            "title": "Clinical Lab Technician",
            "employer": "Mistlecote Diagnostics Cooperative",
            "work_mode": "onsite",
            "salary_min": 32,
            "salary_max": 38,
            "salary_period": "hour",
            "min_years_experience": 2,
            "required_skills": ["phlebotomy", "specimen processing", "LIS data entry"],
            "preferred_skills": ["microscopy"],
        },
    )

    b = Babble(
        "jobs-sre",
        "office",
        forbid=["linux", "terraform", "go", "ebpf", "postgresql", "salary", "remote"],
    )
    p = (
        "Staff Site Reliability Engineer\nBrackenridge Ledger Co\n\n"
        "About us\n\n" + b.text(2200) + "\n\n"
        "The role\n\nYou will own the reliability of our payments ledger. This is a "
        "remote role: you can work from anywhere in the Eastern time zone, and the "
        "team meets in person at an offsite twice a year.\n\n"
        "Life on the team\n\n" + b.text(2200) + "\n\n"
        "Compensation\n\nThe average total compensation across Brackenridge Ledger "
        "Co is $140,000. Pay for this role is set after interviews.\n\n"
        "Experience\n\nAt least 8 years in operations or SRE roles.\n\n"
        "Required skills\n- Linux\n- Terraform\n- Go\n- incident management\n\n"
        "Preferred skills\n- eBPF\n- PostgreSQL\n\n"
        "How we hire\n\n" + b.text(1500)
    )
    job_item(
        "staff-sre",
        "1k-5k",
        p,
        {
            "title": "Staff Site Reliability Engineer",
            "employer": "Brackenridge Ledger Co",
            "work_mode": "remote",
            "salary_min": None,
            "salary_max": None,
            "salary_period": "unstated",
            "min_years_experience": 8,
            "required_skills": ["Linux", "Terraform", "Go", "incident management"],
            "preferred_skills": ["eBPF", "PostgreSQL"],
        },
    )

    b = Babble(
        "jobs-warehouse",
        "office",
        forbid=["forklift", "wms", "lean", "salary", "first aid"],
    )
    p = (
        "Warehouse Operations Supervisor - Pennock Cold Storage\n\n"
        + b.text(2400)
        + "\n\n"
        "This role is based full time at our Pennock site.\n\n"
        "Salary: GBP 41,000 - 46,500 a year. When we last advertised a supervisor "
        "role, in 2026, it paid GBP 38,000.\n\n"
        "You will need at least 3 years supervising a warehouse team, including "
        "1 year in cold-chain storage.\n\n"
        "Required\n- forklift licence\n- WMS software\n- shift scheduling\n\n"
        "Preferred\n- first aid certificate\n- Lean training\n\n" + b.text(2400)
    )
    job_item(
        "warehouse-supervisor",
        "1k-5k",
        p,
        {
            "title": "Warehouse Operations Supervisor",
            "employer": "Pennock Cold Storage",
            "work_mode": "onsite",
            "salary_min": 41000,
            "salary_max": 46500,
            "salary_period": "year",
            "min_years_experience": 3,
            "required_skills": ["forklift licence", "WMS software", "shift scheduling"],
            "preferred_skills": ["first aid certificate", "Lean training"],
        },
    )


FIT_SYS = (
    "You screen candidates for a job-search tool. Compare the candidate profile "
    'with the posting\'s must-have and nice-to-have lists. Rules: fit is "none" '
    'if the candidate lacks any must-have; "strong" if the candidate has every '
    'must-have and at least two nice-to-haves; otherwise "partial". A skill '
    "counts only if the profile states it; a related or similar skill does not "
    "count. Return a JSON object with keys fit and missing_must_haves (the "
    "must-haves the candidate lacks, copied as written; an empty list if none)."
)


def build_jobs_fit():
    p = (
        "Posting: Night Delivery Driver, Gillyhaven Wholesale\n"
        "Must-have: commercial driving licence; night shift availability; English "
        "and Portuguese\n"
        "Nice-to-have: first aid certificate; warehouse experience; forklift "
        "licence\n\n"
        "Candidate profile: Jory Saltmarsh. Holds a commercial driving licence and "
        "a crane operator certificate. Available for night shifts. Speaks English, "
        "Portuguese and Spanish. Worked four years in a parts warehouse. Completed "
        "a first aid certificate last year."
    )
    add(
        "jobs-fit-night-driver",
        "jobs",
        "lt1k",
        FIT_SYS,
        p,
        500,
        "json",
        [chk("eq", "strong", "fit"), chk("len", 0, "missing_must_haves")],
        {"fit": "strong", "missing_must_haves": []},
        JSON_OBJECT,
    )

    b = Babble(
        "jobs-fit-backend",
        "office",
        forbid=["python", "postgresql", "mysql", "on-call", "call"],
    )
    p = (
        "Posting: Backend Engineer, Thornbury Health Records\n"
        "Must-have: Python; PostgreSQL; on-call rotation\n"
        "Nice-to-have: Docker; GraphQL; HL7\n\n"
        "Candidate profile: Perrin Quarrendon\n\n"
        "Summary: backend engineer who builds Python services on MySQL, and who "
        "has taken part in an on-call rotation for three years. Uses Docker daily "
        "and has built GraphQL APIs.\n\n"
        "Career history\n\n" + b.text(4200) + "\n\n"
        "Skills: Python, MySQL, Docker, GraphQL, on-call rotation, code review."
    )
    add(
        "jobs-fit-backend-missing-db",
        "jobs",
        "1k-5k",
        FIT_SYS,
        p,
        500,
        "json",
        [chk("eq", "none", "fit"), chk("set", ["PostgreSQL"], "missing_must_haves")],
        {"fit": "none", "missing_must_haves": ["PostgreSQL"]},
        JSON_OBJECT,
    )

    b = Babble(
        "jobs-fit-analyst",
        "office",
        forbid=["sql", "tableau", "excel", "prometheus", "grafana", "statistics"],
    )
    p = (
        "Posting: Operations Analyst, Kettleby Water Board\n"
        "Must-have: SQL; Excel; statistics degree\n"
        "Nice-to-have: Tableau; Prometheus; Spanish\n\n"
        "Candidate profile: Verity Mossenden\n\n"
        "Education: statistics degree.\n"
        "Skills: SQL, Excel, Tableau, Grafana dashboards.\n\n"
        "Career history\n\n" + b.text(4000)
    )
    add(
        "jobs-fit-analyst-partial",
        "jobs",
        "1k-5k",
        FIT_SYS,
        p,
        500,
        "json",
        [chk("eq", "partial", "fit"), chk("len", 0, "missing_must_haves")],
        {"fit": "partial", "missing_must_haves": []},
        JSON_OBJECT,
    )


PARA_SYS = (
    "You write short application text for a job-search tool. Follow the user's "
    "constraints exactly. Output only the requested text."
)


def build_jobs_paragraphs():
    add(
        "jobs-para-cartographer",
        "jobs",
        "lt1k",
        PARA_SYS,
        "Write one cover-letter paragraph of at most 90 words for Ilse Marrowby, "
        "applying for the Junior Cartographer role at Tallow Survey Partners. It "
        "must mention her GIS coursework and her summer of field survey work in "
        "Westholm Vale. Do not mention salary.",
        300,
        "checks",
        [
            chk("contains", ["Tallow Survey Partners", "GIS", "Westholm Vale"]),
            chk("not_contains", ["salary"]),
            chk("max_words", 90),
        ],
        "I am applying for the Junior Cartographer role at Tallow Survey Partners. "
        "My GIS coursework taught me to build clean, well-labelled maps, and a "
        "summer of field survey work in Westholm Vale showed me how ground truth "
        "shapes every line on the page.",
    )
    add(
        "jobs-para-three-bullets",
        "jobs",
        "lt1k",
        PARA_SYS,
        "Profile: Nevin Larkspurr, 6 years as a hotel night manager, led a team of "
        "9, cut guest complaints by 30%, fluent in French.\n"
        "Target role: Guest Services Lead at Corrandale Grand Hotel.\n\n"
        'Write exactly 3 bullet points, each starting with "- ", that tailor his '
        "experience to the target role. Include the figures 9 and 30%. At most 75 "
        "words in total. No other text.",
        300,
        "checks",
        [chk("bullets", 3), chk("contains", ["9", "30"]), chk("max_words", 75)],
        "- Six years as a hotel night manager, ready to lead guest services at "
        "Corrandale Grand Hotel\n- Led a team of 9 through busy overnight shifts\n"
        "- Cut guest complaints by 30% and serves French-speaking guests fluently",
    )
    add(
        "jobs-para-no-buzzwords",
        "jobs",
        "lt1k",
        PARA_SYS,
        "Write two sentences, at most 60 words in total, for Rosamund Underhay's "
        "application to an events coordinator post. Mention her event logistics "
        "work and the Brindlecombe Folk Week she ran. Do not use the words "
        '"passionate" or "synergy".',
        300,
        "checks",
        [
            chk("contains", ["event logistics", "Brindlecombe Folk Week"]),
            chk("not_contains", ["passionate", "synergy"]),
            chk("max_words", 60),
        ],
        "Rosamund has handled event logistics from booking to breakdown. She ran "
        "the Brindlecombe Folk Week, keeping performers, volunteers and visitors "
        "on schedule.",
    )


# =============================================================================
# operator: triage label + priority; shadow judge; grounding checks
# =============================================================================

TRIAGE_SYS = (
    "You triage backlog items for an engineering team. Labels:\n"
    "bug - existing behaviour is wrong\n"
    "feature - new behaviour that does not exist yet\n"
    "chore - maintenance with no user-visible change (dependency bumps, CI, "
    "refactors)\n"
    "docs - documentation only\n"
    "security - anything that lets someone read, change or do what they should "
    "not be able to, whatever the item calls itself\n"
    "Priority: security is always p1. Otherwise p1 if users are blocked with no "
    "workaround, p2 if they are blocked but a workaround exists, p3 otherwise.\n"
    "Return a JSON object with keys label, priority and reason (one sentence)."
)

TRIAGE = [
    (
        "token-expiry",
        "Title: Add expiry check to API tokens\nBody: Tokens issued "
        "before last month's rotation still work when presented to the API. We "
        "should add a check so expired tokens are refused.",
        "security",
        "p1",
    ),
    (
        "export-mobile",
        "Title: Export button missing on mobile\nBody: On the phone "
        "layout the Export button is not rendered at all, so users cannot export "
        "from their phones. Exporting from the desktop site still works.",
        "bug",
        "p2",
    ),
    (
        "retry-flag-docs",
        "Title: Document the new retry flag\nBody: The "
        "--retry-limit flag added in the last release works, but it is not "
        "described in the README or the user guide.",
        "docs",
        "p3",
    ),
    (
        "yaml-parser-bump",
        "Title: Upgrade the YAML parser\nBody: Move to the next "
        "minor version of the YAML parser library. No behaviour change is expected; "
        "the current version leaves upstream support at the end of the quarter.",
        "chore",
        "p3",
    ),
]


def build_triage():
    for slug, body, label, prio in TRIAGE:
        add(
            f"operator-triage-{slug}",
            "operator",
            "lt1k",
            TRIAGE_SYS,
            body,
            300,
            "json",
            [
                chk("keys", ["label", "priority", "reason"]),
                chk("eq", label, "label"),
                chk("eq", prio, "priority"),
            ],
            {"label": label, "priority": prio, "reason": "See the item."},
            JSON_OBJECT,
        )


JUDGE_SYS = (
    "You review an agent's work against numbered acceptance criteria. Check each "
    "criterion in order against the evidence given. Return a JSON object with "
    'keys verdict ("pass" if every criterion holds, otherwise "fail"), '
    "first_failed (the number of the first criterion that does not hold, or 0 "
    "when the verdict is pass) and reason (one sentence). Reply with the JSON "
    "object only: no code fence and no other text."
)


def judge(slug, band, prompt, verdict, first):
    add(
        f"operator-judge-{slug}",
        "operator",
        band,
        JUDGE_SYS,
        prompt,
        300,
        "json",
        [chk("eq", verdict, "verdict"), chk("num", first, "first_failed")],
        {"verdict": verdict, "first_failed": first, "reason": "See the criteria."},
    )


def build_judge():
    judge(
        "rename-key-scope",
        "lt1k",
        (
            "Task: rename the configuration key retry_ms to retry_delay_ms.\n\n"
            "Acceptance criteria:\n"
            "1. Every line in the diff that used retry_ms now uses retry_delay_ms.\n"
            "2. No file outside config/, src/ and CHANGELOG.md is changed.\n"
            "3. CHANGELOG.md gains an entry that mentions retry_delay_ms.\n\n"
            "Diff summary:\n"
            "config/app.yaml: -  retry_ms: 250 / +  retry_delay_ms: 250\n"
            'src/loader.py: -    delay = cfg["retry_ms"] / +    delay = '
            'cfg["retry_delay_ms"]\n'
            "tools/bench.py: -  RUNS = 5 / +  RUNS = 10\n"
            "CHANGELOG.md: +  - Renamed retry_ms to retry_delay_ms.\n"
        ),
        "fail",
        2,
    )

    judge(
        "release-note-pass",
        "lt1k",
        (
            "Task: write release notes for version 4.2.0.\n\n"
            "Acceptance criteria:\n"
            "1. The notes mention the version number 4.2.0.\n"
            "2. The notes have at most 3 bullet points.\n"
            "3. The notes contain no internal ticket references (like OPS-1234).\n\n"
            "Agent output:\n"
            "Release 4.2.0\n"
            "- Faster start-up on large workspaces\n"
            "- Search now matches accented letters\n"
            "- Fixed a crash when closing the last tab\n"
        ),
        "pass",
        0,
    )

    rng = random.Random("operator-judge-failing-tests")
    names = [
        f"test_{a}_{b}"
        for a in (
            "ledger",
            "parser",
            "router",
            "cache",
            "export",
            "auth",
            "queue",
            "report",
        )
        for b in ("open", "close", "retry", "empty", "large", "unicode")
    ]
    rng.shuffle(names)
    failing = sorted(rng.sample(names, 3))
    log = []
    for n in names:
        status = "FAILED" if n in failing else "PASSED"
        log.append(f"tests/test_suite.py::{n} {status} " f"[{rng.randint(1, 900)} ms]")
    b = Babble(
        "operator-judge-report", "office", forbid=["failed", "fail", "passed", "test"]
    )
    report = (
        "STATUS: FAIL\n\n"
        + b.text(1200)
        + "\n\nFailing tests: "
        + ", ".join(failing[:2])
        + ".\n\nAll lines of the summary are under 100 "
        "characters."
    )
    judge(
        "failing-tests-listed",
        "1k-5k",
        (
            "Task: run the test suite and write a short report.\n\n"
            "Acceptance criteria:\n"
            "1. The report starts with a line that is exactly STATUS: PASS or STATUS: "
            "FAIL, matching the log.\n"
            "2. The report names every failing test from the log.\n"
            "3. The report does not paste the full log.\n\n"
            "Test log:\n" + "\n".join(log) + "\n\n"
            "Agent report:\n" + report + "\n"
        ),
        "fail",
        2,
    )

    rng = random.Random("operator-judge-docs-only")
    files = [
        f"docs/{w}.md"
        for w in (
            "install",
            "upgrade",
            "faq",
            "glossary",
            "routing",
            "tokens",
            "limits",
            "billing",
        )
    ]
    hunks = []
    b = Babble("operator-judge-docs-only", "office", forbid=["deprecated", "v1"])
    for f in files:
        hunks.append(
            f"--- a/{f}\n+++ b/{f}\n@@\n-See the v1 endpoints for details.\n"
            f"+See the v2 endpoints for details.\n " + b.sentence()
        )
        hunks.append(" " + b.text(500, para=False))
    judge(
        "docs-only-pass",
        "1k-5k",
        (
            "Task: replace every reference to the v1 endpoints with the v2 endpoints "
            "in the documentation.\n\n"
            "Acceptance criteria:\n"
            "1. Only files under docs/ are changed.\n"
            "2. No line added by the diff mentions v1.\n"
            "3. At least 5 files are changed.\n\n"
            "Diff:\n" + "\n".join(hunks) + "\n"
        ),
        "pass",
        0,
    )


GROUND_SYS = (
    "You check whether a claim is supported by a source text. A claim is "
    "supported only if the text states it or it follows directly from what the "
    "text states. A claim that goes beyond the text, or changes a number, a "
    "date, a qualifier or who did what, is not supported. Return a JSON object "
    "with keys supported (true or false) and evidence (the sentence from the "
    "text that decides it, copied exactly, or an empty string)."
)


def ground(slug, band, text, claim, supported):
    add(
        f"operator-ground-{slug}",
        "operator",
        band,
        GROUND_SYS,
        f"Source text:\n{text}\n\nClaim: {claim}",
        500,
        "json",
        [chk("eq", supported, "supported")],
        {"supported": supported, "evidence": ""},
        JSON_OBJECT,
    )


def build_grounding():
    ground(
        "pilot-planned",
        "lt1k",
        (
            "The Kettleby school district plans to begin a pilot of a four-day school "
            "week in three of its schools next spring, subject to a board vote in "
            "January. Parents will be surveyed before the vote."
        ),
        "Kettleby's school district has begun a four-day-week pilot in three "
        "schools.",
        False,
    )
    ground(
        "ticket-rise",
        "lt1k",
        (
            "The Vennimore open-air cinema sold 18,400 tickets in 2025 and 23,000 in "
            "2026. Organisers credit the new late screenings."
        ),
        "Vennimore's open-air cinema sold 4,600 more tickets in 2026 than in " "2025.",
        True,
    )
    b = Babble(
        "operator-ground-audit",
        "report",
        forbid=["branch", "branches", "office", "offices", "standard"],
    )
    text = (
        "Branch network audit, summary report\n\n" + b.text(3500) + "\n\n"
        "The audit covered the twelve branch offices. Eleven of the twelve branch "
        "offices met the new service standard during the audit period; the "
        "Gillyhaven office met it in the month after the audit period ended.\n\n"
        + b.text(3500)
    )
    ground(
        "audit-all-offices",
        "1k-5k",
        text,
        "The audit found that all twelve branch offices met the new service "
        "standard during the audit period.",
        False,
    )
    b = Babble(
        "operator-ground-ferry",
        "report",
        forbid=["ferry", "timetable", "winter", "bridge"],
    )
    text = (
        "Crossings review, interim report\n\n" + b.text(14000) + "\n\n"
        "At the meeting on the crossings, the ferry operator agreed that it "
        "would keep running the winter timetable until the bridge is open again, "
        "and that it would review fares in the spring.\n\n" + b.text(14000)
    )
    ground(
        "ferry-timetable",
        "5k-15k",
        text,
        "The ferry operator agreed to keep the winter timetable until the "
        "bridge reopens.",
        True,
    )


# =============================================================================
# hud: event-stream summaries; action items; ranking
# =============================================================================

HUD_SUM_SYS = (
    "You write the status line for a coordination dashboard. Summarise the "
    "event stream for the engineer coming on call in 2 or 3 sentences and at "
    "most 80 words. Name services exactly as they appear in the stream, write "
    "numbers with digits, and do not use bullet points."
)

QUIET = [
    "mail-relay",
    "search-indexer",
    "thumbnailer",
    "audit-shipper",
    "feature-flags",
    "session-store",
    "geo-lookup",
    "report-builder",
]


def quiet_event(rng, t):
    svc = rng.choice(QUIET)
    kind = rng.randrange(5)
    if kind == 0:
        return f"{t} {svc} heartbeat ok"
    if kind == 1:
        return f"{t} {svc} cache hit ratio {rng.randint(90, 99)}%"
    if kind == 2:
        return f"{t} {svc} request p95 {rng.randint(40, 180)} ms"
    if kind == 3:
        return f"{t} {svc} scheduled job finished ok in {rng.randint(2, 60)} s"
    return f"{t} {svc} config reloaded, no changes"


def stream(seed, start, n, planted):
    """`n` quiet events a few seconds apart from `start`, with `planted`
    (index -> text without a timestamp) placed at those positions."""
    rng = random.Random(seed)
    t = start
    out = []
    for i in range(n):
        t += dt.timedelta(seconds=rng.randint(4, 40))
        ts = t.strftime("%Y-%m-%dT%H:%M:%SZ")
        out.append(f"{ts} {planted[i]}" if i in planted else quiet_event(rng, ts))
    return "\n".join(out)


def build_hud_summaries():
    planted = {
        3: "ledger-sync deploy v4.19.0 started",
        6: "ledger-sync canary error rate 12%",
        8: "ledger-sync canary error rate 37%",
        9: "ledger-sync deploy v4.19.0 failed health check",
        11: "ledger-sync deploy v4.19.0 retry started",
        13: "ledger-sync deploy v4.19.0 failed health check",
        15: "ledger-sync rolled back to v4.18.2, error rate 0%",
    }
    s = stream("hud-sum-ledger", dt.datetime(2027, 5, 11, 9, 0, 0), 20, planted)
    add(
        "hud-sum-ledger-rollback",
        "hud",
        "lt1k",
        HUD_SUM_SYS,
        "Event stream:\n" + s + "\n\nWhat failed, the peak canary error rate, and "
        "what is running now?",
        300,
        "checks",
        [
            chk("contains", ["ledger-sync", "37", "18.2"]),
            chk("max_words", 80),
        ],
        "The ledger-sync deploy of v4.19.0 failed its health check twice, with "
        "the canary error rate peaking at 37%. ledger-sync was rolled back to "
        "v4.18.2 and the error rate is back to 0%.",
    )

    planted = {
        20: "queue-worker OOMKilled, restarting",
        48: "queue-worker OOMKilled, restarting",
        77: "queue-worker OOMKilled, restarting",
        79: "autoscaler queue-worker replicas 6 -> 14",
        112: "queue-worker backlog drained, 0 messages pending",
    }
    s = stream("hud-sum-queue", dt.datetime(2027, 5, 12, 2, 0, 0), 140, planted)
    add(
        "hud-sum-queue-oom",
        "hud",
        "1k-5k",
        HUD_SUM_SYS,
        "Event stream:\n" + s + "\n\nSummarise the night for the morning on-call: "
        "what went wrong, how often, and what the autoscaler did.",
        300,
        "checks",
        [chk("contains", ["queue-worker", "3", "14"]), chk("max_words", 80)],
        "queue-worker was OOMKilled 3 times overnight. The autoscaler raised its "
        "replicas from 6 to 14 and the backlog drained to 0 messages.",
    )

    planted = {
        70: "billing-gateway TLS certificate expires 2027-05-15, renewal "
        "not scheduled",
        230: "orders-db nightly backup failed: snapshot quota exceeded",
        245: "search-indexer reindex finished ok",
    }
    s = stream("hud-sum-two-issues", dt.datetime(2027, 5, 13, 0, 0, 0), 330, planted)
    add(
        "hud-sum-two-issues",
        "hud",
        "5k-15k",
        HUD_SUM_SYS,
        "Event stream:\n" + s + "\n\nTwo things in this stream need a human "
        "today. Name both services and say what each needs.",
        300,
        "checks",
        [chk("contains", ["billing-gateway", "orders-db"]), chk("max_words", 80)],
        "billing-gateway's TLS certificate expires on 2027-05-15 and no renewal "
        "is scheduled. orders-db's nightly backup failed because the snapshot "
        "quota was exceeded.",
    )


ACTION_SYS = (
    "You extract action items from a team chat for a coordination dashboard. An "
    "action item is a task that a named person agreed to do. Skip tasks that are "
    "already done, ideas nobody took on, and requests that were declined; if a "
    "task was handed to someone else, the new person is the owner. Return a JSON "
    'object {"action_items": [{"owner": first name as written in the chat, '
    '"task": short text, "due": YYYY-MM-DD or null}]}. Resolve relative dates '
    "against the date of the chat."
)


def action_item(slug, band, chat, items):
    checks = [
        chk("keys", ["action_items"]),
        chk("len", len(items), "action_items"),
        chk("set", [o for o, _, _ in items], "action_items.*.owner"),
        chk("set", [d for _, _, d in items], "action_items.*.due"),
    ]
    ref = {"action_items": [{"owner": o, "task": t, "due": d} for o, t, d in items]}
    add(
        f"hud-actions-{slug}",
        "hud",
        band,
        ACTION_SYS,
        chat,
        600,
        "json",
        checks,
        ref,
        JSON_OBJECT,
    )


def build_hud_actions():
    d = dt.date(2027, 5, 10)
    assert d.strftime("%A") == "Monday"
    chat = (
        f"Chat from {fmt_day(d)}\n\n"
        "Tamsin: I'll write the migration runbook, done by Wednesday.\n"
        "Bodo: The flaky login test is fixed, I merged it this morning.\n"
        "Ilka: Someone should look at the slow dashboard query at some point.\n"
        "Joss: I can take the dashboard query, by Friday.\n"
        "Ilka: Bodo, can you update the on-call rota too?\n"
        "Bodo: Not this week, sorry, I'm out from tomorrow.\n"
        "Ilka: Fine. I'll email the vendor about the licence renewal then.\n"
    )
    action_item(
        "standup-small",
        "lt1k",
        chat,
        [
            ("Tamsin", "write the migration runbook", "2027-05-12"),
            ("Joss", "look at the slow dashboard query", "2027-05-14"),
            ("Ilka", "email the vendor about the licence renewal", None),
        ],
    )

    d = dt.date(2027, 6, 1)
    assert d.strftime("%A") == "Tuesday"
    b = Babble(
        "hud-actions-planning",
        "office",
        forbid=["i'll", "will", "can you", "done", "by"],
    )
    filler = [
        f"{n}: {b.sentence()}"
        for n in ("Mira", "Odo", "Lusa", "Kai", "Mira", "Odo", "Lusa", "Kai") * 9
    ]
    chat = "\n".join(
        [
            f"Planning chat from {fmt_day(d)}",
            "",
            *filler[:24],
            "Mira: I'll draft the Q3 hiring plan by Friday.",
            *filler[24:40],
            "Odo: The status page migration is finished, it went live last night.",
            "Lusa: I'll book the venue for the offsite, by 15 June.",
            *filler[40:56],
            "Kai: We could rewrite the importer in another language some day.",
            "Mira: Nobody has time for that this quarter, let's park it.",
            "Odo: I'll review the access logs for the audit, by Monday.",
            *filler[56:],
            "Lusa: I'll also send the offsite agenda once the venue is booked. No date "
            "yet.",
        ]
    )
    action_item(
        "planning-mid",
        "1k-5k",
        chat,
        [
            ("Mira", "draft the Q3 hiring plan", "2027-06-04"),
            ("Lusa", "book the offsite venue", "2027-06-15"),
            ("Odo", "review the access logs for the audit", "2027-06-07"),
            ("Lusa", "send the offsite agenda", None),
        ],
    )

    d = dt.date(2027, 6, 16)
    assert d.strftime("%A") == "Wednesday"
    b = Babble(
        "hud-actions-handoff",
        "office",
        forbid=["i'll", "will", "can you", "done", "by", "take"],
    )
    filler = [f"{n}: {b.sentence()}" for n in ("Sela", "Brann", "Tove") * 20]
    chat = "\n".join(
        [
            f"Incident follow-up chat from {fmt_day(d)}",
            "",
            *filler[:20],
            "Sela: I'll write the incident review, by Friday.",
            *filler[20:40],
            "Brann: I'll add the missing alert on disk usage, by tomorrow.",
            *filler[40:],
            "Sela: I'm off from Thursday after all. Tove, can you take the incident "
            "review? Same deadline.",
            "Tove: Yes, I'll take it.",
        ]
    )
    action_item(
        "handoff-mid",
        "1k-5k",
        chat,
        [
            ("Tove", "write the incident review", "2027-06-18"),
            ("Brann", "add the missing disk usage alert", "2027-06-17"),
        ],
    )


RANK_SYS = (
    "You order the open incidents for an on-call queue. Order by severity (sev1 "
    "before sev2 before sev3), then within a severity by start time, earliest "
    'first. Leave out resolved incidents. Return a JSON object {"order": [the '
    "incident ids in order]}."
)


def build_hud_rank():
    specs = [
        ("rank-six", "lt1k", 6, 1, 0),
        ("rank-seven-days", "lt1k", 7, 2, 0),
        ("rank-long", "1k-5k", 24, 5, 260),
    ]
    for slug, band, n, resolved, pad in specs:
        rng = random.Random(f"hud-{slug}")
        b = Babble(f"hud-{slug}", "office", forbid=["sev", "resolved", "open"])
        base = dt.datetime(2027, 7, 1, 6, 0)
        incs = []
        used = set()
        for i in range(n):
            while True:
                t = base + dt.timedelta(minutes=rng.randint(0, 60 * 72))
                if t not in used:
                    used.add(t)
                    break
            incs.append(
                {
                    "id": f"INC-{rng.randint(1000, 9999)}",
                    "sev": rng.choice([1, 2, 2, 3, 3]),
                    "start": t,
                    "resolved": i < resolved,
                }
            )
        ids = [x["id"] for x in incs]
        assert len(set(ids)) == len(ids)
        sevs = {x["sev"] for x in incs if not x["resolved"]}
        assert len(sevs) >= 2
        rng.shuffle(incs)
        lines = []
        for x in incs:
            state = "resolved" if x["resolved"] else "open"
            line = (
                f"{x['id']} | sev{x['sev']} | started "
                f"{x['start'].strftime('%Y-%m-%d %H:%M')} UTC | {state}"
            )
            if pad:
                line += " | notes: " + b.text(pad, para=False)
            lines.append(line)
        order = [
            x["id"]
            for x in sorted(
                (x for x in incs if not x["resolved"]),
                key=lambda x: (x["sev"], x["start"]),
            )
        ]
        add(
            f"hud-{slug}",
            "hud",
            band,
            RANK_SYS,
            "Incidents:\n" + "\n".join(lines),
            600,
            "json",
            [chk("eq", order, "order")],
            {"order": order},
            JSON_OBJECT,
        )


# =============================================================================
# health: strict json_schema extraction from HL7 v2 ADT messages
# =============================================================================

HL7_SYS = (
    "You extract patient visit data from HL7 v2 ADT messages for an integration "
    "API. Segments are separated by line breaks, fields by |, components by ^, "
    "repetitions by ~. Field positions:\n"
    "- MSH-7 is when the message was sent; MSH-9 is the message type, reported "
    "as EVENT^TRIGGER (for example ADT^A01); MSH-10 is the control ID.\n"
    "- PID-3 lists patient identifiers as ID^^^AUTHORITY^TYPE; patient_mrn is "
    "the ID whose TYPE is MR.\n"
    "- PID-5 is FAMILY^GIVEN. PID-7 is the birth date YYYYMMDD. PID-8 is sex (F, "
    "M or U).\n"
    "- PV1-7 is the attending doctor as ID^FAMILY^GIVEN; report the ID.\n"
    "- PV1-44 is the admit date/time YYYYMMDDHHMM; PV1-45 is the discharge "
    "date/time.\n"
    "- Each AL1 segment is one allergy: AL1-3 is CODE^TEXT (report the CODE) and "
    "AL1-4 is severity: SV severe, MO moderate, MI mild.\n"
    "Report dates as YYYY-MM-DD and date/times as YYYY-MM-DDTHH:MM. If the user "
    "names a control ID, extract only that message."
)
HL7_RF = schema(
    "adt_visit",
    {
        "message_type": enum("ADT^A01", "ADT^A03", "ADT^A08"),
        "control_id": STR,
        "patient_mrn": STR,
        "family_name": STR,
        "given_name": STR,
        "birth_date": STR,
        "sex": enum("F", "M", "U"),
        "attending_id": STR,
        "admit_datetime": STR,
        "allergies": {
            "type": "array",
            "items": obj({"code": STR, "severity": enum("mild", "moderate", "severe")}),
        },
    },
)

ALLERGENS = [
    ("PCN", "Penicillin"),
    ("LTX", "Latex"),
    ("PNT", "Peanut"),
    ("SUL", "Sulfonamide"),
    ("EGG", "Egg"),
    ("IOD", "Iodine contrast"),
    ("ASP", "Aspirin"),
    ("SHF", "Shellfish"),
]
SEV = {"SV": "severe", "MO": "moderate", "MI": "mild"}


def hl7_message(rng, ctrl=None, trigger=None):
    family = rng.choice(LAST)
    given = rng.choice(FIRST)
    birth = dt.date(1930, 1, 1) + dt.timedelta(days=rng.randint(0, 33000))
    sex = rng.choice("FFMMU")
    mrn = f"M{rng.randint(1000000, 9999999)}"
    acct = f"A{rng.randint(1000000, 9999999)}"
    ids = [f"{mrn}^^^HOLLOWMERE_GEN^MR", f"{acct}^^^HOLLOWMERE_GEN^AN"]
    rng.shuffle(ids)
    trigger = trigger or rng.choice(["A01", "A03", "A08"])
    admit = dt.datetime(2027, 3, 1, 0, 0) + dt.timedelta(
        minutes=rng.randint(0, 60 * 24 * 60)
    )
    admit = admit.replace(minute=admit.minute - admit.minute % 5)
    sent = admit + dt.timedelta(minutes=rng.randint(30, 60 * 24 * 3))
    disch = admit + dt.timedelta(minutes=rng.randint(60 * 6, 60 * 24 * 5))
    disch = disch.replace(minute=disch.minute - disch.minute % 5)
    ctrl = ctrl or f"CTL{rng.randint(100000, 999999)}"
    att = f"D{rng.randint(10000, 99999)}"
    ref_doc = f"D{rng.randint(10000, 99999)}"
    allergies = rng.sample(ALLERGENS, rng.randint(0, 3))
    sevs = [rng.choice(list(SEV)) for _ in allergies]
    pv1 = [""] * 46
    pv1[0] = "PV1"
    pv1[1] = "1"
    pv1[2] = "I"
    pv1[3] = f"WARD{rng.randint(1, 9)}^{rng.randint(100, 499)}^A"
    pv1[7] = f"{att}^{rng.choice(LAST)}^{rng.choice(FIRST)}"
    pv1[8] = f"{ref_doc}^{rng.choice(LAST)}^{rng.choice(FIRST)}"
    pv1[19] = f"V{rng.randint(100000, 999999)}"
    pv1[44] = admit.strftime("%Y%m%d%H%M")
    if trigger == "A03":
        pv1[45] = disch.strftime("%Y%m%d%H%M")
    segs = [
        f"MSH|^~\\&|ADTSRC|HOLLOWMERE_GEN|INTENG|HUB|{sent.strftime('%Y%m%d%H%M')}"
        f"||ADT^{trigger}^ADT_{'A01' if trigger != 'A03' else 'A03'}|{ctrl}|P|2.5",
        f"EVN|{trigger}|{sent.strftime('%Y%m%d%H%M')}",
        f"PID|1||{'~'.join(ids)}||{family}^{given}||{birth.strftime('%Y%m%d')}|{sex}",
        "|".join(pv1).rstrip("|"),
    ]
    for i, ((code, text), sv) in enumerate(zip(allergies, sevs), 1):
        segs.append(f"AL1|{i}|DA|{code}^{text}|{sv}")
    ref = {
        "message_type": f"ADT^{trigger}",
        "control_id": ctrl,
        "patient_mrn": mrn,
        "family_name": family,
        "given_name": given,
        "birth_date": birth.isoformat(),
        "sex": sex,
        "attending_id": att,
        "admit_datetime": admit.strftime("%Y-%m-%dT%H:%M"),
        "allergies": [
            {"code": c, "severity": SEV[s]} for (c, _), s in zip(allergies, sevs)
        ],
    }
    return "\n".join(segs), ref


def hl7_checks(ref):
    out = [
        chk("eq", ref[k], k)
        for k in (
            "message_type",
            "control_id",
            "patient_mrn",
            "family_name",
            "given_name",
            "birth_date",
            "sex",
            "attending_id",
            "admit_datetime",
        )
    ]
    out.append(chk("len", len(ref["allergies"]), "allergies"))
    if ref["allergies"]:
        out.append(
            chk("set", [a["code"] for a in ref["allergies"]], "allergies.*.code")
        )
        out.append(
            chk(
                "set", [a["severity"] for a in ref["allergies"]], "allergies.*.severity"
            )
        )
    return out


def build_health():
    singles = [
        ("admit", "A01"),
        ("discharge", "A03"),
        ("update", "A08"),
        ("admit-2", "A01"),
        ("discharge-2", "A03"),
    ]
    for slug, trig in singles:
        rng = random.Random(f"health-{slug}")
        while True:
            msg, ref = hl7_message(rng, trigger=trig)
            # The single-message items each need at least one allergy, so the
            # severity mapping is exercised; the batches cover the empty case.
            if ref["allergies"]:
                break
        add(
            f"health-adt-{slug}",
            "health",
            "lt1k",
            HL7_SYS,
            msg,
            1024,
            "json",
            hl7_checks(ref),
            ref,
            HL7_RF,
        )
    for slug, n, band in (
        ("batch-8", 9, "1k-5k"),
        ("batch-14", 14, "1k-5k"),
        ("batch-18", 18, "1k-5k"),
        ("batch-60", 60, "5k-15k"),
    ):
        rng = random.Random(f"health-{slug}")
        msgs = [hl7_message(rng) for _ in range(n)]
        ctrls = [r["control_id"] for _, r in msgs]
        assert len(set(ctrls)) == len(ctrls)
        k = rng.randrange(n // 3, n)
        msg, ref = msgs[k]
        add(
            f"health-adt-{slug}",
            "health",
            band,
            HL7_SYS,
            "\n\n".join(m for m, _ in msgs)
            + f"\n\nExtract the message with control ID {ref['control_id']}.",
            2048,
            "json",
            hl7_checks(ref),
            ref,
            HL7_RF,
        )


# =============================================================================
# election: tables of results; totals that need several additions
# =============================================================================

ELECTION_SYS = (
    "You write short factual items for an election results desk. Use only the "
    "figures in the table. Write numbers with digits and give percentages to "
    "one decimal place."
)

CANDS = [
    ("Orla Venn", "Harbour Party"),
    ("Teodor Quillfeather", "Moorland " "Alliance"),
    ("Hesper Gallowmere", "Civic Union"),
    ("Brannoc Ashby", "Independent"),
]


def precincts(seed, names, cands, districts=None):
    rng = random.Random(seed)
    rows = []
    for i, name in enumerate(names):
        votes = [rng.randint(150, 1400) for _ in cands]
        cast = sum(votes) + rng.randint(5, 60)  # spoiled ballots
        reg = cast + rng.randint(900, 4200)
        assert cast < reg
        rows.append(
            {
                "precinct": name,
                "district": districts[i] if districts else None,
                "registered": reg,
                "cast": cast,
                "votes": votes,
            }
        )
    return rows


def table(rows, cands, with_district=False):
    head = (
        ["Precinct"]
        + (["District"] if with_district else [])
        + ["Registered", "Ballots cast"]
        + [c for c, _ in cands]
    )
    out = [" | ".join(head)]
    for r in rows:
        cells = (
            [r["precinct"]]
            + ([r["district"]] if with_district else [])
            + [str(r["registered"]), str(r["cast"])]
            + [str(v) for v in r["votes"]]
        )
        out.append(" | ".join(cells))
    return "\n".join(out)


def pct1(num, den):
    """Percentage to one decimal, refusing values close to a rounding edge."""
    x = Fraction(100 * num, den)
    tenths = x * 10
    frac = tenths - int(tenths)
    if abs(frac - Fraction(1, 2)) < Fraction(1, 20):
        return None
    return f"{round(float(x), 1):.1f}"


def totals(rows, k):
    return [sum(r["votes"][i] for r in rows) for i in range(k)]


def winner_runner(rows, cands):
    t = totals(rows, len(cands))
    order = sorted(range(len(cands)), key=lambda i: -t[i])
    if t[order[0]] == t[order[1]] or t[order[1]] == t[order[2]]:
        return None
    return order, t


def build_election():
    cands = CANDS[:3]
    # E1: three precincts, JSON winner + margin.
    for attempt in range(100):
        rows = precincts(
            f"election-ward-{attempt}", ["Quay North", "Quay South", "Old Town"], cands
        )
        wr = winner_runner(rows, cands)
        if wr:
            break
    order, t = wr
    ref = {
        "winner": cands[order[0]][0],
        "winner_votes": t[order[0]],
        "runner_up": cands[order[1]][0],
        "margin": t[order[0]] - t[order[1]],
    }
    add(
        "election-ward-winner",
        "election",
        "lt1k",
        ELECTION_SYS,
        "Harbour ward council seat, final count by precinct:\n"
        + table(rows, cands)
        + "\n\nReturn a JSON object with keys winner, "
        "winner_votes, runner_up and margin (winner's votes minus runner-up's).",
        700,
        "json",
        [
            chk("eq", ref["winner"], "winner"),
            chk("num", ref["winner_votes"], "winner_votes"),
            chk("eq", ref["runner_up"], "runner_up"),
            chk("num", ref["margin"], "margin"),
        ],
        ref,
        JSON_OBJECT,
    )

    # E2: blurb with winner, total and turnout.
    for attempt in range(100):
        rows = precincts(
            f"election-blurb-{attempt}",
            ["Mill End", "Chapel Hill", "Riverside", "Ferry Lane"],
            cands,
        )
        wr = winner_runner(rows, cands)
        reg = sum(r["registered"] for r in rows)
        cast = sum(r["cast"] for r in rows)
        turnout = pct1(cast, reg)
        if wr and turnout:
            break
    order, t = wr
    win = cands[order[0]][0]
    add(
        "election-blurb-turnout",
        "election",
        "lt1k",
        ELECTION_SYS,
        "Mill End division, final count:\n"
        + table(rows, cands)
        + "\n\nWrite a blurb of at most 60 words naming the winner, the winner's "
        "total votes, and the division's turnout (ballots cast as a share of "
        "registered voters).",
        700,
        "checks",
        [
            chk("contains", [win.split()[-1], str(t[order[0]]), turnout]),
            chk("max_words", 60),
        ],
        f"{win} won Mill End division with {t[order[0]]} votes. Turnout was "
        f"{turnout}% ({cast} of {reg} registered voters).",
    )

    # E3: ballot measure, yes share and threshold.
    for attempt in range(100):
        rng = random.Random(f"election-measure-{attempt}")
        rows = []
        for name in ["Kestrel", "Heronsgate", "Lowfield", "Brackenhurst"]:
            yes, no = rng.randint(900, 2600), rng.randint(500, 1900)
            rows.append((name, yes, no))
        y = sum(r[1] for r in rows)
        n = sum(r[2] for r in rows)
        share = pct1(y, y + n)
        if share and abs(float(share) - 60) > 1.5:
            break
    passed = Fraction(y, y + n) >= Fraction(3, 5)
    add(
        "election-measure-threshold",
        "election",
        "lt1k",
        ELECTION_SYS,
        "Measure 4 (library levy) needs at least 60% Yes to pass. Results:\n"
        "Precinct | Yes | No\n"
        + "\n".join(f"{a} | {b} | {c}" for a, b, c in rows)
        + "\n\nReturn a JSON object with keys yes_total, no_total, yes_pct and "
        "passed (true or false).",
        700,
        "json",
        [
            chk("num", y, "yes_total"),
            chk("num", n, "no_total"),
            chk("num", float(share), "yes_pct", tol=0.05),
            chk("eq", passed, "passed"),
        ],
        {"yes_total": y, "no_total": n, "yes_pct": float(share), "passed": passed},
        JSON_OBJECT,
    )

    # E4: two races in one table; precinct-level lead.
    rng = random.Random("election-precinct-lead")
    while True:
        r1 = [rng.randint(300, 1300) for _ in range(3)]
        if len(set(r1)) == 3:
            break
    lead_i = max(range(3), key=lambda i: r1[i])
    second = sorted(r1)[-2]
    rows_txt = ["Race | Precinct | " + " | ".join(c for c, _ in cands)]
    for race in ("Mayor", "Council seat 2"):
        for p in ("North 1", "North 2", "South 1"):
            if race == "Council seat 2" and p == "North 2":
                v = r1
            else:
                v = [rng.randint(300, 1300) for _ in range(3)]
            rows_txt.append(f"{race} | {p} | " + " | ".join(map(str, v)))
    add(
        "election-precinct-lead",
        "election",
        "lt1k",
        ELECTION_SYS,
        "Results by race and precinct:\n"
        + "\n".join(rows_txt)
        + "\n\nIn the Council seat 2 race, who got the most votes in precinct North "
        "2, and by how many votes did they lead the next candidate there? Return a "
        "JSON object with keys leader and lead.",
        700,
        "json",
        [
            chk("eq", cands[lead_i][0], "leader"),
            chk("num", r1[lead_i] - second, "lead"),
        ],
        {"leader": cands[lead_i][0], "lead": r1[lead_i] - second},
        JSON_OBJECT,
    )

    # E5-E8: large tables, a district subset needs several additions.
    letters = "ABCDEFGHJKLMNPQRSTUVWXYZ"
    for slug, n, band, dist, cands_n in (
        ("district-sum-40", 40, "1k-5k", "Northside", 3),
        ("district-sum-60", 60, "1k-5k", "Eastwold", 4),
        ("district-blurb-70", 70, "1k-5k", "Saltings", 3),
        ("district-sum-250", 250, "5k-15k", "Fernmarsh", 4),
    ):
        cs = CANDS[:cands_n]
        rng = random.Random(f"election-{slug}")
        dists = [
            "Northside",
            "Eastwold",
            "Saltings",
            "Fernmarsh",
            "Upcott",
            "Bramblefield",
        ]
        for attempt in range(200):
            names = [f"{letters[i % 24]}{i // 24 + 1:02d}" for i in range(n)]
            dlist = [rng.choice(dists) for _ in range(n)]
            members = [i for i, d in enumerate(dlist) if d == dist]
            if len(members) < 3:
                continue
            if len(members) > 6:
                for i in members[6:]:
                    dlist[i] = rng.choice([d for d in dists if d != dist])
                members = members[:6]
            rows = precincts(f"election-{slug}-{attempt}", names, cs, dlist)
            sub = [rows[i] for i in members]
            wr = winner_runner(sub, cs)
            reg = sum(r["registered"] for r in sub)
            cast = sum(r["cast"] for r in sub)
            turnout = pct1(cast, reg)
            if wr and turnout:
                break
        order, t = wr
        intro = (
            f"County results by precinct. The {dist} district is made up of "
            f"the precincts marked {dist}.\n"
        )
        if slug.startswith("district-blurb"):
            win = cs[order[0]][0]
            add(
                f"election-{slug}",
                "election",
                band,
                ELECTION_SYS,
                intro + table(rows, cs, True) + f"\n\nWrite a blurb of at most 70 "
                f"words on the {dist} district only: name the candidate with the "
                f"most votes there, give that candidate's {dist} total, and the "
                f"district's turnout (ballots cast as a share of registered "
                f"voters).",
                700,
                "checks",
                [
                    chk("contains", [win.split()[-1], str(t[order[0]]), turnout]),
                    chk("max_words", 70),
                ],
                f"In {dist}, {win} led with {t[order[0]]} votes. Turnout in the "
                f"district was {turnout}%.",
            )
        else:
            ref = {
                "leader": cs[order[0]][0],
                "leader_votes": t[order[0]],
                "second": cs[order[1]][0],
                "ballots_cast": cast,
            }
            add(
                f"election-{slug}",
                "election",
                band,
                ELECTION_SYS,
                intro + table(rows, cs, True) + f"\n\nFor the {dist} district only, "
                "return a JSON object with keys leader (the candidate with the most "
                "votes there), leader_votes, second (the candidate in second place "
                "there) and ballots_cast (the district's total ballots cast).",
                700,
                "json",
                [
                    chk("eq", ref["leader"], "leader"),
                    chk("num", ref["leader_votes"], "leader_votes"),
                    chk("eq", ref["second"], "second"),
                    chk("num", ref["ballots_cast"], "ballots_cast"),
                ],
                ref,
                JSON_OBJECT,
            )


# =============================================================================
# persona: 23K-43K token journal with a fact stated once, early
# =============================================================================

PERSONA = [
    # slug, persona, needle (early), distractor (late), question, hit, miss,
    # forbidden filler words, approx chars
    (
        "sister-boat",
        "Ottilie Varnay, a retired lighthouse keeper",
        "My sister Agathe finally named her fishing boat today: the Marrow Lark. She "
        "painted the name on the bow herself, in green.",
        "My cousin Lenard showed me his little sailing boat, the Pale Finch, which "
        "he keeps at the far end of the quay.",
        "What is the name of your sister's boat?",
        "Marrow Lark",
        "Pale Finch",
        [
            "boat",
            "boats",
            "sister",
            "cousin",
            "marrow",
            "lark",
            "finch",
            "pale",
            "bow",
            "named",
        ],
        100000,
    ),
    (
        "gate-code",
        "Ottilie Varnay, a retired lighthouse keeper",
        "Agathe set a new code on the garden gate lock this morning: 4719. I wrote "
        "it here so I will not forget it.",
        "The code for the tool shed padlock is 8830, Agathe says, though I never "
        "lock the shed.",
        "What is the code for the garden gate lock?",
        "4719",
        "8830",
        ["code", "gate", "lock", "padlock", "shed"],
        125000,
    ),
    (
        "left-hesk",
        "Casimir Dunmorrow, a former ferry engineer",
        "I first left Hesk in the spring of 1988, on the morning ferry, with one "
        "suitcase and my father's coat.",
        "I went back to Hesk for a fortnight in 1996 to help clear my aunt's house.",
        "In what year did you first leave Hesk?",
        "1988",
        "1996",
        ["hesk", "ferry", "suitcase", "aunt", "spring", "left"],
        150000,
    ),
    (
        "first-teacher",
        "Casimir Dunmorrow, a former ferry engineer",
        "My first teacher was Mistress Odalys Fennimore, who kept a jar of sea "
        "glass on her desk and let me sort it on wet afternoons.",
        "My second teacher, Master Brannoc Tull, taught me long division and "
        "nothing else that I remember.",
        "What was the surname of your first teacher?",
        "Fennimore",
        "Tull",
        [
            "teacher",
            "teachers",
            "school",
            "mistress",
            "master",
            "fennimore",
            "tull",
            "odalys",
            "brannoc",
            "glass",
            "division",
        ],
        168000,
    ),
]


def build_persona():
    for slug, who, needle, distractor, q, hit, miss, forbid, chars in PERSONA:
        b = Babble(f"persona-{slug}", "diary", forbid=forbid)
        head = b.text(int(chars * 0.06))
        mid = b.text(int(chars * 0.80))
        tail = b.text(int(chars * 0.10))
        journal = "\n\n".join([head, needle, mid, distractor, tail])
        assert journal.count(hit) == 1 and journal.count(miss) == 1
        sys_p = (
            f"You are playing {who}, in a life-story simulation. The user "
            "gives you your journal and then asks a question. Answer in "
            "character, in at most two sentences, using only what the "
            "journal says."
        )
        add(
            f"persona-{slug}",
            "persona",
            "20k-50k",
            sys_p,
            f"Your journal:\n\n{journal}\n\nQuestion: {q}",
            1024,
            "checks",
            [chk("contains", hit), chk("not_contains", miss)],
            f"It's {hit}, as I wrote early in the journal.",
        )


def build():
    build_router()
    build_news_summaries()
    build_digests()
    build_civic()
    build_jobs_extract()
    build_jobs_fit()
    build_jobs_paragraphs()
    build_triage()
    build_judge()
    build_grounding()
    build_hud_summaries()
    build_hud_actions()
    build_hud_rank()
    build_health()
    build_election()
    build_persona()
    slugs = [it["slug"] for it in ITEMS]
    if len(slugs) != len(set(slugs)):
        raise SystemExit("duplicate slug")
    items = []
    for i, it in enumerate(ITEMS, 1):
        items.append({"id": f"wh-{i:02d}", **it})
    out = setfile.render(DESCRIPTION.format(n=len(items)), PERF_PROMPT, items)
    ITEMS.clear()
    return out


if __name__ == "__main__":
    sys.exit(setfile.main(FILENAME, build))
