# orchestra

English | [日本語](README.ja.md)

A Claude Code plugin for **cost-tiered multi-agent orchestration**: an expensive instructor model (e.g. Fable/Opus) decomposes work and writes orchestration scripts, `agent-exec route` picks the cheapest ready implementer for each task (Claude Haiku for light and standard work, with pi as the fallback and for independent-review work), machine gates check the result and one Sonnet review judges what no machine can, and only structured pass/fail verdicts flow back up.

## Why

Running every step of a task on your most expensive model wastes money on work that doesn't need it. `orchestra` codifies a pattern validated by a proof of concept: route implementation to a cheap model, let machines decide correctness (tests and static checks; models and proofs where those are not enough), give a mid-tier model only the judgement no machine can make, and keep the expensive instructor model out of the loop entirely except for planning and exception handling.

## How it works

```mermaid
flowchart TD
    U["User request"] --> I["Instructor (Fable / Opus)<br/>classifies each request<br/>(router injected at SessionStart)"]
    I -->|"EXPRESS: one self-contained change,<br/>or conversational / read-only"| E["Handled directly, or by ONE cheap worker<br/>reviewed by the instructor itself"]
    E -.->|"scope grows mid-flight"| O
    I -->|"ORCHESTRATED: everything else,<br/>and whenever in doubt"| O["orchestra:run skill<br/>decomposes tasks, writes contracts and the script<br/>never reads implementation files, logs, or diffs"]
    O --> W["Workflow pipeline<br/>(or orchestra-delegate as fallback)"]
    W --> L["light-class implementer<br/>agent-exec route: Claude Haiku first,<br/>pi as fallback"]
    L --> G["agent-exec gate<br/>ownership, frozen files,<br/>verification, checks"]
    G -->|"red: findings go back<br/>(no review, 3 reds max)"| L
    G -->|green| R["orchestra-review<br/>(Sonnet: intent, security,<br/>cost, policy)"]
    R -->|"FAIL: one correction round<br/>to a FRESH worker (2 reviews max)"| L
    R -->|"PASS, or needsInstructor"| V["Structured verdict only<br/>pass, summary, feedback,<br/>optional_hardening, needsInstructor"]
    V --> I
```

- **Two lanes.** A `SessionStart` command hook injects a router (it works on Team/Enterprise logins where the built-in `cc-plugin-sec-default` mod is seated) that makes the instructor classify every request. EXPRESS (one self-contained change, or conversational/read-only) is handled directly; everything else — and anything in doubt — goes through the `orchestra:run` playbook. Lane choices never persist across requests.
- **Two execution paths.** Dynamic Workflows (preferred: the instructor runs the shipped `orchestra:pipeline` workflow with a task list, see `skills/run/SKILL.md` §5), or nested subagents via `orchestra-delegate` when Workflows are unavailable.
- **Machine gate, then review.** After every work round `agent-exec gate` checks the task's tree: file ownership, frozen files, the task's verification command, the configured checks. A red gate goes back to the implementer without a review (three reds at most). A green gate gets one review, then at most one correction round and an incremental re-gate. A rejection must cite what it breaks; non-required improvements go to `optional_hardening` and never block.
- **Isolated workers.** When the working tree holds uncommitted work, `agent-exec dispatch` gives each worker its own git worktree, and hooks keep subagents from running destructive VCS commands or writing into your main tree.
- **Sandbox and learned grants.** CLI workers use the OS sandbox by default; cache denials may be learned, while other denials return `needsPermission` for instructor approval via `agent-exec sandbox allow`.
- **Watchdog.** Wall, idle, and repeated-tool-call limits stop runaway workers and return a structured correction/escalation signal.

**The one rule that matters in both paths**: every agent invocation must explicitly set `model` or `agentType`. Omitting both causes the spawned agent to silently inherit the session's (expensive) model, which defeats the entire cost-tiering strategy.

## Installation

This plugin is distributed as part of the `yacchi-plugins` marketplace:

```text
/plugin marketplace add yacchi/claude-plugins
/plugin install orchestra@yacchi-plugins
```

