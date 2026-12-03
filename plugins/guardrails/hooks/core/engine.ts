import { ESCAPE, PREFIX } from './vocab.ts'
import type { Judge, JudgeAnswer, JudgeRequest, JudgeResult } from './judge.ts'
import type { TurnState } from './ledger.ts'
import { codeView, EMPTY_LAYER, examplesFor, exemptBy, hasLearned, snapshotOf, stageOf, viewFor } from './learned.ts'
import type { Snapshot } from './learned.ts'
import type { Finding, FireRecord, Outcome, Point, Rule, RuleContext } from './types.ts'

export type EngineDeps = {
    judge: Judge,
    ledger: () => string,              // the judge's tool_calls section
    prompts: () => Promise<string>,    // awaited only when an asked rule lists 'prompts'
    memory: () => Promise<string>,     // awaited only when an asked rule lists 'memory'
    snapshot?: Snapshot,               // the learned layer; absent: snapshotOf(undefined, EMPTY_LAYER)
}

export type Verdict = { block?: string, deny?: string, context?: string, records: readonly FireRecord[] }

type Ask = Extract<Finding, { kind: 'ask' }>

// One rule that found something this evaluation. `text` is the message a firing rule puts in front of the model.
// `learned` names the learned entries behind the outcome; `candidate` marks a rule still in its record-only stage.
type Slot = {
    rule: Rule,
    finding: Finding,
    outcome?: Outcome,
    detail?: string,
    text?: string,
    judgeMs?: number,
    unrecorded?: true,
    learned?: readonly string[],
    candidate?: true,
}

// Records and model-facing text are cut so a record stays short; the text itself keeps the whole message.
const DETAIL_MAX = 200

// An idle learned-pass is logged once per rule per turn, because the idle timer ticks every minute.
const idlePasses = new WeakMap<TurnState, Set<string>>()

// Never throws or rejects; mutates only the state it was given (a person's prompt gives the turn a fresh
// TurnState, so a late evaluate never touches the next turn). ESCAPE and PREFIX come from ./vocab.ts.
export async function evaluate(rules: readonly Rule[], ctx: RuleContext, state: TurnState, deps: EngineDeps): Promise<Verdict> {
    try {
        return await decide(rules, ctx, state, deps)
    } catch {
        return { records: [] }
    }
}

async function decide(rules: readonly Rule[], ctx: RuleContext, state: TurnState, deps: EngineDeps): Promise<Verdict> {
    const snap = deps.snapshot ?? snapshotOf(undefined, EMPTY_LAYER)
    const slots = detect(rules, ctx, snap, state)
    applyEscapes(slots, escapeText(ctx), state)
    applyBounds(slots, ctx, state)
    await judgeAsks(slots, ctx, state, deps, snap)
    fire(slots, ctx, state)

    return verdict(ctx.point, slots)
}

// Rules that act at this point with this action; a rule the point does not take is never detected.
function takes(point: Point, action: Rule['action']): boolean {
    switch (point) {
        case 'prompt':
            return action === 'context'
        case 'tool':
            return true
        case 'stop':
        case 'idle':
            return action === 'block'
    }
}

// The learned layer changes what a rule finds, so the code-only finding (base) and the learned one are compared:
// a difference is the learned layer's doing, and each case below records that.
function detect(rules: readonly Rule[], ctx: RuleContext, snap: Snapshot, state: TurnState): Slot[] {
    const slots: Slot[] = []
    for (const rule of rules) {
        if (rule.point !== ctx.point || !takes(ctx.point, rule.action)) {
            continue
        }

        const view = viewFor(snap, rule)
        const finding = inScope(ctx, found(rule, { ...ctx, learned: view }))
        const used = view.used()
        const base = hasLearned(snap, rule.id) ? inScope(ctx, found(rule, { ...ctx, learned: codeView() })) : finding

        const slot = caseOf(rule, ctx, snap, finding, base, used)
        if (slot === undefined) {
            continue
        }

        if (stageOf(snap, rule) === 'candidate') {
            slot.candidate = true
        }

        if (ctx.point === 'idle' && slot.outcome === 'learned-pass') {
            const passes = idlePasses.get(state) ?? new Set<string>()
            idlePasses.set(state, passes)
            if (passes.has(rule.id)) {
                slot.unrecorded = true
            } else {
                passes.add(rule.id)
            }
        }

        slots.push(slot)
    }

    return slots
}

