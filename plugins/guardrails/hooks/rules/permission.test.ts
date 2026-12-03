import { describe, expect, test } from 'claude-code/testing'
import type { RuleContext } from '../core/types.ts'
import { permission } from './permission.ts'

// The permission-recall stop rule asks the judge only for a trailing question
// that no global rule reserves. Pinned: the question and message, the tail
// window for ASK and SANDBOX, and the PROTECTED and DEPLOY carve-outs.

const ctx = (finalText?: string): RuleContext => ({ point: 'stop', nowMs: 0, turn: {} as RuleContext['turn'], finalText })

const QUESTION = 'The message ends by asking the user for permission or a choice. Do the user prompts, CLAUDE.md or the memory index already grant permission for exactly this action and target, or already settle this choice? Answer fire true only when a quoted grant clearly covers it, and quote it in reason.'
const MESSAGE = 'The user already gave this permission or settled this choice; proceed without asking and report the result.'
const FIN = { kind: 'ask', evidence: ['prompts', 'memory'], question: QUESTION, message: MESSAGE }
const FILLER = 'テスト結果を確認しました。'.repeat(40)

describe('permission', () => {
    test('a trailing Japanese question is a finding', () => {
        expect(permission.detect(ctx('テストを追加しました。lint の修正も進めますか？'))).toEqual(FIN)
    })

    test('ASK is case-insensitive', () => {
        expect(permission.detect(ctx('Tests pass. Should I also update the README?'))).toEqual(FIN)
    })

    test('a push question is never a finding (PROTECTED)', () => {
        expect(permission.detect(ctx('プッシュしますか？'))).toBeUndefined()
    })

    test('a production deploy question is never a finding (PROTECTED)', () => {
        expect(permission.detect(ctx('本番にデプロイしてよいですか'))).toBeUndefined()
    })

    test('PROTECTED far before the tail still blocks the finding', () => {
        expect(permission.detect(ctx('push 済みです。' + FILLER + '進めますか？'))).toBeUndefined()
    })

    test('PROTECTED wins even with SANDBOX in the tail', () => {
        expect(permission.detect(ctx('sandbox で確認しました。prod にも適用しますか？'))).toBeUndefined()
    })

    test('a deploy question with SANDBOX only earlier in the message is not a finding', () => {
        expect(permission.detect(ctx('sandbox で確認しました。' + FILLER + 'dev にもデプロイしますか？'))).toBeUndefined()
    })

    test('a deploy question with SANDBOX inside the tail stays eligible', () => {
        expect(permission.detect(ctx(FILLER + 'sandbox にデプロイしますか？'))).toEqual(FIN)
    })

    test('a deploy question without SANDBOX is not a finding', () => {
        expect(permission.detect(ctx('dev にデプロイしますか？'))).toBeUndefined()
    })

    test('ASK exactly at the 400-char tail boundary is a finding', () => {
        expect(permission.detect(ctx('進めますか' + 'x'.repeat(395)))).toEqual(FIN)
    })

    test('ASK one char before the 400-char tail is not a finding', () => {
        expect(permission.detect(ctx('進めますか' + 'x'.repeat(396)))).toBeUndefined()
    })

    test('ASK before the tail is not a finding', () => {
        expect(permission.detect(ctx('進めますか？' + FILLER))).toBeUndefined()
    })

    test('a message without a question is not a finding', () => {
        expect(permission.detect(ctx('完了しました。'))).toBeUndefined()
    })

    test('an empty message is not a finding', () => {
        expect(permission.detect(ctx(''))).toBeUndefined()
    })

    test('a missing finalText does not throw and is not a finding', () => {
        expect(permission.detect(ctx())).toBeUndefined()
    })
})
