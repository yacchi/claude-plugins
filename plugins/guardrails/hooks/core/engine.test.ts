import { describe, expect, test } from 'claude-code/testing'
import type { Judge, JudgeRequest, JudgeResult } from './judge.ts'
import type { TurnState, TurnView } from './ledger.ts'
import { evaluate, type EngineDeps } from './engine.ts'
import type { Evidence, Point, Rule, RuleContext } from './types.ts'

// The engine is pure: literal rules, a fresh TurnState per test and a fake judge. Pinned: which rules a point
// takes, the escape markers (once per rule per turn), the bound on stop rules, one judge call for every ask,
// the judge's failure outcomes, the deny/context split on tool calls, and that evaluate never throws.

const turn = (): TurnView => ({ humanTurn: 1, startedMs: 0, prompt: '', entries: [] })

const ctxOf = (point: Point, extra: Partial<RuleContext> = {}): RuleContext => ({ point, nowMs: 0, turn: turn(), ...extra })

const freshState = (): TurnState => ({ blocked: new Set(), escaped: new Set() })

const fireRule = (id: string, point: Point, action: Rule['action'], message: string): Rule => ({
    id,
    point,
    action,
    detect: () => ({ kind: 'fire', message }),
})

const askRule = (id: string, evidence: readonly Evidence[], point: Point = 'stop'): Rule => ({
    id,
    point,
    action: 'block',
    detect: () => ({ kind: 'ask', question: `question ${id}`, message: `message ${id}`, evidence }),
})

const quietJudge = (respond: (req: JudgeRequest) => Promise<JudgeResult> = async () => ({ kind: 'skipped', ms: 0 })) => {
    const calls: JudgeRequest[] = []
    const judge: Judge = req => {
        calls.push(req)
        return respond(req)
    }

    return { judge, calls }
}

const depsOf = (judge: Judge, extra: Partial<EngineDeps> = {}): EngineDeps => ({
    judge,
    ledger: () => 'LEDGER',
    prompts: async () => 'PROMPTS',
    memory: async () => 'MEMORY',
    ...extra,
})

describe('stop rules', () => {
    const S = fireRule('s-claim', 'stop', 'block', 'No test ran.')

    test('block a stop that found something, with the reply suffix', async () => {
        const state = freshState()
        const verdict = await evaluate([S], ctxOf('stop', { finalText: 'done' }), state, depsOf(quietJudge().judge))

        expect(verdict.block).toBe('[guardrails] (s-claim) No test ran. If this does not apply, finish with [guardrails:s-claim: <reason>] in your reply.')
        expect(verdict.records).toEqual([{ rule: 's-claim', point: 'stop', outcome: 'blocked', detail: 'No test ran.' }])
        expect([...state.blocked]).toEqual(['s-claim'])
    })

    test('a rule already blocked this turn passes as exhausted', async () => {
        const state = freshState()
        const deps = depsOf(quietJudge().judge)
        await evaluate([S], ctxOf('stop', { finalText: 'done' }), state, deps)
        const again = await evaluate([S], ctxOf('stop', { finalText: 'done' }), state, deps)

        expect(again.block).toBeUndefined()
        expect(again.records).toEqual([{ rule: 's-claim', point: 'stop', outcome: 'exhausted', detail: 'No test ran.' }])
    })

    test('a marker naming the rule escapes it once; the same marker later in the turn is ignored', async () => {
        const state = freshState()
        const deps = depsOf(quietJudge().judge)
        const text = 'ok [guardrails:s-claim:  tests are in CI ]'

        const first = await evaluate([S], ctxOf('stop', { finalText: text }), state, deps)
        expect(first.block).toBeUndefined()
        expect(first.records).toEqual([{ rule: 's-claim', point: 'stop', outcome: 'escaped', detail: 'tests are in CI' }])
        expect([...state.escaped]).toEqual(['s-claim'])

        const second = await evaluate([S], ctxOf('stop', { finalText: text }), state, deps)
        expect(second.block).toBe('[guardrails] (s-claim) No test ran. If this does not apply, finish with [guardrails:s-claim: <reason>] in your reply.')
        expect(second.records[0].outcome).toBe('blocked')
    })

    test('a marker naming a rule that found nothing changes nothing', async () => {
        const state = freshState()
        const verdict = await evaluate([S], ctxOf('stop', { finalText: '[guardrails:other-rule: x]' }), state, depsOf(quietJudge().judge))

        expect(verdict.records).toEqual([{ rule: 's-claim', point: 'stop', outcome: 'blocked', detail: 'No test ran.' }])
        expect(state.escaped.size).toBe(0)
    })

    test('the record and the block keep the message at the right length', async () => {
        const long = 'x'.repeat(300)
        const rule = fireRule('long-one', 'stop', 'block', long)
        const verdict = await evaluate([rule], ctxOf('stop', { finalText: 'done' }), freshState(), depsOf(quietJudge().judge))

        expect(verdict.records[0].detail).toBe('x'.repeat(200))
        expect(verdict.block).toContain(long)
    })

    test('two firing stop rules share one prefix, each with its own suffix', async () => {
        const rules = [fireRule('a-one', 'stop', 'block', 'First.'), fireRule('b-two', 'stop', 'block', 'Second.')]
        const verdict = await evaluate(rules, ctxOf('stop', { finalText: 'done' }), freshState(), depsOf(quietJudge().judge))

        expect(verdict.block).toBe(
            '[guardrails] (a-one) First. If this does not apply, finish with [guardrails:a-one: <reason>] in your reply.\n\n'
            + '(b-two) Second. If this does not apply, finish with [guardrails:b-two: <reason>] in your reply.',
        )
    })
})