The `agent-exec` CLI (used by pi dispatch, worktree isolation, `wave run`, and the hooks) is written in Go and built from source on first use: it needs [mise](https://mise.jdx.dev/) (agent-exec then uses the Go version pinned in `tools/agentexec/.go-version`) or Go on `PATH`. The first call builds it in a few seconds and caches the binary under `~/.cache/claude-orchestra/agent-exec/`, keyed by the source hash, OS and CPU arch; `agent-exec doctor` (run by `/orchestra:setup`) builds it ahead of time.

**Windows** runs natively (no WSL needed) with [Git for Windows](https://gitforwindows.org/): Claude Code runs Bash, hooks and agent-exec's shell commands through its `sh.exe`, and the hooks find it from `git` on `PATH`. A mise that is only activated in PowerShell is still found (its install of the pinned Go, or a winget-installed `mise.exe`). Developer Mode is optional: without it nothing creates symbolic links (copies, hard links and junctions are used instead). Not available on Windows: the sandbox backends (Seatbelt, Landlock, bwrap, srt), so workers run unsandboxed, and the herdr host (herdr has no Windows build); the Orca host works and opens its terminals in Git Bash.

Inside Claude Code no shim is needed: the plugin's `bin/` directory puts `agent-exec` on the Bash tool's `PATH`. `agent-exec install` is still needed for a shell outside Claude Code that must run `agent-exec` by name: a pi worker's shell (pi is a child process and does not necessarily get the plugin's `bin/`) and your own terminal. The runner starts the binary it is running from by absolute path, and herdr panes host Claude Code sessions, which get `bin/`; neither needs the shim.

For local development, add the marketplace repository root as a local marketplace instead:

```text
/plugin marketplace add ./
/plugin install orchestra@yacchi-plugins
```

Validate from the marketplace repository root before distributing:

```bash
claude plugin validate .
```

## Usage

Once installed, the router activates on its own in Opus/Fable sessions (Sonnet/Haiku sessions get nothing injected). To invoke the playbook explicitly:

```text
/run
```

Or just describe a task that needs cost-tiered delegation — Claude can invoke the skill automatically. The playbook has the instructor:

1. Decompose the task and define per-task contracts (literal spec, a verification command, a review brief).
2. Run the shipped Workflow pipeline (`orchestra:pipeline`) with a task list, which pipelines each task through a light-class implementer → gate → `orchestra-review` → at most one correction round and re-gate. Design-latitude tasks go to `orchestra-deep` (Opus) instead.
3. Receive only structured verdicts, never raw logs, diffs, or intermediate files.

A run's work collects in a request workspace outside your checkout, and each feature's integration tree is merged into the request's assembly. When a run finishes green, orchestra lands that assembly on your checked-out branch as one commit with your identity (`isolation.land: auto`, the default): `wave run` does it after its final merge, with the plan's `commit_message`, and `agent-exec isolate merge` right after merging, with its message. On the repository's default branch (`main`, `master`, `origin/HEAD`) it first creates and switches to `feature/<slug>` and lands there, so nothing lands on the default branch by itself, and nothing is ever pushed. A land that cannot go ahead (your uncommitted files in the way, a conflict) changes nothing and is reported. Set `isolation.land: ask` to land only when you ask, with `agent-exec isolate land -m "<message>"` from your checkout. A Claude Code Agent-tool worktree's result lands the same way with `agent-exec isolate land --path <worktree> -m "<message>"`; merging orchestra's or an Agent worktree's branch by hand is denied by a hook. Every tree orchestra creates lives under `~/.local/state/claude-orchestra`: a request's trees in its workspace, every other work tree in `worktrees/<repo>-<hash8>/`, never beside your checkout. To hide them all in Orca, add that directory, as an absolute path, to `customWorktreeVisibilitySources` as a `rootPath` in Orca's global settings (see `skills/run/references/isolation.md`).

Companion skills:

| Skill | Purpose |
|---|---|
| `/setup` (`orchestra:setup`) | Detect pi and write `orchestra.yaml` interactively |
| `/cleanup` (`orchestra:cleanup`) | Reclaim leftover orchestra worktrees and branches in the repository |
| `/line` (`orchestra:line`) | Run a long autonomous line of work as Stacked PRs: triage, one worker per repository, handoffs, the sentences every worker prompt carries, and what to do when the stall watch reports |

## Verified specs

A plan can check its specs before any code is written.

- **Requirements become properties.** Each property gets the lightest means that can establish it: `types`, `static`, `tests`, `pbt` (property-based tests), `stateful-pbt`, `judge`, `replay` (of a model's runs), `model-check`, `solver` or `proof`. Most plans need only the light means, such as types, static checks and tests.
- **Frozen before code.** Formal statements, models, judges and property-based tests are written and checked before any implementation starts, then frozen. A worker that changes a frozen file is sent back; a wrong one comes back as an escalation, never as an edit.
- **Machines decide correctness.** Proof checking, model checking, solving, PBT, replay, tests and static checks decide whether the code is correct. `orchestra-review` judges only intent, security, cost and development policy.
- **Formal tools are optional.** Only a plan whose checks name a formal tool needs that tool. A plan that names none needs nothing installed.

| Tool | Used for | Install | Download (macOS arm64) |
|---|---|---|---|
| Lean | judge, proof | `agent-exec tools install lean` | 974 MB (3.5 GB unpacked) |
| Quint with TLC | model checking, runs to replay | `agent-exec tools install quint` | 270 MB; needs `node` on `PATH` |
| Z3 | solver | `agent-exec tools install z3` | 47 MB |

Without a tool, planning names it early with the install command and its size, asks you, and waits before the verify stage. Nothing is downloaded without your consent, and nothing weaker is used instead. `agent-exec doctor` shows the state of each tool. See [`skills/run/references/verification.md`](skills/run/references/verification.md) for the details.

## Configuration

Config is deep-merged from four layers (later wins): built-in defaults ← `~/.claude/orchestra.yaml` ← `.claude/orchestra.yaml` ← `.claude/orchestra.local.yaml`. A project file only needs the keys it changes. `agent-exec config` prints the merged result.

- **`tiers`** — Claude models per class/role (`light`, `standard`, `deep`, `review`), used whenever routing resolves to `claude`, plus `planner` (default opus/xhigh: the skeleton stage), spawned as `agent-exec plan next` answers and never routed.
- **`planning`** — the Codex review of a planner's skeleton (`review`, run by `agent-exec plan review`), the redo gate (`redo_when`) and the tier that redoes a skeleton once (`redo`, opus/max out of the box), the spec writers (`writer`, Sonnet/high out of the box) with at most `writers_concurrent` (8) running at once. Planning beyond a handful of tasks runs in five stages that `agent-exec plan next` sequences, and the instructor only spawns what it answers: the planner writes the skeleton, Codex reviews it, bundled `orchestra-spec-writer`s write the specs (up to four packages each, in parallel), then one `orchestra-spec-integrator` (Opus) reads every spec and fixes the contradictions between them; `agent-exec plan lint` checks the skeleton and each spec. The last stage verifies and freezes the specs: `orchestra-verifier` writes each spec check's frozen files and runs `agent-exec plan verify`, then `orchestra-review` reviews the frozen spec (both Opus at high effort, fixed). It is skipped when no spec check has files.
- **`external_executors`** — pi, … as implementers or reviewers. Enabled by default but gated on real availability; with the CLI not installed, everything resolves to `claude`. Inside Claude Code the bundled `agent-exec` wrapper is already on `PATH`; `agent-exec install` is for shells outside it. The recommended setup adds one `Bash(agent-exec:*)` allow rule.
- **`tools`** — pins executor binaries (pi, herdr) to a known version in orchestra's own state dir (`agent-exec tools install`). pi runs with its own agent dir by default, so your personal pi settings do not reach workers.
- **`sandbox.network`** — the herdr host's outbound domain allowlist, enforced by sandbox-runtime (srt); blocked hosts are audited and surfaced per package, `agent-exec sandbox allow-domain` approves one live (default `api.anthropic.com` only).
- **`interactive_host`** — which host runs Claude-tier packages in `wave run`: `herdr`, `orca`, or `none` (default `auto`).
- **`isolation.exclude_paths`** — `wave run` and `dispatch` refuse a start commit that tracks dependency or cache directories; `isolation.keep_paths` is the escape for one you need tracked.
- **`isolation.land`** — `auto` (default) lands a finished, green run on your branch (a new `feature/<slug>` when you are on the default branch); `ask` lands only when you ask.
- **`wave.verify_mode`** — `final` (default): packages are not held back by tests; only checks marked `fast` run per package (recorded, never blocking), and the full checks run once at the end, where failures become fix-up packages until green. `gated` keeps the old stop-on-red behavior. `wave.max_in_flight: auto` starts every package that can start (dependencies integrated, no overlapping `files_owned`), longest dependent chain first; the machine is protected instead by admitting heavy local commands a few at a time machine-wide — installs and builds on `throttle.heavy_slots`, tests, lints and typechecks on their own `throttle.test_slots` pool and by holding new starts while the OS reports memory pressure. A run keeps going until `wave stop` or an optional `--budget-usd`, with periodic usage notices.
- **`priority`** — ordered executors per class/role. `agent-exec route` / `agent-exec dispatch` perform the walk so the instructor never does it by hand.
- **`usage_routing`** — subscription-aware routing: a candidate whose plan (Claude for `claude`, ChatGPT for `pi` on `openai-codex/...`) has used at least 80% of its 5-hour or 90% of its 7-day window is demoted to the next candidate with room. The demotion is soft (when every candidate is over, the walk ignores it), the lookup is cached and fail-open, and `--no-usage` / `ORCHESTRA_USAGE_ROUTING=0` turn it off. `agent-exec doctor` shows the numbers under `usage_limits`.
- **`enforcement.*`** — the hook guards (`worker_vcs`, `worker_tree`, `worktree_lease`, `session_cleanup`, `turn_edits`, `opus_generalist`, opt-in `light_class`, `opt_in`, `orchestra_merge`, `stall`). `stall` is the stall watch: every agent the main loop spawns is watched from its spawn, and one whose transcripts (its descendants' included) stop changing for 20 minutes (10 when it waits on its own background work) gets a handoff file and a prompt to the instructor; the person is notified if nobody acts. `opt_in` lets one `orchestra-delegate` per request run without an opt-in (single-task work) and denies the other orchestration agents until you opt in with `/orchestra:run` or answer the one ask (no arguments needed: it runs the request already in the conversation, and is offered as the prompt suggestion, Tab to take); `orchestra_merge` denies merging an `orchestra/*` branch into your branch (use `agent-exec isolate land`). The two new guards are on by default. The original guards each have an escape marker and an environment kill switch; `"off"` disables a key, and `ORCHESTRA_ENFORCEMENT=off` disables both new guards and the stall watch (which `ORCHESTRA_STALL_GUARD=off` also disables).
  - `usage_guard` denies new `Agent`/`Task`/`Workflow` calls at or above 95% of the 5-hour window (`"off"` or `ORCHESTRA_USAGE_GUARD=off` disables).
  - `fanout` caps planner children at 6 in total and 2 alive at once, with 15 / 8 model requests for a scout / checker, and 80 for a spec writer (across all the packages it writes), whose Write/Edit calls are never denied (a request's parallel tool calls count once) (`"off"` or `ORCHESTRA_FANOUT_GUARD=off` disables).
  - `resume_max_tokens` (default 200000; `resume_max_tokens_by_model` sets Haiku to 100000) denies `SendMessage` resumes of an agent whose context is at or above floor(0.9 × cap), so Haiku resumes stop at 90k and other models at 180k; spawn a fresh agent with a compact handoff instead (`"off"`, `0`, or `ORCHESTRA_RESUME_GUARD=off` disables).

See [`examples/orchestra.yaml`](examples/orchestra.yaml) for the full commented schema and [`skills/run/references/config.md`](skills/run/references/config.md) for the merge algorithm and every option. `/setup` edits the file for you.

### HUD

The band above the prompt is the only orchestra display. While orchestra has anything to show (tracked orchestra agents, a tracked wave, or both), a band sits above the prompt in the terminal and the desktop app; the mobile and VS Code surfaces draw no band. Orchestra agents (`orchestra:*` subagents and Workflow agents) are tracked while they run, and the band clears itself when they finish.

The band's first row is the summary, for example `orch ▸ 3 running · haiku 2 · sonnet 1 · ext 1 │ r1 (Acme) · wave 12/40 · 5 running · 2 needs · ~35m`. `ext` counts external pi dispatches and `✗N` counts failed reviews. Each wave part shows the run id, the run's account in parentheses, integrated/total packages, packages in flight, open needs and the estimated time left when packages carry estimates. Several waves show side by side, refreshed every 15 s from the `progress` of `wave status --json` until the run stops or its runner exits.

When a wave is tracked, the row carries a 詳細 button (hotkey `o` once the band has the focus, or ctrl+x tab) that expands it to the running packages, the needs and what starts next; 畳む collapses it again. The band is collapsed by default in every session. The engine's own `[-]` (ctrl+x ctrl+a) hides the whole band, summary included. The band yields to a survey and to the `orchestra` pane.

A wave is tracked from the `agent-exec wave run --state <path>` that starts it, run by the main thread (usually with `run_in_background`) or by the `orchestra:orchestra-wave` watcher subagent (`wave run --detach`, then `wave wait --state <path>`); other subagents' calls are ignored. Packages left mid-flight when a runner ended show as 中断 (`progress.interrupted`, `· N interrupted` in the line).

Each wave run records the claude.ai account of the profile that started it, at each start: `oauthAccount.organizationName` from Claude Code's global config (`$CLAUDE_CONFIG_DIR/.claude.json`, else `~/.claude.json`), or its `emailAddress` when there is no organization. It is never a uuid. The account is `runs[].account` in `~/.local/state/claude-orchestra/status.json` and `progress.account` in `wave status --json` and `wave wait`, and it shows in the band's run line and the pane header. `agent-exec status whoami` prints `{"account":…,"host":…}` for the current profile.

The `orchestra` pane shows each tracked wave in detail: run id, integrated/total, elapsed, time left and cost, then the running packages (`id  cls→model  phase  elapsed/est`, phases 実装/検証/修正/統合/待機), the needs, what starts next and what was integrated last. It opens only when asked: `/orchestra:progress` toggles it, and its own 閉じる button (hotkey `x`) closes it on any surface.

The status file is for other tools. `agent-exec` itself (no model, no claude.ai sign-in) keeps one file current, `~/.local/state/claude-orchestra/status.json` ([`docs/status-file.md`](docs/status-file.md)): every wave runner and planner on the machine, from any profile, with a `summary` that names no repository, path or package (whether anything is running, how many runs and plans, how many need you) so it can be published on its own. It is read-only; approvals are decided in your session. It also holds the planner's work before a wave starts (phase, open questions).

The watcher's progress lines and the push notifications report every hop and every need. Workers sweep the code they just changed before they finish, and what they suspect or need outside their files is named when a run ends or needs you, until Claude has dealt with it. A toast appears only on notable failures (review FAIL, `needs-permission`, `runaway`, `unavailable`, `ESCALATE`, agent error) and once for each new wave need. The `hud` plugin option turns the band, the pane and the toasts off (default on).

### Board (claude.ai dashboard)

`/orchestra:board` gives each claude.ai account one page, the orchestra dashboard. (`/dashboard` is a Claude Code built-in, hence the name.)

- **First run in a profile.** `/orchestra:board` asks Claude to publish the plugin's page (`dashboard/dashboard.html`) as a claude.ai Artifact and pin it to the claude.ai sidebar, so the phone app reaches it from any session. The hooks module records the URL from that publish in its own store, which lives in the Claude config dir, so there is one page per ccprofile profile (roughly one per account).
- **Then it is written by the hooks module.** Not a model: the hooks module mirrors `~/.local/state/claude-orchestra/status.json` into the page with ArtifactData, using the session's own sign-in, so each account writes its own page and no other organization is written. There is one document per machine. It is written at most once per `heartbeat_s` (60 s) unless the summary line changed; one session per change on this machine writes it (a claim file in `~/.local/state/claude-orchestra/dashboard/`). Each run's `pid` and `state` path are left out.
- **When it writes.** ArtifactData asks on every write whatever `permissions.allow` says, and that ask is settled like any other: auto mode's classifier takes it, otherwise one dialog covers the rest of the session. A permission deny, or a write declined there, stops the board for the session; the session toasts why once, `agent-exec doctor` lists it under the hooks warnings, and `/orchestra:board` asks again. Never in hosted worker sessions or `-p` runs, and never to a page published by another account.
- **What it shows.** Every account's page shows all runs and plans of the machine, the account of each run (see the account paragraph under [HUD](#hud)), and which account wrote the page last, with a stale warning. It is view-only: approvals stay in the instructor's session.
- **Commands.** `/orchestra:board` shows the page's URL (or why it is not writing). `/orchestra:board publish` republishes the page, e.g. after a plugin update. `/orchestra:board forget` forgets the URL; the page stays on claude.ai.
- The board does not follow the `hud` option; `/orchestra:board forget` is how to stop it.
- The `dashboard` config key (gone since 0.73.0) stays a config error, now pointing at `/orchestra:board`. Nothing is configured by it.

### Migrating from Copilot CLI / opencode

In v0.43.0, the Copilot CLI and opencode executors were removed because pi is a faster, lighter path to the same models.
Use pi's `github-copilot/*` provider for Copilot models and `openai-codex/*` for ChatGPT-subscription models. The standalone Codex CLI executor was removed in 0.52.0; pi drives the same models.
Log in to either provider with `agent-exec pi login --provider <id>` (Claude runs it and shows you the URL/code to open), then re-run `orchestra:setup` to remove old configuration keys.

## Components

| Path | Role |
|---|---|
| `agents/orchestra-light.md` | Mechanical implementation worker (Haiku) |
| `agents/orchestra-deep.md` | Design-sensitive implementation worker (Opus) |
| `agents/orchestra-review.md` | Judges what no machine can: intent, security, cost, development policy; after the work, and the frozen spec of a plan (Sonnet; Opus for the freeze review) |
| `agents/orchestra-delegate.md` | Middle manager for environments without Workflows (Sonnet) |
| `agents/orchestra-planner.md` | Skeleton planner: packages, frozen interfaces, estimates; runs the Codex review of its skeleton (Opus/xhigh) |
| `agents/orchestra-spec-writer.md` | Writes the specs of up to four packages from the skeleton (model and effort from `planning.writer`) |
| `agents/orchestra-spec-integrator.md` | Reads every spec once and fixes the contradictions between them (Opus, effort set by the plan) |
| `agents/orchestra-verifier.md` | Writes the frozen files of one spec check and runs `plan verify` until it passes (Opus/high) |
| `agents/orchestra-scout.md` | Planner's budgeted child: answers one scoped reading question |
| `agents/orchestra-checker.md` | Planner's budgeted child: checks only cited file:line evidence |
| `skills/run/` | The playbook, plus on-demand references (`authoring`, `gates`, `isolation`, `config`, `programme`, `external-executors`, `poc-findings`, `verification`, `tools`) |
| `skills/setup/`, `skills/cleanup/`, `skills/line/` | Companion skills |
| `tools/agent-exec` | Bootstrap for the `agent-exec` CLI: builds `tools/agentexec/` on first use and runs the cached binary |
| `tools/agentexec/` | The `agent-exec` CLI (Go): route, dispatch, gate, isolate, shelf, wave, `plan verify`, status, telemetry, managed executor binaries (pinned pi and herdr) and formal tools (`tools install`), the herdr/Orca interactive hosts, … |
| `hooks/` | Router injection, turn-size tripwire, worker VCS/tree/lease guards, Opus-generalist nudge, worktree cleanup, the band, and the board writer |
| `dashboard/dashboard.html` | The board page (claude.ai Artifact, view-only) |
| `types/index.d.ts` | The mod's state contract (types of the state the band and the board read) |
| `examples/orchestra.yaml` | Sample configuration |

Per-file detail: [`docs/components.md`](docs/components.md).

## Further reading

- [`tools/agentexec/verify/wave-scheduler/README.md`](tools/agentexec/verify/wave-scheduler/README.md) — the pilot: the wave scheduler, verified with these means, and how it is compared with the previous method
- [`docs/design-notes.md`](docs/design-notes.md) — why the gates, worktree isolation, stash replacement, and worktree leases exist, and the incidents that led to each
- [`docs/components.md`](docs/components.md) — detailed role of every agent, skill, tool, and hook
- [`docs/status-file.md`](docs/status-file.md) — the machine-wide status file `~/.local/state/claude-orchestra/status.json`: where it is, when it is written, every field
- [`docs/poc.md`](docs/poc.md) — PoC measurements and the external-executor model comparison
- [`feedback/`](feedback/) — dated usage reviews
