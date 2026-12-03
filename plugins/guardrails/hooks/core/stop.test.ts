import { describe, expect, test } from 'claude-code/testing'
import { onIdle, onStop, onTurnEnd } from './stop.ts'
import { idleSince, noteHumanPrompt, turnState } from './ledger.ts'
import { onPrompt, onToolCall } from './runtime.ts'
import { invalidate } from './store.ts'
import type { CompleteRequest, Io, SessionFacts } from './io.ts'
import type { Evidence, Rule } from './types.ts'

// The turn-end and idle entry points: the stop rules judge the final answer, the idle rules judge running agents,
// and every entry point fails open. Pure: the fake Io stands in for the host, and no event is fired.

type Opts = {
    now?: number,
    env?: Record<string, string>,
    files?: Record<string, string>,
    subscription?: boolean,
    messages?: readonly unknown[],
    complete?: (req: CompleteRequest) => Promise<{ isAnswered: boolean, text?: string }>,
    fail?: readonly string[],
}

const fakeIo = (opts: Opts = {}) => {
    const files = new Map<string, string>(Object.entries(opts.files ?? {}))
    const calls = { complete: [] as CompleteRequest[], messages: 0, reads: [] as string[] }
    const fail = new Set(opts.fail ?? [])
    const io: Io = {
        env: async (name) => {
            if (fail.has('env')) {
                throw new Error('env')
            }
            return (opts.env ?? { HOME: '/h' })[name]
        },
        read: async (path) => {
            calls.reads.push(path)
            if (fail.has('read') || !files.has(path)) {
                throw new Error('missing')
            }
            return files.get(path) as string
        },
        write: async (path, text) => {
            if (fail.has('write')) {
                throw new Error('write')
            }
            files.set(path, text)
        },
        run: async () => ({ exitCode: 0 }),
        now: async () => {
            if (fail.has('now')) {
                throw new Error('now')
            }
            return opts.now ?? 1_000_000
        },
        complete: async (req) => {
            calls.complete.push(req)
            if (fail.has('complete')) {
                throw new Error('complete')
            }
            return opts.complete ? opts.complete(req) : { isAnswered: true, text: '{}' }
        },
        subscription: async () => opts.subscription ?? true,
        messages: async () => {
            calls.messages += 1
            if (fail.has('messages')) {
                throw new Error('messages')
            }
            return opts.messages ?? []
        },
    }
    return { io, files, calls }
}

const facts = (id: string, root = '/repo'): SessionFacts => ({ id, cwd: '/repo', root })

const FIRE_PATH = (session: string) => `/h/.local/state/claude-guardrails/fires/${session}.jsonl`

const fires = (files: Map<string, string>, session: string): Record<string, unknown>[] =>
    (files.get(FIRE_PATH(session)) ?? '')
        .split('\n')
        .filter(line => line !== '')
        .map(line => JSON.parse(line) as Record<string, unknown>)

const stopFire: Rule = {
    id: 't-stop',
    point: 'stop',
    action: 'block',
    detect: () => ({ kind: 'fire', message: 'Finish the work.' }),
}

const stopAsk = (evidence: readonly Evidence[]): Rule => ({
    id: 't-ask',
    point: 'stop',
    action: 'block',
    detect: () => ({ kind: 'ask', question: 'Is it done?', message: 'Not done.', evidence }),
})

const idleFire: Rule = {
    id: 't-idle',
    point: 'idle',
    action: 'block',
    detect: (c) => (c.agents && c.agents.length ? { kind: 'fire', message: 'Agents stalled.' } : undefined),
}

const firingAnswer = { isAnswered: true, text: '{"t-ask":{"fire":true,"reason":"no tests"}}' }

