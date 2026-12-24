// The learned layer's files under <stateDir>/learned, and the only code that writes them. Every export reads or
// writes through the Io and never rejects: a failed write returns false, so a learning step stops quietly.
import { PROMOTED } from '../rules/promoted.ts'
import { EMPTY_LAYER, keyOf, snapshotOf } from './learned.ts'
import type { Layer, LearnedEntry, Snapshot, Stage } from './learned.ts'
import type { Io } from './io.ts'
import { stateDir } from './log.ts'

export type LearnState = { lastRunMs: number, lastLabelMs: number, lastPromoteMs: number, lock: { session: string, untilMs: number }, processed: readonly string[], blocked: readonly string[] }
export type HistoryEvent =
    | { event: 'reject', rule: string, signal: string, reason: string }
    | { event: 'label', rule: string, signal: string, verdict: 'tp' | 'fp' | 'pass' }
    | { event: 'promote', branch: string, version: string, ids: readonly string[] }

export const SNAPSHOT_TTL_MS = 300_000
// Entries learned before a rule's question changed answer the old question, so they are not read any more.
// permission: until v0.3.0 the judge fired on questions it had itself found unapproved, and the exceptions learned
// from those false alarms also hide questions that need no answer.
export const RELEARN_SINCE_MS: Readonly<Record<string, number>> = { permission: Date.UTC(2026, 11, 25) }
export const LOCK_MS = 1_800_000          // covers one run: at most four 300 s CLI runs and one 120 s model call

// The writers that also log applies, rollbacks, drops and stage changes need events wider than HistoryEvent.
type LogEvent =
    | HistoryEvent
    | { event: 'apply', entry: LearnedEntry }
    | { event: 'rollback' | 'drop', id: string, rule: string, reason: string }
    | { event: 'stage', rule: string, stage: Stage, reason: string }

const HISTORY_LIMIT = 5000
const PROCESSED_LIMIT = 3000
const BLOCKED_LIMIT = 500
const MKDIR_TIMEOUT_MS = 5000

// Snapshots are cached per layer path, so two state directories never share one.
const snapshots = new Map<string, { snap: Snapshot, loadedMs: number }>()

// One exported call's mkdir budget: the directory is created at most once however many files that call writes.
type Ctx = { mkdirRan: boolean }

const isRecord = (x: unknown): x is Record<string, unknown> => typeof x === 'object' && x !== null && !Array.isArray(x)

const finite = (v: unknown, fallback: number): number => typeof v === 'number' && Number.isFinite(v) ? v : fallback

const strings = (v: unknown, fallback: readonly string[]): readonly string[] => Array.isArray(v) && v.every(s => typeof s === 'string') ? v : fallback

const lockOf = (v: unknown, fallback: LearnState['lock']): LearnState['lock'] => isRecord(v) && typeof v.session === 'string' && typeof v.untilMs === 'number' && Number.isFinite(v.untilMs) ? { session: v.session, untilMs: v.untilMs } : fallback

const defaultState = (): LearnState => ({ lastRunMs: 0, lastLabelMs: 0, lastPromoteMs: 0, lock: { session: '', untilMs: 0 }, processed: [], blocked: [] })

export async function learnedDir(io: Io): Promise<string | undefined> {
    try {
        const dir = await stateDir(io)

        return dir === undefined ? undefined : `${dir}/learned`
    } catch {
        return undefined
    }
}

export function invalidate(): void {
    snapshots.clear()
}

const isCurrent = (e: unknown): boolean => {
    if (!isRecord(e) || typeof e.rule !== 'string' || typeof e.appliedMs !== 'number') {
        return true
    }

    return !Object.hasOwn(RELEARN_SINCE_MS, e.rule) || e.appliedMs >= RELEARN_SINCE_MS[e.rule]!
}

async function readSnapshot(io: Io, dir: string | undefined): Promise<Snapshot> {
    try {
        if (dir === undefined) {
            return snapshotOf(undefined, PROMOTED)
        }

        return snapshotOf(layerOf(JSON.parse(await io.read(`${dir}/layer.json`))), PROMOTED)
    } catch {
        return snapshotOf(undefined, PROMOTED)
    }
}

