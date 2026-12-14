#!/usr/bin/env python3
"""Build prompts-math-hard.json: multi-step math and logic, integer answers.

Every answer is computed here by brute force or exhaustive search, never
written by hand; puzzles that need a unique solution assert it. Answers must
be integers of at least 3, so 0, 1 and 2 are never the key.

    python3 gen/build_math_hard.py          # write ../prompts-math-hard.json
    python3 gen/build_math_hard.py --check  # rebuild in memory, compare bytes
"""
import datetime
import itertools
import sys
from collections import deque
from fractions import Fraction
from math import gcd

import setfile

FILENAME = "prompts-math-hard.json"
SUFFIX = " Reply with only the final integer, with no units and no explanation."

DESCRIPTION = (
    "Math and logic tier, hard: {n} multi-step problems with one integer answer "
    "each (mode exact), none of them 0, 1 or 2. Written 2026-12-14 to separate two "
    "strong models with thinking on. Every answer is computed by brute force or "
    "exhaustive search in gen/build_math_hard.py, which also asserts that each "
    "logic puzzle has exactly one solution; none is hand-written. items sha256 "
    "{{items_sha256}} (sha256 of the items array as canonical JSON: sort_keys, no "
    "spaces, ASCII). Suggested budget with thinking on: --max-tokens 16384."
)

PERF_PROMPT = (
    "Explain step by step how to count the lattice points inside a circle of "
    "radius 10 centred at the origin, then give the count."
)


def unique(solutions):
    sols = list(solutions)
    if len(sols) != 1:
        raise SystemExit(
            f"puzzle has {len(sols)} solutions, want exactly 1: {sols[:5]}"
        )
    return sols[0]


# --- solvers -----------------------------------------------------------------


def digit_sum_count():
    return sum(1 for n in range(1, 10000) if sum(map(int, str(n))) == 21)


def crt():
    return next(
        n for n in itertools.count(1) if n % 8 == 3 and n % 9 == 4 and n % 11 == 6
    )


def lattice_disc():
    return sum(
        1 for x in range(-12, 13) for y in range(-12, 13) if x * x + y * y <= 130
    )


def no_triple_runs():
    return sum(
        1
        for s in itertools.product("AB", repeat=13)
        if "AAA" not in "".join(s) and "BBB" not in "".join(s)
    )


def derangement_even_first():
    return sum(
        1
        for p in itertools.permutations(range(1, 7))
        if all(p[i] != i + 1 for i in range(6)) and p[0] % 2 == 0
    )


def iterated_mod():
    a = 7
    for _ in range(7):  # a1 -> a8
        a = (a * a + 3) % 1000
    return a


def squares_in_grid():
    rows, cols = 8, 11
    return sum((rows - k + 1) * (cols - k + 1) for k in range(1, min(rows, cols) + 1))


def square_divisors():
    n = 2**6 * 3**5 * 5**2 * 7
    return sum(1 for d in range(1, n + 1) if n % d == 0 and round(d**0.5) ** 2 == d)


def palindrome_times():
    return sum(
        1
        for h in range(24)
        for m in range(60)
        if f"{h:02d}{m:02d}" == f"{h:02d}{m:02d}"[::-1]
    )


def incl_excl():
    return sum(1 for n in range(1, 3001) if (n % 6 == 0 or n % 10 == 0) and n % 15 != 0)


def jugs():
    caps = (7, 11)
    start = (0, 0)
    seen = {start: 0}
    q = deque([start])
    while q:
        s = q.popleft()
        if 6 in s:
            return seen[s]
        a, b = s
        nxt = [(caps[0], b), (a, caps[1]), (0, b), (a, 0)]
        t = min(a, caps[1] - b)
        nxt.append((a - t, b + t))
        t = min(b, caps[0] - a)
        nxt.append((a + t, b - t))
        for n in nxt:
            if n not in seen:
                seen[n] = seen[s] + 1
                q.append(n)
    raise SystemExit("jugs: unreachable")


