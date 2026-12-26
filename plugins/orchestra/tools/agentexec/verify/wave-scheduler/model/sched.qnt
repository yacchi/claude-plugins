/// The wave scheduler as designed, over every plan of three packages.
///
/// model.py beside it is the same model in Python; both count the same states.
/// `sched` (at the end) is the design; every other small module there has one rule wrong, named by WRONG.
module scheduler {
  const WRONG: str

  pure val IDS: Set[str] = Set("A", "B", "C")
  /// Later package, earlier package: a package depends only on earlier ones.
  pure val PAIRS: Set[(str, str)] = Set(("B", "A"), ("C", "A"), ("C", "B"))
  /// Plan order.
  pure val RANK: str -> int = Map("A" -> 0, "B" -> 1, "C" -> 2)

  type Sched = {
    deps: str -> Set[str],        // p -> the packages it depends on
    overlaps: Set[(str, str)],    // pairs that own a common path
    width: int,                   // 0 = unbounded
    status: str -> str,           // pending | chosen | running | finished | integrated | failed
    sees: str -> Set[str],        // the packages whose work is in the tree p started from; empty again when p has to start anew, p itself while its own work waits there to be verified
    empty: Set[str],              // integrated without having changed anything: no work to see
    phase: str,                   // look (the scheduler is about to choose) | wait | over | marked (over, and then a package was handed back)
    stopRequested: bool,
    halted: bool,                 // the scheduler noticed the stop
    ended: bool,
    atStop: Set[str],             // not pending when the stop was requested
    newRuns: int,                 // 0 none | 1 a new run | 2 a new run after a mark that was made with no run live
    look: { could: Set[str], chosen: Set[str], busy: Set[str] },  // the last choice, until something happens; for orderHeld and widened
    added: Set[(str, str)],       // the part of overlaps that a widening added
    late: Set[str],               // widened while it ran: it goes back when it ends
    marks: int,                   // hand-backs so far, widenings included
    wake: bool,                   // something happened that the scheduler has not looked at
  }
  var s: Sched

  pure def withStatus(t: Sched, st: Set[str]): Set[str] = IDS.filter(p => st.contains(t.status.get(p)))
  pure def busy(t: Sched): Set[str] = t.withStatus(Set("chosen", "running", "finished"))
  /// What keeps its files: a wrong scheduler gives them back at the finish instead of at the integration.
  pure def holding(t: Sched): Set[str] =
    if (WRONG == "releaseOnFinish") t.withStatus(Set("chosen", "running")) else t.busy()
  pure def overlap(t: Sched, a: str, b: str): bool = t.overlaps.contains((a, b)) or t.overlaps.contains((b, a))
  /// The pair owned a common path before any widening.
  pure def sharedBefore(t: Sched, a: str, b: str): bool =
    t.overlap(a, b) and not(t.added.contains((a, b))) and not(t.added.contains((b, a)))
  /// What a choice goes by: a wrong scheduler has not heard of the widening.
  pure def known(t: Sched, a: str, b: str): bool = if (WRONG == "widenLate") t.sharedBefore(a, b) else t.overlap(a, b)
  pure def larger(a: int, b: int): int = if (a > b) a else b

  /// The longest chain of packages that wait for each package.
  pure def chain(t: Sched): str -> int =
    List("C", "B", "A").foldl(IDS.mapBy(_ => 0), (acc, q) =>
      t.deps.get(q).fold(acc, (m, d) => m.set(d, larger(m.get(d), acc.get(q) + 1))))
  /// Smaller goes first: longest chain, then plan order.
  pure def place(t: Sched): str -> int = {
    val c = t.chain()
    IDS.mapBy(p => if (WRONG == "wrongOrder") 10 * c.get(p) - RANK.get(p) else RANK.get(p) - 10 * c.get(p))
  }

