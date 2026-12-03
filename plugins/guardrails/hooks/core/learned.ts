// The pure half of the learned layer: the entries a rule may read, the view a rule uses for its vocabulary,
// thresholds and exceptions, and the snapshot that merges shipped and local entries. No I/O; the only module
// state is a compiled-regex cache. Nothing here throws, because a broken learned entry must never break a guard.
import type { AgentProgress } from './ledger.ts'
import type { Point, Rule, RuleContext } from './types.ts'

export type Direction = 'suppress' | 'widen'    // what an addition does: the rule fires less / more
export type ThresholdSpec = { base: number, min: number, max: number, direction: Direction }    // direction of a HIGHER value
export type LearnSpec = {
    about: string,                              // one generic line for the learning prompt
    facets?: Readonly<Record<string, { direction: Direction, about: string }>>,
    thresholds?: Readonly<Record<string, ThresholdSpec>>,
    exceptions?: true,                          // learned patterns on the subject pass a finding
    examples?: true,                            // learned examples join the rule's ask question
}
export type FixtureCall = { tool: string, command?: string, description?: string, subagentType?: string, prompt?: string, filePath?: string, isError?: boolean, fingerprint?: string, startMs?: number }
export type Fixture = {
    name: string, point: Point, fire: boolean,
    finalText?: string, promptText?: string, turnPrompt?: string, calls?: readonly FixtureCall[], pending?: FixtureCall,
    replyIndex?: number, nowMs?: number, idleSinceMs?: number, agents?: readonly AgentProgress[],
}
export type EntryKind = 'exception' | 'vocab' | 'threshold' | 'example'
export type LearnedEntry = {
    id: string, rule: string, kind: EntryKind,
    facet?: string,                             // vocab: the facet; threshold: the threshold name
    pattern?: string,                           // exception, vocab: JS regex source, compiled with flag 'i'
    value?: number,                             // threshold: an integer
    example?: { text: string, fire: boolean },
    fixture?: Fixture,                         // exception, vocab, threshold: the generalized case it fixes
    reason: string,                             // generalized, 1-200 chars
    appliedMs: number,                          // 0 in shipped (promoted) entries
    signals?: readonly string[],
}
export type Stage = 'candidate' | 'blocking'
export type Layer = { version: 1, entries: readonly LearnedEntry[], stages: Readonly<Record<string, Stage>> }
export type LearnedView = {
    test: (facet: string, base: RegExp | undefined, text: string) => boolean,
    match: (facet: string, base: RegExp | undefined, text: string) => string | undefined,
    strip: (facet: string, text: string) => string,
    threshold: (name: string, base: number) => number,
    used: () => readonly string[],
}
export type Snapshot = { readonly layer: Layer }   // implementations may add private fields

export const EMPTY_LAYER: Layer = { version: 1, entries: [], stages: {} }

// A rule's learn spec and managed flag, read here because the Rule type in types.ts does not declare them yet.
type Learnable = Rule & { learn?: LearnSpec, managed?: boolean }

// The compiled cache is cleared past this many keys, so a long-running session cannot grow it without bound.
const CACHE_LIMIT = 500
// Examples are sent to the model in the rule's ask question; more than this only lengthens the prompt.
const EXAMPLES_PER_SIDE = 3

const cache = new Map<string, RegExp | null>()

// Returns null for a source that does not compile, so a bad learned pattern simply never matches.
function compiled(src: string, flags: string): RegExp | null {
    const key = flags + '/' + src
    const hit = cache.get(key)
    if (hit !== undefined) {
        return hit
    }
    if (cache.size >= CACHE_LIMIT) {
        cache.clear()
    }
    let re: RegExp | null
    try {
        re = new RegExp(src, flags)
    } catch {
        re = null
    }
    cache.set(key, re)

    return re
}

// A base pattern with g or y would keep lastIndex between calls and answer differently on each call.
function plain(base: RegExp): RegExp {
    return base.global || base.sticky ? new RegExp(base.source, base.flags.replace(/[gy]/g, '')) : base
}

function safe<T>(fn: () => T, fallback: () => T): T {
    try {
        return fn()
    } catch {
        return fallback()
    }
}

const hasOwn = (o: object, k: string): boolean => Object.prototype.hasOwnProperty.call(o, k)

const learnOf = (rule: Rule): LearnSpec | undefined => (rule as Learnable).learn

const managedOf = (rule: Rule): boolean => (rule as Learnable).managed === true

const isStage = (v: unknown): v is Stage => v === 'candidate' || v === 'blocking'

// Only candidate and blocking survive, so a broken local stage cannot override a shipped one with junk.
function stagesOf(x: unknown): Record<string, Stage> {
    const out: Record<string, Stage> = {}
    if (typeof x !== 'object' || x === null) {
        return out
    }
    for (const key of Object.keys(x)) {
        const v = (x as Record<string, unknown>)[key]
        if (isStage(v)) {
            out[key] = v
        }
    }

    return out
}

