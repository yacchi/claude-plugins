import { describe, expect, test } from 'claude-code/testing'
import type { Io } from './io.ts'
import type { LearnedEntry } from './learned.ts'
import { keyOf } from './learned.ts'
import {
    acquireLock,
    appendHistory,
    applyEntries,
    endRun,
    invalidate,
    LOCK_MS,
    learnedDir,
    loadSnapshot,
    readLayer,
    readState,
    RELEARN_SINCE_MS,
    removeEntries,
    setStages,
    SNAPSHOT_TTL_MS,
    writeState,
} from './store.ts'

// Every test gets its own HOME, so cached snapshots and files never leak between tests.
let seq = 0
const home = (): string => `/t${++seq}`
const dirOf = (h: string): string => `${h}/.local/state/claude-guardrails/learned`
const NOW = 1796266800000
const ts = (ms: number): string => new Date(ms).toISOString()

const entry = (id: string, text = 'generic text'): LearnedEntry => ({
    id,
    rule: 'completion',
    kind: 'example',
    example: { text, fire: true },
    reason: 'generic reason',
    appliedMs: 1,
})
const layerText = (...entries: LearnedEntry[]): string => JSON.stringify({ version: 1, entries, stages: {} }) + '\n'
const ids = (snap: { layer: { entries: readonly LearnedEntry[] } }): string[] => snap.layer.entries.map(e => e.id)

type Options = {
    env?: Readonly<Record<string, string>>,
    envFails?: boolean,
    files?: Readonly<Record<string, string>>,
    dirs?: readonly string[],
    failAlways?: boolean,
    // Texts served by successive reads of a path before the stored file: another session writing in between.
    racing?: Readonly<Record<string, readonly string[]>>,
}

const fakeIo = (options: Options = {}) => {
    const files = new Map<string, string>(Object.entries(options.files ?? {}))
    const dirs = new Set<string>(options.dirs ?? [])
    const racing = new Map<string, string[]>(Object.entries(options.racing ?? {}).map(([path, texts]): [string, string[]] => [path, [...texts]]))
    const reads: string[] = []
    const writes: string[] = []
    const runs: { argv: string[], timeoutMs: number }[] = []
    const io = {
        env: async (name: string) => {
            if (options.envFails) {
                throw new Error('env failed')
            }

            return options.env?.[name]
        },
        read: async (path: string) => {
            reads.push(path)
            const queued = racing.get(path)
            if (queued !== undefined && queued.length > 0) {
                return queued.shift() as string
            }
            const text = files.get(path)
            if (text === undefined) {
                throw new Error(`missing ${path}`)
            }

            return text
        },
        write: async (path: string, text: string) => {
            writes.push(path)
            const dir = path.slice(0, path.lastIndexOf('/'))
            if (options.failAlways || !dirs.has(dir)) {
                throw new Error(`cannot write ${path}`)
            }
            files.set(path, text)
        },
        run: async (argv: readonly string[], timeoutMs: number) => {
            runs.push({ argv: [...argv], timeoutMs })
            if (argv[0] === 'mkdir' && argv[1] === '-p') {
                dirs.add(argv[2])
            }

            return { exitCode: 0 }
        },
        now: async () => NOW,
        complete: async () => {
            throw new Error('unused')
        },
        subscription: async () => {
            throw new Error('unused')
        },
        messages: async () => {
            throw new Error('unused')
        },
    } as unknown as Io

    return { io, files, reads, writes, runs }
}

describe('learnedDir', () => {
    test('sits under the state directory, and is undefined without a home', async () => {
        invalidate()
        const { io: xdg } = fakeIo({ env: { XDG_STATE_HOME: '/x', HOME: '/h' } })
        expect(await learnedDir(xdg)).toBe('/x/claude-guardrails/learned')
        const { io: plain } = fakeIo({ env: { HOME: '/h' } })
        expect(await learnedDir(plain)).toBe('/h/.local/state/claude-guardrails/learned')
        const { io: none } = fakeIo()
        expect(await learnedDir(none)).toBeUndefined()
    })
})

