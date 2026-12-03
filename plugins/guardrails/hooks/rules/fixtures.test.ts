// Every rule ships fixtures that every learned change must keep, and the shipped layer must stay generic.
// So this file checks the whole rule set and PROMOTED together, and the helpers that guard promotions
// are checked against synthetic values so that a broken helper cannot pass the real checks vacuously.
import { describe, expect, test } from 'claude-code/testing'
import { RULES } from './index.ts'
import { PROMOTED } from './promoted.ts'
import { checkFixtures } from '../core/validate.ts'
import { EMPTY_LAYER, snapshotOf } from '../core/learned.ts'
import type { Fixture, FixtureCall, LearnedEntry, Snapshot } from '../core/learned.ts'
import type { Rule } from '../core/types.ts'

const ALLOWED_HOSTS = ['example.com', 'example.org', 'example.net', 'localhost']

function ruleProblem(rule: Rule): string | undefined {
    const fixtures = rule.fixtures ?? []
    if (!/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(rule.id)) {
        return 'id not kebab-case'
    }
    if (!fixtures.some((f) => f.fire === true)) {
        return 'no fire fixture'
    }
    if (!fixtures.some((f) => f.fire === false)) {
        return 'no pass fixture'
    }
    const seen = new Set<string>()
    for (const f of fixtures) {
        if (seen.has(f.name)) {
            return `duplicate fixture ${f.name}`
        }
        seen.add(f.name)
    }
    for (const f of fixtures) {
        if (f.point !== rule.point) {
            return `fixture ${f.name} at point ${f.point}`
        }
    }
    for (const [name, t] of Object.entries(rule.learn?.thresholds ?? {})) {
        if (!(t.min <= t.base && t.base <= t.max)) {
            return `threshold ${name} base outside [min, max]`
        }
    }
    return undefined
}

