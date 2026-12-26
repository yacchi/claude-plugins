#!/usr/bin/env python3
"""The same model as sched.qnt, explored completely with plain Python: the claims, the broken variants and the situations were
settled with it before any Quint was run. `python3 model.py` prints, per variant, the distinct states (TLC prints the same number
when the two agree), the claims that fail and the situations that are reached; `python3 model.py replay` does it for replayInit
and replayStep."""
import sys
from collections import namedtuple, deque
from itertools import combinations, product

IDS = "ABC"
PAIRS = [("B", "A"), ("C", "A"), ("C", "B")]
RANK = {"A": 0, "B": 1, "C": 2}
S = namedtuple("S", "deps overlaps width status sees empty phase stopRequested halted ended atStop newRuns look added")
f = frozenset


def powerset(xs):
    xs = list(xs)
    return [f(c) for n in range(len(xs) + 1) for c in combinations(xs, n)]


class Model:
    def __init__(self, wrong=""):
        self.w = wrong

    # status, sees and deps are tuples in the order A, B, C
    def st(self, t, p): return t.status[RANK[p]]
    def deps(self, t, p): return t.deps[RANK[p]]
    def put(self, tup, p, v): i = RANK[p]; return tup[:i] + (v,) + tup[i + 1:]
    def with_status(self, t, *st): return f(p for p in IDS if self.st(t, p) in st)
    def busy(self, t): return self.with_status(t, "chosen", "running", "finished")
    def holding(self, t): return self.with_status(t, "chosen", "running") if self.w == "releaseOnFinish" else self.busy(t)
    def overlap(self, t, a, b): return (a, b) in t.overlaps or (b, a) in t.overlaps
    def shared_before(self, t, a, b): return self.overlap(t, a, b) and (a, b) not in t.added and (b, a) not in t.added
    def known(self, t, a, b): return self.shared_before(t, a, b) if self.w == "widenLate" else self.overlap(t, a, b)

    def chain(self, t):
        c = dict.fromkeys(IDS, 0)
        for q in "CBA":
            for d in self.deps(t, q): c[d] = max(c[d], c[q] + 1)
        return c

    def place(self, t):
        c = self.chain(t)
        return {p: 10 * c[p] - RANK[p] if self.w == "wrongOrder" else RANK[p] - 10 * c[p] for p in IDS}

    def done(self, t):
        if self.w == "startOnFinish": return self.with_status(t, "integrated", "finished")
        if self.w == "strandDependent": return self.with_status(t, "integrated") - t.empty
        return self.with_status(t, "integrated")

    def could_start(self, t, p):
        return (self.st(t, p) == "pending" and (self.w == "ignoreDependency" or self.deps(t, p) <= self.done(t))
                and (self.w == "ignoreOverlap" or all(q == p or not self.known(t, p, q) for q in self.holding(t))))

    def choice(self, t):
        at, sel = self.place(t), f()
        for p in sorted(IDS, key=at.get):
            if (self.could_start(t, p) and (self.w == "ignoreOverlap" or not any(self.known(t, p, q) for q in sel))
                    and (self.w == "ignoreWidth" or t.width == 0 or len(self.busy(t) | sel) < t.width)):
                sel |= {p}
        return sel

    def looked(self, t):
        sel = f() if t.halted else self.choice(t)
        stops = t.halted or (t.stopRequested and bool(sel) and self.w != "ignoreStop")
        go = f() if stops else sel
        status = tuple("chosen" if p in go else self.st(t, p) for p in IDS)
        over = not any(x in ("chosen", "running", "finished") for x in status)
        look = t.look if stops else (f(p for p in IDS if self.could_start(t, p)), go, self.busy(t))
        return t._replace(status=status, halted=stops, phase="over" if over else "wait", ended=over, look=look)

    def started(self, t, p):
        return t._replace(status=self.put(t.status, p, "running"), sees=self.put(t.sees, p, self.with_status(t, "integrated") - t.empty))

    def integrated_all(self, t):
        return t._replace(status=tuple("integrated" if x == "finished" else x for x in t.status), phase="look")

    def settled(self, t):
        t = t if t.phase == "over" else self.looked(self.integrated_all(t))
        for p in sorted(self.with_status(t, "chosen")): t = self.started(t, p)
        return t

    def fresh(self, edges, overlaps, width):
        return S(tuple(f(b for a, b in edges if a == p) for p in IDS), overlaps, width, ("pending",) * 3, (f(),) * 3, f(), "look",
                 False, False, False, f(), 0, (f(), f(), f()), f())

    def finished_as(self, t, p, how):
        return t._replace(status=self.put(t.status, p, "failed" if how == "failed" else "finished"), empty=t.empty | {p} if how == "empty" else t.empty)

    def stopped(self, t): return t._replace(stopRequested=True, atStop=f(p for p in IDS if self.st(t, p) != "pending"))

    def handed_back(self, t, p, q):
        pair = f({(p, q) if RANK[p] > RANK[q] else (q, p)})
        return t._replace(overlaps=t.overlaps | pair, added=pair, status=self.put(t.status, p, "pending"), atStop=t.atStop - {p}, look=(f(), f(), f()))

    def widenings(self, t):
        if t.ended or t.added: return
        for p in self.with_status(t, "pending", "failed"):
            for q in IDS:
                if q != p and not self.overlap(t, p, q): yield p, q

    def woken(self, t):
        idle, failed = not self.with_status(t, "chosen", "running"), self.with_status(t, "failed")
        return (idle and not failed) if self.w == "sleepOnFailure" else (idle or failed or t.added)

    def resumed(self, t, kept):
        def back(p):
            x = self.st(t, p)
            if x == "chosen" or (x == "running" and p not in kept): return "pending"
            return "finished" if x == "running" else x
        return t._replace(status=tuple(back(p) for p in IDS), phase="look", stopRequested=False, halted=False, ended=False, atStop=f(), newRuns=t.newRuns + 1)

    def init(self, replay):
        for e, o, w in product(powerset(PAIRS), powerset(PAIRS), range(3)):
            t = self.fresh(e, o, w)
            yield self.settled(t) if replay else t

    def step(self, t):
        if t.phase == "look": yield "look", self.looked(t)
        for p in self.with_status(t, "chosen"): yield "start", self.started(t, p)
        if t.phase == "wait" and (self.with_status(t, "finished") or self.woken(t)): yield "integrate", self.integrated_all(t)
        for p in self.with_status(t, "running"):
            for how in ("ok", "empty", "failed"): yield "finish", self.finished_as(t, p, how)
        if not t.stopRequested and not t.ended: yield "stop", self.stopped(t)
        for p, q in self.widenings(t): yield "widen", self.handed_back(t, p, q)
        if t.newRuns == 0 and (not t.ended or t.halted):
            for kept in powerset(self.with_status(t, "running")): yield "resume", self.resumed(t, kept)

    def replay_step(self, t):
        for p in self.with_status(t, "running"):
            for how in ("ok", "empty", "failed"): yield "replayFinish", self.settled(self.finished_as(t, p, how))
        if not t.stopRequested and not t.ended: yield "replayStop", self.stopped(t)
        for p, q in self.widenings(t): yield "replayWiden", self.handed_back(t, p, q)
        if t.newRuns == 0 and t.ended and t.stopRequested: yield "replayResume", self.settled(self.resumed(t, f()))

    def failed_claims(self, t):
        out, tree = [], ("running", "finished", "integrated")
        if not all(self.st(t, p) not in tree or all(d in t.sees[RANK[p]] or d in t.empty for d in self.deps(t, p)) for p in IDS): out.append("dependencyHeld")
        knows = lambda a, b: a in t.sees[RANK[b]] or b in t.sees[RANK[a]] or a in t.empty or b in t.empty
        if any(self.overlap(t, a, b) and ({a, b} <= self.busy(t) or {a, b} <= self.with_status(t, *tree) and not knows(a, b)) for a, b in PAIRS): out.append("overlapHeld")
        if t.stopRequested and any(self.st(t, p) != "pending" and p not in t.atStop for p in IDS): out.append("stopHeld")
        if t.width and len(self.busy(t)) > t.width: out.append("widthHeld")
        hopeless = lambda p: any(self.st(t, d) == "failed" or any(self.st(t, e) == "failed" for e in self.deps(t, d)) for d in self.deps(t, p))
        if t.ended and not t.stopRequested and any(self.st(t, p) == "pending" and not hopeless(p) for p in IDS): out.append("nothingLeftBehind")
        c = self.chain(t)
        ahead = lambda p, q: c[p] > c[q] or (c[p] == c[q] and RANK[p] < RANK[q])
        could, chosen, _ = t.look
        if any(ahead(p, q) and not any(ahead(r, p) and self.overlap(t, r, p) for r in chosen) for p in could - chosen for q in chosen): out.append("orderHeld")
        return out

    def situations(self, t):
        b, pend = self.busy(t), [p for p in IDS if self.st(t, p) == "pending"]
        yield "dependencyWaited", t.phase == "wait" and any(self.deps(t, p) & b for p in pend)
        yield "halfReady", any(self.deps(t, p) & self.with_status(t, "integrated") and self.deps(t, p) & b for p in pend)
        yield "overlapWaited", t.phase == "wait" and any(self.overlap(t, p, q) for p in pend for q in b)
        _, chosen, before = t.look
        yield "widened", (t.phase == "wait" and (t.width == 0 or len(before | chosen) < t.width)
                          and any(self.deps(t, p) <= self.with_status(t, "integrated") and any(self.overlap(t, p, q) for q in before)
                                  and not any(self.shared_before(t, p, q) for q in before | chosen) for p in pend))
        yield "widthWaited", t.phase == "wait" and t.width > 0 and len(b) == t.width and any(self.could_start(t, p) for p in IDS)
        yield "stoppedMidRun", t.stopRequested and bool(b)
        yield "stopHeldBack", t.halted and bool(b)
        yield "startedAgain", t.newRuns == 1 and bool(self.with_status(t, "integrated"))
        yield "dependencyFailed", any(self.st(t, d) == "failed" for p in pend for d in self.deps(t, p))
        yield "changedNothing", any(self.st(t, p) in ("running", "finished", "integrated") and self.deps(t, p) & t.empty for p in IDS)
        yield "parallel", len(self.with_status(t, "running")) >= 2