  pure def done(t: Sched): Set[str] =
    if (WRONG == "startOnFinish") t.withStatus(Set("integrated", "finished"))
    else if (WRONG == "strandDependent") t.withStatus(Set("integrated")).exclude(t.empty)
    else t.withStatus(Set("integrated"))
  /// p could start if nothing else were chosen now.
  pure def couldStart(t: Sched, p: str): bool = and {
    t.status.get(p) == "pending",
    or { WRONG == "ignoreDependency", t.deps.get(p).subseteq(t.done()) },
    or { WRONG == "ignoreOverlap", t.holding().forall(q => q == p or not(t.known(p, q))) },
  }
  pure def choice(t: Sched): Set[str] = {
    val at = t.place()
    range(-20, 23).foldl(Set(), (sel, k) => sel.union(IDS.filter(p => and {
      at.get(p) == k,
      t.couldStart(p),
      or { WRONG == "ignoreOverlap", sel.forall(q => not(t.known(p, q))) },
      or { WRONG == "ignoreWidth", t.width == 0, t.busy().union(sel).size() < t.width },
    })))
  }

  pure val NO_LOOK = { could: Set(), chosen: Set(), busy: Set() }
  pure def over(t: Sched): bool = t.phase == "over" or t.phase == "marked"

  /// One look of the scheduler: it notices a stop only when it has something to start.
  pure def looked(t: Sched): Sched = {
    val sel = if (t.halted) Set() else t.choice()
    val stops = t.halted or (t.stopRequested and sel != Set() and WRONG != "ignoreStop")
    val go = if (stops) Set() else sel
    val status = t.status.keys().mapBy(p => if (go.contains(p)) "chosen" else t.status.get(p))
    val none = IDS.forall(p => not(Set("chosen", "running", "finished").contains(status.get(p))))
    {
      ...t,
      status: status, halted: stops, phase: if (none) "over" else "wait", ended: none,
      look: if (stops) t.look else { could: IDS.filter(p => t.couldStart(p)), chosen: go, busy: t.busy() },
    }
  }
  /// Its tree is new, or is moved onto the work integrated so far; a wrong scheduler leaves the tree of a package that was handed back.
  pure def started(t: Sched, p: str): Sched = {
    ...t,
    status: t.status.set(p, "running"),
    sees: if (WRONG == "handBackStale" and t.marks > 0) t.sees else t.sees.set(p, t.withStatus(Set("integrated")).exclude(t.empty)),
  }
  pure def integratedAll(t: Sched): Sched = {
    ...t,
    status: IDS.mapBy(p => if (t.status.get(p) == "finished") "integrated" else t.status.get(p)), phase: "look", wake: false,
  }
  /// Everything the scheduler does until it waits for the environment again.
  pure def settled(t: Sched): Sched =
    if (t.over() or (t.phase == "wait" and not(t.wake))) t
    else {
      val l = t.integratedAll().looked()
      l.withStatus(Set("chosen")).fold(l, (acc, p) => acc.started(p))
    }

