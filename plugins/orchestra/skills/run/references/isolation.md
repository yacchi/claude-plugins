# Isolation, checkpointing, and aggressive parallelism (orchestra `run`)

Load this file when a run needs any of: **a worker to touch a tree that holds uncommitted work**, **rollback on failure**, **a reliable diff for the reviewer**, **parallel work on files that would otherwise collide**, or **competing implementations of the same task**.

The premise: version control is effectively free, and an orchestration that can always return to a known-good state is strictly better than one that edits in place and hopes. A run that cannot roll back has to be cautious; a run that can roll back can be aggressive.

Fresh orchestra and adopted worktrees carry gitignored dependency directories
(`node_modules`, `.venv`, and configured extras) when carrying is enabled. They
also receive the local Claude files listed by `isolation.carry_files` when
those files exist in the repository root; existing files in the destination
are never overwritten. `--no-carry` disables both kinds of carry, and nothing
is ever copied into the main worktree.

Worktree isolation decides **where** the work lands; the OS sandbox decides what the worker **can** touch. Both are enabled by default for CLI workers, and they protect different boundaries.

## 0. Isolate first: the failure this prevents

Seven weeks of transcripts contain **35 destructive VCS commands run by workers** against the user's shared tree — `git checkout -- <paths>`, `git restore`, `git reset --hard`, `git clean -fd`. They are spread across haiku, sonnet, and opus workers alike, so this is not a cheap-model defect. The instructor's countermeasure was prose, escalated three generations deep in the worker prompts ("Never run git checkout…", then "The ONE exception…", then "THE WORKING TREE IS ALREADY DIRTY AND THAT IS EXPECTED AND CORRECT"), and the accidents continued after each escalation.

The reason prose loses here is structural. A worker's only view of the world is `git status`. Its contract describes one task; the tree contains several tasks' worth of changes plus whatever the user had in flight. Told "the dirty tree is expected", the worker still sees a diff it cannot account for, and cleaning up is a plausible reading of doing good work.

**So do not rely on telling workers to be careful. Give them a tree where the mistake is impossible** — one that contains their own work and nothing else. Then "revert the stray diff" is a no-op rather than an accident.

Destructive VCS commands are only the loudest case. The same structural point covers ordinary file writes: a worker whose contract said it owned three `.md` files and *nothing else in the repository* truncated an implementation file to zero bytes — no `git` command involved, no dirty tree, just a write to a path its prompt had explicitly placed off-limits. **A declared file-ownership boundary is documentation, not a constraint**; the worktree is the constraint. That is why the rule is *every* file-changing worker gets a tree, not only the ones running against a dirty one. A clean tree is precisely where isolation looks unnecessary and gets skipped, and it is only "safe" to the extent that everything in it happens to be committed.

```bash
# The default. Isolates exactly when the tree has uncommitted work.
# Flags go on `prepare`; the run itself is detached (a foreground dispatch dies at the 600 s Bash limit).
agent-exec dispatch prepare --class light --task <task-id> --prompt-file <file> --workdir <repo>   # -> token
agent-exec dispatch --token <token> --capture --detach
agent-exec dispatch wait --token <token> --summary                                               # repeat until final
# --isolate always  : isolate even a clean tree (parallel/competing variants)
# --isolate never   : opt out, e.g. a strictly sequential phase on one tree
# --isolate cli     : always for a route dispatch runs itself (pi, any --executor run); no tree
#                     for a delegate route, whose caller isolates it (wave run with an interactive host)
```

Every dispatch result carries an `isolation` object saying which tree was used and why, so a run always knows where to collect from. `isolation.path` is always the worktree ROOT — the argument `isolate diff`/`remove` below expect. `isolation.workdir` is the directory the dispatch actually ran in: normally the same as `path`, but when `--workdir` named a subdirectory of the repo, `workdir` preserves that depth inside the fresh worktree while `path` still names the root. `--isolate always` with a run id cuts the task tree from that run's integration tree in the request workspace (§2a); without one it still cuts from the checkout, and its work joins a request only through `isolate integrate --into` (§2a).

```bash
agent-exec isolate request start [--into <id>] [--uncommitted include|ignore]   # the session's request: assembly (+ integration tree)
agent-exec isolate diff    --task <id>            # patch + file list, worker's changes only
agent-exec isolate diff    --task <id> --names-only --no-collect  # mid-run peek: files only, NOT marked collected
agent-exec isolate land -m <msg>                 # the request's assembly as one squashed commit of the user's (auto: feature/<slug> on the default branch)
agent-exec isolate merge   --task <into> -m <msg>      # finish an integration tree: one commit on its assembly, then it is removed; under isolation.land: auto it then lands the assembly
agent-exec isolate land    --path <worktree> -m <msg>  # the same for an Agent-tool worktree
agent-exec isolate list                           # orchestra-created worktrees, with role, parent and children
agent-exec isolate collect --task <id>            # mark collected without printing the patch
agent-exec isolate remove  --task <id>            # refuses while changes are uncollected
agent-exec isolate remove  --session <id>         # clean up every worktree for a session
agent-exec isolate sweep   --dry-run              # repo-wide leftovers, previewed
agent-exec isolate sweep   [--older-than <days>]  # ...and reclaimed
```

**Tree hierarchy.** Orchestra trees form a hierarchy that orchestra records itself, in each tree's git dir: `orchestra-role` (`integration` or `assembly`; absent for a work tree), `orchestra-parent` (the parent tree's real path) and `orchestra-included` (an assembly created with `--uncommitted include`: the HEAD its carried-in changes sat on, §2a). An assembly holds the organized product and is the only tree `isolate land` takes onto your branch. An integration tree (one per feature) is squashed into its assembly by `isolate merge`, and work trees are integrated into their integration tree. Children are counted from `git worktree list` plus those markers every time: the count is never stored and never taken from Orca. An integration tree is complete when every child was integrated (collected) or discarded. `isolate create --task <id> --parent <integration id>` plants a work tree under an integration tree (with no `--repo` it starts from the parent's HEAD; on disk it lands in the request workspace's `.work/`, §2a); `isolate create` has no `--role`, so assemblies and integration trees come only from the request commands. `isolate adopt --parent <id>` records an adopted tree under an integration tree. A dispatch whose `--workdir` lies in an integration tree records its task tree as that tree's child, as the herdr and Orca hosts do for trees they start on an integration branch.

**Sweep at run end, every run.** The moment the last gate closes and every diff has been collected, run
`agent-exec isolate sweep --include-current`. That is the primary cleanup. The `SessionEnd` hook is only
insurance, and weak insurance: it never fires for a session that is killed, crashes, or has its terminal
closed, and when it does fire it is racing a teardown timeout that a slow removal loses. Run end has neither
problem — nothing is racing you and the content is already out.

