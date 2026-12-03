// Data-defined rules: a RuleDef is the data a rule is made of, and defineRule turns it into a Rule. The patterns
// compile once here, so a detect call never recompiles them or carries regex state from one call to the next.
// detect fails open: an error in it is no finding, because a broken guard must not break the session it guards.
import { codeView } from './learned.ts'
import type { Direction, Fixture, LearnSpec, LearnedView } from './learned.ts'
import type { Evidence, Finding, Rule, RuleContext } from './types.ts'

export type TextMatch = { facet: string, window: 'head' | 'tail', chars: number }
export type RuleDef = {
    id: string,
    about: string,
    vocab: Readonly<Record<string, { pattern: string, direction: Direction, about: string }>>,  // each facet's code pattern, flag 'i'
    prompt?: TextMatch,            // must match a window of the human turn's opening prompt (ctx.turn.prompt)
    final?: TextMatch,             // must match a window of the final message
    firstReply?: true,             // only when (ctx.replyIndex ?? 1) === 1
    unlessFinal?: TextMatch,       // a match in this window of the final message cancels
    unlessCall?: string,           // a facet: a turn entry whose call text matches it cancels
    ask?: { question: string, evidence: readonly Evidence[] },  // absent: a 'fire' finding
    message: string,
    fixtures: readonly Fixture[],
}

const win = (m: TextMatch, text: string): string => m.window === 'head' ? text.slice(0, m.chars) : text.slice(-m.chars)

export function defineRule(def: RuleDef): Rule {
    const patterns = new Map<string, RegExp>()
    const facets: Record<string, { direction: Direction, about: string }> = {}
    for (const [facet, v] of Object.entries(def.vocab)) {
        patterns.set(facet, new RegExp(v.pattern, 'i'))
        facets[facet] = { direction: v.direction, about: v.about }
    }
    const pattern = (facet: string): RegExp | undefined => patterns.get(facet)

    const learn: LearnSpec = {
        about: def.about,
        facets,
        exceptions: true,
        ...(def.ask === undefined ? {} : { examples: true }),
    }

    // Returns the finding, or undefined when a check cancels it. The checks run in order and stop at the first
    // that cancels, so a later check never records a learned id into the view.
    function detect(ctx: RuleContext): Finding | undefined {
        try {
            const L: LearnedView = ctx.learned ?? codeView()
            if (def.firstReply === true && (ctx.replyIndex ?? 1) !== 1) {
                return undefined
            }
            if (def.prompt !== undefined && !L.test(def.prompt.facet, pattern(def.prompt.facet), win(def.prompt, ctx.turn.prompt))) {
                return undefined
            }
            const finalText = ctx.finalText ?? ''
            if (def.final !== undefined && !L.test(def.final.facet, pattern(def.final.facet), win(def.final, finalText))) {
                return undefined
            }
            if (def.unlessFinal !== undefined && L.test(def.unlessFinal.facet, pattern(def.unlessFinal.facet), win(def.unlessFinal, finalText))) {
                return undefined
            }
            const call = def.unlessCall
            if (call !== undefined && ctx.turn.entries.some(e => L.test(call, pattern(call), e.tool + ' ' + (e.command ?? e.filePath ?? '')))) {
                return undefined
            }
            if (def.ask !== undefined) {
                return { kind: 'ask', question: def.ask.question, message: def.message, evidence: def.ask.evidence }
            }

            return { kind: 'fire', message: def.message }
        } catch {
            return undefined
        }
    }

    return { id: def.id, point: 'stop', action: 'block', managed: true, fixtures: def.fixtures, learn, detect }
}