def josephus():
    people = list(range(1, 31))
    i = 0
    while len(people) > 1:
        i = (i + 3) % len(people)
        people.pop(i)
    return people[0]


def tilings():
    # Exhaustive cell-filling search on a 2 x 10 board.
    W = 10

    def fill(board):
        try:
            c = board.index(False)
        except ValueError:
            return 1
        r, x = divmod(c, W)
        total = 0
        # horizontal domino
        if x + 1 < W and not board[c + 1]:
            b = board[:]
            b[c] = b[c + 1] = True
            total += fill(b)
        # vertical domino
        if r == 0 and not board[c + W]:
            b = board[:]
            b[c] = b[c + W] = True
            total += fill(b)
        # 2x2 square
        if (
            r == 0
            and x + 1 < W
            and not board[c + 1]
            and not board[c + W]
            and not board[c + W + 1]
        ):
            b = board[:]
            b[c] = b[c + 1] = b[c + W] = b[c + W + 1] = True
            total += fill(b)
        return total

    return fill([False] * (2 * W))


def four_digit_sum20_div11():
    return sum(
        1 for n in range(1000, 10000) if n % 11 == 0 and sum(map(int, str(n))) == 20
    )


def stairs():
    def walk(left, last3):
        if left == 0:
            return 1
        total = 0
        for s in (1, 2, 3):
            if s > left or (s == 3 and last3):
                continue
            total += walk(left - s, s == 3)
        return total

    return walk(14, False)


def collatz_steps():
    n, steps = 75, 0
    while n != 1:
        n = n // 2 if n % 2 == 0 else 3 * n + 1
        steps += 1
    return steps


def base_swap():
    n, digits = 2026, []
    while n:
        n, r = divmod(n, 7)
        digits.append(str(r))
    return int("".join(reversed(digits)), 9)


def dice_product_six():
    good = sum(
        1
        for r in itertools.product(range(1, 7), repeat=3)
        if (r[0] * r[1] * r[2]) % 6 == 0
    )
    f = Fraction(good, 216)
    return f.numerator + f.denominator


def integer_triangles():
    p = 36
    return sum(
        1
        for a in range(1, p)
        for b in range(a, p)
        for c in [p - a - b]
        if c >= b and a + b > c
    )


def trailing_zeros():
    def z(n):
        t, k = 0, 5
        while k <= n:
            t += n // k
            k *= 5
        return t

    reached = {z(n) for n in range(1, 1001)}  # z(1000) = 249 > 100
    return sum(1 for k in range(1, 101) if k not in reached)


def last_three_digits():
    v = pow(7, 2026, 1000)
    assert v >= 100, "leading zero would make the answer ambiguous"
    return v


def blocked_paths():
    blocked = {(2, 2), (4, 3)}
    total = 0
    for ups in itertools.combinations(range(11), 5):
        x = y = 0
        ok = True
        for step in range(11):
            if step in ups:
                y += 1
            else:
                x += 1
            if (x, y) in blocked:
                ok = False
                break
        total += ok
    return total


def subsets_sum30():
    return sum(1 for c in itertools.combinations(range(1, 15), 4) if sum(c) == 30)


def fridays_13th():
    return sum(
        1
        for y in range(2030, 2040)
        for m in range(1, 13)
        if datetime.date(y, m, 13).weekday() == 4
    )


def days_inclusive():
    return (datetime.date(2031, 11, 19) - datetime.date(2027, 3, 3)).days + 1


def coin_ways():
    coins = (1, 2, 5, 10, 20)
    ways = [1] + [0] * 50
    for c in coins:
        for v in range(c, 51):
            ways[v] += ways[v - c]
    # Cross-check by direct enumeration.
    brute = sum(
        1
        for a in range(0, 3)
        for b in range(0, 6)
        for c in range(0, 11)
        for d in range(0, 26)
        if 20 * a + 10 * b + 5 * c + 2 * d <= 50
    )
    assert brute == ways[50]
    return ways[50]