describe('loadSnapshot', () => {
    test('keeps a snapshot for the TTL, then reloads; reading writes and runs nothing', async () => {
        invalidate()
        const h = home()
        const path = `${dirOf(h)}/layer.json`
        const { io, files, writes, runs } = fakeIo({ env: { HOME: h }, files: { [path]: layerText(entry('L000000000a')) } })
        expect(ids(await loadSnapshot(io, 1000))).toEqual(['L000000000a'])

        files.set(path, layerText(entry('L000000000b', 'generic text two')))
        expect(ids(await loadSnapshot(io, 1000 + SNAPSHOT_TTL_MS))).toEqual(['L000000000a'])
        expect(ids(await loadSnapshot(io, 1000 + SNAPSHOT_TTL_MS + 1))).toEqual(['L000000000b'])

        expect(writes).toEqual([])
        expect(runs).toEqual([])
    })

    test('a write invalidates the cache, so the next load at the same time sees it', async () => {
        invalidate()
        const { io } = fakeIo({ env: { HOME: home() } })
        expect(ids(await loadSnapshot(io, NOW))).toEqual([])
        expect(await applyEntries(io, [entry('L000000000a')], NOW)).toBe(true)
        expect(ids(await loadSnapshot(io, NOW))).toEqual(['L000000000a'])
    })

    test('an unknown state directory gives the shipped layer without reading', async () => {
        invalidate()
        const { io, reads } = fakeIo({ envFails: true })
        expect(ids(await loadSnapshot(io, NOW))).toEqual([])
        expect(reads).toEqual([])
    })
})

describe('applyEntries', () => {
    test('an empty batch reads and writes nothing', async () => {
        invalidate()
        const { io, reads, writes } = fakeIo({ env: { HOME: home() } })
        expect(await applyEntries(io, [], NOW)).toBe(true)
        expect(reads).toEqual([])
        expect(writes).toEqual([])
    })

    test('a permission entry learned before its question changed is not read, and other entries stay', async () => {
        const h = home()
        const since = RELEARN_SINCE_MS.permission!
        const stale = { ...entry('L000000000a'), rule: 'permission', appliedMs: since - 1 }
        const fresh = { ...entry('L000000000b', 'other'), rule: 'permission', appliedMs: since }
        const { io } = fakeIo({ env: { HOME: h }, files: { [`${dirOf(h)}/layer.json`]: layerText(stale, fresh, entry('L000000000c')) } })
        expect(ids(await loadSnapshot(io, NOW))).toEqual(['L000000000b', 'L000000000c'])
        expect((await readLayer(io)).entries.map(e => e.id)).toEqual(['L000000000b', 'L000000000c'])
    })

    test('a corrupt layer.json reads as empty, and the next write replaces it', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [`${dir}/layer.json`]: '{bad' } })
        expect(await readLayer(io)).toEqual({ version: 1, entries: [], stages: {} })
        expect(await applyEntries(io, [entry('L000000000a')], NOW)).toBe(true)
        expect(files.get(`${dir}/layer.json`)).toBe(layerText(entry('L000000000a')))
    })

    test('a missing directory is created once and both files are written', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files, runs } = fakeIo({ env: { HOME: h } })
        expect(await applyEntries(io, [entry('L000000000a')], NOW)).toBe(true)
        expect(runs).toEqual([{ argv: ['mkdir', '-p', dir], timeoutMs: 5000 }])
        expect(files.has(`${dir}/layer.json`)).toBe(true)
        expect(files.has(`${dir}/history.jsonl`)).toBe(true)
    })

    test('writes that keep failing return false after a single mkdir', async () => {
        invalidate()
        const { io, runs } = fakeIo({ env: { HOME: home() }, failAlways: true })
        expect(await applyEntries(io, [entry('L000000000a')], NOW)).toBe(false)
        expect(runs).toHaveLength(1)
    })

    test('history keeps the newest 5000 lines, and an apply line starts with ts', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const seed = Array.from({ length: 4999 }, (_, i) => `{"n":${i}}`)
        const { io, files } = fakeIo({
            env: { HOME: h },
            dirs: [dir],
            files: { [`${dir}/history.jsonl`]: seed.join('\n') + '\n' },
        })
        expect(await applyEntries(io, [entry('L000000000a'), entry('L000000000b', 'generic text two')], NOW)).toBe(true)
        const lines = (files.get(`${dir}/history.jsonl`) ?? '').split('\n').filter(line => line !== '')
        expect(lines).toHaveLength(5000)
        expect(lines[0]).toBe('{"n":1}')
        expect(lines[4998].startsWith('{"ts":')).toBe(true)
        expect(JSON.parse(lines[4998])).toEqual({ ts: ts(NOW), event: 'apply', entry: entry('L000000000a') })
    })
})

