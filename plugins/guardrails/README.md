# guardrails

Session-wide guards for autonomous Claude Code work. Code decides first, and at most one Haiku call is made per turn end. Guardrails acts on the main loop of interactive sessions, including the calls a Code Mode script makes, and never on sessions that orchestra runs in its own state directory.

## What it stops

| rule | when | what it does |
| --- | --- | --- |
| `completion` | turn end | The final message claims done, fixed, pushed, deployed or verified, a change ran this turn (a non-doc file edit, or a Bash git commit/push/merge, deploy, apply, publish or `sed -i`), and nothing verified it afterwards (tests, build, check; a remote check for push claims; a post-deploy observation for deploy claims). Re-prompts the model to run the check and report what it saw. Decided by code, then one Haiku question on the claim. |
| `permission` | turn end | The message ends by asking the user for permission or a choice that the user's prompts, CLAUDE.md or the memory index already settle. Skipped when protected actions are involved, and for deploys outside a sandbox. One Haiku question. |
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

The output has two tables. The Signals table lists turns, corrected %, done→corrected, asked→go, long turns, review-heavy and wait-heavy. The Rules table lists fired, escaped, escape %, exhausted, judged-pass, judge errors and median judge ms.

Example, daily buckets since 1 November 2026, as JSON:

```sh
python3 plugins/guardrails/bin/guardrails-measure --since 2026-11-01 --bucket day --json
```

The CLI needs Python 3.9 or later and uses only the standard library. It calls no model.

## Configuration

There are no settings and no switches; a rule that does not earn its keep is deleted from the code.

## Installation

```
/plugin install guardrails@yacchi-plugins
```