describe('turn end', () => {
    test('onTurnEnd records the turn end time', async () => {
        const { io } = fakeIo()
        await onTurnEnd(io, facts('s-turnend'))
        expect(idleSince('s-turnend')).toBe(1_000_000)
    })

    test('onStop blocks with the rule message and records the fire under the human turn', async () => {
        const { io, files } = fakeIo()
        noteHumanPrompt('s-fire', 'go', 0)
        const block = await onStop(io, [stopFire], facts('s-fire'), 'done')
        expect(block).toContain('(t-stop) Finish the work.')
        const lines = fires(files, 's-fire')
        expect(lines).toHaveLength(1)
        expect(lines[0]).toMatchObject({
            rule: 't-stop',
            point: 'stop',
            outcome: 'blocked',
            session: 's-fire',
            cwd: '/repo',
            humanTurn: 1,
            ts: new Date(1_000_000).toISOString(),
        })
    })

    test('onStop with no rules returns undefined, writes no fire file, and still records the turn end', async () => {
        const { io, files } = fakeIo()
        expect(await onStop(io, [], facts('s-none'), 'done')).toBeUndefined()
        expect(files.has(FIRE_PATH('s-none'))).toBe(false)
        expect(idleSince('s-none')).toBe(1_000_000)
    })

    test('a rule that throws still leaves the turn end recorded', async () => {
        const { io } = fakeIo()
        const broken: Rule = {
            id: 't-broken',
            point: 'stop',
            action: 'block',
            detect: () => {
                throw new Error('boom')
            },
        }
        await onStop(io, [broken], facts('s-throw'), 'done')
        expect(idleSince('s-throw')).toBe(1_000_000)
    })

    test('a judge call that rejects still leaves the turn end recorded', async () => {
        const { io } = fakeIo({ fail: ['complete'] })
        await onStop(io, [stopAsk([])], facts('s-reject'), 'done')
        expect(idleSince('s-reject')).toBe(1_000_000)
    })

    test('a re-prompt is dropped when a person prompt arrives while the judge runs', async () => {
        let release!: (v: { isAnswered: boolean, text?: string }) => void
        let entered!: () => void
        const called = new Promise<void>(resolve => {
            entered = resolve
        })
        const { io, files } = fakeIo({
            complete: () => new Promise(resolve => {
                release = resolve
                entered()
            }),
        })
        noteHumanPrompt('s-defer', 'go', 0)
        const pending = onStop(io, [stopAsk([])], facts('s-defer'), 'done')
        await called
        noteHumanPrompt('s-defer', 'next', 5)
        release(firingAnswer)
        expect(await pending).toBeUndefined()
        expect(turnState('s-defer').blocked.size).toBe(0)
        expect(turnState('s-defer').escaped.size).toBe(0)
        const lines = fires(files, 's-defer')
        expect(lines).toHaveLength(1)
        expect(lines[0]).toMatchObject({ rule: 't-ask', outcome: 'blocked', humanTurn: 1 })
    })
})

describe('evidence is read only when asked', () => {
    test('no evidence asked: messages are not read and no memory file is read', async () => {
        const { io, calls } = fakeIo({ files: { '/h/.claude/CLAUDE.md': 'x' } })
        noteHumanPrompt('s-lazy', 'go', 0)
        await onStop(io, [stopAsk([])], facts('s-lazy'), 'done')
        expect(calls.messages).toBe(0)
        expect(calls.reads.filter(p => p.endsWith('.md'))).toEqual([])
    })

    test('prompts evidence reads the messages into the judge prompt', async () => {
        const { io, calls } = fakeIo({ messages: [{ role: 'user', text: 'fix it' }] })
        noteHumanPrompt('s-prompts', 'go', 0)
        await onStop(io, [stopAsk(['prompts'])], facts('s-prompts'), 'done')
        expect(calls.messages).toBe(1)
        expect(calls.complete[0]?.prompt).toContain('<user_prompts>\nfix it\n</user_prompts>')
    })

    test('memory paths come from HOME under the default config dir', async () => {
        const { io, calls } = fakeIo({ env: { HOME: '/h' } })
        await onStop(io, [stopAsk(['memory'])], facts('s-mem-home', '/repo/x'), 'done')
        expect(calls.reads).toContain('/h/.claude/CLAUDE.md')
        expect(calls.reads).toContain('/h/.claude/projects/-repo-x/memory/MEMORY.md')
    })

    test('CLAUDE_CONFIG_DIR replaces the default config dir', async () => {
        const { io, calls } = fakeIo({ env: { HOME: '/h', CLAUDE_CONFIG_DIR: '/c' } })
        await onStop(io, [stopAsk(['memory'])], facts('s-mem-cfg', '/repo/x'), 'done')
        expect(calls.reads).toContain('/c/CLAUDE.md')
        expect(calls.reads).toContain('/c/projects/-repo-x/memory/MEMORY.md')
    })

    test('an empty HOME falls back to USERPROFILE', async () => {
        const { io, calls } = fakeIo({ env: { HOME: '', USERPROFILE: '/u' } })
        await onStop(io, [stopAsk(['memory'])], facts('s-mem-up'), 'done')
        expect(calls.reads).toContain('/u/.claude/CLAUDE.md')
    })

    test('CLAUDE.md is cut to 4000 characters in the judge memory section', async () => {
        const { io, calls } = fakeIo({ files: { '/h/.claude/CLAUDE.md': 'a'.repeat(5000) } })
        await onStop(io, [stopAsk(['memory'])], facts('s-cut-a'), 'done')
        const prompt = calls.complete[0]?.prompt ?? ''
        expect(prompt).toContain('# CLAUDE.md\n' + 'a'.repeat(4000))
        expect(prompt).not.toContain('a'.repeat(4001))
    })

    test('MEMORY.md is cut to 3000 characters when CLAUDE.md is absent', async () => {
        const { io, calls } = fakeIo({ files: { '/h/.claude/projects/-repo/memory/MEMORY.md': 'b'.repeat(5000) } })
        await onStop(io, [stopAsk(['memory'])], facts('s-cut-b'), 'done')
        const prompt = calls.complete[0]?.prompt ?? ''
        expect(prompt).toContain('# MEMORY.md\n' + 'b'.repeat(3000))
        expect(prompt).not.toContain('b'.repeat(3001))
    })
})

