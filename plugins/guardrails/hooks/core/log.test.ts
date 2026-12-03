import { describe, expect, test } from 'claude-code/testing'
import type { Io } from './io.ts'
import { appendFires, stateDir } from './log.ts'

// The fire log is appended through a fake Io only: each test uses its own
// session id, since the module keeps per-file state across tests.

const DIR = '/h/.local/state/claude-guardrails'
const fireFile = (session: string) => `${DIR}/fires/${session}.jsonl`
const meta = (session: string) => ({ session, cwd: '/w', humanTurn: 3 })
const record = (detail = 'x', judgeMs?: number, learned?: readonly string[]) => ({
    rule: 'completion',
    point: 'stop' as const,
    outcome: 'blocked' as const,
    detail,
    ...(judgeMs === undefined ? {} : { judgeMs }),
    ...(learned === undefined ? {} : { learned }),
})

type Options = {
    env?: Readonly<Record<string, string>>,
    dirs?: readonly string[],
    failAlways?: boolean,
    nowFails?: boolean,
    envFails?: boolean,
}

const fakeIo = (options: Options = {}) => {
    const files = new Map<string, string>()
    const dirs = new Set<string>(options.dirs ?? [])
    const reads: string[] = []
    const writes: string[] = []
    const runs: { argv: string[], timeoutMs: number }[] = []
    const io: Io = {
        env: async name => {
            if (options.envFails) {
                throw new Error('env failed')
            }

            return options.env?.[name]
        },
        read: async path => {
            reads.push(path)
            const text = files.get(path)
            if (text === undefined) {
                throw new Error(`missing ${path}`)
            }

            return text
        },
        write: async (path, text) => {
            writes.push(path)
            const dir = path.slice(0, path.lastIndexOf('/'))
            if (options.failAlways || !dirs.has(dir)) {
                throw new Error(`cannot write ${path}`)
            }
            files.set(path, text)
        },
        run: async (argv, timeoutMs) => {
            runs.push({ argv: [...argv], timeoutMs })
            if (argv[0] === 'mkdir' && argv[1] === '-p') {
                dirs.add(argv[2])
            }

            return { exitCode: 0 }
        },
        now: async () => {
            if (options.nowFails) {
                throw new Error('clock failed')
            }

            return 1796266800000
        },
        complete: async () => {
            throw new Error('unused')
        },
        subscription: async () => {
            throw new Error('unused')
        },
        messages: async () => {
            throw new Error('unused')
        },
    }

    return { io, files, reads, writes, runs }
}

describe('stateDir', () => {
    test('uses an absolute XDG_STATE_HOME', async () => {
        const { io } = fakeIo({ env: { XDG_STATE_HOME: '/xdg/', HOME: '/h' } })

        expect(await stateDir(io)).toBe('/xdg/claude-guardrails')
    })

    test('ignores a relative XDG_STATE_HOME and falls back to HOME', async () => {
        const { io } = fakeIo({ env: { XDG_STATE_HOME: 'rel', HOME: '/h/' } })

        expect(await stateDir(io)).toBe('/h/.local/state/claude-guardrails')
    })

    test('treats an empty XDG_STATE_HOME as unset', async () => {
        const { io } = fakeIo({ env: { XDG_STATE_HOME: '', HOME: '/h' } })

        expect(await stateDir(io)).toBe('/h/.local/state/claude-guardrails')
    })

    test('falls back to USERPROFILE only when HOME is empty', async () => {
        const { io } = fakeIo({ env: { HOME: '', USERPROFILE: '/u' } })

        expect(await stateDir(io)).toBe('/u/.local/state/claude-guardrails')
    })

    test('is undefined when no home is known', async () => {
        const { io } = fakeIo({ env: { HOME: '', USERPROFILE: '' } })

        expect(await stateDir(io)).toBeUndefined()
    })

    test('collapses doubled slashes', async () => {
        const { io } = fakeIo({ env: { HOME: '/h//' } })

        expect(await stateDir(io)).toBe('/h/.local/state/claude-guardrails')
    })
})

