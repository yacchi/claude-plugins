import { describe, expect, test } from 'claude-code/testing'
import { LABEL_GAP_MS, LEARN_GAP_MS, LEARN_IDLE_MS, PROMOTE_GAP_MS, PY_TIMEOUT_MS, onLearnTick } from './cycle.ts'
import { noteTurnEnd } from './ledger.ts'
import { invalidate, LOCK_MS } from './store.ts'
import { keyOf } from './learned.ts'
import { PROMOTED } from '../rules/promoted.ts'
import type { CompleteRequest, Io, SessionFacts } from './io.ts'
import type { Rule } from './types.ts'
import type { LearnedEntry, Stage } from './learned.ts'

// The learning cycle against a fake host: every CLI step is a handler keyed by its subcommand, files live in a Map,
// and no engine event is fired. Each test uses its own session id, because the idle ledger and the run flag are
// module state.

const T = 1_800_000_000_000
const DIR = '/h/.local/state/claude-guardrails/learned'
const LAYER = DIR + '/layer.json'
const STATE = DIR + '/state.json'
const HISTORY = DIR + '/history.jsonl'
const PLUGIN_JSON = '/w/repo/plugins/guardrails/.claude-plugin/plugin.json'
const MARKET_JSON = '/w/repo/.claude-plugin/marketplace.json'
const DEV_REPO = {
    [PLUGIN_JSON]: '{"name":"guardrails","version":"0.2.0"}',
    [MARKET_JSON]: '{}',
}

type RunResult = { exitCode: number, stdout: string, stderr: string }
type Handler = (stdin: string | undefined) => Promise<RunResult> | RunResult
type Answer = { isAnswered: boolean, text?: string }

const ok = (v: unknown): RunResult => ({ exitCode: 0, stdout: JSON.stringify(v) + '\n', stderr: '' })
const fail = (stdout = ''): RunResult => ({ exitCode: 1, stdout, stderr: '' })

type Opts = {
    env?: Record<string, string>,
    files?: Record<string, string>,
    subscription?: boolean,
    failNow?: boolean,
    complete?: (req: CompleteRequest) => Promise<Answer>,
    py?: Record<string, Handler>,
}

const fakeIo = (opts: Opts = {}) => {
    const files = new Map<string, string>(Object.entries(opts.files ?? {}))
    const clock = { now: T, nowCalls: 0 }
    const calls = {
        env: [] as string[],
        reads: [] as string[],
        writes: [] as string[],
        runs: [] as { argv: readonly string[], timeoutMs: number, stdin: string | undefined }[],
        complete: [] as CompleteRequest[],
        subscription: 0,
    }
    const py: Record<string, Handler> = {
        evaluate: () => ok({ rollback: [], stages: [], promotable: [], promotable_stages: [] }),
        signals: () => ok({ signals: [] }),
        scan: () => ok({ hits: [] }),
        promote: () => ok({ status: 'nothing' }),
        ...opts.py,
    }
    const io = {
        pluginRoot: '/p',
        env: async (name: string) => {
            calls.env.push(name)

            return (opts.env ?? { HOME: '/h' })[name]
        },
        read: async (path: string) => {
            calls.reads.push(path)
            const text = files.get(path)
            if (text === undefined) {
                throw new Error('missing')
            }

            return text
        },
        write: async (path: string, text: string) => {
            calls.writes.push(path)
            files.set(path, text)
        },
        run: async (argv: readonly string[], timeoutMs: number, stdin?: string) => {
            calls.runs.push({ argv, timeoutMs, stdin })
            if (argv[0] === 'mkdir') {
                return { exitCode: 0, stdout: '', stderr: '' }
            }
            const handler = py[argv[2] as string]
            if (handler === undefined) {
                throw new Error('no handler')
            }

            return await handler(stdin)
        },
        now: async () => {
            clock.nowCalls += 1
            if (opts.failNow && clock.nowCalls >= 2) {
                throw new Error('now')
            }

            return clock.now
        },
        complete: async (req: CompleteRequest) => {
            calls.complete.push(req)

            return opts.complete ? opts.complete(req) : { isAnswered: true, text: '{"decisions":[]}' }
        },
        subscription: async () => {
            calls.subscription += 1

            return opts.subscription ?? true
        },
        messages: async () => [],
    }

    return { io: io as unknown as Io, files, calls, clock, py }
}

