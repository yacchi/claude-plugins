# Wave scheduler verification

This directory holds the pilot of the spec verification stage. The pilot checks the wave scheduler.
The scheduler is `internal/wave/plan/sched.go`, and `loop.go`, `handback.go` and `revert.go` in `internal/wave/runner`.

## 1. What is checked

The properties are below. Each one is established by one or more checks.

| Property | Checks |
|---|---|
| P1 dependency: a package starts only from a tree that holds the work of every package it depends on, and does not stay integrated when that work is reverted | model, any-size, replay, judge |
| P2 overlap: two packages that own a common path never run together, and the later one starts from the earlier one's work. This also holds for a package that is handed back with its work done | model, any-size, replay, judge (see below) |
| P3 ownership: whenever a path belongs to two packages, `plan.Overlaps` says they overlap | overlap |
| P4 stop: after a stop request nothing starts that was not already chosen | model, any-size, replay, judge |
| P5 width: never more than max_in_flight packages run | model, replay, judge |
| P6 progress: every run ends, and one that was not stopped leaves behind only packages whose dependency failed. While the scheduler sleeps, no package could start | model, replay |
| P7 order: among packages that may start, the longest chain of dependents goes first, then plan order | model, replay |

Not every check of P2 sees all of it. A path that `wave mark --widen` adds counts from the next choice on, and only
the model and the replay check that. The same goes for what a revert does to P1 and P2. The judge follows a run up to
the first hand-back.

Each check is one kind of means. The table below says what each one does and what it cannot see.

| check | means and tool | why this means | cannot see |
|---|---|---|---|
| model | model-check; Quint with TLC (`model/sched.qnt`, twin `model/model.py`) | it states facts about every order of starts, finishes, stops, hand-backs, widenings and new runs. Only a model checker can say "in the end" (P6). | plans of more than three packages; a second widening in one plan; more than two hand-backs; a hand-back of a package that runs, unless it widens it; a second revert, or a mark after one; the code |
| any-size | solver; Z3 (`model/any-size.smt2`, twin `model/any_size.py`) | no single step breaks P1, P2 or P4 because of the number of packages. The solver lifts the bound of three. P5 is a count, and this check adds nothing to it. | the order of events; progress; a widening, because the ownership is fixed (a hand-back is a step); a revert; the code |
| replay | replay; `TestSchedulerReplay` over `model/runs.jsonl` | the code does what the checked model does. It alone sees a start that should have happened and did not (P6), and the order (P7). | races, because it waits after every step until the scheduler rests; a session that is awaited (`--await`), which the tests of the runner cover; runs that nobody made |
| judge | judge; a Lean-proved referee (`lean/`) asked about real runs, `TestSchedulerJudge` | runs of up to five packages with real timing, where many orders are right. The proof earns its place for P2 (every path) and P4 (a rule about an earlier moment). P1 and P5 come along. | a start that should have happened and did not; the order; anything after a hand-back or after a widening of a package that had started, because it judges one fixed plan and one start per package; cases that nobody drew |
| overlap | pbt; rapid, `TestOverlapCoversEveryCommonPath` | a pure function and a slow, plain second answer are enough. No formal tool is needed. | everything except the overlap rule |

A pass shows nothing about a situation that the check never looked at. We call such a situation a reach class.
While the pilot was planned, two seeded defects got past the first versions of the checks. The generator
hardly ever nested paths, and no run had a stop that held anything back. Each gap became a reach class.

A widening was a third gap. The scheduler chose by the ownership from before the mark, so a widened package
could start beside the owner of its new path. The model fixed the ownership at the start, so no check could see it.
It is now a step of the model, the broken variant `widenLate` and the reach class `widened`.

Hand-backs were a fourth gap. `wave mark --status ready`, `--recheck` and `--await` put a package in flight at once,
in its old tree, whoever owned its paths at that moment. The rules are now these:

- A package that is handed back waits like one that starts: for its dependencies, for the owners of its paths, for a
  free place and for no stop. Its tree is then moved onto the integrated work, and it is verified there. The tree of an
  awaited session is moved when the session has answered. The package keeps its files from the choice on, so nothing
  that shares a path with it can be integrated in between, and for the model it is the same start.
- A package that is widened while it runs starts again when its job ends, because its worker does not know the path.
  `wave mark` refuses this when another package that runs owns the path. The model has the same guard, `mayRefuse`.
- Model and code mean the same by "runs": from the choice until the work is integrated or the package is given back. The
  model calls it `busy`. The code writes it into state.json as `job`, the pid of the run, in the same change as the
  choice. A package that was handed back and waits does not run, although its status says `verifying`. A package that a
  mark set to `pending` while its worker is at work still runs.
- A mark or a stop wakes the scheduler. Without a mark, a stop or the end of a job it does not look again, neither in
  the code nor in the model. The code notices a mark within a second. The model has no clock, so there the wake-up
  only comes at some later moment.
- A package can be widened when no run is live. The next run goes by the new ownership.

The broken variants are `handBackAtOnce`, `handBackStale`, `forgetRunning` and `sleepOnMark`. The reach classes are
`handedBackWaits`, `widenedRunning`, `widenedBetween`, `widenedOntoHandedBack` (allowed, because the owner only waits) and
`refusedThenWidened` (one widening refused, a later one allowed).

