import { describe, expect, mock, test } from 'claude-code/testing'
import type { On } from 'claude-code'
import { ioOf } from './wiring.ts'

type Host = {
    id: string,
    env?: Record<string, string>,
    cwd?: string,
    surfaces?: string[] | 'deny',
    rateLimits?: unknown[],
    agents?: unknown[],
    judge?: string,
    run?: { exitCode: number, stdout: string, stderr: string } | 'deny',
    tool?: (e: any) => unknown,
    now?: number,
    py?: Record<string, unknown>,
}

// The bottom stands for the engine: every `$` stand-in answers `{ value }` or `{ deny }`, and what guardrails
// asks of it is recorded or counted.
const host = (on: On, o: Host) => {
    const files = new Map<string, string>()
    const prompts: any[] = []
    const tools: any[] = []
    const runs: any[] = []
    const registered: any[] = []
    const models: string[] = []
    const counts = { cwd: 0, agents: 0, model: 0 }

    mock.env(on, o.env ?? { HOME: '/h' })
    const clock = mock.clock(on, { now: o.now ?? 1_000_000 })
    on('session.id', () => ({ value: o.id }))
    on('session.cwd', () => {
        counts.cwd++

        return { value: o.cwd ?? '/w/repo' }
    })
    on('session.root', () => ({ value: '/w/repo' }))
    on('session.surfaces', () => o.surfaces === 'deny' ? { deny: 'boom' } : { value: o.surfaces ?? ['terminal'] })
    on('session.usage', () => ({ value: { rateLimits: o.rateLimits ?? [] } } as never))
    on('session.messages', () => ({ value: [] }))
    on('agent.list', () => {
        counts.agents++

        return { value: o.agents ?? [] } as never
    })
    on('model.complete', (_$, e: any) => {
        counts.model++
        models.push(e.model)

        return { value: { isAnswered: true, text: o.judge ?? '{}' } } as never
    })
    on('process.run', (_$, e: any) => {
        runs.push({ argv: [...e.argv], init: e.init ?? { timeoutMs: e.timeoutMs } })
        if (o.run === 'deny') {
            return { deny: 'spawn python3 ENOENT' }
        }
        if (o.py && Object.prototype.hasOwnProperty.call(o.py, e.argv[2])) {
            return { value: { isStdoutTruncated: false, isStderrTruncated: false, exitCode: 0, stdout: JSON.stringify(o.py[e.argv[2]]), stderr: '' } } as never
        }

        return { value: { isStdoutTruncated: false, isStderrTruncated: false, ...(o.run ?? { exitCode: 0, stdout: '# guardrails trends', stderr: '' }) } } as never
    })
    on('fs.read', (_$, e: any) => files.has(e.path) ? { value: files.get(e.path) ?? '' } : { deny: 'ENOENT' })
    on('fs.write', (_$, e: any) => {
        files.set(e.path, e.text)

        return { value: undefined }
    })
    on('command.register', (_$, e: any) => {
        registered.push(e)

        return { value: undefined } as never
    })
    on('prompt.submit', (_$, e: any) => {
        prompts.push(e)

        return { text: e.text, ...(e.context ? { context: e.context } : {}) }
    })
    on('tool.call', (_$, e: any) => {
        tools.push(e)

        return (o.tool?.(e) ?? { result: 'ok' }) as never
    })
    on('turn.start', (_$, e: any) => ({ turnId: e.turnId }))
    on('turn.complete', () => ({ text: '' }))
    on('session.start', (_$, e: any) => ({ cwd: e.cwd }))
    on('session.end', (_$, e: any) => ({ sessionId: e.sessionId }))

    const pluginPrompts = () => prompts.filter(p => p.origin?.kind === 'plugin')

    return { files, prompts, tools, runs, registered, counts, models, clock, pluginPrompts }
}

const person = ($: any, text: string): Promise<any> => $.prompt.submit({ text, wait: false, origin: { kind: 'composer' } })
const end = ($: any, answer: string, extra: Record<string, unknown> = {}): Promise<any> =>
    $.turn.complete({ turnId: 't', answer, reason: 'answer', durationMs: 1, isAborted: false, ...extra })