describe('idle', () => {
    test('no turn has ended: onIdle evaluates nothing', async () => {
        let counted = 0
        const counting: Rule = {
            id: 't-count',
            point: 'idle',
            action: 'block',
            detect: () => {
                counted += 1
                return undefined
            },
        }
        const { io, files } = fakeIo()
        const result = await onIdle(io, [counting], facts('s-idle-none'), [{ agentId: 'a1', type: 'worker' }])
        expect(result).toBeUndefined()
        expect(counted).toBe(0)
        expect(files.has(FIRE_PATH('s-idle-none'))).toBe(false)
    })

    test('no agent runs: onIdle evaluates nothing', async () => {
        let counted = 0
        const counting: Rule = {
            id: 't-count',
            point: 'idle',
            action: 'block',
            detect: () => {
                counted += 1
                return undefined
            },
        }
        const { io, files } = fakeIo()
        await onTurnEnd(io, facts('s-idle-empty'))
        const result = await onIdle(io, [counting], facts('s-idle-empty'), [])
        expect(result).toBeUndefined()
        expect(counted).toBe(0)
        expect(files.has(FIRE_PATH('s-idle-empty'))).toBe(false)
    })

    test('a stalled agent fires once per human turn', async () => {
        const { io, files } = fakeIo()
        const f = facts('s-idle-fire')
        await onTurnEnd(io, f)
        const running = [{ agentId: 'a1', type: 'worker' }]
        const first = await onIdle(io, [idleFire], f, running)
        expect(first).toContain('(t-idle) Agents stalled.')
        const lines = fires(files, 's-idle-fire')
        expect(lines).toHaveLength(1)
        expect(lines[0]).toMatchObject({ rule: 't-idle', point: 'idle', outcome: 'blocked' })
        expect(await onIdle(io, [idleFire], f, running)).toBeUndefined()
        expect(fires(files, 's-idle-fire')).toHaveLength(1)
    })
})

describe('messages and memory are never read eagerly', () => {
    test('a model judge on a non-subscription session is skipped with no model call', async () => {
        const { io, calls, files } = fakeIo({ subscription: false })
        noteHumanPrompt('s-sub', 'go', 0)
        const result = await onStop(io, [stopAsk([])], facts('s-sub'), 'done')
        expect(calls.complete).toHaveLength(0)
        expect(result).toBeUndefined()
        expect(fires(files, 's-sub')).toMatchObject([{ rule: 't-ask', outcome: 'judge-skipped' }])
    })
})

