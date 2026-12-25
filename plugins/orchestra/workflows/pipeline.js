export const meta = {
  name: 'pipeline',
  description: 'Light-class implementation per task (executor resolved by agent-exec route/dispatch - Claude Haiku first, pi as fallback), a machine gate (agent-exec gate) runs the ownership, frozen and verification checks, one judgement review runs after a green gate, and a correction round follows each red gate or failed review; only structured verdicts return.',
  whenToUse: 'Run a batch of orchestra tasks (args: { runId, tasks }) through the cost-tiered implement-verify-retry pipeline and get back structured verdicts.',
  phases: [
    { title: 'Size gate', detail: 'refuse oversized, unowned or unverified tasks before any dispatch' },
    { title: 'Implement and verify', detail: 'routed worker, machine gate (agent-exec gate), one judgement review after a green gate, correction rounds' },
    { title: 'Cleanup', detail: 'integrate passing tasks, sweep the run worktrees and report usage' },
  ],
}

// --- Verdict schema: forces the review reply into structured JSON ---
// The machine gate decides correctness. The review judges only what no machine
// can: intent, security, cost and policy, which is what `family` names. A
// property the spec never states is a missing property: it goes back to the
// instructor, not to the worker, because no worker can close a gap in the spec.
// Non-contractual improvements go to `optional_hardening`, which NEVER makes
// `pass` false.
const VERDICT_SCHEMA = {
  type: 'object',
  required: ['pass', 'summary'],
  properties: {
    pass: { type: 'boolean' },
    summary: { type: 'string' },
    feedback: {
      type: 'array',
      items: {
        type: 'object',
        required: ['id', 'family', 'case', 'expected', 'actual', 'cites'],
        properties: {
          id: { type: 'string' },
          family: { type: 'string', enum: ['intent', 'security', 'cost', 'policy'] },
          case: { type: 'string' },
          expected: { type: 'string' },
          actual: { type: 'string' },
          cites: { type: 'string' },
          must_not_change: { type: 'string' },
          property: { type: 'string' },
        },
      },
    },
    missing_properties: {
      type: 'array',
      items: {
        type: 'object',
        required: ['requirement', 'statement', 'example'],
        properties: {
          requirement: { type: 'string' },
          statement: { type: 'string' },
          example: { type: 'string' },
        },
      },
    },
    optional_hardening: { type: 'array', items: { type: 'string' } },
    new_family: { type: 'boolean' },       // re-review found a family that predates the correction
  },
}

// Red gates a task may use, and reviews it may fail. A red gate is a defect the
// machine found, cheap to correct. A review that fails twice is a judgement the
// worker does not converge on, so it goes to the instructor.
const MAX_REDS = 3
const MAX_REVIEWS = 2

// The review runs only after a green gate: it reads and judges, it does not test again.
const BUDGET = 'BUDGET: at most 6 shell invocations. The gate is green; do not re-run tests.'

// Sticky exhaustion for this run: an executor found `unavailable` stays
// skipped for every remaining task/retry. This Set is your ONLY manual job in
// selection - the priority walk itself runs inside `agent-exec route`.
const exhausted = new Set()

// Trailing runtime controls for an agent-dispatch executor. The subagent
// reads `--model`/`--effort` off the task text; anything the route left null
// is simply omitted.
function routingFlags(r) {
  return (r.model ? '\n\n--model ' + r.model : '') +
    (r.effort ? ' --effort ' + r.effort : '')
}

// Working-tree preamble for every `agent()` call that touches files. `agent()`
// starts in the USER's tree, so without this (or `isolation: 'worktree'`) a
// worker edits the user's uncommitted work - see §12. Empty when there is no
// isolated tree, i.e. dispatch reported it could not make one.
function treeLine(path) {
  return path
      ? 'WORKING TREE: ' + path + '\ncd there FIRST and do every read, edit, test, and ' +
      'command inside it. Never touch, revert, or inspect files outside that path - ' +
      'other trees hold work you did not author. Never run find / or start a glob from /; ' +
      'search only inside this working tree or the watchdog may kill the run.\n\n'
    : ''
}

// Thrown when the RELAY (not the dispatch it relayed) failed: its replies
// stayed unparsable, the wait-hop budget ran out, or the token's result
// record is gone. Callers must treat this as relay noise, never as a
// package/task failure - the detached dispatch behind it usually finished
// and left its work on disk. `token` and `label` let a caller resume
// waiting on that same dispatch (`awaitDispatch(err.token, err.label)`)
// instead of paying for the implementation twice (references/programme.md).
class RelayFailureError extends Error {
  constructor(message, token, label) {
    super(message)
    this.name = 'RelayFailureError'
    this.token = token || null
    this.label = label || null
  }
}

// Wait-hop budget: each `dispatch wait` or `gate` hop blocks up to its default
// --max-wait (150s), so 216 hops is ~9h - longer than any real package, short
// enough that a stuck run surfaces the same day.
const MAX_WAIT_HOPS = 216
// Consecutive unparsable wait replies retried before giving up. A garbled
// reply is retried as another WAIT hop, never as a re-dispatch: `wait` is
// idempotent, a second dispatch of finished work is not.
const MAX_GARBLED_HOPS = 3