A revert was a fifth gap. In gated mode a red `--full` reverts the package it blames. Packages that had started from
that package's work went on, and stayed integrated without it. Now everything that depends on a reverted package goes
back with it, directly or not: what is done has its commit reverted and is verified again on top of the redone work, and
what runs starts again when its job ends. A package that only shares a path with the reverted one keeps its work: the
reverted one starts again later, from a tree that holds it. The claim is `dependencyKept`, the broken variant
`keepDependents` and the reach class `builtOnReverted`. In the replay `--full` really turns red and git really reverts.

## 2. Running it

Run every command in this section from `plugins/orchestra/tools/agentexec`.

- `agent-exec plan verify --plan verify/wave-scheduler/plan.json --repo .` runs every check.
  It takes about 20 minutes, most of it for `model`. While the answer says `"status":"running"`, run the same command again.
- To run one check, add `--check model`. The other names are `any-size`, `replay`, `judge` and `overlap`.
- An installed `agent-exec` that is older than this stage has no `plan verify`. In that case, use
  `go run ./cmd/agent-exec` in its place.
- `replay` and `judge` use the runs that `model` makes, so `model` must pass first.

The tools are needed as follows. Download sizes are for macOS on arm64.

| check | tool | size |
|---|---|---|
| model | Quint 0.35.1, and `node` on PATH | 270 MB |
| any-size | Z3 5.5.0 | 47 MB |
| judge | Lean 4.37.0 | 974 MB (3.5 GB unpacked) |
| replay, overlap | none | none |

Install a tool with `agent-exec tools install quint`, `z3` or `lean`.
If a tool is missing, the check answers `tool-missing` with exit code 4 and prints the install command.
No weaker check takes its place.

A plain `go test ./internal/wave/runner -run '^TestScheduler|^TestOverlapCovers'` runs a few cases.
Without Lean, the judge test is skipped. With `ORCHESTRA_VERIFY` set, the test runs everything,
and a missing Lean makes the test fail.

## 3. Changing the scheduler

Change the model first: `sched.qnt` and `model.py`. Then verify the model, and only then change the code.
If the code rejects a run, the code has a defect or the model is wrong. Do not weaken the comparison to make it pass.

When the model changes, `plan verify --check model` writes new runs under
`verify/wave-scheduler/frozen/<repository path of runs.jsonl>`. Do the following:

1. Move that file over `model/runs.jsonl`.
2. Remove the empty `frozen/` directory.
3. Run the `model` check again. It must now find the runs equal.

Then run the other checks.

Each run makes a new scratch tree from the current content of the repository, uncommitted work included, and removes it
afterwards. The pass of a check with a `run` command counts only for that content: after any change to the code, run
`plan verify` again and those checks run again. A check with only a tool runs again when one of its listed files changes.

## 4. Comparing with the old method

The comparison seeds twelve changes into the scheduler. It then asks which method finds them.
Run all commands from `verify/wave-scheduler`. `DIR` is a directory outside the repository.
Run the commands in this order.

1. Machine arms (tests, replay, judge, overlap):
   `node compare/machine.mjs --out DIR`
2. Make one worktree per seed:
   `node compare/machine.mjs --prepare --out DIR`
   It prints `[{"id":"case-01","path":...}, ...]`.
3. For each review arm, run `review-old` first, then `review-new`.
   - Save the reviewer file of each arm once. An installed plugin may hold another version, so neither arm uses it:
     `git show 98752a7:plugins/orchestra/agents/orchestra-review.md > DIR/review-old.md`
     `git show HEAD:plugins/orchestra/agents/orchestra-review.md > DIR/review-new.md`
   - Start the arm: `node compare/arm.mjs start --arm review-old --out DIR --session ID`.
     `ID` is the Claude Code session that runs the Workflow.
   - Run the Workflow `compare/review.js` with the args
     `{"arm":"review-old","agentFile":"DIR/review-old.md","cases":[...]}`.
     `cases` is what `--prepare` printed. `review-new` gets `DIR/review-new.md`.
     Save what the Workflow returns to a file `FILE`.
   - Stop the arm: `node compare/arm.mjs stop --arm review-old --out DIR --session ID --result FILE`.
   - For each line the stop prints as undecided, record the judgement:
     `node compare/arm.mjs judge --out DIR --arm review-old --defect D01 --found true` (or `false`).
   - Before the second arm starts, clean the trees so that it does not see what the first reviewer wrote:
     `node compare/machine.mjs --clean --out DIR`, then `--prepare` again. Use the new `cases`.
4. Make the report: `node compare/report.mjs --out DIR > report.md`.
   Add `--wave STATE.json`, with the wave's state file, to get the effort per means.
5. Clean up: `node compare/machine.mjs --clean --out DIR`.

Today's method is tests plus review-old. The new method is tests, replay, judge, overlap and review-new.
A finding from a review arm counts only when its note names what the seed changed. The instructor decides that.

## 5. Can past waves be judged from events.jsonl?

Only in part.

- The `dispatch-start` and `integrated` events give P1 and P2, as the scheduler reports them itself.
  They do so only for the plan as it is now. Widened files and fix-up packages live in
  `plan-overrides.json` and `fixups.json`, so the events alone do not show the full plan.
- The `stop` event is the moment the scheduler noticed the stop, not the moment the stop was requested.
  So P4 cannot be judged from events.
- The tree that a package started from is not recorded. So P1 and P2 cannot be checked against the actual tree.