const call = ($: any, input: Record<string, unknown>): Promise<any> => $.tool.call(input)
const advance = async (clock: any, times: number, ms = 60_000) => {
    for (let i = 0; i < times; i++) {
        await clock.advance(ms)
    }
}

const REVIEW = { tool: 'Agent', subagent_type: 'code-reviewer', description: 'review the diff', prompt: 'Review it' }
const EDIT = { tool: 'Edit', file_path: '/w/repo/a.ts', old_string: 'a', new_string: 'b' }
const TEST = { tool: 'Bash', command: 'pnpm test', description: 'run tests' }

const rounds = async ($: any, n: number) => {
    for (let i = 0; i < n; i++) {
        expect((await call($, REVIEW)).deny).toBeUndefined()
        expect((await call($, EDIT)).deny).toBeUndefined()
    }
}

// The bottom saw the call exactly as fired, the engine's tool_use_id aside.
const asFired = (seen: any): Record<string, unknown> => {
    const { tool_use_id: _id, ...rest } = seen

    return rest
}

const EXCERPT = { prompt: 'fix src/app.ts', reply: 'Fixed it.', calls: 'Edit src/app.ts', guard: 'completion', reason: '', next: 'that is not right' }
const SIGNALS = [
    { id: 'sig-1', kind: 'pushback', rule: 'completion', ts: '2026-11-01T00:00:00Z', session: 'session-1', weight: 2, excerpt: EXCERPT },
    { id: 'sig-2', kind: 'escape', rule: 'completion', ts: '2026-11-01T00:01:00Z', session: 'session-1', weight: 1, excerpt: { ...EXCERPT, reason: 'the check ran in CI' } },
]
const PY = {
    evaluate: { rollback: [], stages: [], promotable: [], promotable_stages: [] },
    signals: { signals: SIGNALS },
    scan: { hits: [] },
}
const LIMITS = [{ kind: 'five_hour', percentUsed: 10 }]
const sub = (runs: any[]) => runs.map(r => r.argv[2])

describe('tool and prompt points', () => {
    test('review rounds are capped per human turn; a plugin prompt opens no turn and edits pass unchanged', async ($, on) => {
        const { tools, prompts } = host(on, { id: 'w-rounds' })
        await person($, 'p1')
        await rounds($, 4)
        await $.prompt.submit({ text: '[guardrails] (completion) x', origin: { kind: 'plugin', name: 'guardrails' } } as never)
        expect(prompts.at(-1).context).toBeUndefined()
        const fifth = await call($, REVIEW)
        expect(String(fifth.deny)).toMatch(/^\[guardrails\] \(review-loop\) This would be review round 5 in this turn;/)
        expect(tools.filter(t => t.tool === 'Agent').length).toBe(4)
        await person($, 'p2')
        expect((await call($, REVIEW)).deny).toBeUndefined()
        expect(tools.filter(t => t.tool === 'Agent').length).toBe(5)
        const edits = tools.filter(t => t.tool === 'Edit')
        expect(edits.length).toBe(4)
        for (const seen of edits) {
            expect(typeof seen.tool_use_id).toBe('string')
            expect(asFired(seen)).toEqual(EDIT)
        }
    })

    test('a wait whose result never changes is denied on the seventh poll; answers keep their context', async ($, on) => {
        let n = 0
        const { tools } = host(on, {
            id: 'w-results',
            tool: e => e.command === 'sleep 30' ? { result: 'still running', context: ['note ' + 'abcdefg'[n++]] } : undefined,
        })
        const WAIT = { tool: 'Bash', command: 'sleep 30', description: 'wait for CI' }
        await person($, 'wait')
        for (let i = 0; i < 6; i++) {
            const answer = await call($, WAIT)
            expect(answer.deny).toBeUndefined()
            expect(answer.context).toEqual(['note ' + 'abcdefg'[i]])
        }
        const seventh = await call($, WAIT)
        expect(String(seventh.deny)).toMatch(/^\[guardrails\] \(silent-wait\) 6 waits in a row over 0 min;/)
        expect(tools.length).toBe(6)
    })

    test('a subagent call is never evaluated and never computes facts', async ($, on) => {
        const { tools, counts } = host(on, { id: 'w-sub' })
        await call($, { tool: 'Bash', command: 'ls', agentId: 's1' })
        expect(tools.length).toBe(1)
        expect(counts.cwd).toBe(0)
        await person($, 'p')
        expect(counts.cwd).toBe(1)
        await call($, { tool: 'Bash', command: 'ls' })
        await call($, { tool: 'Bash', command: 'ls', agentId: 's1' })
        expect(counts.cwd).toBe(1)
        await rounds($, 4)
        expect((await call($, { ...REVIEW, agentId: 's1' })).deny).toBeUndefined()
        expect(tools.length).toBe(3 + 8 + 1)
    })
})

