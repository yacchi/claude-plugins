# Authoring reference (orchestra `run`)


Load this file when you are actually setting up a run and hit one of: parallel file-mutation safety, `agentType` resolution, per-task latency, prompt density, or the no-Workflow fallback shape.

Every worker preamble must say: never search outside the working tree. Do not run `find /` or start a glob from `/`; the watchdog will kill that runaway traversal.

## 1. Workflow template notes (`SKILL.md` §5)

**Parallel-with-integration is the default.** `pipeline()` and `parallel()` run their file-changing workers concurrently. For same-tree runs, assign disjoint file ownership up front — pin each worker's target files in its prompt and fix shared contracts/types in the prompts too. When ownership genuinely overlaps, give each worker an orchestra tree (`agent-exec dispatch --isolate always --task <id>`) and have the supervisor integrate afterward with the command below; an `agent()` worker that ran with `isolation: 'worktree'` sits in a Claude Code tree (`worktree-*`) that `isolate integrate` cannot reach — land its result at run end with `agent-exec isolate land --path <worktree> -m "<subject>"` (only on the user's request under `isolation.land: ask`), never by merging its branch.

```text
agent-exec isolate integrate --tasks <a,b,c> [--repo <path>] [--into <id>] [--uncommitted include|ignore] [--json|--text]
```

`--into` names an integration tree of the session's request, cut from its assembly; `--onto` is gone.

`--tasks` is required and takes comma-separated orchestra task IDs in the order to integrate. Same-file edits are not a reason to serialize. The only legitimate reason to serialize is a real dependency in which a later task must consume an earlier task's output or state. Disjoint ownership protects workers from each other; isolation protects the user's uncommitted work.

**The relay runs one command per hop; the script does the waiting.** A command that takes minutes reads to a relay as something to background and poll, and a relay told to poll on its own returned on the first `detached`, copied the worker's long answer instead of the JSON, or summarized it in prose — `JSON.parse` failed and finished work was reported as failed or still running. So `dispatchClass` never asks for that: the start hop's `--detach` returns at once, each wait hop is one `dispatch wait --summary` call that blocks under the relay's Bash limit and returns one short JSON line, and the `while` around them lives in the script (`awaitDispatch`, `workflows/pipeline.js`). A garbled reply is retried as another wait hop — `wait` is idempotent — never as a re-dispatch. If a run still ends in `RelayFailureError`, resume waiting on `err.token`, then check the worktree (`agent-exec isolate diff --task <id> --names-only`) before re-dispatching: the work is usually already there, and `runTask` with `task.preimplementedPath` starts at the review instead of paying for the implementation twice (`references/programme.md` §3 does exactly this).

**On `agentType`:** this plugin ships `agents/orchestra-light.md`, `-deep.md`, `-review.md`, `-relay.md` and `-delegate.md`, and their plugin-scoped names (`orchestra:orchestra-light`, ...) resolve as `agent()`'s `agentType` — `relayHop()` relies on `orchestra:orchestra-relay`. They matter on `dispatchClass`'s fallback branch (`status: 'delegate'` with no `agent_type`, i.e. Claude was the routed candidate) and when writing the express lane / §8 fallback by hand. If one is missing from the available-subagents list, fall back to explicit `model: 'haiku'` / `'opus'` / `'sonnet'`. Either way, rule #4 stands: exactly one of `model` or `agentType` is always explicit — `dispatchClass`'s own branches already guarantee this on the routed path. The `standard` class has no dedicated Claude agent definition — its Claude-side fallback is `model: 'haiku'` inline.

For tasks with modest design latitude, call `dispatchClass('standard', workerPromptFile, opts)` instead of `'light'` — same helper (`workflows/pipeline.js`); `agent-exec route --class standard` resolves it (Claude Haiku first, then pi `openai-codex/gpt-5.6-luna`/high). For tasks with real design latitude, route the work stage to `orchestra-deep` (Opus) instead: `dispatchClass('deep', workerPromptFile, opts)`, or, on the fallback branch, `agentType: 'orchestra:orchestra-deep'` / `model: 'opus'` directly.

## 2. Shortening the critical path

### 5.1 Shorten the per-task critical path: author the checks early

`pipeline()` already runs tasks concurrently, so the latency you feel is not "tasks aren't parallel". It is (a) the **sequential work → gate → review chain inside a single task**, and (b) **barriers that serialize work with no real dependency** (§5.2). This subsection cuts (a).

What is authored early is the **property**, its judge or model, and its PBT. They are written in planning's verify-and-freeze stage, from the spec and not from the implementation. They are written **once**: the spec does not change across retries, only the implementation does. The gate runs the verification command each round, and the review is one judgement pass over what no machine can check.

### 5.2 Never serialize independent work behind a barrier

The most common reason an orchestration "feels sequential" is a barrier — a `parallel()` between phases, or an `await` — placed where there is no real dependency. The runtime does not add these; the instructor does, by writing phase-by-phase code. Guard against it:

- **Default to `pipeline()`, not phase-by-phase `parallel()`, and integrate rather than serialize overlap.** Writing `const impls = await parallel(tasks.map(work)); const revs = await parallel(impls.map(verify))` forces *every* implementation to finish before *any* verify starts — the single slowest task stalls all reviews. `pipeline(tasks, runTask)` lets each task's verify start the instant *its own* work is done. A barrier between stages is justified ONLY when a later stage has a real dependency on earlier output, such as a global early-exit (`0 findings → skip`) or a synthesis that literally reads every task. Same-file edits are integrated after parallel isolated work; they do not justify serialization.
- **A "final review" is per-task unless it truly reads all tasks.** If a final check only re-validates task A, it belongs *inside* task A's pipeline chain, not in a global barrier that runs after every task finishes. Reserve a single whole-set barrier for a real cross-task synthesis, and scope it to the minimal set of tasks it actually consumes — not "all of them" by reflex.
- **Independent review passes run concurrently, not one after another.** When a task gets both a Claude `review` and an `independent-review` (§9 — a different provider's eyes), the two share no dependency. Dispatch them together — `await parallel([() => claudeReview(...), () => independentReview(...)])` — and merge the two verdicts, rather than `await`-ing one and then the other.

### 5.3 The size gate: split the long pole before dispatch

`pipeline()`/`parallel()` run at most `min(16, cores − 2)` agents at once, but the run's wall clock is its longest single chain. In 7 measured runs the longest task was 89-100% of the wall clock in 5 of them (Opus deep workers, 310-1898 s), only 1-4 of 16 slots were ever used, and in 3 runs the last task ran alone for 50-76% of the run. Splitting that long pole into 2-3 tasks by file ownership would have cut those runs by 48-64%. Per-task fixed overhead on its own chain is ~45-65 s (relay ~16 s, spawn 2-3 s, smallest review 21-47 s) and does not add across parallel tasks, so the target is **120-300 s of worker time per task**.

This is a mechanism, not advice: `sizeGate()` in `workflows/pipeline.js` runs before any dispatch and checks every task's `files_owned` (non-empty array of repo-relative paths, test files included, trailing `/` = directory prefix) and `est_seconds` (integer). Missing `files_owned`, `est_seconds`, `verification` or `reviewBrief`, `est_seconds > 300`, or more than 3 owned paths (`agent-exec wave lint`'s threshold) is a violation, and **any** violation makes the script return `{sizeGate: 'failed', violations: [{id, problems, hint}]}` with nothing dispatched — a failed script costs seconds, a long pole costs the run. The bounded escape hatch is `allowLarge: '<reason>'`: it waives the size checks for that task, is logged, and is echoed in that task's result so the waiver stays visible. `allowLarge` waives the size checks only: `verification` and `reviewBrief` are required, and `allowLarge` does not waive them.

Splitting helps *only* where file ownership is genuinely disjoint — a split that introduces a cross-task dependency just re-adds the barrier §5.2 told you to avoid. If a task cannot be split that way, say so in `allowLarge`.

### 5.4 The gate: a FAIL that needs no reviewer

After each work round that returns normally (not `ESCALATE`, `NEEDS-PERMISSION` or `RUNAWAY`), the round runs one gate:

```text
agent-exec gate --task ID --owned PATH[,PATH...] [--frozen PATH[,PATH...]] [--run CMD]
```

It prints one JSON line with `status` `pass`, `fail`, `error` or `running`, and findings `{id, family, case, expected, actual, cites}`. A trailing `/` on a path is a directory.

