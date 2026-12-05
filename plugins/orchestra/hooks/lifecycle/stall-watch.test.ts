import { expect, test } from 'claude-code/testing'
import type { ProcessRunResult } from 'claude-code'
import type { Io } from '../lib/io.ts'
import { ensureStallTimer, recordSpawn, registerSpawn, resetStallState, sessionWatched, spawnRecorded, type SpawnSeen, type StallActs, stallTick } from './stall-watch.ts'

// A hand-built Io: `run` records every agent-exec argv and answers with
// `answer(args)`; env answers from `env`.
const fakeIo = (answer: (args: readonly string[]) => string, env: Record<string, string> = {}) => {
    const runs: (readonly string[])[] = []
    const logs: string[] = []
    const io = {
        run: async (argv: readonly string[]): Promise<ProcessRunResult> => {
            const args = argv.slice(4)
            runs.push(args)
            const stdout = answer(args)

            return { exitCode: stdout === 'FAIL' ? 1 : 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false }
        },
        env: async (name: string) => env[name],
        sessionId: async () => 's1',
        agents: async () => [{ id: 'a1', type: 'general-purpose', status: 'waiting' }, { id: 'c1', type: 'x', status: 'running', parentId: 'a1' }],
        pluginRoot: () => '/p',
        log: (text: string) => {
            logs.push(text)
        },
    } as unknown as Io

    return { io, runs, logs }
}

const fakeActs = (failSubmit = false, watched = true, records = true) => {
    const said: { submit: string[], notify: string[], toast: string[] } = { submit: [], notify: [], toast: [] }
    const acts: StallActs = {
        submit: async text => {
            if (failSubmit) {
                throw new Error('refused')
            }
            said.submit.push(text)
        },
        notify: async text => {
            said.notify.push(text)

            return true
        },
        toast: text => {
            said.toast.push(text)
        },
        watched: async () => watched,
        records: async () => records,
    }

    return { acts, said }
}

// Lets the acts the tick fired without awaiting run.
const settle = async () => {
    for (let i = 0; i < 10; i++) {
        await Promise.resolve()
    }
}

const spawn = (over: Partial<SpawnSeen> = {}): SpawnSeen => ({
    subagentType: 'general-purpose',
    description: 'stack',
    prompt: 'do it',
    background: true,
    ...over,
})

test('registerSpawn records a main-loop spawn with its type, description, prompt and background', async () => {
    resetStallState()
    const { io, runs } = fakeIo(() => '{}')
    await registerSpawn(io, spawn(), 'a1')
    expect(runs).toEqual([['hook', 'stall-register', '--session', 's1', '--agent', 'a1', '--type=general-purpose', '--description=stack', '--prompt=do it', '--background']])
})

test('registerSpawn skips subagent spawns, teammates, workflow agents, a failed spawn and the off switch', async () => {
    resetStallState()
    for (const [s, id, env] of [
        [spawn({ parentAgentId: 'p' }), 'a1', {}],
        [spawn({ isTeammate: true }), 'a1', {}],
        [spawn({ workflow: { runId: 'wf_1' } }), 'a1', {}],
        [spawn(), undefined, {}],
        [spawn(), 'a1', { ORCHESTRA_STALL_GUARD: 'off' }],
        [spawn(), 'a1', { ORCHESTRA_ENFORCEMENT: 'off' }],
    ] as const) {
        const { io, runs } = fakeIo(() => '{}', env)
        await registerSpawn(io, s, id)
        expect(runs).toEqual([])
    }
})

test('the switches are exactly off, as agent-exec and the other guards read them', async () => {
    for (const value of ['OFF', 'false', '0', ' off']) {
        resetStallState()
        const { io, runs } = fakeIo(() => '{}', { ORCHESTRA_STALL_GUARD: value, ORCHESTRA_ENFORCEMENT: value })
        await registerSpawn(io, spawn(), 'a1')
        expect(runs.length).toBe(1)
    }
})

test('stallTick passes the agent states and acts on each answer', async () => {
    resetStallState()
    const answer = JSON.stringify({
        watching: 1,
        actions: [
            { kind: 'stall', agent: 'a1', prompt: 'a1 stalled\nhandoff /h', toast: 't1' },
            { kind: 'escalate', agent: 'a2', notify: 'a2 needs you', toast: 't2' },
            { kind: 'recovered', agent: 'a3', toast: 't3' },
        ],
    })
    const { io, runs } = fakeIo(() => answer)
    const { acts, said } = fakeActs()
    await stallTick(io, acts)
    await settle()
    expect(runs).toEqual([['hook', 'stall-check', '--session', 's1', '--agents=[{"id":"a1","status":"waiting"},{"id":"c1","status":"running","parentId":"a1"}]']])
    expect(said.submit).toEqual(['a1 stalled\nhandoff /h'])
    expect(said.notify).toEqual(['a2 needs you'])
    expect(said.toast).toEqual(['t1', 't2', 't3'])
})