`isolate sweep` is the repo-wide, after-the-fact reclaim: the SessionEnd hook only
ever covers the session it belongs to, so a crashed session, a legacy sessionless
worktree, or a tree deliberately kept because it was dirty has nothing else to
clean it up. It prunes stale worktree records first, applies the same review gate
as `isolate remove` (so uncollected work is reported, never destroyed), skips the
running session's own trees unless `--include-current`, and deletes `orchestra/*`
branches that outlived their worktree only with `--branches`. It also reclaims
plan directories (`<state dir>/plans/<plan id>/`) idle for 7 days that no live
runner holds, whatever `--repo` is: they are listed under the JSON key `plans`
(`--dry-run` only reports them) and as one `plans:` text line, and a plan error
exits 1 like a worktree error.

The gate reads anything it cannot verify as uncollected: a diff that errors, or a
missing baseline marker, keeps the tree (`--force` discards). A tree with
children is never removed, not even with `--force`: `isolate remove` and `sweep` report it `has-children` and list the children. Sweep and the session cleanup work bottom-up, so leaves go first and free their parents in the same pass. Past that, the gate follows the role. A work tree must be collected (as before). An integration tree must have been merged into its assembly at its current tip, or hold no commit past its baseline. An assembly must have been landed at its current tip, or hold no commit past its baseline. Then only uncommitted edits keep it. An integration tree with no parent (made before trees had parents, or by `isolate integrate` alone) has no assembly to merge into and is kept until `--force`. A tree in use is `busy`, not removed. A tree that records a hosted session
(`orchestra-host.json` in its git dir) is judged by its host first: the host is
asked (herdr `workspace list`, Orca `terminal read`) with a 2 s limit, and a host
that timed out is not asked again for 30 s. An open pane makes the tree `busy`
with the reason `in use: the hosted worker in herdr workspace <Workspace> (session
<Session>) is still open` (Orca: `in use: the hosted worker in Orca terminal
<Terminal> is still open`), whatever the age of its stamps; `--force` does not
change that. A gone pane ignores the lease and activity stamps, because the worker
that wrote them is gone; only a running `isolate integrate` still makes the tree
`busy`. The stamps decide only when the tree has no host record or its host cannot
tell: a fresh writer lease (`worktree_lease_window`, default 120 s), a fresh
activity stamp (`orchestra-activity.json`, written by the hook on every Bash call
made inside a linked worktree, readers included; released at the agent's
SubagentStop, else `ORCHESTRA_ACTIVITY_WINDOW`, default 600 s), or an `isolate
integrate` holding its lock. Background processes and CLI executors outside the
hooks leave no stamp — finish such work before sweeping. The wave releases the
panes nobody will resume (after an ESCALATE answer, and on `wave stop`), so those
trees do not stay `busy`. Closing a hosted worker's session (herdr `workspace close`, Orca `terminal close`) clears its host record, its lease and its activity stamp in one step, because the worker that wrote them is gone; a close that failed keeps all three, unless the Orca terminal is already gone. At the end of a done run with no needs, pending or blocked packages, the wave runner first collects every integrated package tree that still exists (`isolate collect`) and clears its activity stamp, so a read such as `cmp` in it no longer holds the end-of-run merge at `has-children`; a fresh writer lease still keeps its tree. Removal renames the tree aside,
prunes its record, then hands the renamed copy to a detached `rm -rf` and returns
without waiting for it, so a failure leaves either the intact tree at its path or a
`.<name>.orchestra-removing-*` leftover that the next sweep deletes — never a
half-deleted tree that git no longer knows. Before the rename, a hosted worker
session the herdr or Orca host recorded in the tree (`orchestra-host.json` in its
git dir, cleared with the tree's lease and activity stamp when the host closes the session itself) is closed when its pane is gone or its host cannot tell (an open pane makes the removal `busy` instead, `--force` included) — herdr:
`workspace close` in that `orchestra-*` session under orchestra's herdr home, then
`server stop` once no workspace is left in it; Orca: `terminal close --tab` —
best effort within 5 s. A close that fails is reported as `warning` on the
removal (and the sweep row) and never keeps the tree. This holds for every route
built on `isolate remove` (sweep, `--session` and the SessionEnd hook, `/cleanup`,
the host's own cleanup) and for `isolate refresh`, which closes it before
recreating the tree. A tree that is kept (busy, dirty, skipped, a dry run) keeps
its session, and an adopted tree is only unadopted, so its session stays.

**`isolate merge`** finishes an integration tree: `isolate merge --task <into> -m <message> [--repo] [--json|--text]` first removes every child whose work was integrated (an adopted child is only unadopted, and only when it holds nothing uncollected), and refuses with `has-children` while any child is left. It then squashes the integration tree's changes since it forked from its assembly into ONE commit on the assembly's branch with your message (orchestra's own subjects are refused, as for land), records the merge, and removes the integration tree. Other results: `empty` (nothing to merge; the tree is still removed), `dirty` (uncommitted changes in the integration tree or the assembly), `conflict` (the assembly moved and the changes overlap: merge the assembly's branch into the integration tree, resolve, commit, run merge again), `busy`, `refused`, `absent`, and `error`. Exit 0 for `merged`/`empty`, 1 otherwise, 2 for usage errors.

Other sessions running in the same repo are protected by a heartbeat rather than
by luck: every `agent-exec isolate`/`dispatch`/`route`/`run` command touches
`alive/<session8>` next to the run ledger, and a sweep skips any session seen
within `--live-window` (default 120 minutes). A session with no heartbeat at all —
anything predating this — counts as dead and is reclaimed normally. Users reach
all of it through the `/cleanup` skill.

Task lookup first tries the current session's branch. If absent, a unique
cross-session `orchestra/*/<task>` or legacy `orchestra/<task>` branch is used
and its owner is reported; multiple candidates are an exit-2 ambiguity error,
never a guess. `isolate list` includes `session` and `current` fields, and
`--session` accepts either a full session id or its eight-character prefix.

`isolate diff` and `isolate integrate` mark a task collected implicitly, as a
side effect of the route that already produced the content elsewhere.
`isolate diff --no-collect` is the exception: a mid-run look (the template's
ownership pre-check) that leaves the tree uncollected, so the run-end sweep
keeps it.
`isolate collect` is the explicit verb for content taken out by any other
route — integration worktrees especially, since nothing else ever collects
those. Either way, collection is content-based, not a one-way flag: a
worktree edited again after being collected goes back to being uncollected,
because what was taken out no longer matches what is sitting in the tree.

`isolate remove` compares the worktree's gitignored surface against what `isolate create` originally placed there, using git's collapsed ignored listing where an entire directory counts as one entry. A wholly-new ignored path — a build artifact, a `.env` file, a generated output directory — appears as a new entry and blocks removal, surviving with the tree because orchestra has no record of that addition. By contrast, files created inside carried dependency directories (`node_modules`, `.venv`, `vendor`, `target`, and their peers) do not block removal and are discarded with the worktree. This is deliberate: those directories are copies orchestra made because they are cheap to reproduce; the deliverable they correspond to is the lockfile or manifest, which the collection digest covers; and per-file enumeration of a dependency tree would be both prohibitively slow within the SessionEnd budget and so volatile under ordinary install churn that every worktree would become permanently unremovable.

What `isolate create` does for you, so a worktree is not a downgrade for the worker:

- **carries the user's uncommitted work in** — minus `isolation.exclude_paths`: a staged or untracked `.pnpm-store`/`node_modules` in your checkout is neither carried nor committed — then commits it as that worktree's baseline — so a later `isolate diff` shows the worker's changes and nothing else;
- **copies gitignored dependency directories** (`node_modules`, `.venv`, `vendor`, `target`, …) by copy-on-write clone. ~2s for 83MB/9.5k files, versus minutes and a pile of tokens if every worker re-runs its own install. A project whose build prerequisite is gitignored but not one of the built-in names (a generated WASM package, say) can add it with `isolation.carry_extra: [<dir-name-or-relative-path>]` in `orchestra.yaml` — matched by basename the same way as the built-ins, at the same scan depth. A directory that already exists in the new tree (gtr copy patterns, an Orca setup script) is left as found and reported under `already_present`, never copied on top — that would nest it (`node_modules/node_modules`);
- **refuses to create a tree when the user's HEAD tracks files under an `isolation.exclude_paths` directory**, on the create and dispatch paths: `dispatch` with isolation refuses instead of falling back to the shared tree, and `wave run` refuses to start. The message names each directory with its file count and size, and the two fixes: `git rm -r --cached <dir>` with a `.gitignore` entry and a commit, or `isolation.keep_paths`. The exclude and `max_added_files` guards only stop new files; this covers what the branch already tracks;
- **pins the pnpm store** to pnpm's default store for every process it starts in a linked tree, unless the environment or the tree's own config sets one; see `external-executors.md` for who gets the pin and the exceptions;
- reports `carry_method` (`none`, `clone`, `copy`, `failed`, or `pnpm-gvs`) and, for `copy`/`failed`, a fixed `carry_note`. If carrying fails, a dependency install is paid **ONCE**, by agent-exec or a cheap light-class agent, never per worker and never by an instructor-tier model;
- **installs instead of cloning node_modules in a pnpm repo where the global virtual store is on** (`isolation.pnpm_global_virtual_store`: on by default for pnpm 11+, see below), reporting `carry_method: pnpm-gvs`;
- **reuses one worktree per session and `--task`**, so retry rounds accumulate in one place instead of littering. When `CLAUDE_CODE_SESSION_ID` has a valid eight-character prefix, the branch is `orchestra/<session>/<task>`; without one it remains the legacy `orchestra/<task>`. The session component lives in the branch: it is the one key both backends honour, since gtr names a tree's directory after its branch.
- **goes through `git gtr`** (git-worktree-runner) when installed, so the user's own `gtr.copy.include` patterns and `gtr.hook.postCreate` setup steps apply here too. Orchestra never *writes* gtr config: what it needs is injected for one subprocess via `GIT_CONFIG_COUNT`/`KEY_n`/`VALUE_n`, leaving `.git/config`, `~/.gitconfig`, and the committable repo-root `.gtrconfig` untouched. That includes the directory: `gtr.worktrees.dir` is lent as the tree's home (see **Where trees live** below), so a gtr tree lands where a plain-git tree would, under gtr's own name for it (`orchestra-<session8>-<task>`). A repository's own `git config --local gtr.worktrees.dir` still wins inside gtr; orchestra then discards the tree gtr put elsewhere and creates it with plain git instead. Without gtr it falls back to a plain `git worktree`.
- **takes one machine-wide heavy slot for the checkout** (`throttle.heavy_slots`, `config.md` §10) — only for `git gtr new`/`git worktree add` itself, never for the carry — so a wave starting a dozen trees on a large repository does not write a dozen full trees at once. `isolate remove` holds one for the delete in the same way.

**Where trees live (v0.76.0).** Every tree orchestra creates lives under its state dir, `$XDG_STATE_HOME/claude-orchestra` (default `~/.local/state/claude-orchestra`), never inside or beside your checkout:

- a request's assembly, its integration trees, and the work trees cut from them: in the request workspace, `requests/<request id>/` (§2a);
- every other work tree (an isolated dispatch without a run id, `isolate create` without `--parent`, the herdr host's warm trees): `worktrees/<repo>-<hash8>/<session8>-<task>/`. `<repo>` is the repository's directory name and `<hash8>` the first 8 hex digits of the SHA-256 of the real path of its git common dir, so every checkout and linked worktree of one repository shares the directory and two clones with the same name never do;
- refresh's patch files: `worktrees/<repo>-<hash8>/.patches/`.

Trees made by earlier versions stay where they were, beside the checkout. Their task keeps reusing them, `isolate refresh` recreates one in the new place, and `isolate remove`, `isolate sweep` and the SessionEnd cleanup find old and new trees alike through `git worktree list`, never by location.

**Hiding them in Orca.** Orca lists every `git worktree list` entry of a repository whose `externalWorktreeVisibility` is `show`. One entry in Orca's global settings hides all of orchestra's trees in every repository: add `{"id": "claude-orchestra", "rootPath": "/Users/<you>/.local/state/claude-orchestra"}` to `customWorktreeVisibilitySources`. The `rootPath` must be absolute (no `~`). The same entry also works in a single repository's settings. One rootPath covers everything only with the default locations: with `XDG_STATE_HOME` set, use `$XDG_STATE_HOME/claude-orchestra`, and if you moved the request root (`isolation.request_root` or `$ORCHESTRA_REQUEST_ROOT`), add it as a second source. The worktrees the Orca host creates for its own sessions are Orca's and stay visible by design.

**pnpm global virtual store.** `isolation.pnpm_global_virtual_store` takes `"auto"` (the default), `true` or `false`. `auto` turns it on in a repository whose pnpm (the one that runs in the project, corepack and `packageManager` pins honoured) is 11 or later (the first major that reads `pnpm_config_*`); `true` and `false` force it, set in the repository's `.claude/orchestra.yaml` or `.claude/orchestra.local.yaml`. `agent-exec doctor` shows the verdict and why (`pnpm_gvs: {setting, on, reason}` in `--json`), so an `auto` that stayed off is visible before a run. With the setting on, an orchestra tree (one orchestra created or adopted, marked by `orchestra-baseline` or `orchestra-adopted` in its git dir; the rule is below) gets no `node_modules` cloned inside any of its pnpm projects — every directory holding `pnpm-lock.yaml`, the root or a package with its own workspace — (other carry dirs and files still are): orchestra trees are disposable, so agent-exec removes whatever `node_modules` is there (a symlinked one as a link, never followed) and runs `pnpm install --frozen-lockfile --offline` in each project, sorted and one at a time, with `pnpm_config_enable_global_virtual_store=true` (pnpm 11 and later read `pnpm_config_*`, not `npm_config_*`), retries once online, and falls back to the clone with the failure in `carry_note` (timed in the trace as fs `pnpm install (gvs)`). Measured on a 31-package monorepo: node_modules 138,604 entries / 1.3 GB / 46 s clone / 19 s delete becomes 2,426 entries / 4.6 MB / 3.6 s install / 0.2 s delete. A pnpm run without the switch rebuilds a global tree as classic (`pnpm install`, and `pnpm run`/`pnpm test` too), so every process orchestra starts in such a tree carries it, unless the tree's layout is classic (the per-process rule below): CLI executors (through the sandbox's child env), check commands (`agent-exec check` and its pre-existing-failure baseline tree, wave verify, integration gates and their `ensure` installs), `isolate integrate --verify`, `wave run --full` and its bisection, `--on-green` (its green tree is installed the same way), Orca-hosted sessions (on the command line) and herdr panes (per package: each workspace gets the switch for its own tree, decided per package tree, so a setting change takes effect for the next package start even on a running herdr server). A tree counts when orchestra created or adopted it (its own git dir holds `orchestra-baseline` or `orchestra-adopted`; never your main checkout, never a linked worktree you made with Orca, gtr or `git worktree add`, never an Agent-tool `isolation: 'worktree'` tree) and it holds at least one pnpm project. A process gets the switch only when none of the tree's pnpm projects has a classic layout: `<project>/node_modules/.modules.yaml` `virtualStoreDir` resolving (relative to that node_modules) to `<project>/node_modules/.pnpm`. Switching a classic node_modules is not reliable (pnpm 12.9.1 moved only the root to the global layout and left each package's `node_modules/<dep>` links pointing into the emptied `node_modules/.pnpm`, so modules went missing), so a classic node_modules in an orchestra tree (the carry's fallback copy, a manual reinstall) is kept and gets no switch. The carry install itself is unchanged: it removes node_modules and installs under the store. With the setting off (or pnpm 10 and older) `node_modules` is cloned as before, and a clone whose links dangle (a global-layout `node_modules` cloned to another depth points nowhere) is removed and reinstalled in that project. Workers may not symlink into another task's tree (the worker-tree guard denies `ln -s` there and points at installing in their own tree). Claude Code worker subagents run Bash themselves, so the session env covers them: the SessionStart hook appends orchestra's block to `CLAUDE_ENV_FILE`, which Claude Code runs in front of every Bash command of the session, subagents' included; in a linked worktree (`.git` is a file) whose shell does not already carry the switch, it evals `agent-exec hook tree-env`, which prints the switch's exports for an orchestra tree under the rule above and nothing otherwise (`auto` counts as on there: the tree's own layout decides). The command itself is never changed. Without it a worker's `pnpm install` or `pnpm test` would rebuild the classic layout in its tree. Caveats:
- *Phantom dependencies.* The global layout hoists nothing a package did not declare; a project that relies on hoisting fails there. Declare the missing dependency with `packageExtensions` in `pnpm-workspace.yaml`, or set `pnpm_global_virtual_store: false` in that repository's `.claude/orchestra.yaml` / `.claude/orchestra.local.yaml`.
- *Broken links after a switch.* A tree that was switched while a classic layout was still in it fails with `Cannot find module`: the root `.modules.yaml` `virtualStoreDir` points under the store's `links`, while package links point into `node_modules/.pnpm`. Recovery: remove every node_modules in that tree (`find . -name node_modules -type d -prune -exec rm -rf {} +`) and run `pnpm install --frozen-lockfile` once.
- *`CI=true`.* pnpm turns the global virtual store off under CI. Orchestra leaves `CI` alone and prints one warning per process.
- *Shared links.* Package directories live under the store's `links`, SHARED by every worktree: editing a file under `node_modules` changes it for every tree and for you. `hooks/lib/dependency-edit.ts` denies Edit/Write/MultiEdit/NotebookEdit under a `node_modules` path segment to workers (subagents and wave-hosted sessions; never the instructor's main thread), always, with or without the setting. Bash writes (`>`, `cp`, `sed -i`, interpreters) are not caught; that residual risk is accepted.
- *Lifecycle scripts.* The install runs as agent-exec itself, unsandboxed, as an install in your checkout would.

**mise trust.** A process orchestra starts in a linked worktree whose root holds a mise config (`mise.toml`, `.mise.toml`, `mise.local.toml`, `.mise/config.toml`, `mise/config.toml`, `.config/mise.toml` or `.tool-versions`) gets `MISE_TRUSTED_CONFIG_PATHS` with that worktree appended to any value it already has, so mise reads the tree's `[env]` and tool versions without a "not trusted" error at every prompt. It is set only when `mise` is on your PATH and `mise trust --show` in your main checkout reports its config as trusted; orchestra never runs `mise trust` and never writes mise's trust store. The same entry goes to the CLI executors' child env, check commands (`agent-exec check`, wave verify, integration gates), `isolate integrate --verify`, `--on-green`, Orca command lines and herdr workspaces, decided per tree by one helper. A main checkout that mise does not trust gets nothing, and a worktree with no mise config gets nothing.

A second layer backs this up: `hooks/guards/worker-vcs.ts` denies destructive VCS commands from *subagents* against a non-`orchestra/*` branch (`enforcement.worker_vcs`, on by default). Inside its own worktree a worker may reset freely — there is nothing there but its own work. The main thread is never affected. A third layer covers everyone, the main thread included: `hooks/guards/land.ts` (`enforcement.orchestra_merge`) denies merging, rebasing, resetting, cherry-picking, pulling, pushing, `update-ref`, or branching from an `orchestra/*` branch outside an orchestra worktree, and merging an Agent `worktree-*` branch except `--ff-only`, also inside shell loops, `xargs` and variable operands; it names `agent-exec isolate land` (escape `[orchestra:allow-orchestra-merge: <reason>]`).

**The stash stack is shared.** `refs/stash` is one stack for every worktree of a repository, so parallel workers that `git stash`/`pop` take each other's entries — observed swapping two workers' changes between their worktrees. `hooks/guards/worker-vcs.ts` therefore denies stash push/pop/apply/drop to workers even inside their own orchestra worktree. Workers do have real reasons to set changes aside (confirming a new test fails without the fix, checking a staged subset alone, checking whether a failure predates them), so give them the per-worktree equivalent: `agent-exec shelf push [--keep-index] [-- PATH...]` / `shelf pop`, whose entries live in the worktree's own git dir. Say so in every worker prompt: CLI executors (pi) run outside Claude's hooks, so the guard cannot stop them.

**When isolation is genuinely not available** — no repository at all, or a phase that must run in place — say so in the plan, and fall back to §1's discipline: snapshot before the first worker, and never `checkout .`/`reset --hard`/`clean` the user's work.

## 1. Checkpointing: the run always has somewhere to fall back to

**Before the first worker touches anything, establish a baseline.**

- If the tree is a git repository, record the baseline commit (`git rev-parse HEAD`) and note whether the tree was dirty. If jj is colocated, `jj op log` already gives you an operation to restore to; nothing extra is needed.
- **If there is no repository at all, create one.** `git init` plus one baseline commit costs nothing and buys the entire rollback story. Do this rather than declining to checkpoint — but say so in your final report, because it is a change to the user's directory.
- If the tree was dirty at baseline, treat the user's uncommitted work as sacred: never `checkout .`, `reset --hard`, or `clean` it away. Snapshot it (a `git stash create` object, a jj snapshot, or a baseline commit on an agent branch) before any worker runs, and restore only paths the workers themselves wrote.

**Snapshot between attempts, not just at the end.** After each worker attempt — pass or fail — capture the tree. This is what makes the two most valuable things possible:

1. **A reliable diff for the reviewer.** `git diff <baseline>..<attempt>` (or `jj diff -r <op>`) tells the reviewer *exactly* what changed, instead of the reviewer inferring the worker's footprint from its prose report. A reviewer working from a real diff catches unrelated edits, stray files, and quiet deletions that a spec-only review structurally cannot.
2. **Discardable failures.** When a retry makes things worse, roll that attempt back to the last good snapshot instead of asking the next worker to untangle it. Compounding half-fixes across three retries is one of the main ways a pipeline burns rounds without converging.

**Who does what.** Workers never touch VCS state — `orchestra-light`/`orchestra-deep` are explicitly forbidden from committing. Snapshots, rollbacks, and merges belong to the supervising layer (the Workflow script's own steps, or `orchestra-delegate`). Keep them on agent-owned branches (`agent/<task>-<attempt>` or similar); **Never rebase or push the user's branch, and never merge into the default branch, without an explicit request in the current turn.** The one commit orchestra makes on the user's side is the land (§1a): under `isolation.land: auto` (the default) agent-exec makes it itself when a run finishes green, never on the default branch; under `ask`, only when the user asks.

**Recovery.** If work is lost anyway, jj's operation log (`jj op log` → `jj op restore`) recovers states that git alone would not, including uncommitted working-copy snapshots. That is precisely why keeping jj colocated is worth it even in a git-first repo. It covers the **main** tree only: jj refuses to run inside a git linked worktree ("Cannot create a colocated jj repo inside a Git worktree" as of jj 0.45), and its own `jj workspace add` creates a directory with no `.git`, which `agent-exec isolate`, gtr, and every git-based executor cannot use. So jj is not a per-worktree stash replacement either; inside a worker's worktree that job is `agent-exec shelf`.

## 1a. Branch hygiene: messy underneath, clean on top

Create as many descendant branches as the work wants — per task, per attempt, per variant, nested arbitrarily deep. Cheap snapshots are the whole point, and there is no reason to be frugal with them mid-run.

**The branch that becomes the PR is the exception.** It carries the deliverable and nothing else: no per-attempt checkpoints, no rejected variants, no scratch commits, no spec or worker-only files, no revert-of-a-revert churn. Build it by applying the *accepted diff* onto the baseline — squash, or cherry-pick a reconstructed set of focused commits (implementation / tests / docs separately when that helps review) — rather than by merging the working branch's history wholesale. If a task commit mixes accepted deliverables with context-only files or rejected paths, reconstruct it; do not cherry-pick it as-is.

`agent-exec isolate land -m <paragraph>` builds that squashed commit for the common case. From the user's checkout it takes the calling session's request's assembly for this repository (else the only open request that has one, from any session; with several open, refused until you pick one with `--request <id>`), squashes the assembly's baseline..HEAD into one commit on the checked-out branch, under the user's git identity and the given message, fast-forwards the branch to it, and then removes the assembly. An assembly that still has integration trees is refused (`has-children`) until they are merged or discarded. When the assembly's last live tree is gone, the request ends and its workspace is removed (§2a). With `--uncommitted include` the land takes only the assembly's own changes, and it refuses only when the user's still-uncommitted files overlap what it lands (§2a). Only an assembly lands: an integration tree is refused with the `isolate merge` command to run first, and a work tree with the `isolate integrate` one. `--path <worktree>` does the same for any other linked worktree of the repository — an Agent-tool `isolation: 'worktree'` tree above all — taking its whole content (committed and uncommitted, minus `isolation.exclude_paths`, without touching that tree's index or branch) from the fork point (`git merge-base` of your HEAD and the tree's), or from `--baseline <ref>`; both sources are `refused` when the change adds more new files than `isolation.max_added_files` or touches an excluded path. Reconstructed focused commits remain a manual alternative when the review benefits from them. Under `isolation.land: auto`, `isolate land` itself uses the same branch policy (`--feature <name>` picks the slug; default the request id, or the `--path` directory name); the feature branch is made with `git branch` + `git symbolic-ref`, so no checkout hook runs and the working tree is untouched; a land that does not succeed takes back the branch it made and returns to the default branch. `isolate merge` also takes `--feature` (default its `--task`).

**Landing (`isolation.land`, default `auto`).** A finished, green run lands its result on the user's checkout by itself; do not ask first. `wave run` lands right after its end-of-run merge, with the plan's `commit_message`; `agent-exec isolate merge --task <into> -m "<message>"` lands right after the merge, with its own message, so write that message in the repository's commit convention (Conventional Commits unless the project says otherwise). The land goes onto the checked-out branch, except when that is the repository's default branch (`main`, `master`, `origin/HEAD`'s target or `init.defaultBranch`): agent-exec then creates and switches to `feature/<slug>` (the slug from the run id; `-2`, `-3`, … when taken) and lands there, so nothing lands on the default branch by itself. Tell the user the branch and commit it landed on. Pushing, and merging into the default branch, still need the user: ask before either and never do them on your own.

A land that cannot go ahead changes nothing and is reported: a `land` need from `wave run`, exit 1 with the reason from `isolate merge`. Fix what is yours to fix; when the user's own uncommitted files block it, name them and ask the user to commit or set them aside (never commit, stash or discard them yourself); then run the command the need names (`agent-exec isolate land --request <id> --feature <slug> -m "<message>"`).

`isolation.land: ask` turns this off: agent-exec lands nothing by itself, the merge and the wave report say `land: ask`, and you land only when the user asks, with `agent-exec isolate land -m "<message>"` from their checkout, onto whatever branch is checked out. Set `ask` (per repository in `.claude/orchestra.local.yaml`) only when the user says so.

**Clean up when the run ends.** Delete the worktrees and agent branches you created once the deliverable is integrated and the user confirms nothing more needs inspecting — but verify each exact target first, and never use a glob, an unresolved variable, or a recursive delete rooted anywhere near the repository root or the home directory. Keeping the artifacts until that confirmation is deliberate: they are the only record of what was tried. The SessionEnd cleanup hook already does this part automatically for every worktree marked collected; whatever it leaves behind at session end is, by construction, the uncollected worktrees — the ones still worth a manual look before you delete them yourself.

## 2. Worktrees: isolate so you can be aggressive

`agent()` accepts `isolation: 'worktree'`, which gives that Claude subagent a fresh git worktree. Such a tree belongs to Claude Code (branch `worktree-agent-*`, or `worktree-wf_*` from a Workflow, under `.claude/worktrees/`); `isolate integrate` cannot reach it; land its result at run end with `agent-exec isolate land --path <worktree> -m <msg>` (on the user's request under `isolation.land: ask`), one tree at a time; never merge its branch. `agent-exec dispatch --isolate` (§0) creates one itself — `agent-exec dispatch --isolate` (§0) creates one itself — for CLI executors, which `agent()`'s option cannot reach, *and* for the routes it hands back as `status: "delegate"`, where you make the `agent()` call. On that delegate path the tree already exists and the directory to work in is reported as `isolation.workdir` (fall back to `isolation.path` when `workdir` is absent): point the worker (and the reviewer, and every correction round) at that path instead of opening a second worktree, which would start from a fresh checkout without the carried-in uncommitted work and without the previous round's files. Passing neither is what silently exempts Claude-routed workers from isolation while CLI-routed ones stay isolated — see `SKILL.md` §5. Beyond the safety case in §0 — where isolation is simply the default on a dirty tree — isolation also removes the constraint that has been shaping every parallelism decision in this playbook so far.

The base rule elsewhere in the skill (`authoring.md` §1) is *partition file ownership so parallel workers never collide*. That rule is correct for same-tree runs and it is also a real limit: it forbids parallelizing exactly the work that is most tangled, and tangled work is usually the slow work. Worktree isolation lifts the limit — collisions become merge decisions instead of silent corruption.

**Use worktree isolation when:**

- the tree holds uncommitted work — this one is the default and needs no deliberation (§0);
- two or more tasks genuinely need to touch overlapping paths, and splitting them would be artificial;
- a task is exploratory enough that you want its failure to be free (delete the worktree, nothing else moved);
- you are running competing implementations (§3);
- a long-running task should not block quick ones from mutating the same files.

**Parallel-with-integration is the default.** Run independent tasks concurrently. If their paths overlap, keep them parallel in isolated worktrees and have the supervisor integrate them after completion:

```text
agent-exec isolate integrate --tasks <a,b,c> [--repo <path>] [--into <id>] [--uncommitted include|ignore]
                [--on-conflict keep|skip|stop] [--verify <cmd>] [--verify-timeout <sec>]
                [--bisect] [--bisect-max <n>] [--lock wait|fail]
                [--lock-timeout <sec>] [--json|--text]
```

`--tasks` is required and takes comma-separated orchestra task IDs, applied in that order. `--repo` defaults to cwd. `--into` names an integration tree of the calling session's request, cut from the assembly's HEAD when it is created (§2a); an assembly is refused as a target (status `error`). `--onto` is gone: passing it exits 2 with a message pointing here. `--uncommitted` decides the request's assembly when the checkout has uncommitted changes (§2a, exit 9 until it is given). It is finished with `agent-exec isolate merge`, which removes it. A task whose tree is another integration tree's child is not applied; it is reported `foreign` with a reason, and its source stays uncollected. `--json` (default) or `--text`; passing both is a usage error. Same-file edits are not a reason to serialize. The only legitimate reason to serialize is a real dependency in which a later task must consume an earlier task's output or state.

**`--lock`** serializes integrations into one target. Every integrate holds an exclusive `fcntl.flock` on `<git common dir>/orchestra/integrate-<sanitized --into id>.lock` for its whole run, verify and bisect included; the file's content (holder pid and ISO time) is informational only. `--lock wait` (default) blocks up to `--lock-timeout` seconds (default `900`); `--lock fail` does not wait at all. Failing to acquire returns status `"locked"` — JSON `{"status": "locked", "into": "<id>", "holder": "<lock file content or null>", ...}`, one line with `--text` — and **exit code `6`**. Parallel workflows, a programme scheduler and a hand-run integrate can therefore share one integration target without corrupting it; do not add `mkdir`-style locks in integrator prompts.

**`--on-conflict`** controls what a conflicting task's apply leaves behind (default `keep`, unchanged from the base behaviour above): `keep` commits the conflict markers and moves on (nothing here changes the JSON shape). `skip` instead rolls the integration tree back to the commit just before that task's apply (a hard reset plus a clean, never a stash) and continues with the next task — the conflicting task's `status` stays `"conflicted"` but gains `"rolled_back": true`, and its source worktree is *not* marked collected, since its work never actually landed. `stop` does the same rollback and then marks every task after it `"status": "skipped"` without attempting them. A rollback that does not leave the tree clean at the pre-task HEAD reports `"rolled_back": false` and skips the remaining tasks under either policy, so nothing piles onto a dirty tree.

**Commits run with the repository's hooks off.** Every commit orchestra makes itself — each `orchestra integrate <task>` commit, a bisect's `orchestra revert <task>`, and `isolate create`'s baseline commit — runs with `--no-verify` and `LEFTHOOK=0`/`HUSKY=0` in its environment (for the hooks `--no-verify` does not cover, such as lefthook's `prepare-commit-msg`), bounded to 120 s per git step (a step killed at that deadline has the `index.lock` it left removed — only one no older than the step's start, never a lock another process held — with one stderr line naming it, so the rollback below can run). A repository's pre-commit lint or typecheck therefore never decides what lands: verifying the integrated result is `--verify`'s (the wave gate's) and `--full`'s job. A commit that still fails (an unwritable index, a lock, the timeout) is checked, never ignored: that task's apply is rolled back exactly like an `--on-conflict skip` conflict (back to the pre-task HEAD, nothing staged or untracked left), it gets `"status": "commit-failed"` with the first 20 lines of git's output as `"reason"`, its source worktree is *not* marked collected, and the next task integrates from the clean HEAD as usual; if the rollback itself leaves the tree dirty, every later task is `skipped` instead. A failed revert commit is undone the same way, the task gains `"revert": "commit-failed"`, and bisection stops there. A baseline commit that fails makes `isolate create` return `status: "error"` and discard the half-made tree (the user's checkout is never touched).

**`--verify <cmd>`**, once every task has been processed, runs `cmd` (via `/bin/sh -c`, cwd the integration worktree) and folds a `"verify"` object into the result — absent unless `--verify` was passed:

```text
"verify": {"status": "pass" | "fail" | "skipped", "exit": <int|null>, "seconds": <float>,
           "timed_out": <bool>, "excerpt": "<failure excerpt or \"\">",
           "baseline": "pass" | "fail" | null, "reason": "<why skipped, else \"\">"}
```

`--verify-timeout` (default `3600`) bounds it; a timeout kills the command's whole process group and counts as `fail`. Verify is `skipped` (never run) in two cases: any task conflicted under `--on-conflict keep` (`reason: "conflict markers committed"` — the tree isn't safe to verify), or no task in this invocation actually applied (`reason: "nothing applied"`).

After every verify command, including bisect probes, the integration tree is restored with `git reset -q --hard HEAD` and `git clean -fdq` when dirty (ignored files survive); the `verify` object reports the summed `dirtied` file count.

**`--bisect`** (requires `--verify`; passing it without `--verify` is a usage error, exit `2`) turns a verify failure into an automatic culprit hunt, up to `--bisect-max` rounds (default `3`): it first checks `verify` against the integration branch's tip *before this invocation applied anything* (`verify.baseline`) — if that was already red, nothing gets reverted. Otherwise it binary-searches this invocation's applied task commits for the first one verify fails at, reverts it (`git revert`, orchestra identity, message `orchestra revert <task>`), and re-checks the tip; a reverted task's `status` becomes `"reverted"` with a `"verify_excerpt"`, and its source worktree's collected marker is cleared so `isolate sweep` keeps it. If the revert itself conflicts, it's aborted, the task gains `"revert": "conflicted"`, and bisection stops there (a revert whose commit fails: `"revert": "commit-failed"`, see above). The integration worktree always ends back on its branch, attached, never mid-revert.

Skip worktree isolation when the tree is clean and ownership partitions cleanly and cheaply; that is an isolation choice, not a reason to serialize independent tasks.

**Design note — backend choice, not a requirement.** Git worktree is an
implementation choice here, not a requirement. The requirement is an isolated
writable view that is cheap to create, cheap to discard, and diffable at the
end; git carries real overhead, and agent-oriented alternatives are active
work. On a CoW filesystem, cloning the whole repository directory (including
`.git` and ignored dependency directories) is one O(1) operation, strictly
cheaper than materialising tracked files with `git worktree add` and copying
ignored directories separately; `copy_tree_fast` is already that primitive.
The `isolate create/list/diff/remove/integrate` surface is deliberately
backend-shaped so this primitive can be swapped without changing callers.
This note exists so the current choice is not mistaken for a settled one.

**Why this subcommand exists.** Merging parallel worktrees by hand means pulling diffs and conflict text into the instructor's context — forbidden by §1's code of conduct. `isolate integrate` mechanizes the merge instead and reports only structured JSON, so the instructor can fold parallel work back together without ever reading a patch. A conflict stops being something the instructor resolves inline; it becomes a delegatable follow-up task ("resolve these files under this contract") for a `standard`-class worker.

**Output (stdout JSON, the default; `--text` prints a compact human summary of the same data):**

```text
{"status": "ok" | "conflicted" | "commit-failed" | "error",
 "integration": {"task": "<id>", "branch": "<branch>", "path": "<worktree path>"},
 "onto": "<sha>",
 "tasks": [{"task": "<id>", "status": "applied" | "conflicted" | "commit-failed" | "missing" | "empty" | "foreign",
            "files_changed": <int>, "conflicts": [{"file": "<path>", "hunks": <int>}]}],
 "note": "<one short human-readable sentence>"}
```

Per-task `status` is one of `applied` (clean), `conflicted` (left for inspection or a follow-up task, see below), `missing` (that task's worktree didn't exist — reported, not fatal, and the rest still run), `empty` (diff was empty, `files_changed` 0), `foreign` (the task belongs to another integration tree; not applied, not collected), `commit-failed` (its integrate commit failed and was rolled back, see above), plus two that only appear under the flags above: `skipped` (`--on-conflict stop`, never attempted) and `reverted` (`--bisect` undid its commit).

**Top-level `status` priority** (highest wins): `verify-failed` (the `--verify` command failed, whether or not `--bisect` ran) `>` `conflicted` (any task conflicted, rolled back or not) `>` `commit-failed` (a task's integrate commit failed) `>` `reverted` (`--bisect` reverted a commit and verify now passes) `>` `refused` (only when the rest would be `ok`: a task exceeded `isolation.max_added_files` and was skipped) `>` `ok`.

**Exit codes:** `0` — `status: "ok"`. `1` — `status: "conflicted"`; a normal, expected outcome, not a failure. `2` — usage error (missing/duplicate/unknown flags, `--tasks` absent, both `--json` and `--text`, `--bisect` without `--verify`, or an invalid `--on-conflict`/`--verify-timeout`/`--bisect-max` value). `3` — environment error (not a git repository, integration tree could not be prepared), `status: "error"`. `4` — `status: "verify-failed"`. `5` — `status: "reverted"`. `6` — `status: "locked"` (see `--lock`). `7` — `status: "refused"`: everything else was ok, but at least one task added more new files than `isolation.max_added_files` and was not applied (its entry has `status: "refused"` and a `reason`; its source tree is kept uncollected). `8` — `status: "commit-failed"`: at least one task's integrate commit failed and was rolled back (its entry has `status: "commit-failed"` and git's output as `reason`; its source tree is kept uncollected). `9` — `status: "uncommitted"`: the checkout has uncommitted changes that a request's new assembly would carry, and no `--uncommitted include|ignore` was given (§2a); nothing was created.

**Hard guarantees:** never prints patch text, diff hunks, or file contents — only paths, counts, and the enum fields above; never modifies the user's working tree, index, HEAD, or current branch — all work happens inside the integration worktree; a task whose worktree is missing is reported and does not abort the run; a task whose diff is empty is reported `empty`; under the default `--on-conflict keep`, conflicts leave the integration worktree in place and never roll back tasks that already applied cleanly; the integration worktree always ends attached to its own branch, never detached and never mid-revert, even on a `--verify` timeout or an aborted `--bisect` revert.

**After the workers finish, the supervisor integrates.** Run the command above with the task IDs in integration order, then re-run verification on the integrated result (§4) — a per-worktree PASS does not imply the integration passes, and verifying the integrated tree stays a separate, mandatory step. Any `conflicted` task's files are exactly what a follow-up resolution task needs named as its scope.

**Refreshing a stale task worktree.** A task worktree created early in a long run can end up sitting on a base that keeps falling further behind (a checkpoint commit, another integration round). `isolate refresh` moves that task's own work onto a newer base without losing it:

```text
agent-exec isolate refresh --task <id> [--repo <path>] [--onto <ref>] [--session <id>] [--json|--text]
```

`--onto` defaults to `HEAD` (see below for a tree with a parent). Internally it patch-izes the task's current diff, writes the patch to disk, recreates the worktree at the new base (same branch name, same carried gitignored dependency dirs), and re-applies the patch — left uncommitted, exactly like a worker's ordinary edits. Already on `--onto`? `status: "unchanged"`, nothing touched. A conflict is reported the same way `integrate` reports one (`status: "conflicted"`, `conflicts: [{"file", "hunks"}]`, exit 1) with the conflict markers left in the tree for inspection; the patch file survives on disk either way, so the work is recoverable even if something after the write goes wrong. Refuses integration trees and assemblies. Without `--onto`, a tree with a parent moves onto its parent's HEAD (otherwise HEAD of the checkout); the recreated tree keeps its parent. A refresh whose parent tree is gone is refused before anything is touched.

**Adopted (external) worktrees.** A worktree created outside orchestra (for example by Orca, on its own branch name) can be registered as a task so `check --task`, `integrate --tasks`, `collect`, `diff` and `refresh` reach it by task id:

```text
agent-exec isolate adopt --task <id> --path <worktree> [--parent <task id>] [--baseline <ref>] [--repo <path>] [--session <id>] [--json|--text]
agent-exec isolate unadopt --task <id> [--repo <path>] [--session <id>]
```

`adopt` records a marker in the worktree's git dir and a baseline (default: the tree's current `HEAD`). It refuses the main worktree, an orchestra-created tree, a path that is not a worktree of the repo, and a task id that already resolves elsewhere (`exit 3`); re-adopting the same path is `exists`. `--parent` records the adopted tree as a child of an integration tree (the Orca host does this for its package trees), so that tree counts it until it is unadopted; a parent that is not an integration tree is refused (exit 3). The tree is never owned by orchestra: `isolate refresh` works **in place** (`git reset --hard <onto>`, `git clean -fd`, re-apply the saved patch, result carries `"in_place": true`; the directory and branch are never removed, since a live session is sitting in it), `isolate remove` (even `--force`) only unadopts and reports `unadopted`, and `isolate sweep` reports it as `external` and leaves it alone. `unadopt` removes the markers only; files and the worktree are untouched.

## 2a. Request workspaces

A user request gets one place that holds its trees: a plain directory outside the user's checkout, with an assembly (the repository's finished product) and the integration trees that feed it. Keeping the whole request in one directory means its state can be listed, landed or discarded as a unit, and nothing about it lives in the user's checkout until it is landed (when the run finishes green under `isolation.land: auto`, on the user's request under `ask`).

The workspace is `<request root>/<request id>/`, a plain directory (not a git repository) holding `request.json`. The request root is `$ORCHESTRA_REQUEST_ROOT` when set (tests and sandboxed runs), else `isolation.request_root` from config (absolute or `~/...`; set it in your user layer, `~/.claude/orchestra.yaml`), else `$XDG_STATE_HOME/claude-orchestra/requests`, else `~/.local/state/claude-orchestra/requests`. The request id is `<yyyymmdd>-<session8>`, where session8 is the first eight characters of the Claude Code session id, or `local` outside a session; `-2`, `-3` are appended when that id is taken. A session has one open request.

Inside the workspace, `<ws>/<repo>/` is the repository's assembly (named after the main checkout's directory, `-2` on a clash), and `<ws>/.integration/<repo>/<into>/` holds its integration trees. Work trees cut from those integration trees live in `<ws>/.work/<repo>/<session8>-<task>/`; a work tree with no integration parent goes to the repository's `worktrees/<repo>-<hash8>/` (see **Where trees live**).

