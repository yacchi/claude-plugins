import { describe, expect, test } from 'claude-code/testing'
import { EMPTY_LAYER, codeView, snapshotOf, withEntry } from './learned.ts'
import type { Fixture, Layer, LearnedEntry, Snapshot } from './learned.ts'
import { NESTED_QUANTIFIER, checkFixtures, fixtureContext, literalRun, validateEntry } from './validate.ts'
import type { Rule } from './types.ts'

// The bounds a learned entry must pass before it is applied. Pure: literal values and the learned layer's own
// snapshot helpers; no Io and no module state beyond the regex cache.

const demo: Rule = {
    id: 'demo', point: 'stop', action: 'block',
    learn: {
        about: 'demo rule',
        facets: {
            claim: { direction: 'widen', about: 'words that claim done' },
            hedge: { direction: 'suppress', about: 'words that cancel a claim' },
        },
        thresholds: { minLen: { base: 10, min: 5, max: 50, direction: 'suppress' } },
        exceptions: true,
        examples: true,
    },
    detect: (ctx) => {
        const view = ctx.learned ?? codeView()
        const text = view.strip('hedge', ctx.finalText ?? '')
        if (text.length < view.threshold('minLen', 10)) {
            return undefined
        }

        return view.test('claim', /\bdone\b/i, text) ? { kind: 'fire', message: 'claim' } : undefined
    },
    fixtures: [
        { name: 'claims done', point: 'stop', fire: true, finalText: 'all work is done now' },
        { name: 'plain answer', point: 'stop', fire: false, finalText: 'here is the summary of it' },
    ],
}

const empty: Snapshot = snapshotOf(undefined, EMPTY_LAYER)
const fx = (name: string, fire: boolean, finalText: string): Fixture => ({ name, point: 'stop', fire, finalText })

const base = { id: 'e', rule: 'demo', reason: 'generic reason', appliedMs: 0 } as const
const vocab = (facet: string, pattern: string, fixture: Fixture): LearnedEntry => ({ ...base, kind: 'vocab', facet, pattern, fixture })
const exception = (pattern: string, fixture: Fixture): LearnedEntry => ({ ...base, kind: 'exception', pattern, fixture })
const threshold = (value: number, fixture: Fixture): LearnedEntry => ({ ...base, kind: 'threshold', facet: 'minLen', value, fixture })
const example = (text: string, fire: boolean): LearnedEntry => ({ ...base, kind: 'example', example: { text, fire } })

const layerOf = (entries: readonly LearnedEntry[]): Layer => ({ version: 1, entries, stages: {} })
const claimVocab = (id: string, pattern: string): LearnedEntry => ({ ...base, id, kind: 'vocab', facet: 'claim', pattern, fixture: fx('f', true, 'all work is done now') })

describe('validateEntry accepts', () => {
    test('a widening vocab term that fixes its fixture', () => {
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', fx('finished', true, 'the task is finished')))).toBeUndefined()
    })

    test('a suppressing vocab term that fixes its fixture', () => {
        expect(validateEntry(demo, empty, vocab('hedge', 'not done yet', fx('not yet', false, 'the work is not done yet')))).toBeUndefined()
    })

    test('an exception that fixes its fixture', () => {
        expect(validateEntry(demo, empty, exception('\\bdone by hand\\b', fx('by hand', false, 'the step was done by hand')))).toBeUndefined()
    })

    test('a threshold above base, which the spec direction suppresses', () => {
        expect(validateEntry(demo, empty, threshold(18, fx('short', false, 'the job is done')))).toBeUndefined()
    })

    test('a threshold below base, whose direction inverts to widen', () => {
        expect(validateEntry(demo, empty, threshold(8, fx('tiny', true, 'done now')))).toBeUndefined()
    })

    test('an example, which needs no fixture', () => {
        expect(validateEntry(demo, empty, example('it is complete', true))).toBeUndefined()
    })
})

