"""Seeded filler text for the workhorse set (gen/build_workhorse.py).

Long prompts need bulk that reads like the surrounding document but carries no
fact a question could hinge on: the filler has no digits and no number words,
and each caller passes the words its question depends on as `forbid`, so a
planted fact is the only place they occur. Every name is invented.

The same seed always gives the same text (random.Random with a str seed is
stable across Python versions since 3.2).
"""

import random
import re

NUMBER_WORDS = (
    "one two three four five six seven eight nine ten eleven twelve twenty "
    "thirty forty fifty hundred thousand million first second third fourth "
    "fifth once twice dozen half"
).split()

FIRST = (
    "Aurel Bettany Casimir Delphine Emrys Fenna Gideon Hester Isolde Jory "
    "Kestrel Lorcan Mirabel Nevin Orsolya Perrin Quenby Rosamund Severin "
    "Tamsin Ulric Verity Wystan Yselda Zebedee"
).split()

LAST = (
    "Ashgrove Brackwater Cindervale Dunmorrow Elderwick Farrowby Gorsemoor "
    "Hollowmere Inchbold Juniperlee Kettleby Larkspurr Mossenden Nettlefold "
    "Oakhaven Pellingham Quarrendon Rookwood Saltmarsh Thornbury Underhay "
    "Vexley Willowmere Yarrowby"
).split()

TOPICS = {
    "civic": (
        "the drainage survey|the verge-cutting contract|the bus shelter design|"
        "the allotment waiting list|the library refurbishment|the street lighting "
        "review|the play area inspection|the market licence terms|the tree "
        "preservation list|the recycling depot hours|the footpath signage|the "
        "flood defence plan|the cemetery maintenance schedule|the youth club "
        "lease|the parking enforcement report|the planning portal upgrade"
    ),
    "office": (
        "the quarterly roadmap|the onboarding guide|the vendor review|the "
        "office move|the hiring plan|the customer survey|the support rota|the "
        "design system|the release checklist|the training budget|the travel "
        "policy|the accessibility audit|the internal wiki|the procurement "
        "process|the team charter|the partner programme"
    ),
    "diary": (
        "the apple trees|the old wireless set|the kitchen window|the harbour "
        "wall|the neighbour's terrier|the knitting basket|the rain barrel|the "
        "bread oven|the lane to the village|the church bells|the herb bed|the "
        "letters in the drawer|the cliff path|the woodstove|the tide tables|"
        "the market stall|the bramble hedge|the reading lamp"
    ),
    "report": (
        "the staffing model|the supplier contracts|the service standard|the "
        "complaints process|the maintenance backlog|the risk register|the "
        "training records|the inspection regime|the customer charter|the data "
        "retention rules|the procurement framework|the facilities plan|the "
        "governance review|the performance dashboard"
    ),
}

