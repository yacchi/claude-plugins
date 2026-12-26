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
S = namedtuple("S", "deps overlaps width status sees empty phase stopRequested halted ended atStop newRuns look added late carried refused marks wake")
f = frozenset
NO_LOOK = (f(), f(), f())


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
        sees = t.sees[RANK[p]] if self.w == "handBackStale" and t.marks else self.with_status(t, "integrated") - t.empty
        return t._replace(status=self.put(t.status, p, "running"), sees=self.put(t.sees, p, sees))

    def integrated_all(self, t):
        return t._replace(status=tuple("integrated" if x == "finished" else x for x in t.status), phase="look", wake=False)

    def settled(self, t):
        if t.phase in ("over", "marked") or t.phase == "wait" and not t.wake: return t
        t = self.looked(self.integrated_all(t))
        for p in sorted(self.with_status(t, "chosen")): t = self.started(t, p)
        return t

    def fresh(self, edges, overlaps, width):
        return S(tuple(f(b for a, b in edges if a == p) for p in IDS), overlaps, width, ("pending",) * 3, (f(),) * 3, f(), "look",
                 False, False, False, f(), 0, NO_LOOK, f(), f(), f(), False, 0, False)

    def finished_as(self, t, p, how):
        wake = t.wake or self.w != "sleepOnFailure" or how != "failed"
        if p in t.late and self.w != "forgetRunning":
            return t._replace(status=self.put(t.status, p, "pending"), sees=self.put(t.sees, p, f()), look=NO_LOOK, late=t.late - {p}, atStop=t.atStop - {p},
                              carried=t.carried | {p} if how == "ok" else t.carried, wake=wake)
        return t._replace(status=self.put(t.status, p, "failed" if how == "failed" else "finished"),
                          empty=t.empty | {p} if how == "empty" and p not in t.carried else t.empty, late=t.late - {p},
                          carried=t.carried if how == "failed" else t.carried - {p}, look=NO_LOOK, wake=wake)

    def stopped(self, t):
        return t._replace(stopRequested=True, atStop=f(p for p in IDS if self.st(t, p) != "pending"), look=NO_LOOK, wake=t.wake or t.phase == "wait")

    def marked(self, t):
        return t._replace(marks=t.marks + 1, phase="marked" if t.ended else t.phase, look=NO_LOOK,
                          wake=t.wake or t.phase == "wait" and self.w != "sleepOnMark")

    def owns_more(self, t, p, q):
        t = self.marked(t)
        pair = f({(p, q) if RANK[p] > RANK[q] else (q, p)})
        t = t._replace(overlaps=t.overlaps | pair, added=pair)
        if self.st(t, p) in ("chosen", "running"): return t._replace(late=t.late | {p})
        return t._replace(status=self.put(t.status, p, "pending"), sees=self.put(t.sees, p, f()), empty=t.empty - {p}, atStop=t.atStop - {p},
                          carried=t.carried | {p} if self.st(t, p) == "finished" and p not in t.empty else t.carried)

    def handed_back(self, t, p):
        t = self.marked(t)
        if self.w == "handBackAtOnce" and not t.ended: return t._replace(status=self.put(t.status, p, "running"), atStop=t.atStop | {p})
        return t._replace(status=self.put(t.status, p, "pending"), sees=self.put(t.sees, p, t.sees[RANK[p]] | {p}), atStop=t.atStop - {p}, carried=t.carried - {p})

    def refused(self, t): return t._replace(refused=True, marks=t.marks + 1)

    def refusals(self, t):
        if t.refused or t.added or t.marks == 2: return
        for p, q in product(sorted(self.busy(t)), repeat=2):
            if p != q and not self.overlap(t, p, q): yield p, q

    def built_on(self, t, p):
        back = f(q for q in IDS if p in self.deps(t, q))
        return back | f(q for q in IDS if self.deps(t, q) & back)

    def reverted(self, t, p):
        back = f() if self.w == "keepDependents" else self.built_on(t, p)
        gone = {p} | back & self.with_status(t, "integrated")
        done, runs = back & self.with_status(t, "finished", "integrated"), back & self.with_status(t, "running")
        moved = {p} | done | back & self.with_status(t, "chosen")
        return t._replace(status=tuple("pending" if q in moved else x for q, x in zip(IDS, t.status)),
                          sees=tuple(f({q}) if q in done else f() if q in moved else y | gone & t.empty if q in runs else y - gone for q, y in zip(IDS, t.sees)),
                          empty=t.empty - back, late=t.late - moved | runs, carried=t.carried | {p}, atStop=t.atStop - moved, marks=2, look=NO_LOOK)

    def revertible(self, t): return self.with_status(t, "integrated") - t.empty if t.marks < 2 else f()

    def full_turned_red(self, t, q, p):
        t = self.integrated_all(self.finished_as(t, q, "ok"))
        return self.settled(self.reverted(t, p)._replace(wake=True))

    def widenings(self, t):
        if t.added or t.marks == 2: return
        for p in self.with_status(t, "pending", "failed", "chosen", "running", "finished"):
            for q in IDS:
                if q != p and not self.overlap(t, p, q) and not {p, q} <= self.busy(t): yield p, q

    def hand_backs(self, t, *st): return self.with_status(t, *st) if t.marks < 2 else f()

    def resumed(self, t):
        status = tuple("pending" if x in ("chosen", "running") else x for x in t.status)
        return t._replace(status=status, sees=tuple(f() if x == "pending" else y for x, y in zip(status, t.sees)), look=NO_LOOK, phase="wait", stopRequested=False,
                          halted=False, ended=False, atStop=f(), late=f(), wake=True, newRuns=2 if t.phase == "marked" else 1)

    def init(self, replay):
        for e, o, w in product(powerset(PAIRS), powerset(PAIRS), range(3)):
            t = self.fresh(e, o, w)
            yield self.settled(t) if replay else t

    def step(self, t):
        if t.phase == "look": yield "look", self.looked(t)
        for p in self.with_status(t, "chosen"): yield "start", self.started(t, p)
        if t.phase == "wait" and t.wake: yield "integrate", self.integrated_all(t)
        for p in self.with_status(t, "running"):
            for how in ("ok", "empty", "failed"): yield "finish", self.finished_as(t, p, how)
        if not t.stopRequested and not t.ended: yield "stop", self.stopped(t)
        for p, q in self.widenings(t): yield "widen", self.owns_more(t, p, q)
        if t.marks == 0 and t.newRuns == 0 and t.width == 0 and not t.overlaps and not any(t.deps):
            for _ in self.refusals(t): yield "refuseWiden", self.refused(t)
        if t.phase == "look":
            for p in self.revertible(t): yield "revert", self.reverted(t, p)
        for p in self.hand_backs(t, "failed"): yield "handBack", self.handed_back(t, p)
        if t.newRuns == 0 and (not t.ended or t.halted or t.phase == "marked"): yield "resume", self.resumed(t)

    def replay_step(self, t):
        for p in self.with_status(t, "running"):
            for how in ("ok", "empty", "failed"): yield "replayFinish", self.settled(self.finished_as(t, p, how))
        if not t.stopRequested and not t.ended: yield "replayStop", self.settled(self.stopped(t))
        for p, q in self.widenings(t): yield "replayWiden", self.settled(self.owns_more(t, p, q))
        for _ in self.refusals(t): yield "replayRefuseWiden", self.refused(t)
        if t.newRuns == 0 and not t.stopRequested and t.marks < 2:
            for q in self.with_status(t, "running") - t.late:
                for p in self.revertible(t) | {q}: yield "replayRevert", self.full_turned_red(t, q, p)
        for p in self.hand_backs(t, "pending", "failed"): yield "replayHandBack", self.settled(self.handed_back(t, p))
        if t.newRuns == 0 and t.ended and (t.stopRequested or t.phase == "marked"): yield "replayResume", self.settled(self.resumed(t))

    def failed_claims(self, t):
        out, tree = [], ("running", "finished", "integrated")
        if not all(self.st(t, p) not in tree or all(d in t.sees[RANK[p]] or d in t.empty for d in self.deps(t, p)) for p in IDS): out.append("dependencyHeld")
        knows = lambda a, b: a in t.sees[RANK[b]] or b in t.sees[RANK[a]] or a in t.empty or b in t.empty or t.late & {a, b}
        if any(self.st(t, p) in ("finished", "integrated") and not self.deps(t, p) <= self.with_status(t, "integrated") for p in IDS): out.append("dependencyKept")
        if any(self.overlap(t, a, b) and ({a, b} <= self.busy(t) or {a, b} <= self.with_status(t, *tree) and not knows(a, b)) for a, b in PAIRS): out.append("overlapHeld")
        if t.stopRequested and any(self.st(t, p) != "pending" and p not in t.atStop for p in IDS): out.append("stopHeld")
        if t.width and len(self.busy(t)) > t.width: out.append("widthHeld")
        hopeless = lambda p: any(self.st(t, d) == "failed" or any(self.st(t, e) == "failed" for e in self.deps(t, d)) for d in self.deps(t, p))
        if t.phase == "over" and not t.stopRequested and any(self.st(t, p) == "pending" and not hopeless(p) for p in IDS): out.append("nothingLeftBehind")
        if t.phase == "wait" and not t.wake and not t.stopRequested and self.choice(t): out.append("nothingOverlooked")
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
        waits = [p for p in pend if t.phase == "wait" and not t.wake and self.deps(t, p) <= self.with_status(t, "integrated")]
        new = lambda p, q: self.overlap(t, p, q) and not self.shared_before(t, p, q)
        yield "widenedRunning", bool(t.late & self.with_status(t, "running"))
        yield "widenedOntoHandedBack", any(new(p, q) and q in t.sees[RANK[q]] for p in t.late & self.with_status(t, "running") for q in pend)
        yield "refusedThenWidened", t.refused and bool(t.added)
        yield "builtOnReverted", any(not self.deps(t, p) <= self.with_status(t, "integrated") for p in self.with_status(t, "running"))
        yield "widenedBetween", t.newRuns == 2 and any(new(p, q) for p in waits for q in b)
        yield "handedBackWaits", any(p in t.sees[RANK[p]] and self.overlap(t, p, q) for p in waits for q in b)
        yield "widthWaited", t.phase == "wait" and t.width > 0 and len(b) == t.width and any(self.could_start(t, p) for p in IDS)
        yield "stoppedMidRun", t.stopRequested and bool(b)
        yield "stopHeldBack", t.halted and bool(b)
        yield "startedAgain", t.newRuns > 0 and bool(self.with_status(t, "integrated"))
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
    names = [a for a in sys.argv[1:] if a != "replay"]
    for w in [("" if n == "sched" else n) for n in names] or ("", "ignoreDependency", "startOnFinish", "ignoreOverlap", "releaseOnFinish", "ignoreStop", "ignoreWidth", "strandDependent", "wrongOrder", "sleepOnFailure", "widenLate", "handBackAtOnce", "handBackStale", "forgetRunning", "sleepOnMark", "keepDependents"):
        n, depth, failed, reached, moves = explore(w, replay)
        print(f"{w or 'sched':17} states {n:7} depth {depth:3} failed claims: {', '.join(failed) or 'none'}")
        if not w: print("  reached:", ", ".join(reached), "| steps:", ", ".join(moves))
