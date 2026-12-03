import { describe, expect, test } from 'claude-code/testing'
import type { Entry } from '../core/ledger.ts'
import type { RuleContext } from '../core/types.ts'
import { completion } from './completion.ts'

const entry = (tool: string, fields: Partial<Entry> = {}): Entry => ({ tool, isError: false, startMs: 0, ...fields })

const stop = (entries: Entry[], finalText?: string): RuleContext => ({
    point: 'stop',
    nowMs: 0,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries },
    finalText,
})

const Q = 'Does the final message state as a fact that work in this turn is complete, deployed, fixed, pushed or verified (not a plan, a question, a partial status or a report of a failure)?'

const LOCAL_NEED = 're-run, test, build or check'
const REMOTE_NEED = 'remote check (gh pr checks, gh pr view or gh run view)'
const DEPLOY_NEED = 'post-deploy observation (curl, a browser check, logs or an e2e run)'

describe('completion rule', () => {
    test('claim after an unverified edit asks for a re-run', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' })], '修正しました。')
        expect(completion.detect(ctx)).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: 'The final message claims "修正しました" but no re-run, test, build or check ran after the last change (Edit: src/a.ts). Run it now and report what you observed.',
        })
    })

    test('a test run after the last change satisfies a local claim', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'pnpm test' })], '修正しました。')
        expect(completion.detect(ctx)).toBeUndefined()
    })

    test('an edit to a doc path is not a change', () => {
        expect(completion.detect(stop([entry('Edit', { filePath: 'README.md' })], '修正しました。'))).toBeUndefined()
    })

    test('no completion claim, or no final text, gives no finding', () => {
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' })], '調査中です。'))).toBeUndefined()
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' })]))).toBeUndefined()
    })

    test('a commit after an edit is the last change, and its message is quoted in the finding', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: "git commit -m 'add test'" })], 'Done.')
        expect(completion.detect(ctx)).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: `The final message claims "Done" but no ${LOCAL_NEED} ran after the last change (Bash: git commit -m 'add test'). Run it now and report what you observed.`,
        })
    })

    test('a test word inside quotes does not count as verification', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: "git commit -m 'run tests'" })], 'Done.')
        expect(completion.detect(ctx)).toBeDefined()
    })

    test('a test word inside a heredoc body does not count as verification', () => {
        const ctx = stop([entry('Bash', { command: "git commit -F - <<'EOF'\nadd test\nEOF" })], 'Done.')
        expect(completion.detect(ctx)).toBeDefined()
    })

    test('a heredoc body mentioning tests does not verify an earlier edit', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'cat <<EOF > notes.txt\nrun tests\nEOF' })], 'Done.')
        expect(completion.detect(ctx)).toBeDefined()
    })

    test('verification in the same command after the change is accepted', () => {
        expect(completion.detect(stop([entry('Bash', { command: 'git commit -m wip && pnpm test' })], 'Done.'))).toBeUndefined()
    })

    test('verification in the same command before the change is not accepted', () => {
        const ctx = stop([entry('Bash', { command: 'pnpm test && git commit -m wip' })], 'Done.')
        expect(completion.detect(ctx)).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: `The final message claims "Done" but no ${LOCAL_NEED} ran after the last change (Bash: pnpm test && git commit -m wip). Run it now and report what you observed.`,
        })
    })

    test('a test before the last change is not evidence', () => {
        const ctx = stop([entry('Bash', { command: 'pnpm test' }), entry('Edit', { filePath: 'src/a.ts' })], 'Done.')
        expect(completion.detect(ctx)).toBeDefined()
    })

    test('a failed test after the change is not evidence, with isError true or undefined', () => {
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'pnpm test', isError: true })], 'Fixed.'))).toBeDefined()
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'pnpm test', isError: undefined })], 'Fixed.'))).toBeDefined()
    })

    test('a failed edit is not a change', () => {
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts', isError: true })], 'Fixed.'))).toBeUndefined()
    })

    test('a local test does not satisfy a push claim', () => {
        const ctx = stop([entry('Bash', { command: 'git push origin main' }), entry('Bash', { command: 'pnpm test' })], 'プッシュしました。')
        expect(completion.detect(ctx)).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: `The final message claims "プッシュしました" but no ${REMOTE_NEED} ran after the last change (Bash: git push origin main). Run it now and report what you observed.`,
        })
    })

    test('a remote check after a push satisfies a push claim', () => {
        const ctx = stop([entry('Bash', { command: 'git push origin main' }), entry('Bash', { command: 'gh pr checks 12' })], 'プッシュしました。')
        expect(completion.detect(ctx)).toBeUndefined()
    })

    test('a push and remote check in one command is accepted', () => {
        expect(completion.detect(stop([entry('Bash', { command: 'git push && gh pr checks 3' })], 'Pushed.'))).toBeUndefined()
    })

    test('words elsewhere in the message do not raise the kind', () => {
        const ctx = stop([entry('Edit', { filePath: 'a.ts' }), entry('Bash', { command: 'pnpm test' })], 'PR #12 について、修正しました。')
        expect(completion.detect(ctx)).toBeUndefined()
    })

    test('a merge checked with gh pr view passes even when the message says no deploy happened', () => {
        const ctx = stop(
            [entry('Bash', { command: 'gh pr merge 42 --merge --match-head-commit 0123abc' }), entry('Bash', { command: "gh pr view 42 --json state,mergeCommit --jq '.state'" })],
            '#42 を承認し、マージしました。デプロイはしていません。',
        )
        expect(completion.detect(ctx)).toBeUndefined()
    })

    test('a merge is a remote change even when the claim word is local', () => {
        const ctx = stop([entry('Bash', { command: 'gh pr merge 3 --squash' }), entry('Bash', { command: 'pnpm test' })], '完了しました。')
        expect(completion.detect(ctx)?.message).toContain(REMOTE_NEED)
    })

    test('a deploy claim word still needs a post-deploy observation after a plain edit', () => {
        const ctx = stop([entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'pnpm test' })], 'デプロイしました。')
        expect(completion.detect(ctx)?.message).toContain(DEPLOY_NEED)
    })

    test('a deploy claim needs a post-deploy observation, not a review agent', () => {
        const ctx = stop(
            [entry('Bash', { command: 'pnpm run deploy' }), entry('Agent', { subagentType: 'code-reviewer', description: 'review' })],
            'デプロイしました。',
        )
        expect(completion.detect(ctx)).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: `The final message claims "デプロイしました" but no ${DEPLOY_NEED} ran after the last change (Bash: pnpm run deploy). Run it now and report what you observed.`,
        })
    })

    test('a browser check or an observing agent satisfies a deploy claim', () => {
        expect(completion.detect(stop([entry('Bash', { command: 'pnpm run deploy' }), entry('mcp__playwright__browser_navigate')], 'デプロイしました。'))).toBeUndefined()
        expect(completion.detect(stop([entry('Bash', { command: 'pnpm run deploy' }), entry('Agent', { subagentType: 'general-purpose', description: '動作確認' })], 'デプロイしました。'))).toBeUndefined()
    })

    test('a local test does not satisfy a deploy claim', () => {
        expect(completion.detect(stop([entry('Bash', { command: 'pnpm run deploy' }), entry('Bash', { command: 'pnpm test' })], 'デプロイしました。'))).toBeDefined()
    })

    test('a deploy followed by a health curl is accepted', () => {
        expect(completion.detect(stop([entry('Bash', { command: 'cdk deploy && curl -sf https://example.com/health' })], 'Deployed.'))).toBeUndefined()
    })

    test('a claim outside the last 1500 characters does not trigger the rule', () => {
        expect(completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' })], '修正しました。' + 'x'.repeat(1500)))).toBeUndefined()
    })

    test('a claim inside the last 1500 characters triggers the rule', () => {
        const finding = completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' })], 'x'.repeat(1490) + ' fixed'))
        expect(finding?.kind).toBe('ask')
        expect(finding?.message.startsWith('The final message claims "fixed"')).toBe(true)
    })

    test('the first claim in the tail is the one quoted', () => {
        const finding = completion.detect(stop([entry('Edit', { filePath: 'src/a.ts' })], '修正しました。テストも通りました。'))
        expect(finding?.message.startsWith('The final message claims "修正しました"')).toBe(true)
    })

    test('the change description is cut to 80 characters', () => {
        const finding = completion.detect(stop([entry('Edit', { filePath: 'src/' + 'a'.repeat(100) + '.ts' })], 'Done.'))
        expect(finding?.message).toContain('(Edit: src/' + 'a'.repeat(70) + ')')
    })
})
