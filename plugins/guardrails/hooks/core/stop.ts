// The turn-end and idle entry points. Only this file and wiring.ts see the engine's callers; no `$` here.
// Every entry point fails open: an error allows the turn to end and writes nothing.
import { evaluate } from './engine.ts'
import type { EngineDeps } from './engine.ts'
import { makeJudge } from './judge.ts'
import { noteTurnEnd, view, turnState, idleSince, agentProgress } from './ledger.ts'
import { appendFires } from './log.ts'
import { ledgerSummary, promptsOf, instructionsPath, memoryPath } from './context.ts'
import { loadSnapshot } from './store.ts'
import type { Snapshot } from './learned.ts'
import type { Io, SessionFacts } from './io.ts'
import type { Rule } from './types.ts'

const INSTRUCTIONS_CHARS = 4000
const MEMORY_CHARS = 3000

// A broken store must not cost the turn its checks.
const snapshotFor = async (io: Io, nowMs: number): Promise<Snapshot | undefined> => {
    try {
        return await loadSnapshot(io, nowMs)
    } catch {
        return undefined
    }
}

// The answer number within the current human turn, for rules that only care about the first answer.
const replies = new Map<string, { humanTurn: number, count: number }>()

// The judge's memory section: CLAUDE.md and the project's auto-memory, each cut to its own length.
// A file that cannot be read is skipped; no part at all leaves the section empty.
const memoryTextFor = async (io: Io, root: string): Promise<string> => {
    const configDir = await envOf(io, 'CLAUDE_CONFIG_DIR')
    const home = (await envOf(io, 'HOME')) || (await envOf(io, 'USERPROFILE')) || undefined
    const cfg = configDir || undefined
    const parts: string[] = []

    const instructions = instructionsPath(cfg, home)
    if (instructions !== undefined) {
        const text = await readOrUndefined(io, instructions)
        if (text !== undefined) {
            parts.push('# CLAUDE.md\n' + text.slice(0, INSTRUCTIONS_CHARS))
        }
    }
    const project = memoryPath(cfg, home, root)
    if (project !== undefined) {
        const text = await readOrUndefined(io, project)
        if (text !== undefined) {
            parts.push('# MEMORY.md\n' + text.slice(0, MEMORY_CHARS))
        }
    }
    return parts.join('\n\n')
}

// A failing env read counts as unset.
const envOf = async (io: Io, name: 'HOME' | 'USERPROFILE' | 'CLAUDE_CONFIG_DIR'): Promise<string | undefined> => {
    try {
        return await io.env(name)
    } catch {
        return undefined
    }
}

const readOrUndefined = async (io: Io, path: string): Promise<string | undefined> => {
    try {
        return await io.read(path)
    } catch {
        return undefined
    }
}

// Built once per entry-point call. Messages and memory are read only when an asked rule lists them.
const depsFor = (io: Io, s: SessionFacts, snapshot: Snapshot | undefined): EngineDeps => ({
    judge: makeJudge(io),
    ledger: () => ledgerSummary(view(s.id).entries),
    prompts: async () => promptsOf(await io.messages()),
    memory: () => memoryTextFor(io, s.root),
    snapshot,
})

export async function onTurnEnd(io: Io, s: SessionFacts): Promise<void> {
    try {
        noteTurnEnd(s.id, await io.now())
    } catch {
        // fail open
    }
}

export async function onStop(io: Io, rules: readonly Rule[], s: SessionFacts, answer: string): Promise<string | undefined> {
    try {
        const nowMs = await io.now()
        // Before evaluation, so the idle timer has its start even when nothing is found or evaluation fails.
        noteTurnEnd(s.id, nowMs)
        const humanTurn = view(s.id).humanTurn
        // Counted before evaluation, so a failing evaluation still counts the answer.
        const prev = replies.get(s.id)
        const replyIndex = prev !== undefined && prev.humanTurn === humanTurn ? prev.count + 1 : 1
        replies.set(s.id, { humanTurn, count: replyIndex })
        const snapshot = await snapshotFor(io, nowMs)
        const verdict = await evaluate(
            rules,
            { point: 'stop', nowMs, turn: view(s.id), finalText: answer, replyIndex },
            turnState(s.id),
            depsFor(io, s, snapshot),
        )
        await appendFires(io, { session: s.id, cwd: s.cwd, humanTurn }, verdict.records)
        // A person's prompt that arrived while the judge ran has opened a new turn; the old turn's re-prompt is dropped.
        return view(s.id).humanTurn === humanTurn ? verdict.block : undefined
    } catch {
        return undefined
    }
}

export async function onIdle(
    io: Io,
    rules: readonly Rule[],
    s: SessionFacts,
    running: readonly { agentId: string, type: string }[],
): Promise<string | undefined> {
    try {
        const nowMs = await io.now()
        const since = idleSince(s.id)
        if (since === undefined || running.length === 0) {
            return undefined
        }
        const humanTurn = view(s.id).humanTurn
        const snapshot = await snapshotFor(io, nowMs)
        const verdict = await evaluate(
            rules,
            {
                point: 'idle',
                nowMs,
                turn: view(s.id),
                agents: agentProgress(s.id, running, nowMs),
                idleSinceMs: since,
            },
            turnState(s.id),
            depsFor(io, s, snapshot),
        )
        await appendFires(io, { session: s.id, cwd: s.cwd, humanTurn }, verdict.records)
        return verdict.block
    } catch {
        return undefined
    }
}
