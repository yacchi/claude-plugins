# guardrails

Session-wide guards for autonomous Claude Code work. Code decides first, and at most one Haiku call is made per turn end. Guardrails acts on the main loop of interactive sessions, including the calls a Code Mode script makes, and never on sessions that orchestra runs in its own state directory.

## What it stops

| rule | when | what it does |
| --- | --- | --- |
| `completion` | turn end | The final message claims done, fixed, pushed, deployed or verified, a change ran this turn (a non-doc file edit, or a Bash git commit/push/merge, deploy, apply, publish or `sed -i`), and nothing verified it afterwards (tests, build, check; a remote check for push claims; a post-deploy observation for deploy claims). Re-prompts the model to run the check and report what it saw. Decided by code, then one Haiku question on the claim. |
| `permission` | turn end | The message ends by asking the user for permission or a choice, and every step it asks about is either already granted or free to do without asking (needed for the task, quick to undo, only the user's own work). Sends the question back once to be checked again; the text says that it is not an approval, and asks for the remaining questions in one batch. Skipped when protected actions are involved, and for deploys outside a sandbox. One Haiku question. |
| `review-loop` | tool call | Denies a review spawn (Agent or Task) that would be review round 5 in one human turn (`MAX_ROUNDS = 4`). A round is a review spawn after a change (edit, write, git commit/push); parallel reviewers share a round. The message tells the model to stop iterating and give the open findings by severity and a recommendation. |
| `silent-wait` | tool call | Denies a wait (a sleep/poll style Bash command or wait tool) after 5 polls in a row whose output did not change (`MAX_UNCHANGED_WAITS = 5`), or after 20 minutes of waiting (`MAX_WAIT_MS`). The model must check the work is alive and report what is stuck. |
| `stalled-agents` | idle timer | The main loop has idled at least 2 minutes (`IDLE_MIN_MS`) while every running background agent made no progress for 20 minutes (`STALL_MS`). Re-prompts once. |

## Escape marker

When a rule is wrong for the situation, write `[guardrails:<rule-id>: <reason>]` to let it through. In a reply it applies to the turn-end rules; in a tool call it goes in the call's description, prompt or command. The marker lets that rule through once per rule per human turn. Example line for a reply:

```
[guardrails:completion: docs-only change, nothing to run]
```

Each rule re-prompts at most once per human turn, so a marker is needed only when the model has already been re-prompted for that rule.

## Judge

A turn end makes at most one Haiku call, through the session's own subscription sign-in. It never uses an API key, and it is skipped on any other sign-in. Every listener fails open: an error or a timeout lets the turn through.

## Learned layer

The learned layer is a local set of data under `~/.local/state/claude-guardrails/learned` (or `$XDG_STATE_HOME/claude-guardrails/learned` when `XDG_STATE_HOME` is an absolute path, as for the fire log). It holds three files: `layer.json`, `state.json` and `history.jsonl`. None of them enters the repo.

Every rule reads the layer at runtime. The layer may only add vocabulary terms, exceptions, judge examples and thresholds, and only within bounds fixed in code. It can never remove or disable a rule, and it can never change the protected, deploy or sandbox vocabulary. Every change must keep the rule's fixtures passing, including the staging/production deploy, push, destroy and release questions, which must stay unblocked.

An escape reason becomes training data only after the learning judgement confirms it against the transcript excerpt.

A rule's outcome is recorded in the fire log as one of these:

- `learned-pass`: the code found something, and a learned entry let it pass. The detail lists the entry ids.
- `recorded`: a record-only candidate rule would have fired. Nothing is blocked.

## Learning cycle

The learning cycle runs from the existing one-minute idle timer. It starts only after the main loop has been idle for 5 minutes, runs at most once an hour across sessions, and uses only the session's own subscription sign-in. Each run makes at most one Sonnet call through `$.model.complete`. It never uses an API key and never runs `claude -p`.

The cycle reads signals from the fire logs and the transcripts through Python steps. Each run first evaluates the learned entries. An entry that caused trouble is rolled back automatically, and its key is remembered so that it is not added again. New entries are scanned for work identifiers and rejected on a hit. The cycle fails open: if it errors, it writes nothing.

## Candidate rules

Two candidate rules are record-only. They record a `recorded` outcome and never block, until their measured precision promotes them:

- `assertion-evidence`: the final message makes a negative or universal claim about code, configuration or system state, in a turn that ran no checking call.
- `restate-negation`: the person rejected part of the previous reply, and the next reply does not open by naming the rejected premise.

## Promotion

Held entries and candidate stages are written into `hooks/rules/promoted.ts` on a local feature branch, `feature/guardrails-promote-<date>`, in a separate git worktree. Promotion bumps the version in both manifests. It runs at most once a day, and only from the plugin's development repo.

A mechanical identifier scan refuses the promotion when any added text looks like a work identifier. The refusal names the kind of the hit, never the matched text. The commit uses the fixed identity `guardrails-promote <guardrails-promote@localhost>`. Promotion never pushes, never releases, never checks out a branch in your repo, and never touches its working tree.

## Fire log

Every outcome is appended to `~/.local/state/claude-guardrails/fires/<session>.jsonl`. When `XDG_STATE_HOME` is an absolute path, the log goes to `$XDG_STATE_HOME/claude-guardrails` instead. To see the last few outcomes of every session:

```sh
tail -n 5 ~/.local/state/claude-guardrails/fires/*.jsonl
```

## Measuring

`/guardrails:measure` summarizes trends: signals from the session transcripts and rule fires from the fire log. The model-free CLI behind it is `plugins/guardrails/bin/guardrails-measure`:

```sh
python3 plugins/guardrails/bin/guardrails-measure [--since YYYY-MM-DD] [--until YYYY-MM-DD] [--bucket week|day] [--projects DIR] [--state DIR] [--json]
```

- `--until` defaults to today; `--since` defaults to 27 days before `--until`.
- `--bucket` defaults to `week`.
- `--projects` defaults to `$CLAUDE_CONFIG_DIR/projects`, or `~/.claude/projects` when `CLAUDE_CONFIG_DIR` is unset.
- `--state` defaults to the fire-log directory.
- `--json` prints one object instead of Markdown.

The output has two tables. The Signals table lists turns, corrected %, done→corrected, asked→go, long turns, review-heavy and wait-heavy. The Rules table lists fired, escaped, escape %, exhausted, judged-pass, judge errors, median judge ms, `learned-pass` and `recorded`. In JSON these are the keys `learned_pass` and `recorded`.

Example, daily buckets since 1 November 2026, as JSON:

```sh
python3 plugins/guardrails/bin/guardrails-measure --since 2026-11-01 --bucket day --json
```

The CLI needs Python 3.9 or later and uses only the standard library. It calls no model.

### Subcommands

Besides the trends report, the CLI has the subcommands `signals`, `evaluate`, `scan` and `promote`. Each takes `--state DIR`, `--projects DIR`, `--now ISO` and a required `--json`, and prints one JSON line and exits 0. A missing `--json`, an unknown subcommand or argument, or bad `scan` stdin exits 2 with one line on stderr.

`promote` takes `--repo DIR`, `--ids A,B` and `--stages R`. Its status is one of `committed`, `nothing`, `pending`, `refused` or `failed`:

```sh
python3 plugins/guardrails/bin/guardrails-measure promote --json --repo /w/repo --ids L0a1b2c3d4e --stages assertion-evidence
```

`/guardrails:measure evaluate --json` passes the `evaluate` output through.

## Configuration

There are no settings and no switches; a rule that does not earn its keep is deleted from the code.

## Installation

```
/plugin install guardrails@yacchi-plugins
```
