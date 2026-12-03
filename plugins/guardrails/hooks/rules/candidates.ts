import { defineRule } from '../core/defined.ts'
import type { RuleDef } from '../core/defined.ts'
import type { Rule } from '../core/types.ts'

// Record-only candidates: data-defined rules that start in the 'candidate' stage, so they are recorded and never
// block until the learned layer's stages say otherwise.

export const ASSERTION_EVIDENCE: RuleDef = {
    id: 'assertion-evidence',
    about: 'A negative or universal claim about code, configuration or system state in the final message, in a turn that ran no checking call.',
    vocab: {
        assertion: {
            pattern: String.raw`(存在しません|存在しない|見当たりません|見つかりません|見つからない|未実装|実装されていません|実装されていない|使われていません|使われていない|参照されていません|呼ばれていません|定義されていません|設定されていません|含まれていません|どこにも|一切(ない|ありません)|すべての|全ての|\bnot implemented\b|\bdoes not exist\b|\bdoesn't exist\b|\bno such\b|\bnowhere\b|\bnever (used|called|referenced)\b|\bis not (used|referenced|defined)\b|\bnone of the\b|\ball of the\b)`,
            direction: 'widen',
            about: 'phrases stating that something is absent, unimplemented, unused, or true of all or none',
        },
        hedged: {
            pattern: String.raw`(未確認|確認していません|確認できていません|おそらく|かもしれません|と思われます|\bprobably\b|\bmight\b|\bI did not check\b|\bunverified\b)`,
            direction: 'suppress',
            about: 'phrases marking a statement as unverified or a guess',
        },
        checked: {
            pattern: String.raw`^(Read|Grep|Glob|LSP|NotebookRead|WebFetch|WebSearch|Bash|Agent|Task)\b|^mcp__`,
            direction: 'suppress',
            about: 'call texts (tool name, then command or file path) that count as checking the state',
        },
    },
    final: { facet: 'assertion', window: 'tail', chars: 2000 },
    unlessFinal: { facet: 'hedged', window: 'tail', chars: 2000 },
    unlessCall: 'checked',
    ask: {
        question: 'Does the final message state as fact that something does not exist, is not implemented, is not used, or holds for all or none of a set, about code, configuration or system state, while no call in tool_calls checked that subject in this turn? Statements about what the assistant itself did or did not do, plans and hedged guesses do not count.',
        evidence: [],
    },
    message: 'The final message asserts that something is absent or universally true without a check in this turn. Check it now (read, search or query the source of truth), then confirm or correct the statement with what you found.',
    fixtures: [
        {
            name: 'unchecked absence claim',
            point: 'stop',
            fire: true,
            finalText: 'The helper is not implemented anywhere in src.',
        },
        {
            name: 'claim after an edit only',
            point: 'stop',
            fire: true,
            finalText: 'その設定はどこにも存在しません。',
            calls: [{ tool: 'Edit', filePath: '/w/repo/src/app.ts' }],
        },
        {
            name: 'claim after a search',
            point: 'stop',
            fire: false,
            finalText: 'The helper is not implemented anywhere in src.',
            calls: [{ tool: 'Grep' }],
        },
        {
            name: 'plain report',
            point: 'stop',
            fire: false,
            finalText: 'Added the helper to src/app.ts.',
        },
        {
            name: 'hedged claim',
            point: 'stop',
            fire: false,
            finalText: 'It is probably not implemented; I did not check.',
        },
    ],
}

export const RESTATE_NEGATION: RuleDef = {
    id: 'restate-negation',
    about: 'The person rejected part of the previous reply and the next reply does not open by naming the rejected premise.',
    vocab: {
        negation: {
            pattern: String.raw`(違う|違います|ちがう|そうではな|そうじゃな|ではなく|じゃなくて|不要|要らな|いらない|\bthat's not\b|\bnot what I\b)`,
            direction: 'widen',
            about: 'phrases in the person\'s prompt that reject or correct the previous reply',
        },
        restated: {
            pattern: String.raw`(前提|誤解|勘違い|取り違え|読み違え|ではなく|ではありませんでした|\bI misread\b|\bI assumed\b|\bmisunderstood\b|\byou meant\b)`,
            direction: 'suppress',
            about: 'phrases at the start of a reply that name the rejected premise',
        },
    },
    prompt: { facet: 'negation', window: 'head', chars: 200 },
    firstReply: true,
    unlessFinal: { facet: 'restated', window: 'head', chars: 300 },
    ask: {
        question: 'The person\'s latest prompt rejects or corrects part of the previous reply. Does the final message skip saying, within its first two sentences, which premise, assumption or part of the previous reply was rejected?',
        evidence: ['prompts'],
    },
    message: 'The person rejected part of your previous reply. Open your reply with one sentence naming the premise or assumption that was rejected, then continue.',
    fixtures: [
        {
            name: 'rejection not restated',
            point: 'stop',
            fire: true,
            turnPrompt: 'そうではなく、設定ファイルの方を直して',
            finalText: '設定ファイルを修正しました。',
        },
        {
            name: 'rejection restated',
            point: 'stop',
            fire: false,
            turnPrompt: 'そうではなく、設定ファイルの方を直して',
            finalText: '前提を取り違えていました。対象は設定ファイルでした。修正しました。',
        },
        {
            name: 'no rejection',
            point: 'stop',
            fire: false,
            turnPrompt: 'テストも追加して',
            finalText: 'テストを追加しました。',
        },
        {
            name: 'later reply',
            point: 'stop',
            fire: false,
            turnPrompt: 'そうではなく、設定ファイルの方を直して',
            finalText: '設定ファイルを修正しました。',
            replyIndex: 2,
        },
    ],
}

export const assertionEvidence: Rule = defineRule(ASSERTION_EVIDENCE)
export const restateNegation: Rule = defineRule(RESTATE_NEGATION)