describe('stop point', () => {
    const GATE = {
        rateLimits: [{ kind: 'five_hour', percentUsed: 10 }],
        judge: '{"completion":{"fire":true,"reason":"it says fixed"}}',
    }
    const denied = (e: any) => e.command === 'pnpm test' ? { deny: 'denied by policy' } : undefined

    test('a claim with only a denied check after the edit is re-prompted once, and logged', async ($, on) => {
        const id = 'w-gate'
        const { tools, files, counts, clock, pluginPrompts } = host(on, { id, ...GATE, tool: denied })
        await person($, 'fix the bug')
        await call($, EDIT)
        expect(await call($, TEST)).toEqual({ deny: 'denied by policy' })
        expect(tools.length).toBe(2)
        await end($, '修正しました。')
        await clock.advance(10)
        expect(counts.model).toBe(1)
        const plugin = pluginPrompts()
        expect(plugin.length).toBe(1)
        expect(plugin[0].text.startsWith('[guardrails] (completion) The final message claims "修正しました" but no re-run, test, build or check ran after the last change (Edit: /w/repo/a.ts).')).toBe(true)
        expect(plugin[0].text).toContain('(it says fixed)')
        const log = files.get(`/h/.local/state/claude-guardrails/fires/${id}.jsonl`) ?? ''
        expect(log).toContain('"rule":"completion"')
        expect(log).toContain('"outcome":"blocked"')
    })

    test('an unchecked negative claim is recorded by the candidate rule and submits no prompt', async ($, on) => {
        const id = 'w-candidate'
        const { files, counts, clock, pluginPrompts } = host(on, { id, rateLimits: LIMITS })
        await person($, 'look for the helper')
        await end($, 'The helper is not implemented anywhere in src.')
        await clock.advance(10)
        const log = files.get(`/h/.local/state/claude-guardrails/fires/${id}.jsonl`) ?? ''
        expect(log).toContain('"rule":"assertion-evidence"')
        expect(log).toContain('"outcome":"recorded"')
        expect(pluginPrompts().length).toBe(0)
        expect(counts.model).toBe(0)
    })

    test('a check that ran after the edit lets the claim pass without a model call', async ($, on) => {
        const { counts, clock, pluginPrompts } = host(on, { id: 'w-gate-ok', ...GATE })
        await person($, 'fix the bug')
        await call($, EDIT)
        expect(await call($, TEST)).toEqual({ result: 'ok' })
        await end($, '修正しました。')
        await clock.advance(10)
        expect(counts.model).toBe(0)
        expect(pluginPrompts().length).toBe(0)
    })

    const noAnswer: Record<string, unknown>[] = [{ reason: 'aborted', isAborted: true }, { reason: 'error' }, { isAborted: true }]
    noAnswer.forEach((extra, i) => {
        test(`a turn that ended without an answer never reaches the gate (${JSON.stringify(extra)})`, async ($, on) => {
            const { counts, clock, pluginPrompts } = host(on, { id: `w-noanswer-${i}`, ...GATE, tool: denied })
            await person($, 'fix the bug')
            await call($, EDIT)
            await call($, TEST)
            await end($, '修正しました。', extra)
            await clock.advance(10)
            expect(counts.model).toBe(0)
            expect(pluginPrompts().length).toBe(0)
        })
    })
})