const RA = { id: 'rule-a', point: 'stop', action: 'block', detect: () => undefined, learn: { about: 'generic rule', examples: true } } as unknown as Rule
const RM = { id: 'rule-m', point: 'stop', action: 'block', detect: () => undefined, learn: { about: 'generic rule', examples: true }, managed: true } as unknown as Rule
const RC = { id: 'rule-c', point: 'stop', action: 'block', detect: () => undefined } as unknown as Rule
const RULES: readonly Rule[] = [RA, RM, RC]

const facts = (id: string, root = '/w/repo'): SessionFacts => ({ id, cwd: '/w/repo', root })

let seq = 0
// A fresh session that has been idle exactly LEARN_IDLE_MS.
const session = (): string => {
    seq += 1
    const id = `session-${seq}`
    noteTurnEnd(id, T - LEARN_IDLE_MS)

    return id
}

const sig = (id: string, kind: string, weight: number, ts: string, rule = 'rule-a') => ({
    id, kind, rule, ts, session: 'session-1', weight,
    excerpt: { prompt: '', reply: '', calls: '', guard: '', reason: '', next: '' },
})
const ts = (sec: number): string => `2026-12-01T00:00:${String(sec).padStart(2, '0')}.000Z`

// A learn batch: weights 2 + 1 reach MIN_WEIGHT.
const LEARN_PAIR = [sig('a00000000001', 'pushback', 2, ts(1)), sig('a00000000002', 'escape', 1, ts(2))]

const change = (text: string) => ({ rule: 'rule-a', kind: 'example', example: { text, fire: false }, reason: 'generic reason' })
const reply = (...decisions: unknown[]): Answer => ({ isAnswered: true, text: JSON.stringify({ decisions }) })
const fp = (signal: string, text: string) => ({ signal, verdict: 'false-positive', change: change(text) })

const localEntry = (id: string, text: string, rule = 'rule-a', kind = 'example'): LearnedEntry => ({
    id, rule, kind, example: { text, fire: false }, reason: 'generic reason', appliedMs: 5,
} as LearnedEntry)
const layerText = (entries: readonly LearnedEntry[], stages: Record<string, Stage> = {}): string =>
    JSON.stringify({ version: 1, entries, stages }) + '\n'

const stateText = (over: Record<string, unknown>): string => JSON.stringify({
    lastRunMs: 0, lastLabelMs: 0, lastPromoteMs: 0, lock: { session: '', untilMs: 0 }, processed: [], blocked: [], ...over,
}) + '\n'

const readJson = (files: Map<string, string>, path: string): Record<string, any> => JSON.parse(files.get(path) ?? '{}')
const history = (files: Map<string, string>): Record<string, any>[] =>
    (files.get(HISTORY) ?? '').split('\n').filter(l => l !== '').map(l => JSON.parse(l))
const cliRuns = (calls: { runs: { argv: readonly string[] }[] }, sub?: string) =>
    calls.runs.filter(r => r.argv[0] === 'python3' && (sub === undefined || r.argv[2] === sub))

const tick = async (h: ReturnType<typeof fakeIo>, id: string, rules: readonly Rule[] = RULES, root = '/w/repo') => {
    invalidate()
    await onLearnTick(h.io, rules, facts(id, root))
}

