// The code-enforced bounds of the learned layer: a learned entry is applied only if it passes these checks.
// Pure and never throws. A learned change can add vocabulary, exceptions, thresholds and examples inside the
// bounds below; it can never remove or disable a rule, because no check here lets a learned entry do that.
import { exemptBy, keyOf, viewFor, withEntry } from './learned.ts'
import type { Fixture, LearnedEntry, Snapshot } from './learned.ts'
import type { Rule, RuleContext } from './types.ts'

export const MAX_VOCAB_PER_FACET = 8
export const MAX_EXCEPTIONS = 8
export const MAX_EXAMPLES = 3          // per polarity
export const NESTED_QUANTIFIER = /\((?:\\.|[^\\()])*(?:[+*]|\{\d+,\d*\})(?:\\.|[^\\()])*\)(?:[+*]|\{\d+,\d*\})/
export const literalRun = (p: string): boolean =>
    /[^.^$*+?()[\]{}|\s]{3,}/.test(p.replace(/\[(?:\\.|[^\\\]])*\]/g, ' ').replace(/\\./g, ' ').replace(/\{\d*,?\d*\}/g, ' '))

// Bounds on the text a learned entry may carry. A pattern shorter than 2 characters matches almost anything.
const REASON_MAX = 200
const EXAMPLE_MAX = 240
const PATTERN_MIN = 2
const PATTERN_MAX = 120
const FIXTURE_TEXT_MAX = 600

const hasOwn = (o: object, k: string): boolean => Object.prototype.hasOwnProperty.call(o, k)

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null

const inRange = (n: number, min: number, max: number): boolean => n >= min && n <= max

const opposite = (d: 'suppress' | 'widen'): 'suppress' | 'widen' => d === 'suppress' ? 'widen' : 'suppress'

export function fixtureContext(f: Fixture): RuleContext {
    const calls = Array.isArray(f.calls) ? f.calls : []
    const entries = calls.map(c => ({ ...c, startMs: c.startMs ?? 0, isError: c.isError ?? false }))
    const ctx: Record<string, unknown> = {
        point: f.point,
        nowMs: f.nowMs ?? 0,
        turn: { humanTurn: 1, startedMs: 0, prompt: f.turnPrompt ?? '', entries },
    }
    if (f.pending !== undefined) {
        ctx.pending = { ...f.pending, startMs: f.pending.startMs ?? 0 }
    }
    if (f.finalText !== undefined) {
        ctx.finalText = f.finalText
    }
    if (f.promptText !== undefined) {
        ctx.promptText = f.promptText
    }
    if (f.replyIndex !== undefined) {
        ctx.replyIndex = f.replyIndex
    }
    if (f.idleSinceMs !== undefined) {
        ctx.idleSinceMs = f.idleSinceMs
    }
    if (f.agents !== undefined) {
        ctx.agents = f.agents
    }

    return ctx as unknown as RuleContext
}

// A throwing detect counts as no finding, so a broken rule cannot make a fixture appear to fire.
function firedOn(rule: Rule, snap: Snapshot, ctx: RuleContext): boolean {
    if (exemptBy(snap, rule, ctx) !== undefined) {
        return false
    }
    try {
        return rule.detect({ ...ctx, learned: viewFor(snap, rule) }) !== undefined
    } catch {
        return false
    }
}

// Returns the name of the first fixture whose firing differs from its expected one. A name can be '' (an
// unnamed fixture), so callers compare with !== undefined, never by truthiness.
export function checkFixtures(rule: Rule, snap: Snapshot, fixtures: readonly Fixture[] = rule.fixtures ?? []): string | undefined {
    try {
        for (const f of fixtures) {
            if (firedOn(rule, snap, fixtureContext(f)) !== f.fire) {
                return typeof f.name === 'string' ? f.name : ''
            }
        }

        return undefined
    } catch {
        return 'invalid'
    }
}

// Every string a fixture carries, so one length bound covers the whole case.
function fixtureTexts(f: Fixture): string[] {
    const out: string[] = []
    const add = (v: unknown): void => {
        if (typeof v === 'string') {
            out.push(v)
        }
    }
    const addCall = (c: unknown): void => {
        if (isObj(c)) {
            add(c.command)
            add(c.description)
            add(c.prompt)
            add(c.filePath)
        }
    }
    add(f.finalText)
    add(f.promptText)
    add(f.turnPrompt)
    if (Array.isArray(f.calls)) {
        f.calls.forEach(addCall)
    }
    addCall(f.pending)

    return out
}