  pure def fresh(edges: Set[(str, str)], overlaps: Set[(str, str)], width: int): Sched = {
    deps: IDS.mapBy(p => edges.filter(e => e._1 == p).map(e => e._2)),
    overlaps: overlaps, width: width,
    status: IDS.mapBy(_ => "pending"), sees: IDS.mapBy(_ => Set()), empty: Set(),
    phase: "look", stopRequested: false, halted: false, ended: false, atStop: Set(), newRuns: 0,
    look: NO_LOOK, added: Set(), late: Set(), marks: 0, wake: false,
  }
  /// A package that was widened while it ran is not integrated and needs nobody: it goes back and starts again.
  pure def finishedAs(t: Sched, p: str, how: str): Sched = {
    val wake = t.wake or WRONG != "sleepOnFailure" or how != "failed"
    if (t.late.contains(p) and WRONG != "forgetRunning") {
      ...t,
      status: t.status.set(p, "pending"), sees: t.sees.set(p, Set()), late: t.late.exclude(Set(p)), atStop: t.atStop.exclude(Set(p)),
      look: NO_LOOK, wake: wake,
    } else {
      ...t,
      status: t.status.set(p, if (how == "failed") "failed" else "finished"),
      empty: if (how == "empty") t.empty.union(Set(p)) else t.empty, late: t.late.exclude(Set(p)),
      look: NO_LOOK, wake: wake,
    }
  }
  pure def stopped(t: Sched): Sched = {
    ...t,
    stopRequested: true, atStop: IDS.filter(p => t.status.get(p) != "pending"), look: NO_LOOK, wake: t.wake or t.phase == "wait",
  }
  /// Any `wave mark`: it wakes a scheduler that waits; one that is about to look sees it anyway.
  pure def marked(t: Sched): Sched = {
    ...t,
    marks: t.marks + 1, phase: if (t.ended) "marked" else t.phase, look: NO_LOOK,
    wake: t.wake or (t.phase == "wait" and WRONG != "sleepOnMark"),
  }
  /// `wave mark --widen`: p now also owns a path of q. It is handed back at once, or when it ends if it runs.
  /// p waits from then on, so a stop that was requested holds it back too.
  pure def ownsMore(t: Sched, p: str, q: str): Sched = {
    val pair = if (RANK.get(p) > RANK.get(q)) (p, q) else (q, p)
    val m = { ...t.marked(), overlaps: t.overlaps.union(Set(pair)), added: Set(pair) }
    if (Set("chosen", "running").contains(t.status.get(p))) { ...m, late: Set(p) }
    else {
      ...m,
      status: t.status.set(p, "pending"), sees: t.sees.set(p, Set()), empty: t.empty.exclude(Set(p)), atStop: t.atStop.exclude(Set(p)),
    }
  }
  /// `wave mark --status ready`, `--recheck` or `--await`: p's work is in its tree and has to be verified. For the scheduler it is a start
  /// like any other; a wrong scheduler puts it in flight at once.
  pure def handedBack(t: Sched, p: str): Sched = {
    val m = t.marked()
    if (WRONG == "handBackAtOnce" and not(t.ended)) { ...m, status: t.status.set(p, "running"), atStop: t.atStop.union(Set(p)) }
    else { ...m, status: t.status.set(p, "pending"), sees: t.sees.set(p, t.sees.get(p).union(Set(p))), atStop: t.atStop.exclude(Set(p)) }
  }
  /// Widened once. The mark refuses a package that runs when the owner of the path is in flight too, and an integrated one.
  pure def canWiden(t: Sched, p: str, q: str): bool = and {
    p != q, not(t.overlap(p, q)), t.added == Set(), t.marks < 2, not(t.busy().contains(p) and t.busy().contains(q)),
  }
  pure val WIDENS = Set("pending", "chosen", "running", "finished", "failed")
  /// A new run after one that died, was stopped, or was over when a package was handed back. What was in flight goes back:
  /// to be verified when its tree holds changes, else to start anew. Then the scheduler integrates what is finished.
  pure def resumed(t: Sched): Sched = {
    val status = IDS.mapBy(p => if (Set("chosen", "running").contains(t.status.get(p))) "pending" else t.status.get(p))
    {
      ...t,
      status: status, sees: IDS.mapBy(p => if (status.get(p) == "pending") Set() else t.sees.get(p)),
      phase: "wait", wake: true, look: NO_LOOK, late: Set(),
      stopRequested: false, halted: false, ended: false, atStop: Set(), newRuns: if (t.phase == "marked") 2 else 1,
    }
  }

  // --- every interleaving -------------------------------------------------

