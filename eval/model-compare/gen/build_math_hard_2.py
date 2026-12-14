#!/usr/bin/env python3
"""Build prompts-math-hard-2.json: a held-out second math and logic set.

Same rules as gen/build_math_hard.py: every answer is computed here by brute
force, exhaustive search or exact rational arithmetic, never written by hand;
puzzles that need a unique solution assert it; answers are integers of at
least 3. The problems are new and lean harder and more multi-step than the
first set, and none is a rewording or variant of an item in
prompts-math-hard.json. The set was written for a pre-registered gate, so no
model had seen it when it was frozen.

    python3 gen/build_math_hard_2.py          # write ../prompts-math-hard-2.json
    python3 gen/build_math_hard_2.py --check  # rebuild in memory, compare bytes
"""
import itertools
import math
import sys
from collections import deque
from fractions import Fraction

import build_math_hard as base
import setfile

FILENAME = "prompts-math-hard-2.json"
SUFFIX = base.SUFFIX
unique = base.unique

DESCRIPTION = (
    "Math and logic tier, hard, held-out set 2: {n} new multi-step problems with "
    "one integer answer each (mode exact), none of them 0, 1 or 2. Written "
    "2026-12-14 for a pre-registered gate; harder and more multi-step than "
    "prompts-math-hard.json, and no problem is a variant of it. Every answer is "
    "computed by brute force, exhaustive search or exact rational arithmetic in "
    "gen/build_math_hard_2.py, which also asserts that each puzzle has exactly "
    "one solution; none is hand-written. items sha256 {{items_sha256}} (sha256 of "
    "the items array as canonical JSON: sort_keys, no spaces, ASCII). Suggested "
    "budget with thinking on: --max-tokens 16384."
)

PERF_PROMPT = (
    "Explain step by step how to count the necklaces of 6 beads in 2 colours "
    "when rotations count as the same necklace, then give the count."
)


# --- solvers -----------------------------------------------------------------


def totient_sum():
    return sum(
        sum(1 for k in range(1, n + 1) if math.gcd(k, n) == 1) for n in range(1, 61)
    )


def necklaces():
    seen = set()
    for beads in itertools.product(range(3), repeat=8):
        seen.add(min(beads[i:] + beads[:i] for i in range(8)))
    return len(seen)


def coupon_die():
    # Exact expected number of rolls to see all six faces, by first-step
    # analysis on the number of faces still unseen.
    e = {0: Fraction(0)}
    for k in range(1, 7):
        p = Fraction(k, 6)
        e[k] = (1 + p * e[k - 1]) / p
    v = e[6]
    return v.numerator + v.denominator


def two_pair_small_deck():
    deck = [(r, s) for r in range(8) for s in range(4)]
    n = 0
    for hand in itertools.combinations(deck, 5):
        counts = sorted(
            (sum(1 for c in hand if c[0] == r) for r in {c[0] for c in hand}),
            reverse=True,
        )
        if counts == [2, 2, 1]:
            n += 1
    return n


def knight_exactly_three():
    start = (0, 0)
    dist = {start: 0}
    q = deque([start])
    moves = [(1, 2), (2, 1), (-1, 2), (-2, 1), (1, -2), (2, -1), (-1, -2), (-2, -1)]
    while q:
        x, y = q.popleft()
        for dx, dy in moves:
            nx, ny = x + dx, y + dy
            if 0 <= nx < 8 and 0 <= ny < 8 and (nx, ny) not in dist:
                dist[(nx, ny)] = dist[(x, y)] + 1
                q.append((nx, ny))
    return sum(1 for d in dist.values() if d == 3)


def distinct_parts_product():
    best = 0

    def rec(remaining, smallest, prod):
        nonlocal best
        if remaining == 0:
            best = max(best, prod)
            return
        for part in range(smallest, remaining + 1):
            rec(remaining - part, part + 1, prod * part)

    rec(30, 1, 1)
    return best


def repetend_length():
    # Length of the repeating block of 1/119: smallest k with 10^k = 1 mod 119.
    r, k = 10 % 119, 1
    while r != 1:
        r, k = r * 10 % 119, k + 1
    # Cross-check by long division: the remainder sequence of 1/119 repeats
    # with the same period.
    seen, rem, pos = {}, 1, 0
    while rem not in seen:
        seen[rem] = pos
        rem, pos = rem * 10 % 119, pos + 1
    assert pos - seen[rem] == k
    return k