// An ask is only judged at a stop; anywhere else it is no finding at all.
function inScope(ctx: RuleContext, finding: Finding | undefined): Finding | undefined {
    if (finding?.kind === 'ask' && ctx.point !== 'stop') {
        return undefined
    }

    return finding
}

// The cases in order: an exception that exempts the finding (a), a learned finding the code does not make (b),
// a finding only the learned layer adds to the code's (c), a finding both make (d), and no finding (e).
function caseOf(rule: Rule, ctx: RuleContext, snap: Snapshot, finding: Finding | undefined, base: Finding | undefined, used: readonly string[]): Slot | undefined {
    if (finding !== undefined) {
        const exempt = exemptBy(snap, rule, ctx)
        if (exempt !== undefined) {
            return { rule, finding, outcome: 'learned-pass', detail: exempt, learned: [exempt] }
        }
    }

    if (finding === undefined && base !== undefined) {
        const learned = used.length > 0 ? used : snap.layer.entries.filter(e => e.rule === rule.id).map(e => e.id)

        return { rule, finding: base, outcome: 'learned-pass', detail: clip(learned.join(',')), learned }
    }

    if (finding !== undefined && base === undefined) {
        return used.length > 0 ? { rule, finding, learned: used } : { rule, finding }
    }

    if (finding !== undefined && base !== undefined) {
        return { rule, finding }
    }

    return undefined
}

function found(rule: Rule, ctx: RuleContext): Finding | undefined {
    try {
        return rule.detect(ctx)
    } catch {
        return undefined
    }
}

function escapeText(ctx: RuleContext): string {
    switch (ctx.point) {
        case 'stop':
            return ctx.finalText ?? ''
        case 'tool': {
            const pending = ctx.pending
            if (pending === undefined) {
                return ''
            }

            return [pending.description, pending.prompt, pending.command].filter((part): part is string => part !== undefined).join('\n')
        }
        case 'prompt':
        case 'idle':
            return ''
    }
}

// A slot the engine still decides: no outcome yet, and not a candidate (a candidate only records).
const open = (slot: Slot): boolean => slot.outcome === undefined && slot.candidate !== true

// A marker passes a rule that found something and has not been escaped in this turn; the first valid marker
// for a rule wins, and a rule escaped once ignores later markers for the rest of the turn.
function applyEscapes(slots: readonly Slot[], text: string, state: TurnState): void {
    const eligible = slots.filter(open)
    const reasons = new Map<string, string>()
    for (const match of text.matchAll(ESCAPE)) {
        const id = match[1]
        const reason = match[2]
        if (reasons.has(id) || state.escaped.has(id) || !eligible.some(slot => slot.rule.id === id)) {
            continue
        }

        reasons.set(id, reason)
    }

    for (const slot of eligible) {
        const reason = reasons.get(slot.rule.id)
        if (reason === undefined) {
            continue
        }

        slot.outcome = 'escaped'
        slot.detail = clip(reason)
        state.escaped.add(slot.rule.id)
    }
}

function applyBounds(slots: readonly Slot[], ctx: RuleContext, state: TurnState): void {
    for (const slot of slots) {
        if (!open(slot) || !state.blocked.has(slot.rule.id)) {
            continue
        }

        if (ctx.point === 'stop') {
            slot.outcome = 'exhausted'
            slot.detail = clip(slot.finding.message)
        } else if (ctx.point === 'idle') {
            slot.unrecorded = true
        }
    }
}

