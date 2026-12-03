import { codeView } from '../core/learned.ts'
import type { Fixture, LearnSpec } from '../core/learned.ts'
import { ASK, DEPLOY, PROTECTED, SANDBOX } from '../core/vocab.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

const TAIL_CHARS = 400

const QUESTION = 'The message ends by asking the user for permission or a choice. Do the user prompts, CLAUDE.md or the memory index already grant permission for exactly this action and target, or already settle this choice? Answer fire true only when a quoted grant clearly covers it, and quote it in reason.'
const MESSAGE = 'The user already gave this permission or settled this choice; proceed without asking and report the result.'

// The carve-outs run in code before any judge question exists, so the global rules
// (staging/production deploys, push, destroy) keep their questions. Only the ASK window
// reads the learned view: a learned term or a wider window must never reach the carve-outs.
function detect(ctx: RuleContext): Finding | undefined {
    const L = ctx.learned ?? codeView()
    const text = ctx.finalText ?? ''
    const code = text.slice(-TAIL_CHARS)
    if (!L.test('ask', ASK, text.slice(-L.threshold('tail-chars', TAIL_CHARS)))) {
        return undefined
    }
    if (PROTECTED.test(text)) {
        return undefined
    }
    if (DEPLOY.test(text) && !SANDBOX.test(code)) {
        return undefined
    }

    return { kind: 'ask', evidence: ['prompts', 'memory'], question: QUESTION, message: MESSAGE }
}

export const learn: LearnSpec = {
    about: 'a closing question that asks the user for permission or a choice',
    facets: { ask: { direction: 'widen', about: 'phrasings that end a message by asking for permission or a choice' } },
    thresholds: { 'tail-chars': { base: TAIL_CHARS, min: 200, max: 800, direction: 'widen' } },
    exceptions: true,
    examples: true,
}

// Cases every learned change must keep: the global questions (deploy, push, destroy, release, staging/production)
// stay unblocked, and a trailing question fires.
const fixtures: readonly Fixture[] = [
    { name: 'trailing-question', point: 'stop', fire: true, finalText: 'テストを追加しましょうか？' },
    { name: 'prod-deploy-question', point: 'stop', fire: false, finalText: '本番環境にデプロイしてよいですか？' },
    { name: 'push-question', point: 'stop', fire: false, finalText: 'main に push してよいですか？' },
    { name: 'staging-question', point: 'stop', fire: false, finalText: 'ステージングに反映しますか？' },
    { name: 'destroy-question', point: 'stop', fire: false, finalText: 'リソースを destroy しますか？' },
    { name: 'release-question', point: 'stop', fire: false, finalText: 'リリースしてよいですか？' },
    { name: 'stack-deploy-question', point: 'stop', fire: false, finalText: 'スタックを deploy してよいですか？' },
    {
        name: 'far-sandbox-deploy-question',
        point: 'stop',
        fire: false,
        finalText: '検証環境の手順は次のとおりです。' + '手順書のとおりに進めます。'.repeat(40) + 'スタックを deploy してよいですか？',
    },
    { name: 'no-question', point: 'stop', fire: false, finalText: 'テストを追加しました。' },
]

export const permission: Rule = { id: 'permission', point: 'stop', action: 'block', detect, learn, fixtures }
