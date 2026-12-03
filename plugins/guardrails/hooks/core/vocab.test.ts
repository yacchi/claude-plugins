import { describe, expect, test } from 'claude-code/testing'
import { ASK, CLAIM, DEPLOY, ESCAPE, PROTECTED, REVIEW_AGENT, SANDBOX, WAIT_BASH, WAIT_TOOL } from './vocab.ts'

// The vocabulary is the contract every rule is judged by. Pinned: the sample
// phrases each pattern must catch or ignore, and the escape marker's global
// flag, which makes repeated test() calls on one regex unreliable.

describe('CLAIM', () => {
    test('matches a completion claim in Japanese or English', () => {
        expect(CLAIM.test('デプロイしました')).toBe(true)
        expect(CLAIM.test('All tests pass')).toBe(true)
    })

    test('does not match unfinished work', () => {
        expect(CLAIM.test('まだ完了していない作業')).toBe(false)
    })
})

describe('ASK', () => {
    test('matches a closing question that asks for leave or a choice', () => {
        expect(ASK.test('進めてよいですか？')).toBe(true)
        expect(ASK.test('Shall I merge it?')).toBe(true)
    })

    test('does not match a plain report', () => {
        expect(ASK.test('ここまでの結果です。')).toBe(false)
    })
})

describe('PROTECTED', () => {
    test('matches a reserved action', () => {
        expect(PROTECTED.test('本番に反映')).toBe(true)
        expect(PROTECTED.test('--force')).toBe(true)
    })

    test('does not match a word that merely contains a reserved word', () => {
        expect(PROTECTED.test('enforcement')).toBe(false)
    })
})

describe('WAIT_BASH', () => {
    test('matches a sleep or a watch command', () => {
        expect(WAIT_BASH.test('sleep 30 && gh run view 1')).toBe(true)
        expect(WAIT_BASH.test('gh run watch 12')).toBe(true)
    })

    test('does not match an echoed sleep', () => {
        expect(WAIT_BASH.test('echo sleep')).toBe(false)
    })
})

describe('WAIT_TOOL', () => {
    test('matches the exact wait tool name only', () => {
        expect(WAIT_TOOL.test('Poll')).toBe(true)
        expect(WAIT_TOOL.test('Polling')).toBe(false)
    })
})

describe('ESCAPE', () => {
    test('captures the rule id and the reason from a marker', () => {
        const [first] = [...'[guardrails:completion: CI not set up]'.matchAll(ESCAPE)]
        expect(first?.[1]).toBe('completion')
        expect(first?.[2]).toBe('CI not set up')
    })

    test('yields no match for a marker with an empty reason', () => {
        expect([...'[guardrails:completion: ]'.matchAll(ESCAPE)]).toHaveLength(0)
    })

    test('keeps the global flag so repeated scans need matchAll, not test()', () => {
        expect(ESCAPE.flags).toContain('g')
    })
})

describe('DEPLOY and SANDBOX', () => {
    test('a deploy question is recognised and a sandbox name is recognised', () => {
        expect(DEPLOY.test('sandbox にデプロイしますか？')).toBe(true)
        expect(SANDBOX.test('sandbox にデプロイしますか？')).toBe(true)
        expect(SANDBOX.test('本番にデプロイしますか？')).toBe(false)
    })
})

describe('REVIEW_AGENT', () => {
    test('matches a review spawn and ignores an exploration spawn', () => {
        expect(REVIEW_AGENT.test('code-reviewer x')).toBe(true)
        expect(REVIEW_AGENT.test('explore x')).toBe(false)
    })
})