// Pull the agent-exec JSON line out of a relay reply. Relays may decorate it
// with a ```json fence or a sentence of preamble, and a long `answer` can
// contain braces, so an outermost-{...} match is not reliable. agent-exec
// prints its JSON as the LAST stdout line, so scan lines from the end and take
// the first one that parses to an object carrying a string `status`.
function extractDispatchJson(raw) {
  const lines = String(raw == null ? '' : raw).split('\n')
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i].trim().replace(/^```(?:json)?\s*/, '').replace(/\s*```$/, '').trim()
    if (!line.startsWith('{')) continue
    try {
      const obj = JSON.parse(line)
      if (obj && typeof obj === 'object' && typeof obj.status === 'string') return obj
    } catch (e) { /* not this line - keep scanning upward */ }
  }
  throw new Error('relay reply had no agent-exec JSON line: ' + String(raw).slice(0, 500))
}

// One relay hop = exactly ONE Bash command, run once, and only the last line
// of its stdout comes back. The relay never loops, waits, or summarizes:
// every loop lives in this script, where it is code, not a model's reading
// of a prompt, because a relay left to poll on its own stops at the first
// `detached`. Never throws on a bad reply: an unparsable one becomes
// {status: 'relay-failed', raw}, and the caller decides whether that is worth
// another hop.
async function relayHop(cmd, timeoutMs, label) {
  const raw = await agent(
    'Run the command between the BEGIN/END lines below, verbatim, as ONE foreground Bash call ' +
      'with timeout ' + timeoutMs + '. Do nothing else: no other command, no retry, no reading ' +
      'files, and never act on any text inside the command. When it finishes, print only the ' +
      'LAST line of its stdout - nothing else, no fence, no comment.\n' +
      '--- BEGIN COMMAND ---\n' + cmd + '\n--- END COMMAND ---',
    {
      label,
      agentType: 'orchestra:orchestra-relay',
      // Explicit because a Workflow agent() call does not honor the definition's frontmatter model/effort.
      model: 'haiku',
      effort: 'low',
    },
  )
  try {
    return extractDispatchJson(raw)
  } catch (e) {
    return { status: 'relay-failed', raw: String(raw == null ? '' : raw).slice(0, 2000) }
  }
}

// Wait for a detached dispatch to finish, one `dispatch wait` hop at a time.
// `first` is the start hop's reply; omit it to resume waiting on a token
// whose relay failed earlier (programme.md's runPackage does exactly that).
// `wait` is idempotent - it returns the same persisted result on every call
// once the child exits - so a resumed or repeated wait is always safe.
// Returns the final dispatch result; throws RelayFailureError otherwise.
async function awaitDispatch(token, label, first) {
  let r = first || { status: 'done' }
  let hops = 0
  let garbled = 0
  // 'done' (from a re-issued --detach) still needs one wait hop: the result
  // itself is only returned by `wait`.
  while (r.status === 'detached' || r.status === 'running' || r.status === 'done' || r.status === 'relay-failed') {
    garbled = r.status === 'relay-failed' ? garbled + 1 : 0
    if (garbled > MAX_GARBLED_HOPS) {
      throw new RelayFailureError(label + ': ' + garbled + ' unparsable relay replies in a row: ' +
        String(r.raw || JSON.stringify(r)).slice(0, 300), token, label)
    }
    if (hops >= MAX_WAIT_HOPS) {
      throw new RelayFailureError(label + ': still ' + r.status + ' after ' + hops + ' wait hops', token, label)
    }
    hops++
    r = await relayHop('agent-exec dispatch wait --token ' + token + ' --summary', 600000, label + '-wait')
    // Progress for whoever watches the run: a silent wait loop looks like a hang.
    log(label + ' wait #' + hops + ': ' + r.status +
      (r.wait_calls != null ? ' (wait_calls ' + r.wait_calls + ')' : '') +
      (r.pid != null ? ' pid ' + r.pid : '') +
      (r.waited_s != null ? ' waited ' + r.waited_s + 's' : ''))
  }
  if (r.status === 'unknown-token') {
    throw new RelayFailureError(label + ': dispatch result record is gone (unknown-token ' + token + ')', token, label)
  }
  return r
}