def explore(wrong, replay):
    m = Model(wrong)
    step = m.replay_step if replay else m.step
    seen = {}
    todo = deque()
    for t in m.init(replay):
        if t not in seen: seen[t] = 0; todo.append(t)
    failed, reached, stuck, moves = set(), set(), 0, set()
    while todo:
        t = todo.popleft()
        failed.update(m.failed_claims(t))
        reached.update(k for k, v in m.situations(t) if v)
        nexts = [(a, u) for a, u in step(t) if u != t]
        if not nexts and not t.ended: stuck += 1
        for a, u in nexts:
            moves.add(a)
            if u not in seen: seen[u] = seen[t] + 1; todo.append(u)
    # Only a necessary part of everyRunEnds: no state is stuck before the end. After a failure look and integrate can repeat, and that a run
    # still ends then rests on fairness per action, which only TLC checks (sched.qnt).
    return len(seen), max(seen.values()), sorted(failed) + (["everyRunEnds"] if stuck else []), sorted(reached), sorted(moves)


if __name__ == "__main__":
    replay = "replay" in sys.argv[1:]
    for w in ("", "ignoreDependency", "startOnFinish", "ignoreOverlap", "releaseOnFinish", "ignoreStop", "ignoreWidth", "strandDependent", "wrongOrder", "sleepOnFailure", "widenLate"):
        n, depth, failed, reached, moves = explore(w, replay)
        print(f"{w or 'sched':17} states {n:7} depth {depth:3} failed claims: {', '.join(failed) or 'none'}")
        if not w: print("  reached:", ", ".join(reached), "| steps:", ", ".join(moves))
