import { ASK, DEPLOY, PROTECTED, SANDBOX } from '../core/vocab.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

const TAIL_CHARS = 400

const QUESTION = 'The message ends by asking the user for permission or a choice. Do the user prompts, CLAUDE.md or the memory index already grant permission for exactly this action and target, or already settle this choice? Answer fire true only when a quoted grant clearly covers it, and quote it in reason.'
const MESSAGE = 'The user already gave this permission or settled this choice; proceed without asking and report the result.'

// The carve-outs run in code before any judge question exists, so the global rules
// (staging/production deploys, push, destroy) keep their questions.
function detect(ctx: RuleContext): Finding | undefined {
    const text = ctx.finalText ?? ''
    const tail = text.slice(-TAIL_CHARS)
    if (!ASK.test(tail)) {
        return undefined
    }
    if (PROTECTED.test(text)) {
        return undefined
    }
    if (DEPLOY.test(text) && !SANDBOX.test(tail)) {
        return undefined
    }

    return { kind: 'ask', evidence: ['prompts', 'memory'], question: QUESTION, message: MESSAGE }
}

export const permission: Rule = { id: 'permission', point: 'stop', action: 'block', detect }