def digits_of_power():
    return len(str(3**200))


def diagonal_latin():
    rows = list(itertools.permutations(range(4)))
    n = 0
    for grid in itertools.product(rows, repeat=4):
        if all(len({grid[r][c] for r in range(4)}) == 4 for c in range(4)):
            if (
                len({grid[i][i] for i in range(4)}) == 4
                and len({grid[i][3 - i] for i in range(4)}) == 4
            ):
                n += 1
    return n


def cube_colorings():
    verts = list(range(8))
    edges = [
        (a, b) for a in verts for b in verts if a < b and bin(a ^ b).count("1") == 1
    ]
    return sum(
        1
        for col in itertools.product(range(3), repeat=8)
        if all(col[a] != col[b] for a, b in edges)
    )


def grid_spanning_trees():
    nodes = [(r, c) for r in range(3) for c in range(3)]
    idx = {v: i for i, v in enumerate(nodes)}
    edges = []
    for r, c in nodes:
        if r + 1 < 3:
            edges.append((idx[(r, c)], idx[(r + 1, c)]))
        if c + 1 < 3:
            edges.append((idx[(r, c)], idx[(r, c + 1)]))
    n = 0
    for subset in itertools.combinations(edges, 8):
        parent = list(range(9))

        def find(x):
            while parent[x] != x:
                x = parent[x]
            return x

        ok = True
        for a, b in subset:
            ra, rb = find(a), find(b)
            if ra == rb:
                ok = False
                break
            parent[ra] = rb
        n += ok
    return n


MIN_PATH_GRID = [
    [3, 9, 2, 1, 1],
    [1, 9, 1, 8, 2],
    [1, 3, 2, 9, 2],
    [7, 9, 8, 9, 1],
    [8, 7, 9, 8, 2],
]


def min_path_four_ways():
    # Dijkstra over cells, moves up/down/left/right; cost = sum of entered
    # cells including the start.
    import heapq

    g = MIN_PATH_GRID
    n = len(g)
    best = {(0, 0): g[0][0]}
    h = [(g[0][0], 0, 0)]
    while h:
        d, r, c = heapq.heappop(h)
        if d > best[(r, c)]:
            continue
        for dr, dc in ((1, 0), (-1, 0), (0, 1), (0, -1)):
            nr, nc = r + dr, c + dc
            if 0 <= nr < n and 0 <= nc < n:
                nd = d + g[nr][nc]
                if nd < best.get((nr, nc), 10**9):
                    best[(nr, nc)] = nd
                    heapq.heappush(h, (nd, nr, nc))
    # Brute force over simple paths confirms the shortest-path value.
    target = (n - 1, n - 1)
    brute = 10**9

    def dfs(cell, seen, cost):
        nonlocal brute
        if cost >= brute:
            return
        if cell == target:
            brute = cost
            return
        r, c = cell
        for dr, dc in ((1, 0), (0, 1), (-1, 0), (0, -1)):
            nr, nc = r + dr, c + dc
            if 0 <= nr < n and 0 <= nc < n and (nr, nc) not in seen:
                seen.add((nr, nc))
                dfs((nr, nc), seen, cost + g[nr][nc])
                seen.discard((nr, nc))

    dfs((0, 0), {(0, 0)}, g[0][0])
    assert brute == best[target]
    return brute


def hanoi_four_pegs():
    disks = 8
    start = (0,) * disks
    goal = (3,) * disks
    dist = {start: 0}
    q = deque([start])
    while q:
        s = q.popleft()
        if s == goal:
            return dist[s]
        tops = {}
        for d in range(disks):  # disk 0 is the smallest
            tops.setdefault(s[d], d)
        for src, d in tops.items():
            for dst in range(4):
                if dst != src and (dst not in tops or tops[dst] > d):
                    t = s[:d] + (dst,) + s[d + 1 :]
                    if t not in dist:
                        dist[t] = dist[s] + 1
                        q.append(t)
    raise SystemExit("hanoi: goal unreachable")


