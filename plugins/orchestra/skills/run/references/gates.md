# Gate discipline — rationale (orchestra `run`)

Long form behind `SKILL.md` §11. Load it when a gate rule is actually biting: a rejection looks out of scope, rounds keep closing one sibling at a time, or you are deciding whether a third round is worth it.

The short version of why any of this exists: **a round is a full worker + review cycle, and it is the unit you actually pay in.** Every rule here converts "spend another round" into "spend a better round."

## 1. Why a rejection needs a citation

The most expensive reviewer is not the one that misses a bug — it is the one that invents requirements. An adversarial reviewer told to "trust nothing" and given no boundary will find something on every pass, because there is always a stricter tolerance, a more defensive check, a nicer API. Each of those costs a full round, and the task still ends up marked failed.

So `cites` is a required field: it names the policy, threat assumption, budget or the user's words that the work violates, or it is not a finding. An enumerated example in the spec, or an explicit instructor decision, counts as a citation too. Genuine improvements outside the contract go to `optional_hardening`, which is reported and never blocks a pass — you decide later, out of band, whether to spend a round on any of them.

The rule cuts both ways. A supervisor inference about casing, normalization, inheritance, or compatibility does not become a product requirement because you wrote it into a correction packet mid-run. If you decide the contract really should be stricter, amend the contract explicitly and say so — don't smuggle it in as a correction.

**A FAIL with no findings is not a FAIL, it is a dropped round.** Reviewers routinely narrate a real, well-analysed defect into `summary` and leave `feedback` empty — the schema declares the field but cannot force a model to use it. The correction packet then interpolates `undefined`, and the next worker's only correct move is `ESCALATE`, which costs a full round and returns nothing. So guard on `feedback.length` before building any packet, and tell reviewers explicitly to put findings in the array field rather than in the prose. When the guard fires, the summary usually still holds the whole finding: re-derive it yourself and re-dispatch, rather than paying for another blind pass.

**The gate's own FAIL obeys the same rule.** `agent-exec gate` (`SKILL.md` §7) fails a round without a reviewer when the worker changed a path outside `files_owned` or a frozen file, or when the task's verification command or a configured check fails. Each finding names the rule it breaks and the path or command, so it is as citable as any reviewer's. A red gate uses up a red, not a review: the round goes back to the implementer as the correction packet, and the first review after it is the full one, not a re-gate.

**Reviewer-side corollary:** a reviewer must never repair what it found. `orchestra-review` writes nothing in an after-implementation review; in freeze mode its only write is the freeze verdict file. A reviewer that patches the implementation — or quietly adds the missing assertion to a test — destroys the only independent signal the pipeline has, and the next gate is then checking its own work.

## 2. Why findings carry a defect family