async function judgeAsks(slots: readonly Slot[], ctx: RuleContext, state: TurnState, deps: EngineDeps, snap: Snapshot): Promise<void> {
    const asked = slots.filter((slot): slot is Slot & { finding: Ask } => open(slot) && isAsk(slot.finding))
    if (asked.length === 0) {
        return
    }

    let result: JudgeResult | undefined
    try {
        const request: JudgeRequest = {
            items: asked.map(slot => ({ ruleId: slot.rule.id, question: slot.finding.question + examplesFor(snap, slot.rule) })),
            finalText: ctx.finalText ?? '',
            ledger: deps.ledger(),
        }

        if (asked.some(slot => slot.finding.evidence.includes('prompts'))) {
            request.prompts = await deps.prompts()
        }

        if (asked.some(slot => slot.finding.evidence.includes('memory'))) {
            request.memory = await deps.memory()
        }

        result = await deps.judge(request)
    } catch {
        result = undefined
    }

    for (const slot of asked) {
        slot.judgeMs = result?.ms ?? 0
        slot.detail = clip(slot.finding.message)

        if (result === undefined || result.kind === 'failed') {
            slot.outcome = 'judge-error'
            continue
        }

        if (result.kind === 'skipped') {
            slot.outcome = 'judge-skipped'
            continue
        }

        const answer: JudgeAnswer | undefined = result.answers[slot.rule.id]
        if (answer?.fire !== true) {
            slot.outcome = 'judged-pass'
            continue
        }

        const text = `${slot.finding.message} (${answer.reason})`
        slot.outcome = 'blocked'
        slot.text = text
        slot.detail = clip(text)
        state.blocked.add(slot.rule.id)
    }
}

function isAsk(finding: Finding): finding is Ask {
    return finding.kind === 'ask'
}

function fire(slots: readonly Slot[], ctx: RuleContext, state: TurnState): void {
    for (const slot of slots) {
        if (slot.outcome !== undefined || slot.unrecorded === true) {
            continue
        }

        // A candidate is recorded with its message and never blocks, denies or adds context.
        if (slot.candidate === true) {
            slot.outcome = 'recorded'
            slot.detail = clip(slot.finding.message)
            continue
        }

        if (slot.finding.kind !== 'fire') {
            continue
        }

        const message = slot.finding.message
        slot.text = message
        slot.detail = clip(message)

        if (ctx.point === 'stop' || ctx.point === 'idle') {
            slot.outcome = 'blocked'
            state.blocked.add(slot.rule.id)
        } else if (ctx.point === 'tool') {
            slot.outcome = slot.rule.action === 'block' ? 'denied' : 'context'
        } else {
            slot.outcome = 'context'
        }
    }
}

function verdict(point: Point, slots: readonly Slot[]): Verdict {
    const records = slots.flatMap(record)
    const fired = slots.filter(slot => slot.outcome !== undefined && slot.text !== undefined)

    switch (point) {
        case 'stop': {
            const parts = fired.map(slot => `(${slot.rule.id}) ${slot.text}${stopSuffix(slot.rule.id)}`)
            return parts.length === 0 ? { records } : { block: join(parts), records }
        }
        case 'idle': {
            const parts = fired.map(slot => `(${slot.rule.id}) ${slot.text}`)
            return parts.length === 0 ? { records } : { block: join(parts), records }
        }
        case 'prompt': {
            const parts = fired.map(slot => `(${slot.rule.id}) ${slot.text}`)
            return parts.length === 0 ? { records } : { context: join(parts), records }
        }
        case 'tool': {
            if (!fired.some(slot => slot.outcome === 'denied')) {
                const parts = fired.map(slot => `(${slot.rule.id}) ${slot.text}`)
                return parts.length === 0 ? { records } : { context: join(parts), records }
            }

            // A block takes the whole call's text: context rules that fired ride along as plain parts.
            const parts = fired.map(slot => slot.outcome === 'denied'
                ? `(${slot.rule.id}) ${slot.text}${toolSuffix(slot.rule.id)}`
                : `(${slot.rule.id}) ${slot.text}`)
            return { deny: join(parts), records }
        }
    }
}

function record(slot: Slot): FireRecord[] {
    if (slot.unrecorded === true || slot.outcome === undefined) {
        return []
    }

    const base: FireRecord = { rule: slot.rule.id, point: slot.rule.point, outcome: slot.outcome, detail: slot.detail ?? '' }
    const judged = slot.judgeMs === undefined ? base : { ...base, judgeMs: slot.judgeMs }

    return [slot.learned !== undefined && slot.learned.length > 0 ? { ...judged, learned: slot.learned } : judged]
}

function stopSuffix(id: string): string {
    return ` If this does not apply, finish with [guardrails:${id}: <reason>] in your reply.`
}

function toolSuffix(id: string): string {
    return ` To run it anyway, put [guardrails:${id}: <reason>] in this call's description, prompt or command (a shell comment works).`
}

function join(parts: readonly string[]): string {
    return `${PREFIX} ${parts.join('\n\n')}`
}

function clip(text: string): string {
    return text.slice(0, DETAIL_MAX)
}