describe('tool rules', () => {
    const wait = fireRule('t-wait', 'tool', 'block', 'Do not poll.')
    const note = fireRule('t-note', 'tool', 'context', 'Third review.')

    test('a block and a context both firing go into deny alone', async () => {
        const state = freshState()
        const verdict = await evaluate([wait, note], ctxOf('tool', { pending: { tool: 'Bash', command: 'sleep 30', startMs: 0 } }), state, depsOf(quietJudge().judge))

        expect(verdict.deny).toBe(
            '[guardrails] (t-wait) Do not poll. To run it anyway, put [guardrails:t-wait: <reason>] in this call\'s description, prompt or command (a shell comment works).\n\n(t-note) Third review.',
        )
        expect(verdict.context).toBeUndefined()
        expect(verdict.records.map(record => record.outcome)).toEqual(['denied', 'context'])
        expect(state.blocked.size).toBe(0)
    })

    test('only context rules firing give context', async () => {
        const verdict = await evaluate([note], ctxOf('tool', { pending: { tool: 'Edit', startMs: 0 } }), freshState(), depsOf(quietJudge().judge))

        expect(verdict.context).toBe('[guardrails] (t-note) Third review.')
        expect(verdict.deny).toBeUndefined()
    })

    test('a block rule denies every call until escaped; the escape counts in the pending text', async () => {
        const state = freshState()
        const deps = depsOf(quietJudge().judge)
        const pending = { tool: 'Bash', command: 'sleep 30', startMs: 0 }

        const first = await evaluate([wait], ctxOf('tool', { pending }), state, deps)
        const second = await evaluate([wait], ctxOf('tool', { pending }), state, deps)
        expect(first.deny).toBeDefined()
        expect(second.deny).toBeDefined()

        const escaped = await evaluate([wait], ctxOf('tool', { pending: { tool: 'Bash', command: 'sleep 30 # [guardrails:t-wait: CI needs it]', startMs: 0 } }), state, deps)
        expect(escaped.deny).toBeUndefined()
        expect(escaped.records).toEqual([{ rule: 't-wait', point: 'tool', outcome: 'escaped', detail: 'CI needs it' }])

        const afterEscape = await evaluate([wait], ctxOf('tool', { pending }), state, deps)
        expect(afterEscape.deny).toBeDefined()
    })

    test('a marker in the description or prompt counts too', async () => {
        const state = freshState()
        const verdict = await evaluate(
            [wait],
            ctxOf('tool', { pending: { tool: 'Agent', prompt: 'check [guardrails:t-wait: waiting is the task]', startMs: 0 } }),
            state,
            depsOf(quietJudge().judge),
        )

        expect(verdict.deny).toBeUndefined()
        expect(verdict.records[0].outcome).toBe('escaped')
    })
})