// A local entry that fails these checks is dropped whole: a half-valid entry must not reach a rule.
function validEntry(e: unknown): e is LearnedEntry {
    if (typeof e !== 'object' || e === null) {
        return false
    }
    const x = e as Record<string, unknown>
    if (typeof x.id !== 'string' || typeof x.rule !== 'string' || typeof x.reason !== 'string' || typeof x.appliedMs !== 'number') {
        return false
    }
    switch (x.kind) {
        case 'exception':
            return typeof x.pattern === 'string' && compiled(x.pattern, 'i') !== null
        case 'vocab':
            return typeof x.facet === 'string' && typeof x.pattern === 'string' && compiled(x.pattern, 'i') !== null
        case 'threshold':
            return typeof x.facet === 'string' && Number.isInteger(x.value)
        case 'example': {
            const ex = x.example as Record<string, unknown> | undefined

            return typeof ex === 'object' && ex !== null && typeof ex.text === 'string' && typeof ex.fire === 'boolean'
        }
        default:
            return false
    }
}

function layerLike(x: unknown): x is Layer {
    return typeof x === 'object' && x !== null && Array.isArray((x as Record<string, unknown>).entries)
}

// The record a rule sees for one call: vocab and threshold entries newest first, the base patterns always first.
// used() lists the learned entries that actually changed an answer, so the fire log can name them.
function buildView(vocab: readonly LearnedEntry[], limits: readonly LearnedEntry[], thresholds: Readonly<Record<string, ThresholdSpec>>): LearnedView {
    const seen: string[] = []
    const record = (id: string): void => {
        if (!seen.includes(id)) {
            seen.push(id)
        }
    }
    const hitVocab = (facet: string, text: string): { id: string, hit: string } | undefined => {
        for (const e of vocab) {
            if (e.facet !== facet) {
                continue
            }
            const m = compiled(e.pattern ?? '', 'i')?.exec(text)
            if (m) {
                return { id: e.id, hit: m[0] }
            }
        }

        return undefined
    }

    return {
        test: (facet, base, text) => safe(() => {
            if (base !== undefined && plain(base).test(text)) {
                return true
            }
            const hit = hitVocab(facet, text)
            if (hit === undefined) {
                return false
            }
            record(hit.id)

            return true
        }, () => codeView().test(facet, base, text)),
        match: (facet, base, text) => safe(() => {
            if (base !== undefined) {
                const m = plain(base).exec(text)
                if (m) {
                    return m[0]
                }
            }
            const hit = hitVocab(facet, text)
            if (hit === undefined) {
                return undefined
            }
            record(hit.id)

            return hit.hit
        }, () => codeView().match(facet, base, text)),
        strip: (facet, text) => safe(() => {
            let out = text
            for (const e of vocab) {
                if (e.facet !== facet) {
                    continue
                }
                const re = compiled(e.pattern ?? '', 'gi')
                if (re === null || out.search(re) < 0) {
                    continue
                }
                record(e.id)
                out = out.replace(re, ' ')
            }

            return out
        }, () => text),
        threshold: (name, base) => safe(() => {
            const e = limits.find(x => x.facet === name)
            if (e === undefined || e.value === undefined || !hasOwn(thresholds, name)) {
                return base
            }
            const spec = thresholds[name]
            record(e.id)

            return Math.min(spec.max, Math.max(spec.min, e.value))
        }, () => base),
        used: () => [...seen],
    }
}

// Two entries with the same key say the same thing, so a local copy of a shipped entry is dropped in snapshotOf.
export function keyOf(entry: LearnedEntry): string {
    return safe(() => {
        let x: string
        if (entry.kind === 'threshold') {
            x = String(entry.value)
        } else if (entry.kind === 'example') {
            x = (entry.example?.fire ? 'fire:' : 'pass:') + (entry.example?.text ?? '')
        } else {
            x = entry.pattern ?? ''
        }

        return [entry.rule, entry.kind, entry.facet ?? '', x].join('|')
    }, () => '')
}

export function codeView(): LearnedView {
    return {
        test: (_facet, base, text) => safe(() => base !== undefined && plain(base).test(text), () => false),
        match: (_facet, base, text) => safe(() => base === undefined ? undefined : plain(base).exec(text)?.[0], () => undefined),
        strip: (_facet, text) => text,
        threshold: (_name, base) => base,
        used: () => [],
    }
}

// Shipped entries are taken as they are; a local entry is kept only if it is valid and collides with no shipped
// id or key. Local entries are not checked against each other: the learning step owns that.
export function snapshotOf(local: Layer | undefined, shipped: Layer): Snapshot {
    return safe(() => {
        const ok = layerLike(local) ? local : undefined
        const shippedIds = new Set<string>(shipped.entries.map(e => e.id))
        const shippedKeys = new Set<string>(shipped.entries.map(keyOf))
        const localEntries: readonly unknown[] = ok?.entries ?? []
        const extra = localEntries.filter((e): e is LearnedEntry => validEntry(e) && !shippedIds.has(e.id) && !shippedKeys.has(keyOf(e)))
        const stages = { ...stagesOf(shipped.stages), ...stagesOf(ok?.stages) }

        return { layer: { version: 1, entries: [...shipped.entries, ...extra], stages } }
    }, () => ({ layer: { version: 1, entries: shipped.entries, stages: shipped.stages } }))
}

