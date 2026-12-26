# Wave scheduler verification

This directory holds the pilot of the spec verification stage. The pilot checks the wave scheduler.
The scheduler is `internal/wave/plan/sched.go` and `internal/wave/runner/loop.go`.

## 1. What is checked

The properties are below. Each one is established by one or more checks.

| Property | Checks |
|---|---|
| P1 dependency: a package starts only from a tree that holds the work of every package it depends on | model, any-size, replay, judge |
| P2 overlap: two packages that own a common path never run together, and the later one starts from the earlier one's work | model, any-size, replay, judge |
| P3 ownership: whenever a path belongs to two packages, `plan.Overlaps` says they overlap | overlap |
| P4 stop: after a stop request nothing starts that was not already chosen | model, any-size, replay, judge |
| P5 width: never more than max_in_flight packages run | model, replay, judge |
| P6 progress: every run ends, and one that was not stopped leaves behind only packages whose dependency failed | model, replay |
| P7 order: among packages that may start, the longest chain of dependents goes first, then plan order | model, replay |

Each check is one kind of means. The table below says what each one does and what it cannot see.

| check | means and tool | why this means | cannot see |
|---|---|---|---|
| model | model-check; Quint with TLC (`model/sched.qnt`, twin `model/model.py`) | it states facts about every order of starts, finishes, stops and new runs. Only a model checker can say "in the end" (P6). | plans of more than three packages; the code |
| any-size | solver; Z3 (`model/any-size.smt2`, twin `model/any_size.py`) | no single step breaks P1, P2 or P4 because of the number of packages. The solver lifts the bound of three. P5 is a count, and this check adds nothing to it. | the order of events; progress; the code |
| replay | replay; `TestSchedulerReplay` over `model/runs.jsonl` | the code does what the checked model does. It alone sees a start that should have happened and did not (P6), and the order (P7). | races, because it waits after every step; runs that nobody made |
| judge | judge; a Lean-proved referee (`lean/`) asked about real runs, `TestSchedulerJudge` | runs of up to five packages with real timing, where many orders are right. The proof earns its place for P2 (every path) and P4 (a rule about an earlier moment). P1 and P5 come along. | a start that should have happened and did not; the order; cases that nobody drew |
| overlap | pbt; rapid, `TestOverlapCoversEveryCommonPath` | a pure function and a slow, plain second answer are enough. No formal tool is needed. | everything except the overlap rule |

A pass shows nothing about a situation that the check never looked at. We call such a situation a reach class.
While the pilot was planned, two seeded defects got past the first versions of the checks. The generator
hardly ever nested paths, and no run had a stop that held anything back. Each gap became a reach class.

## 2. Running it

Run every command in this section from `plugins/orchestra/tools/agentexec`.

- `agent-exec plan verify --plan verify/wave-scheduler/plan.json --repo .` runs every check.
  It takes several minutes. While the answer says `"status":"running"`, run the same command again.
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