describe('gate', () => {
    test('an unknown idle time, 299_999 ms of idleness or no subscription touch nothing but the clock', async () => {
        for (const setup of ['unknown', 'short', 'nosub']) {
            seq += 1
            const id = `session-${seq}`
            if (setup === 'short') {
                noteTurnEnd(id, T - LEARN_IDLE_MS + 1)
            } else if (setup === 'nosub') {
                noteTurnEnd(id, T - LEARN_IDLE_MS)
            }
            const h = fakeIo({ subscription: setup !== 'nosub' })
            await tick(h, id)
            expect(h.clock.nowCalls).toBe(1)
            expect(h.calls.env.length + h.calls.reads.length + h.calls.writes.length + h.calls.runs.length + h.calls.complete.length).toBe(0)
            expect(h.calls.subscription).toBe(setup === 'nosub' ? 1 : 0)
        }
    })

    test('exactly LEARN_IDLE_MS runs evaluate with the documented argv', async () => {
        const h = fakeIo()
        await tick(h, session())
        const ev = cliRuns(h.calls, 'evaluate')
        expect(ev.length).toBe(1)
        expect(ev[0]).toEqual({
            argv: ['python3', '/p/bin/guardrails-measure', 'evaluate', '--json', '--state', '/h/.local/state/claude-guardrails', '--projects', '/h/.claude/projects'],
            timeoutMs: 300000,
            stdin: undefined,
        })
    })

    test('CLAUDE_CONFIG_DIR names the projects directory', async () => {
        const h = fakeIo({ env: { HOME: '/h', CLAUDE_CONFIG_DIR: '/c' } })
        await tick(h, session())
        expect(cliRuns(h.calls, 'evaluate')[0]!.argv.slice(-2)).toEqual(['--projects', '/c/projects'])
    })

    test('a run within LEARN_GAP_MS reads the state once and writes nothing; at the gap it runs', async () => {
        const h = fakeIo({ files: { [STATE]: stateText({ lastRunMs: T - LEARN_GAP_MS + 1 }) } })
        await tick(h, session())
        expect(h.calls.reads.filter(p => p === STATE).length).toBe(1)
        expect(h.calls.writes.length).toBe(0)
        expect(h.calls.runs.length).toBe(0)

        const h2 = fakeIo({ files: { [STATE]: stateText({ lastRunMs: T - LEARN_GAP_MS }) } })
        await tick(h2, session())
        expect(cliRuns(h2.calls, 'evaluate').length).toBe(1)
    })

    test("another session's unexpired lock stops the run without a write", async () => {
        const h = fakeIo({ files: { [STATE]: stateText({ lock: { session: 'session-other', untilMs: T + 1 } }) } })
        await tick(h, session())
        expect(h.calls.runs.length).toBe(0)
        expect(h.calls.writes.length).toBe(0)
    })

    test('a second tick during a run makes no io call', async () => {
        let open: () => void = () => {}
        const gate = new Promise<void>(resolve => {
            open = resolve
        })
        const h = fakeIo({
            py: {
                evaluate: async () => {
                    await gate

                    return ok({ rollback: [], stages: [], promotable: [], promotable_stages: [] })
                },
            },
        })
        const first = onLearnTick(h.io, RULES, facts(session()))
        for (let i = 0; i < 1000 && cliRuns(h.calls, 'evaluate').length === 0; i += 1) {
            await Promise.resolve()
        }
        expect(cliRuns(h.calls, 'evaluate').length).toBe(1)
        const nowBefore = h.clock.nowCalls
        await onLearnTick(h.io, RULES, facts(session()))
        expect(h.clock.nowCalls).toBe(nowBefore)
        expect(cliRuns(h.calls, 'evaluate').length).toBe(1)
        open()
        await first
    })
})

describe('end of run', () => {
    const released = (files: Map<string, string>) => {
        const st = readJson(files, STATE)
        expect(st.lastRunMs).toBe(T)
        expect(st.lock).toEqual({ session: '', untilMs: 0 })
    }

    test('a full run records lastRunMs and releases the lock', async () => {
        const h = fakeIo({ files: DEV_REPO })
        await tick(h, session())
        released(h.files)
    })

    test('io.now throwing on its second call still ends the run', async () => {
        const h = fakeIo({
            failNow: true,
            files: DEV_REPO,
            py: { evaluate: () => ok({ rollback: [], stages: [], promotable: ['L0000000001'], promotable_stages: [] }) },
        })
        await tick(h, session())
        released(h.files)
    })

    test('a run outside the dev repo ends the run', async () => {
        const h = fakeIo()
        await tick(h, session())
        released(h.files)
    })

    test('unknown projects: no CLI run, the run still ends', async () => {
        const h = fakeIo({ env: { XDG_STATE_HOME: '/x' } })
        await tick(h, session())
        expect(cliRuns(h.calls).length).toBe(0)
        released(new Map([[STATE, h.files.get('/x/claude-guardrails/learned/state.json') ?? '']]))
    })

    test("another session's lock taken meanwhile stays, lastRunMs is still recorded", async () => {
        const h = fakeIo()
        h.py.evaluate = () => {
            h.files.set(STATE, stateText({ lock: { session: 'session-other', untilMs: T + LOCK_MS } }))

            return fail()
        }
        await tick(h, session())
        const st = readJson(h.files, STATE)
        expect(st.lastRunMs).toBe(T)
        expect(st.lock).toEqual({ session: 'session-other', untilMs: T + LOCK_MS })
    })
})

