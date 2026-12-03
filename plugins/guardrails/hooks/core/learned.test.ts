import { describe, expect, test } from 'claude-code/testing'
import type { Rule, RuleContext } from './types.ts'
import { codeView, examplesFor, exemptBy, hasLearned, keyOf, snapshotOf, stageOf, subjectOf, viewFor, withEntry, EMPTY_LAYER } from './learned.ts'
import type { Layer, LearnedEntry } from './learned.ts'

// The pure learned layer: keys, the per-rule view, the merged snapshot, exceptions, examples and stages.
// Pinned: newest-first order, base patterns never recording, g/y flags ignored, clamping, shipped
// entries winning over local ones, and withEntry leaving its input alone.

const learn = {
    about: 'x',
    facets: { done: { direction: 'widen', about: 'y' } },
    thresholds: { gap: { base: 3, min: 2, max: 5, direction: 'suppress' } },
    exceptions: true,
    examples: true,
} as const

const rule = { id: 'r1', point: 'stop', action: 'block', detect: () => undefined, learn } as unknown as Rule
const other = { id: 'r2', point: 'stop', action: 'block', detect: () => undefined, learn } as unknown as Rule

const ctx = (partial: Partial<RuleContext>): RuleContext => ({
    point: 'stop',
    nowMs: 0,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries: [] },
    ...partial,
})

const entry = (partial: Partial<LearnedEntry> & Pick<LearnedEntry, 'id' | 'kind'>): LearnedEntry => ({
    rule: 'r1',
    reason: 'generic reason',
    appliedMs: 0,
    ...partial,
})

const snap = (entries: readonly LearnedEntry[], stages: Layer['stages'] = {}) => ({ layer: { version: 1 as const, entries, stages } })

describe('keyOf', () => {
    test('keys combine rule, kind, facet and the kind-specific part', () => {
        expect(keyOf(entry({ id: 't', kind: 'threshold', facet: 'gap', value: 0 }))).toBe('r1|threshold|gap|0')
        expect(keyOf(entry({ id: 't', kind: 'threshold', facet: 'gap' }))).toBe('r1|threshold|gap|undefined')
        expect(keyOf(entry({ id: 'v', kind: 'vocab', facet: 'done', pattern: 'fin' }))).toBe('r1|vocab|done|fin')
        expect(keyOf(entry({ id: 'e', kind: 'example', example: { text: 'ok', fire: true } }))).toBe('r1|example||fire:ok')
    })

    test('a threshold of 0 and a missing value have different keys', () => {
        expect(keyOf(entry({ id: 'a', kind: 'threshold', facet: 'gap', value: 0 }))).not.toBe(keyOf(entry({ id: 'b', kind: 'threshold', facet: 'gap' })))
    })

    test('an example without its example part is keyed as a pass with empty text', () => {
        expect(keyOf(entry({ id: 'e', kind: 'example' }))).toBe('r1|example||pass:')
    })
})

