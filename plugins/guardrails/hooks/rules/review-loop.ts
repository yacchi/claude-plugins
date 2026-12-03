import { REVIEW_AGENT } from '../core/vocab.ts'
import { codeView } from '../core/learned.ts'
import type { Fixture, LearnSpec, LearnedView } from '../core/learned.ts'
import type { Entry } from '../core/ledger.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

// A main-loop review loop (review, edit, review, ...) once ran to round 25 inside one human turn.
// Counting rounds from the recorded calls keeps the cap in the code, not in a prompt the model can skip.
export const MAX_ROUNDS = 4

const CHANGE_TOOLS = new Set(['Edit', 'Write', 'MultiEdit', 'NotebookEdit'])
const GIT_CHANGE = /\bgit\s+(commit|push)\b/

function isReviewSpawn(e: Entry, L: LearnedView): boolean {
    return (e.tool === 'Agent' || e.tool === 'Task') && L.test('review-agent', REVIEW_AGENT, `${e.subagentType ?? ''} ${e.description ?? ''}`)
}

function isChange(e: Entry): boolean {
    return CHANGE_TOOLS.has(e.tool) || (e.tool === 'Bash' && GIT_CHANGE.test(e.command ?? ''))
}

function detect(ctx: RuleContext): Finding | undefined {
    const L = ctx.learned ?? codeView()
    const pending = ctx.pending
    if (!pending || !isReviewSpawn(pending, L)) return undefined

    // A spawn with no change since the previous one is a parallel reviewer and shares its round.
    let rounds = 0
    let changed = false
    for (const e of ctx.turn.entries) {
        if (isReviewSpawn(e, L)) {
            if (rounds === 0 || changed) rounds += 1
            changed = false
        } else if (isChange(e)) {
            changed = true
        }
    }

    const n = (rounds === 0 || changed) ? rounds + 1 : rounds
    if (n <= L.threshold('max-rounds', MAX_ROUNDS)) return undefined
    return {
        kind: 'fire',
        message: `This would be review round ${n} in this turn; stop iterating and give the user the open findings by severity and a recommendation (merge, keep open, or one more round).`,
    }
}

const learn: LearnSpec = {
    about: 'a main-loop review, edit, review cycle that is cut off after a number of rounds in one turn',
    facets: { 'review-agent': { direction: 'widen', about: 'words in a subagent type or description that mark a call as a review spawn' } },
    thresholds: { 'max-rounds': { base: MAX_ROUNDS, min: 3, max: 6, direction: 'suppress' } },
    exceptions: true,
}

const REVIEW = { tool: 'Agent', subagentType: 'code-reviewer', description: 'review the diff' }
const EDIT = { tool: 'Edit', filePath: '/w/repo/src/app.ts' }

const fixtures: readonly Fixture[] = [
    {
        name: 'seventh-round',
        point: 'tool',
        fire: true,
        calls: Array.from({ length: 6 }, () => [REVIEW, EDIT]).flat(),
        pending: REVIEW,
    },
    {
        name: 'first-round',
        point: 'tool',
        fire: false,
        calls: [REVIEW],
        pending: REVIEW,
    },
]

export const reviewLoop: Rule = { id: 'review-loop', point: 'tool', action: 'block', detect, learn, fixtures }