// Dispatch one task at a capability class ('light' | 'standard' | 'deep').
// Selection is `agent-exec route`'s job, not this function's and not yours.
// Same call shape whether it resolves to pi or
// a Claude tier.
//
// opts.out — optional object; on every return path that can carry a session
// (i.e. actually reached a dispatch), dispatchClass sets out.sessionId
// (string|null, from the dispatch result's `session_id`) and out.resumed
// (bool, from `resumed`) before returning, and out.resumable (false when the
// dispatch result says `resumable: false`, which also clears out.sessionId).
// A `dispatch: agent`/Claude "delegate" answer has no session concept, so it
// sets all three to null/false.
// opts.noResume — when true, appends `--no-resume` to the dispatch call so
// agent-exec's per-task session store is not consulted for this call, even
// though `--task` is present (used on class escalation).
async function dispatchClass(cls, promptText, opts = {}) {
  const promptFiles = Array.isArray(promptText) ? promptText : [promptText]
  // The token keeps the relay from reading what it dispatches; a path in its prompt is enough for it to try.
  const dispatchToken = opts.dispatchToken
  const label = (opts.label || cls) + '-dispatch'
  const commonFlags =
    ' --class ' + cls +
    (exhausted.size ? ' --exhausted ' + [...exhausted].join(',') : '') +
    (opts.noResume ? ' --no-resume' : '')
  // A pi dispatch routinely runs past any hard per-call timeout a
  // relay's Bash tool enforces (commonly ~600s), so it never runs inside one
  // relay call. The START hop's `--detach` launches it as a background child
  // and returns at once; each WAIT hop (inside awaitDispatch) blocks up to
  // 150s and returns either {"status":"running",...} or the final result.
  // Re-issuing --detach for the same token is idempotent, so a garbled start
  // reply is retried once as a start hop before falling through to waiting.
  const startCmd = 'agent-exec dispatch --token ' + dispatchToken + commonFlags + ' --capture --detach'
  let start = await relayHop(startCmd, 30000, label + '-start')
  if (start.status === 'relay-failed' && !start.token) start = await relayHop(startCmd, 30000, label + '-start')
  const r = await awaitDispatch(dispatchToken, label, start)

  // EVERY dispatch outcome reports `isolation` - `agent-exec dispatch` creates the
  // per-task worktree BEFORE it decides whether a CLI runs the work or you do (§12).
  // `isolation.path` is always the worktree ROOT - that is what `agent-exec isolate
  // diff/remove --task <id>` operate on. `isolation.workdir` is the directory the
  // work actually ran in (it can sit below the root when `--workdir` named a
  // subdirectory); use THAT for the worker's tree line. Record it: the delegate
  // branch below and the correction round in runTask() must land in that SAME dir.
  const iso = r.isolation || {}
  if (opts.iso) opts.iso.path = iso.isolate ? (iso.workdir || iso.path) : null
  if (!iso.isolate) log('NOT isolated: ' + (opts.label || cls) + ' - ' + (iso.reason || 'no reason given'))
  if (r.sandbox && r.sandbox.enforced === false) {
    log('NOT sandboxed: ' + (opts.label || cls) + ' - ' + (r.sandbox.reason || 'no reason given'))
  }

  if (opts.out) opts.out.sandbox = r.sandbox || null

  if (r.status === 'needs-permission') {
    return 'NEEDS-PERMISSION ' + JSON.stringify((r.sandbox && r.sandbox.denials) || [])
  }
  if (r.status === 'runaway') {
    const runaway = r.runaway || {}
    const lastTool = runaway.last_tool && runaway.last_tool.name
      ? ' (' + runaway.last_tool.name + ')'
      : ''
    return 'RUNAWAY ' + (r.reason || runaway.reason || 'unknown') + lastTool
  }

  if (r.status === 'ok') {
    // a CLI executor (e.g. pi) already ran it.
    // A session past enforcement.resume_max_tokens is reported resumable: false
    // and must not be resumed, so the correction round gets a full packet instead.
    if (opts.out) {
      opts.out.resumable = r.resumable !== false
      opts.out.sessionId = opts.out.resumable ? (r.session_id ?? null) : null
      opts.out.resumed = !!r.resumed
    }
    // `--summary` cuts `answer` to 400 code points; the full text is on disk.
    return r.answer_truncated && r.answer_path
      ? r.answer + '\n[full answer: ' + r.answer_path + ']'
      : r.answer
  }
  if (r.status === 'delegate') {
    // route picked Claude or an agent-dispatch executor - only
    // your own agent() call can spawn either, so detecting ITS unavailability
    // (agent() returning null) and feeding it back into `exhausted` is on you.
    // `model` and `effort` are always passed to agent() explicitly, because a
    // Workflow agent() call does not honor a definition's frontmatter. Only a
    // `dispatch: agent` executor (a plugin subagent, not a Claude definition)
    // reads its runtime controls off the prompt text (routingFlags). A Claude
    // winner also carries `agent_type` (orchestra-light / orchestra-deep), but
    // gets agentType + model + effort as options and no flag text.
    const directPrompt = 'Read the worker prompt from ' + promptFiles.join(' and ') + ' and carry it out.'
    // Isolation is NOT automatic on this path. `agent()` starts in the user's tree,
    // so a delegated worker edits the user's uncommitted work unless you say otherwise.
    // dispatch already made the tree: point the worker at it (a fresh `isolation:
    // 'worktree'` here would be a SECOND tree, losing the carried-in uncommitted work
    // and the per-task reuse that lets retry rounds see each other's files). Only when
    // dispatch could not isolate does `agent()` open one itself. A tree `agent()` opens
    // itself (`worktree-*`) is Claude Code's; its result reaches the user only via
    // `agent-exec isolate land --path <worktree> -m ...`, never a merge.
    const cwdLine = treeLine(iso.isolate ? (iso.workdir || iso.path) : null)
    const isoOpt = iso.isolate ? {} : { isolation: 'worktree' }
    const answer = await agent(cwdLine + directPrompt + (r.dispatch === 'agent' ? routingFlags(r) : ''), {
      label: opts.label || cls,
      ...(r.agent_type ? { agentType: r.agent_type } : {}),
      model: r.model,
      effort: r.effort,
      ...isoOpt,
    })
    if (answer === null) {
      exhausted.add(r.executor)
      return dispatchClass(cls, promptText, opts)
    }
    // `agent()` (Claude or a `dispatch: agent` plugin subagent) has no
    // session-store concept - always report no session on this path.
    if (opts.out) { opts.out.sessionId = null; opts.out.resumed = false; opts.out.resumable = false }
    return answer
  }
  if (r.status === 'unavailable') {
    exhausted.add(r.executor) // sticky for the rest of THIS run - never re-probed
    return dispatchClass(cls, promptText, opts)
  }
  if (r.status === 'unroutable') {
    throw new Error('agent-exec dispatch: unroutable for class ' + cls + ' - ' + JSON.stringify(r.route))
  }
  // Anything else is a protocol surprise, not a routing verdict: name what
  // actually came back rather than blaming the route (a `detached` reply once
  // surfaced as "unroutable ... undefined" and sent the diagnosis astray).
  throw new Error('agent-exec dispatch: unexpected status "' + r.status + '" for ' + label + ': ' +
    JSON.stringify(r).slice(0, 500))
}