// The snapshot is reloaded at most once per SNAPSHOT_TTL_MS, so a rule never waits on the disk per call.
export async function loadSnapshot(io: Io, nowMs: number): Promise<Snapshot> {
    try {
        const dir = await learnedDir(io)
        const key = dir === undefined ? '' : `${dir}/layer.json`
        const hit = snapshots.get(key)
        if (hit !== undefined && nowMs <= hit.loadedMs + SNAPSHOT_TTL_MS) {
            return hit.snap
        }
        const snap = await readSnapshot(io, dir)
        snapshots.set(key, { snap, loadedMs: nowMs })

        return snap
    } catch {
        return snapshotOf(undefined, PROMOTED)
    }
}

function layerOf(x: unknown): Layer {
    if (!isRecord(x) || !Array.isArray(x.entries)) {
        return EMPTY_LAYER
    }

    return { version: 1, entries: (x.entries as LearnedEntry[]).filter(isCurrent), stages: isRecord(x.stages) ? x.stages as Record<string, Stage> : {} }
}

export async function readLayer(io: Io): Promise<Layer> {
    try {
        const dir = await learnedDir(io)
        if (dir === undefined) {
            return EMPTY_LAYER
        }

        return layerOf(JSON.parse(await io.read(`${dir}/layer.json`)))
    } catch {
        return EMPTY_LAYER
    }
}

function stateOf(x: unknown): LearnState {
    const d = defaultState()
    if (!isRecord(x)) {
        return d
    }

    return {
        lastRunMs: finite(x.lastRunMs, d.lastRunMs),
        lastLabelMs: finite(x.lastLabelMs, d.lastLabelMs),
        lastPromoteMs: finite(x.lastPromoteMs, d.lastPromoteMs),
        lock: lockOf(x.lock, d.lock),
        processed: strings(x.processed, d.processed),
        blocked: strings(x.blocked, d.blocked),
    }
}

export async function readState(io: Io): Promise<LearnState> {
    try {
        const dir = await learnedDir(io)
        if (dir === undefined) {
            return defaultState()
        }

        return stateOf(JSON.parse(await io.read(`${dir}/state.json`)))
    } catch {
        return defaultState()
    }
}

// Writes one file. A rejected write creates the directory once per call and retries the write once.
async function writeFile(io: Io, dir: string, path: string, text: string, ctx: Ctx): Promise<boolean> {
    try {
        await io.write(path, text)

        return true
    } catch {
        // A missing directory is the usual cause; the mkdir below handles it.
    }
    if (!ctx.mkdirRan) {
        ctx.mkdirRan = true
        try {
            await io.run(['mkdir', '-p', dir], MKDIR_TIMEOUT_MS)
        } catch {
            // The retry decides whether the write landed.
        }
    }
    try {
        await io.write(path, text)

        return true
    } catch {
        return false
    }
}

// Runs one exported writer. It never rejects, and it drops the snapshot cache whether or not the writes landed.
async function withWrites(io: Io, body: (dir: string, ctx: Ctx) => Promise<boolean>): Promise<boolean> {
    try {
        const dir = await learnedDir(io)
        if (dir === undefined) {
            return false
        }

        return await body(dir, { mkdirRan: false })
    } catch {
        return false
    } finally {
        invalidate()
    }
}

const writeLayer = (io: Io, dir: string, layer: Layer, ctx: Ctx): Promise<boolean> =>
    writeFile(io, dir, `${dir}/layer.json`, JSON.stringify(layer) + '\n', ctx)

// Trimming keeps the newest entries: the lists grow without bound otherwise.
async function putState(io: Io, dir: string, state: LearnState, ctx: Ctx): Promise<boolean> {
    const text = JSON.stringify({
        lastRunMs: state.lastRunMs,
        lastLabelMs: state.lastLabelMs,
        lastPromoteMs: state.lastPromoteMs,
        lock: { session: state.lock.session, untilMs: state.lock.untilMs },
        processed: state.processed.slice(-PROCESSED_LIMIT),
        blocked: state.blocked.slice(-BLOCKED_LIMIT),
    }) + '\n'

    return writeFile(io, dir, `${dir}/state.json`, text, ctx)
}

export async function writeState(io: Io, state: LearnState): Promise<boolean> {
    return withWrites(io, (dir, ctx) => putState(io, dir, state, ctx))
}

