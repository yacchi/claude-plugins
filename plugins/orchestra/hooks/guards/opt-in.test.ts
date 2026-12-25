import { describe, expect, test } from 'claude-code/testing'
import type { On } from 'claude-code'
import {
    beginTurn,
    callTool,
    fakeHost,
    finishTurn,
    freshSession,
    type HostOptions,
    submitPrompt,
} from '../testing/host.ts'

// Orchestration agents need the user's opt-in (a typed /orchestra:run, or a
// request for a workflow) or an answer to the one ask. Pinned through the
// engine: what is guarded, what opts in, what counts as the answer, and the
// fail-open paths.

const optInHost = (on: On, extra: Partial<HostOptions> = {}) => {
    const sessionId = freshSession()

    return { sessionId, ...fakeHost(on, { sessionId, model: 'claude-opus-5', ...extra }) }
}

const optInSpawn = ($: unknown, subagentType: string | undefined, agentId?: string) =>
    callTool($, agentId, {
        tool: 'Agent',
        description: 'do it',
        prompt: 'implement the fix',
        model: 'sonnet',
        ...(subagentType === undefined ? {} : { subagent_type: subagentType }),
    })

const optInSkill = ($: unknown) => callTool($, undefined, { tool: 'Skill', skill: 'orchestra:run' })

// The bottom of the chain for `prompt.suggest`: records each text offered to the
// box (and the origin it came with), and answers `isShown` from `shown`.
const suggestionsSeen = (on: On, isShown: (n: number) => boolean = () => true) => {
    const seen: { text: string, origin: unknown }[] = []
    on('prompt.suggest', (_$, e) => {
        seen.push({ text: e.text, origin: e.origin })

        return { isShown: isShown(seen.length) }
    })

    return seen
}

// The offer after a turn's end runs in the background: let it settle.
const settle = async (clock: { advance: (ms: number) => unknown }) => {
    await clock.advance(0)
}

// The engine's own after-turn guess, passed through the suggest hooks.
const engineGuess = ($: any, origin: Record<string, unknown>) =>
    $.prompt.suggest({ text: 'engine guess', origin } as never)

const ASK = 'Type `/orchestra:run` to orchestrate this.'