describe('prompt and idle rules', () => {
    test('a prompt takes only context rules: a block rule records nothing', async () => {
        const verdict = await evaluate([fireRule('p-block', 'prompt', 'block', 'Nope.')], ctxOf('prompt', { promptText: 'hi' }), freshState(), depsOf(quietJudge().judge))

        expect(verdict).toEqual({ records: [] })
    })

    test('a prompt context rule gives context', async () => {
        const verdict = await evaluate([fireRule('p-note', 'prompt', 'context', 'Remember the rule.')], ctxOf('prompt', { promptText: 'hi' }), freshState(), depsOf(quietJudge().judge))

        expect(verdict.context).toBe('[guardrails] (p-note) Remember the rule.')
        expect(verdict.records).toEqual([{ rule: 'p-note', point: 'prompt', outcome: 'context', detail: 'Remember the rule.' }])
    })

    test('an idle block fires once per turn without a reply suffix', async () => {
        const state = freshState()
        const deps = depsOf(quietJudge().judge)
        const idle = fireRule('i-wait', 'idle', 'block', 'Subagents stalled.')

        const first = await evaluate([idle], ctxOf('idle', { idleSinceMs: 0 }), state, deps)
        expect(first.block).toBe('[guardrails] (i-wait) Subagents stalled.')
        expect([...state.blocked]).toEqual(['i-wait'])

        const second = await evaluate([idle], ctxOf('idle', { idleSinceMs: 0 }), state, deps)
        expect(second).toEqual({ records: [] })
    })

    test('an ask finding at a tool, prompt or idle point is no finding', async () => {
        const judge = quietJudge()
        const rules = [askRule('t-ask', ['prompts'], 'tool'), askRule('i-ask', [], 'idle')]

        const verdict = await evaluate(rules, ctxOf('tool', { pending: { tool: 'Bash', startMs: 0 } }), freshState(), depsOf(judge.judge))
        const idle = await evaluate(rules, ctxOf('idle'), freshState(), depsOf(judge.judge))

        expect(verdict).toEqual({ records: [] })
        expect(idle).toEqual({ records: [] })
        expect(judge.calls).toHaveLength(0)
    })
})

