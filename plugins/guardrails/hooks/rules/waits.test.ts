import { describe, expect, test } from 'claude-code/testing'
import type { LearnedView } from '../core/learned.ts'
import { IDLE_MIN_MS, MAX_UNCHANGED_WAITS, MAX_WAIT_MS, STALL_MS, silentWait, stalledAgents } from './waits.ts'

// The two waiting rules judged on literal contexts. Pinned: the trailing-run
// rule (a non-wait ends it, the pending call is not counted), the unchanged
// count that needs a defined fingerprint, the >= boundaries of the time and
// count limits, and the stalled-agents rule's empty, young and partly stale
// agent sets.

const M = 60000
const N = 1_000_000_000

const e = (tool: string, startMs: number, extra = {}) => ({ tool, startMs, ...extra })
const ctx = (entries: unknown[], pending: unknown, nowMs = N, learned?: LearnedView) => ({
    point: 'tool',
    nowMs,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries },
    pending,
    learned,
}) as any

const idleCtx = (idleSinceMs: number | undefined, agents: unknown[] | undefined, nowMs = N, learned?: LearnedView) => ({
    point: 'idle',
    nowMs,
    idleSinceMs,
    agents,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries: [] },
    learned,
}) as any

// A view that matches the code vocabulary only, unless overridden.
const view = (over: Partial<LearnedView> = {}): LearnedView => ({
    test: (_facet, base, text) => base?.test(text) ?? false,
    match: (_facet, base, text) => base?.exec(text)?.[0],
    strip: (_facet, text) => text,
    threshold: (_name, base) => base,
    used: () => [],
    ...over,
})