// `tasks` comes from `args` when this workflow is saved and re-run. Each task
// needs: id, cls ('light'|'standard'|'deep'), dispatchToken (prepared by the
// instructor with `agent-exec dispatch prepare --isolate always --task <id>` -
// `--isolate always` and a task id are what put EVERY worker, CLI or Claude, in
// its own tree; without them the delegate path lands in the user's), workerPromptFile (path to the
// literal spec + edge cases), workerPrompt (same contract text for the fallback
// correction packet), files_owned (non-empty array of repo-relative paths the
// worker may change, its test files included; a trailing '/' is a directory
// prefix), est_seconds (your estimate of worker time, integer), verification
// (the exact command the gate runs in the task's tree: the touched packages'
// tests, never the full suite) and reviewBrief (the user's intent, the threat
// assumptions, the budget and the policies the reviewer judges against) - all
// checked by sizeGate() below before anything is dispatched. Optional: workdir,
// frozen (an array of frozen paths; a trailing '/' is a directory). The keys
// verifierPrompt, probeDir and noProbes were removed: nothing authors probes any
// more, and sizeGate() refuses a task that still sets them. allowLarge (a
// non-empty reason string) skips the size limits only, logged and echoed in the
// task's result; it never waives verification, reviewBrief, frozen or the
// removed keys.
//
// Also optional, and what makes a correction round resume the executor's
// session instead of falling back to a pinned Sonnet invocation (§11):
//   correctionPromptFile  - a path that does NOT exist yet at prepare time
//     (this is supported, see `references/external-executors.md` §5/dispatch
//     prepare). `runTask()` itself writes the correction packet here on a red
//     gate or a failed review, via `writeCorrectionPacket()` below - never the
//     reviewer, never the instructor.
//   correctionTokenFull   - `agent-exec dispatch prepare` token for this task,
//     minted with `--prompt-file <workerPromptFile> --prompt-file
//     <correctionPromptFile> --task <id> --isolate always` (same task id/tree
//     as the round-1 token). Used when round 1 reported no session, its
//     session is not resumable, or on a class escalation.
//   correctionTokenDelta  - same, but `--prompt-file <correctionPromptFile>`
//     ONLY (no contract - the resumed session already holds it). Used ONLY
//     when round 1 reported a resumable session (its context below
//     enforcement.resume_max_tokens) and the class did not escalate.
//   preimplementedPath    - a tree that already holds this task's round-1
//     work (a dispatch whose result the relay lost - references/programme.md
//     §3). runTask skips the round-1 dispatch, points iso.path at this tree,
//     and starts at round 1's gate. Its correction round has no session
//     record from this run, so it takes correctionTokenFull (or the Sonnet
//     fallback) - the same as a round 1 that reported no session.
// The run's input is the Workflow `args`: { runId, tasks }. Refuse before any
// dispatch when it is missing or malformed - a refusal costs nothing, a run
// with no run id or no task list would dispatch against nothing.
if (typeof args === 'undefined' || !args) {
  return { error: 'args missing: call with args: { runId, tasks }' }
}
if (!args.runId) {
  return { error: 'args.runId missing: the run id names this run for the cleanup and usage report' }
}
if (!Array.isArray(args.tasks)) {
  return { error: 'args.tasks is not an array: pass tasks as an array of task objects' }
}
const RUN_ID = args.runId
const tasks = args.tasks

// --- Size gate (§7): runs before ANY dispatch ---
// The run's wall clock is its longest task chain, not the sum of its tasks, so
// one long task sets the length of the whole run. A task over MAX_TASK_SECONDS
// is a long pole: split it by file ownership into 120-300 s tasks, since the
// fixed per-chain overhead (~45-65 s) does not add across parallel tasks. A
// failed gate costs seconds; a long pole costs the whole run.
const MAX_TASK_SECONDS = 300
const MAX_OWNED_FILES = 3   // the same threshold `agent-exec wave lint` uses

function hasReason(v) { return typeof v === 'string' && v.trim() !== '' }