def factorial_sum_mod():
    total, f = 0, 1
    for k in range(1, 31):
        f *= k
        total += f
    return total % 1000


def six_divisors():
    return sum(
        1 for n in range(1, 201) if sum(1 for d in range(1, n + 1) if n % d == 0) == 6
    )


def seating():
    names = "Ana Ben Cal Dee Eve".split()

    def ok(seat):
        A, B, C, D, E = (seat[n] for n in names)
        return (
            abs(A - B) == 1  # Ana sits next to Ben
            and C not in (1, 5)  # Cal is not at either end
            and D > E  # Dee sits somewhere to the right of Eve
            and abs(C - E) >= 2  # Cal and Eve are not neighbours
            and B != 3  # Ben is not in the middle seat
            and A < C  # Ana is to the left of Cal
        )

    sols = []
    for perm in itertools.permutations(range(1, 6)):
        seat = dict(zip(names, perm))
        if ok(seat):
            sols.append(int("".join(str(seat[n]) for n in names)))
    return unique(sols)


def knights():
    # Islanders 1..7; True = knight (always tells the truth), False = knave.
    def statements(k):
        n_knights = sum(k)
        return [
            n_knights == 4,  # 1: "Exactly four of us are knights."
            k[0] != k[3],  # 2: "Islander 1 and islander 4 are of different kinds."
            not k[1],  # 3: "Islander 2 is a knave."
            k[2] == k[6],  # 4: "Islanders 3 and 7 are of the same kind."
            n_knights % 2 == 0,  # 5: "The number of knights among us is even."
            k[4] and not k[0],  # 6: "Islander 5 is a knight and islander 1 is a knave."
            not k[5] or k[3],  # 7: "If islander 6 is a knight, then so is islander 4."
        ]

    sols = []
    for k in itertools.product((True, False), repeat=7):
        if all(s == kind for s, kind in zip(statements(k), k)):
            sols.append(sum(i + 1 for i in range(7) if k[i]))
    return unique(sols)


def ages():
    sols = []
    for m in range(1, 100):
        for d in range(1, 100):
            for s in range(1, 100):
                if (
                    m == 3 * d - 4  # mother is four less than three times the daughter
                    and m + 6 == 2 * (d + 6) + 7  # in six years: twice daughter + 7
                    and s < d
                    and (m - s)
                    == 2 * (d + s) - 14  # mother minus son = twice (d + s) - 14
                ):
                    sols.append(m + d + s)
    return unique(sols)


def gcd_pairs():
    return sum(1 for a in range(1, 61) for b in range(a, 61) if gcd(a, b) == 6)


# --- items -------------------------------------------------------------------

