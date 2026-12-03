import { describe, expect, test } from 'claude-code/testing'
import { defineRule } from './defined.ts'
import { EMPTY_LAYER, codeView, snapshotOf, viewFor } from './learned.ts'
import type { Fixture, LearnedEntry } from './learned.ts'
import type { RuleContext } from './types.ts'
import { ASSERTION_EVIDENCE, RESTATE_NEGATION, assertionEvidence, restateNegation } from '../rules/candidates.ts'

// The data-defined rules: a RuleDef becomes a Rule whose detect reads the turn and the final message through
// windows, runs its checks in a fixed order, and fails open. Each case runs with code only, with no learned
// layer, and with a learned view, because a learned entry must never change a shipped fixture's answer.

const ctxOf = (f: Fixture): RuleContext => ({
    point: f.point,
    nowMs: f.nowMs ?? 0,
    turn: {
        humanTurn: 1,
        startedMs: 0,
        prompt: f.turnPrompt ?? '',
        entries: (f.calls ?? []).map(c => ({ ...c, startMs: c.startMs ?? 0, isError: c.isError ?? false })),
    },
    ...(f.finalText === undefined ? {} : { finalText: f.finalText }),
    ...(f.promptText === undefined ? {} : { promptText: f.promptText }),
    ...(f.replyIndex === undefined ? {} : { replyIndex: f.replyIndex }),
})

const learnedEntry = (id: string, rule: string, facet: string, pattern: string): LearnedEntry => ({
    id, rule, kind: 'vocab', facet, pattern, reason: 'generic reason', appliedMs: 0,
})

const snap = snapshotOf({
    version: 1,
    stages: {},
    entries: [
        learnedEntry('Lw1', 'assertion-evidence', 'assertion', '削除済み'),
        learnedEntry('Ls1', 'assertion-evidence', 'hedged', '要確認'),
        learnedEntry('Lw2', 'restate-negation', 'negation', '間違って'),
        learnedEntry('Ls2', 'restate-negation', 'restated', '認識違い'),
    ],
}, EMPTY_LAYER)

const cases = [
    { rule: assertionEvidence, fixtures: ASSERTION_EVIDENCE.fixtures },
    { rule: restateNegation, fixtures: RESTATE_NEGATION.fixtures },
]

describe('shipped candidate fixtures', () => {
    for (const { rule, fixtures } of cases) {
        for (const f of fixtures) {
            test(`${rule.id}: ${f.name}`, () => {
                const ctx = ctxOf(f)
                expect(rule.detect({ ...ctx, learned: codeView() }) !== undefined).toBe(f.fire)
                expect(rule.detect(ctx) !== undefined).toBe(f.fire)
                expect(rule.detect({ ...ctx, learned: viewFor(snap, rule) }) !== undefined).toBe(f.fire)
            })
        }
    }
})

describe('assertion-evidence', () => {
    const ask = {
        kind: 'ask',
        question: ASSERTION_EVIDENCE.ask?.question,
        message: ASSERTION_EVIDENCE.message,
        evidence: [],
    }
    const stop = (finalText: string, calls?: Fixture['calls']): RuleContext => ctxOf({ name: 'x', point: 'stop', fire: false, finalText, calls })

    test('an unchecked absence claim asks', () => {
        expect(assertionEvidence.detect(stop(`The helper doesn't exist.`))).toEqual(ask)
    })

    test('an mcp call counts as checking', () => {
        expect(assertionEvidence.detect(stop(`The helper doesn't exist.`, [{ tool: 'mcp__x__query' }]))).toBeUndefined()
    })

    test('an edit does not count as checking', () => {
        const edit = [{ tool: 'Write', filePath: '/w/repo/src/app.ts' }]
        expect(assertionEvidence.detect(stop(`The helper doesn't exist.`, edit))).toEqual(ask)
    })

    test('the match is case-insensitive and fires on every identical call', () => {
        const ctx = stop('NOT IMPLEMENTED yet.')
        expect(assertionEvidence.detect(ctx)?.kind).toBe('ask')
        expect(assertionEvidence.detect(ctx)?.kind).toBe('ask')
    })

    test('only the last 2000 characters of the final message are read', () => {
        expect(assertionEvidence.detect(stop('The helper is not implemented.' + 'a'.repeat(2000)))).toBeUndefined()
        expect(assertionEvidence.detect(stop('a'.repeat(3000) + 'The helper is not implemented.'))).toEqual(ask)
    })

    test('a learned phrase fires, and the learned view records its id', () => {
        const view = viewFor(snap, assertionEvidence)
        expect(assertionEvidence.detect({ ...stop('その関数は削除済みです。'), learned: view })?.kind).toBe('ask')
        expect(view.used()).toEqual(['Lw1'])
        expect(assertionEvidence.detect({ ...stop('その関数は削除済みです。'), learned: codeView() })).toBeUndefined()
    })

    test('a learned hedge cancels, and the learned view records its id', () => {
        const text = 'The helper is not implemented anywhere in src. 要確認'
        const view = viewFor(snap, assertionEvidence)
        expect(assertionEvidence.detect({ ...stop(text), learned: view })).toBeUndefined()
        expect(view.used()).toEqual(['Ls1'])
        expect(assertionEvidence.detect({ ...stop(text), learned: codeView() })?.kind).toBe('ask')
    })
})

