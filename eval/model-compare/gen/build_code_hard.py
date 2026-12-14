#!/usr/bin/env python3
"""Build prompts-code-hard.json: "what does this Python 3 program print?"

Each program is 15 to 40 lines and needs real tracing (closures, generators,
aliasing, recursion, __eq__/__hash__, dict order, int/float edges, finally,
string formatting). The expected answer is never written by hand: each
program is run under Python 3.12 with `python3 -I` from an empty scratch
directory, three times (so a hash-seed or other run-to-run dependence shows up
as a mismatch), and its stdout must be one short line with nothing on stderr.

    python3 gen/build_code_hard.py          # write ../prompts-code-hard.json
    python3 gen/build_code_hard.py --check  # rebuild in memory, compare bytes

Needs Python 3.12 (the version the answers were generated with).
"""
import subprocess
import sys
import tempfile
import textwrap
import os

import setfile

FILENAME = "prompts-code-hard.json"
RUNS = 3
MIN_LINES, MAX_LINES = 15, 40
MAX_OUTPUT = 72

PROMPT = (
    "What does this Python 3 program print? Reply with only the exact output, "
    "on one line, with no explanation and no code fence.\n\n"
)

DESCRIPTION = (
    "Code-reading tier, hard: {n} Python 3 programs of 15 to 40 lines whose one-line "
    "output the model must state exactly (mode verbatim: case, punctuation and "
    "signs count; only outer whitespace, a wrapping code fence and runs of spaces "
    "are normalized). Written 2026-12-14 to separate two strong models with "
    "thinking on. Every expected answer is the program's real stdout under "
    "Python 3.12 (python3 -I, scratch directory, three identical runs), generated "
    "by gen/build_code_hard.py; never hand-written. items sha256 {{items_sha256}} "
    "(sha256 of the items array as canonical JSON: sort_keys, no spaces, ASCII). "
    "Suggested budget with thinking on: --max-tokens 16384."
)

PERF_PROMPT = (
    "Write a Python generator that yields the prime numbers below n using a "
    "sieve, then explain its time complexity in three sentences."
)