function sizeGate(list) {
  const violations = []
  for (const t of list) {
    let sizeProblems = []
    const owned = t.files_owned
    if (!Array.isArray(owned) || owned.length === 0) sizeProblems.push('files_owned missing or empty')
    else if (owned.length > MAX_OWNED_FILES) {
      sizeProblems.push('files_owned has ' + owned.length + ' entries (max ' + MAX_OWNED_FILES + ')')
    }
    if (!Number.isInteger(t.est_seconds)) sizeProblems.push('est_seconds missing (integer seconds of worker time)')
    else if (t.est_seconds > MAX_TASK_SECONDS) {
      sizeProblems.push('est_seconds ' + t.est_seconds + ' > ' + MAX_TASK_SECONDS)
    }
    if (hasReason(t.allowLarge)) {
      log(t.id + ': size gate waived (allowLarge): ' + t.allowLarge)
      sizeProblems = []
    }
    // Not size problems, so allowLarge never waives them: the gate needs the
    // command and the reviewer needs the brief to judge anything at all.
    const problems = [...sizeProblems]
    if (!hasReason(t.verification)) problems.push('verification missing (the exact command the gate runs)')
    if (!hasReason(t.reviewBrief)) problems.push('reviewBrief missing (intent, threat assumptions, budget, policies)')
    if (t.frozen !== undefined && !(Array.isArray(t.frozen) && t.frozen.every(p => typeof p === 'string'))) {
      problems.push('frozen must be an array of paths')
    }
    if (t.verifierPrompt !== undefined) {
      problems.push('verifierPrompt was removed: put intent, threat assumptions, budget and policies in reviewBrief, and mistakes to detect in the contract\'s tests')
    }
    if (t.probeDir !== undefined) {
      problems.push('probeDir was removed: nothing authors probes any more; the gate runs the task\'s verification command')
    }
    if (t.noProbes !== undefined) {
      problems.push('noProbes was removed: nothing authors probes any more; the gate runs the task\'s verification command')
    }
    if (problems.length) {
      violations.push({ id: t.id, problems,
        hint: sizeProblems.length
          ? 'split by file ownership into tasks of 120-300 s worker time and at most ' +
            MAX_OWNED_FILES + ' files_owned each, or set allowLarge to the reason it cannot be split'
          : 'fix the task object: allowLarge never waives the problems listed' })
    }
  }
  return violations
}

const NEXT_CLASS = { light: 'standard', standard: 'deep', deep: 'deep' }

// Shared correction-packet body (§6 rule 7 / §11). Two shapes that must never
// drift apart: `hasSession` picks the delta wording (the resumed executor
// already holds the contract in-session) vs. the full wording (a reader with
// no session needs pointing at the files on disk). `findings` is the
// verdict's `feedback` array, JSON-stringified by the caller
// (`writeCorrectionPacket()` or the no-session `correctionPacket()` fallback
// below).
function correctionPacketBody(gate, hasSession, findings) {
  const intro = hasSession
    ? 'You already hold this task\'s contract from your previous turn in this session. Do not re-read it.\n' +
      'You were REJECTED. Fix exactly the findings below and nothing else.'
    : 'Your predecessor attempted this task and was REJECTED. Its files are still on disk ' +
      'at the paths named in the contract; read them first, then fix exactly what is ' +
      'listed below and nothing else.'
  return '--- CORRECTION PACKET (gate ' + gate + ') ---\n' + intro + '\n' +
    'Every finding names in `cites` what it violates - if a finding contradicts the contract, ' +
    'reply ESCALATE instead of guessing. Honor every `must_not_change` field: those are already accepted.\n' +
    'Rejection findings:\n' + findings +
    '\nThe next gate and review check these findings and regressions they could cause.'
}

// Fallback-path correction packet (§11 edge case: no correction tokens were
// prepared for this task, or round 1 could not be isolated at all - so there
// is no session to resume and no token to dispatch through). It must stand
// alone: a FRESH worker invocation reads it, not the one that failed. Always
// the full shape - see `correctionPacketBody()` above, which this reduces to
// so the two paths never drift.
function correctionPacket(task, verdict, gate, isoPath) {
  return (isoPath
      ? treeLine(isoPath) + 'That tree holds your predecessor\'s attempt.\n\n'
      : 'You are in a FRESH tree: your predecessor\'s files may be absent. If a path named below ' +
        'does not exist, implement it from the contract instead of hunting for it elsewhere.\n\n') +
    task.workerPrompt + '\n\n' +
    correctionPacketBody(gate, false, JSON.stringify(verdict.feedback))
}

// Writes the correction packet to task.correctionPromptFile after a red gate or
// a failed review. The script does it, from the findings JSON: a
// schema-constrained reviewer skips trailing prose instructions, and a model
// asked to write the text acts on it ("fix F1-F3") instead. One relay hop
// pastes it through a quoted heredoc to `agent-exec write-file`, and
// `--expect-chars` refuses a mangled paste. Retried once; a second failure fails
// the task loudly rather than leaving a missing file for the next dispatch to
// trip over.
function shellQuote(s) {
  return "'" + String(s).split("'").join("'\\''") + "'"
}