  action init = {
    nondet edges = PAIRS.powerset().oneOf()
    nondet overlaps = PAIRS.powerset().oneOf()
    nondet width = 0.to(2).oneOf()
    s' = fresh(edges, overlaps, width)
  }
  action look = all { s.phase == "look", s' = s.looked() }
  action start = {
    nondet p = s.withStatus(Set("chosen")).oneOf()
    s' = s.started(p)
  }
  /// One package ended, so the scheduler wakes up and integrates everything that is finished.
  action integrate = all {
    s.phase == "wait",
    s.wake,
    s' = s.integratedAll(),
  }
  action finish = {
    nondet p = s.withStatus(Set("running")).oneOf()
    nondet how = Set("ok", "empty", "failed").oneOf()
    s' = s.finishedAs(p, how)
  }
  action stop = all { not(s.stopRequested), not(s.ended), s' = s.stopped() }
  action widen = {
    nondet p = s.withStatus(WIDENS).oneOf()
    nondet q = IDS.oneOf()
    all { s.canWiden(p, q), s' = s.ownsMore(p, q) }
  }
  /// A package can also be done by hand before its turn. Here that is no step: it was pending and still is (replayHandBack has it).
  action handBack = {
    nondet p = s.withStatus(Set("failed")).oneOf()
    all { s.marks < 2, s' = s.handedBack(p) }
  }
  /// Once.
  action resume = all { s.newRuns == 0, or { not(s.ended), s.halted, s.phase == "marked" }, s' = s.resumed() }
  action step = any { look, start, integrate, finish, stop, widen, handBack, resume }

  // --- one step of the environment with everything the scheduler does in answer: the runs that are replayed ---

  action replayInit = {
    nondet edges = PAIRS.powerset().oneOf()
    nondet overlaps = PAIRS.powerset().oneOf()
    nondet width = 0.to(2).oneOf()
    s' = fresh(edges, overlaps, width).settled()
  }
  action replayFinish = {
    nondet p = s.withStatus(Set("running")).oneOf()
    nondet how = Set("ok", "empty", "failed").oneOf()
    s' = s.finishedAs(p, how).settled()
  }
  action replayStop = all { not(s.stopRequested), not(s.ended), s' = s.stopped().settled() }
  action replayWiden = {
    nondet p = s.withStatus(WIDENS).oneOf()
    nondet q = IDS.oneOf()
    all { s.canWiden(p, q), s' = s.ownsMore(p, q).settled() }
  }
  action replayHandBack = {
    nondet p = s.withStatus(Set("pending", "failed")).oneOf()
    all { s.marks < 2, s' = s.handedBack(p).settled() }
  }
  action replayResume = all { s.newRuns == 0, s.ended, or { s.stopRequested, s.phase == "marked" }, s' = s.resumed().settled() }
  action replayStep = any { replayFinish, replayStop, replayWiden, replayHandBack, replayResume }

  // --- claims ----------------------------------------------------------------

  val HAS_TREE = Set("running", "finished", "integrated")
  val dependencyHeld = IDS.forall(p =>
    HAS_TREE.contains(s.status.get(p)) implies s.deps.get(p).forall(d => s.sees.get(p).contains(d) or s.empty.contains(d)))
  /// From the moment a widening adds it, an overlap counts like one of the plan: the two are never busy together,
  /// and once both have started, one of them started from the other's work. A package that still has to start again for it is not judged yet.
  val overlapHeld = PAIRS.forall(e => s.overlap(e._1, e._2) implies and {
    not(s.busy().contains(e._1) and s.busy().contains(e._2)),
    HAS_TREE.contains(s.status.get(e._1)) and HAS_TREE.contains(s.status.get(e._2)) implies or {
      s.sees.get(e._1).contains(e._2), s.sees.get(e._2).contains(e._1), s.empty.contains(e._1), s.empty.contains(e._2),
      s.late.contains(e._1), s.late.contains(e._2),
    },
  })
  val stopHeld = s.stopRequested implies IDS.forall(p => s.status.get(p) != "pending" implies s.atStop.contains(p))
  val widthHeld = s.width == 0 or s.busy().size() <= s.width
  val nothingLeftBehind = {
    def hopeless(p) = s.deps.get(p).exists(d => s.status.get(d) == "failed" or s.deps.get(d).exists(e => s.status.get(e) == "failed"))
    s.phase == "over" and not(s.stopRequested) implies IDS.forall(p => s.status.get(p) == "pending" implies hopeless(p))
  }
  /// While the scheduler sleeps, no package could start: none waits for something that has nothing to do with it.
  val nothingOverlooked = s.phase == "wait" and not(s.wake) and not(s.stopRequested) implies s.choice() == Set()
  /// Nothing was passed over for a package behind it in the order, unless it shares files with one that runs or goes first.
  val orderHeld = {
    val first = s.chain()
    def ahead(p, q) = first.get(p) > first.get(q) or (first.get(p) == first.get(q) and RANK.get(p) < RANK.get(q))
    s.look.could.exclude(s.look.chosen).forall(p => s.look.chosen.forall(q =>
      ahead(p, q) implies s.look.chosen.exists(r => ahead(r, p) and s.overlap(r, p))))
  }
  temporal everyRunEnds = and { look.weakFair(Set(s)), start.weakFair(Set(s)), integrate.weakFair(Set(s)), finish.weakFair(Set(s)) } implies eventually(always(s.ended))

  // --- situations the runs must have been in ---------------------------------

  observation dependencyWaited = s.phase == "wait" and IDS.exists(p => s.status.get(p) == "pending" and s.deps.get(p).exists(d => s.busy().contains(d)))
  /// One dependency is done, another is not.
  observation halfReady = IDS.exists(p => and {
    s.status.get(p) == "pending",
    s.deps.get(p).exists(d => s.status.get(d) == "integrated"),
    s.deps.get(p).exists(d => s.busy().contains(d)),
  })
  observation overlapWaited = s.phase == "wait" and IDS.exists(p => s.status.get(p) == "pending" and s.busy().exists(q => s.overlap(p, q)))
  /// At the last look p could have started, had no widening made it share a path with a package that ran.
  observation widened = s.phase == "wait" and IDS.exists(p => and {
    s.status.get(p) == "pending",
    s.deps.get(p).subseteq(s.withStatus(Set("integrated"))),
    s.look.busy.exists(q => s.overlap(p, q)),
    s.look.busy.union(s.look.chosen).forall(q => not(s.sharedBefore(p, q))),
    s.width == 0 or s.look.busy.union(s.look.chosen).size() < s.width,
  })
  /// p waits although everything it depends on is there.
  def ready(p) = and {
    s.phase == "wait", not(s.wake), s.status.get(p) == "pending", s.deps.get(p).subseteq(s.withStatus(Set("integrated"))),
  }
  /// A package that runs has been widened and will go back.
  observation widenedRunning = s.late.intersect(s.withStatus(Set("running"))) != Set()
  /// A run was over, a package was widened, and in the new run it waits for the owner of the path.
  observation widenedBetween = s.newRuns == 2 and IDS.exists(p => ready(p) and s.busy().exists(q => s.overlap(p, q) and not(s.sharedBefore(p, q))))
  /// A package that has been handed back with its work waits for the owner of a path they share.
  observation handedBackWaits = IDS.exists(p => ready(p) and s.sees.get(p).contains(p) and s.busy().exists(q => s.overlap(p, q)))
  observation widthWaited = s.phase == "wait" and s.width > 0 and s.busy().size() == s.width and IDS.exists(p => s.couldStart(p))
  observation stoppedMidRun = s.stopRequested and s.busy() != Set()
  /// The stop kept something from starting while other packages still ran.
  observation stopHeldBack = s.halted and s.busy() != Set()
  observation startedAgain = s.newRuns > 0 and s.withStatus(Set("integrated")) != Set()
  observation dependencyFailed = IDS.exists(p => s.status.get(p) == "pending" and s.deps.get(p).exists(d => s.status.get(d) == "failed"))
  observation changedNothing = IDS.exists(p => HAS_TREE.contains(s.status.get(p)) and s.deps.get(p).exists(d => s.empty.contains(d)))
  observation parallel = s.withStatus(Set("running")).size() >= 2
}

module sched { import scheduler(WRONG = "").* }
module ignoreDependency { import scheduler(WRONG = "ignoreDependency").* }
module startOnFinish { import scheduler(WRONG = "startOnFinish").* }
module ignoreOverlap { import scheduler(WRONG = "ignoreOverlap").* }
module releaseOnFinish { import scheduler(WRONG = "releaseOnFinish").* }
module ignoreStop { import scheduler(WRONG = "ignoreStop").* }
module ignoreWidth { import scheduler(WRONG = "ignoreWidth").* }
module strandDependent { import scheduler(WRONG = "strandDependent").* }
module wrongOrder { import scheduler(WRONG = "wrongOrder").* }
module sleepOnFailure { import scheduler(WRONG = "sleepOnFailure").* }
module widenLate { import scheduler(WRONG = "widenLate").* }
module handBackAtOnce { import scheduler(WRONG = "handBackAtOnce").* }
module handBackStale { import scheduler(WRONG = "handBackStale").* }
module forgetRunning { import scheduler(WRONG = "forgetRunning").* }
module sleepOnMark { import scheduler(WRONG = "sleepOnMark").* }
