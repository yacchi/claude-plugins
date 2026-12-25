import { describe, expect, test } from 'claude-code/testing'
import type { On } from 'claude-code'
import { callTool, fakeHost, freshSession, type HostOptions } from '../testing/host.ts'

// Generic subagents on Opus/Fable were the largest avoidable cost, mostly
// named `model: opus` by a worker for every review round. Pinned: named and
// inherited alike, main loop and subagents alike, the retry included; only a
// stated reason gets through.

const host = (on: On, extra: Partial<HostOptions> = {}) => {
    const sessionId = freshSession()

    return { sessionId, ...fakeHost(on, { sessionId, ...extra }) }
}

const begin = ($: any, sessionId: string, model: string | undefined) =>
    $.classic.SessionStart({ session_id: sessionId, source: 'startup', ...(model ? { model } : {}) })

const spawn = ($: unknown, args: Record<string, unknown>, agentId?: string) =>
    callTool($, agentId, { tool: 'Agent', description: 'look around', prompt: 'survey the repo', ...args })

const generic = { subagent_type: 'general-purpose' }

describe('opus-generalist', () => {
    for (const args of [
        generic,
        { ...generic, model: 'opus' },
        { model: 'claude-opus-5-6' },
        { ...generic, model: 'fable' },
        { ...generic, prompt: 'run agent-exec dispatch --class light ...' },
    ]) {
        test(`denied, retry and subagent spawns included: ${JSON.stringify(args)}`, async ($, on) => {
            const { sessionId } = host(on)
            await begin($, sessionId, 'claude-opus-5')
            expect((await spawn($, args)).deny).toContain('`model: "sonnet"`')
            expect((await spawn($, args)).deny, 'the retry').toBeDefined()
            expect((await spawn($, args, 'ag_1')).deny, 'a subagent\'s own spawn').toBeDefined()
        })
    }

    test('the message says how the model was chosen', async ($, on) => {
        const { sessionId } = host(on)
        await begin($, sessionId, 'claude-opus-5')
        expect((await spawn($, generic)).deny).toContain('leaves `model` out, so it inherits')
        expect((await spawn($, { ...generic, model: 'opus' })).deny).toContain('names `model: opus`')
        expect((await spawn($, { subagent_type: 'Explore' })).deny).toContain('`model: "haiku"` to locate')
    })

    test('cheap models, pinned agent types and a stated reason pass', async ($, on) => {
        const { sessionId } = host(on)
        await begin($, sessionId, 'claude-fable-5')
        const allowed: Record<string, unknown>[] = [
            { ...generic, model: 'sonnet' },
            { ...generic, model: 'haiku' },
            { subagent_type: 'Explore', model: 'haiku' },
            { subagent_type: 'Plan' },
            { subagent_type: 'orchestra:orchestra-deep' },
            { ...generic, model: 'opus', description: '[orchestra:allow-opus: lock-free queue design]' },
        ]
        for (const args of allowed) {
            expect((await spawn($, args)).deny, JSON.stringify(args)).toBeUndefined()
        }
    })

    test('only instructor sessions', async ($, on) => {
        const { sessionId } = host(on)
        await begin($, sessionId, 'claude-sonnet-5')
        expect((await spawn($, generic)).deny, 'cheap session').toBeUndefined()
        await begin($, sessionId, undefined)
        expect((await spawn($, generic)).deny, 'unknown model').toBeUndefined()
    })

    test('kill switch: ORCHESTRA_OPUS_NUDGE=off', async ($, on) => {
        const { sessionId } = host(on, { env: { ORCHESTRA_OPUS_NUDGE: 'off' } })
        await begin($, sessionId, 'claude-opus-5')
        expect((await spawn($, generic)).deny).toBeUndefined()
    })

    test('enforcement.opus_generalist=off', async ($, on) => {
        const { sessionId } = host(on, { agentExec: () => ({ exitCode: 0, stdout: '{"enforcement": {"opus_generalist": false}}' }) })
        await begin($, sessionId, 'claude-opus-5')
        expect((await spawn($, generic)).deny).toBeUndefined()
    })
})