// The snapshot is copied, never mutated: a caller holding the old one keeps seeing the old entries.
export function withEntry(snap: Snapshot, entry: LearnedEntry): Snapshot {
    return safe(() => ({ ...snap, layer: { ...snap.layer, entries: [...snap.layer.entries, entry] } }), () => snap)
}

export function hasLearned(snap: Snapshot, ruleId: string): boolean {
    return safe(() => snap.layer.entries.some(e => e.rule === ruleId), () => false)
}

// Only entries of this rule whose facet or threshold name the rule declares; any other entry is invisible to it.
export function viewFor(snap: Snapshot, rule: Rule): LearnedView {
    return safe(() => {
        const learn = learnOf(rule)
        const facets: Readonly<Record<string, unknown>> = learn?.facets ?? {}
        const thresholds: Readonly<Record<string, ThresholdSpec>> = learn?.thresholds ?? {}
        const vocab: LearnedEntry[] = []
        const limits: LearnedEntry[] = []
        const entries = snap.layer.entries
        for (let i = entries.length - 1; i >= 0; i--) {
            const e = entries[i]
            if (e.rule !== rule.id) {
                continue
            }
            if (e.kind === 'vocab' && e.facet !== undefined && e.pattern !== undefined && hasOwn(facets, e.facet)) {
                vocab.push(e)
            } else if (e.kind === 'threshold' && e.facet !== undefined && hasOwn(thresholds, e.facet) && typeof e.value === 'number' && Number.isFinite(e.value)) {
                limits.push(e)
            }
        }

        return buildView(vocab, limits, thresholds)
    }, () => codeView())
}

export function subjectOf(ctx: RuleContext): string {
    return safe(() => {
        switch (ctx.point) {
            case 'stop':
                return ctx.finalText ?? ''
            case 'tool':
                return [ctx.pending?.description, ctx.pending?.prompt, ctx.pending?.command]
                    .filter((s): s is string => typeof s === 'string')
                    .join('\n')
            case 'prompt':
                return ctx.promptText ?? ''
            default:
                return ''
        }
    }, () => '')
}

// The id of the newest exception of this rule that matches what the call or answer is about, or undefined.
export function exemptBy(snap: Snapshot, rule: Rule, ctx: RuleContext): string | undefined {
    return safe(() => {
        if (!learnOf(rule)?.exceptions) {
            return undefined
        }
        const subject = subjectOf(ctx)
        const entries = snap.layer.entries
        for (let i = entries.length - 1; i >= 0; i--) {
            const e = entries[i]
            if (e.rule !== rule.id || e.kind !== 'exception' || e.pattern === undefined) {
                continue
            }
            if (compiled(e.pattern, 'i')?.test(subject)) {
                return e.id
            }
        }

        return undefined
    }, () => undefined)
}

// Quotes are swapped for single quotes and line breaks flattened, so an example cannot break out of its quotes.
const plainText = (text: string): string => text.replace(/"/g, "'").replace(/\r?\n/g, ' ')

const quoted = (texts: readonly string[]): string => texts.map(t => `"${t}"`).join('; ')

export function examplesFor(snap: Snapshot, rule: Rule): string {
    return safe(() => {
        if (!learnOf(rule)?.examples) {
            return ''
        }
        const fire: string[] = []
        const pass: string[] = []
        const entries = snap.layer.entries
        for (let i = entries.length - 1; i >= 0; i--) {
            const e = entries[i]
            if (e.rule !== rule.id || e.kind !== 'example' || e.example === undefined) {
                continue
            }
            const list = e.example.fire ? fire : pass
            if (list.length < EXAMPLES_PER_SIDE) {
                list.push(plainText(e.example.text))
            }
        }
        const firePart = fire.length > 0 ? ` Examples that should fire: ${quoted(fire)}.` : ''
        const passPart = pass.length > 0 ? ` Examples that should not fire: ${quoted(pass)}.` : ''

        return firePart + passPart
    }, () => '')
}

// A shipped rule is always blocking. Only a managed (data-defined) rule can be a candidate, and it blocks
// only once the layer's stages say so.
export function stageOf(snap: Snapshot, rule: Rule): Stage {
    return safe(() => {
        if (!managedOf(rule)) {
            return 'blocking'
        }

        return snap.layer.stages[rule.id] === 'blocking' ? 'blocking' : 'candidate'
    }, () => managedOf(rule) ? 'candidate' : 'blocking')
}
