import type { Io } from '../lib/io.ts'
import { field } from '../lib/agents.ts'
import { isOff, loadEnforcement } from '../lib/config.ts'
import { verdictOf } from '../router/verdict.ts'

// ORCHESTRATED work runs only when the user opted in: typed `/orchestra:run`
// (or `/run`), or asked for a workflow. Without it the instructor asks ONCE
// and stops; a prose exception for "small" work let it skip the ask, so this
// guard is the mechanism. The main thread's orchestration agents are denied
// until the user opts in or answers the one ask (any next user prompt).
//
// The one exception: without an opt-in, ONE `orchestra-delegate` may run per
// user prompt. That is the single-task shape (one request, one delegate, no
// plan or fan-out), so it should not need the ask. A second delegate in the
// same prompt, and every other work agent, is denied. The allowance stays
// this narrow because a planner or a wave is the multi-task orchestration the
// opt-in exists to confirm (see the WHY above).
//
// Guarded: the orchestra worker agents (the delegate only once per prompt, as
// above), and a generic agent (general-purpose, claude, or no subagent_type)
// spawned in the turn that loaded the `orchestra:run` skill. Never guarded:
// read-only Explore and Plan, other plugins' agents, a subagent's own spawns,
// cheap and hosted-worker sessions.
//
// No marker in the prompt or description lifts it: the model is the party
// this constrains. Escape hatches: ORCHESTRA_ENFORCEMENT=off;
// enforcement.opt_in: off; fail-open when no user prompt reached this module.

const WORK = new Set([
    'orchestra-light',
    'orchestra-deep',
    'orchestra-delegate',
    'orchestra-review',
    'orchestra-relay',
    'orchestra-wave',
    'orchestra-planner',
    'orchestra-spec-writer',
    'orchestra-spec-integrator',
])
const GENERIC = new Set(['', 'general-purpose', 'claude'])
const USER_ORIGINS = new Set(['composer', 'bridge', 'sdk', 'slack-ping'])
const RUN_COMMANDS = new Set(['orchestra:run', 'run'])
const OPT_IN_TEXT = [/\bultracode\b/i, /\bworkflows?\b/i, /ワークフロー/]
const TYPED_RUN = ['<command-name>/orchestra:run</command-name>', '<command-name>/run</command-name>']

type OptInState = {
    optedIn: boolean,
    prompts: number,
    askedAt?: number,
    // The `prompts` count at the one allowed orchestra-delegate spawn.
    delegateAt?: number,
    skillTurn?: string,
    scanned: boolean,
    // The command line the main loop's last answer asked the user to type
    // (`/orchestra:run <request>`), offered in the prompt box until the next prompt.
    suggest?: string,
}

const optInStates = new Map<string, OptInState>()

const optInState = (sessionId: string): OptInState => {
    let s = optInStates.get(sessionId)
    if (!s) {
        s = { optedIn: false, prompts: 0, scanned: false }
        optInStates.set(sessionId, s)
    }

    return s
}

const optInRecord = (v: unknown): Readonly<Record<string, unknown>> =>
    typeof v === 'object' && v !== null ? v as Record<string, unknown> : {}

// A prompt the user submitted (not a task notification or a meta prompt):
// counted, and checked for an opt-in.
export const noteUserPrompt = (sessionId: string, e: unknown): void => {
    try {
        if (!sessionId) {
            return
        }
        const input = optInRecord(e)
        const kind = String(optInRecord(input.origin).kind ?? '')
        if (!USER_ORIGINS.has(kind) || input.isMeta === true) {
            return
        }
        const s = optInState(sessionId)
        s.prompts++
        s.suggest = undefined
        const command = String(optInRecord(input.command).name ?? '')
        const text = String(input.text ?? '')
        if (RUN_COMMANDS.has(command) || OPT_IN_TEXT.some(re => re.test(text))) {
            s.optedIn = true
        }
    } catch {
        // fail open
    }
}

// The main loop loaded the `orchestra:run` skill in this turn: a generic
// agent spawned in the same turn is orchestration.
export const noteSkill = (sessionId: string, skill: string, turnId: string | undefined): void => {
    if (sessionId && RUN_COMMANDS.has(skill)) {
        optInState(sessionId).skillTurn = turnId
    }
}

const SUGGEST_MAX = 300
const PLACEHOLDER = /^<[^<>]*>$/