describe('evaluate', () => {
    test('only managed rules get ev.stages', async () => {
        const h = fakeIo({
            py: {
                evaluate: () => ok({
                    rollback: [],
                    stages: [
                        { rule: 'rule-a', stage: 'blocking', reason: 'r' },
                        { rule: 'rule-m', stage: 'blocking', reason: 'r' },
                    ],
                    promotable: [],
                    promotable_stages: [],
                }),
            },
        })
        await tick(h, session())
        expect(readJson(h.files, LAYER).stages).toEqual({ 'rule-m': 'blocking' })
    })

    test('shipped stages are seeded before evaluate for managed rules without a local key', async () => {
        const stages = PROMOTED.stages as Record<string, Stage>
        stages['rule-m'] = 'blocking'
        stages['rule-a'] = 'blocking'
        try {
            let seen: unknown
            const h = fakeIo({
                py: {
                    evaluate: () => {
                        seen = readJson(h.files, LAYER).stages

                        return ok({ rollback: [], stages: [], promotable: [], promotable_stages: [] })
                    },
                },
            })
            await tick(h, session())
            expect(seen).toEqual({ 'rule-m': 'blocking' })
            expect(history(h.files).filter(e => e.event === 'stage')).toEqual([
                { ts: new Date(T).toISOString(), event: 'stage', rule: 'rule-m', stage: 'blocking', reason: 'shipped' },
            ])

            const h2 = fakeIo({ files: { [LAYER]: layerText([], { 'rule-m': 'candidate' }) } })
            await tick(h2, session())
            expect(readJson(h2.files, LAYER).stages).toEqual({ 'rule-m': 'candidate' })
        } finally {
            delete stages['rule-m']
            delete stages['rule-a']
        }
    })

    test('a rollback removes and blocks the entry; a shipped id drops the local copy', async () => {
        const entries = PROMOTED.entries as LearnedEntry[]
        const shipped = localEntry('L0000000002', 'example text two')
        entries.push({ ...shipped, appliedMs: 0 })
        try {
            const rolled = localEntry('L0000000001', 'example text one')
            const h = fakeIo({
                files: { [LAYER]: layerText([rolled, shipped]) },
                py: { evaluate: () => ok({ rollback: [{ id: 'L0000000001', reason: 'too many escapes' }], stages: [], promotable: [], promotable_stages: [] }) },
            })
            await tick(h, session())
            expect(readJson(h.files, LAYER).entries).toEqual([])
            const ev = history(h.files)
            expect(ev.filter(e => e.event === 'rollback').map(e => [e.id, e.reason])).toEqual([['L0000000001', 'too many escapes']])
            expect(ev.filter(e => e.event === 'drop').map(e => [e.id, e.reason])).toEqual([['L0000000002', 'shipped']])
            expect(readJson(h.files, STATE).blocked).toEqual([keyOf(rolled)])
        } finally {
            entries.length = 0
        }
    })

    test('a failed evaluate rolls nothing back and skips promotion', async () => {
        const e = localEntry('L0000000001', 'example text one')
        const h = fakeIo({
            files: { ...DEV_REPO, [LAYER]: layerText([e]) },
            py: { evaluate: () => ({ exitCode: 1, stdout: JSON.stringify({ rollback: [{ id: 'L0000000001', reason: 'r' }], promotable: ['L0000000001'] }), stderr: '' }) },
        })
        await tick(h, session())
        expect(readJson(h.files, LAYER).entries.length).toBe(1)
        expect(cliRuns(h.calls, 'promote').length).toBe(0)
    })
})