describe('appendFires', () => {
    test('writes one JSON line with the keys in order', async () => {
        const session = 'fmt-1'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x', 1234)])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"fmt-1","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x","judgeMs":1234}\n')
    })

    test('omits judgeMs when the record has none', async () => {
        const session = 'fmt-2'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x')])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"fmt-2","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x"}\n')
    })

    test('writes learned between detail and judgeMs', async () => {
        const session = 'learned-1'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x', 1234, ['Lk3j9x0a1b2', 'Lm4'])])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"learned-1","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x","learned":["Lk3j9x0a1b2","Lm4"],"judgeMs":1234}\n')
    })

    test('writes learned alone after detail when there is no judgeMs', async () => {
        const session = 'learned-2'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x', undefined, ['Lk3j9x0a1b2'])])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"learned-2","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x","learned":["Lk3j9x0a1b2"]}\n')
    })

    test('omits learned when the record has none', async () => {
        const session = 'learned-3'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x')])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"learned-3","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x"}\n')
    })

    test('omits learned when it is an empty array', async () => {
        const session = 'learned-4'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('x', 1234, [])])

        expect(files.get(fireFile(session))).toBe('{"ts":"2026-12-03T03:00:00.000Z","session":"learned-4","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x","judgeMs":1234}\n')
    })

    test('cuts detail to 200 characters', async () => {
        const session = 'detail-1'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('a'.repeat(250))])

        const line = JSON.parse(files.get(fireFile(session))!.trimEnd())
        expect(line.detail).toBe('a'.repeat(200))
    })

    test('keeps the lines of an existing file ahead of the new ones', async () => {
        const session = 'resume-1'
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })
        files.set(fireFile(session), 'old1\nold2\n')

        await appendFires(io, meta(session), [record('x')])

        expect(files.get(fireFile(session))).toBe('old1\nold2\n{"ts":"2026-12-03T03:00:00.000Z","session":"resume-1","cwd":"/w","humanTurn":3,"rule":"completion","point":"stop","outcome":"blocked","detail":"x"}\n')
    })

    test('reads the file once across two appends', async () => {
        const session = 'read-once-1'
        const { io, reads } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await appendFires(io, meta(session), [record('a')])
        await appendFires(io, meta(session), [record('b')])

        expect(reads.filter(path => path === fireFile(session))).toHaveLength(1)
    })

    test('concurrent first appends share one read and keep both lines', async () => {
        const session = 'concurrent-1'
        const { io, files, reads } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })

        await Promise.all([
            appendFires(io, meta(session), [record('a')]),
            appendFires(io, meta(session), [record('b')]),
        ])

        const lines = files.get(fireFile(session))!.trimEnd().split('\n')
        expect(lines).toHaveLength(2)
        expect(lines.map(line => JSON.parse(line).detail)).toEqual(['a', 'b'])
        expect(reads.filter(path => path === fireFile(session))).toHaveLength(1)
    })

    test('creates a missing directory once and retries the write', async () => {
        const session = 'mkdir-1'
        const { io, files, runs } = fakeIo({ env: { HOME: '/h' } })

        await appendFires(io, meta(session), [record('x')])

        expect(runs).toEqual([{ argv: ['mkdir', '-p', `${DIR}/fires`], timeoutMs: 5000 }])
        expect(files.get(fireFile(session))).toContain('"detail":"x"')
    })

    test('never runs mkdir again for the same path', async () => {
        const session = 'mkdir-2'
        const { io, runs, writes } = fakeIo({ env: { HOME: '/h' }, failAlways: true })

        await appendFires(io, meta(session), [record('a')])
        await appendFires(io, meta(session), [record('b')])

        expect(runs).toHaveLength(1)
        expect(writes).toHaveLength(3)
    })

    test('resolves when every write fails, after one mkdir and two writes', async () => {
        const session = 'fail-1'
        const { io, runs, writes } = fakeIo({ env: { HOME: '/h' }, failAlways: true })

        await appendFires(io, meta(session), [record('x')])

        expect(runs).toHaveLength(1)
        expect(writes).toHaveLength(2)
    })

    test('writes nothing when the clock rejects', async () => {
        const session = 'clock-1'
        const { io, writes, runs } = fakeIo({ env: { HOME: '/h' }, nowFails: true })

        await appendFires(io, meta(session), [record('x')])

        expect(writes).toHaveLength(0)
        expect(runs).toHaveLength(0)
    })

    test('writes nothing when the environment rejects', async () => {
        const session = 'env-1'
        const { io, writes } = fakeIo({ envFails: true })

        await appendFires(io, meta(session), [record('x')])

        expect(writes).toHaveLength(0)
    })

    test('writes nothing when no home is known', async () => {
        const session = 'nohome-1'
        const { io, writes, runs } = fakeIo({ env: {} })

        await appendFires(io, meta(session), [record('x')])

        expect(writes).toHaveLength(0)
        expect(runs).toHaveLength(0)
    })

    test('makes no io call for empty records', async () => {
        const session = 'empty-1'
        const { io, files, reads, writes, runs } = fakeIo({ env: { HOME: '/h' } })

        await appendFires(io, meta(session), [])

        expect(files.size).toBe(0)
        expect(reads).toHaveLength(0)
        expect(writes).toHaveLength(0)
        expect(runs).toHaveLength(0)
    })

    test('keeps only the newest 5000 lines', async () => {
        const session = 'cap-1'
        const existing = Array.from({ length: 4999 }, (_, i) => `old${i}`)
        const { io, files } = fakeIo({ env: { HOME: '/h' }, dirs: [`${DIR}/fires`] })
        files.set(fireFile(session), `${existing.join('\n')}\n`)

        await appendFires(io, meta(session), [record('n1'), record('n2'), record('n3')])

        const lines = files.get(fireFile(session))!.trimEnd().split('\n')
        expect(lines).toHaveLength(5000)
        expect(lines[0]).toBe('old2')
        expect(JSON.parse(lines[4999]).detail).toBe('n3')
        expect(JSON.parse(lines[4997]).detail).toBe('n1')
    })
})