The workspace is created lazily, by the first command that needs it, from the user's checkout HEAD: `isolate request start [--into <id>]`, `wave run --into`, `isolate integrate --into`, and an isolated dispatch with a run id (`--isolate always|cli` with `--run-id`, its workdir in the user's checkout). The assembly's task id is the request id.

```bash
agent-exec isolate request start [--into <id>] [--uncommitted include|ignore] [--repo <path>]
agent-exec isolate request show [--request <id>]
agent-exec isolate request list
```

`request start` exits 0 when the workspace is ready, 1 when creation is refused for uncommitted changes, and 3 on error; its JSON carries `request`, `dir`, `assembly`, `task`, `uncommitted`, `files` and `created`, plus `into`, `integration` and `head` when `--into` is given. `request show` describes the session's open request (each repository's assembly, its integration trees and their open children) and exits 1 when there is none. `request list` shows every open request.

**Uncommitted changes decide at creation only.** Creation looks at the checkout's tracked edits and untracked files, leaving out excluded paths and carry files. If there are any, creation refuses with status `uncommitted` and lists them: `isolate request start` exits 1, `isolate integrate` exits 9, `wave run` reports an error of kind `uncommitted` (exit 3), and `dispatch prepare` or `dispatch` exits 1 and names the `request start --uncommitted` command to run. Then choose:

- `--uncommitted include` makes the changes the assembly's baseline, recorded by the marker `orchestra-included` as the HEAD they sat on. Workers build on them, and `isolate land` lands only the assembly's own changes, refusing only when the user's still-uncommitted files overlap what it lands.
- `--uncommitted ignore` starts the assembly at HEAD. Land refuses while tracked files are dirty, as always.

Choose `include` when the work builds on those changes (the request refers to code only they contain, or they touch the files the task changes), and `ignore` when they are unrelated scratch or other work in progress. When unsure, ask the user in one line naming the paths. Never commit, stash or discard the user's changes to get past this.

`--into <id>` (of `wave run`, `isolate integrate` and `isolate request start`) names an integration tree of the calling session's request, cut from the assembly's HEAD when it is created. An existing tree of that name is reused, and an assembly is refused as the target. Trees made before requests existed stay parentless and have no assembly, so they can be reused but never merged or landed; `isolate remove --task <id> --force` discards them. An old integration tree can no longer be landed, and it is kept until `--force`.

Without a run id, `dispatch --isolate always --task <id>` keeps today's tree: cut from the checkout, uncommitted work carried, no parent. Its work joins a request through `isolate integrate --tasks <ids> --into <id>`. `--isolate auto` never goes through a request.

A request ends, and its workspace is removed, once none of its assemblies is alive: when its last assembly is landed, or discarded with `isolate remove --task <request id> --force`. Nothing sweeps request directories on its own.

