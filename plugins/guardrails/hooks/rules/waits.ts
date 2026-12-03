import type { Finding, Rule, RuleContext } from '../core/types.ts'
import type { Entry } from '../core/ledger.ts'
import type { Fixture, LearnSpec, LearnedView } from '../core/learned.ts'
import { codeView } from '../core/learned.ts'
import { WAIT_BASH, WAIT_TOOL } from '../core/vocab.ts'

// A model that keeps waiting on work that has stopped wastes plan usage and
// the person's time; these limits say when a wait has gone on long enough to
// ask whether the work is alive at all.
export const MAX_UNCHANGED_WAITS = 5
export const MAX_WAIT_MS = 20 * 60 * 1000
export const IDLE_MIN_MS = 2 * 60 * 1000
export const STALL_MS = 20 * 60 * 1000

const waitLearn: LearnSpec = {
    about: 'a tool-call guard that stops a run of waits or polls that has gone on too long or keeps returning the same state',
    facets: { 'wait-bash': { direction: 'widen', about: 'shell commands that wait or poll for other work' } },
    thresholds: {
        'max-unchanged-waits': { base: MAX_UNCHANGED_WAITS, min: 3, max: 10, direction: 'suppress' },
        'max-wait-minutes': { base: MAX_WAIT_MS / 60000, min: 10, max: 40, direction: 'suppress' },
    },
    exceptions: true,
}

const stallLearn: LearnSpec = {
    about: 'an idle-time guard that flags when every background agent has made no progress for a while',
    thresholds: {
        'idle-min-minutes': { base: IDLE_MIN_MS / 60000, min: 1, max: 10, direction: 'suppress' },
        'stall-minutes': { base: STALL_MS / 60000, min: 10, max: 40, direction: 'suppress' },
    },
}

// Fixtures must be declared above the Rule consts: a const read before its
// declaration throws at module load.
const W = { tool: 'Bash', command: 'sleep 30' }

const waitFixtures: readonly Fixture[] = [
    {
        name: 'same-state-polls',
        point: 'tool',
        fire: true,
        calls: Array.from({ length: 13 }, () => ({ ...W, fingerprint: 'same' })),
        pending: W,
    },
    {
        name: 'long-wait',
        point: 'tool',
        fire: true,
        calls: [
            { ...W, fingerprint: 'a', startMs: 0 },
            { ...W, fingerprint: 'b', startMs: 60000 },
        ],
        pending: W,
        nowMs: 2460000,
    },
    {
        name: 'first-wait',
        point: 'tool',
        fire: false,
        pending: W,
    },
]

const stallFixtures: readonly Fixture[] = [
    {
        name: 'all-agents-silent',
        point: 'idle',
        fire: true,
        nowMs: 2460000,
        idleSinceMs: 1800000,
        agents: [{ agentId: 'a1', type: 'worker', lastProgressMs: 0 }],
    },
    {
        name: 'agent-progressing',
        point: 'idle',
        fire: false,
        nowMs: 2460000,
        idleSinceMs: 1800000,
        agents: [{ agentId: 'a1', type: 'worker', lastProgressMs: 2400000 }],
    },
]

export const silentWait: Rule = { id: 'silent-wait', point: 'tool', action: 'block', detect: detectWait, learn: waitLearn, fixtures: waitFixtures }
export const stalledAgents: Rule = { id: 'stalled-agents', point: 'idle', action: 'block', detect: detectStall, learn: stallLearn, fixtures: stallFixtures }

function isWait(entry: Entry | undefined, L: LearnedView): boolean {
    if (entry === undefined) {
        return false
    }

    return (entry.tool === 'Bash' && L.test('wait-bash', WAIT_BASH, entry.command ?? '')) || WAIT_TOOL.test(entry.tool)
}

function detectWait(ctx: RuleContext): Finding | undefined {
    const L = ctx.learned ?? codeView()
    if (!isWait(ctx.pending, L)) {
        return undefined
    }

    // Only the waits trailing the turn count: any other call ends the run, and
    // the pending call is the one being judged, so it is not part of the run.
    const run: Entry[] = []
    const entries = ctx.turn.entries
    for (let i = entries.length - 1; i >= 0 && isWait(entries[i], L); i--) {
        run.unshift(entries[i])
    }

    if (run.length === 0) {
        return undefined
    }

    // Waits that poll the same state back to back; a pending result has no
    // fingerprint, so it never counts as unchanged.
    let unchanged = 0
    for (let i = 1; i < run.length; i++) {
        const fingerprint = run[i].fingerprint
        if (fingerprint !== undefined && fingerprint === run[i - 1].fingerprint) {
            unchanged++
        }
    }

    // A count, not a duration: it is compared with `unchanged` as is.
    const maxUnchanged = L.threshold('max-unchanged-waits', MAX_UNCHANGED_WAITS)
    const maxWaitMs = L.threshold('max-wait-minutes', MAX_WAIT_MS / 60000) * 60000

    const ms = ctx.nowMs - run[0].startMs
    if (unchanged < maxUnchanged && ms < maxWaitMs) {
        return undefined
    }

    const minutes = Math.floor(ms / 60000)
    return {
        kind: 'fire',
        message: `${run.length} waits in a row over ${minutes} min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.`,
    }
}

function detectStall(ctx: RuleContext): Finding | undefined {
    const L = ctx.learned ?? codeView()
    if (ctx.idleSinceMs === undefined) {
        return undefined
    }

    if (ctx.nowMs - ctx.idleSinceMs < L.threshold('idle-min-minutes', IDLE_MIN_MS / 60000) * 60000) {
        return undefined
    }

    const agents = ctx.agents
    if (agents === undefined || agents.length === 0) {
        return undefined
    }

    // One agent still progressing means the work is alive; only a fully silent
    // set of agents is a stall.
    const stallMs = L.threshold('stall-minutes', STALL_MS / 60000) * 60000
    if (agents.some(agent => ctx.nowMs - agent.lastProgressMs < stallMs)) {
        return undefined
    }

    const types = agents.map(agent => agent.type || 'agent').join(', ')
    // The most recently progressing agent sets the reported silence.
    const sinceProgress = Math.min(...agents.map(agent => ctx.nowMs - agent.lastProgressMs))
    const minutes = Math.floor(sinceProgress / 60000)
    return {
        kind: 'fire',
        message: `Background agents (${types}) made no progress for ${minutes} min while you waited; check whether they are alive, and if they are stalled or blocked, tell the user what is stuck and why instead of waiting.`,
    }
}
