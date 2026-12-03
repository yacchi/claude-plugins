import { ESCAPE, PREFIX } from './vocab.ts'
import type { Judge, JudgeAnswer, JudgeRequest, JudgeResult } from './judge.ts'
import type { TurnState } from './ledger.ts'
import type { Finding, FireRecord, Outcome, Point, Rule, RuleContext } from './types.ts'

export type EngineDeps = {
    judge: Judge,
    ledger: () => string,              // the judge's tool_calls section
    prompts: () => Promise<string>,    // awaited only when an asked rule lists 'prompts'
    memory: () => Promise<string>,     // awaited only when an asked rule lists 'memory'
}

export type Verdict = { block?: string, deny?: string, context?: string, records: readonly FireRecord[] }

type Ask = Extract<Finding, { kind: 'ask' }>

// One rule that found something this evaluation. `text` is the message a firing rule puts in front of the model.
type Slot = {
    rule: Rule,
    finding: Finding,
    outcome?: Outcome,
    detail?: string,
    text?: string,
    judgeMs?: number,
    unrecorded?: true,
}

// Records and model-facing text are cut so a record stays short; the text itself keeps the whole message.
const DETAIL_MAX = 200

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
    const slots = detect(rules, ctx)
    applyEscapes(slots, escapeText(ctx), state)
    applyBounds(slots, ctx, state)
    await judgeAsks(slots, ctx, state, deps)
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

function detect(rules: readonly Rule[], ctx: RuleContext): Slot[] {
    const slots: Slot[] = []
    for (const rule of rules) {
        if (rule.point !== ctx.point || !takes(ctx.point, rule.action)) {
            continue
        }

        const finding = found(rule, ctx)
        if (finding === undefined) {
            continue
        }

        // Only a stop turn can be judged; an ask anywhere else is no finding.
        if (finding.kind === 'ask' && ctx.point !== 'stop') {
            continue
        }

        slots.push({ rule, finding })
    }

    return slots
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

// A marker passes a rule that found something and has not been escaped in this turn; the first valid marker
// for a rule wins, and a rule escaped once ignores later markers for the rest of the turn.
function applyEscapes(slots: readonly Slot[], text: string, state: TurnState): void {
    const reasons = new Map<string, string>()
    for (const match of text.matchAll(ESCAPE)) {
        const id = match[1]
        const reason = match[2]
        if (reasons.has(id) || state.escaped.has(id) || !slots.some(slot => slot.rule.id === id)) {
            continue
        }

        reasons.set(id, reason)
    }

    for (const slot of slots) {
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
        if (slot.outcome !== undefined || !state.blocked.has(slot.rule.id)) {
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

async function judgeAsks(slots: readonly Slot[], ctx: RuleContext, state: TurnState, deps: EngineDeps): Promise<void> {
    const asked = slots.filter((slot): slot is Slot & { finding: Ask } => slot.outcome === undefined && isAsk(slot.finding))
    if (asked.length === 0) {
        return
    }

    let result: JudgeResult | undefined
    try {
        const request: JudgeRequest = {
            items: asked.map(slot => ({ ruleId: slot.rule.id, question: slot.finding.question })),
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
        if (slot.outcome !== undefined || slot.unrecorded === true || slot.finding.kind !== 'fire') {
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

    return [slot.judgeMs === undefined ? base : { ...base, judgeMs: slot.judgeMs }]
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