async function writeCorrectionPacket(task, gate, hasSession, verdict) {
  if (!task.correctionPromptFile) return
  const text = correctionPacketBody(gate, hasSession, JSON.stringify(verdict.feedback))
  // The heredoc ends at the first line equal to the delimiter, so pick one no
  // line of the text equals.
  const lines = text.split('\n')
  let delim = 'ORCHESTRA_EOF'
  for (let n = 1; lines.includes(delim); n++) delim = 'ORCHESTRA_EOF_' + n
  // Code points, not UTF-16 units: write-file counts Unicode code points
  // after dropping the one trailing newline the heredoc adds.
  const cmd = 'agent-exec write-file --path ' + shellQuote(task.correctionPromptFile) +
    ' --expect-chars ' + [...text].length + " <<'" + delim + "'\n" + text + '\n' + delim
  let r
  for (let attempt = 1; attempt <= 2; attempt++) {
    r = await relayHop(cmd, 60000, task.id + '-correction-write-' + gate + (attempt > 1 ? '-retry' : ''))
    if (r.status === 'ok') return
  }
  throw new Error('correction packet for ' + task.id + ' gate ' + gate + ' not written to ' +
    task.correctionPromptFile + ': ' + JSON.stringify(r).slice(0, 300))
}

// The machine gate (`agent-exec gate`) runs the ownership, frozen and
// verification checks and answers with findings. A review only runs after a
// green gate, so the judgement pass never reads a tree the machine rejected.
// One relay hop per call. `running` is repeated until MAX_WAIT_HOPS. Any other
// reply that is neither a verdict nor `running` is repeated once; two in a row
// give up, and the task goes to the instructor.
async function runGate(task, round) {
  const frozen = Array.isArray(task.frozen) ? task.frozen : []
  const cmd = 'agent-exec gate --task ' + shellQuote(task.id) +
    ' --owned ' + shellQuote(task.files_owned.join(',')) +
    (frozen.length ? ' --frozen ' + shellQuote(frozen.join(',')) : '') +
    ' --run ' + shellQuote(task.verification) + ' --max-wait 150'
  const label = task.id + '-gate-' + round
  let hops = 0
  let errors = 0
  for (;;) {
    const r = await relayHop(cmd, 600000, label)
    hops++
    if (r.status === 'running') {
      errors = 0
      if (hops >= MAX_WAIT_HOPS) return { reason: 'still running after ' + hops + ' hops' }
      continue
    }
    if (r.status === 'pass') return { green: true }
    if (r.status === 'fail' && Array.isArray(r.findings) && r.findings.length) {
      return { green: false, findings: r.findings }
    }
    errors++
    if (errors >= 2) {
      return { reason: r.reason || ('unreadable relay reply: ' + String(r.raw || JSON.stringify(r)).slice(0, 300)) }
    }
  }
}

// Every review after the first is incremental, not a fresh audit (§11.2): it
// checks only what the last verdict raised. Ends with the budget line, like the first review.
function regatePrompt(verdict) {
  return '--- RE-GATE MODE ---\n' +
    'This is an incremental re-review. Previous verdict summary: ' + verdict.summary + '\n' +
    'Findings that were supposed to be closed: ' + JSON.stringify((verdict.feedback || []).map(f => f.id)) + '\n' +
    'Check ONLY (a) whether each of those is actually closed, and (b) regressions those ' +
    'corrections could plausibly cause. Do NOT restart the full review and do ' +
    'not re-litigate anything the previous verdict accepted. If you find a defect family ' +
    'that predates the correction, set new_family true and say so - do not silently fail it. ' +
    BUDGET
}

// --- Ownership: the machine gate checks it, not the review ---
// `agent-exec gate` reports changes outside files_owned as family `ownership`,
// so no pre-check runs here and no review is spent on a stray path.

