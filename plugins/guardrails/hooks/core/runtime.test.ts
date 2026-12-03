import { describe, expect, test } from 'claude-code/testing'
import { onAgentResult, onPrompt, onToolCall, onToolResult, onTurnStart } from './runtime.ts'
import { agentProgress, view } from './ledger.ts'
import type { Entry } from './ledger.ts'
import type { Io, SessionFacts } from './io.ts'
import type { Rule } from './types.ts'

// The prompt and tool entry points with literal rules and a fake Io. Pinned: a denied call is not recorded and
// returns only `deny`, an allowed call is recorded before the answer and the result completes that same entry,
// prompts open the turn before their rules run, agent progress is per agent, and no failure rejects or
// reaches the model.

const makeIo = (opts: { nowRejects?: boolean, writeRejects?: boolean } = {}) => {
    const files = new Map<string, string>()
    const modelCalls: unknown[] = []
    const clock = { ms: 1000 }
    const io: Io = {
        env: async name => (name === 'XDG_STATE_HOME' ? '/state' : undefined),
        read: async path => {
            const text = files.get(path)
            if (text === undefined) {
                throw new Error(`missing ${path}`)
            }
            return text
        },
        write: async (path, text) => {
            if (opts.writeRejects) {
                throw new Error('write failed')
            }
            files.set(path, text)
        },
        run: async () => ({ exitCode: 0 }),
        now: async () => {
            if (opts.nowRejects) {
                throw new Error('clock failed')
            }
            return clock.ms
        },
        complete: async req => {
            modelCalls.push(req)
            return { isAnswered: false }
        },
        subscription: async () => {
            modelCalls.push('subscription')
            return true
        },
        messages: async () => [],
    }
    return { io, files, clock, modelCalls }
}

const firesOf = (files: Map<string, string>, id: string): Record<string, unknown>[] => {
    const text = files.get(`/state/claude-guardrails/fires/${id}.jsonl`) ?? ''
    return text.split('\n').filter(line => line.length > 0).map(line => JSON.parse(line))
}

const blockRm: Rule = {
    id: 'no-rm',
    point: 'tool',
    action: 'block',
    detect: c => (c.pending?.command?.includes('rm -rf') ? { kind: 'fire', message: 'Do not rm -rf.' } : undefined),
}

const hint: Rule = {
    id: 'hint',
    point: 'tool',
    action: 'context',
    detect: () => ({ kind: 'fire', message: 'Mind it.' }),
}

const sandbox: Rule = {
    id: 'p-hint',
    point: 'prompt',
    action: 'context',
    detect: c => (c.promptText?.includes('deploy') ? { kind: 'fire', message: 'Sandbox only.' } : undefined),
}

const asker: Rule = {
    id: 'asker',
    point: 'tool',
    action: 'block',
    detect: () => ({ kind: 'ask', question: 'q?', message: 'm', evidence: ['prompts', 'memory'] }),
}

const askerPrompt: Rule = { ...asker, point: 'prompt' }

const thrower: Rule = {
    id: 'boom',
    point: 'tool',
    action: 'block',
    detect: () => {
        throw new Error('x')
    },
}