# (slug, source). Sources are dedented; keep each to one printed line.
PROGRAMS = [
    (
        "closure-account",
        r"""
        def account(balance):
            log = []

            def deposit(x):
                nonlocal balance
                balance += x
                log.append(balance)
                return deposit

            def withdraw(x):
                nonlocal balance
                if x > balance:
                    log.append(-1)
                else:
                    balance -= x
                    log.append(balance)
                return withdraw

            return deposit, withdraw, log


        dep, wd, log = account(10)
        dep(5)(7)
        wd(30)(12)
        dep2, wd2, log2 = account(1)
        dep2(log[-1])
        wd(log2[0])
        print(log, log2)
        """,
    ),
    (
        "late-binding-mix",
        r"""
        funcs = []
        for i in range(4):
            def f(x, i=i):
                return x * i + j
            j = i * 10
            funcs.append(f)

        j = 100
        g = [lambda x: x + k for k in range(3)]
        h = [(lambda k: lambda x: x * k)(k) for k in range(1, 4)]

        r1 = [f(2) for f in funcs]
        r2 = [fn(1) for fn in g]
        r3 = [fn(5) for fn in h]
        j = -1
        r4 = funcs[3](1)
        print(sum(r1), r2, r3, r4)
        """,
    ),
    (
        "gen-send-finally",
        r"""
        log = []

        def worker():
            total = 0
            try:
                while True:
                    x = yield total
                    if x is None:
                        continue
                    if x < 0:
                        raise ValueError(x)
                    total += x
            except ValueError as e:
                log.append(f"bad{e.args[0]}")
                yield -total
            finally:
                log.append("fin")

        g = worker()
        next(g)
        a = g.send(4)
        b = g.send(None)
        c = g.send(6)
        d = g.send(-2)
        g.close()
        print(a, b, c, d, log)
        """,
    ),
    (
        "gen-list-mutation",
        r"""
        def evens(seq):
            for x in seq:
                if x % 2 == 0:
                    yield x

        data = [1, 2, 3, 4]
        gen = evens(data)
        data.append(6)
        first = next(gen)
        data.insert(0, 8)
        second = next(gen)
        data.extend([10, 11])
        rest = list(gen)
        again = list(gen)

        squares = (n * n for n in data if n > 5)
        data.clear()
        print(first, second, rest, again, list(squares))
        """,
    ),
    (
        "alias-grid",
        r"""
        row = [0] * 3
        grid = [row] * 2 + [row[:]]
        grid[0][0] = 1
        grid[2][1] = 2

        view = [r for r in grid]
        view[1] = [7, 7, 7]
        view[0][2] = 3

        deep = [r[:] for r in grid]
        deep[0][1] = 9

        grid[1] += [4]
        pair = (grid[0], 5)
        pair[0].append(6)

        print(grid, len(row), view[1] is grid[1], sum(deep[0]))
        """,
    ),
    (
        "partitions-rec",
        r"""
        def partitions(n, max_part=None):
            if max_part is None:
                max_part = n
            if n == 0:
                return [[]]
            out = []
            for p in range(min(n, max_part), 0, -1):
                for rest in partitions(n - p, p):
                    out.append([p] + rest)
            return out


        ps = partitions(8)
        distinct = [p for p in ps if len(set(p)) == len(p)]
        two_parts = [p for p in ps if len(p) == 2]
        print(len(ps), len(distinct), len(two_parts), ps[5], ps[-2])
        """,
    ),
    (
        "memo-default-calls",
        r"""
        calls = 0

        def ways(n, memo={}):
            global calls
            calls += 1
            if n < 0:
                return 0
            if n == 0:
                return 1
            if n in memo:
                return memo[n]
            memo[n] = ways(n - 1) + ways(n - 3) + ways(n - 4)
            return memo[n]

        a = ways(6)
        first = calls
        b = ways(8)
        second = calls - first
        ways.__defaults__[0].clear()
        calls = 0
        c = ways(3)
        print(a, b, first, second, c, calls)
        """,
    ),
    (
        "eq-hash-dict",
        r"""
        class P:
            def __init__(self, x, y):
                self.x, self.y = x, y

            def __eq__(self, other):
                return isinstance(other, P) and self.x == other.x

            def __hash__(self):
                return hash(self.x % 3)

            def __repr__(self):
                return f"P{self.x}{self.y}"


        pts = [P(1, 2), P(4, 2), P(1, 9), P(7, 0), P(4, 4)]
        d = {}
        for p in pts:
            d[p] = d.get(p, 0) + p.y
        s = set(reversed(pts))
        print(list(d), list(d.values()), len(s), P(7, 5) in s)
        """,
    ),
    (
        "eq-without-hash",
        r"""
        class Tag:
            def __init__(self, name):
                self.name = name

            def __eq__(self, other):
                return self.name.lower() == other.name.lower()


        class HTag(Tag):
            def __hash__(self):
                return hash(self.name.lower())


        results = []
        for cls in (Tag, HTag):
            try:
                s = {cls("A"), cls("a"), cls("B"), cls("b"), cls("c")}
                results.append(str(len(s)))
            except TypeError as e:
                results.append(type(e).__name__)
        tags = [Tag("x"), Tag("Y"), Tag("X")]
        print(tags.count(Tag("X")), tags.index(Tag("y")), "/".join(results))
        """,
    ),
    (
        "dict-order-ops",
        r"""
        d = dict.fromkeys("banana", 0)
        for i, ch in enumerate("banana"):
            d[ch] += i

        d.pop("b")
        d["b"] = d.setdefault("n", 99) + 1
        d |= {"a": -1, "z": 5}
        d.setdefault("a", 50)

        e = {k: v for k, v in sorted(d.items(), key=lambda kv: kv[1])}
        first_key = next(iter(e))
        merged = {**e, "n": 0, **{"q": 1}}
        del merged["z"]
        merged["z"] = 2
        print(list(d.items())[:3], first_key, "".join(merged))
        """,
    ),
    (
        "rounding-edges",
        r"""
        def describe(x):
            parts = [
                str(int(x)),
                str(round(x)),
                str(x // 1),
                f"{x:.0f}",
            ]
            return "/".join(parts)


        nums = [2.5, -2.5, 3.5, -0.5]
        out = [describe(n) for n in nums]

        big = 2 ** 53
        checks = [
            float(big + 1) == float(big),
            (big + 1) == float(big + 1),
            0.1 + 0.2 > 0.3,
        ]
        print(" ".join(out), *checks)
        """,
    ),
    (
        "finally-overrides",
        r"""
        trace = []

        def f(x):
            try:
                trace.append("t")
                if x == 0:
                    raise ZeroDivisionError
                return 10 // x
            except ZeroDivisionError:
                trace.append("e")
                return -1
            finally:
                trace.append("f")
                if x == 3:
                    return 99

        def g():
            for i in range(3):
                try:
                    if i == 1:
                        continue
                    if i == 2:
                        break
                finally:
                    trace.append(str(i))
            return len(trace)

        print(f(5), f(0), f(3), g(), "".join(trace))
        """,
    ),
    (
        "exception-chain",
        r"""
        class AppError(Exception):
            pass

        class NotFound(AppError, KeyError):
            pass

        def lookup(d, k):
            try:
                return d[k]
            except KeyError as e:
                raise NotFound(k) from e

        results = []
        for key in ("a", "b", "c"):
            try:
                v = lookup({"a": 1, "c": 3}, key)
                if v > 2:
                    raise ValueError(v)
                results.append(v)
            except AppError as e:
                results.append(type(e.__cause__).__name__)
            except (ValueError, KeyError) as e:
                results.append(e.args[0] * 2)
            else:
                results.append("ok")
            finally:
                results.append(key.upper())
        print(results)
        """,
    ),
    (
        "format-specs",
        r"""
        rows = [("apple", 3, 1.5), ("kiwi", 12, 0.25), ("fig", 7, 2.0)]
        cells = []
        for name, qty, price in rows:
            total = qty * price
            cell = f"{name[:3]:_>4}{qty:03d}{total:_>5.1f}"
            cells.append(cell)

        widest = max(cells, key=lambda c: c.count("_"))
        joined = "|".join(cells)

        hexoct = "{0:x}{0:o}{1:+d}".format(255, 7)
        centered = "{:*^7}".format("ab")
        pct = f"{0.125:.1%}"

        print(joined, widest[:2], hexoct, centered, pct)
        """,
    ),
    (
        "format-mix",
        r"""
        n = 1234567.891
        a = f"{n:,.2f}"
        b = f"{n:_.0f}"
        c = "{:.>8.3s}|".format("python")
        d = "%05.1f|%03x|%+d" % (3.14159, 255, 42)
        e = f"{-0.0:+.1f}"
        f = f"{0.5:.0f}{1.5:.0f}{2.5:.0f}"
        g = format(255, "#010b")
        h = f"{'x'!r:>5}"
        i = f"{1234:>+08}"
        j = f"{-42:=+7}"

        pieces = [a, b, c, d, e, f, g, h, i, j]
        lengths = [len(p) for p in pieces]
        print(b, c, d, e, f, g, i, sum(lengths))
        """,
    ),
    (
        "class-attr-shadow",
        r"""
        class Bag:
            items = []
            count = 0

            def add(self, x):
                self.items.append(x)
                self.count += 1
                return self


        class Box(Bag):
            def add(self, x):
                self.items = self.items + [x]
                return super().add(x * 10)


        a, b = Bag(), Bag()
        a.add(1).add(2)
        b.add(3)
        c = Box()
        c.add(4).add(5)
        Bag.count = 7
        print(len(Bag.items), a.count, b.count, Bag().count, c.items, c.count)
        """,
    ),
    (
        "zip-iter-consume",
        r"""
        it = iter(range(10))
        pairs = list(zip(it, it))[:2]
        leftover = list(it)

        a = iter([1, 2, 3, 4, 5])
        zipped = list(zip(a, [10, 20]))
        rest = list(a)

        b = iter("abcdef")
        firsts = [next(b) for _ in range(2)]
        mapped = list(map(lambda x, y: x + y, b, "XYZ"))
        tail = "".join(b)

        c = iter(range(5))
        evens = [x for x in c if x % 2 == 0 and next(c, None) is not None]
        print(pairs[1], len(leftover), zipped, rest, mapped, repr(tail), evens)
        """,
    ),
    (
        "groupby-accumulate",
        r"""
        from itertools import accumulate, groupby, islice, count

        s = "aaabccddda"
        runs = [(k, len(list(g))) for k, g in groupby(s)]
        encoded = "".join(f"{n}{k}" for k, n in runs)
        longest = max(runs, key=lambda kv: kv[1])[0]

        nums = [3, 1, 4, 1, 5, 9, 2, 6]
        peaks = list(accumulate(nums, max))
        prods = list(accumulate(nums[:5], lambda x, y: x * y - 1))

        evens = islice((n for n in count(7, 3) if n % 2 == 0), 2, 5)
        keyed = groupby(sorted(nums), key=lambda x: x // 3)
        groups = [len(list(g)) for _, g in keyed]

        print(encoded, longest, peaks[-3:], prods, list(evens), groups)
        """,
    ),
    (
        "backtrack-shared-list",
        r"""
        found = []
        path = []

        def search(nums, target, start=0):
            if target == 0:
                found.append(path)
                return 1
            total = 0
            for i in range(start, len(nums)):
                if nums[i] > target:
                    break
                path.append(nums[i])
                total += search(nums, target - nums[i], i + 1)
                path.pop()
            return total

        n = search([2, 3, 5, 6, 7, 8], 13)
        print(n, len(found), found[0], found[0] is found[-1])
        """,
    ),
    (
        "yield-from-tree",
        r"""
        def flatten(x, depth=0):
            if isinstance(x, list):
                total = 0
                for y in x:
                    total += yield from flatten(y, depth + 1)
                return total + 1
            yield x * depth
            return 0


        data = [1, [2, [3, [4]], 5], [[6]]]
        values = []
        gen = flatten(data)
        while True:
            try:
                values.append(next(gen))
            except StopIteration as stop:
                lists = stop.value
                break
        print(values, lists, sum(flatten(data[1:])))
        """,
    ),
    (
        "nan-inf-compare",
        r"""
        nan = float("nan")
        inf = float("inf")

        vals = [3, nan, 1, 2]
        a = max(nan, 1)
        b = max(1, nan)
        c = sorted([3, 1, 2]) == sorted([3, 1, 2])
        d = nan in [nan]
        e = nan == nan
        f = inf - inf == inf - inf
        g = int(1e20) == 10 ** 20
        h = 1e16 + 1 == 1e16
        i = round(0.5) + round(1.5) + round(2.5)
        j = (-7) // 2 + (-7) % 2 + 7 // -2

        print(a, b, c, d, e, f, g, h, i, j)
        """,
    ),
    (
        "mod-eq-list-ops",
        r"""
        class Mod:
            def __init__(self, v, m=5):
                self.v, self.m = v, m

            def __eq__(self, o):
                if not isinstance(o, Mod):
                    return NotImplemented
                return (self.v - o.v) % self.m == 0

            def __repr__(self):
                return f"M{self.v}"


        xs = [Mod(1), Mod(7), Mod(6), Mod(12), Mod(3)]
        xs.remove(Mod(11))
        idx = xs.index(Mod(2))
        cnt = xs.count(Mod(-3))
        xs[idx:idx + 1] = [Mod(0), Mod(10)]
        same = Mod(4) == 4, 4 == Mod(4), Mod(4) != Mod(9)
        print(xs, idx, cnt, same)
        """,
    ),
    (
        "mutated-key",
        r"""
        class K:
            def __init__(self, v):
                self.v = v

            def __hash__(self):
                return self.v

            def __eq__(self, o):
                return isinstance(o, K) and self.v == o.v


        k = K(1)
        d = {k: "a", K(5): "b"}
        k.v = 2
        found = [k in d, K(1) in d, K(2) in d, K(5) in d]
        keys = [x.v for x in d]
        d[K(2)] = "c"
        print(found, keys, len(d), sorted(x.v for x in d))
        """,
    ),
    (
        "scope-traps",
        r"""
        y = 100
        x = 10

        class C:
            y = 3
            vals = [y * i for i in range(3)]
            z = y + 1

        def f():
            try:
                seen = x
            except UnboundLocalError:
                seen = "unbound"
            x = 5
            return seen, x

        def g():
            total = 0
            def inner(n):
                return total + n
            total = 7
            return inner(1)

        print(C.vals, C.z, f(), g())
        """,
    ),
    (
        "sort-stability",
        r"""
        from functools import cmp_to_key

        records = [("b", 3), ("a", 3), ("c", 1), ("a", 1), ("b", 2), ("c", 3)]

        def cmp(x, y):
            return y[1] - x[1]

        by_num = sorted(records, key=cmp_to_key(cmp))
        two_pass = sorted(sorted(records, key=lambda r: r[0]), key=lambda r: -r[1])
        rev = sorted(records, key=lambda r: r[1], reverse=True)

        def tag(rs):
            return "".join(f"{n}{c}" for n, c in rs)

        print(tag(by_num), tag(two_pass), tag(rev) == tag(by_num))
        """,
    ),
    (
        "bit-ops-negative",
        r"""
        def popcount(n):
            c = 0
            while n:
                n &= n - 1
                c += 1
            return c

        def lowbit(n):
            return n & -n

        counts = [popcount(v) for v in (0b101101, 255, 1024, 7 ^ 12)]
        lows = [lowbit(v) for v in (12, 40, 7, 96)]

        x = -6
        shifts = (x >> 1, x << 2, x & 0xF, ~x, x ^ -1, -x >> 1)
        mask = (1 << 5) - 1
        wrapped = (x & mask, (x + 64) % 32)
        print(counts, lows, shifts, wrapped)
        """,
    ),
    (
        "walrus-comprehension",
        r"""
        total = 0
        flat = [y for x in [[1, 2], [3], []] for y in x * 2]
        running = [total := total + v for v in flat]

        pairs = [(i, j) for i in range(5) for j in range(i) if (i + j) % 3 == 1]

        data = [5, 0, 3, 8, 0, 2]
        chunks = []
        buf = []
        for v in data:
            if (n := len(buf)) >= 2 or v == 0:
                chunks.append(sum(buf) * (n or 1))
                buf = []
            buf.append(v)
        chunks.append(sum(buf))
        print(running[-1], total, len(pairs), pairs[-1], chunks)
        """,
    ),
    (
        "property-setter",
        r"""
        class Temp:
            readings = 0

            def __init__(self, c):
                self.c = c

            @property
            def c(self):
                Temp.readings += 1
                return self._c

            @c.setter
            def c(self, value):
                self._c = max(-273, round(value, 1))

            @property
            def f(self):
                return self.c * 9 / 5 + 32


        t = Temp(21.25)
        u = Temp(-300)
        t.c += 1
        temps = [t.f, u.f]
        print(t.c, u.c, temps, Temp.readings)
        """,
    ),
    (
        "string-methods",
        r"""
        s = "  Hello, World! Hello?  "
        results = []
        for op in ("split", "strip", "count", "title", "pad"):
            if op == "split":
                results.append(len(s.strip().split("Hello")))
            elif op == "strip":
                results.append(s.strip(" H?"))
            elif op == "count":
                results.append(s.count("l") - s.find("o"))
            elif op == "title":
                results.append(s.title().swapcase()[2:9].strip())
            else:
                results.append("{:*<7}".format(s.split()[1][:4]))
        tail = s.replace("l", "L", 3).rfind("l")
        mirror = "".join(reversed(s.strip()))[::3]
        mid = s.partition(",")[2].rpartition("!")[0]
        print(*results, tail, mirror, mid.strip(), sep="|")
        """,
    ),
    (
        "recursive-str-build",
        r"""
        def encode(n):
            if n == 0:
                return ""
            q, r = divmod(n, 3)
            if r == 2:
                return encode(q + 1) + "-"
            return encode(q) + "0+"[r]

        def decode(s):
            v = 0
            for ch in s:
                v = 3 * v + {"-": -1, "0": 0, "+": 1}[ch]
            return v

        words = [encode(n) for n in (5, 8, 13, 40)]
        back = [decode(w) for w in words]
        neg = decode("-0+")
        print(" ".join(words), back, neg)
        """,
    ),
    (
        "generator-pipeline-state",
        r"""
        def numbers():
            n = 0
            while True:
                n += 1
                cmd = yield n
                if cmd == "skip":
                    n += 10
                elif cmd == "reset":
                    n = n // 3

        def take_until(gen, limit):
            out = [next(gen)]
            while out[-1] < limit:
                v = out[-1]
                cmd = "skip" if v % 4 == 0 else ("reset" if v == 15 else None)
                out.append(gen.send(cmd))
            return out

        g = numbers()
        seq = take_until(g, 30)
        print(len(seq), seq[:8], seq[-1])
        """,
    ),
]


