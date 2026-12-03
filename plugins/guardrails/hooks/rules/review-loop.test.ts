import { describe, expect, test } from 'claude-code/testing'
import type { Fixture, LearnedView } from '../core/learned.ts'
import type { Entry } from '../core/ledger.ts'
import type { RuleContext } from '../core/types.ts'
import { reviewLoop } from './review-loop.ts'

// The review-round cap: a main-loop review loop ran to round 25 in one human turn. Rounds are
// counted from the recorded calls, so parallel reviewers share a round and only a change opens the next one.

const entry = (tool: string, extra: Partial<Entry> = {}): Entry => ({ tool, startMs: 0, ...extra })
const review = (extra: Partial<Entry> = {}) => entry('Agent', { subagentType: 'pr-review:reviewer', description: 'review PR', ...extra })
const edit = () => entry('Edit', { filePath: '/r/a.ts' })
const ctx = (entries: Entry[], pending?: Entry, learned?: LearnedView): RuleContext => ({ point: 'tool', nowMs: 0, turn: { humanTurn: 1, startedMs: 0, prompt: '', entries }, pending, learned })

// A learned view that adds one review-agent word ('audit') and/or overrides max-rounds.
const viewWith = (opts: { audit?: boolean, maxRounds?: number }): LearnedView => ({
    test: (facet, base, text) => (base?.test(text) ?? false) || (opts.audit === true && facet === 'review-agent' && /audit/.test(text)),
    match: () => undefined,
    strip: (_facet, text) => text,
    threshold: (name, base) => (name === 'max-rounds' && opts.maxRounds !== undefined) ? opts.maxRounds : base,
    used: () => [],
})

const FIRE_5 = 'This would be review round 5 in this turn; stop iterating and give the user the open findings by severity and a recommendation (merge, keep open, or one more round).'

