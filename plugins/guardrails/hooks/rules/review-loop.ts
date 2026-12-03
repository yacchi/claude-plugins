import { REVIEW_AGENT } from '../core/vocab.ts'
import type { Entry } from '../core/ledger.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

// A main-loop review loop (review, edit, review, ...) once ran to round 25 inside one human turn.
// Counting rounds from the recorded calls keeps the cap in the code, not in a prompt the model can skip.
export const MAX_ROUNDS = 4

const CHANGE_TOOLS = new Set(['Edit', 'Write', 'MultiEdit', 'NotebookEdit'])
const GIT_CHANGE = /\bgit\s+(commit|push)\b/

function isReviewSpawn(e: Entry): boolean {
    return (e.tool === 'Agent' || e.tool === 'Task') && REVIEW_AGENT.test(`${e.subagentType ?? ''} ${e.description ?? ''}`)
}

function isChange(e: Entry): boolean {
    return CHANGE_TOOLS.has(e.tool) || (e.tool === 'Bash' && GIT_CHANGE.test(e.command ?? ''))
}

function detect(ctx: RuleContext): Finding | undefined {
    const pending = ctx.pending
    if (!pending || !isReviewSpawn(pending)) return undefined

    // A spawn with no change since the previous one is a parallel reviewer and shares its round.
    let rounds = 0
    let changed = false
    for (const e of ctx.turn.entries) {
        if (isReviewSpawn(e)) {
            if (rounds === 0 || changed) rounds += 1
            changed = false
        } else if (isChange(e)) {
            changed = true
        }
    }

    const n = (rounds === 0 || changed) ? rounds + 1 : rounds
    if (n <= MAX_ROUNDS) return undefined
    return {
        kind: 'fire',
        message: `This would be review round ${n} in this turn; stop iterating and give the user the open findings by severity and a recommendation (merge, keep open, or one more round).`,
    }
}

export const reviewLoop: Rule = { id: 'review-loop', point: 'tool', action: 'block', detect }