describe('removeEntries', () => {
    test('a rollback drops the entry it names, logs it and blocks its key; unknown ids are ignored', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const kept = entry('L000000000a')
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [`${dir}/layer.json`]: layerText(kept) } })
        expect(await removeEntries(io, ['L000000000a', 'L000000000z'], 'rollback', 'generic reason', NOW)).toBe(true)
        expect(files.get(`${dir}/layer.json`)).toBe(layerText())
        expect(files.get(`${dir}/history.jsonl`)).toBe(JSON.stringify({ ts: ts(NOW), event: 'rollback', id: 'L000000000a', rule: 'completion', reason: 'generic reason' }) + '\n')
        expect(JSON.parse(files.get(`${dir}/state.json`) ?? '{}').blocked).toEqual([keyOf(kept)])
    })

    test('a drop logs the removal and leaves state.json alone', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [`${dir}/layer.json`]: layerText(entry('L000000000a')) } })
        expect(await removeEntries(io, ['L000000000a'], 'drop', 'generic reason', NOW)).toBe(true)
        expect(files.has(`${dir}/state.json`)).toBe(false)
        expect(JSON.parse(files.get(`${dir}/history.jsonl`) ?? '{}').event).toBe('drop')
    })

    test('ids that match nothing write nothing', async () => {
        invalidate()
        const { io, writes } = fakeIo({ env: { HOME: home() } })
        expect(await removeEntries(io, ['L000000000z'], 'rollback', 'generic reason', NOW)).toBe(true)
        expect(writes).toEqual([])
    })
})

describe('setStages', () => {
    test('sets the stage and logs it', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir] })
        expect(await setStages(io, [{ rule: 'completion', stage: 'blocking', reason: 'generic reason' }], NOW)).toBe(true)
        expect(JSON.parse(files.get(`${dir}/layer.json`) ?? '{}').stages).toEqual({ completion: 'blocking' })
        expect(JSON.parse(files.get(`${dir}/history.jsonl`) ?? '{}')).toEqual({ ts: ts(NOW), event: 'stage', rule: 'completion', stage: 'blocking', reason: 'generic reason' })
    })
})