describe('opt-in', () => {
    test('no opt-in: work agents denied, Explore allowed, a generic agent only in the skill turn', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix these three bugs')
        await beginTurn($, 't1')
        const planner = await optInSpawn($, 'orchestra:orchestra-planner')
        expect(planner.deny).toContain('no opt-in for orchestrated work')
        expect(planner.deny).toContain('orchestra:orchestra-planner')
        expect(planner.deny, 'asks for the bare command').toContain('`/orchestra:run` alone')
        expect((await optInSpawn($, 'orchestra-light')).deny, 'repeats within the turn').toBeDefined()
        expect((await optInSpawn($, 'Explore')).deny).toBeUndefined()
        expect((await optInSpawn($, 'general-purpose')).deny, 'generic before the skill').toBeUndefined()
        await optInSkill($)
        expect((await optInSpawn($, undefined)).deny, 'generic in the skill turn').toContain('a generic agent')
        await beginTurn($, 't2')
        expect((await optInSpawn($, 'general-purpose')).deny, 'generic in the next turn').toBeUndefined()
    })

    test('without an opt-in, the verifier is denied; a typed /orchestra:run lifts it', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        expect((await optInSpawn($, 'orchestra:orchestra-verifier')).deny).toContain('no opt-in for orchestrated work')
        await submitPrompt($, '/orchestra:run x', { command: { name: 'orchestra:run', args: 'x' } })
        await beginTurn($, 't2')
        expect((await optInSpawn($, 'orchestra:orchestra-verifier')).deny).toBeUndefined()
    })

    test('a typed /orchestra:run opts in for the session', async ($, on) => {
        optInHost(on)
        await submitPrompt($, '/orchestra:run x', { command: { name: 'orchestra:run', args: 'x' } })
        await beginTurn($, 't1')
        await optInSkill($)
        expect((await optInSpawn($, 'orchestra:orchestra-planner')).deny).toBeUndefined()
        expect((await optInSpawn($, 'general-purpose')).deny).toBeUndefined()
        await submitPrompt($, 'and another thing')
        await beginTurn($, 't2')
        expect((await optInSpawn($, 'orchestra-deep')).deny, 'sticky').toBeUndefined()
    })

    test('a bare /orchestra:run opts in', async ($, on) => {
        optInHost(on)
        await submitPrompt($, '/orchestra:run', { command: { name: 'orchestra:run', args: '' } })
        await beginTurn($, 't1')
        expect((await optInSpawn($, 'orchestra:orchestra-planner')).deny).toBeUndefined()
    })

    test('asking for a workflow opts in', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'use a workflow for this')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeUndefined()
    })

    test('a notification or meta prompt neither opts in nor answers the ask', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeDefined()
        await submitPrompt($, 'use a workflow', { origin: { kind: 'task-notification' } })
        expect((await optInSpawn($, 'orchestra-light')).deny, 'task-notification').toBeDefined()
        await submitPrompt($, 'use a workflow', { isMeta: true })
        expect((await optInSpawn($, 'orchestra-light')).deny, 'isMeta').toBeDefined()
    })

    test('the next user prompt after a deny unlocks, whatever it says', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeDefined()
        await submitPrompt($, 'no, just do it yourself')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeUndefined()
    })

    test('without an opt-in, a second orchestra-delegate in a later turn of the same prompt is denied', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        expect((await optInSpawn($, 'orchestra:orchestra-delegate')).deny, 'the first').toBeUndefined()
        await beginTurn($, 't2')
        expect((await optInSpawn($, 'orchestra-delegate')).deny, 'a second turn of the same prompt').toContain('no opt-in')
    })

    test('without an opt-in, a new user prompt allows one more orchestra-delegate, and still only one', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        expect((await optInSpawn($, 'orchestra-delegate')).deny).toBeUndefined()
        await submitPrompt($, 'now another one')
        await beginTurn($, 't2')
        expect((await optInSpawn($, 'orchestra-delegate')).deny, 'a new prompt allows one again').toBeUndefined()
        expect((await optInSpawn($, 'orchestra-delegate')).deny, 'the second in that prompt').toContain('no opt-in')
    })

    test('an opted-in session lets every orchestra-delegate through', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'use a workflow for this')
        await beginTurn($, 't1')
        for (const n of [1, 2, 3]) {
            expect((await optInSpawn($, 'orchestra-delegate')).deny, `delegate ${n}`).toBeUndefined()
        }
    })

    test('one delegate does not unlock the other work agents in the same prompt', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        expect((await optInSpawn($, 'orchestra-delegate')).deny).toBeUndefined()
        expect((await optInSpawn($, 'orchestra:orchestra-planner')).deny, 'planner').toContain('no opt-in')
        expect((await optInSpawn($, 'orchestra-light')).deny, 'light').toBeDefined()
        expect((await optInSpawn($, 'Explore')).deny, 'Explore stays free').toBeUndefined()
    })

    test('the second delegate deny is the one ask: the next user prompt unlocks everything', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        expect((await optInSpawn($, 'orchestra-delegate')).deny).toBeUndefined()
        expect((await optInSpawn($, 'orchestra-delegate')).deny).toBeDefined()
        await submitPrompt($, 'no, just do it yourself')
        expect((await optInSpawn($, 'orchestra:orchestra-planner')).deny, 'planner').toBeUndefined()
        expect((await optInSpawn($, 'orchestra-light')).deny, 'light').toBeUndefined()
    })

    test('an answer naming /orchestra:run counts as the ask', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', 'Type `/orchestra:run fix it` to orchestrate this.')
        await submitPrompt($, 'ok go')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeUndefined()
    })

    test('a typed command in the conversation opts in on resume', async ($, on) => {
        optInHost(on, {
            messages: [{ role: 'user', text: '<command-name>/orchestra:run</command-name>\nfix it', toolUses: [] }],
        })
        await submitPrompt($, 'continue')
        expect((await optInSpawn($, 'orchestra-light')).deny).toBeUndefined()
    })

    const allowed: [string, Partial<HostOptions>, boolean][] = [
        ['cheap verdict', { model: 'claude-sonnet-5' }, true],
        ['enforcement.opt_in off', { agentExec: () => ({ exitCode: 0, stdout: '{"enforcement": {"opt_in": "off"}}' }) }, true],
        ['ORCHESTRA_ENFORCEMENT=off', { env: { ORCHESTRA_ENFORCEMENT: 'off' } }, true],
        ['zero prompts seen', {}, false],
    ]
    for (const [name, extra, prompt] of allowed) {
        test(`allowed: ${name}`, async ($, on) => {
            optInHost(on, extra)
            if (prompt) {
                await submitPrompt($, 'fix it')
            }
            expect((await optInSpawn($, 'orchestra-light')).deny).toBeUndefined()
        })
    }

    test('allowed: a subagent caller', async ($, on) => {
        optInHost(on)
        await submitPrompt($, 'fix it')
        expect((await optInSpawn($, 'orchestra-light', 'ag_1')).deny).toBeUndefined()
    })

    test('an answer asking for /orchestra:run offers the bare command', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        expect(seen.map(s => s.text)).toEqual(['/orchestra:run'])
    })

    test('arguments the answer wrote are dropped from the offer', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', 'Type `/orchestra:run fix the parser, then the lexer` to start.')
        await settle(clock)
        expect(seen.map(s => s.text)).toEqual(['/orchestra:run'])
    })

    test('an answer without the ask offers nothing', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', 'Which of the three bugs first?')
        await settle(clock)
        expect(seen).toEqual([])
    })

    test('a pending suggestion is cleared by the next user prompt', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        await submitPrompt($, 'ok, something else')
        seen.length = 0
        await engineGuess($, { kind: 'suggestion' })
        expect(seen).toEqual([{ text: 'engine guess', origin: { kind: 'suggestion' } }])
    })

    test('enforcement opt_in off offers nothing', async ($, on) => {
        const { clock } = optInHost(on, { agentExec: () => ({ exitCode: 0, stdout: '{"enforcement": {"opt_in": "off"}}' }) })
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        expect(seen).toEqual([])
    })

    test('ORCHESTRA_ENFORCEMENT=off offers nothing', async ($, on) => {
        const { clock } = optInHost(on, { env: { ORCHESTRA_ENFORCEMENT: 'off' } })
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        expect(seen).toEqual([])
    })

    test('a cheap verdict offers nothing', async ($, on) => {
        const { clock } = optInHost(on, { model: 'claude-sonnet-5' })
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        expect(seen).toEqual([])
    })

    test('an engine suggestion is replaced by the pending line', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        seen.length = 0
        await engineGuess($, { kind: 'suggestion' })
        expect(seen.map(s => s.text)).toEqual(['/orchestra:run'])
    })

    test('a plugin suggestion is not replaced', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        seen.length = 0
        await engineGuess($, { kind: 'plugin', name: 'x' })
        expect(seen.map(s => s.text)).toEqual(['engine guess'])
    })

    test('an engine suggestion with no pending line is unchanged', async ($, on) => {
        optInHost(on)
        const seen = suggestionsSeen(on)
        await submitPrompt($, 'fix it')
        await engineGuess($, { kind: 'suggestion' })
        expect(seen.map(s => s.text)).toEqual(['engine guess'])
    })

    test('a box that does not show the offer is offered once more, after a delay', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on, () => false)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        expect(seen.length, 'offered at the turn end').toBe(1)
        await clock.advance(1500)
        expect(seen.length, 'offered once more').toBe(2)
        await clock.advance(60_000)
        expect(seen.length, 'never more than once').toBe(2)
    })

    test('the retry is not sent when the user has typed a prompt since', async ($, on) => {
        const { clock } = optInHost(on)
        const seen = suggestionsSeen(on, () => false)
        await submitPrompt($, 'fix it')
        await beginTurn($, 't1')
        await finishTurn($, 't1', ASK)
        await settle(clock)
        await submitPrompt($, 'ok, something else')
        await clock.advance(1500)
        expect(seen.length).toBe(1)
    })

    test('the merge guard denies a main-thread fast-forward of an orchestra branch', async ($, on) => {
        optInHost(on, { cwd: '/repo', repos: [{ main: '/repo' }] })
        const r = await callTool($, undefined, { tool: 'Bash', command: 'git merge --ff-only orchestra/x/prog' })
        expect(r.deny).toContain('agent-exec isolate land')
    })
})