describe('batch', () => {
    const run = async (signals: unknown[], state: Record<string, unknown> = {}) => {
        const h = fakeIo({ files: { [STATE]: stateText(state) }, py: { signals: () => ok({ signals }) } })
        await tick(h, session())

        return h
    }
    const sentIds = (h: ReturnType<typeof fakeIo>): string[] =>
        [...(h.calls.complete[0]?.prompt ?? '').matchAll(/a0000000000[0-9]|a00000000[0-9]{3}/g)].map(m => m[0])

    test('learn weights 2 + 1 are sent, 1 + 1 are not', async () => {
        const h = await run(LEARN_PAIR)
        expect(h.calls.complete.length).toBe(1)
        expect(readJson(h.files, STATE).processed).toEqual(['a00000000001', 'a00000000002'])

        const h2 = await run([sig('a00000000001', 'escape', 1, ts(1)), sig('a00000000002', 'escape', 1, ts(2))])
        expect(h2.calls.complete.length).toBe(0)
    })

    test('eight escapes send the six oldest', async () => {
        const signals = [8, 7, 6, 5, 4, 3, 2, 1].map(n => sig(`a0000000000${n}`, 'escape', 1, ts(n)))
        const h = await run(signals)
        expect(h.calls.complete.length).toBe(1)
        expect(readJson(h.files, STATE).processed).toEqual(['a00000000001', 'a00000000002', 'a00000000003', 'a00000000004', 'a00000000005', 'a00000000006'])
        expect(new Set(sentIds(h))).toEqual(new Set(['a00000000001', 'a00000000002', 'a00000000003', 'a00000000004', 'a00000000005', 'a00000000006']))
    })

    test('three recorded signals a day after the last labels make a labels-only call', async () => {
        const recorded = [3, 2, 1].map(n => sig(`a0000000000${n}`, 'recorded', 0, ts(n)))
        const h = await run(recorded, { lastLabelMs: T - LABEL_GAP_MS })
        expect(h.calls.complete.length).toBe(1)
        const st = readJson(h.files, STATE)
        expect(st.lastLabelMs).toBe(T)
        expect(st.processed).toEqual(['a00000000001', 'a00000000002', 'a00000000003'])

        const h2 = await run(recorded, { lastLabelMs: T - LABEL_GAP_MS + 1 })
        expect(h2.calls.complete.length).toBe(0)
        const h3 = await run(recorded.slice(0, 2), { lastLabelMs: T - LABEL_GAP_MS })
        expect(h3.calls.complete.length).toBe(0)
    })

    test('a learn call leaves lastLabelMs alone when no recorded signal went with it', async () => {
        const h = await run(LEARN_PAIR, { lastLabelMs: 7 })
        expect(readJson(h.files, STATE).lastLabelMs).toBe(7)
    })

    test('bad signals output makes no model call', async () => {
        for (const stdout of ['not json', '[]']) {
            const h = fakeIo({ py: { signals: () => ({ exitCode: 0, stdout, stderr: '' }) } })
            await tick(h, session())
            expect(h.calls.complete.length).toBe(0)
        }
    })
})