- `ownership` (a path changed outside `files_owned`) and `frozen` (a frozen file changed) are all reported. They stop the gate before any command runs.
- `verification` (the task's command failed) runs the exact command given in the task's tree. It names the touched packages' tests, never the full suite.
- `checks` (a configured check failed that did not fail at the tree's baseline) compares each check with the tree's baseline.

A red gate runs no review. Its findings go to the implementer as the correction packet, and no review is used up. A task gets at most 3 red gates; the third returns `needsInstructor`. The same family red twice running bumps the class. A gate error or an unreadable reply gets one more try, then `needsInstructor` with "gate could not run: <reason>". Never a review without a green gate.

The gate never resets, cleans or marks the tree collected. It replaces the ownership pre-check.

## 3. Prompt density (`SKILL.md` §6)


### 6.1 Prompt density: compress the scaffolding, never the spec

Worker and verifier prompts are read by cheap models, not humans. They owe nothing to readability, politeness, or a target language — write them terse, imperative, and in **English** (more token-efficient than Japanese for the same content, and the workers need no Japanese). Drop honorifics, hedges, and prose transitions; nominal/telegraphic style is fine. This trims the instructor's authoring output and the worker's input at essentially no risk.

**But this applies only to the scaffolding — never to the contract itself.** The token-compression techniques that circulate for chat replies (caveman/genshijin-style particle-dropping, "essence only") are an *output*-compression trick, and their own authors report the catch: on complex tasks completeness drops and internal thinking tokens balloon (+200–400%), erasing most of the nominal saving. A worker's job *is* the complex-task case, so:

- **Do NOT compress the spec.** The `formatBytes(1048575) → "1 MiB"` boundary example (requirement 1 above) cannot lose a character without losing meaning, and the one example you delete to save tokens is exactly where §7's rounding-carry class of bug hides. Enumerated I/O examples, boundary values, and the verification command are compression-exempt.
- **Reduce variance with structure, not with prose compression.** Terse natural language is *more* ambiguous, not less. When you want to pin down behaviour and kill wording drift, reach for tables, enumerated example rows, and the response `schema` — structure removes ambiguity; dropping particles adds it.
- **Do NOT compress worker/verifier *output*.** It is already lean: the verdict is forced into `VERDICT_SCHEMA` JSON, with each finding's `cites`, and code/log/diff pasting is already forbidden (§6-3). The review's output is findings with citations in `VERDICT_SCHEMA`; it authors no tests. Light-class workers (Claude Haiku first, pi Luna/medium as fallback) think little at their cheapest effort setting, so the thinking-inflation risk is low there.

Rule of thumb: **strip everything a human would want and a machine does not; keep every concrete fact the worker must reproduce exactly.**

### 6.2 Never rely on "asc"/"desc" for a semantic order

When a spec defines a sort or ranking over a domain ordering (priority, severity, status), do not say "ascending"/"descending" or `order=asc|desc` and leave the reader to infer which end is which. Enumerate the expected order with a concrete example instead: `sort=priority&order=asc` returns `low, medium, high`; `order=desc` returns `high, medium, low`. In the 2026-10-08 re-bench every model that scored 36/38 read `asc` as "most urgent first" and failed exactly those two checks — Claude Haiku 5.5 did so in all 10 of its runs across four harnesses — while gpt-5.6-luna, gpt-6.1-sol and MAI-Code passed the same wording. This matters most for light-class work, which now goes to Claude Haiku first (`poc-findings.md` §11).

## 4. Findings proven by the PoC



From the measured PoC of July 2026 (3 tasks in parallel, 8 agents, 4 min 23 s, 246k total subagent tokens; the reviewer then wrote its own tests):

- **4 `light`-class (Haiku) implementations**: 9,638 output tokens total. **4 Sonnet `review` passes**: 19,135 output tokens total. Review passes consume roughly 2x the implementation's output tokens — the main cost is authoring adversarial tests.
- **The instructor consumed zero tokens during execution.** What came back to the instructor was ~2KB of structured JSON.
- **Review value, demonstrated (formatBytes task):** all 11 of the implementation's self-written tests passed, but they didn't cover boundary values. In that PoC, the review pass's added adversarial test caught a rounding-carry bug (`1048575` → returned `"1024 KiB"`; correct is `"1 MiB"`). One feedback-driven retry fixed it and passed.

That 2x buys defect detection, not permanent test assets: the PoC reviewer's value was the finding, not the file. Observed in July 2026: a 3-task run landed 1,050 test lines for 340 implementation lines, and 134 of them were deletable with every suite still green.

Conclusion (July 2026): adversarial review cost ~2x tokens and caught bugs that the implementation's self-attested tests structurally cannot. The rounding-carry bug the reviewer caught then is now the job of a property or a contract test, written from the spec before round 1. A package that declares `existing_checks` has no such net. Skip review only for tasks whose review procedure is completely self-evident and low-risk.

## 5. Fallback (environments without the Workflow tool)



Where Dynamic Workflows are unavailable or disabled, fall back to a 3-level nesting: launch the `orchestra-delegate` subagent (Sonnet) via the Agent tool:

```
Instructor (Fable/Opus)
  └─ Agent tool: launch orchestra-delegate (no model needed - pinned to sonnet in its own frontmatter)
       └─ orchestra-delegate itself dispatches each round detached (`dispatch prepare` → `--detach` → `dispatch wait` hops)
            (no relay needed - it already has Bash) - whatever route resolves (Claude Haiku first, pi as fallback); orchestra-light/haiku
            only on that call's own "delegate" fallback, never launched directly
       └─ orchestra-delegate runs `agent-exec gate` after each round; a red gate goes back to the implementer without a review
       └─ only on a green gate, orchestra-delegate internally launches orchestra-review (sonnet) via the Agent tool
       └─ on FAIL, orchestra-delegate re-dispatches a self-contained correction packet
            to a FRESH worker and runs one incremental re-gate (cap: 2 gates, §11)
  └─ instructor receives only the structured verdict from orchestra-delegate
```

Two gates without a pass, a re-gate reporting `new_family`, or an `ESCALATE` at `deep` all come back as `needsInstructor` — a request for re-analysis, not a request for more rounds. Answering it by telling the delegate to try again is exactly the loop §11.2 exists to break.

Across those instructor-driven rounds, do not spawn a fresh `orchestra-delegate` each time — resume the same instance with `SendMessage` so it keeps its context (previous failures, approaches already tried) without re-explanation. This is the supervisor-level exception to §11.3's "fresh invocation" rule, which governs the *implementation* worker: the delegate's accumulated context is the thing of value, whereas the failed worker's is a liability.
