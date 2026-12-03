import type { Finding, Rule, RuleContext } from '../core/types.ts'
import type { Entry } from '../core/ledger.ts'
import { WAIT_BASH, WAIT_TOOL } from '../core/vocab.ts'

// A model that keeps waiting on work that has stopped wastes plan usage and
// the person's time; these limits say when a wait has gone on long enough to
// ask whether the work is alive at all.
export const MAX_UNCHANGED_WAITS = 5
export const MAX_WAIT_MS = 20 * 60 * 1000
export const IDLE_MIN_MS = 2 * 60 * 1000
export const STALL_MS = 20 * 60 * 1000

export const silentWait: Rule = { id: 'silent-wait', point: 'tool', action: 'block', detect: detectWait }
export const stalledAgents: Rule = { id: 'stalled-agents', point: 'idle', action: 'block', detect: detectStall }

function isWait(entry: Entry | undefined): boolean {
    if (entry === undefined) {
        return false
    }

    return (entry.tool === 'Bash' && WAIT_BASH.test(entry.command ?? '')) || WAIT_TOOL.test(entry.tool)
}

function detectWait(ctx: RuleContext): Finding | undefined {
    if (!isWait(ctx.pending)) {
        return undefined
    }

    // Only the waits trailing the turn count: any other call ends the run, and
    // the pending call is the one being judged, so it is not part of the run.
    const run: Entry[] = []
    const entries = ctx.turn.entries
    for (let i = entries.length - 1; i >= 0 && isWait(entries[i]); i--) {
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

    const ms = ctx.nowMs - run[0].startMs
    if (unchanged < MAX_UNCHANGED_WAITS && ms < MAX_WAIT_MS) {
        return undefined
    }

    const minutes = Math.floor(ms / 60000)
    return {
        kind: 'fire',
        message: `${run.length} waits in a row over ${minutes} min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.`,
    }
}

function detectStall(ctx: RuleContext): Finding | undefined {
    if (ctx.idleSinceMs === undefined) {
        return undefined
    }

    if (ctx.nowMs - ctx.idleSinceMs < IDLE_MIN_MS) {
        return undefined
    }

    const agents = ctx.agents
    if (agents === undefined || agents.length === 0) {
        return undefined
    }

    // One agent still progressing means the work is alive; only a fully silent
    // set of agents is a stall.
    if (agents.some(agent => ctx.nowMs - agent.lastProgressMs < STALL_MS)) {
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
