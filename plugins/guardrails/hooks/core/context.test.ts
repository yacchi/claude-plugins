import { describe, expect, test } from 'claude-code/testing'
import { entryOf, fingerprint, inScope, instructionsPath, isHumanPrompt, ledgerSummary, memoryPath, promptsOf } from './context.ts'

// The helpers behind the judge's context and the scope check. Pinned: the cuts and the
// REPL exclusion in entryOf, what fingerprint strips, the one-line ledger format, which
// prompts the judge sees, the Claude config paths, the orchestra state-dir exclusion, and
// what counts as a person's prompt.

describe('memoryPath and instructionsPath', () => {
    test('memoryPath flattens every non-alphanumeric character of the root', () => {
        expect(memoryPath(undefined, '/Users/a', '/Users/a/b.c')).toBe('/Users/a/.claude/projects/-Users-a-b-c/memory/MEMORY.md')
        expect(memoryPath('/cfg', '/Users/a', '/x_y')).toBe('/cfg/projects/-x-y/memory/MEMORY.md')
    })

    test('an empty configDir falls back to home, and no base gives undefined', () => {
        expect(memoryPath('', '/h', '/r')).toBe('/h/.claude/projects/-r/memory/MEMORY.md')
        expect(memoryPath(undefined, '', '/r')).toBeUndefined()
    })

    test('instructionsPath follows the same base rule', () => {
        expect(instructionsPath('/cfg', '/h')).toBe('/cfg/CLAUDE.md')
        expect(instructionsPath('', '/h')).toBe('/h/.claude/CLAUDE.md')
        expect(instructionsPath(undefined, undefined)).toBeUndefined()
    })
})

describe('inScope', () => {
    test('the orchestra state dir and everything under it is out of scope', () => {
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra', home: '/h' })).toBe(false)
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra/worktrees/x', home: '/h' })).toBe(false)
    })

    test('a sibling directory that only shares the prefix stays in scope', () => {
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra-old', home: '/h' })).toBe(true)
        expect(inScope({ surfaces: 1, cwd: '/h/proj', home: '/h' })).toBe(true)
    })

    test('a session with no surfaces is out of scope', () => {
        expect(inScope({ surfaces: 0, cwd: '/h/proj', home: '/h' })).toBe(false)
    })

    test('an absolute XDG_STATE_HOME moves the state dir', () => {
        expect(inScope({ surfaces: 1, cwd: '/s/claude-orchestra/w', home: '/h', xdgStateHome: '/s' })).toBe(false)
    })

    test('a relative or empty XDG_STATE_HOME falls back to home', () => {
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra', home: '/h', xdgStateHome: 'rel' })).toBe(false)
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra', home: '/h', xdgStateHome: '' })).toBe(false)
    })

    test('with no home and no XDG_STATE_HOME the state dir is unknown, so the session is in scope', () => {
        expect(inScope({ surfaces: 1, cwd: '/h/.local/state/claude-orchestra' })).toBe(true)
    })
})

describe('fingerprint', () => {
    test('digits are removed and whitespace collapsed', () => {
        expect(fingerprint('run 12 at 10:31:05\n\n  ok')).toBe('run at :: ok')
    })

    test('null, undefined and an unserialisable value give an empty text', () => {
        expect(fingerprint(null)).toBe('')
        expect(fingerprint(undefined)).toBe('')
        const circular: Record<string, unknown> = {}
        circular.self = circular
        expect(fingerprint(circular)).toBe('')
    })

    test('a non-string result is serialised before the digits are removed', () => {
        expect(fingerprint({ n: 5 })).toBe('{"n":}')
    })

    test('the text is cut to 300 chars', () => {
        expect(fingerprint('a'.repeat(400)).length).toBe(300)
    })
})