describe('onToolCall', () => {
    test('a denied call returns only deny, is not recorded, and writes one fire line', async () => {
        const id = 'tc-deny'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files, clock } = makeIo()
        clock.ms = 1000
        const result = await onToolCall(io, [blockRm], s, 'Bash', { command: 'rm -rf /tmp/x' })
        expect(result).toEqual({
            deny: '[guardrails] (no-rm) Do not rm -rf. To run it anyway, put [guardrails:no-rm: <reason>] in this call\'s description, prompt or command (a shell comment works).',
        })
        expect(Object.keys(result)).toEqual(['deny'])
        expect(view(id).entries).toEqual([])
        expect(firesOf(files, id)).toEqual([{
            ts: '1970-01-01T00:00:01.000Z',
            session: id,
            cwd: '/w',
            humanTurn: 0,
            rule: 'no-rm',
            point: 'tool',
            outcome: 'denied',
            detail: 'Do not rm -rf.',
        }])
    })

    test('an allowed call is recorded before the answer, and the answer carries that same entry', async () => {
        const id = 'tc-allow'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files, clock } = makeIo()
        clock.ms = 1000
        const result = await onToolCall(io, [blockRm], s, 'Bash', { command: 'ls' })
        expect(result.entry).toBe(view(id).entries[0])
        expect(result.entry?.command).toBe('ls')
        expect(result.entry?.startMs).toBe(1000)
        expect(result.context).toBeUndefined()
        expect(result.deny).toBeUndefined()
        expect(files.has(`/state/claude-guardrails/fires/${id}.jsonl`)).toBe(false)
    })

    test('a context rule adds its text, and the call is still recorded', async () => {
        const id = 'tc-context'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files } = makeIo()
        const result = await onToolCall(io, [hint], s, 'Read', { file_path: '/a' })
        expect(result.context).toBe('[guardrails] (hint) Mind it.')
        expect(result.entry).toBe(view(id).entries[0])
        const fires = firesOf(files, id)
        expect(fires.length).toBe(1)
        expect(fires[0].outcome).toBe('context')
    })

    test('a throwing rule still allows and records the call without a fire line', async () => {
        const id = 'tc-thrower'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files } = makeIo()
        const result = await onToolCall(io, [thrower], s, 'Bash', { command: 'ls' })
        expect(result.deny).toBeUndefined()
        expect(result.entry).toBe(view(id).entries[0])
        expect(firesOf(files, id)).toEqual([])
    })

    test('a judge question at the tool point asks nothing of the model and writes nothing', async () => {
        const id = 'tc-asker'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files, modelCalls } = makeIo()
        const result = await onToolCall(io, [asker], s, 'Bash', { command: 'ls' })
        expect(modelCalls).toEqual([])
        expect(result.deny).toBeUndefined()
        expect(result.context).toBeUndefined()
        expect(files.has(`/state/claude-guardrails/fires/${id}.jsonl`)).toBe(false)
    })

    test('a failing clock resolves {} and records nothing', async () => {
        const id = 'tc-now'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io } = makeIo({ nowRejects: true })
        expect(await onToolCall(io, [blockRm], s, 'Bash', { command: 'ls' })).toEqual({})
        expect(view(id).entries).toEqual([])
    })

    test('a failing write still answers deny for a denied call, and still records an allowed one', async () => {
        const id = 'tc-write'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io } = makeIo({ writeRejects: true })
        const denied = await onToolCall(io, [blockRm], s, 'Bash', { command: 'rm -rf /tmp/x' })
        expect(denied.deny).toBeDefined()
        expect(view(id).entries).toEqual([])
        const allowed = await onToolCall(io, [blockRm], s, 'Bash', { command: 'ls' })
        expect(allowed.entry).toBe(view(id).entries[0])
    })
})

describe('onToolResult', () => {
    test('completes the same recorded entry with the error flag, fingerprint and end time', async () => {
        const id = 'tr-done'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, clock } = makeIo()
        clock.ms = 1000
        const { entry } = await onToolCall(io, [hint], s, 'Read', { file_path: '/a' })
        expect(entry).toBeDefined()
        clock.ms = 1500
        await onToolResult(io, s, entry!, true, 'Error 42:  nope')
        expect(entry!.isError).toBe(true)
        expect(entry!.fingerprint).toBe('Error : nope')
        expect(entry!.endMs).toBe(1500)
        expect(view(id).entries[0]).toBe(entry)
    })

    test('a failing clock resolves without rejecting', async () => {
        const id = 'tr-now'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io } = makeIo({ nowRejects: true })
        const entry: Entry = { tool: 'Bash', command: 'ls', startMs: 1 }
        expect(await onToolResult(io, s, entry, false, 'ok')).toBeUndefined()
    })
})