def run_program(source, workdir):
    path = os.path.join(workdir, "prog.py")
    with open(path, "w") as f:
        f.write(source)
    outs = set()
    for _ in range(RUNS):
        p = subprocess.run(
            [sys.executable, "-I", path],
            cwd=workdir,
            capture_output=True,
            text=True,
            timeout=30,
            env={"PATH": os.environ.get("PATH", "/usr/bin:/bin")},
        )
        if p.returncode != 0 or p.stderr:
            raise SystemExit(
                f"program failed (rc {p.returncode}):\n{source}\n{p.stderr}"
            )
        outs.add(p.stdout)
    if len(outs) != 1:
        raise SystemExit(f"output differs between runs:\n{source}\n{outs}")
    out = outs.pop()
    if not out.endswith("\n") or out.count("\n") != 1:
        raise SystemExit(f"program must print exactly one line:\n{source}\n{out!r}")
    line = out[:-1]
    if not line.strip() or len(line) > MAX_OUTPUT or line != line.strip():
        raise SystemExit(f"output must be 1..{MAX_OUTPUT} chars, unpadded: {line!r}")
    return line


def build():
    if sys.version_info[:2] != (3, 12):
        raise SystemExit(
            f"needs Python 3.12 (answers were generated with it), got {sys.version.split()[0]}"
        )
    slugs = [s for s, _ in PROGRAMS]
    if len(slugs) != len(set(slugs)):
        raise SystemExit("duplicate slug")
    items = []
    with tempfile.TemporaryDirectory(prefix="code-hard-") as workdir:
        for i, (slug, raw) in enumerate(PROGRAMS, 1):
            source = textwrap.dedent(raw).strip("\n") + "\n"
            nlines = source.count("\n")
            if not MIN_LINES <= nlines <= MAX_LINES:
                raise SystemExit(
                    f"{slug}: {nlines} lines, want {MIN_LINES}..{MAX_LINES}"
                )
            answer = run_program(source, workdir)
            items.append(
                {
                    "id": f"codeh-{i:02d}",
                    "slug": slug,
                    "category": "code-reading-hard",
                    "prompt": PROMPT + source.rstrip("\n"),
                    "mode": "verbatim",
                    "expect": [answer],
                }
            )
    return setfile.render(DESCRIPTION.format(n=len(items)), PERF_PROMPT, items)


if __name__ == "__main__":
    sys.exit(setfile.main(FILENAME, build))