## 3. Competing implementations: conflict as signal

When a task is high-risk, under-specified in an interesting way, or has more than one defensible approach, dispatch **N workers on the same contract in separate worktrees** and let the supervisor pick.

```javascript
// Same contract, independent worktrees, deliberately no shared state.
const variants = await parallel(
  ['a', 'b', 'c'].map((v) => () =>
    agent(task.workerPrompt, {
      label: task.id + '-variant-' + v,
      agentType: 'orchestra:orchestra-deep',   // or model: 'sonnet' / the pipeline's dispatchClass(...)
      isolation: 'worktree',
    }),
  ),
).then((r) => r.filter(Boolean))
```

Then run the *same* adversarial test suite against every variant and select on evidence, not on prose. What makes this worth the tokens is not just "pick the best one":

- **Divergence localizes risk.** Where independent implementations agree, the spec was clear. Where they disagree, the spec was ambiguous — and that disagreement is a defect report about your *contract*, delivered before the bug ships. Feed it back into the contract rather than just picking a winner.
- **A shared test suite finds bugs no single implementation would reveal.** A case where variant A passes and variant B fails is a boundary the spec did not pin down; a case where all variants fail the same way is usually a bad test or a misread requirement.
- **Merging beats choosing.** Often the right output is variant A's structure with variant B's edge-case handling. Say so explicitly in the correction packet for the final pass instead of silently accepting one whole variant.

