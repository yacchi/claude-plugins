// The prompt and tool entry points the wiring calls. No `$` here: wiring.ts owns the engine interface.
// Every entry point fails open: an internal error allows the call, passes the turn and writes nothing,
// because a guard that throws would break the session it is meant to protect.

import { evaluate } from './engine.ts'
import { noteAgentResult, noteCallEnd, noteCallStart, noteHumanPrompt, noteTurnStart, turnState, view } from './ledger.ts'
import { appendFires } from './log.ts'
import { entryOf, fingerprint, ledgerSummary } from './context.ts'
import { loadSnapshot } from './store.ts'
import type { EngineDeps } from './engine.ts'
import type { Entry } from './ledger.ts'
import type { Snapshot } from './learned.ts'
import type { Io, SessionFacts } from './io.ts'
import type { Rule } from './types.ts'

// A broken store must not cost the call its checks.
const snapshotFor = async (io: Io, nowMs: number): Promise<Snapshot | undefined> => {
    try {
        return await loadSnapshot(io, nowMs)
    } catch {
        return undefined
    }
}

// The judge is never asked here: ask findings are dropped outside the stop point. The prompt and memory
// texts stay empty for the same reason; only the ledger summary is meaningful at the tool and prompt points.
const depsFor = (session: string, snapshot: Snapshot | undefined): EngineDeps => ({
    judge: async () => ({ kind: 'skipped', ms: 0 }),
    ledger: () => ledgerSummary(view(session).entries),
    prompts: async () => '',
    memory: async () => '',
    snapshot,
})

// A person's prompt opens the next human turn; the turn is opened before evaluate so the prompt rules see it,
// and the fire records carry that turn's number.
export async function onPrompt(io: Io, rules: readonly Rule[], s: SessionFacts, text: string): Promise<string | undefined> {
    try {
        const nowMs = await io.now()
        noteHumanPrompt(s.id, text, nowMs)
        const snapshot = await snapshotFor(io, nowMs)
        const verdict = await evaluate(rules, { point: 'prompt', nowMs, turn: view(s.id), promptText: text }, turnState(s.id), depsFor(s.id, snapshot))
        await appendFires(io, { session: s.id, cwd: s.cwd, humanTurn: view(s.id).humanTurn }, verdict.records)
        return verdict.context
    } catch {
        return undefined
    }
}

export async function onTurnStart(io: Io, s: SessionFacts): Promise<void> {
    try {
        const nowMs = await io.now()
        noteTurnStart(s.id, nowMs)
    } catch {
        return
    }
}

// A denied call is never recorded: the model is told not to run it, so it is not part of the turn's work.
// noteCallStart runs last so an error anywhere before it leaves the call unrecorded.
export async function onToolCall(io: Io, rules: readonly Rule[], s: SessionFacts, tool: string, input: Readonly<Record<string, unknown>>): Promise<{ entry?: Entry, deny?: string, context?: string }> {
    try {
        const nowMs = await io.now()
        const entry = entryOf(tool, input, nowMs)
        const snapshot = await snapshotFor(io, nowMs)
        const verdict = await evaluate(rules, { point: 'tool', nowMs, turn: view(s.id), pending: entry }, turnState(s.id), depsFor(s.id, snapshot))
        await appendFires(io, { session: s.id, cwd: s.cwd, humanTurn: view(s.id).humanTurn }, verdict.records)
        if (verdict.deny) {
            return { deny: verdict.deny }
        }
        noteCallStart(s.id, entry)
        return { entry, context: verdict.context }
    } catch {
        return {}
    }
}

export async function onToolResult(io: Io, s: SessionFacts, entry: Entry, isError: boolean, result: unknown): Promise<void> {
    try {
        const nowMs = await io.now()
        noteCallEnd(s.id, entry, isError, fingerprint(result), nowMs)
    } catch {
        return
    }
}

export async function onAgentResult(io: Io, s: SessionFacts, agentId: string, result: unknown): Promise<void> {
    try {
        const nowMs = await io.now()
        noteAgentResult(s.id, agentId, fingerprint(result), nowMs)
    } catch {
        return
    }
}
