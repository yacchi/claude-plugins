import { describe, expect, test } from 'claude-code/testing'
import { IDLE_MIN_MS, MAX_UNCHANGED_WAITS, MAX_WAIT_MS, STALL_MS, silentWait, stalledAgents } from './waits.ts'

// The two waiting rules judged on literal contexts. Pinned: the trailing-run
// rule (a non-wait ends it, the pending call is not counted), the unchanged
// count that needs a defined fingerprint, the >= boundaries of the time and
// count limits, and the stalled-agents rule's empty, young and partly stale
// agent sets.

const M = 60000
const N = 1_000_000_000

const e = (tool: string, startMs: number, extra = {}) => ({ tool, startMs, ...extra })
const ctx = (entries: unknown[], pending: unknown, nowMs = N) => ({
    point: 'tool',
    nowMs,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries },
    pending,
}) as any

const idleCtx = (idleSinceMs: number | undefined, agents: unknown[] | undefined, nowMs = N) => ({
    point: 'idle',
    nowMs,
    idleSinceMs,
    agents,
    turn: { humanTurn: 1, startedMs: 0, prompt: '', entries: [] },
}) as any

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
