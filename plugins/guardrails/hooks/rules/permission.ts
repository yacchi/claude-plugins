import { codeView } from '../core/learned.ts'
import type { Fixture, LearnSpec } from '../core/learned.ts'
import { ASK, DEPLOY, PROTECTED, SANDBOX } from '../core/vocab.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

const TAIL_CHARS = 400

const QUESTION = 'The message ends by asking the user for permission or a choice. Was asking unnecessary? Look at every step and choice the question covers. fire is true only when each one is either (a) already granted or settled by a user prompt for exactly this action and target, or (b) allowed without asking by the rules in memory: needed for the task the user gave, quick to undo, and touching only the user\'s own work, such as commits, a push to the assistant\'s own feature branch, a pull request opened as a draft, a local edit, a sandbox check, or removing what this session created. fire is false when any one of them is not granted and is production or staging, a merge, a deletion of something that existed before, a message, comment, review, mention, assignment or post that other people see, a cost, a change of permissions or security, work beyond the task the user gave, or a real choice only the user can make. If your reason says the user did not grant it and (b) does not cover it, fire is false. When unsure, fire is false.'
// The judge can be wrong, so the message never says the user approved: it sends the model back to check the step.
const MESSAGE = 'This question looks unnecessary. This is not an approval; check the step again. If the user asked for this work and the step is quick to undo and touches only your own work, do it now and report it. If it is production or staging, a merge, a deletion of something that existed before, a message or review to other people, a cost, or a permission change, do not do it: ask again, and first finish the work that does not depend on the answer and put every question you can foresee into that one message, each with your recommendation.'

// A push the message says it will not do, or a push of a feature branch, is not the push the global rules reserve.
const NOT_DONE = /(?:push|プッシュ|デプロイ|deploy|公開|リリース|release)[^。\n）)]{0,30}(?:しません|していません|行いません)/gi
const OWN_PUSH = /(?:feature|hotfix)\/[\w./-]+`?\s*を\s*(?:push|プッシュ)/gi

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
    const asked = text.replace(NOT_DONE, '').replace(OWN_PUSH, '')
    if (PROTECTED.test(asked)) {
        return undefined
    }
    if (DEPLOY.test(asked) && !SANDBOX.test(code)) {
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
    { name: 'own-branch-push-question', point: 'stop', fire: true, finalText: 'ブランチ `feature/a-b` を push して、下書き PR を作ってよいですか？' },
    { name: 'own-branch-force-push-question', point: 'stop', fire: false, finalText: 'ブランチ `feature/a-b` を push --force してよいですか？' },
    { name: 'commit-without-push-question', point: 'stop', fire: true, finalText: '手元のブランチにコミットしてよいですか？（push とデプロイはしません）' },
    { name: 'no-question', point: 'stop', fire: false, finalText: 'テストを追加しました。' },
]

export const permission: Rule = { id: 'permission', point: 'stop', action: 'block', detect, learn, fixtures }