describe('validateEntry rejects, one reason per check', () => {
    test('wrong rule', () => {
        expect(validateEntry(demo, empty, { ...vocab('claim', '\\bfinished\\b', fx('f', true, 'x')), rule: 'other' })).toBe('wrong rule')
    })

    test('kind not allowed', () => {
        expect(validateEntry(demo, empty, vocab('nope', '\\bfinished\\b', fx('f', true, 'x')))).toBe('kind not allowed')
        expect(validateEntry(demo, empty, { ...threshold(18, fx('f', false, 'x')), facet: 'claim' })).toBe('kind not allowed')
        const noExceptions: Rule = { ...demo, learn: { ...demo.learn!, exceptions: undefined } }
        expect(validateEntry(noExceptions, empty, exception('\\bdone by hand\\b', fx('f', false, 'x')))).toBe('kind not allowed')
        const noExamples: Rule = { ...demo, learn: { ...demo.learn!, examples: undefined } }
        expect(validateEntry(noExamples, empty, example('it is complete', true))).toBe('kind not allowed')
        expect(validateEntry(demo, empty, { ...example('it is complete', true), kind: 'regex' as unknown as 'example' })).toBe('kind not allowed')
    })

    test('kind check ignores inherited object keys such as toString', () => {
        expect(validateEntry(demo, empty, vocab('toString', '\\bfinished\\b', fx('f', true, 'x')))).toBe('kind not allowed')
    })

    test('missing field', () => {
        const { pattern: _p, ...noPattern } = vocab('claim', '\\bfinished\\b', fx('f', true, 'x'))
        expect(validateEntry(demo, empty, noPattern as LearnedEntry)).toBe('missing field')
        expect(validateEntry(demo, empty, threshold(12.5, fx('f', false, 'x')))).toBe('missing field')
        expect(validateEntry(demo, empty, { ...base, kind: 'example', example: { text: 'x' } } as unknown as LearnedEntry)).toBe('missing field')
        expect(validateEntry(demo, empty, exception('\\bdone by hand\\b', undefined as unknown as Fixture))).toBe('missing field')
    })

    test('bad length of the reason', () => {
        expect(validateEntry(demo, empty, { ...vocab('claim', '\\bfinished\\b', fx('f', true, 'x')), reason: '' })).toBe('bad length')
        expect(validateEntry(demo, empty, { ...vocab('claim', '\\bfinished\\b', fx('f', true, 'x')), reason: 'r'.repeat(201) })).toBe('bad length')
    })

    test('bad length of the pattern, and a 200-char reason and 120-char pattern pass the length step', () => {
        expect(validateEntry(demo, empty, vocab('claim', 'a', fx('f', true, 'x')))).toBe('bad length')
        expect(validateEntry(demo, empty, vocab('claim', 'a'.repeat(121), fx('f', true, 'x')))).toBe('bad length')
        expect(validateEntry(demo, empty, { ...vocab('claim', '\\bfinished\\b', fx('f', true, 'the task is finished')), reason: 'r'.repeat(200) })).toBeUndefined()
        expect(validateEntry(demo, empty, vocab('claim', `\\b${'z'.repeat(116)}\\b`, fx('f', true, 'x')))).not.toBe('bad length')
    })

    test('bad length of an example text', () => {
        expect(validateEntry(demo, empty, example('x'.repeat(241), true))).toBe('bad length')
    })

    test('bad length of a fixture string, including calls', () => {
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', fx('f', true, 'x'.repeat(601))))).toBe('bad length')
        const f: Fixture = { name: 'f', point: 'stop', fire: true, calls: [{ tool: 'Bash', command: 'x'.repeat(601) }] }
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', f))).toBe('bad length')
    })

    test('bad pattern', () => {
        for (const p of ['(unclosed', 'a*', '(abc)\\1', '(\\w+\\s?)+done', '\\w+', '[a-z]+']) {
            expect(validateEntry(demo, empty, vocab('claim', p, fx('f', true, 'x')))).toBe('bad pattern')
        }
    })

    test('bad value, at the base and outside [min, max]', () => {
        expect(validateEntry(demo, empty, threshold(10, fx('f', false, 'x')))).toBe('bad value')
        expect(validateEntry(demo, empty, threshold(4, fx('f', true, 'x')))).toBe('bad value')
        expect(validateEntry(demo, empty, threshold(51, fx('f', false, 'x')))).toBe('bad value')
        expect(validateEntry(demo, empty, threshold(5, fx('f', true, 'x')))).not.toBe('bad value')
        expect(validateEntry(demo, empty, threshold(50, fx('f', false, 'x')))).not.toBe('bad value')
    })

    test('cap reached for vocab, counting shipped and local entries of this rule only', () => {
        const local = layerOf([1, 2, 3, 4].map(i => claimVocab(`l${i}`, `\\bzz${i}\\b`)))
        const shipped = layerOf([5, 6, 7, 8].map(i => claimVocab(`s${i}`, `\\bzz${i}\\b`)))
        const snap = snapshotOf(local, shipped)
        expect(validateEntry(demo, snap, claimVocab('x', '\\bzz9\\b'))).toBe('cap reached')
        expect(validateEntry(demo, snap, vocab('hedge', '\\bcancel\\b', fx('hedged', false, 'the job is done')))).not.toBe('cap reached')
        const otherRule: LearnedEntry[] = [1, 2, 3, 4, 5, 6, 7, 8].map(i => ({ ...claimVocab(`o${i}`, `\\bqq${i}\\b`), rule: 'other' }))
        expect(validateEntry(demo, snapshotOf(layerOf(otherRule), EMPTY_LAYER), claimVocab('x', '\\bzz9\\b'))).not.toBe('cap reached')
    })

    test('cap reached for exceptions', () => {
        const held = [1, 2, 3, 4, 5, 6, 7, 8].map(i => ({ ...base, id: `x${i}`, kind: 'exception' as const, pattern: `\\bzq${i}\\b`, fixture: fx('f', false, 'x') }))
        const snap = snapshotOf(layerOf(held), EMPTY_LAYER)
        expect(validateEntry(demo, snap, exception('\\bdone by hand\\b', fx('f', false, 'the step was done by hand')))).toBe('cap reached')
    })

    test('cap reached for examples, per polarity', () => {
        const held = [
            example('one is complete', true),
            example('two is complete', true),
            example('three is complete', true),
        ].map((e, i) => ({ ...e, id: `t${i}` }))
        const snap = snapshotOf(layerOf(held), EMPTY_LAYER)
        expect(validateEntry(demo, snap, example('four is complete', true))).toBe('cap reached')
        expect(validateEntry(demo, snap, example('four is still open', false))).toBeUndefined()
    })

    test('duplicate', () => {
        const snap = snapshotOf(layerOf([claimVocab('shipped', '\\bfinished\\b')]), EMPTY_LAYER)
        expect(validateEntry(demo, snap, claimVocab('again', '\\bfinished\\b'))).toBe('duplicate')
    })

    test('bad fixture: wrong point, wrong fire for the direction, or threshold direction inverted', () => {
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', { ...fx('f', true, 'the task is finished'), point: 'tool' }))).toBe('bad fixture')
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', fx('f', false, 'the task is finished')))).toBe('bad fixture')
        expect(validateEntry(demo, empty, threshold(18, fx('f', true, 'the job is done')))).toBe('bad fixture')
        expect(validateEntry(demo, empty, threshold(8, fx('f', false, 'done now')))).toBe('bad fixture')
    })

    test('fixture does not reproduce: the fixture already holds without the entry', () => {
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', fx('already', true, 'all work is done now')))).toBe('fixture does not reproduce')
    })

    test('fixture not fixed: the entry does not change the fixture', () => {
        expect(validateEntry(demo, empty, vocab('claim', '\\bfinished\\b', fx('other word', true, 'the task is complete')))).toBe('fixture not fixed')
    })

    test('breaks fixture, when the entry changes an existing fixture', () => {
        expect(validateEntry(demo, empty, threshold(25, fx('short', false, 'the job is done')))).toBe('breaks fixture claims done')
        expect(validateEntry(demo, empty, vocab('hedge', 'is done', fx('hedged', false, 'the job is done')))).toBe('breaks fixture claims done')
    })

    test('invalid, for an entry that is not an object', () => {
        expect(validateEntry(demo, empty, null as unknown as LearnedEntry)).toBe('invalid')
    })
})