// Kind names as in measure/scan.py. Returns kinds only, never the matched text.
function identifierKinds(text: string): string[] {
    const t = text.replace(/\\\./g, '.').replace(/\\./g, ' ')
    const kinds: string[] = []
    if (/[\w.+-]+@[\w-]+(\.[\w-]+)+/.test(t)) {
        kinds.push('email')
    }
    for (const m of t.matchAll(/[a-z][a-z0-9+.-]*:\/\/([^/\s:?#]+)/gi)) {
        const host = m[1].toLowerCase()
        if (!ALLOWED_HOSTS.some((a) => host === a || host.endsWith('.' + a))) {
            kinds.push('url-host')
            break
        }
    }
    if (/\b(\d{1,3}\.){3}\d{1,3}\b/.test(t)) {
        kinds.push('ip')
    }
    if (/(?<!\d)\d{12}(?!\d)/.test(t)) {
        kinds.push('aws-account')
    }
    if (/\barn:/i.test(t)) {
        kinds.push('arn')
    }
    if (/#\d{2,}/.test(t)) {
        kinds.push('ticket')
    }
    return kinds
}

function entryTexts(e: LearnedEntry): string[] {
    const texts: Array<string | undefined> = [
        e.pattern,
        e.example?.text,
        e.reason,
        e.fixture?.finalText,
        e.fixture?.promptText,
        e.fixture?.turnPrompt,
    ]
    const calls: FixtureCall[] = [...(e.fixture?.calls ?? [])]
    if (e.fixture?.pending !== undefined) {
        calls.push(e.fixture.pending)
    }
    for (const c of calls) {
        texts.push(c.command, c.description, c.prompt, c.filePath, c.subagentType)
    }
    return texts.filter((t): t is string => typeof t === 'string')
}

function promotedProblem(e: LearnedEntry, rules: readonly Rule[], snap: Snapshot): string | undefined {
    const rule = rules.find((r) => r.id === e.rule)
    if (rule === undefined) {
        return `unknown rule ${e.rule}`
    }
    for (const text of entryTexts(e)) {
        const kinds = identifierKinds(text)
        if (kinds.length > 0) {
            return `${kinds[0]} in ${e.id}`
        }
    }
    if (e.fixture !== undefined && checkFixtures(rule, snap, [e.fixture]) !== undefined) {
        return `fixture of ${e.id} does not hold`
    }
    return undefined
}

const promotedSnap = snapshotOf(undefined, PROMOTED)

describe('rule set', () => {
    test('RULES runs the v0.1 rules first, then the two candidates', () => {
        expect(RULES.map((r) => r.id)).toEqual([
            'completion',
            'permission',
            'review-loop',
            'silent-wait',
            'stalled-agents',
            'assertion-evidence',
            'restate-negation',
        ])
    })

    test('rule ids are unique', () => {
        const ids = RULES.map((r) => r.id)
        expect(new Set(ids).size).toBe(RULES.length)
    })

    for (const rule of RULES) {
        test(`${rule.id} has a fire and a pass fixture at its point`, () => {
            expect(ruleProblem(rule)).toBeUndefined()
        })

        test(`${rule.id} keeps its fixtures with the promoted layer`, () => {
            expect(checkFixtures(rule, promotedSnap)).toBeUndefined()
        })

        test(`${rule.id} keeps its fixtures with the code only`, () => {
            expect(checkFixtures(rule, snapshotOf(undefined, EMPTY_LAYER))).toBeUndefined()
        })
    }

    for (const entry of PROMOTED.entries) {
        test(`promoted entry ${entry.id} is generic and holds its fixture`, () => {
            expect(promotedProblem(entry, RULES, promotedSnap)).toBeUndefined()
        })
    }

    test('every staged id is a managed rule in RULES', () => {
        for (const id of Object.keys(PROMOTED.stages)) {
            const rule = RULES.find((r) => r.id === id)
            expect(rule?.managed).toBe(true)
        }
    })
})

describe('ruleProblem', () => {
    const detect = () => undefined

    test('rejects an id that is not kebab-case', () => {
        expect(ruleProblem({ id: 'Bad_Id', point: 'stop', action: 'block', detect })).toBe('id not kebab-case')
    })

    test('needs a fire fixture', () => {
        expect(ruleProblem({ id: 'x-rule', point: 'stop', action: 'block', detect, fixtures: [{ name: 'b', point: 'stop', fire: false }] })).toBe('no fire fixture')
        expect(ruleProblem({ id: 'x-rule', point: 'stop', action: 'block', detect })).toBe('no fire fixture')
    })

    test('needs a pass fixture', () => {
        expect(ruleProblem({ id: 'x-rule', point: 'stop', action: 'block', detect, fixtures: [{ name: 'a', point: 'stop', fire: true }] })).toBe('no pass fixture')
    })

    test('rejects a duplicate fixture name', () => {
        const fixtures: Fixture[] = [{ name: 'a', point: 'stop', fire: true }, { name: 'a', point: 'stop', fire: false }]
        expect(ruleProblem({ id: 'x-rule', point: 'stop', action: 'block', detect, fixtures })).toBe('duplicate fixture a')
    })

    test('rejects a fixture at another point', () => {
        const fixtures: Fixture[] = [{ name: 'a', point: 'stop', fire: true }, { name: 'b', point: 'tool', fire: false }]
        expect(ruleProblem({ id: 'x-rule', point: 'stop', action: 'block', detect, fixtures })).toBe('fixture b at point tool')
    })

    test('rejects a threshold base outside its bounds, and accepts the bounds', () => {
        const fixtures: Fixture[] = [{ name: 'a', point: 'stop', fire: true }, { name: 'b', point: 'stop', fire: false }]
        const withBase = (base: number): Rule => ({
            id: 'x-rule',
            point: 'stop',
            action: 'block',
            detect,
            fixtures,
            learn: { about: 'x', thresholds: { n: { base, min: 1, max: 5, direction: 'widen' } } },
        })
        expect(ruleProblem(withBase(9))).toBe('threshold n base outside [min, max]')
        expect(ruleProblem(withBase(1))).toBeUndefined()
        expect(ruleProblem(withBase(5))).toBeUndefined()
    })
})

describe('identifierKinds', () => {
    test('finds the kinds of work identifiers', () => {
        expect(identifierKinds('mail dev@example.com')).toEqual(['email'])
        expect(identifierKinds('see https://internal.test/x')).toEqual(['url-host'])
        expect(identifierKinds('10.0.0.1')).toEqual(['ip'])
        expect(identifierKinds('123456789012')).toEqual(['aws-account'])
        expect(identifierKinds('arn:aws:s3:::bucket')).toEqual(['arn'])
        expect(identifierKinds('fixed in #42')).toEqual(['ticket'])
    })

    test('ignores generic values', () => {
        expect(identifierKinds('https://example.com/a')).toEqual([])
        expect(identifierKinds('https://docs.example.org')).toEqual([])
        expect(identifierKinds('http://localhost:3000')).toEqual([])
        expect(identifierKinds('1234567890123')).toEqual([])
        expect(identifierKinds('#1')).toEqual([])
        expect(identifierKinds('example\\.com')).toEqual([])
        expect(identifierKinds('src/app.ts /w/repo feature/x session-1')).toEqual([])
    })
})

describe('promotedProblem', () => {
    const t: Rule = { id: 't', point: 'stop', action: 'block', detect: () => undefined, fixtures: [] }
    const snap = snapshotOf(undefined, EMPTY_LAYER)
    const base: LearnedEntry = {
        id: 'La000000001',
        rule: 't',
        kind: 'example',
        example: { text: 'Added the helper.', fire: false },
        reason: 'generic case',
        appliedMs: 0,
    }

    test('accepts a generic entry', () => {
        expect(promotedProblem(base, [t], snap)).toBeUndefined()
    })

    test('rejects an unknown rule', () => {
        expect(promotedProblem({ ...base, rule: 'nope' }, [t], snap)).toBe('unknown rule nope')
    })

    test('rejects an identifier in the reason', () => {
        expect(promotedProblem({ ...base, reason: 'seen at 10.0.0.1' }, [t], snap)).toBe('ip in La000000001')
    })

    test('rejects a fixture that does not hold', () => {
        const entry: LearnedEntry = {
            ...base,
            kind: 'exception',
            pattern: 'helper',
            fixture: { name: 'f', point: 'stop', fire: true, finalText: 'x' },
        }
        expect(promotedProblem(entry, [t], snap)).toBe('fixture of La000000001 does not hold')
    })

    test('rejects a URL host in a fixture call', () => {
        const entry: LearnedEntry = {
            ...base,
            fixture: { name: 'f', point: 'stop', fire: false, calls: [{ tool: 'Bash', command: 'curl https://corp.test' }] },
        }
        expect(promotedProblem(entry, [t], snap)).toBe('url-host in La000000001')
    })
})