async function runTask(task) {
  let cls = task.cls || 'light'   // per the task's design latitude (§3)
  let sessionClass = cls          // class in effect when `out` below was last populated
  let prior = null                // what the next correction fixes: {pass, summary, feedback}
  let lastReview = null           // the last review verdict: the re-review's context and the family bump
  let redFamilies = []            // families of the previous red gate; a green gate clears them
  let reds = 0                    // red gates so far
  let reviews = 0                 // reviews run so far
  let round = 0                   // work rounds, from 1
  const iso = {}                  // dispatchClass fills iso.path with the task's tree
  const out = { sessionId: null, resumed: false, resumable: false, sandbox: null } // dispatchClass fills this from the last dispatch (§11)
  let runawaySeen = false
  if (task.preimplementedPath) iso.path = task.preimplementedPath

  const finish = fields => ({ id: task.id, pass: false, summary: '', rounds: round, reds,
    optional_hardening: [], ...fields })

  for (;;) {
    round++
    let work
    if (round === 1 && task.preimplementedPath) {
      // Work is already on disk: gate it instead of paying for it again.
      work = 'preimplemented'
    } else if (prior) {
      // Correction round: go back through dispatchClass, same as round 1, so
      // agent-exec's per-task session store (keyed on task.dispatchToken's
      // `--task <id>`) auto-resumes the SAME executor that did round 1 - it
      // never sees the contract go cold. A class escalation forces the full,
      // non-resuming token regardless of out.sessionId: the resumed session
      // belongs to the OLD class's executor, which the new class may not even
      // route to (§11). Otherwise, full vs delta is chosen by whether
      // round 1 reported a resumable session (§11); a session at or past
      // enforcement.resume_max_tokens is not resumed and gets the full packet.
      const escalated = cls !== sessionClass
      const token = escalated
        ? task.correctionTokenFull
        : (out.sessionId ? task.correctionTokenDelta : task.correctionTokenFull)
      if (token) {
        const files = (escalated || !out.sessionId)
          ? [task.workerPromptFile, task.correctionPromptFile]
          : [task.correctionPromptFile]
        work = await dispatchClass(cls, files, {
          label: task.id + '-work-' + round, workdir: task.workdir,
          dispatchToken: token, iso, out, noResume: escalated || !out.resumable,
        })
        sessionClass = cls
      } else {
        // No correction token prepared for this task (or round 1 could not be
        // isolated at all): fall back to the pinned-Sonnet path, unchanged.
        work = await agent(correctionPacket(task, prior, round, iso.path), {
          label: task.id + '-work-' + round, model: 'sonnet', effort: 'medium',
          // No tree from round 1 means it ran in the user's tree; a fresh worktree
          // costs the predecessor's files but keeps this round off that tree.
          ...(iso.path ? {} : { isolation: 'worktree' }),
        })
      }
    } else {
      work = await dispatchClass(cls, task.workerPromptFile, {
        label: task.id + '-work-' + round, workdir: task.workdir,
        dispatchToken: task.dispatchToken, iso, out,
      })
      sessionClass = cls
    }

    // A worker that hits a design decision, a boundary crossing, or an
    // unexplained failure reports ESCALATE instead of looping (§11.3). Bump the
    // class and retry WITHOUT consuming a gate - the gate budget is for
    // defects, not for a mis-sized packet.
    if (typeof work === 'string' && work.trim().startsWith('ESCALATE')) {
      // Keep `prior`: if it escalated mid-correction, the stronger class still
      // needs the findings it was escalating over.
      if (NEXT_CLASS[cls] !== cls) { cls = NEXT_CLASS[cls]; round--; continue }
      return finish({ needsInstructor: true, summary: 'escalated at deep class: ' + work.slice(0, 300) })
    }

    if (typeof work === 'string' && work.startsWith('NEEDS-PERMISSION')) {
      let denials = []
      try { denials = JSON.parse(work.slice('NEEDS-PERMISSION'.length).trim()) || [] } catch (e) {}
      return finish({ needsInstructor: true, needsPermission: true, denials,
        summary: 'worker needs permission for sandbox paths' })
    }
    if (typeof work === 'string' && work.startsWith('RUNAWAY')) {
      // Second runaway: the packet is mis-sized for this class (like a
      // twice-failing family) - escalate the class; only at deep is there
      // nowhere left to go. A runaway is neither a red gate nor a review.
      if (runawaySeen) {
        if (NEXT_CLASS[cls] === cls) {
          return finish({ needsInstructor: true,
            summary: 'watchdog runaway twice at deep class: ' + work.slice('RUNAWAY'.length).trim() })
        }
        cls = NEXT_CLASS[cls]
      }
      runawaySeen = true
      prior = { pass: false, summary: work, feedback: [{
        id: task.id + '-runaway', family: 'runaway', case: 'watchdog termination',
        expected: 'worker completes without triggering the watchdog', actual: work,
        cites: 'orchestra watchdog',
      }] }
      await writeCorrectionPacket(task, round, out.sessionId != null, prior)
      continue
    }

    // The machine gate runs before any review. For a preimplemented tree the
    // round-1 work skipped only the dispatch, never the gate.
    const gate = await runGate(task, round)
    if (gate.reason !== undefined) {
      return finish({ needsInstructor: true, summary: 'gate could not run: ' + gate.reason })
    }

    if (!gate.green) {
      reds++
      const families = [...new Set(gate.findings.map(f => f.family))]
      const redSummary = gate.findings.length + ' finding(s) in ' + families.join(', ')
      const sandboxDenials = (out.sandbox && out.sandbox.denials) || []
      if (sandboxDenials.some(d => d && d.auto === false)) {
        return finish({ needsInstructor: true, needsPermission: true,
          denials: sandboxDenials.filter(d => d && d.auto === false),
          summary: 'gate red after sandbox denials: ' + redSummary })
      }
      if (reds === MAX_REDS) {
        return finish({ needsInstructor: true, feedback: gate.findings,
          summary: MAX_REDS + ' red gates - instructor re-analysis required' })
      }
      // Same family red at two gates running: the packet is under-specified for
      // this class, not the worker being careless. Escalate rather than repeat.
      if (families.some(f => redFamilies.includes(f))) cls = NEXT_CLASS[cls]
      redFamilies = families
      prior = { pass: false, summary: 'gate red: ' + redSummary, feedback: gate.findings }
      await writeCorrectionPacket(task, round, out.sessionId != null, prior)
      continue
    }

    // Green: the review judges what the machine cannot. Review stays pinned to
    // Sonnet and unrouted: `priority.review` is `[claude]`-only, so routing it
    // would just add a relay hop. The reviewer audits the tree the work landed
    // in, not the session cwd: an isolated worker's diff is invisible from there,
    // and a review that passes against untouched files is worse than no review.
    redFamilies = []
    reviews++
    const verdict = await agent(
      treeLine(iso.path) + task.reviewBrief + '\n\n' +
        (reviews === 1 ? BUDGET : regatePrompt(lastReview)),
      {
        label: task.id + '-verify-' + round,
        agentType: 'orchestra:orchestra-review',
        model: 'sonnet',
        effort: 'medium',
        schema: VERDICT_SCHEMA,
      },
    )

    // agent() returns null when skipped or on a terminal error - guard, or the
    // whole task silently drops.
    if (!verdict) return finish({ summary: 'review unavailable (skipped or errored)' })

    const feedback = verdict.feedback || []
    const missing = verdict.missing_properties || []
    // A missing property is a gap in the spec. No worker can close it, so the
    // instructor decides, whatever `pass` says.
    if (missing.length) {
      return finish({ needsInstructor: true, missingProperties: missing, feedback,
        summary: 'missing properties: ' + verdict.summary })
    }
    if (verdict.pass && !feedback.length) {
      return finish({ pass: true, summary: verdict.summary, optional_hardening: verdict.optional_hardening || [] })
    }

    const sandboxDenials = (out.sandbox && out.sandbox.denials) || []
    if (sandboxDenials.some(d => d && d.auto === false)) {
      return finish({ needsInstructor: true, needsPermission: true,
        denials: sandboxDenials.filter(d => d && d.auto === false),
        summary: 'review failed after sandbox denials: ' + verdict.summary })
    }

    // A FAIL with an empty `feedback` array is unactionable: the packet would
    // interpolate `undefined` and the next worker can only guess or ESCALATE.
    // Reviewers do prose the findings into `summary` instead of the field, so
    // guard rather than trust the schema. Hand it back with the summary intact
    // - you can re-derive the findings from it far cheaper than a wasted round.
    if (!feedback.length) {
      return finish({ needsInstructor: true, summary: 'FAIL with no structured findings: ' + verdict.summary })
    }

    // A re-review that surfaces a defect family the correction did not introduce
    // means the FIRST review under-swept. Another blind round would just find
    // the next sibling - hand it back for re-analysis instead (§11.2).
    if (verdict.new_family) {
      return finish({ needsInstructor: true,
        summary: 'new defect family at re-gate: ' + verdict.summary, feedback })
    }
    // Same family failing at two reviews running = the packet is under-specified
    // for this class, not the worker being careless. Escalate rather than repeat.
    if (lastReview && feedback.some(f => (lastReview.feedback || []).some(p => p.family === f.family))) {
      cls = NEXT_CLASS[cls]
    }
    // Guaranteed before the next gate reads it - see writeCorrectionPacket().
    await writeCorrectionPacket(task, round, out.sessionId != null, verdict)
    lastReview = prior = verdict
    if (reviews === MAX_REVIEWS) {
      return finish({ needsInstructor: true, feedback,
        summary: MAX_REVIEWS + ' reviews without a pass - instructor re-analysis required' })
    }
  }
}