describe('failing host calls resolve without throwing', () => {
    test('a rejecting clock makes every entry point resolve undefined', async () => {
        const { io } = fakeIo({ fail: ['now'] })
        const f = facts('s-now')
        await expect(onTurnEnd(io, f)).resolves.toBeUndefined()
        await expect(onStop(io, [stopFire], f, 'done')).resolves.toBeUndefined()
        await expect(onIdle(io, [idleFire], f, [{ agentId: 'a1', type: 'worker' }])).resolves.toBeUndefined()
    })

    test('every host call rejecting leaves onStop resolving', async () => {
        const { io } = fakeIo({
            fail: ['env', 'read', 'write', 'messages', 'complete'],
            files: { '/h/.claude/CLAUDE.md': 'x' },
        })
        noteHumanPrompt('s-all-fail', 'go', 0)
        await expect(onStop(io, [stopAsk(['prompts', 'memory'])], facts('s-all-fail'), 'done')).resolves.toBeUndefined()
    })
})

// The learned layer is cached per path for five minutes, so each case below drops the cache before and after itself.
const LAYER = '/h/.local/state/claude-guardrails/learned/layer.json'
const withCleanLayer = async (body: () => Promise<void>): Promise<void> => {
    invalidate()
    try {
        await body()
    } finally {
        invalidate()
    }
}
const layerWith = (entries: readonly unknown[]) => JSON.stringify({ version: 1, entries, stages: {} })