describe('learning step', () => {
    test('a rejected or unanswered model call writes nothing, and promotion still runs', async () => {
        const answers: ((req: CompleteRequest) => Promise<Answer>)[] = [
            async () => {
                throw new Error('no model')
            },
            async () => ({ isAnswered: false }),
        ]
        for (const complete of answers) {
            const h = fakeIo({
                files: { ...DEV_REPO, [LAYER]: layerText([localEntry('L0000000001', 'example text one')]) },
                complete,
                py: {
                    signals: () => ok({ signals: LEARN_PAIR }),
                    evaluate: () => ok({ rollback: [], stages: [], promotable: ['L0000000001'], promotable_stages: [] }),
                },
            })
            await tick(h, session())
            expect(readJson(h.files, LAYER).entries.map((e: LearnedEntry) => e.id)).toEqual(['L0000000001'])
            expect(history(h.files).filter(e => e.event !== 'promote')).toEqual([])
            expect(readJson(h.files, STATE).processed).toEqual([])
            expect(cliRuns(h.calls, 'promote').length).toBe(1)
        }
    })

    test('a valid change is applied with a fresh id, and labels are logged', async () => {
        const h = fakeIo({
            complete: async () => reply(fp('a00000000001', 'example text one'), { signal: 'a00000000002', verdict: 'correct' }),
            py: { signals: () => ok({ signals: LEARN_PAIR }) },
        })
        await tick(h, session())
        const entries = readJson(h.files, LAYER).entries as LearnedEntry[]
        expect(entries.length).toBe(1)
        expect(entries[0]!.id).toMatch(/^L[0-9a-z]{10}$/)
        expect(entries[0]!.signals).toEqual(['a00000000001'])
        const scan = cliRuns(h.calls, 'scan')
        expect(scan.length).toBe(1)
        expect((scan[0] as { stdin?: string }).stdin).toBe('{"texts":["example text one","generic reason"]}')
        expect(history(h.files).filter(e => e.event === 'label' || e.event === 'reject')).toEqual([
            { ts: new Date(T).toISOString(), event: 'label', rule: 'rule-a', signal: 'a00000000001', verdict: 'fp' },
            { ts: new Date(T).toISOString(), event: 'label', rule: 'rule-a', signal: 'a00000000002', verdict: 'tp' },
        ])
        // stdin goes only to scan.
        expect(h.calls.runs.filter(r => r.stdin !== undefined).map(r => r.argv[2])).toEqual(['scan'])
        expect(cliRuns(h.calls).every(r => {
            const t = (r as { timeoutMs: number }).timeoutMs

            return t === PY_TIMEOUT_MS && t <= 600_000
        })).toBe(true)
    })

    test('scan hits reject the entry with its sorted, unique kinds', async () => {
        const h = fakeIo({
            complete: async () => reply(fp('a00000000001', 'example text one')),
            py: {
                signals: () => ok({ signals: LEARN_PAIR }),
                scan: () => ok({ hits: [{ index: 1, kind: 'email' }, { index: 1, kind: 'company' }, { index: 0, kind: 'email' }] }),
            },
        })
        await tick(h, session())
        expect(readJson(h.files, LAYER).entries ?? []).toEqual([])
        expect(history(h.files).filter(e => e.event === 'reject').map(e => [e.signal, e.reason])).toEqual([['a00000000001', 'identifier:company,email']])
    })

    test('a failed scan rejects every entry and still marks the batch processed', async () => {
        const outcomes: Handler[] = [
            () => fail(),
            () => ({ exitCode: 0, stdout: 'oops', stderr: '' }),
            () => {
                throw new Error('run')
            },
            () => ok({ hits: [{ index: 9, kind: 'email' }] }),
            () => ok({ hits: 'none' }),
        ]
        for (const scan of outcomes) {
            const h = fakeIo({
                complete: async () => reply(fp('a00000000001', 'example text one'), fp('a00000000002', 'example text two')),
                py: { signals: () => ok({ signals: LEARN_PAIR }), scan },
            })
            await tick(h, session())
            expect(readJson(h.files, LAYER).entries ?? []).toEqual([])
            expect(history(h.files).filter(e => e.event === 'reject').map(e => [e.signal, e.reason])).toEqual([
                ['a00000000001', 'identifier:scan-failed'],
                ['a00000000002', 'identifier:scan-failed'],
            ])
            expect(readJson(h.files, STATE).processed).toEqual(['a00000000001', 'a00000000002'])
        }
    })

    test("a hit on the second entry's first text rejects only the second", async () => {
        const h = fakeIo({
            complete: async () => reply(fp('a00000000001', 'example text one'), fp('a00000000002', 'example text two')),
            py: { signals: () => ok({ signals: LEARN_PAIR }), scan: () => ok({ hits: [{ index: 2, kind: 'host' }] }) },
        })
        await tick(h, session())
        const entries = readJson(h.files, LAYER).entries as LearnedEntry[]
        expect(entries.map(e => e.example?.text)).toEqual(['example text one'])
        expect(history(h.files).filter(e => e.event === 'reject').map(e => [e.signal, e.reason])).toEqual([['a00000000002', 'identifier:host']])
    })

    test('an entry rolled back before is rejected and never scanned', async () => {
        const blockedKey = keyOf(localEntry('x', 'example text one'))
        const h = fakeIo({
            files: { [STATE]: stateText({ blocked: [blockedKey] }) },
            complete: async () => reply(fp('a00000000001', 'example text one'), fp('a00000000002', 'example text two')),
            py: { signals: () => ok({ signals: LEARN_PAIR }) },
        })
        await tick(h, session())
        const scan = cliRuns(h.calls, 'scan')
        expect((scan[0] as { stdin?: string }).stdin).toBe('{"texts":["example text two","generic reason"]}')
        expect(history(h.files).filter(e => e.event === 'reject').map(e => [e.signal, e.reason])).toEqual([['a00000000001', 'rolled back before']])
        expect((readJson(h.files, LAYER).entries as LearnedEntry[]).map(e => e.example?.text)).toEqual(['example text two'])
    })

    test('processed gains only the batch ids not already in it', async () => {
        const h = fakeIo({
            files: { [STATE]: stateText({ processed: ['b00000000001', 'a00000000002'] }) },
            py: { signals: () => ok({ signals: LEARN_PAIR }) },
        })
        await tick(h, session())
        expect(readJson(h.files, STATE).processed).toEqual(['b00000000001', 'a00000000002', 'a00000000001'])
    })
})