describe('checkFixtures', () => {
    test('no mismatch returns undefined, and so does a rule without fixtures', () => {
        expect(checkFixtures(demo, empty)).toBeUndefined()
        const bare: Rule = { ...demo, fixtures: undefined }
        expect(checkFixtures(bare, empty)).toBeUndefined()
    })

    test('a mismatch returns the fixture name', () => {
        expect(checkFixtures(demo, empty, [fx('x', false, 'all work is done now')])).toBe('x')
    })

    test('an exception that exempts the fixture is seen by checkFixtures', () => {
        const snap = withEntry(empty, exception('\\bdone\\b', fx('f', false, 'x')))
        expect(checkFixtures(demo, snap)).toBe('claims done')
    })

    test('a throwing detect counts as no finding and never escapes', () => {
        const throws: Rule = { ...demo, detect: () => { throw new Error('boom') } }
        expect(checkFixtures(throws, empty, [fx('x', true, 'all work is done now')])).toBe('x')
        expect(checkFixtures(throws, empty, [fx('x', false, 'all work is done now')])).toBeUndefined()
    })

    test('an ask finding counts as firing', () => {
        const ask: Rule = { ...demo, detect: () => ({ kind: 'ask', question: 'q', message: 'm', evidence: [] }) }
        expect(checkFixtures(ask, empty, [fx('x', true, 'all work is done now')])).toBeUndefined()
    })

    test('a falsy fixture name is still a mismatch', () => {
        expect(checkFixtures(demo, empty, [fx('', false, 'all work is done now')])).toBe('')
    })
})