test('a prompt the main loop refuses goes to the person instead', async () => {
    resetStallState()
    const { io } = fakeIo(() => JSON.stringify({ watching: 1, actions: [{ kind: 'stall', agent: 'a1', prompt: 'a1 stalled\nmore' }] }))
    const { acts, said } = fakeActs(true)
    await stallTick(io, acts)
    await settle()
    expect(said.notify).toEqual(['a1 stalled (the instructor could not be told)'])
})

test('nothing watched: later ticks run nothing until the next spawn', async () => {
    resetStallState()
    const { io, runs } = fakeIo(args => (args[1] === 'stall-check' ? '{"watching":0,"actions":[]}' : '{}'))
    const { acts } = fakeActs()
    await stallTick(io, acts)
    await stallTick(io, acts)
    expect(runs.length).toBe(1)
    await registerSpawn(io, spawn(), 'a9')
    await stallTick(io, acts)
    expect(runs.map(r => r[1])).toEqual(['stall-check', 'stall-register', 'stall-check'])
})

test('a broken answer is ignored', async () => {
    resetStallState()
    const { io } = fakeIo(() => 'not json')
    const { acts, said } = fakeActs()
    await expect(stallTick(io, acts)).resolves.toBeUndefined()
    expect(said).toEqual({ submit: [], notify: [], toast: [] })
})

test('a prompt that never enters does not hold up the next tick', async () => {
    resetStallState()
    let checks = 0
    const { io } = fakeIo(args => {
        if (args[1] === 'stall-check') {
            checks++
        }

        return JSON.stringify({ watching: 1, actions: [{ kind: 'stall', agent: 'a1', prompt: 'p' }] })
    })
    const acts: StallActs = {
        submit: () => new Promise<void>(() => undefined),
        notify: async () => true,
        toast: () => undefined,
        watched: async () => true,
        records: async () => true,
    }
    await stallTick(io, acts)
    await stallTick(io, acts)
    expect(checks).toBe(2)
})

test('a failed registration is logged and the next tick still asks', async () => {
    resetStallState()
    const { io, runs, logs } = fakeIo(args => (args[1] === 'stall-register' ? 'FAIL' : '{"watching":0,"actions":[]}'))
    const { acts } = fakeActs()
    await stallTick(io, acts)
    await registerSpawn(io, spawn(), 'a1')
    expect(logs.length).toBe(1)
    await stallTick(io, acts)
    expect(runs.map(r => r[1])).toEqual(['stall-check', 'stall-register', 'stall-check'])
})

// A hand-built Io whose agent-exec answers wait until the test releases them,
// to interleave a tick and a registration.
const gatedIo = () => {
    const runs: (readonly string[])[] = []
    const waiting: { args: readonly string[], release: (stdout: string) => void }[] = []
    const io = {
        run: (argv: readonly string[]): Promise<ProcessRunResult> => {
            const args = argv.slice(4)
            runs.push(args)

            return new Promise(resolve => {
                waiting.push({ args, release: stdout => resolve({ exitCode: 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false }) })
            })
        },
        env: async () => undefined,
        sessionId: async () => 's1',
        agents: async () => [],
        pluginRoot: () => '/p',
        log: () => undefined,
    } as unknown as Io
    const release = async (cmd: string, stdout: string) => {
        // macrotask turns, so any number of awaits before the call is waited out
        for (let i = 0; i < 100 && !waiting.some(w => w.args[1] === cmd); i++) {
            await new Promise(resolve => setTimeout(resolve, 0))
        }
        const i = waiting.findIndex(w => w.args[1] === cmd)
        if (i < 0) {
            throw new Error(`no pending ${cmd}`)
        }
        waiting.splice(i, 1)[0].release(stdout)
        await settle()
    }

    return { io, runs, release }
}

test('a registration that finishes while a check runs is not overwritten by its count of 0', async () => {
    for (const registerFirst of [true, false]) {
        resetStallState()
        const { io, runs, release } = gatedIo()
        const { acts } = fakeActs()
        // the register starts before the tick or after it, and finishes during the check
        const reg = registerFirst ? registerSpawn(io, spawn(), 'a1') : undefined
        const tick = stallTick(io, acts)
        const reg2 = reg ?? registerSpawn(io, spawn(), 'a1')
        await release('stall-register', '{"agent":"a1","attempt":0}')
        await reg2
        // the check read the ledger before the agent was in it
        await release('stall-check', '{"watching":0,"actions":[]}')
        await tick
        const next = stallTick(io, acts)
        await release('stall-check', '{"watching":1,"actions":[]}')
        await next
        expect(runs.filter(r => r[1] === 'stall-check').length).toBe(2)
    }
})