describe('lock re-check', () => {
    const otherLock = { session: 'session-other', untilMs: T + LOCK_MS }

    test("a lock taken by another session during the model call stops every write and promotion", async () => {
        const e = localEntry('L0000000001', 'example text three')
        const h = fakeIo({
            files: { ...DEV_REPO, [LAYER]: layerText([e]) },
            py: {
                signals: () => ok({ signals: LEARN_PAIR }),
                evaluate: () => ok({ rollback: [], stages: [], promotable: ['L0000000001'], promotable_stages: [] }),
            },
        })
        h.io.complete = async () => {
            h.files.set(STATE, stateText({ ...readJson(h.files, STATE), lock: otherLock }))

            return reply(fp('a00000000001', 'example text one'), { signal: 'a00000000002', verdict: 'correct' })
        }
        await tick(h, session())
        expect((readJson(h.files, LAYER).entries as LearnedEntry[]).map(x => x.id)).toEqual(['L0000000001'])
        expect(history(h.files).filter(x => x.event !== 'stage')).toEqual([])
        const st = readJson(h.files, STATE)
        expect(st.processed).toEqual([])
        expect(st.lock).toEqual(otherLock)
        expect(cliRuns(h.calls, 'promote').length).toBe(0)
    })

    test('the clock reaching the lock expiry during the model call stops the writes; one ms earlier it does not', async () => {
        for (const [at, writes] of [[T + LOCK_MS, false], [T + LOCK_MS - 1, true]] as const) {
            const h = fakeIo({ py: { signals: () => ok({ signals: LEARN_PAIR }) } })
            h.io.complete = async () => {
                h.clock.now = at

                return reply(fp('a00000000001', 'example text one'))
            }
            await tick(h, session())
            expect((readJson(h.files, LAYER).entries ?? []).length).toBe(writes ? 1 : 0)
            expect(readJson(h.files, STATE).processed.length).toBe(writes ? 2 : 0)
        }
    })

    test('a lock lost before promotion (empty batch) stops the promote run', async () => {
        const h = fakeIo({
            files: { ...DEV_REPO, [LAYER]: layerText([localEntry('L0000000001', 'example text one')]) },
            py: { evaluate: () => ok({ rollback: [], stages: [], promotable: ['L0000000001'], promotable_stages: [] }) },
        })
        h.py.signals = () => {
            h.files.set(STATE, stateText({ ...readJson(h.files, STATE), lock: otherLock }))

            return ok({ signals: [] })
        }
        await tick(h, session())
        expect(cliRuns(h.calls, 'promote').length).toBe(0)
    })
})