describe('readState and writeState', () => {
    test('an ill-typed key takes its default and the others are kept', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const text = JSON.stringify({ lastRunMs: 'x', lastLabelMs: 7, lock: { session: 1 }, processed: ['a', 2], blocked: ['b'] })
        const { io } = fakeIo({ env: { HOME: h }, files: { [`${dir}/state.json`]: text } })
        expect(await readState(io)).toEqual({ lastRunMs: 0, lastLabelMs: 7, lastPromoteMs: 0, lock: { session: '', untilMs: 0 }, processed: [], blocked: ['b'] })
    })

    test('writeState keeps the newest 3000 processed and 500 blocked', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir] })
        const processed = Array.from({ length: 3001 }, (_, i) => `p${i}`)
        const blocked = Array.from({ length: 501 }, (_, i) => `b${i}`)
        const state = { lastRunMs: 0, lastLabelMs: 0, lastPromoteMs: 0, lock: { session: '', untilMs: 0 }, processed, blocked }
        expect(await writeState(io, state)).toBe(true)
        const saved = JSON.parse(files.get(`${dir}/state.json`) ?? '{}')
        expect(saved.processed).toHaveLength(3000)
        expect(saved.processed[0]).toBe('p1')
        expect(saved.blocked).toHaveLength(500)
        expect(saved.blocked[0]).toBe('b1')
    })

    test('appendHistory with no events touches nothing', async () => {
        invalidate()
        const { io, reads, writes } = fakeIo({ env: { HOME: home() } })
        expect(await appendHistory(io, [], NOW)).toBe(true)
        expect(reads).toEqual([])
        expect(writes).toEqual([])
    })
})

describe('acquireLock and endRun', () => {
    const stateText = (lock: { session: string, untilMs: number }): string =>
        JSON.stringify({ lastRunMs: 0, lastLabelMs: 0, lastPromoteMs: 0, lock, processed: [], blocked: [] }) + '\n'

    test('a live lock of another session is refused without a write', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, writes } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [`${dir}/state.json`]: stateText({ session: 's2', untilMs: NOW + 1 }) } })
        expect(await acquireLock(io, 's1', NOW)).toBe(false)
        expect(writes).toEqual([])
    })

    test('an expired lock of another session is taken for LOCK_MS', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [`${dir}/state.json`]: stateText({ session: 's2', untilMs: NOW }) } })
        expect(await acquireLock(io, 's1', NOW)).toBe(true)
        expect(JSON.parse(files.get(`${dir}/state.json`) ?? '{}').lock).toEqual({ session: 's1', untilMs: NOW + LOCK_MS })
    })

    test('a racing session that wins the write after ours makes acquireLock return false', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const statePath = `${dir}/state.json`
        const { io } = fakeIo({
            env: { HOME: h },
            dirs: [dir],
            racing: {
                [statePath]: [
                    stateText({ session: '', untilMs: 0 }),
                    stateText({ session: 's2', untilMs: NOW + 1 }),
                ],
            },
        })
        expect(await acquireLock(io, 's1', NOW)).toBe(false)
    })

    test('endRun clears only its own lock and stamps the run', async () => {
        invalidate()
        const h = home()
        const dir = dirOf(h)
        const statePath = `${dir}/state.json`
        const { io, files } = fakeIo({ env: { HOME: h }, dirs: [dir], files: { [statePath]: stateText({ session: 's1', untilMs: NOW + LOCK_MS }) } })
        await endRun(io, 's3', NOW + 5)
        expect(JSON.parse(files.get(statePath) ?? '{}').lock).toEqual({ session: 's1', untilMs: NOW + LOCK_MS })
        await endRun(io, 's1', NOW + 10)
        const saved = JSON.parse(files.get(statePath) ?? '{}')
        expect(saved.lock).toEqual({ session: '', untilMs: 0 })
        expect(saved.lastRunMs).toBe(NOW + 10)
    })

    test('an unknown state directory fails every writer quietly, without touching the Io', async () => {
        invalidate()
        const { io, reads, writes, runs } = fakeIo({ envFails: true })
        expect(await applyEntries(io, [entry('L000000000a')], NOW)).toBe(false)
        expect(await acquireLock(io, 's1', NOW)).toBe(false)
        expect(await writeState(io, { lastRunMs: 0, lastLabelMs: 0, lastPromoteMs: 0, lock: { session: '', untilMs: 0 }, processed: [], blocked: [] })).toBe(false)
        expect(reads).toEqual([])
        expect(writes).toEqual([])
        expect(runs).toEqual([])
    })
})
