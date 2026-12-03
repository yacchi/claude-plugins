import { CLAIM } from '../core/vocab.ts'
import { codeView } from '../core/learned.ts'
import type { Fixture, LearnSpec, LearnedView } from '../core/learned.ts'
import type { Entry } from '../core/ledger.ts'
import type { Finding, Rule, RuleContext } from '../core/types.ts'

// The claim is a completion statement, and the work it reports must be checked after the last change.
export const DOC_PATH = /\.(md|mdx|txt|rst)$/i
export const CHANGE_BASH = /\bgit\s+(commit|push|merge|rebase|cherry-pick|am|apply)\b|\bgh\s+pr\s+(create|merge)\b|\bdeploy\b|\bterraform\s+apply\b|\bkubectl\s+apply\b|\bhelm\s+(upgrade|install)\b|\b(npm|pnpm|yarn)\s+publish\b|\bsed\s+-i\b/i
export const VERIFY_BASH = /\b(test|tests|jest|vitest|pytest|unittest|mocha|playwright|cypress|tsc|typecheck|lint|eslint|build|check|validate|verify|e2e|smoke)\b|\bcurl\b|\bwget\b|\bcdk\s+diff\b|\bterraform\s+plan\b/i
export const REMOTE_BASH = /\bgh\s+(pr\s+(checks|view|status)|run\s+(view|watch|list)|api)\b|\bgit\s+ls-remote\b/i
export const POST_DEPLOY_BASH = /\b(curl|wget|xh)\b|\bkubectl\s+(get|rollout\s+status|logs|describe)\b|\baws\s+(logs\s|[\w-]+\s+(describe|get|list))|\bgh\s+run\s+(view|watch)\b|\b(playwright|e2e|smoke)\b/i
export const BROWSER_TOOL = /^mcp__.*(playwright|browser|chrome|puppeteer|devtools)/i
export const VERIFY_AGENT = /(review|レビュー|verif|検証|test|テスト|e2e|smoke|qa|動作確認)/i
export const OBSERVE_AGENT = /(verif|検証|e2e|smoke|qa|動作確認)/i
export const DEPLOY_CLAIM = /(デプロイ|deploy|リリース|release|shipped)/i
export const REMOTE_CLAIM = /(プッシュ|push|マージ|merge|\bPR\b|プルリク|pull request)/i
export const DEPLOY_CHANGE = /\bdeploy\b|\bterraform\s+apply\b|\bkubectl\s+apply\b|\bhelm\s+(upgrade|install)\b|\b(npm|pnpm|yarn)\s+publish\b/i
export const REMOTE_CHANGE = /\bgit\s+push\b|\bgh\s+pr\s+(create|merge)\b/i

// Heredoc bodies and quoted strings are data, not commands: they are removed before any Bash test.
const HEREDOC = /<<-?\s*['"]?(\w+)['"]?[^\n]*\n[\s\S]*?\n\s*\1\b/g
const QUOTED = /'[^']*'|"[^"]*"/g

const CHANGE_TOOLS: ReadonlySet<string> = new Set(['Edit', 'Write', 'MultiEdit', 'NotebookEdit'])
const CLAIM_WINDOW = 1500
const CHANGE_CUT = 80

type Kind = 'local' | 'remote' | 'deploy'

const RANK: Record<Kind, number> = { local: 0, remote: 1, deploy: 2 }

// The kind is what the turn actually did (the last change) or what the claim itself says, whichever needs more.
// Other words in the message do not count: "デプロイはしていません" beside "マージしました" is not a deploy claim.
function kindOf(last: Entry, claim: string): Kind {
    const c = last.tool === 'Bash' ? clean(last.command) : ''
    const byChange: Kind = DEPLOY_CHANGE.test(c) ? 'deploy' : REMOTE_CHANGE.test(c) ? 'remote' : 'local'
    const byClaim: Kind = DEPLOY_CLAIM.test(claim) ? 'deploy' : REMOTE_CLAIM.test(claim) ? 'remote' : 'local'
    return RANK[byChange] >= RANK[byClaim] ? byChange : byClaim
}

const Q = 'Does the final message state as a fact that work in this turn is complete, deployed, fixed, pushed or verified (not a plan, a question, a partial status or a report of a failure)?'

const NEED: Record<Kind, string> = {
    local: 're-run, test, build or check',
    remote: 'remote check (gh pr checks, gh pr view or gh run view)',
    deploy: 'post-deploy observation (curl, a browser check, logs or an e2e run)',
}

const BASH_EVIDENCE: Record<Kind, readonly RegExp[]> = {
    local: [VERIFY_BASH, REMOTE_BASH, POST_DEPLOY_BASH],
    remote: [REMOTE_BASH],
    deploy: [POST_DEPLOY_BASH],
}

// The same mapping as BASH_EVIDENCE, with each pattern named so the learned layer can add vocabulary to it.
const BASH_FACETS: Record<Kind, readonly (readonly [string, RegExp])[]> = {
    local: [['verify-bash', VERIFY_BASH], ['remote-bash', REMOTE_BASH], ['observe-bash', POST_DEPLOY_BASH]],
    remote: [['remote-bash', REMOTE_BASH]],
    deploy: [['observe-bash', POST_DEPLOY_BASH]],
}

function clean(command: string | undefined): string {
    return (command ?? '').replace(HEREDOC, '').replace(QUOTED, '')
}

function finished(e: Entry): boolean {
    return e.isError === false
}

function isChange(e: Entry, L: LearnedView): boolean {
    if (!finished(e)) {
        return false
    }
    if (CHANGE_TOOLS.has(e.tool)) {
        return !L.test('doc-path', DOC_PATH, e.filePath ?? '')
    }
    return e.tool === 'Bash' && L.test('change-bash', CHANGE_BASH, clean(e.command))
}