def sliding_2x3():
    start = (3, 1, 0, 5, 2, 4)  # 0 is the gap; read row by row
    goal = (1, 2, 3, 4, 5, 0)
    dist = {start: 0}
    q = deque([start])
    while q:
        s = q.popleft()
        if s == goal:
            return dist[s]
        z = s.index(0)
        r, c = divmod(z, 3)
        for dr, dc in ((1, 0), (-1, 0), (0, 1), (0, -1)):
            nr, nc = r + dr, c + dc
            if 0 <= nr < 2 and 0 <= nc < 3:
                j = nr * 3 + nc
                t = list(s)
                t[z], t[j] = t[j], t[z]
                t = tuple(t)
                if t not in dist:
                    dist[t] = dist[s] + 1
                    q.append(t)
    raise SystemExit("sliding: goal unreachable")


def subtraction_game():
    win = [False] * 101
    for n in range(1, 101):
        win[n] = any(n - m >= 0 and not win[n - m] for m in (1, 3, 4))
    return sum(1 for n in range(1, 101) if not win[n])


def urn_all_blue():
    total = Fraction(0)
    arrangements = list(itertools.combinations(range(8), 3))  # blue positions
    for blue in arrangements:
        total += max(blue) + 1
    e = total / len(arrangements)
    return e.numerator + e.denominator


def cryptarithm():
    letters = "BERUINS"
    sols = []
    for perm in itertools.permutations(range(10), len(letters)):
        m = dict(zip(letters, perm))
        if m["B"] == 0 or m["R"] == 0:
            continue

        def val(w):
            return int("".join(str(m[ch]) for ch in w))

        if 2 * val("BEER") == val("RUINS"):
            sols.append(val("RUINS"))
    return unique(sols)


def logic_grid():
    # People Fay, Gus, Hal, Ivy live on floors 1-4 (one each) and drink tea,
    # coffee, juice, milk (one each).
    people = ["Fay", "Gus", "Hal", "Ivy"]
    drinks = ["tea", "coffee", "juice", "milk"]
    sols = []
    for floors in itertools.permutations(range(1, 5)):
        fl = dict(zip(people, floors))
        for ds in itertools.permutations(drinks):
            dr = dict(zip(people, ds))
            on = {fl[p]: p for p in people}
            drink_floor = {dr[p]: fl[p] for p in people}
            clues = [
                fl["Fay"] > fl["Gus"],  # Fay lives above Gus.
                drink_floor["tea"] == drink_floor["milk"] + 1,  # tea right above milk
                dr["Hal"] != "coffee" and dr["Hal"] != "tea",
                abs(fl["Ivy"] - fl["Hal"]) == 2,
                drink_floor["juice"] != 4,
                dr[on[1]] != "milk",
                dr["Gus"] != "coffee",
                fl["Hal"] < fl["Ivy"],
                dr["Ivy"] != "juice",
                dr["Fay"] != "tea",
            ]
            if all(clues):
                sols.append(int("".join(str(fl[p]) for p in people)))
    return unique(sols)


def clock_opposite():
    # Minutes after 1:00 when the hands first point in opposite directions.
    # Hour hand: 30 + 0.5 t degrees; minute hand: 6 t degrees (t in minutes).
    for t2 in range(0, 60 * 11 * 2):  # search on a grid of 1/22 minute
        t = Fraction(t2, 22)
        diff = (6 * t - (30 + Fraction(1, 2) * t)) % 360
        if diff == 180:
            return t.numerator + t.denominator
    raise SystemExit("clock: no solution")


def square_ends_444():
    found = [n for n in range(1, 2000) if n * n % 1000 == 444]
    return found[1]


def abundant_count():
    def sigma_proper(n):
        return sum(d for d in range(1, n) if n % d == 0)

    return sum(1 for n in range(1, 301) if sigma_proper(n) > n)