describe('ask rules and the judge', () => {
    test('all asks share one judge call; evidence is fetched only when listed and answers are applied', async () => {
        const judge = quietJudge(async () => ({
            kind: 'answered',
            answers: { A: { fire: true, reason: 'r' }, B: { fire: false, reason: 'n' } },
            ms: 42,
        }))
        const prompts: string[] = []
        const memory: string[] = []
        const deps = depsOf(judge.judge, {
            prompts: async () => { prompts.push('p'); return 'PROMPTS' },
            memory: async () => { memory.push('m'); return 'MEMORY' },
        })
        const state = freshState()

        const verdict = await evaluate([askRule('A', ['prompts']), askRule('B', [])], ctxOf('stop', { finalText: 'done' }), state, deps)

        expect(judge.calls).toHaveLength(1)
        expect(judge.calls[0].items).toEqual([{ ruleId: 'A', question: 'question A' }, { ruleId: 'B', question: 'question B' }])
        expect(judge.calls[0].prompts).toBe('PROMPTS')
        expect('memory' in judge.calls[0]).toBe(false)
        expect(judge.calls[0].finalText).toBe('done')
        expect(judge.calls[0].ledger).toBe('LEDGER')
        expect(prompts).toEqual(['p'])
        expect(memory).toEqual([])

        expect(verdict.block).toBe(
            '[guardrails] (A) message A (r) If this does not apply, finish with [guardrails:A: <reason>] in your reply.',
        )
        expect(verdict.records).toEqual([
            { rule: 'A', point: 'stop', outcome: 'blocked', detail: 'message A (r)', judgeMs: 42 },
            { rule: 'B', point: 'stop', outcome: 'judged-pass', detail: 'message B', judgeMs: 42 },
        ])
        expect([...state.blocked]).toEqual(['A'])
    })

    test('an escaped or exhausted ask never reaches the judge', async () => {
        const judge = quietJudge()
        const state = freshState()
        state.blocked.add('old')
        const rules = [askRule('esc', []), askRule('old', [])]

        const verdict = await evaluate(rules, ctxOf('stop', { finalText: '[guardrails:esc: fine]' }), state, depsOf(judge.judge))

        expect(judge.calls).toHaveLength(0)
        expect(verdict.records).toEqual([
            { rule: 'esc', point: 'stop', outcome: 'escaped', detail: 'fine' },
            { rule: 'old', point: 'stop', outcome: 'exhausted', detail: 'message old' },
        ])
    })

    test('a skipped judge is judge-skipped; a failed one is judge-error with its time', async () => {
        const skipped = await evaluate([askRule('A', [])], ctxOf('stop', { finalText: 'x' }), freshState(), depsOf(quietJudge(async () => ({ kind: 'skipped', ms: 0 })).judge))
        const failed = await evaluate([askRule('A', [])], ctxOf('stop', { finalText: 'x' }), freshState(), depsOf(quietJudge(async () => ({ kind: 'failed', ms: 7 })).judge))

        expect(skipped.block).toBeUndefined()
        expect(skipped.records).toEqual([{ rule: 'A', point: 'stop', outcome: 'judge-skipped', detail: 'message A', judgeMs: 0 }])
        expect(failed.block).toBeUndefined()
        expect(failed.records).toEqual([{ rule: 'A', point: 'stop', outcome: 'judge-error', detail: 'message A', judgeMs: 7 }])
    })

    test('a rejecting judge is judge-error with judgeMs 0 and does not throw', async () => {
        const verdict = await evaluate(
            [askRule('A', []), fireRule('plain', 'stop', 'block', 'Still checked.')],
            ctxOf('stop', { finalText: 'x' }),
            freshState(),
            depsOf(quietJudge(async () => { throw new Error('boom') }).judge),
        )

        expect(verdict.block).toBe(
            '[guardrails] (plain) Still checked. If this does not apply, finish with [guardrails:plain: <reason>] in your reply.',
        )
        expect(verdict.records).toEqual([
            { rule: 'A', point: 'stop', outcome: 'judge-error', detail: 'message A', judgeMs: 0 },
            { rule: 'plain', point: 'stop', outcome: 'blocked', detail: 'Still checked.' },
        ])
    })

    test('a throwing ledger makes every asked rule judge-error without a judge call', async () => {
        const judge = quietJudge()
        const verdict = await evaluate(
            [askRule('A', []), askRule('B', [])],
            ctxOf('stop', { finalText: 'x' }),
            freshState(),
            depsOf(judge.judge, { ledger: () => { throw new Error('no ledger') } }),
        )

        expect(judge.calls).toHaveLength(0)
        expect(verdict.records.map(record => [record.outcome, record.judgeMs])).toEqual([['judge-error', 0], ['judge-error', 0]])
    })

    test('a rejecting prompts reader makes the asked rules judge-error without a judge call', async () => {
        const judge = quietJudge()
        const verdict = await evaluate(
            [askRule('A', ['prompts'])],
            ctxOf('stop', { finalText: 'x' }),
            freshState(),
            depsOf(judge.judge, { prompts: () => Promise.reject(new Error('gone')) }),
        )

        expect(judge.calls).toHaveLength(0)
        expect(verdict.records).toEqual([{ rule: 'A', point: 'stop', outcome: 'judge-error', detail: 'message A', judgeMs: 0 }])
    })
})

describe('robustness', () => {
    test('a throwing detect is no finding and the other rules still run', async () => {
        const broken: Rule = { id: 'broken', point: 'stop', action: 'block', detect: () => { throw new Error('bad') } }
        const verdict = await evaluate([broken, fireRule('ok-one', 'stop', 'block', 'Fine.')], ctxOf('stop', { finalText: 'x' }), freshState(), depsOf(quietJudge().judge))

        expect(verdict.records.map(record => record.rule)).toEqual(['ok-one'])
    })

    test('a judge answer that lands after the turn moved on only touches the state it was given', async () => {
        let release: (result: JudgeResult) => void = () => undefined
        const pending = new Promise<JudgeResult>(resolve => { release = resolve })
        const judge = quietJudge(() => pending)
        const old = freshState()

        const running = evaluate([askRule('A', [])], ctxOf('stop', { finalText: 'x' }), old, depsOf(judge.judge))
        // The person's next prompt swaps in a fresh state while the judge is still out.
        const next = freshState()
        release({ kind: 'answered', answers: { A: { fire: true, reason: 'late' } }, ms: 1 })
        const verdict = await running

        expect(verdict.block).toContain('(A) message A (late)')
        expect([...old.blocked]).toEqual(['A'])
        expect(next.blocked.size).toBe(0)
        expect(next.escaped.size).toBe(0)
    })
})