describe('restate-negation', () => {
    const turn = (turnPrompt: string, finalText: string, replyIndex?: number): RuleContext =>
        ctxOf({ name: 'x', point: 'stop', fire: false, turnPrompt, finalText, replyIndex })

    test('a rejected reply asks with the prompts evidence', () => {
        expect(restateNegation.detect(turn('違います。設定ファイルの方', '修正しました。'))).toEqual({
            kind: 'ask',
            question: RESTATE_NEGATION.ask?.question,
            message: RESTATE_NEGATION.message,
            evidence: ['prompts'],
        })
    })

    test('a missing reply index counts as the first reply', () => {
        expect(restateNegation.detect(turn('違います', '修正しました。', 1))?.kind).toBe('ask')
        expect(restateNegation.detect(turn('違います', '修正しました。', 2))).toBeUndefined()
    })

    test('only the head of the human prompt is read for the rejection', () => {
        expect(restateNegation.detect(turn('a'.repeat(200) + '違います', '修正しました。'))).toBeUndefined()
        expect(restateNegation.detect(turn('a'.repeat(190) + '違います', '修正しました。'))?.kind).toBe('ask')
    })

    test('the restatement counts only in the head of the final message', () => {
        expect(restateNegation.detect(turn('違います', 'a'.repeat(300) + '前提を取り違えていました。'))?.kind).toBe('ask')
        expect(restateNegation.detect(turn('違います', '前提を取り違えていました。' + 'a'.repeat(300)))).toBeUndefined()
    })

    test('the prompt text field is never read', () => {
        expect(restateNegation.detect({ ...turn('テストも追加して', 'テストを追加しました。'), promptText: '違います' })).toBeUndefined()
    })

    test('a learned rejection phrase fires, and a learned restatement cancels', () => {
        const view = viewFor(snap, restateNegation)
        expect(restateNegation.detect({ ...turn('間違ってます', '修正しました。'), learned: view })?.kind).toBe('ask')
        expect(view.used()).toEqual(['Lw2'])

        const restated = viewFor(snap, restateNegation)
        expect(restateNegation.detect({ ...turn('違います', '認識違いでした。修正しました。'), learned: restated })).toBeUndefined()
        expect(restated.used()).toEqual(['Ls2'])
    })
})

describe('defineRule', () => {
    const vocab = {
        hit: { pattern: 'boom', direction: 'widen' as const, about: 'the hit' },
        probe: { pattern: '^Bash ls\\b', direction: 'suppress' as const, about: 'a probe' },
        edit: { pattern: '^Edit /w/', direction: 'suppress' as const, about: 'an edit' },
    }
    const fire = { name: 'boom', point: 'stop' as const, fire: true, finalText: 'boom' }
    const turnWith = (calls: Fixture['calls']): RuleContext => ctxOf({ ...fire, calls })

    test('a plain fire finding has the message and no ask', () => {
        const rule = defineRule({ id: 'x', about: 'about', vocab, final: { facet: 'hit', window: 'tail', chars: 100 }, message: 'm', fixtures: [] })
        expect(rule.detect(ctxOf(fire))).toEqual({ kind: 'fire', message: 'm' })
        expect(rule.id).toBe('x')
        expect(rule.point).toBe('stop')
        expect(rule.action).toBe('block')
        expect(rule.managed).toBe(true)
        expect(rule.learn?.exceptions).toBe(true)
        expect(rule.learn?.examples).toBeUndefined()
        expect(rule.learn?.facets?.hit).toEqual({ direction: 'widen', about: 'the hit' })
    })

    test('a call matching the cancelling facet cancels, with the command preferred over the file path', () => {
        const rule = defineRule({ id: 'x', about: 'about', vocab, final: { facet: 'hit', window: 'tail', chars: 100 }, unlessCall: 'probe', message: 'm', fixtures: [] })
        expect(rule.detect(turnWith([{ tool: 'Bash', command: 'ls src' }]))).toBeUndefined()
        expect(rule.detect(turnWith([{ tool: 'Bash', command: 'cat a', filePath: 'ls' }]))?.kind).toBe('fire')
    })

    test('a file path stands in for a missing command', () => {
        const rule = defineRule({ id: 'x', about: 'about', vocab, final: { facet: 'hit', window: 'tail', chars: 100 }, unlessCall: 'edit', message: 'm', fixtures: [] })
        expect(rule.detect(turnWith([{ tool: 'Edit', filePath: '/w/repo/src/app.ts' }]))).toBeUndefined()
        expect(rule.detect(turnWith([{ tool: 'Edit' }]))?.kind).toBe('fire')
    })

    test('a def with an ask sets examples and returns an ask finding', () => {
        const rule = defineRule({ id: 'x', about: 'about', vocab, final: { facet: 'hit', window: 'tail', chars: 100 }, ask: { question: 'q?', evidence: [] }, message: 'm', fixtures: [] })
        expect(rule.learn?.examples).toBe(true)
        expect(rule.detect(ctxOf(fire))).toEqual({ kind: 'ask', question: 'q?', message: 'm', evidence: [] })
    })

    test('a malformed context is no finding and does not throw', () => {
        expect(restateNegation.detect({ point: 'stop', nowMs: 0 } as unknown as RuleContext)).toBeUndefined()
        expect(assertionEvidence.detect({ point: 'stop', nowMs: 0 } as unknown as RuleContext)).toBeUndefined()
    })
})