// The reason of the first failing check, in the order of the spec; undefined when the entry may be applied.
export function validateEntry(rule: Rule, snap: Snapshot, entry: LearnedEntry): string | undefined {
    try {
        const learn = rule.learn
        const kind = entry.kind
        const facets: Readonly<Record<string, { direction: 'suppress' | 'widen' }>> = learn?.facets ?? {}
        const thresholds = learn?.thresholds ?? {}

        // 1. Which rule, and which kind of change the rule allows.
        if (entry.rule !== rule.id) {
            return 'wrong rule'
        }
        if (kind !== 'exception' && kind !== 'vocab' && kind !== 'threshold' && kind !== 'example') {
            return 'kind not allowed'
        }
        if (kind === 'exception' && !learn?.exceptions) {
            return 'kind not allowed'
        }
        if (kind === 'vocab' && !(typeof entry.facet === 'string' && hasOwn(facets, entry.facet))) {
            return 'kind not allowed'
        }
        if (kind === 'threshold' && !(typeof entry.facet === 'string' && hasOwn(thresholds, entry.facet))) {
            return 'kind not allowed'
        }
        if (kind === 'example' && !learn?.examples) {
            return 'kind not allowed'
        }

        // 2. Required fields and text lengths.
        if (kind === 'threshold' && !Number.isInteger(entry.value)) {
            return 'missing field'
        }
        if (kind === 'example' && !(isObj(entry.example) && typeof entry.example.text === 'string' && typeof entry.example.fire === 'boolean')) {
            return 'missing field'
        }
        if ((kind === 'exception' || kind === 'vocab') && typeof entry.pattern !== 'string') {
            return 'missing field'
        }
        if (kind !== 'example' && !isObj(entry.fixture)) {
            return 'missing field'
        }
        if (!inRange(typeof entry.reason === 'string' ? entry.reason.length : 0, 1, REASON_MAX)) {
            return 'bad length'
        }
        if (kind === 'example' && !inRange(String(entry.example?.text).length, 1, EXAMPLE_MAX)) {
            return 'bad length'
        }
        if ((kind === 'exception' || kind === 'vocab') && !inRange(String(entry.pattern).length, PATTERN_MIN, PATTERN_MAX)) {
            return 'bad length'
        }
        if (kind !== 'example' && fixtureTexts(entry.fixture as Fixture).some(s => s.length > FIXTURE_TEXT_MAX)) {
            return 'bad length'
        }

        // 3. The pattern must be a bounded, literal-bearing regex that cannot match nearly everything.
        if (kind === 'exception' || kind === 'vocab') {
            const p = entry.pattern as string
            let re: RegExp
            try {
                re = new RegExp(p, 'i')
            } catch {
                return 'bad pattern'
            }
            if (re.test('') || re.test(' ') || /\\[1-9]/.test(p) || NESTED_QUANTIFIER.test(p) || !literalRun(p)) {
                return 'bad pattern'
            }
        }

        // 4. A threshold must move inside its bounds, and away from its base.
        if (kind === 'threshold') {
            const spec = learn?.thresholds?.[entry.facet as string]
            const value = entry.value as number
            if (spec !== undefined && (value < spec.min || value > spec.max || value === spec.base)) {
                return 'bad value'
            }
        }

        // 5. Caps per rule, and no repeat of an entry already held (shipped or local).
        const own = snap.layer.entries.filter(e => e.rule === rule.id)
        if (kind === 'vocab' && own.filter(e => e.kind === 'vocab' && e.facet === entry.facet).length >= MAX_VOCAB_PER_FACET) {
            return 'cap reached'
        }
        if (kind === 'exception' && own.filter(e => e.kind === 'exception').length >= MAX_EXCEPTIONS) {
            return 'cap reached'
        }
        if (kind === 'example' && own.filter(e => e.kind === 'example' && e.example?.fire === entry.example?.fire).length >= MAX_EXAMPLES) {
            return 'cap reached'
        }
        const key = keyOf(entry)
        if (snap.layer.entries.some(e => keyOf(e) === key)) {
            return 'duplicate'
        }

        // 6. The fixture must be a case this change fixes: it fires or passes as the direction says, and the
        // rule gets it wrong without the entry and right with it.
        if (kind !== 'example') {
            const fixture = entry.fixture as Fixture
            let direction: 'suppress' | 'widen'
            if (kind === 'exception') {
                direction = 'suppress'
            } else if (kind === 'vocab') {
                direction = facets[entry.facet as string].direction
            } else {
                const spec = thresholds[entry.facet as string]
                const value = entry.value as number
                direction = value > spec.base ? spec.direction : opposite(spec.direction)
            }
            if (fixture.point !== rule.point || fixture.fire !== (direction === 'widen')) {
                return 'bad fixture'
            }
            if (checkFixtures(rule, snap, [fixture]) === undefined) {
                return 'fixture does not reproduce'
            }
            if (checkFixtures(rule, withEntry(snap, entry), [fixture]) !== undefined) {
                return 'fixture not fixed'
            }
        }

        // 7. Every fixture the rule already keeps must still hold with the entry applied.
        const broken = checkFixtures(rule, withEntry(snap, entry))
        if (broken !== undefined) {
            return `breaks fixture ${broken}`
        }

        return undefined
    } catch {
        return 'invalid'
    }
}