describe('entryOf', () => {
    test('a command is cut to 500 chars and non-string fields are left out', () => {
        expect(entryOf('Bash', { command: 'x'.repeat(600), description: 'list', timeout: 5 }, 7)).toEqual({
            tool: 'Bash',
            command: 'x'.repeat(500),
            description: 'list',
            startMs: 7,
        })
    })

    test('notebook_path is used only when file_path is absent', () => {
        expect(entryOf('Edit', { notebook_path: '/n.ipynb' }, 1).filePath).toBe('/n.ipynb')
        expect(entryOf('Edit', { file_path: '/f', notebook_path: '/n.ipynb' }, 1).filePath).toBe('/f')
    })

    test('an agent call keeps the type and a 300-char prompt, and drops a non-string description', () => {
        const entry = entryOf('Agent', { subagent_type: 'Explore', prompt: 'p'.repeat(400), description: 3 }, 1)
        expect(entry.subagentType).toBe('Explore')
        expect(entry.prompt?.length).toBe(300)
        expect('description' in entry).toBe(false)
    })

    test('a REPL call keeps only its description, never its code', () => {
        expect(entryOf('REPL', { code: 'await $`ls`', description: 'List files' }, 2)).toEqual({
            tool: 'REPL',
            description: 'List files',
            startMs: 2,
        })
    })

    test('a result field is never set by entryOf', () => {
        const entry = entryOf('Bash', { command: 'ls' }, 1)
        expect('isError' in entry).toBe(false)
        expect('fingerprint' in entry).toBe(false)
        expect('endMs' in entry).toBe(false)
    })
})

describe('ledgerSummary', () => {
    test('one line per entry, with the subagent type and the error marker', () => {
        expect(ledgerSummary([
            { tool: 'Agent', subagentType: 'Explore', description: 'find x', startMs: 0 },
            { tool: 'Bash', command: 'ls', isError: true, startMs: 0 },
            { tool: 'Read', filePath: '/a', startMs: 0 },
        ])).toBe('Agent Explore: find x\nBash: ls [error]\nRead: /a')
    })

    test('only the last 40 entries are kept', () => {
        const entries = Array.from({ length: 45 }, (_, i) => ({ tool: 'Bash', command: `c${i}`, startMs: 0 }))
        const lines = ledgerSummary(entries).split('\n')
        expect(lines.length).toBe(40)
        expect(lines[0]).toBe('Bash: c5')
    })

    test('an entry with no description or command ends with an empty text', () => {
        expect(ledgerSummary([{ tool: 'X', startMs: 0 }])).toBe('X: ')
    })

    test('each line is cut to 160 chars', () => {
        expect(ledgerSummary([{ tool: 'Bash', command: 'y'.repeat(300), startMs: 0 }]).length).toBe(160)
    })

    test('no entries give an empty summary', () => {
        expect(ledgerSummary([])).toBe('')
    })
})

describe('promptsOf', () => {
    test('keeps only the person\'s own prompts', () => {
        expect(promptsOf([
            { role: 'user', text: ' hi ' },
            { role: 'assistant', text: 'a' },
            { role: 'user', text: '[guardrails] x' },
            { role: 'user', text: '<task-notification>' },
            { role: 'user', text: '   ' },
            { role: 'user', text: 5 },
            null,
            { role: 'user', text: 'bye' },
        ])).toBe('hi\n---\nbye')
    })

    test('the last 12 are kept, and each is cut to 400 chars', () => {
        const messages = Array.from({ length: 15 }, (_, i) => ({ role: 'user', text: `p${i + 1}` }))
        const parts = promptsOf(messages).split('\n---\n')
        expect(parts.length).toBe(12)
        expect(parts[0]).toBe('p4')
        expect(parts[11]).toBe('p15')
        expect(promptsOf([{ role: 'user', text: 'x'.repeat(500) }]).length).toBe(400)
    })
})

describe('isHumanPrompt', () => {
    test('a typed prompt from a user origin is a person\'s prompt', () => {
        expect(isHumanPrompt({ origin: { kind: 'composer' }, text: 'go' })).toBe(true)
        expect(isHumanPrompt({ origin: { kind: 'slack-ping' }, text: 'go' })).toBe(true)
    })

    test('meta prompts, plugin prompts and guardrails re-prompts are not', () => {
        expect(isHumanPrompt({ origin: { kind: 'composer' }, text: 'go', isMeta: true })).toBe(false)
        expect(isHumanPrompt({ origin: { kind: 'plugin' }, text: 'go' })).toBe(false)
        expect(isHumanPrompt({ origin: { kind: 'composer' }, text: '[guardrails] continue' })).toBe(false)
    })

    test('a missing origin, a non-string text and a non-object are not', () => {
        expect(isHumanPrompt({ text: 'go' })).toBe(false)
        expect(isHumanPrompt({ origin: { kind: 'composer' }, text: 3 })).toBe(false)
        expect(isHumanPrompt(null)).toBe(false)
    })

    test('an empty text is still a person\'s prompt', () => {
        expect(isHumanPrompt({ origin: { kind: 'composer' }, text: '' })).toBe(true)
    })
})