// The first `/orchestra:run <request>` in an answer, as the one line to offer:
// backticks stripped, cut at the first newline, capped in length. A request
// that is empty or only a placeholder (`<the request>`) offers nothing.
const suggestionOf = (answer: string): string | undefined => {
    const m = /\/orchestra:run(?:[ \t]+([^\n`]*))?/.exec(answer)
    const request = (m?.[1] ?? '').trim().slice(0, SUGGEST_MAX).trim()
    if (request === '' || PLACEHOLDER.test(request)) {
        return undefined
    }

    return `/orchestra:run ${request}`
}

// The main loop's final answer asked the user to type `/orchestra:run`: that
// is the one ask. The line it asks for becomes the pending suggestion; a later
// answer without a valid ask clears it.
export const noteAnswer = (sessionId: string, answer: string): void => {
    if (sessionId) {
        const s = optInState(sessionId)
        if (answer.includes('/orchestra:run')) {
            s.askedAt ??= s.prompts
        }
        s.suggest = suggestionOf(answer)
    }
}

// Whether the enforcement switches (ORCHESTRA_ENFORCEMENT, enforcement.opt_in)
// or the session's model verdict (cheap, worker) waive the opt-in.
const optInWaived = async (io: Io, sessionId: string): Promise<boolean> => {
    if (await io.env('ORCHESTRA_ENFORCEMENT') === 'off') {
        return true
    }
    const verdict = await verdictOf(io, sessionId)
    if (verdict === 'cheap' || verdict === 'worker') {
        return true
    }
    const lookup = await loadEnforcement(io, sessionId)

    return lookup.kind === 'ok' && isOff(lookup.enforcement.opt_in)
}

// The pending suggestion, when it should be offered: the session has one, the
// user has not opted in, and no switch or verdict waives the opt-in. Fails open.
export const pendingSuggestion = async (io: Io, sessionId: string): Promise<string | undefined> => {
    try {
        const s = sessionId ? optInStates.get(sessionId) : undefined
        if (!s?.suggest || s.optedIn || await optInWaived(io, sessionId)) {
            return undefined
        }

        return s.suggest
    } catch {
        return undefined
    }
}

// A process restarted on `--resume` has seen no prompt event for the
// earlier typed command; the conversation still holds it.
const optInScan = async (io: Io, s: OptInState): Promise<void> => {
    const messages = await io.messages()
    s.scanned = true
    for (const m of messages) {
        const msg = optInRecord(m)
        const text = String(msg.text ?? '')
        if (msg.role === 'user' && TYPED_RUN.some(t => text.includes(t))) {
            s.optedIn = true

            return
        }
    }
}

const reason = (subagentType: string): string =>
    'orchestra: no opt-in for orchestrated work in this session — without an opt-in only ONE '
    + 'orchestra-delegate per user prompt may run (single-task work). '
    + `This spawn (${subagentType || 'a generic agent'}) needs more than that, so do not start it `
    + 'or other orchestration agents yourself. Reply in one line asking the user to type the FULL line '
    + 'with the actual request in backticks, e.g. `/orchestra:run <the actual request, in the user\'s language>`, '
    + 'or add "workflow" to the request, then stop and wait. '
    + 'Once they answer, spawns are allowed whatever they said. '
    + 'Explore and Plan are never blocked.'

export const checkOptIn = async (
    io: Io,
    input: Readonly<Record<string, unknown>>,
    sessionId: string,
    agentId: string | undefined,
    turnId: string | undefined,
): Promise<string | undefined> => {
    try {
        if (agentId || !sessionId) {
            return undefined
        }
        const subagentType = field(input, 'subagent_type').trim()
        const bare = subagentType.toLowerCase().replace(/^orchestra:/, '')
        const s = optInState(sessionId)
        const guarded = WORK.has(bare)
            || (GENERIC.has(bare) && s.skillTurn !== undefined && s.skillTurn === turnId)
        // The allows that need no config come first, so an unguarded call
        // (or one this module cannot judge) never asks agent-exec.
        if (!guarded || s.prompts === 0 || await optInWaived(io, sessionId)) {
            return undefined
        }
        if (!s.optedIn && !s.scanned) {
            // A failed read leaves `scanned` false, so the next check retries.
            await optInScan(io, s).catch(() => undefined)
        }
        if (s.optedIn || (s.askedAt !== undefined && s.prompts > s.askedAt)) {
            return undefined
        }
        // The single-task allowance: one delegate per user prompt. A second
        // one in the same prompt falls through to the deny below, which sets
        // the ask.
        if (bare === 'orchestra-delegate' && s.delegateAt !== s.prompts) {
            s.delegateAt = s.prompts

            return undefined
        }
        s.askedAt ??= s.prompts

        return reason(subagentType)
    } catch {
        return undefined
    }
}