describe('onPrompt', () => {
    test('a prompt rule adds its context, and its fire records carry the new human turn', async () => {
        const id = 'pr-hint'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files } = makeIo()
        expect(await onPrompt(io, [sandbox], s, 'please deploy')).toBe('[guardrails] (p-hint) Sandbox only.')
        expect(view(id).humanTurn).toBe(1)
        expect(firesOf(files, id)[0]).toMatchObject({ humanTurn: 1, point: 'prompt', outcome: 'context' })
        await onPrompt(io, [sandbox], s, 'please deploy again')
        expect(firesOf(files, id)[1]).toMatchObject({ humanTurn: 2 })
    })

    test('a prompt without a match returns undefined and adds no fire line', async () => {
        const id = 'pr-nomatch'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files } = makeIo()
        expect(await onPrompt(io, [sandbox], s, 'hello')).toBeUndefined()
        expect(firesOf(files, id)).toEqual([])
    })

    test('the rule sees the turn already opened by this prompt', async () => {
        const id = 'pr-turn'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io } = makeIo()
        await onPrompt(io, [], s, 'first')
        await onToolCall(io, [], s, 'Bash', { command: 'ls' })
        let captured: { humanTurn: number, entries: readonly Entry[] } | undefined
        const capture: Rule = {
            id: 'capture',
            point: 'prompt',
            action: 'context',
            detect: c => {
                captured = c.turn
                return undefined
            },
        }
        await onPrompt(io, [capture], s, 'second')
        expect(captured?.humanTurn).toBe(2)
        expect(captured?.entries).toEqual([])
    })

    test('a judge question at the prompt point asks nothing of the model and writes nothing', async () => {
        const id = 'pr-asker'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, files, modelCalls } = makeIo()
        expect(await onPrompt(io, [askerPrompt], s, 'hi')).toBeUndefined()
        expect(modelCalls).toEqual([])
        expect(files.has(`/state/claude-guardrails/fires/${id}.jsonl`)).toBe(false)
    })

    test('a failing clock resolves undefined', async () => {
        const id = 'pr-now'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io } = makeIo({ nowRejects: true })
        expect(await onPrompt(io, [sandbox], s, 'deploy')).toBeUndefined()
    })
})

describe('onTurnStart', () => {
    test('a failing clock resolves undefined', async () => {
        const s: SessionFacts = { id: 'ts-now', cwd: '/w', root: '/w' }
        const { io } = makeIo({ nowRejects: true })
        expect(await onTurnStart(io, s)).toBeUndefined()
    })
})

describe('onAgentResult', () => {
    test('progress is kept per agent and only a changed result counts', async () => {
        const id = 'ar-progress'
        const s: SessionFacts = { id, cwd: '/w', root: '/w' }
        const { io, clock } = makeIo()
        clock.ms = 1000
        await onAgentResult(io, s, 'a', 'step 1')
        await onAgentResult(io, s, 'b', 'x')
        clock.ms = 2000
        await onAgentResult(io, s, 'a', 'step 9')
        clock.ms = 3000
        await onAgentResult(io, s, 'a', 'done')
        const progress = agentProgress(id, [{ agentId: 'a', type: 't' }, { agentId: 'b', type: 't' }], 4000)
        expect(progress.find(p => p.agentId === 'a')?.lastProgressMs).toBe(3000)
        expect(progress.find(p => p.agentId === 'b')?.lastProgressMs).toBe(1000)
        expect(view(id).entries).toEqual([])
    })

    test('a failing clock resolves undefined', async () => {
        const s: SessionFacts = { id: 'ar-now', cwd: '/w', root: '/w' }
        const { io } = makeIo({ nowRejects: true })
        expect(await onAgentResult(io, s, 'a', 'x')).toBeUndefined()
    })
})