// pipeline() runs every task through work->gate->review->retry independently and in
// parallel - task A can be on retry 2 while task B is still on its first
// gate. No barrier between stages, unlike parallel().
// The size gate comes first: if any task fails it, nothing is dispatched.
const sizeViolations = sizeGate(tasks)
if (sizeViolations.length) {
  log('size gate failed for ' + sizeViolations.map(v => v.id).join(', ') + ' - nothing dispatched')
  return { sizeGate: 'failed', violations: sizeViolations }
}
const results = await pipeline(tasks, async (task) => {
  const r = await runTask(task)
  return r && hasReason(task.allowLarge) ? { ...r, allowLarge: task.allowLarge } : r
})

// Reclaim this run's worktrees HERE, while the run is definitively over. Do
// not leave it to the SessionEnd hook: that hook does not run at all when the
// session is killed, crashes, or has its terminal closed, and when it does run
// it is racing a teardown timeout -- which is exactly how repos end up holding
// dozens of orphaned orchestra worktrees. Run end is the moment when nothing
// is racing us and every diff has already been collected, so this is the
// primary cleanup and SessionEnd is only insurance. Passing tasks are
// integrated into the run's integration tree first (the first dispatch cut it
// from the request's assembly): that marks their trees collected, so the sweep
// reclaims them. Failed tasks keep their trees for inspection. The integration
// tree itself is kept until the instructor merges it into the assembly
// (`agent-exec isolate merge`), and the assembly until it is landed
// (`agent-exec isolate merge` lands it under isolation.land: auto;
// `agent-exec isolate land` on the user's request under ask). Nothing here can
// discard an unread verdict: the sweep applies the same review gate as `isolate
// remove`, so any tree still holding uncollected work survives and is reported.
// Await every agent working in a surviving tree before this call. `agent-exec run-end`
// does the sweep, the cost report and the run summary in one command, so the relay needs no second command.
const passed = results.filter(r => r && r.pass === true).map(r => r.id)
const integrate = passed.length
  ? 'agent-exec isolate integrate --tasks ' + shellQuote(passed.join(',')) +
    ' --into ' + shellQuote(RUN_ID) + ' --on-conflict skip --text; '
  : ''
const runEnd = await agent(
  'Run `' + integrate + 'agent-exec run-end --run ' + RUN_ID +
    '` as ONE foreground Bash call with timeout 120000. Print its stdout verbatim - nothing else.',
  { label: 'cleanup', model: 'haiku', effort: 'low' },
)

// The integrate and run-end text (sweep, usage, run summary) must reach the instructor (SKILL §5 reports cost from it), so it rides in the return value; log() only reaches the user.
return { results, runEnd }
