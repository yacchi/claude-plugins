---
name: line
description: Playbook for a long autonomous line of work in one repository, landed as a stack of pull requests (GitHub Stacked PRs). The instructor triages the issues, gives each repository one worker that builds the stack from the bottom (one worktree per layer, tests, a fresh-context review until it finds nothing, one commit per concern, push, PR based on the layer below, `gh stack link`), takes the questions the worker cannot decide, hands a stopped or overgrown worker over to a fresh one through a handoff file, and verifies the stack's tip before anyone merges. Includes the sentences every worker prompt must carry and how orchestra's stall watch keeps a silent worker from going unnoticed. Invoke with /line (cross-plugin `orchestra:line`).
when_to_use: Use when the user hands over a batch of issues to be worked through autonomously for hours (overnight, a weekend), when several issues in one repository should land as one stacked line rather than separate PRs, or when writing the prompt for a long-running worker that builds and pushes a stack. Not for a single small change (do it directly) or for cost-tiered parallel implementation of one plan (that is `orchestra:run`).
---

# line: one stacked line per repository, run autonomously

The user specifies and decides; the agents implement and verify. A line turns a
batch of issues into a stack of pull requests that a person can review and merge
bottom-up. It runs for hours, so two things matter more than speed: **nothing
stops silently**, and **nothing the user must decide is decided by an agent**.

## 1. Policy (the user's, do not overturn)

- One line per repository, landed as Stacked PRs. Build on what is already
  there; merge small issues into one layer when splitting buys nothing. Commits
  are split by concern. Keep a stack to about five PRs.
- Every PR gets a fresh-context review (an agent that did not write the code)
  until it reports nothing; after a fix, run one more round.
- Models: **Sonnet is the default** for workers, reviewers and sandbox checks,
  every review round included. Opus is for the triage, and for a layer whose
  design is still open; such a spawn carries `[orchestra:allow-opus: <reason>]`
  in its description, and the guard denies it otherwise.
- A dependency on another repository is written in the PR body, nothing more.
- Anything that needs a human decision stays out of the stack: write the options
  into the issue and skip it.
- The line never merges, never deploys to shared or production environments,
  and never touches customer accounts or work the user reserved. Those go back
  to a person.

## 2. The flow

1. **Triage (read-only).** One Opus agent reads the open issues and
   writes `triage.md`: *delegable as is* / *delegable with the gaps filled* /
   *needs a human* / *close candidates*; for each, the done condition, how it is
   verified (unit, local end-to-end, shared sandbox), size, dependencies, and
   which line it goes into. The instructor reads only this file.
2. **Common rules.** Write `rules.md` once for the run: the policy above, the
   repository's build and test commands, its pitfalls, and the sentences in §4.
   Every worker prompt points at it instead of repeating it.
3. **One worker per repository builds its stack from the bottom.** Each layer:
   its own worktree → tests → fresh-context review until clean → one commit per
   issue or concern → push → PR whose base is the layer below → `gh stack link`.
   After linking, check every PR's base: linking from a middle PR can reset that
   PR's base to the default branch.
4. **Questions come back, decisions go up.** A worker that hits a decision
   returns with the options. The instructor decides by the user's stated
   criteria when they cover it, otherwise records it in the issue and skips.
5. **Handoffs, not resumes.** A worker whose context is long (orchestra's
   resume guard refuses past `enforcement.resume_max_tokens`) or that stalled
   is replaced: write or take the handoff file, `TaskStop` the old one, start a
   fresh worker with an explicit model whose prompt names the handoff and the
   next step.
6. **Verify the tip.** Build a draft artifact from the stack's tip with a unique
   tag, deploy it only to the sandbox the user allowed, run the checks the
   triage named, restore the sandbox, then have the instructor confirm the
   restore by reading the environment back. Post the result on each PR.

## 3. Never let a worker stop silently

The failure this playbook exists to prevent: a worker ended its turn "waiting
for my background job", the job hung, and the instructor waited for a
completion notice that never came, for ten hours.

- **orchestra's stall watch does the watching** (see
  `docs/design-stall-watch.md`). Every agent the main loop spawns is put in a
  ledger at spawn; a timer in the hooks module checks it every minute; an agent
  whose transcript, and every descendant's, has not changed for
  `enforcement.stall.minutes` (default 20; 10 when it is waiting on its own
  background work with no child agent running) is reported. Nothing has to be
  armed or re-armed by hand.
- **When a stall message arrives, decide at once.** It names the agent, the
  handoff file it wrote (goal, last words, failed commands, the worktree's git
  status, branch, push state and PR) and two moves:
  stuck → `TaskStop`, then a fresh worker from the handoff;
  legitimately busy → `agent-exec hook stall-ack --session … --agent … --minutes N`.
  With neither, the person is notified after `enforcement.stall.escalate_minutes`;
  a line whose replacements keep stalling notifies the person at the second
  failed handoff.
- **An "is waiting on its own background work" notice is a deadline**, not
  news. The stall watch shortens its limit for exactly this state; do not wait
  for the completion notice either.
- Never read a worker's transcript to see how it is doing: it floods the
  instructor's context. The stall watch only stats the files.

## 4. Sentences every worker prompt must carry

Put these in `rules.md` and name the file in every worker prompt, or paste them
verbatim:

> - When you wait on something you started (a background command, a subagent,
>   a CI run), go and check its result yourself; never end your turn only to
>   wait for a notification.
> - If something you are running makes no visible progress for 30 minutes,
>   stop it, and either run it another way or skip it and say so in your report.
> - If you add a guard's escape marker yourself (for example
>   `[orchestra:allow-vcs: …]`), say so in your report: which marker, on which
>   command, and why.
> - If a hook, a permission rule or a classifier refuses an operation, do not
>   ask the instructor to run it for you. Report the refusal; the instructor
>   takes it to the user.
> - Spawn every subagent with an explicit model: `sonnet` for reviews (every
>   round), investigation and checks, `haiku` for a mechanical lookup. If a
>   problem beats Sonnet twice, report it instead of moving to Opus yourself.

And the instructor's side of the refusal rule: a worker's request to "just run this
for me" after a refusal is permission laundering. Do not run it; bring it to the
user.

## 5. Pitfalls to write into `rules.md`

- A fresh worktree may lack what the main checkout has set up: tool-version
  trust (mise, direnv), installed dependencies, git hooks that hang without
  them. A hook that sits at zero CPU is the usual sign. Set the trust for the
  worktree root before committing or testing.
- Builds inside a linked worktree can embed different version metadata than a
  normal clone; build release-like artifacts from a clone when that matters,
  and check the embedded revision.
- Running many cloud CLI calls in parallel can corrupt a shared credential
  cache. Keep them sequential or few.
- A sandbox deployment may scale things up; wait for autoscaling to settle
  before calling the restore done.