describe('viewFor vocab', () => {
    const view = viewFor(snap([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'finished' })]), rule)

    test('a base match answers without recording a learned id', () => {
        const fresh = viewFor(snap([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'finished' })]), rule)
        expect(fresh.test('done', /complete/, 'all complete')).toBe(true)
        expect(fresh.used()).toEqual([])
    })

    test('a learned match is recorded in used()', () => {
        const fresh = viewFor(snap([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'finished' })]), rule)
        expect(fresh.test('done', /complete/, 'Finished now')).toBe(true)
        expect(fresh.used()).toEqual(['v1'])
    })

    test('no base and no learned hit is false', () => {
        expect(view.test('done', undefined, 'nothing')).toBe(false)
    })

    test('match returns the matched substring from the learned pattern', () => {
        expect(view.match('done', undefined, 'it is FINISHED')).toBe('FINISHED')
    })

    test('a base pattern with g or y gives the same answer on every call', () => {
        const v = viewFor(snap([]), rule)
        expect(v.test('done', /x/g, 'x')).toBe(true)
        expect(v.test('done', /x/g, 'x')).toBe(true)
        expect(v.test('done', /x/y, 'x')).toBe(true)
        expect(v.test('done', /x/y, 'x')).toBe(true)
    })

    test('strip replaces each match of a newer entry first, then the older one', () => {
        const v = viewFor(snap([
            entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'a+' }),
            entry({ id: 'v2', kind: 'vocab', facet: 'done', pattern: 'b' }),
        ]), rule)
        expect(v.strip('done', 'aa x b a')).toBe('  x    ')
        expect(v.used()).toEqual(['v2', 'v1'])
    })

    test('entries for an undeclared facet or another rule do not change the view', () => {
        const v = viewFor(snap([
            entry({ id: 'v1', kind: 'vocab', facet: 'other', pattern: 'finished' }),
            entry({ id: 'v2', kind: 'vocab', facet: 'done', pattern: 'finished', rule: 'r2' }),
        ]), rule)
        expect(v.test('done', undefined, 'finished')).toBe(false)
        expect(v.used()).toEqual([])
    })

    test('a pattern that does not compile never matches and does not throw', () => {
        const v = viewFor(snap([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: '(' })]), rule)
        expect(v.test('done', undefined, '(')).toBe(false)
    })

    test('used() of one view does not leak into another', () => {
        const entries = [entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'finished' })]
        viewFor(snap(entries), rule).test('done', undefined, 'finished')
        expect(viewFor(snap(entries), rule).used()).toEqual([])
    })

    test('codeView uses the base only and records nothing', () => {
        const v = codeView()
        expect(v.test('done', /a/, 'a')).toBe(true)
        expect(v.test('done', undefined, 'a')).toBe(false)
        expect(v.strip('done', 'abc')).toBe('abc')
        expect(v.threshold('gap', 3)).toBe(3)
        expect(v.used()).toEqual([])
    })
})

describe('viewFor threshold', () => {
    test('the newest entry of the name wins, clamped to the spec bounds', () => {
        const v = viewFor(snap([
            entry({ id: 't1', kind: 'threshold', facet: 'gap', value: 4 }),
            entry({ id: 't2', kind: 'threshold', facet: 'gap', value: 9 }),
        ]), rule)
        expect(v.threshold('gap', 3)).toBe(5)
        expect(v.used()).toEqual(['t2'])
    })

    test('a value below the minimum is clamped up, not dropped', () => {
        const v = viewFor(snap([entry({ id: 't1', kind: 'threshold', facet: 'gap', value: 1 })]), rule)
        expect(v.threshold('gap', 3)).toBe(2)
    })

    test('no entry gives the base, and other names or rules are ignored', () => {
        const v = viewFor(snap([
            entry({ id: 't1', kind: 'threshold', facet: 'other', value: 4 }),
            entry({ id: 't2', kind: 'threshold', facet: 'gap', value: 4, rule: 'r2' }),
        ]), rule)
        expect(v.threshold('gap', 3)).toBe(3)
        expect(v.used()).toEqual([])
    })
})

describe('snapshotOf', () => {
    const shipped: Layer = {
        version: 1,
        entries: [entry({ id: 'shipped', kind: 'vocab', facet: 'done', pattern: 'ship' })],
        stages: { a: 'candidate' },
    }

    test('an absent or malformed local layer gives the shipped entries and stages', () => {
        expect(snapshotOf(undefined, shipped).layer.entries).toEqual(shipped.entries)
        expect(snapshotOf(null as unknown as Layer, shipped).layer.entries).toEqual(shipped.entries)
        expect(snapshotOf({ entries: 'x' } as unknown as Layer, shipped).layer.entries).toEqual(shipped.entries)
    })

    test('a local entry with a shipped id or key is dropped, and invalid ones too', () => {
        const local: Layer = {
            version: 1,
            entries: [
                entry({ id: 'shipped', kind: 'vocab', facet: 'done', pattern: 'other' }),
                entry({ id: 'dup', kind: 'vocab', facet: 'done', pattern: 'ship' }),
                entry({ id: 'bad', kind: 'vocab', facet: 'done', pattern: '(' }),
                entry({ id: 'frac', kind: 'threshold', facet: 'gap', value: 1.5 }),
                entry({ id: 'ok', kind: 'vocab', facet: 'done', pattern: 'fine' }),
            ],
            stages: {},
        }
        expect(snapshotOf(local, shipped).layer.entries.map(e => e.id)).toEqual(['shipped', 'ok'])
    })

    test('stages merge with local winning, and invalid local values never hide a shipped one', () => {
        expect(snapshotOf({ version: 1, entries: [], stages: { a: 'blocking', b: 'off' } as never }, shipped).layer.stages)
            .toEqual({ a: 'blocking' })
    })
})

