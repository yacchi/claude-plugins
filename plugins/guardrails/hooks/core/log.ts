import type { Io } from './io.ts'
import type { FireRecord } from './types.ts'

export type FireMeta = { session: string, cwd: string, humanTurn: number }

// The engine's fs has no append, so the module keeps each file's lines and
// rewrites the whole file. The lines are read once, on the first append, so a
// resumed session keeps the lines it wrote before.
type Entry = { lines: Promise<string[]>, queue: Promise<void>, mkdirRan: boolean }

const MAX_LINES = 5000
const MAX_DETAIL = 200
const MKDIR_TIMEOUT_MS = 5000

const files = new Map<string, Entry>()

const clean = (p: string): string => p.replace(/\/+/g, '/')

// Mirrors orchestra's stateDirOf for POSIX: an absolute XDG_STATE_HOME wins,
// else the home directory, which is HOME when set and USERPROFILE otherwise.
export async function stateDir(io: Io): Promise<string | undefined> {
    const xdg = await io.env('XDG_STATE_HOME')
    if (xdg !== undefined && xdg.startsWith('/')) {
        return clean(`${xdg}/claude-guardrails`)
    }
    const base = (await io.env('HOME')) || (await io.env('USERPROFILE'))
    if (!base) {
        return undefined
    }

    return clean(`${base}/.local/state/claude-guardrails`)
}

const lineOf = (ts: string, meta: FireMeta, record: FireRecord): string => {
    const base = {
        ts,
        session: meta.session,
        cwd: meta.cwd,
        humanTurn: meta.humanTurn,
        rule: record.rule,
        point: record.point,
        outcome: record.outcome,
        detail: record.detail.slice(0, MAX_DETAIL),
    }
    const learned = record.learned !== undefined && record.learned.length > 0 ? { learned: record.learned } : {}
    const judge = record.judgeMs === undefined ? {} : { judgeMs: record.judgeMs }

    return JSON.stringify({ ...base, ...learned, ...judge })
}

// Never rejects: a failed write drops the records from disk, but they stay in
// memory and go out with the next write that succeeds.
async function flush(io: Io, entry: Entry, path: string, fileDir: string): Promise<void> {
    const text = (await entry.lines).join('\n') + '\n'
    try {
        await io.write(path, text)

        return
    } catch {
        // A missing directory is the usual cause; create it once per file.
    }
    if (entry.mkdirRan) {
        return
    }
    entry.mkdirRan = true
    try {
        await io.run(['mkdir', '-p', fileDir], MKDIR_TIMEOUT_MS)
    } catch {
        // Retried below either way; a failure there is dropped.
    }
    try {
        await io.write(path, text)
    } catch {
        // Dropped; the lines stay in memory for the next write.
    }
}

// Appends records to <stateDir>/fires/<session>.jsonl. Never rejects; empty records write nothing.
export async function appendFires(io: Io, meta: FireMeta, records: readonly FireRecord[]): Promise<void> {
    try {
        if (records.length === 0) {
            return
        }
        const dir = await stateDir(io)
        if (dir === undefined) {
            return
        }
        const path = `${dir}/fires/${meta.session}.jsonl`
        const fileDir = `${dir}/fires`
        const ts = new Date(await io.now()).toISOString()

        let entry = files.get(path)
        if (entry === undefined) {
            // Set synchronously, before any await, so concurrent first appends share one read.
            entry = {
                lines: io.read(path).then(text => text.split('\n').filter(line => line !== ''), () => []),
                queue: Promise.resolve(),
                mkdirRan: false,
            }
            files.set(path, entry)
        }

        const lines = await entry.lines
        lines.push(...records.map(record => lineOf(ts, meta, record)))
        lines.splice(0, lines.length - MAX_LINES)

        entry.queue = entry.queue.then(() => flush(io, entry, path, fileDir))
        await entry.queue
    } catch {
        // Logging must never affect the session.
    }
}