ITEMS = [
    (
        "digit-sum-21",
        "counting",
        "How many integers from 1 to 9999 inclusive have decimal digits that add up to 21?",
        digit_sum_count,
    ),
    (
        "three-remainders",
        "number-theory",
        "What is the smallest positive integer that leaves remainder 3 when divided by 8, "
        "remainder 4 when divided by 9, and remainder 6 when divided by 11?",
        crt,
    ),
    (
        "lattice-disc-130",
        "counting",
        "How many points (x, y) with both coordinates integers satisfy x^2 + y^2 <= 130?",
        lattice_disc,
    ),
    (
        "no-triple-runs",
        "counting",
        "How many strings of length 13 built from the letters A and B never contain three "
        "identical letters in a row (neither AAA nor BBB)?",
        no_triple_runs,
    ),
    (
        "derangement-even-first",
        "combinatorics",
        "Consider the arrangements of the digits 1, 2, 3, 4, 5, 6 in a row (positions 1 to 6 "
        "from the left). In how many arrangements is no digit in the position equal to itself, "
        "and the digit in position 1 even?",
        derangement_even_first,
    ),
    (
        "iterated-mod-1000",
        "sequence",
        "A sequence has a_1 = 7, and each later term is a_(n+1) = the remainder when a_n^2 + 3 "
        "is divided by 1000. What is a_8?",
        iterated_mod,
    ),
    (
        "squares-8x11",
        "counting",
        "A rectangle is divided into a grid of unit squares with 8 rows and 11 columns. How many "
        "squares of any size, with sides along the grid lines, does the grid contain?",
        squares_in_grid,
    ),
    (
        "square-divisors",
        "number-theory",
        "How many positive divisors of 2^6 * 3^5 * 5^2 * 7 are perfect squares?",
        square_divisors,
    ),
    (
        "palindrome-clock",
        "counting",
        "A 24-hour digital clock shows every minute from 00:00 to 23:59 as four digits HHMM. "
        "For how many of these minutes does the four-digit string read the same forwards and "
        "backwards?",
        palindrome_times,
    ),
    (
        "six-or-ten-not-fifteen",
        "number-theory",
        "How many integers from 1 to 3000 inclusive are divisible by 6 or by 10, but not by 15?",
        incl_excl,
    ),
    (
        "jugs-7-11",
        "search",
        "You have an empty 7-litre jug, an empty 11-litre jug, a tap and a drain. One move is: "
        "fill a jug from the tap, empty a jug into the drain, or pour from one jug into the other "
        "until the first is empty or the second is full. What is the smallest number of moves "
        "after which one of the jugs holds exactly 6 litres?",
        jugs,
    ),
    (
        "circle-of-30",
        "sequence",
        "Thirty people stand in a circle, numbered 1 to 30 clockwise. Counting starts at "
        "person 1, and every 4th person counted leaves the circle: person 4 leaves first, then "
        "counting restarts at 1 with person 5, so person 8 leaves next, and so on around the "
        "circle, skipping people who have left. What is the number of the last person left?",
        josephus,
    ),
    (
        "tile-2x10",
        "combinatorics",
        "In how many ways can a 2 by 10 board be completely covered, without overlaps, by "
        "1 by 2 dominoes (in either orientation) and 2 by 2 squares?",
        tilings,
    ),
    (
        "four-digit-sum20-div11",
        "number-theory",
        "How many four-digit numbers are multiples of 11 and have digits that add up to 20?",
        four_digit_sum20_div11,
    ),
    (
        "stairs-no-double-3",
        "combinatorics",
        "A child climbs a staircase of 14 steps, taking 1, 2 or 3 steps at a time, but never "
        "takes two 3-step strides in a row. In how many different ways can the child reach the "
        "top exactly?",
        stairs,
    ),
    (
        "halve-or-triple-75",
        "sequence",
        "Start with n = 75. At each step, if n is even replace it with n/2, and if n is odd "
        "replace it with 3n + 1. How many steps does it take to reach 1?",
        collatz_steps,
    ),
    (
        "base7-as-base9",
        "number-theory",
        "Write 2026 in base 7. Then read that same string of digits as a number written in "
        "base 9. What is that number in base 10?",
        base_swap,
    ),
    (
        "dice-product-six",
        "probability",
        "Three fair six-sided dice are rolled. The probability that the product of the three "
        "numbers is a multiple of 6 is m/n in lowest terms. What is m + n?",
        dice_product_six,
    ),
    (
        "triangles-perimeter-36",
        "counting",
        "How many non-congruent triangles with integer side lengths have perimeter 36?",
        integer_triangles,
    ),
    (
        "factorial-missing-zeros",
        "number-theory",
        "For how many integers k from 1 to 100 inclusive is there no positive integer n "
        "such that n! ends in exactly k zeros?",
        trailing_zeros,
    ),
    (
        "seven-power-mod",
        "number-theory",
        "What number is formed by the last three digits of 7^2026?",
        last_three_digits,
    ),
    (
        "blocked-walks",
        "combinatorics",
        "A walk goes from (0, 0) to (6, 5) using unit steps right (x + 1) or up (y + 1). The "
        "points (2, 2) and (4, 3) are blocked and may not be visited. How many such walks are "
        "there?",
        blocked_paths,
    ),
    (
        "four-subsets-sum30",
        "counting",
        "How many 4-element subsets of {1, 2, ..., 14} have elements adding up to 30?",
        subsets_sum30,
    ),
    (
        "friday-13th-2030s",
        "calendar",
        "How many times does the 13th of a month fall on a Friday in the years 2030 through "
        "2039 inclusive (Gregorian calendar)?",
        fridays_13th,
    ),
    (
        "days-between",
        "calendar",
        "How many days are there from 3 March 2027 to 19 November 2031, counting both the first "
        "and the last day?",
        days_inclusive,
    ),
    (
        "coins-50",
        "combinatorics",
        "In how many ways can exactly 50 cents be paid using any number of 1, 2, 5, 10 and "
        "20 cent coins, if the order of the coins does not matter?",
        coin_ways,
    ),
    (
        "factorial-sum-mod",
        "number-theory",
        "What is the remainder when 1! + 2! + 3! + ... + 30! is divided by 1000?",
        factorial_sum_mod,
    ),
    (
        "six-divisors",
        "number-theory",
        "How many integers from 1 to 200 inclusive have exactly 6 positive divisors?",
        six_divisors,
    ),
    (
        "seating-five",
        "logic",
        "Ana, Ben, Cal, Dee and Eve sit in a row of seats numbered 1 to 5 from left to right, "
        "one person per seat. Ana sits next to Ben. Cal is not in seat 1 or seat 5. Dee sits "
        "somewhere to the right of Eve. Cal and Eve do not sit next to each other. Ben is not in "
        "seat 3. Ana sits somewhere to the left of Cal. Write the seat numbers "
        "of Ana, Ben, Cal, Dee and Eve, in that order, as one five-digit number.",
        seating,
    ),
    (
        "knights-seven",
        "logic",
        "Seven islanders, numbered 1 to 7, are each either a knight, who always tells the "
        'truth, or a knave, who always lies. Islander 1 says: "Exactly four of us are '
        'knights." Islander 2 says: "Islander 1 and islander 4 are of different kinds." '
        'Islander 3 says: "Islander 2 is a knave." Islander 4 says: "Islanders 3 and 7 are '
        'of the same kind." Islander 5 says: "The number of knights among us is even." '
        'Islander 6 says: "Islander 5 is a knight and islander 1 is a knave." Islander 7 '
        'says: "If islander 6 is a knight, then so is islander 4." What is the sum of the '
        "numbers of all the knights?",
        knights,
    ),
    (
        "ages-three",
        "word-problem",
        "A mother's age is four less than three times her daughter's age. In six years the "
        "mother will be seven years older than twice her daughter's age then. The son is "
        "younger than the daughter, and the difference between the mother's age and the son's "
        "age is fourteen less than twice the sum of the daughter's and the son's ages. All ages "
        "are whole numbers of years. What is the sum of the three current ages?",
        ages,
    ),
    (
        "gcd-six-pairs",
        "number-theory",
        "How many pairs (a, b) of integers with 1 <= a <= b <= 60 have greatest common "
        "divisor exactly 6?",
        gcd_pairs,
    ),
]


def build():
    slugs = [s for s, *_ in ITEMS]
    if len(slugs) != len(set(slugs)):
        raise SystemExit("duplicate slug")
    items = []
    for i, (slug, category, question, solve) in enumerate(ITEMS, 1):
        ans = solve()
        if not isinstance(ans, int) or isinstance(ans, bool) or ans < 3:
            raise SystemExit(f"{slug}: answer {ans!r} is not an integer >= 3")
        items.append(
            {
                "id": f"mathh-{i:02d}",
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