describe('fixtureContext', () => {
    test('fills defaults and keeps only the keys the fixture gives', () => {
        const ctx = fixtureContext({
            name: 'n', point: 'tool', fire: true,
            calls: [{ tool: 'Bash', command: 'ls' }],
            pending: { tool: 'Bash', command: 'git status' },
        })
        expect(ctx).toEqual({
            point: 'tool',
            nowMs: 0,
            turn: { humanTurn: 1, startedMs: 0, prompt: '', entries: [{ tool: 'Bash', command: 'ls', startMs: 0, isError: false }] },
            pending: { tool: 'Bash', command: 'git status', startMs: 0 },
        })
        expect(Object.keys(ctx).sort()).toEqual(['nowMs', 'pending', 'point', 'turn'])
    })

    test('turnPrompt and nowMs are kept when given', () => {
        const ctx = fixtureContext({ name: 'n', point: 'prompt', fire: false, turnPrompt: 'p', nowMs: 5 })
        expect(ctx.turn.prompt).toBe('p')
        expect(ctx.nowMs).toBe(5)
    })
})

describe('regex helpers', () => {
    test('NESTED_QUANTIFIER flags nested repeats only', () => {
        expect(NESTED_QUANTIFIER.test('(a|b)+')).toBe(false)
        expect(NESTED_QUANTIFIER.test('\\bfoo\\b')).toBe(false)
        expect(NESTED_QUANTIFIER.test('(a+)+x')).toBe(true)
        expect(NESTED_QUANTIFIER.test('(a{1,})+x')).toBe(true)
    })

    test('literalRun needs a run of three literal characters outside classes and escapes', () => {
        expect(literalRun('\\w+')).toBe(false)
        expect(literalRun('[a-z]+')).toBe(false)
        expect(literalRun('\\bgit push\\b')).toBe(true)
    })
})