describe('promotion', () => {
    const promotable = (ids: unknown[], stages: unknown[] = []): Handler =>
        () => ok({ rollback: [], stages: [], promotable: ids, promotable_stages: stages })

    test('a valid local entry reaches --ids; a committed result logs and stamps lastPromoteMs', async () => {
        const h = fakeIo({
            files: { ...DEV_REPO, [LAYER]: layerText([localEntry('L0000000001', 'example text one')]) },
            py: {
                evaluate: promotable(['L0000000001']),
                promote: () => ok({ status: 'committed', branch: 'feature/guardrails-promote-20270115', version: '0.2.1', ids: ['L0000000001'] }),
            },
        })
        await tick(h, session())
        const runs = cliRuns(h.calls, 'promote')
        expect(runs.length).toBe(1)
        expect(runs[0]!.argv.slice(2)).toEqual([
            'promote', '--json', '--state', '/h/.local/state/claude-guardrails', '--projects', '/h/.claude/projects',
            '--repo', '/w/repo', '--ids', 'L0000000001', '--stages', '',
        ])
        expect(history(h.files).filter(e => e.event === 'promote')).toEqual([
            { ts: new Date(T).toISOString(), event: 'promote', branch: 'feature/guardrails-promote-20270115', version: '0.2.1', ids: ['L0000000001'] },
        ])
        expect(readJson(h.files, STATE).lastPromoteMs).toBe(T)
    })

    test('a refused result stamps lastPromoteMs without an event; a failed or null result does neither', async () => {
        const cases: [Handler, boolean][] = [
            [() => ok({ status: 'refused', detail: 'email' }), true],
            [() => fail(), false],
            [() => ({ exitCode: 0, stdout: 'null', stderr: '' }), false],
        ]
        for (const [promote, stamped] of cases) {
            const h = fakeIo({
                files: { ...DEV_REPO, [LAYER]: layerText([localEntry('L0000000001', 'example text one')]) },
                py: { evaluate: promotable(['L0000000001']), promote },
            })
            await tick(h, session())
            expect(cliRuns(h.calls, 'promote').length).toBe(1)
            expect(history(h.files).filter(e => e.event === 'promote')).toEqual([])
            expect(readJson(h.files, STATE).lastPromoteMs).toBe(stamped ? T : 0)
        }
    })

    test('no promote run outside the dev repo, within a day, or without evaluate', async () => {
        const layer = { [LAYER]: layerText([localEntry('L0000000001', 'example text one')]) }
        const cases: Opts[] = [
            { files: { ...layer, [PLUGIN_JSON]: DEV_REPO[PLUGIN_JSON]! } },
            { files: { ...layer, ...DEV_REPO, [PLUGIN_JSON]: '{"name":"other"}' } },
            { files: { ...layer, ...DEV_REPO, [STATE]: stateText({ lastPromoteMs: T - PROMOTE_GAP_MS + 1 }) } },
            { files: { ...layer, ...DEV_REPO }, py: { evaluate: () => ({ exitCode: 2, stdout: '', stderr: '' }) } },
        ]
        for (const opts of cases) {
            const h = fakeIo({ ...opts, py: { evaluate: promotable(['L0000000001']), ...opts.py } })
            await tick(h, session())
            expect(cliRuns(h.calls, 'promote').length).toBe(0)
        }
    })

    test('ids are checked against the shipped layer; missing, unknown-rule and invalid entries stay out', async () => {
        const entries = [
            localEntry('L0000000001', 'example text one'),
            localEntry('L0000000003', 'example text three', 'rule-x'),
            { ...localEntry('L0000000004', 'example text four'), kind: 'exception', pattern: 'generic' } as LearnedEntry,
        ]
        const h = fakeIo({
            files: { ...DEV_REPO, [LAYER]: layerText(entries) },
            py: { evaluate: promotable(['L0000000001', 'L0000000002', 'L0000000003', 'L0000000004', 7]) },
        })
        await tick(h, session())
        const argv = cliRuns(h.calls, 'promote')[0]!.argv
        expect(argv[argv.indexOf('--ids') + 1]).toBe('L0000000001')
    })

    test('--stages keeps managed rules PROMOTED does not already hold as blocking', async () => {
        const stages = PROMOTED.stages as Record<string, Stage>
        const h = fakeIo({ files: DEV_REPO, py: { evaluate: promotable([], ['rule-m', 'rule-a', 'rule-z']) } })
        await tick(h, session())
        const argv = cliRuns(h.calls, 'promote')[0]!.argv
        expect(argv[argv.indexOf('--stages') + 1]).toBe('rule-m')

        stages['rule-m'] = 'blocking'
        try {
            const h2 = fakeIo({ files: DEV_REPO, py: { evaluate: promotable([], ['rule-m', 'rule-a']) } })
            await tick(h2, session())
            expect(cliRuns(h2.calls, 'promote').length).toBe(0)
        } finally {
            delete stages['rule-m']
        }
    })
})