// A fixture's context, built the way validate.ts builds it.
const fixtureCtx = (f: any) => ({
    point: f.point,
    nowMs: f.nowMs ?? 0,
    turn: {
        humanTurn: 1,
        startedMs: 0,
        prompt: '',
        entries: (f.calls ?? []).map((c: any) => ({ ...c, startMs: c.startMs ?? 0, isError: false })),
    },
    pending: f.pending && { ...f.pending, startMs: f.pending.startMs ?? 0 },
    idleSinceMs: f.idleSinceMs,
    agents: f.agents,
})
describe('silentWait', () => {
    test('fires once the trailing run repeats the same fingerprint enough times', () => {
        const entries = Array.from({ length: 6 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' }))
        const finding = silentWait.detect(ctx(entries, e('Poll', N)))

        expect(finding).toEqual({
            kind: 'fire',
            message: '6 waits in a row over 3 min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.',
        })
    })

    test('does not fire one unchanged pair short of the limit', () => {
        const entries = Array.from({ length: MAX_UNCHANGED_WAITS - 1 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' }))

        expect(silentWait.detect(ctx(entries, e('Poll', N)))).toBeUndefined()
    })

    test('does not count unchanged pairs whose fingerprints are undefined', () => {
        const entries = [
            e('Poll', N - 3 * M, { fingerprint: 'x' }),
            e('Poll', N - 2 * M, { fingerprint: 'x' }),
            e('Poll', N - 2 * M + 1000, { fingerprint: 'x' }),
            e('Poll', N - M),
            e('Poll', N - M + 1000),
            e('Poll', N - M + 2000),
        ]

        expect(silentWait.detect(ctx(entries, e('Poll', N)))).toBeUndefined()
    })

    test('fires on one wait that has run for the full time limit', () => {
        const entries = [e('Bash', N - MAX_WAIT_MS, { command: 'sleep 60' })]
        const finding = silentWait.detect(ctx(entries, e('Poll', N)))

        expect(finding?.message.startsWith('1 waits in a row over 20 min;')).toBe(true)
    })

    test('does not fire one millisecond short of the time limit', () => {
        const entries = [e('Bash', N - MAX_WAIT_MS + 1, { command: 'sleep 60' })]

        expect(silentWait.detect(ctx(entries, e('Poll', N)))).toBeUndefined()
    })

    test('does not fire when the last entry is not a wait', () => {
        const entries = [
            ...Array.from({ length: 6 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' })),
            e('Read', N - M),
        ]

        expect(silentWait.detect(ctx(entries, e('Poll', N)))).toBeUndefined()
    })

    test('counts only the trailing run, starting its clock at the run', () => {
        const entries = [
            e('Read', N - 30 * M),
            ...Array.from({ length: 6 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' })),
        ]
        const finding = silentWait.detect(ctx(entries, e('Poll', N)))

        expect(finding?.message.startsWith('6 waits in a row over 3 min;')).toBe(true)
    })

    test('does not fire when the pending call is not a wait', () => {
        const entries = Array.from({ length: 6 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' }))

        expect(silentWait.detect(ctx(entries, e('Bash', N, { command: 'ls' })))).toBeUndefined()
        expect(silentWait.detect(ctx(entries, e('ScheduleWakeup', N)))).toBeUndefined()
        expect(silentWait.detect(ctx(entries, undefined))).toBeUndefined()
    })

    test('counts every listed wait form as a wait in the run', () => {
        const entries = [
            e('Bash', N - MAX_WAIT_MS, { command: 'gh run watch 12' }),
            e('TaskOutput', N - MAX_WAIT_MS + M),
            e('BashOutput', N - M),
            e('ReadNotifications', N - M + 1000),
        ]
        const finding = silentWait.detect(ctx(entries, e('Poll', N)))

        expect(finding?.message.startsWith('4 waits in a row over 20 min;')).toBe(true)
    })

    test('does not treat a plain echo or an unlisted tool name as a wait', () => {
        const echoed = [
            e('Bash', N - MAX_WAIT_MS, { command: 'sleep 60' }),
            e('Bash', N - M, { command: 'echo sleep' }),
        ]
        const renamed = [e('Polling', N - MAX_WAIT_MS)]

        expect(silentWait.detect(ctx(echoed, e('Poll', N)))).toBeUndefined()
        expect(silentWait.detect(ctx(renamed, e('Poll', N)))).toBeUndefined()
    })
})

describe('stalledAgents', () => {
    test('fires when every agent has been silent for the stall limit', () => {
        const agents = [
            { agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M },
            { agentId: 'a2', type: '', lastProgressMs: N - STALL_MS - 59999 },
        ]
        const finding = stalledAgents.detect(idleCtx(N - IDLE_MIN_MS, agents))

        expect(finding).toEqual({
            kind: 'fire',
            message: 'Background agents (Explore, agent) made no progress for 20 min while you waited; check whether they are alive, and if they are stalled or blocked, tell the user what is stuck and why instead of waiting.',
        })
    })

    test('does not fire before the idle minimum', () => {
        const agents = [{ agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M }]

        expect(stalledAgents.detect(idleCtx(N - IDLE_MIN_MS + 1, agents))).toBeUndefined()
    })

    test('does not fire without an idle start', () => {
        const agents = [{ agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M }]

        expect(stalledAgents.detect(idleCtx(undefined, agents))).toBeUndefined()
    })

    test('does not fire without agents', () => {
        expect(stalledAgents.detect(idleCtx(N - IDLE_MIN_MS, []))).toBeUndefined()
        expect(stalledAgents.detect(idleCtx(N - IDLE_MIN_MS, undefined))).toBeUndefined()
    })

    test('does not fire while one agent is still progressing', () => {
        const agents = [
            { agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M },
            { agentId: 'a2', type: 'Plan', lastProgressMs: N - STALL_MS + 1 },
        ]

        expect(stalledAgents.detect(idleCtx(N - IDLE_MIN_MS, agents))).toBeUndefined()
    })
})

const POLL_JOBS_VIEW = view({
    test: (facet, base, text) => (base?.test(text) ?? false) || (facet === 'wait-bash' && /poll-jobs/.test(text)),
})

describe('learned view', () => {
    test('a learned wait-bash term counts the pending call as a wait', () => {
        const entries = [e('Bash', N - 20 * M, { command: 'scripts/poll-jobs.sh' })]
        const pending = e('Bash', N, { command: 'scripts/poll-jobs.sh' })
        const finding = silentWait.detect(ctx(entries, pending, N, POLL_JOBS_VIEW))

        expect(finding).toEqual({
            kind: 'fire',
            message: '1 waits in a row over 20 min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.',
        })
        expect(silentWait.detect(ctx(entries, pending))).toBeUndefined()
    })

    test('a learned wait-bash term counts a past call in the trailing run', () => {
        const entries = [e('Bash', N - 20 * M, { command: 'scripts/poll-jobs.sh' })]
        const pending = e('Poll', N)
        const finding = silentWait.detect(ctx(entries, pending, N, POLL_JOBS_VIEW))

        expect(finding).toEqual({
            kind: 'fire',
            message: '1 waits in a row over 20 min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.',
        })
        expect(silentWait.detect(ctx(entries, pending))).toBeUndefined()
    })

    test('a learned max-unchanged-waits of 7 is a count, not milliseconds', () => {
        const withSeven = view({ threshold: (name, base) => (name === 'max-unchanged-waits' ? 7 : base) })
        const six = Array.from({ length: 6 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' }))
        const eight = Array.from({ length: 8 }, (_, i) => e('Poll', N - 3 * M + i * 1000, { fingerprint: 'x' }))

        expect(silentWait.detect(ctx(six, e('Poll', N), N, withSeven))).toBeUndefined()
        expect(silentWait.detect(ctx(eight, e('Poll', N), N, withSeven))).toEqual({
            kind: 'fire',
            message: '8 waits in a row over 3 min; check whether the work is alive (status, log tail, process) instead of waiting, and if it is stalled or failed, stop and tell the user what is stuck and why.',
        })
    })

    test('a learned max-wait-minutes of 30 moves the time limit to the minute', () => {
        const withThirty = view({ threshold: (name, base) => (name === 'max-wait-minutes' ? 30 : base) })
        const pending = e('Poll', N)

        expect(silentWait.detect(ctx([e('Bash', N - 20 * M, { command: 'sleep 60' })], pending, N, withThirty))).toBeUndefined()

        const atLimit = silentWait.detect(ctx([e('Bash', N - 30 * M, { command: 'sleep 60' })], pending, N, withThirty))
        expect(atLimit?.kind).toBe('fire')
        expect(atLimit?.message.startsWith('1 waits in a row over 30 min;')).toBe(true)

        expect(silentWait.detect(ctx([e('Bash', N - 30 * M + 1, { command: 'sleep 60' })], pending, N, withThirty))).toBeUndefined()
    })

    test('a learned idle-min-minutes of 5 moves the idle minimum to the minute', () => {
        const withFive = view({ threshold: (name, base) => (name === 'idle-min-minutes' ? 5 : base) })
        const agents = [{ agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M }]

        expect(stalledAgents.detect(idleCtx(N - 2 * M, agents, N, withFive))).toBeUndefined()
        expect(stalledAgents.detect(idleCtx(N - 5 * M, agents, N, withFive))).toEqual({
            kind: 'fire',
            message: 'Background agents (Explore) made no progress for 25 min while you waited; check whether they are alive, and if they are stalled or blocked, tell the user what is stuck and why instead of waiting.',
        })
    })

    test('a learned stall-minutes of 30 moves the stall limit to the minute', () => {
        const withThirty = view({ threshold: (name, base) => (name === 'stall-minutes' ? 30 : base) })

        expect(stalledAgents.detect(idleCtx(N - 2 * M, [{ agentId: 'a1', type: 'Explore', lastProgressMs: N - 25 * M }], N, withThirty))).toBeUndefined()
        expect(stalledAgents.detect(idleCtx(N - 2 * M, [{ agentId: 'a1', type: 'Explore', lastProgressMs: N - 30 * M }], N, withThirty))).toEqual({
            kind: 'fire',
            message: 'Background agents (Explore) made no progress for 30 min while you waited; check whether they are alive, and if they are stalled or blocked, tell the user what is stuck and why instead of waiting.',
        })
    })
})

describe('learn and fixtures', () => {
    test('every fixture holds at the code, max and min thresholds, with unique names', () => {
        for (const rule of [silentWait, stalledAgents]) {
            const thresholds = rule.learn?.thresholds ?? {}
            const names = new Set<string>()
            const pick = (edge: 'max' | 'min'): LearnedView => view({
                threshold: (name, base) => (thresholds[name] ? thresholds[name][edge] : base),
            })
            const views = [undefined, pick('max'), pick('min')]

            for (const fixture of rule.fixtures ?? []) {
                expect(names.has(fixture.name)).toBe(false)
                names.add(fixture.name)

                for (const learned of views) {
                    const found = rule.detect({ ...fixtureCtx(fixture), learned } as any)
                    expect(found !== undefined).toBe(fixture.fire)
                }
            }
        }
    })

    test('silentWait learn spec', () => {
        expect(silentWait.learn).toEqual({
            about: 'a tool-call guard that stops a run of waits or polls that has gone on too long or keeps returning the same state',
            facets: { 'wait-bash': { direction: 'widen', about: 'shell commands that wait or poll for other work' } },
            thresholds: {
                'max-unchanged-waits': { base: MAX_UNCHANGED_WAITS, min: 3, max: 10, direction: 'suppress' },
                'max-wait-minutes': { base: MAX_WAIT_MS / 60000, min: 10, max: 40, direction: 'suppress' },
            },
            exceptions: true,
        })
    })

    test('stalledAgents learn spec has no facets and no exceptions', () => {
        expect(stalledAgents.learn).toEqual({
            about: 'an idle-time guard that flags when every background agent has made no progress for a while',
            thresholds: {
                'idle-min-minutes': { base: IDLE_MIN_MS / 60000, min: 1, max: 10, direction: 'suppress' },
                'stall-minutes': { base: STALL_MS / 60000, min: 10, max: 40, direction: 'suppress' },
            },
        })
    })
})