def floor_sum():
    return sum(100 // k for k in range(1, 101))


def two_cycle_perms():
    def cycles(p):
        seen, c = set(), 0
        for i in range(len(p)):
            if i not in seen:
                c += 1
                j = i
                while j not in seen:
                    seen.add(j)
                    j = p[j]
        return c

    return sum(1 for p in itertools.permutations(range(7)) if cycles(p) == 2)


def max_perm_order():
    best = 0

    def rec(remaining, smallest, lcm):
        nonlocal best
        best = max(best, lcm)
        for part in range(smallest, remaining + 1):
            rec(remaining - part, part, lcm * part // math.gcd(lcm, part))

    rec(15, 2, 1)
    return best


def cube_walks():
    # Walks of length 7 along the edges of a cube between opposite corners.
    ways = [0] * 8
    ways[0] = 1
    for _ in range(7):
        nxt = [0] * 8
        for v in range(8):
            for b in range(3):
                nxt[v ^ (1 << b)] += ways[v]
        ways = nxt
    return ways[7]


def kings_4x4():
    cells = [(r, c) for r in range(4) for c in range(4)]
    n = 0
    for pick in itertools.combinations(cells, 4):
        if all(
            max(abs(a[0] - b[0]), abs(a[1] - b[1])) > 1
            for a, b in itertools.combinations(pick, 2)
        ):
            n += 1
    return n


def frobenius():
    payable = [False] * 500
    payable[0] = True
    for n in range(1, 500):
        payable[n] = any(n >= c and payable[n - c] for c in (7, 11, 15))
    assert all(payable[400:])
    return max(n for n in range(400) if not payable[n])


def fib_last_two():
    a, b = 1, 1  # F(1), F(2)
    for _ in range(3, 501):
        a, b = b, a + b
    return b % 100


def out_shuffles():
    deck = list(range(30))
    cur = deck[:]
    k = 0
    while True:
        top, bottom = cur[:15], cur[15:]
        cur = [card for pair in zip(top, bottom) for card in pair]
        k += 1
        if cur == deck:
            return k


def tournaments():
    teams = range(5)
    games = list(itertools.combinations(teams, 2))
    n = 0
    for result in itertools.product((0, 1), repeat=len(games)):
        wins = [0] * 5
        for (a, b), r in zip(games, result):
            wins[a if r == 0 else b] += 1
        if 4 not in wins and 0 not in wins:
            n += 1
    return n


def curve_points():
    p = 13
    return sum(
        1 for x in range(p) for y in range(p) if (y * y - (x**3 + 2 * x + 3)) % p == 0
    )


def greedy_fails():
    coins = (1, 7, 10)

    def greedy(n):
        k = 0
        for c in sorted(coins, reverse=True):
            k += n // c
            n %= c
        return k

    def optimal(n):
        best = [0] + [10**9] * n
        for v in range(1, n + 1):
            best[v] = min(best[v - c] + 1 for c in coins if c <= v)
        return best[n]

    return next(n for n in range(1, 200) if greedy(n) != optimal(n))


# --- items ---------------------------------------------------------------------

ITEMS = [
    (
        "totient-sum-60",
        "number-theory",
        "For each n from 1 to 60, count the integers k with 1 <= k <= n whose greatest "
        "common divisor with n is 1. What is the total of these 60 counts?",
        totient_sum,
    ),
    (
        "necklaces-8-3",
        "combinatorics",
        "A necklace has 8 beads equally spaced on a circle, and each bead is red, green or "
        "blue. Two necklaces count as the same if one can be rotated into the other "
        "(flipping over is not allowed). How many different necklaces are there?",
        necklaces,
    ),
    (
        "die-all-faces",
        "probability",
        "A fair six-sided die is rolled repeatedly until every one of the six faces has "
        "appeared at least once. The expected number of rolls is m/n in lowest terms. "
        "What is m + n?",
        coupon_die,
    ),
    (
        "two-pair-32-cards",
        "combinatorics",
        "A deck has 32 cards: 8 ranks with 4 suits each. How many 5-card hands (order does "
        "not matter) contain exactly two pairs, meaning two cards of one rank, two cards of "
        "a second rank, and a fifth card of a third rank?",
        two_pair_small_deck,
    ),
    (
        "knight-exactly-three",
        "search",
        "A knight starts in one corner of an 8 by 8 chessboard. For how many squares is the "
        "smallest number of knight moves needed to reach that square from the corner "
        "exactly 3?",
        knight_exactly_three,
    ),
    (
        "distinct-parts-product-30",
        "number-theory",
        "Write 30 as a sum of distinct positive integers. What is the largest possible "
        "product of those integers?",
        distinct_parts_product,
    ),
    (
        "repetend-119",
        "number-theory",
        "The decimal expansion of 1/119 is eventually periodic. How many digits long is "
        "its shortest repeating block?",
        repetend_length,
    ),
    (
        "digits-3-pow-200",
        "number-theory",
        "How many digits does 3^200 have when written in base 10?",
        digits_of_power,
    ),
    (
        "diagonal-latin-4",
        "combinatorics",
        "How many ways are there to fill a 4 by 4 grid with the numbers 1, 2, 3, 4 so that "
        "every row, every column and both main diagonals contain each of the four numbers "
        "exactly once?",
        diagonal_latin,
    ),
    (
        "cube-vertex-colorings",
        "combinatorics",
        "Each of the 8 corners of a cube is painted red, green or blue so that the two ends "
        "of every edge have different colours. The cube is fixed in place, so colourings "
        "that differ by a rotation count as different. How many colourings are there?",
        cube_colorings,
    ),
    (
        "grid-spanning-trees",
        "combinatorics",
        "Take the 9 points of a 3 by 3 square grid, with an edge between every two points "
        "that are horizontally or vertically adjacent (12 edges in all). How many ways are "
        "there to choose 8 of the edges so that every point is connected to every other "
        "point using only the chosen edges?",
        grid_spanning_trees,
    ),
    (
        "min-path-5x5",
        "search",
        "A 5 by 5 grid holds these numbers, row by row from the top: "
        + "; ".join(" ".join(map(str, row)) for row in MIN_PATH_GRID)
        + ". A path starts at the top-left cell and ends at the bottom-right cell, moving "
        "one cell up, down, left or right at each step. Its cost is the sum of the numbers "
        "in every cell it visits, including the first and last. What is the smallest "
        "possible cost?",
        min_path_four_ways,
    ),
    (
        "hanoi-four-pegs-8",
        "search",
        "A tower of 8 disks of different sizes sits on the first of four pegs, largest at "
        "the bottom. One move takes the top disk of any peg and puts it on another peg, "
        "never on a smaller disk. What is the smallest number of moves needed to move the "
        "whole tower to the fourth peg?",
        hanoi_four_pegs,
    ),
    (
        "sliding-2x3",
        "search",
        "A sliding puzzle has 2 rows and 3 columns, with tiles 1 to 5 and one empty cell. "
        "Reading row by row from the top left, it shows 3, 1, empty, then 5, 2, 4. A move "
        "slides a tile that is next to the empty cell (horizontally or vertically) into it. "
        "What is the smallest number of moves to reach 1, 2, 3, then 4, 5, empty?",
        sliding_2x3,
    ),
    (
        "subtraction-game-134",
        "game",
        "Two players take turns removing 1, 3 or 4 stones from a single pile; the player "
        "who takes the last stone wins. For how many starting pile sizes from 1 to 100 "
        "inclusive does the second player have a winning strategy?",
        subtraction_game,
    ),
    (
        "urn-all-blue",
        "probability",
        "An urn holds 5 red and 3 blue balls. Balls are drawn one at a time without "
        "replacement until all three blue balls have been drawn. The expected number of "
        "draws is m/n in lowest terms. What is m + n?",
        urn_all_blue,
    ),
    (
        "cryptarithm-beer",
        "logic",
        "In the sum BEER + BEER = RUINS, each letter stands for a different decimal digit, "
        "and no number starts with 0. What number does RUINS stand for?",
        cryptarithm,
    ),
    (
        "floors-and-drinks",
        "logic",
        "Fay, Gus, Hal and Ivy each live on a different floor of a four-floor building "
        "(floors 1 to 4, from the bottom), and each drinks a different one of tea, coffee, "
        "juice and milk. Fay lives above Gus. The tea drinker lives on the floor directly "
        "above the milk drinker. Hal drinks neither coffee nor tea. Ivy and Hal live exactly "
        "two floors apart. The juice drinker does not live on floor 4. The person on floor 1 "
        "does not drink milk. Gus does not drink coffee. Hal lives below Ivy. Ivy does not drink "
        "juice. Fay does not drink tea. Write the floor numbers of Fay, Gus, Hal and Ivy, in that order, as a "
        "four-digit number.",
        logic_grid,
    ),
    (
        "clock-opposite-after-one",
        "word-problem",
        "After 1:00, the hour and minute hands of a clock first point in exactly opposite "
        "directions t minutes later, where t = m/n in lowest terms. What is m + n?",
        clock_opposite,
    ),
    (
        "square-ends-444",
        "number-theory",
        "The smallest positive integer whose square ends in the digits 444 is 38 "
        "(38^2 = 1444). What is the next smallest positive integer whose square ends in 444?",
        square_ends_444,
    ),
    (
        "abundant-to-300",
        "number-theory",
        "Call a positive integer abundant if the sum of its divisors smaller than itself is "
        "greater than the number. How many integers from 1 to 300 inclusive are abundant?",
        abundant_count,
    ),
    (
        "floor-sum-100",
        "number-theory",
        "What is the sum of floor(100 / k) for k = 1, 2, ..., 100, where floor rounds down "
        "to an integer?",
        floor_sum,
    ),
    (
        "two-cycle-perms-7",
        "combinatorics",
        "How many permutations of the seven numbers 1 to 7 consist of exactly two cycles "
        "(counting fixed points as cycles of length 1)?",
        two_cycle_perms,
    ),
    (
        "max-perm-order-15",
        "combinatorics",
        "A shuffle rearranges 15 cards in a fixed way. Repeating the same shuffle "
        "eventually returns the cards to their starting order. What is the largest possible "
        "number of repetitions needed for that, taken over all possible shuffles of 15 "
        "cards?",
        max_perm_order,
    ),
    (
        "cube-walks-7",
        "combinatorics",
        "A bug walks along the edges of a cube, moving from one corner to an adjacent corner "
        "at each step. How many different 7-step walks take it from one corner to the "
        "opposite corner (the one farthest away)?",
        cube_walks,
    ),
    (
        "kings-4x4",
        "combinatorics",
        "In how many ways can 4 identical kings be placed on a 4 by 4 board so that no two "
        "are in neighbouring squares (horizontally, vertically or diagonally)?",
        kings_4x4,
    ),
    (
        "stamps-7-11-15",
        "number-theory",
        "Stamps come in values 7, 11 and 15 cents, with unlimited supply of each. What is "
        "the largest whole number of cents that cannot be made exactly from these stamps?",
        frobenius,
    ),
    (
        "fibonacci-500-last-two",
        "sequence",
        "The Fibonacci numbers start F(1) = 1, F(2) = 1, and F(n) = F(n-1) + F(n-2). What "
        "number is formed by the last two digits of F(500)?",
        fib_last_two,
    ),
    (
        "out-shuffle-30",
        "sequence",
        "A deck of 30 cards is split into its top 15 and bottom 15 cards and interleaved "
        "perfectly, so the old top card stays on top, followed by the old 16th card, then "
        "the old 2nd card, the old 17th card, and so on. How many such shuffles in a row "
        "first return the deck to its original order?",
        out_shuffles,
    ),
    (
        "tournament-no-extremes",
        "combinatorics",
        "Five teams play a round robin: each pair of teams plays once, and every game has a "
        "winner (no draws). Of all possible sets of results, in how many does no team win "
        "all its games and no team lose all its games?",
        tournaments,
    ),
    (
        "curve-points-mod-13",
        "number-theory",
        "How many pairs (x, y) with x and y in {0, 1, ..., 12} satisfy y^2 = x^3 + 2x + 3 "
        "modulo 13?",
        curve_points,
    ),
    (
        "greedy-coins-fail",
        "number-theory",
        "Coins have values 1, 7 and 10. The greedy method pays an amount by repeatedly "
        "taking the largest coin that still fits. What is the smallest amount for which the "
        "greedy method uses more coins than necessary?",
        greedy_fails,
    ),
]


def build():
    slugs = [s for s, *_ in ITEMS]
    if len(slugs) != len(set(slugs)):
        raise SystemExit("duplicate slug")
    clash = set(slugs) & {s for s, *_ in base.ITEMS}
    if clash:
        raise SystemExit(f"slug reused from the first set: {sorted(clash)}")
    items = []
    for i, (slug, category, question, solve) in enumerate(ITEMS, 1):
        ans = solve()
        if not isinstance(ans, int) or isinstance(ans, bool) or ans < 3:
            raise SystemExit(f"{slug}: answer {ans!r} is not an integer >= 3")
        items.append(
            {
                "id": f"mathh2-{i:02d}",
                "slug": slug,
                "category": category,
                "prompt": question + SUFFIX,
                "mode": "exact",
                "expect": [str(ans)],
            }
        )
    return setfile.render(DESCRIPTION.format(n=len(items)), PERF_PROMPT, items)


if __name__ == "__main__":
    sys.exit(setfile.main(FILENAME, build))