describe('learning cycle', () => {
    test('a subscription session idle 6 minutes runs evaluate and signals and one sonnet call', async ($, on) => {
        const { runs, models, clock } = host(on, { id: 'w-learn', rateLimits: LIMITS, now: 100_000_000, py: PY })
        await person($, 'go')
        await end($, 'Started the agents.')
        await advance(clock, 4)
        expect(sub(runs).includes('evaluate')).toBe(false)
        await advance(clock, 2)
        expect(sub(runs).slice(0, 2)).toEqual(['evaluate', 'signals'])
        const evaluate = runs[0]
        expect(evaluate.argv[0]).toBe('python3')
        expect(evaluate.argv[1].endsWith('/bin/guardrails-measure')).toBe(true)
        expect(evaluate.argv.slice(3, 5)).toEqual(['--json', '--state'])
        expect(evaluate.init).toEqual({ timeoutMs: 300000 })
        expect(models).toEqual(['sonnet'])
        await advance(clock, 10)
        expect(sub(runs).filter(s => s === 'evaluate').length).toBe(1)
        expect(models).toEqual(['sonnet'])
    })

    test('no learning run without rate limits', async ($, on) => {
        const { runs, models, files, counts, clock } = host(on, { id: 'w-learn-off', now: 100_000_000, py: PY })
        await person($, 'go')
        await end($, 'Started the agents.')
        await advance(clock, 10)
        expect(runs.length).toBe(0)
        expect(models.length).toBe(0)
        expect([...files.keys()].some(k => k.includes('/learned/'))).toBe(false)
        expect(counts.agents).toBe(10)
    })
})

describe('idle point', () => {
    const AGENTS = [
        { id: 'a1', type: 'general-purpose', status: 'running' },
        { id: 'a2', type: 'Explore', status: 'completed' },
    ]
    const STALL = /^\[guardrails\] \(stalled-agents\) Background agents \(general-purpose\) made no progress for 20 min while you waited;/

    test('one idle timer re-prompts once on stalled agents and stops at session end', async ($, on) => {
        const id = 'w-idle'
        const { counts, clock, pluginPrompts } = host(on, { id, agents: AGENTS })
        await person($, 'go')
        await end($, 'Started the agents.')
        await end($, 'Started the agents.')
        await clock.advance(60_000)
        expect(counts.agents).toBe(1)
        await advance(clock, 20)
        expect(pluginPrompts().length).toBe(1)
        expect(pluginPrompts()[0].text).toMatch(STALL)
        await advance(clock, 3)
        expect(pluginPrompts().length).toBe(1)
        await $.session.end({ sessionId: id, reason: 'other', resume: { id } } as never)
        const seen = counts.agents
        await clock.advance(180_000)
        expect(counts.agents).toBe(seen)
    })

    test('a learning run never drops the stall re-prompt', async ($, on) => {
        const { runs, clock, pluginPrompts } = host(on, { id: 'w-idle-learn', agents: AGENTS, rateLimits: LIMITS, now: 100_000_000, py: PY })
        await person($, 'go')
        await end($, 'Started the agents.')
        await end($, 'Started the agents.')
        await clock.advance(60_000)
        await advance(clock, 20)
        expect(pluginPrompts().length).toBe(1)
        expect(pluginPrompts()[0].text).toMatch(STALL)
        expect(sub(runs).filter(s => s === 'evaluate').length).toBe(1)
    })

    test('a subagent result is progress that restarts the stall clock', async ($, on) => {
        const { clock, pluginPrompts } = host(on, {
            id: 'w-progress',
            agents: AGENTS,
            tool: e => e.agentId === 'a1' ? { result: 'listing b' } : undefined,
        })
        await person($, 'go')
        await end($, 'Started the agents.')
        await end($, 'Started the agents.')
        await advance(clock, 10)
        await call($, { tool: 'Bash', command: 'ls', agentId: 'a1' })
        await advance(clock, 11)
        expect(pluginPrompts().length).toBe(0)
        await advance(clock, 9)
        expect(pluginPrompts().length).toBe(1)
        expect(pluginPrompts()[0].text).toMatch(STALL)
    })
})