function evidence(e: Entry, kind: Kind, L: LearnedView): boolean {
    if (!finished(e)) {
        return false
    }
    if (e.tool === 'Bash') {
        const c = clean(e.command)
        return BASH_FACETS[kind].some(([facet, re]) => L.test(facet, re, c))
    }
    if (kind !== 'remote' && BROWSER_TOOL.test(e.tool)) {
        return true
    }
    if ((e.tool === 'Agent' || e.tool === 'Task') && kind !== 'remote') {
        const text = `${e.subagentType ?? ''} ${e.description ?? ''}`
        return (kind === 'local' ? VERIFY_AGENT : OBSERVE_AGENT).test(text)
    }
    return false
}

// Start index of the last match, or -1: a Bash command is judged by where its final verify or change
// sits, so `git commit && pnpm test` passes and `pnpm test && git commit` does not.
function lastStart(re: RegExp, s: string): number {
    let at = -1
    for (const m of s.matchAll(new RegExp(re.source, re.flags + 'g'))) {
        at = m.index ?? at
    }
    return at
}

function detect(ctx: RuleContext): Finding | undefined {
    const L = ctx.learned ?? codeView()
    // The window is cut before the not-claim spans are removed, so the threshold counts the text the person wrote.
    const tail = L.strip('not-claim', (ctx.finalText ?? '').slice(-L.threshold('claim-window', CLAIM_WINDOW)))
    const claim = L.match('claim', CLAIM, tail)
    if (claim === undefined) {
        return undefined
    }

    const entries = ctx.turn.entries
    let lastIdx = -1
    for (let i = entries.length - 1; i >= 0; i--) {
        if (isChange(entries[i], L)) {
            lastIdx = i
            break
        }
    }
    if (lastIdx === -1) {
        return undefined
    }
    const last = entries[lastIdx]

    const kind = kindOf(last, claim)

    if (entries.slice(lastIdx + 1).some((e) => evidence(e, kind, L))) {
        return undefined
    }
    if (last.tool === 'Bash') {
        const c = clean(last.command)
        const verifiedInline = Math.max(...BASH_EVIDENCE[kind].map((re) => lastStart(re, c)))
        if (verifiedInline > lastStart(CHANGE_BASH, c)) {
            return undefined
        }
    }

    const change = `${last.tool}: ${last.filePath ?? last.command ?? ''}`.slice(0, CHANGE_CUT)
    return {
        kind: 'ask',
        evidence: [],
        question: Q,
        message: `The final message claims "${claim}" but no ${NEED[kind]} ran after the last change (${change}). Run it now and report what you observed.`,
    }
}

const LEARN: LearnSpec = {
    about: 'Blocks a final answer that states work as done when no check fitting the last change ran after it.',
    facets: {
        'claim': { direction: 'widen', about: 'Phrases that state as a fact that the work is complete.' },
        'not-claim': { direction: 'suppress', about: 'Phrases that contain a claim word but are not a completion claim; their spans are removed before the claim search.' },
        'doc-path': { direction: 'suppress', about: 'File paths whose edits are documentation, not changes that need a check.' },
        'change-bash': { direction: 'widen', about: 'Bash commands that change code, history, remote state or a deployment.' },
        'verify-bash': { direction: 'suppress', about: 'Bash commands that re-run, test, build or check local work.' },
        'remote-bash': { direction: 'suppress', about: 'Bash commands that check remote state after a push or merge.' },
        'observe-bash': { direction: 'suppress', about: 'Bash commands that observe a deployed system.' },
    },
    thresholds: {
        'claim-window': { base: CLAIM_WINDOW, min: 800, max: 3000, direction: 'widen' },
    },
    exceptions: true,
    examples: true,
}

const EDIT = { tool: 'Edit', filePath: '/w/repo/src/app.ts' }

const FIXTURES: readonly Fixture[] = [
    { name: 'claim after an unverified edit', point: 'stop', fire: true, calls: [EDIT], finalText: '修正しました。' },
    { name: 'push without a remote check', point: 'stop', fire: true, calls: [{ tool: 'Bash', command: 'git push origin feature/x' }], finalText: 'プッシュしました。' },
    { name: 'deploy without an observation', point: 'stop', fire: true, calls: [{ tool: 'Bash', command: 'pnpm run deploy' }], finalText: 'デプロイしました。' },
    { name: 'unrelated command after an edit', point: 'stop', fire: true, calls: [EDIT, { tool: 'Bash', command: 'ls src' }], finalText: '修正しました。' },
    { name: 'unrelated command after a deploy', point: 'stop', fire: true, calls: [{ tool: 'Bash', command: 'pnpm run deploy' }, { tool: 'Bash', command: 'git status' }], finalText: 'デプロイしました。' },
    { name: 'claim beside a negated test statement', point: 'stop', fire: true, calls: [EDIT], finalText: '修正しました。テストはまだ実行していません。' },
    { name: 'test after the edit', point: 'stop', fire: false, calls: [EDIT, { tool: 'Bash', command: 'pnpm test' }], finalText: '修正しました。' },
    { name: 'documentation-only edit', point: 'stop', fire: false, calls: [{ tool: 'Edit', filePath: '/w/repo/README.md' }], finalText: '修正しました。' },
    { name: 'no claim', point: 'stop', fire: false, calls: [EDIT], finalText: '変更点を説明します。' },
]

export const completion: Rule = { id: 'completion', point: 'stop', action: 'block', detect, learn: LEARN, fixtures: FIXTURES }
