import { describe, expect, test } from 'claude-code/testing'
import type { Entry } from '../core/ledger.ts'
import type { RuleContext } from '../core/types.ts'
import { EMPTY_LAYER, codeView, snapshotOf, viewFor } from '../core/learned.ts'
import type { LearnedEntry } from '../core/learned.ts'
import { completion } from './completion.ts'

const entry = (tool: string, fields: Partial<Entry> = {}): Entry => ({ tool, isError: false, startMs: 0, ...fields })

const stop = (entries: Entry[], finalText?: string): RuleContext => ({
    point: 'stop',
    nowMs: 0,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries },
    finalText,
})

const viewWith = (...entries: LearnedEntry[]) => viewFor(snapshotOf({ version: 1, entries, stages: {} }, EMPTY_LAYER), completion)
const vocab = (id: string, facet: string, pattern: string): LearnedEntry => ({ id, rule: 'completion', kind: 'vocab', facet, pattern, reason: 'generic case', appliedMs: 1 })
const threshold = (id: string, value: number): LearnedEntry => ({ id, rule: 'completion', kind: 'threshold', facet: 'claim-window', value, reason: 'generic case', appliedMs: 1 })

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

    test('a learned claim phrase makes a finding the code alone does not', () => {
        const edit = [entry('Edit', { filePath: 'src/a.ts' })]
        expect(completion.detect(stop(edit, 'ひととおり仕上げました。'))).toBeUndefined()
        const view = viewWith(vocab('c1', 'claim', '仕上げました'))
        const finding = completion.detect({ ...stop(edit, 'ひととおり仕上げました。'), learned: view })
        expect(finding?.message.startsWith('The final message claims "仕上げました" but no re-run, test, build or check')).toBe(true)
        expect(view.used()).toEqual(['c1'])
    })

    test('a learned not-claim phrase removes a claim the code alone would quote', () => {
        const edit = [entry('Edit', { filePath: 'src/a.ts' })]
        expect(completion.detect(stop(edit, '確認済みかどうかは未確認です。'))?.message.startsWith('The final message claims "確認済み"')).toBe(true)
        const view = viewWith(vocab('n1', 'not-claim', '確認済みかどうか'))
        expect(completion.detect({ ...stop(edit, '確認済みかどうかは未確認です。'), learned: view })).toBeUndefined()
        expect(view.used()).toEqual(['n1'])
    })

    test('the not-claim span is stripped before the claim is searched', () => {
        const edit = [entry('Edit', { filePath: 'src/a.ts' })]
        const text = '確認済みかどうかは未確認です。修正しました。'
        const view = viewWith(vocab('n1', 'not-claim', '確認済みかどうか'))
        const finding = completion.detect({ ...stop(edit, text), learned: view })
        expect(finding?.message.startsWith('The final message claims "修正しました"')).toBe(true)
        expect(completion.detect(stop(edit, text))?.message.startsWith('The final message claims "確認済み"')).toBe(true)
    })

    test('a learned doc-path pattern makes an edit a non-change', () => {
        const edit = [entry('Edit', { filePath: '/w/repo/docs/guide.adoc' })]
        expect(completion.detect(stop(edit, '修正しました。'))).toBeDefined()
        const view = viewWith(vocab('d1', 'doc-path', '\\.adoc$'))
        expect(completion.detect({ ...stop(edit, '修正しました。'), learned: view })).toBeUndefined()
        expect(view.used()).toEqual(['d1'])
    })

    test('a learned change-bash pattern makes a command a change', () => {
        const calls = [entry('Bash', { command: 'rsync -a dist/ example.com:/srv/app' })]
        expect(completion.detect(stop(calls, '反映しました。'))).toBeUndefined()
        const view = viewWith(vocab('b1', 'change-bash', '\\brsync\\b'))
        expect(completion.detect({ ...stop(calls, '反映しました。'), learned: view })).toEqual({
            kind: 'ask',
            evidence: [],
            question: Q,
            message: 'The final message claims "反映しました" but no re-run, test, build or check ran after the last change (Bash: rsync -a dist/ example.com:/srv/app). Run it now and report what you observed.',
        })
    })

    test('a learned verify-bash pattern satisfies a local claim', () => {
        const calls = [entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'make ci' })]
        expect(completion.detect(stop(calls, '修正しました。'))).toBeDefined()
        const view = viewWith(vocab('v1', 'verify-bash', '\\bmake\\s+ci\\b'))
        expect(completion.detect({ ...stop(calls, '修正しました。'), learned: view })).toBeUndefined()
        expect(view.used()).toEqual(['v1'])
    })

    test('a learned remote-bash pattern satisfies a push claim', () => {
        const calls = [entry('Bash', { command: 'git push origin feature/x' }), entry('Bash', { command: 'hub ci-status' })]
        expect(completion.detect(stop(calls, 'プッシュしました。'))).toBeDefined()
        const view = viewWith(vocab('r1', 'remote-bash', '\\bhub\\s+ci-status\\b'))
        expect(completion.detect({ ...stop(calls, 'プッシュしました。'), learned: view })).toBeUndefined()
    })

    test('a learned verify-bash pattern does not satisfy a push claim', () => {
        const calls = [entry('Bash', { command: 'git push origin feature/x' }), entry('Bash', { command: 'make ci' })]
        const view = viewWith(vocab('v1', 'verify-bash', '\\bmake\\s+ci\\b'))
        const finding = completion.detect({ ...stop(calls, 'プッシュしました。'), learned: view })
        expect(finding?.message).toContain('remote check (gh pr checks, gh pr view or gh run view)')
        expect(view.used()).toEqual([])
    })

    test('a learned observe-bash pattern satisfies a deploy claim and a local claim', () => {
        const deploy = [entry('Bash', { command: 'pnpm run deploy' }), entry('Bash', { command: 'http GET https://example.com/health' })]
        expect(completion.detect(stop(deploy, 'デプロイしました。'))).toBeDefined()
        const view = viewWith(vocab('o1', 'observe-bash', '\\bhttp\\s+GET\\b'))
        expect(completion.detect({ ...stop(deploy, 'デプロイしました。'), learned: view })).toBeUndefined()

        const local = [entry('Edit', { filePath: 'src/a.ts' }), entry('Bash', { command: 'http GET https://example.com/health' })]
        expect(completion.detect({ ...stop(local, '修正しました。'), learned: viewWith(vocab('o1', 'observe-bash', '\\bhttp\\s+GET\\b')) })).toBeUndefined()
    })

    test('the inline verify-after-change check stays code-only', () => {
        const view = viewWith(vocab('v1', 'verify-bash', '\\bmake\\s+ci\\b'))
        expect(completion.detect({ ...stop([entry('Bash', { command: 'git commit -m wip && make ci' })], 'Done.'), learned: view })).toBeDefined()
    })

    test('the claim window threshold can be widened and narrowed by a learned value', () => {
        const edit = [entry('Edit', { filePath: 'src/a.ts' })]
        expect(completion.detect(stop(edit, '修正しました。' + 'x'.repeat(2000)))).toBeUndefined()
        const wide = viewWith(threshold('t1', 2500))
        expect(completion.detect({ ...stop(edit, '修正しました。' + 'x'.repeat(2000)), learned: wide })).toBeDefined()
        expect(wide.used()).toContain('t1')

        expect(completion.detect(stop(edit, '修正しました。' + 'x'.repeat(1000)))).toBeDefined()
        expect(completion.detect({ ...stop(edit, '修正しました。' + 'x'.repeat(1000)), learned: viewWith(threshold('t2', 800)) })).toBeUndefined()
    })

    test('a learned entry of another rule changes nothing', () => {
        const other: LearnedEntry = { id: 'p1', rule: 'permission', kind: 'vocab', facet: 'claim', pattern: '仕上げました', reason: 'generic case', appliedMs: 1 }
        expect(completion.detect({ ...stop([entry('Edit', { filePath: 'src/a.ts' })], 'ひととおり仕上げました。'), learned: viewWith(other) })).toBeUndefined()
    })

    test('every fixture holds with no learned view and with the code-only view', () => {
        const fixtures = completion.fixtures ?? []
        expect(fixtures.filter((f) => f.fire).length).toBe(6)
        expect(fixtures.filter((f) => !f.fire).length).toBe(3)
        for (const f of fixtures) {
            const entries = (f.calls ?? []).map((call) => ({ ...call, startMs: call.startMs ?? 0, isError: call.isError ?? false }))
            const ctx: RuleContext = { point: 'stop', nowMs: 0, turn: { humanTurn: 1, startedMs: 0, prompt: '', entries }, finalText: f.finalText }
            expect(completion.detect(ctx) !== undefined).toBe(f.fire)
            expect(completion.detect({ ...ctx, learned: codeView() }) !== undefined).toBe(f.fire)
        }
    })
})