test('a check that reports a reason keeps the watch asking and still tells its actions', async () => {
    resetStallState()
    const answers = [
        JSON.stringify({ watching: 0, actions: [{ kind: 'stall', agent: 'a1', prompt: 'a1 stalled' }], reason: 'write ledger: read-only file system' }),
        '{"watching":0,"actions":[]}',
    ]
    const { io, runs, logs } = fakeIo(args => (args[1] === 'stall-check' ? answers.shift() ?? 'FAIL' : '{}'))
    const { acts, said } = fakeActs()
    await stallTick(io, acts)
    await settle()
    expect(said.submit).toEqual(['a1 stalled'])
    expect(logs.length).toBe(1)
    await stallTick(io, acts)
    expect(runs.filter(r => r[1] === 'stall-check').length).toBe(2)
})

test('a registration agent-exec answers with a reason counts as failed', async () => {
    resetStallState()
    const { io, runs, logs } = fakeIo(args => (args[1] === 'stall-register' ? '{"reason":"lock timeout"}' : '{"watching":0,"actions":[]}'))
    const { acts } = fakeActs()
    await stallTick(io, acts)
    await registerSpawn(io, spawn(), 'a1')
    expect(logs[0]).toContain('lock timeout')
    await stallTick(io, acts)
    expect(runs.map(r => r[1])).toEqual(['stall-check', 'stall-register', 'stall-check'])
})

test('a -p run, then a screen attaching, and a hosted worker: watched only where someone is told', async () => {
    resetStallState()
    let surfaces = 0
    let verdict: 'instructor' | 'unknown' | 'worker' = 'instructor'
    const watched = () => sessionWatched(async () => surfaces, async () => verdict)
    expect(await watched()).toBe(false)
    // no surface is not kept: a screen may attach later
    surfaces = 1
    expect(await watched()).toBe(true)
    // a definite answer is kept
    surfaces = 0
    expect(await watched()).toBe(true)
    resetStallState()
    surfaces = 1
    verdict = 'worker'
    expect(await watched()).toBe(false)
    resetStallState()
    verdict = 'unknown'
    expect(await watched()).toBe(true)
    verdict = 'worker'
    expect(await watched()).toBe(false)
})

test('a registration agent-exec skips because the watch is off neither counts nor fails', async () => {
    resetStallState()
    const { io, runs, logs } = fakeIo(args => (args[1] === 'stall-register' ? '{"off":true}' : '{"watching":0,"actions":[]}'))
    const { acts } = fakeActs()
    await stallTick(io, acts)
    await registerSpawn(io, spawn(), 'a1')
    await stallTick(io, acts)
    // watching stays 0 from the check: no tick asks again, and nothing is logged
    expect(logs).toEqual([])
    expect(runs.map(r => r[1])).toEqual(['stall-check', 'stall-register'])
})

test('spawns are recorded before any screen attaches, but not in a hosted worker', async () => {
    expect(await spawnRecorded(async () => 'instructor')).toBe(true)
    expect(await spawnRecorded(async () => 'unknown')).toBe(true)
    expect(await spawnRecorded(async () => 'worker')).toBe(false)
})

test('the timer starts once', () => {
    resetStallState()
    const started: number[] = []
    const every = (ms: number) => {
        started.push(ms)

        return () => undefined
    }
    ensureStallTimer(every, () => undefined)
    ensureStallTimer(every, () => undefined)
    expect(started).toEqual([60_000])
})

test('an unwatched session only keeps the check time; once watched, the next tick checks', async () => {
    resetStallState()
    const { io, runs } = fakeIo(args => (args[1] === 'stall-check' && !args.includes('--touch')
        ? JSON.stringify({ watching: 1, actions: [{ kind: 'stall', agent: 'a1', prompt: 'a1 stalled' }] })
        : '{"watching":0,"actions":[]}'))
    // a hosted worker records nothing: no process at all
    await stallTick(io, fakeActs(false, false, false).acts)
    expect(runs).toEqual([])
    // elsewhere every tick keeps the time, a reload's first included
    const unwatched = fakeActs(false, false)
    await stallTick(io, unwatched.acts)
    await stallTick(io, unwatched.acts)
    await settle()
    expect(runs).toEqual([['hook', 'stall-check', '--session', 's1', '--touch'], ['hook', 'stall-check', '--session', 's1', '--touch']])
    expect(unwatched.said.submit).toEqual([])
    // a screen attached: no turn is needed, the next tick judges
    const watched = fakeActs()
    await stallTick(io, watched.acts)
    await settle()
    expect(watched.said.submit).toEqual(['a1 stalled'])
})

test('a hosted worker records no spawn; any other session does', async () => {
    resetStallState()
    const { io, runs } = fakeIo(() => '{}')
    await recordSpawn(io, async () => 'worker', spawn(), 'a1')
    expect(runs).toEqual([])
    await recordSpawn(io, async () => 'unknown', spawn(), 'a2')
    expect(runs.map(r => r[5])).toEqual(['a2'])
})

test('an unwatched session stops touching once agent-exec says the watch is off', async () => {
    resetStallState()
    const { io, runs } = fakeIo(() => '{"watching":0,"actions":[],"off":true}')
    const { acts } = fakeActs(false, false)
    await stallTick(io, acts)
    await stallTick(io, acts)
    expect(runs.length).toBe(1)
})