**The cost is real: N× the implementation tokens, and worktree setup on top.** Spend it deliberately — on the security-sensitive core, the algorithm nobody is sure about, the interface everything else will depend on. Do not make it the default shape; most tasks have one obvious implementation and competing on them is pure waste. Two variants is usually enough to expose divergence; three is the practical ceiling.

## 4. Verify on a context-free tree

A worker's tree contains things the deliverable does not: the spec you handed it, scratch notes, fixtures it created to try something. That is how a phase passes review while shipping nothing — the check succeeds because a file that only exists in the *worker's* context is satisfying it.

So before accepting a phase, run the full verification (fresh dependency install, build, static checks, tests) on the **integration tree**, which was created from the baseline and contains only the accepted diff — never from the worker's context. Confirm `git status` is clean there and that no generated output or dependency directory leaked into the accepted diff. Omissions that every in-tree check missed show up immediately here.

## 5. Front-load approvals

Workers dispatched to a CLI executor run **non-interactively**. A permission prompt they cannot surface does not become a question — it becomes a stall, and you pay for the whole run before noticing.

So before launching a phase, budget its approvals in one batch: worktree creation at the exact paths you will use, snapshot/commit on `agent/*` branches only, dependency install from an existing lockfile, and whatever test/build commands the contracts name. Keep these at action time regardless: adding or upgrading dependencies, anything that touches the user's branch, pushing or opening a PR, deleting worktrees or branches, and any destructive filesystem or VCS command. If a new approval turns out to be necessary mid-phase, pause at a worker boundary and batch the rest — don't broaden a permission just to keep one worker alive, and don't grant a prefix that would allow more than the operation you actually reviewed.