describe('answer number and learned layer at the entry points', () => {
    test('replyIndex counts answers per human turn and per session', () => withCleanLayer(async () => {
        const seen: number[] = []
        const counting: Rule = {
            id: 't-reply',
            point: 'stop',
            action: 'block',
            detect: (c) => {
                seen.push(c.replyIndex ?? -1)
                return undefined
            },
        }
        const { io } = fakeIo()
        noteHumanPrompt('s-reply', 'go', 0)
        await onStop(io, [counting], facts('s-reply'), 'done')
        await onStop(io, [counting], facts('s-reply'), 'done')
        expect(seen).toEqual([1, 2])
        noteHumanPrompt('s-reply-b', 'go', 0)
        await onStop(io, [counting], facts('s-reply-b'), 'done')
        expect(seen).toEqual([1, 2, 1])
        noteHumanPrompt('s-reply', 'next', 5)
        await onStop(io, [counting], facts('s-reply'), 'done')
        expect(seen).toEqual([1, 2, 1, 1])
    }))

    test('an exception in the layer turns the stop finding into learned-pass', () => withCleanLayer(async () => {
        const learnedStop: Rule = {
            id: 't-learn',
            point: 'stop',
            action: 'block',
            learn: { about: 'generic rule', exceptions: true },
            detect: c => (c.finalText ?? '').includes('done') ? { kind: 'fire', message: 'Finish the work.' } : undefined,
        }
        const layer = layerWith([{ id: 'L000000000a', rule: 't-learn', kind: 'exception', pattern: 'not run yet', reason: 'generic reason', appliedMs: 1 }])
        const { io, files } = fakeIo({ files: { [LAYER]: layer } })
        noteHumanPrompt('s-learn-pass', 'go', 0)
        expect(await onStop(io, [learnedStop], facts('s-learn-pass'), 'done, tests not run yet')).toBeUndefined()
        const lines = fires(files, 's-learn-pass')
        expect(lines).toHaveLength(1)
        expect(lines[0]).toMatchObject({ rule: 't-learn', point: 'stop', outcome: 'learned-pass', detail: 'L000000000a', learned: ['L000000000a'] })

        invalidate()
        const control = fakeIo({ files: { [LAYER]: layer } })
        noteHumanPrompt('s-learn-ctl', 'go', 0)
        const block = await onStop(control.io, [learnedStop], facts('s-learn-ctl'), 'done')
        expect(block).toContain('(t-learn) Finish the work.')
        const controlLines = fires(control.files, 's-learn-ctl')
        expect(controlLines).toHaveLength(1)
        expect(controlLines[0]).toMatchObject({ outcome: 'blocked' })
        expect(controlLines[0]).not.toHaveProperty('learned')
    }))

    test('a learned threshold turns the tool finding into learned-pass, and its absence denies', () => withCleanLayer(async () => {
        const longCommand: Rule = {
            id: 't-len',
            point: 'tool',
            action: 'block',
            learn: { about: 'generic rule', thresholds: { maxLen: { base: 10, min: 1, max: 100, direction: 'suppress' } } },
            detect: c => (c.pending?.command ?? '').length > (c.learned ? c.learned.threshold('maxLen', 10) : 10) ? { kind: 'fire', message: 'Too long.' } : undefined,
        }
        const layer = layerWith([{ id: 'L000000000b', rule: 't-len', kind: 'threshold', facet: 'maxLen', value: 50, reason: 'generic reason', appliedMs: 1 }])
        const { io, files } = fakeIo({ files: { [LAYER]: layer } })
        const allowed = await onToolCall(io, [longCommand], facts('s-tool-learn'), 'Bash', { command: 'echo 0123456789abcdef' })
        expect(allowed).toHaveProperty('entry')
        expect(allowed).not.toHaveProperty('deny')
        expect(fires(files, 's-tool-learn')[0]).toMatchObject({ rule: 't-len', point: 'tool', outcome: 'learned-pass', detail: 'L000000000b', learned: ['L000000000b'] })

        invalidate()
        const control = fakeIo()
        const denied = await onToolCall(control.io, [longCommand], facts('s-tool-ctl'), 'Bash', { command: 'echo 0123456789abcdef' })
        expect(denied.deny).toContain('Too long.')
        expect(fires(control.files, 's-tool-ctl')[0]).toMatchObject({ rule: 't-len', outcome: 'denied' })
    }))

    test('onPrompt passes the layer: an exception keeps the context out', () => withCleanLayer(async () => {
        const context: Rule = {
            id: 't-prompt',
            point: 'prompt',
            action: 'context',
            learn: { about: 'generic rule', exceptions: true },
            detect: () => ({ kind: 'fire', message: 'Mind it.' }),
        }
        const layer = layerWith([{ id: 'L000000000d', rule: 't-prompt', kind: 'exception', pattern: 'feature/x', reason: 'generic reason', appliedMs: 1 }])
        const { io, files } = fakeIo({ files: { [LAYER]: layer } })
        expect(await onPrompt(io, [context], facts('s-prompt-learn'), 'work on feature/x')).toBeUndefined()
        expect(fires(files, 's-prompt-learn')[0]).toMatchObject({ rule: 't-prompt', outcome: 'learned-pass' })

        invalidate()
        const control = fakeIo()
        expect(await onPrompt(control.io, [context], facts('s-prompt-ctl'), 'work on feature/x')).toContain('Mind it.')
    }))

    test('onIdle passes the layer: a learned threshold keeps the stalled-agent finding quiet', () => withCleanLayer(async () => {
        const idleLearn: Rule = {
            id: 't-idle-learn',
            point: 'idle',
            action: 'block',
            learn: { about: 'generic rule', thresholds: { minAgents: { base: 1, min: 1, max: 5, direction: 'suppress' } } },
            detect: c => (c.agents ?? []).length >= (c.learned ? c.learned.threshold('minAgents', 1) : 1) ? { kind: 'fire', message: 'Agents stalled.' } : undefined,
        }
        const layer = layerWith([{ id: 'L000000000e', rule: 't-idle-learn', kind: 'threshold', facet: 'minAgents', value: 2, reason: 'generic reason', appliedMs: 1 }])
        const { io, files } = fakeIo({ files: { [LAYER]: layer } })
        const f = facts('s-idle-learn')
        await onTurnEnd(io, f)
        expect(await onIdle(io, [idleLearn], f, [{ agentId: 'a1', type: 'worker' }])).toBeUndefined()
        expect(fires(files, 's-idle-learn')[0]).toMatchObject({ rule: 't-idle-learn', point: 'idle', outcome: 'learned-pass' })
    }))

    test('a corrupt layer falls back to the code-only checks and never throws out of onStop', () => withCleanLayer(async () => {
        const { io } = fakeIo({ files: { [LAYER]: '{bad' } })
        noteHumanPrompt('s-corrupt', 'go', 0)
        expect(await onStop(io, [stopFire], facts('s-corrupt'), 'done')).toContain('(t-stop) Finish the work.')
    }))
})
