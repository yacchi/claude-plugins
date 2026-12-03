// Pure helpers behind the guardrails rules: they read event and transcript shapes and return plain values.
// No I/O and no module state; they never throw, because a guard that throws would break the session it guards.
import type { Entry } from './ledger.ts'
import { PREFIX, USER_ORIGINS } from './vocab.ts'

const rec = (v: unknown): Record<string, unknown> => typeof v === 'object' && v !== null ? v as Record<string, unknown> : {}

// An empty string means unset everywhere: a blank setting must not produce a path like '/.claude'.
const set = (s: string | undefined): string | undefined => s ? s : undefined

// Strips trailing slashes so a prefix check cannot be fooled by '/a/dir/' versus '/a/dir'; a lone '/' stays.
const trimSlash = (p: string): string => p.replace(/\/+$/, '') || '/'

// A tool.call event's input becomes an Entry. Only string fields are kept, and the cuts bound what the judge sees.
// A Code Mode REPL call's code is never kept: it is the script's own text, not an action on its own.
export function entryOf(tool: string, input: Readonly<Record<string, unknown>>, nowMs: number): Entry {
    try {
        const source = rec(input)
        const entry: Entry = { tool, startMs: nowMs }
        const copy = (key: keyof Entry, from: string, cut?: number) => {
            const v = source[from]
            if (typeof v === 'string') {
                Object.assign(entry, { [key]: cut === undefined ? v : v.slice(0, cut) })
            }
        }
        if (tool === 'REPL') {
            copy('description', 'description', 200)

            return entry
        }
        copy('command', 'command', 500)
        copy('description', 'description', 200)
        copy('subagentType', 'subagent_type')
        copy('prompt', 'prompt', 300)
        if (typeof source.file_path === 'string') {
            entry.filePath = source.file_path
        } else {
            copy('filePath', 'notebook_path')
        }

        return entry
    } catch {
        return { tool, startMs: nowMs }
    }
}

// A result's text, with digits removed so counters and timestamps do not look like progress.
export function fingerprint(result: unknown): string {
    try {
        let text: string
        if (typeof result === 'string') {
            text = result
        } else if (result === undefined || result === null) {
            text = ''
        } else {
            text = JSON.stringify(result) ?? ''
        }

        return text
            .replace(/[0-9]/g, '')
            .replace(/\s+/g, ' ')
            .trim()
            .slice(0, 300)
    } catch {
        // JSON.stringify throws on a circular object or a BigInt; such a result has no usable text.
        return ''
    }
}

// The judge's tool_calls section: the last 40 entries, one line each, each line cut to 160 chars.
export function ledgerSummary(entries: readonly Entry[]): string {
    try {
        return entries.slice(-40).map(e => {
            const r = rec(e)
            const subagentType = r.subagentType
            const line = `${r.tool}${subagentType ? ' ' + subagentType : ''}: ${r.description || r.command || r.filePath || ''}${r.isError ? ' [error]' : ''}`

            return line.slice(0, 160)
        }).join('\n')
    } catch {
        return ''
    }
}

// The judge's user_prompts section: the person's own prompts, not guardrails' or task notifications, last 12.
export function promptsOf(messages: readonly unknown[]): string {
    try {
        const kept: string[] = []
        for (const m of messages) {
            const r = rec(m)
            if (r.role !== 'user' || typeof r.text !== 'string') {
                continue
            }
            const t = r.text.trim()
            if (t === '' || t.startsWith(PREFIX) || t.startsWith('<')) {
                continue
            }
            kept.push(t.slice(0, 400))
        }

        return kept.slice(-12).join('\n---\n')
    } catch {
        return ''
    }
}

const claudeBase = (configDir: string | undefined, home: string | undefined): string | undefined =>
    set(configDir) ?? (set(home) ? `${home}/.claude` : undefined)

// Claude Code's auto-memory file for a project. Every character outside [A-Za-z0-9] becomes '-', as Claude Code names it.
export function memoryPath(configDir: string | undefined, home: string | undefined, root: string): string | undefined {
    const base = claudeBase(configDir, home)
    if (base === undefined) {
        return undefined
    }

    return `${base}/projects/${root.replace(/[^A-Za-z0-9]/g, '-')}/memory/MEMORY.md`
}

// The user's global CLAUDE.md.
export function instructionsPath(configDir: string | undefined, home: string | undefined): string | undefined {
    const base = claudeBase(configDir, home)

    return base === undefined ? undefined : `${base}/CLAUDE.md`
}

// False when the session draws nowhere (no surfaces, e.g. a -p run or a hosted worker) or runs inside orchestra's
// own state directory, where its workers live. The state dir follows agent-exec: XDG_STATE_HOME when absolute,
// else <home>/.local/state. The prefix check is on a whole path segment, so a sibling like claude-orchestra-old stays in scope.
export function inScope(s: { surfaces: number, cwd: string, home?: string, xdgStateHome?: string }): boolean {
    try {
        if (s.surfaces === 0) {
            return false
        }
        const home = set(s.home)
        const xdg = set(s.xdgStateHome)
        const dir = xdg !== undefined && xdg.startsWith('/')
            ? `${xdg}/claude-orchestra`
            : home !== undefined
                ? `${home}/.local/state/claude-orchestra`
                : undefined
        if (dir === undefined) {
            return true
        }
        const base = trimSlash(dir)
        const cwd = trimSlash(s.cwd)

        return !(cwd === base || cwd.startsWith(base + '/'))
    } catch {
        // Fail open: when the scope cannot be read, guardrails stays out of the session.
        return false
    }
}

// A person's prompt: typed in by a user origin, not a meta prompt, and not guardrails' own re-prompt.
// An empty text is still a person's prompt; the trim is left to promptsOf.
export function isHumanPrompt(e: unknown): boolean {
    const r = rec(e)
    const kind = rec(r.origin).kind

    return typeof kind === 'string'
        && USER_ORIGINS.has(kind)
        && r.isMeta !== true
        && typeof r.text === 'string'
        && !r.text.startsWith(PREFIX)
}