describe('review-loop', () => {
    test('fires on the call that would start round 5', () => {
        const entries = [review(), edit(), review(), edit(), review(), edit(), review(), edit()]
        expect(reviewLoop.detect(ctx(entries, review()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('lets a spawn that joins round 4 pass', () => {
        const entries = [review(), edit(), review(), edit(), review(), edit(), review()]
        expect(reviewLoop.detect(ctx(entries, review()))).toBeUndefined()
    })

    test('lets round 4 itself pass', () => {
        const entries = [review(), edit(), review(), edit(), review(), edit()]
        expect(reviewLoop.detect(ctx(entries, review()))).toBeUndefined()
    })

    test('never fires for the first spawn of a turn', () => {
        expect(reviewLoop.detect(ctx([], review()))).toBeUndefined()
        expect(reviewLoop.detect(ctx([edit(), entry('Read')], review()))).toBeUndefined()
    })

    test('counts parallel reviewers with no change between them as one round', () => {
        const entries = [review(), review(), review(), edit(), review(), review(), edit(), review(), edit(), review(), review(), review()]
        expect(reviewLoop.detect(ctx(entries, review()))).toBeUndefined()
        expect(reviewLoop.detect(ctx([...entries, edit()], review()))).toEqual({
            kind: 'fire',
            message: FIRE_5,
        })
    })

    test('counts git commit and git push as changes', () => {
        const commit = () => entry('Bash', { command: 'git commit -m fix' })
        const push = () => entry('Bash', { command: 'git push origin feature/x' })
        const entries = (change: () => Entry) => [review(), change(), review(), change(), review(), change(), review(), change()]
        expect(reviewLoop.detect(ctx(entries(commit), review()))).toEqual({ kind: 'fire', message: FIRE_5 })
        expect(reviewLoop.detect(ctx(entries(push), review()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('does not count other Bash commands as changes', () => {
        const status = entry('Bash', { command: 'git status && pnpm test' })
        const entries = [review(), status, review(), status, review(), status, review(), status]
        expect(reviewLoop.detect(ctx(entries, review()))).toBeUndefined()
    })

    test('counts Write, MultiEdit and NotebookEdit as changes', () => {
        const entries = [review(), entry('Write'), review(), entry('MultiEdit'), review(), entry('NotebookEdit'), review(), entry('Write')]
        expect(reviewLoop.detect(ctx(entries, review()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('fires only for a pending review spawn', () => {
        const entries = [review(), edit(), review(), edit(), review(), edit(), review(), edit()]
        expect(reviewLoop.detect(ctx(entries, entry('Agent', { subagentType: 'Explore', description: 'find callers' })))).toBeUndefined()
        expect(reviewLoop.detect(ctx(entries, entry('Read', { description: 'review' })))).toBeUndefined()
        expect(reviewLoop.detect(ctx(entries, undefined))).toBeUndefined()
    })

    test('counts Task spawns like Agent spawns', () => {
        const task = () => entry('Task', { subagentType: 'code-reviewer' })
        const entries = [task(), edit(), task(), edit(), task(), edit(), task(), edit()]
        expect(reviewLoop.detect(ctx(entries, task()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('matches the joined subagentType and description, and either alone', () => {
        const byDescription = () => entry('Agent', { description: 'レビュー round' })
        const bySubagent = () => entry('Agent', { subagentType: 'critic' })
        const entries = [byDescription(), edit(), bySubagent(), edit(), byDescription(), edit(), bySubagent(), edit()]
        expect(reviewLoop.detect(ctx(entries, byDescription()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('ignores non-review spawns and counts failed reviews', () => {
        const explore = entry('Agent', { subagentType: 'Explore' })
        expect(reviewLoop.detect(ctx([review(), explore, review()], review()))).toBeUndefined()

        const failed = () => review({ isError: true })
        const entries = [failed(), edit(), failed(), edit(), failed(), edit(), failed(), edit()]
        expect(reviewLoop.detect(ctx(entries, failed()))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('reports the round number after a long loop', () => {
        const entries: Entry[] = []
        for (let i = 0; i < 24; i += 1) entries.push(review(), edit())
        const finding = reviewLoop.detect(ctx(entries, review()))
        expect(finding?.kind).toBe('fire')
        expect(finding && 'message' in finding ? finding.message : '').toContain('review round 25')
    })

    test('tolerates entries with missing optional fields', () => {
        const entries = [entry('Bash'), entry('Agent'), review(), edit(), review(), edit(), review(), edit()]
        expect(() => reviewLoop.detect(ctx(entries, entry('Agent')))).not.toThrow()
        expect(reviewLoop.detect(ctx(entries, entry('Agent')))).toBeUndefined()
    })

    test('a learned review-agent term counts past entries and the pending call alike', () => {
        const audit = () => entry('Agent', { description: 'audit pass' })
        const entries = [audit(), edit(), audit(), edit(), audit(), edit(), audit(), edit()]
        expect(reviewLoop.detect(ctx(entries, audit()))).toBeUndefined()
        expect(reviewLoop.detect(ctx(entries, audit(), viewWith({ audit: true })))).toEqual({ kind: 'fire', message: FIRE_5 })
        expect(reviewLoop.detect(ctx(entries, entry('Agent', { description: 'find callers' }), viewWith({ audit: true })))).toBeUndefined()
    })

    test('a learned review-agent term applies to past entries alone', () => {
        const audit = () => entry('Agent', { description: 'audit pass' })
        const entries = [audit(), edit(), audit(), edit(), audit(), edit(), audit(), edit()]
        expect(reviewLoop.detect(ctx(entries, review()))).toBeUndefined()
        expect(reviewLoop.detect(ctx(entries, review(), viewWith({ audit: true })))).toEqual({ kind: 'fire', message: FIRE_5 })
    })

    test('a learned max-rounds of 5 moves the cap and keeps the round count', () => {
        const four = [review(), edit(), review(), edit(), review(), edit(), review(), edit()]
        const five = [...four, review(), edit()]
        const view = viewWith({ maxRounds: 5 })
        expect(reviewLoop.detect(ctx(four, review(), view))).toBeUndefined()
        const finding = reviewLoop.detect(ctx(five, review(), view))
        expect(finding?.kind).toBe('fire')
        expect(finding && 'message' in finding ? finding.message : '').toContain('review round 6')
    })

    test('the rule fixtures fire as declared, and the fire fixture holds up to max-rounds 6', () => {
        const fixtures: readonly Fixture[] = reviewLoop.fixtures ?? []
        const names = fixtures.map(f => f.name)
        expect(new Set(names).size).toBe(names.length)
        expect(reviewLoop.learn?.thresholds?.['max-rounds']).toEqual({ base: 4, min: 3, max: 6, direction: 'suppress' })

        const toCtx = (f: Fixture, learned?: LearnedView): RuleContext => ctx((f.calls ?? []).map(c => ({ startMs: 0, ...c })), f.pending && { startMs: 0, ...f.pending }, learned)
        for (const f of fixtures) {
            expect(reviewLoop.detect(toCtx(f)) !== undefined).toBe(f.fire)
        }

        const seventh = fixtures.find(f => f.name === 'seventh-round')
        expect(seventh).toBeDefined()
        expect(reviewLoop.detect(toCtx(seventh as Fixture, viewWith({ maxRounds: 6 }))) !== undefined).toBe(true)
    })
})