TEMPLATES = {
    "civic": [
        "{P} asked whether {T} could be reviewed before the next session.",
        "Members noted that {T} had been discussed with residents at some length.",
        "{P} reported that officers were still gathering views on {T}.",
        "The clerk confirmed that papers on {T} had been circulated in advance.",
        "{P} thanked the volunteers who had helped with {T} over the winter.",
        "It was agreed that {T} would come back with a fuller officer report.",
        "{P} raised a concern that {T} had not reached every ward equally.",
        "The chair reminded members that {T} was for noting only.",
        "{P} suggested that {T} be shared with the neighbouring parishes.",
        "Officers explained that {T} depended on the outcome of a consultation.",
        "{P} welcomed the progress on {T} and asked for regular updates.",
        "There was a brief discussion of how {T} would be explained to the public.",
        "{P} said that local businesses had mixed feelings about {T}.",
        "The committee heard that {T} was running broadly to plan.",
    ],
    "office": [
        "{P} walked the group through {T} and took questions afterwards.",
        "We have been refining {T} with feedback from several teams.",
        "{P} pointed out that {T} still needs a clear owner.",
        "Our people care about {T} because it shapes how we work together.",
        "{P} mentioned that {T} came up again in the last retrospective.",
        "There was general agreement that {T} could be simpler.",
        "{P} shared a draft of {T} and asked for comments by the end of the week.",
        "Nobody objected to the direction of {T}, though details remain open.",
        "{P} joked that {T} had outlived several reorganisations.",
        "We try to keep {T} short, readable and honest.",
        "{P} wondered aloud whether {T} was still the right priority.",
        "Several people said {T} had made their week easier.",
    ],
    "diary": [
        "In the morning I walked down past {T} and the air smelled of salt.",
        "{P} called round after lunch and we talked about {T} for an hour.",
        "I spent the afternoon fussing over {T} while the kettle sang.",
        "The wind came up from the west and rattled {T} all evening.",
        "I wrote a long letter to {P} and mentioned {T} at the end.",
        "It rained without stopping, so I sat by {T} and mended socks.",
        "{P} brought news from the village and a jar of plum jam.",
        "I found myself thinking about {T} and how little it has changed.",
        "The light was soft and grey, the kind that makes {T} look older.",
        "Before supper I swept the step and looked out at {T}.",
        "{P} says the gulls have been bolder this season, and I believe it.",
        "I slept badly and listened to {T} creaking in the dark.",
        "We had soup and bread and talked about nothing in particular.",
        "The robin was back on the fence post, watching me work.",
        "I reread an old book and fell asleep with it open on my knee.",
        "My knees complained on the hill, but the view was worth it.",
    ],
    "report": [
        "The review examined {T} against the expectations set by the board.",
        "Staff interviewed for this report described {T} in broadly positive terms.",
        "{P}, who leads the operations function, provided background on {T}.",
        "The panel found that {T} was documented but not always followed.",
        "Several respondents said that {T} had improved since the last review.",
        "The review team did not test {T} in detail and makes no finding on it.",
        "Further work on {T} is recommended as part of the next planning cycle.",
        "{P} noted that {T} relies on informal knowledge held by a few people.",
        "The panel saw evidence that {T} is discussed at management meetings.",
        "Comments on {T} were gathered through workshops and written submissions.",
    ],
}


class Babble:
    def __init__(self, seed, domain, forbid=()):
        self.rng = random.Random(seed)
        self.domain = domain
        self.forbid = [f.lower() for f in forbid]
        # Drop any template or topic that would put a forbidden term in the text.
        self.templates = [t for t in TEMPLATES[domain] if self._ok(t)]
        self.topics = [t for t in TOPICS[domain].split("|") if self._ok(t)]
        if len(self.templates) < 6 or len(self.topics) < 6:
            raise SystemExit(f"too little filler left for {seed}")

    def _ok(self, text):
        low = text.lower()
        return not any(re.search(r"\b" + re.escape(f) + r"\b", low)
                       for f in self.forbid)

    def person(self):
        return f"{self.rng.choice(FIRST)} {self.rng.choice(LAST)}"

    def sentence(self):
        t = self.rng.choice(self.templates)
        s = t.format(P=self.person(), T=self.rng.choice(self.topics))
        return s[0].upper() + s[1:]

    def paragraph(self, n=None):
        n = n or self.rng.randint(3, 6)
        return " ".join(self.sentence() for _ in range(n))

    def text(self, chars, para=True):
        """Paragraphs until at least `chars` characters."""
        out, size = [], 0
        while size < chars:
            p = self.paragraph() if para else self.sentence()
            out.append(p)
            size += len(p) + 2
        text = ("\n\n" if para else " ").join(out)
        check_clean(text, self.forbid)
        return text


_DIGIT = re.compile(r"\d")


def check_clean(text, forbid=()):
    if _DIGIT.search(text):
        raise SystemExit("filler contains a digit")
    words = set(re.findall(r"[a-z]+", text.lower()))
    bad = words & set(NUMBER_WORDS)
    if bad:
        raise SystemExit(f"filler contains number words {sorted(bad)}")
    low = text.lower()
    for f in forbid:
        if re.search(r"\b" + re.escape(f) + r"\b", low):
            raise SystemExit(f"filler contains forbidden term {f!r}")