async function readLines(io: Io, path: string): Promise<string[]> {
    try {
        return (await io.read(path)).split('\n').filter(line => line !== '')
    } catch {
        return []
    }
}

async function appendLines(io: Io, dir: string, events: readonly LogEvent[], nowMs: number, ctx: Ctx): Promise<boolean> {
    const path = `${dir}/history.jsonl`
    const old = await readLines(io, path)
    const ts = new Date(nowMs).toISOString()
    const lines = [...old, ...events.map(e => JSON.stringify({ ts, ...e }))].slice(-HISTORY_LIMIT)

    return writeFile(io, dir, path, lines.join('\n') + '\n', ctx)
}

export async function appendHistory(io: Io, events: readonly HistoryEvent[], nowMs: number): Promise<boolean> {
    if (events.length === 0) {
        return true
    }

    return withWrites(io, (dir, ctx) => appendLines(io, dir, events, nowMs, ctx))
}

export async function applyEntries(io: Io, entries: readonly LearnedEntry[], nowMs: number): Promise<boolean> {
    if (entries.length === 0) {
        return true
    }

    return withWrites(io, async (dir, ctx) => {
        const layer = await readLayer(io)
        const wrote = await writeLayer(io, dir, { ...layer, entries: [...layer.entries, ...entries] }, ctx)
        if (!wrote) {
            return false
        }

        return appendLines(io, dir, entries.map((entry): LogEvent => ({ event: 'apply', entry })), nowMs, ctx)
    })
}

export async function removeEntries(io: Io, ids: readonly string[], event: 'rollback' | 'drop', reason: string, nowMs: number): Promise<boolean> {
    return withWrites(io, async (dir, ctx) => {
        const layer = await readLayer(io)
        const gone = new Set(ids)
        const removed = layer.entries.filter(e => gone.has(e.id))
        if (removed.length === 0) {
            return true
        }
        const wrote = await writeLayer(io, dir, { ...layer, entries: layer.entries.filter(e => !gone.has(e.id)) }, ctx)
        if (!wrote) {
            return false
        }
        const logged = await appendLines(io, dir, removed.map((e): LogEvent => ({ event, id: e.id, rule: e.rule, reason })), nowMs, ctx)
        if (!logged || event === 'drop') {
            return logged
        }
        // A rolled-back entry must not come back from a later learning run, so its key is blocked.
        const state = await readState(io)

        return putState(io, dir, { ...state, blocked: [...state.blocked, ...removed.map(e => keyOf(e))] }, ctx)
    })
}

export async function setStages(io: Io, changes: readonly { rule: string, stage: Stage, reason: string }[], nowMs: number): Promise<boolean> {
    if (changes.length === 0) {
        return true
    }

    return withWrites(io, async (dir, ctx) => {
        const layer = await readLayer(io)
        const stages: Record<string, Stage> = { ...layer.stages }
        for (const change of changes) {
            stages[change.rule] = change.stage
        }
        const wrote = await writeLayer(io, dir, { ...layer, stages }, ctx)
        if (!wrote) {
            return false
        }

        return appendLines(io, dir, changes.map((c): LogEvent => ({ event: 'stage', rule: c.rule, stage: c.stage, reason: c.reason })), nowMs, ctx)
    })
}

// Two sessions must not run the learning cycle at once. The lock is taken, then re-read: a racing session that
// wrote after us shows up in the re-read, and only the session that reads its own name back holds the lock.
export async function acquireLock(io: Io, session: string, nowMs: number): Promise<boolean> {
    return withWrites(io, async (dir, ctx) => {
        const state = await readState(io)
        if (state.lock.session !== '' && state.lock.session !== session && state.lock.untilMs > nowMs) {
            return false
        }
        const wrote = await putState(io, dir, { ...state, lock: { session, untilMs: nowMs + LOCK_MS } }, ctx)
        if (!wrote) {
            return false
        }

        return (await readState(io)).lock.session === session
    })
}

export async function endRun(io: Io, session: string, nowMs: number): Promise<void> {
    await withWrites(io, async (dir, ctx) => {
        const state = await readState(io)
        const lock = state.lock.session === session ? { session: '', untilMs: 0 } : state.lock

        return putState(io, dir, { ...state, lastRunMs: nowMs, lock }, ctx)
    })
}
