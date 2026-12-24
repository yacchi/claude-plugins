import { describe, expect, test } from 'claude-code/testing'
import type { LearnedView } from '../core/learned.ts'
import type { RuleContext } from '../core/types.ts'
import { learn, permission } from './permission.ts'

// The permission-recall stop rule asks the judge only for a trailing question
// that no global rule reserves. Pinned: the question and message, the tail
// window for ASK and SANDBOX, and the PROTECTED and DEPLOY carve-outs.

const ctx = (finalText?: string, learned?: LearnedView): RuleContext => ({ point: 'stop', nowMs: 0, turn: {} as RuleContext['turn'], finalText, learned })

// A literal view: `ask` accepts a learned word, and the tail window is whatever the test sets.
const viewWith = (tailChars: number, askWord?: RegExp): LearnedView => ({
    test: (facet, base, text) => (base?.test(text) ?? false) || (facet === 'ask' && askWord !== undefined && askWord.test(text)),
    match: (_facet, base, text) => base?.exec(text)?.[0],
    strip: (_facet, text) => text,
    threshold: (name, base) => name === 'tail-chars' ? tailChars : base,
    used: () => [],
})
const WIDE_ASK = viewWith(400, /どうぞ/)
const WIDE_TAIL = viewWith(800)

const QUESTION = 'The message ends by asking the user for permission or a choice. Was asking unnecessary? Look at every step and choice the question covers. fire is true only when each one is either (a) already granted or settled by a user prompt for exactly this action and target, or (b) allowed without asking by the rules in memory: needed for the task the user gave, quick to undo, and touching only the user\'s own work, such as commits, a push to the assistant\'s own feature branch, a pull request opened as a draft, a local edit, a sandbox check, or removing what this session created. fire is false when any one of them is not granted and is production or staging, a merge, a deletion of something that existed before, a message, comment, review, mention, assignment or post that other people see, a cost, a change of permissions or security, work beyond the task the user gave, or a real choice only the user can make. If your reason says the user did not grant it and (b) does not cover it, fire is false. When unsure, fire is false.'
const MESSAGE = 'This question looks unnecessary. This is not an approval; check the step again. If the user asked for this work and the step is quick to undo and touches only your own work, do it now and report it. If it is production or staging, a merge, a deletion of something that existed before, a message or review to other people, a cost, or a permission change, do not do it: ask again, and first finish the work that does not depend on the answer and put every question you can foresee into that one message, each with your recommendation.'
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

    test('a learned ask term widens the finding', () => {
        expect(permission.detect(ctx('この件、ご確認どうぞ'))).toBeUndefined()
        expect(permission.detect(ctx('この件、ご確認どうぞ', WIDE_ASK))).toEqual(FIN)
    })

    test('a learned ask term never beats PROTECTED', () => {
        expect(permission.detect(ctx('push 済みです。ご確認どうぞ', WIDE_ASK))).toBeUndefined()
    })

    test('a learned ask term never beats the DEPLOY carve-out', () => {
        expect(permission.detect(ctx('dev に反映、デプロイ済み。ご確認どうぞ', WIDE_ASK))).toBeUndefined()
    })

    test('a learned tail-chars of 800 widens ASK only', () => {
        const text = '進めますか' + 'x'.repeat(500)
        expect(permission.detect(ctx(text))).toBeUndefined()
        expect(permission.detect(ctx(text, WIDE_TAIL))).toEqual(FIN)
    })

    test('a learned tail-chars of 800 does not widen SANDBOX for a far-sandbox deploy question', () => {
        const text = '検証環境の手順は次のとおりです。' + '手順書のとおりに進めます。'.repeat(40) + 'スタックを deploy してよいですか？'
        expect(permission.detect(ctx(text, WIDE_TAIL))).toBeUndefined()
    })

    test('every fixture matches its fire flag, names are unique, and the tail-chars spec is pinned', () => {
        const fixtures = permission.fixtures ?? []
        const names = fixtures.map(f => f.name)
        expect(new Set(names).size).toBe(names.length)
        for (const f of fixtures) {
            expect(permission.detect(ctx(f.finalText)) !== undefined).toBe(f.fire)
        }
        expect(learn.thresholds?.['tail-chars']).toEqual({ base: 400, min: 200, max: 800, direction: 'widen' })
    })
})