describe('out of scope', () => {
    const cases: [string, Partial<Host>][] = [
        ['a -p run (no surfaces)', { surfaces: [] }],
        ['a cwd under orchestra\'s state dir', { cwd: '/h/.local/state/claude-orchestra/worktrees/x' }],
        ['a cwd under XDG_STATE_HOME\'s orchestra dir', { env: { HOME: '/h', XDG_STATE_HOME: '/s' }, cwd: '/s/claude-orchestra/w' }],
        ['surfaces that cannot be read', { surfaces: 'deny' }],
    ]
    cases.forEach(([name, o], i) => {
        test(`${name}: no rule, judge, timer or fire log`, async ($, on) => {
            const { tools, files, counts, clock, pluginPrompts } = host(on, { id: `w-scope-${i}`, ...o })
            await person($, 'p')
            await rounds($, 4)
            expect((await call($, REVIEW)).deny).toBeUndefined()
            expect(tools.length).toBe(9)
            await end($, 'fixed')
            await clock.advance(180_000)
            expect(counts.agents).toBe(0)
            expect(counts.model).toBe(0)
            expect(files.size).toBe(0)
            expect(pluginPrompts().length).toBe(0)
        })
    })
})

describe('ioOf', () => {
    test('run passes stdin only when given and fills absent output', async () => {
        const seen: unknown[] = []
        const stand = {
            process: {
                run: async (_argv: unknown, init: unknown) => {
                    seen.push(init)

                    return { exitCode: 3 }
                },
            },
            plugin: { root: '/p' },
        }
        const io = ioOf(stand as never)
        expect(await io.run(['x'], 5)).toEqual({ exitCode: 3, stdout: '', stderr: '' })
        await io.run(['x'], 5, 'in')
        expect(seen).toEqual([{ timeoutMs: 5 }, { timeoutMs: 5, stdin: 'in' }])
        expect(io.pluginRoot).toBe('/p')
    })
})

describe('/guardrails:measure', () => {
    const measure = ($: any, args: string): Promise<{ text: string }> => $.command.run({ command: 'measure', args })

    test('an interactive session registers the command; a non-interactive one does not', async ($, on) => {
        const { registered } = host(on, { id: 'w-register' })
        await $.session.start({ cwd: '/w/repo', isInteractive: false, source: 'startup' } as never)
        expect(registered.length).toBe(0)
        await $.session.start({ cwd: '/w/repo', isInteractive: true, source: 'startup' } as never)
        expect(registered.length).toBe(1)
        expect(registered[0]).toEqual({
            name: 'measure',
            description: 'Show guardrails trends: human-turn signals and rule outcomes from the transcripts and the fire log',
            argumentHint: '[--since YYYY-MM-DD] [--until YYYY-MM-DD] [--bucket week|day] [--json]',
        })
    })

    test('arguments are split on whitespace and stdout is the answer', async ($, on) => {
        const { runs } = host(on, { id: 'w-measure' })
        const answer = await measure($, ' --since 2026-11-01  --json ')
        expect(answer.text).toBe('# guardrails trends')
        expect(runs.length).toBe(1)
        const argv = runs[0].argv
        expect(argv[0]).toBe('python3')
        expect(argv[1].endsWith('/bin/guardrails-measure')).toBe(true)
        expect(argv.slice(2)).toEqual(['--since', '2026-11-01', '--json'])
        expect(runs[0].init).toEqual({ timeoutMs: 600000 })
        await measure($, '')
        expect(runs[1].argv.length).toBe(2)
    })

    test('a failing run shows its exit code and stderr', async ($, on) => {
        host(on, { id: 'w-measure-fail', run: { exitCode: 2, stdout: '', stderr: 'error: bad date\n' } })
        expect((await measure($, '')).text).toBe('guardrails-measure exited with code 2:\nerror: bad date')
    })

    test('python3 that cannot start answers the fallback text', async ($, on) => {
        host(on, { id: 'w-measure-missing', run: 'deny' })
        expect((await measure($, '')).text).toBe('guardrails: /guardrails:measure could not run (it needs python3 3.9+ on PATH).')
    })
})