Findings come in two sets of families. The gate's families name the machine check that failed: `ownership` (a path changed outside `files_owned`), `frozen` (a frozen file changed), `verification` (the task's command failed) and `checks` (a configured check failed that did not fail at the tree's baseline). The review's families name the kind of rule the work breaks: `intent` (the user's request, constraint or decision), `security` (the threat assumption or trust boundary), `cost` (the budget, quota or measured cost), `policy` (the repository or user rule) and `formalization` (freeze mode only: the property text that its formal statement, model or generator does not say). A review finding must carry a `cites` that names its rule; a finding without its citation is not a finding. Defect kinds such as rounding or carry, boundary off-by-one, normalization and ordering are now the job of properties and tests, not of the reviewer.

Defects arrive in families because they come from a single mistaken assumption applied at several call sites. Report one instance and you get one fix; the sibling surfaces next round, and the round after that. That is the actual mechanism behind "the pipeline is slow" — three rounds spent on three instances of one misunderstanding.

So a finding reports its siblings together: the reviewer names every site in scope that breaks the same rule, and a gate finding lists each failing case its check reports. One round closes the class. When a whole phase turns out to contain several independently testable families (say, storage + one external action + recovery + UI), that is a sign the phase should have been decomposed into sequential accepted units rather than handed to one worker.

## 3. Why gate 2 is incremental, and why `new_family` stops the loop

A second full specification audit re-reads everything the first one already accepted, re-derives the same conclusions, and costs about what the first gate cost — to check a handful of small corrections. So the corrected tree first passes `agent-exec gate` again. The re-gate then gets the previous verdict, the closed finding ids and the changed paths, and inspects only those plus regressions those specific corrections could cause. Six shell invocations, first line `VERDICT: PASS|FAIL`. `regatePrompt()` in `workflows/pipeline.js` builds it.

The interesting case is when the re-gate finds a defect family that predates the correction. That is not "one more bug" — it is evidence that the **first review's sweep was wrong**. Another automatic round would re-run the same under-sweeping review and surface the next sibling of that family, and the one after that. So the loop stops and returns `needsInstructor`. Your move is to re-analyze: audit the family yourself or via a targeted worker, widen the contract or the verification, and re-enter — not to re-issue the same round.

**When a third round *is* right:** the finding is a genuinely new, single, cited defect that the corrections introduced, the family is already swept, and the fix is mechanical. That is a judgment call, which is exactly why the loop hands it to you instead of spending it automatically.

## 4. Escalation: on signal, and ahead of risk

The size gate (`SKILL.md` §7) sits before all of this: it keeps any single packet to 120-300 s and at most 3 owned paths, so a task that would need a class bump for sheer size is split before it is dispatched rather than escalated after it stalls.

Workers report `ESCALATE` rather than guessing when the packet doesn't settle a needed decision, the required change crosses their assigned file ownership, or a failing test can't be explained by code they own. That bumps `light` → `standard` → `deep` **without consuming a gate**, because a mis-sized packet is not a defect — you gave a mechanical worker a design problem, and it correctly declined. A defect family that fails twice bumps the class for the same reason.

Going the other direction is cheaper still: route authentication, authorization, session lifecycle, concurrency, recovery, and security-boundary work at `standard`/`deep` **from the first round**. Letting a light-class worker fail on those spends a full round to learn something the contract already told you. Conversely, a rejected security phase is not a reason to send every subsequent mechanical correction to the top tier — decompose until the remaining unit is mechanical again.

Escalating the class never authorizes expanding scope. A `deep` worker on an escalated packet still owns exactly the files the packet named.

## 5. Why corrections resume the executor's session only while it is short

A fresh worker avoids anchoring on the reasoning that produced the defect, which matters for a genuinely fresh *reasoning* re-start. An executor's per-task session (pi, via `agent-exec`'s per-task session store) is different: resuming it hands the same worker precise findings instead of the whole contract again, and the anchoring cost is small next to re-sending everything it already has.

So `runTask()` (`workflows/pipeline.js`) sends a correction round back through `dispatchClass()` with a per-task correction token, so agent-exec auto-resumes the round-1 session when one exists. This is a **delta** packet: just the findings, `cites`, and `must_not_change` — no contract restatement, because the session already holds it. Only when there is genuinely nothing to resume — a Claude-tier round 1 (`agent()` has no session concept), or a task with no correction tokens prepared at all — does the correction fall back to a fresh pinned-Sonnet `agent()` call with the full, stand-alone packet described below.

**A class escalation always forces the full, non-resuming packet**, even if a session exists: the resumed session belongs to the OLD class's executor, and the new class may resolve to a different one entirely (or none) — resuming it would hand the wrong findings to the wrong conversation.

**The full-shape packet must actually stand alone**: the original contract in full, the findings (from the gate or the review) with their `cites`, the `must_not_change` paths (behavior already accepted, which the fix must not disturb), the fact that the previous attempt's files are still on disk and must be read first, and what the next gate will check. `correctionPacketBody()` in `workflows/pipeline.js` builds both the delta and full shapes from one source so they never drift; `correctionPacket()` wraps the full shape for the no-session fallback path. `writeCorrectionPacket()` writes whichever shape applies to `task.correctionPromptFile` right after a FAIL verdict — a cheap script-driven step, deliberately not left to the reviewer's own prompt compliance: an earlier version asked the reviewer to write it as a trailing instruction, and a schema-constrained reviewer routinely returned a well-formed FAIL without writing the file, which then failed the whole task at the next dispatch even though both the work and the review had succeeded.

A resumed session re-reads its whole context every turn, and cache reads count against the plan limits. So above `enforcement.resume_max_tokens` the full stand-alone packet to a fresh session (the compact handoff: goal, what was done and verified, what failed and why, the exact next step, the files to read) is cheaper than resuming, and it is what `dispatch`, `runTask()` and `wave run` send. Below the limit, resume the same instance (`SendMessage`) only when the reasoning history is genuinely expensive to reconstruct — a long investigation, not a routine fix.

Note the asymmetry with the *supervisor* tier: its accumulated context is the thing of value, so resume `orchestra-delegate` across rounds only below the limit; above it, use a fresh delegate with a compact handoff.

## 6. Invocation budgets

Cap a worker at about 12 shell invocations for the work plus at most 3 batched ones for its sweep before it finishes, the review at 6, a re-gate at 6, and require batched reads rather than one-at-a-time. The review's cap is stated as a hard line in the reviewer's prompt (`firstGatePrompt()`).

The sweep is the cheapest search there is: the worker already holds the code. Measured once, a worker that swept what it had just changed confirmed 20 defects, 4 of them severe, for about a third of the tokens a fresh reviewer needed. The fresh reviewer found things the author did not, so both stay. Never cap the number of findings; cap the form (place, how it breaks, how to check) and the turns, since each turn re-reads the whole context.

The budget is a diagnostic, not a punishment. A worker re-reading broad swaths of the repository in circles has an under-specified packet — it is not being careless, it is searching for information you didn't give it. The right response is to interrupt it, preserve its tree, and re-scope the packet smaller, not to let it keep going. Likewise a review that exhausts its budget returns FAIL with `inspection budget exceeded`; an interrupted or out-of-budget review is never a PASS.

And the trap worth naming: **cached input is still consumption.** A run whose token count is mostly cache reads is not free, and a high cache-hit ratio is not evidence that a loop is behaving. If two bounded rounds both show broad rescanning, stop reaching for more rounds and change the decomposition.

## 7. Why the gate comes first, and why a logic error becomes a property

A machine check is deterministic and cheap, and a red round then costs no reviewer. A review finds one instance per round; a property with a PBT or a model finds the whole family, every time after. The reviewer's tokens go where no machine can judge: intent, security, cost and policy.

A logic error that the gate does not catch is not a reason for another review round. It is a missing property. The reviewer returns it as `missing_properties` (`requirement`, `statement`, `example`). The round stops with `needsInstructor` and `missingProperties`, and the property goes back into the spec. Once it is checked and frozen, the verification command runs it on every later round.

Be clear about the limit: the gate finds only what the verification command, the checks and the frozen properties state. What no property states, the gate does not find. See `verification.md`.