describe('withEntry and hasLearned', () => {
    test('withEntry returns a new snapshot and leaves the input alone', () => {
        const entries = Object.freeze([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'a' })])
        const before = snap(entries)
        const after = withEntry(before, entry({ id: 'v2', kind: 'vocab', facet: 'done', pattern: 'b' }))
        expect(before.layer.entries.length).toBe(1)
        expect(after.layer.entries.length).toBe(2)
        expect(after.layer.entries[1].id).toBe('v2')
    })

    test('hasLearned looks for an entry of that rule id', () => {
        const s = snap([entry({ id: 'v1', kind: 'vocab', facet: 'done', pattern: 'a' })])
        expect(hasLearned(s, 'r1')).toBe(true)
        expect(hasLearned(s, 'r2')).toBe(false)
        expect(hasLearned(snapshotOf(undefined, EMPTY_LAYER), 'r1')).toBe(false)
    })
})

describe('subjectOf and exemptBy', () => {
    test('subjectOf takes the defined text of each point', () => {
        expect(subjectOf(ctx({ point: 'tool', pending: { tool: 'Bash', description: 'd', command: 'c', startMs: 0 } }))).toBe('d\nc')
        expect(subjectOf(ctx({ point: 'idle' }))).toBe('')
        expect(subjectOf(ctx({ point: 'stop' }))).toBe('')
        expect(subjectOf(ctx({ point: 'prompt', promptText: 'p' }))).toBe('p')
    })

    test('exemptBy returns the newest matching exception id', () => {
        const s = snap([
            entry({ id: 'e1', kind: 'exception', pattern: 'later' }),
            entry({ id: 'e2', kind: 'exception', pattern: 'later|soon' }),
        ])
        expect(exemptBy(s, rule, ctx({ finalText: 'do it later' }))).toBe('e2')
    })

    test('a rule without learn.exceptions is never exempted', () => {
        const s = snap([entry({ id: 'e1', kind: 'exception', pattern: 'later' })])
        expect(exemptBy(s, other, ctx({ finalText: 'later' }))).toBe(undefined)
        expect(exemptBy(s, { id: 'r1', point: 'stop', action: 'block', detect: () => undefined } as Rule, ctx({ finalText: 'later' }))).toBe(undefined)
    })
})

describe('examplesFor', () => {
    test('examples are newest first, quoted, and flattened', () => {
        const s = snap([
            entry({ id: 'p1', kind: 'example', example: { text: 'line1\nline2', fire: false } }),
            entry({ id: 'f1', kind: 'example', example: { text: 'a "q"', fire: true } }),
        ])
        expect(examplesFor(s, rule)).toBe(' Examples that should fire: "a \'q\'". Examples that should not fire: "line1 line2".')
    })

    test('at most three examples per polarity, the newest three', () => {
        const s = snap([1, 2, 3, 4].map(n => entry({ id: `f${n}`, kind: 'example', example: { text: `f${n}`, fire: true } })))
        expect(examplesFor(s, rule)).toBe(' Examples that should fire: "f4"; "f3"; "f2".')
    })

    test('no examples, or a rule without learn.examples, gives an empty string', () => {
        expect(examplesFor(snap([]), rule)).toBe('')
        expect(examplesFor(snap([entry({ id: 'f1', kind: 'example', example: { text: 'a', fire: true } })]), other)).toBe('')
    })
})

describe('stageOf', () => {
    test('an unmanaged rule is always blocking', () => {
        expect(stageOf(snap([]), rule)).toBe('blocking')
    })

    test('a managed rule is a candidate until the layer marks it blocking', () => {
        const managed = { ...rule, managed: true } as unknown as Rule
        expect(stageOf(snap([]), managed)).toBe('candidate')
        expect(stageOf(snap([], { r1: 'candidate' }), managed)).toBe('candidate')
        expect(stageOf(snap([], { r1: 'blocking' }), managed)).toBe('blocking')
    })
})
