import { describe, expect, test } from 'claude-code/testing'
import type { Entry } from './ledger.ts'
import {
    agentProgress,
    idleSince,
    noteAgentResult,
    noteCallEnd,
    noteCallStart,
    noteHumanPrompt,
    noteTurnEnd,
    noteTurnStart,
    turnState,
    view,
} from './ledger.ts'

// The per-session ledger the guards read. Pinned: the turn reset that must
// replace (not clear) the turn state, the call completion that must touch only
// its own stored entry, the 400-call cap, the copy semantics of the view, the
// agent progress times, and the empty answers for an unknown session.

describe('ledger turns', () => {
    test('a prompt opens a turn and an unknown session reads as empty', () => {
        expect(view('l-empty')).toEqual({ humanTurn: 0, startedMs: 0, prompt: '', entries: [] })
        expect(idleSince('l-empty')).toBeUndefined()
        noteHumanPrompt('l-turns', 'fix it', 100)
        expect(view('l-turns')).toEqual({ humanTurn: 1, startedMs: 100, prompt: 'fix it', entries: [] })
        noteHumanPrompt('l-turns', 'next', 200)
        expect(view('l-turns')).toEqual({ humanTurn: 2, startedMs: 200, prompt: 'next', entries: [] })
    })

    test('the prompt is cut to 2000 characters', () => {
        noteHumanPrompt('l-long', 'x'.repeat(2500), 1)
        expect(view('l-long').prompt.length).toBe(2000)
    })

    test('a new prompt replaces the turn state instead of clearing it', () => {
        noteHumanPrompt('l-state', 'first', 100)
        const s1 = turnState('l-state')
        s1.blocked.add('r1')
        noteHumanPrompt('l-state', 'next', 300)
        const s2 = turnState('l-state')
        expect(s2).not.toBe(s1)
        expect(s2.blocked.size).toBe(0)
        expect(s1.blocked.has('r1')).toBe(true)
        s1.escaped.add('r2')
        expect(s2.escaped.size).toBe(0)
        expect(turnState('l-state')).toBe(s2)
    })

    test('a new prompt empties the entries', () => {
        noteHumanPrompt('l-clear', 'first', 100)
        noteCallStart('l-clear', { tool: 'Bash', command: 'ls', startMs: 10 })
        noteHumanPrompt('l-clear', 'second', 200)
        expect(view('l-clear').entries).toHaveLength(0)
    })

    test('idle is set at turn end and cleared at turn start', () => {
        noteTurnEnd('l-idle', 50)
        expect(idleSince('l-idle')).toBe(50)
        noteTurnStart('l-idle', 60)
        expect(idleSince('l-idle')).toBeUndefined()
        noteTurnEnd('l-idle', 70)
        expect(idleSince('l-idle')).toBe(70)
    })
})

describe('ledger calls', () => {
    test('a call end completes the stored entry in place', () => {
        noteHumanPrompt('l-call', 'go', 1)
        const e: Entry = { tool: 'Bash', command: 'ls', startMs: 10 }
        noteCallStart('l-call', e)
        noteCallEnd('l-call', e, true, 'fp1', 20)
        const entries = view('l-call').entries
        expect(entries).toHaveLength(1)
        expect(entries[0]).toBe(e)
        expect(e.isError).toBe(true)
        expect(e.fingerprint).toBe('fp1')
        expect(e.endMs).toBe(20)
    })

    test('a call end for an object that is not stored changes nothing', () => {
        noteHumanPrompt('l-stranger', 'go', 1)
        const e: Entry = { tool: 'Bash', command: 'ls', startMs: 10 }
        noteCallStart('l-stranger', e)
        const other: Entry = { tool: 'Bash', command: 'ls', startMs: 10 }
        noteCallEnd('l-stranger', other, true, 'fp', 20)
        expect(view('l-stranger').entries).toHaveLength(1)
        expect(e.endMs).toBeUndefined()
        expect(other.endMs).toBeUndefined()
        expect(other.isError).toBeUndefined()
    })

    test('a call end for an unknown session creates nothing', () => {
        const e: Entry = { tool: 'Bash', command: 'ls', startMs: 5 }
        noteCallEnd('l-nosession', e, false, 'f', 5)
        expect(e.endMs).toBeUndefined()
        expect(view('l-nosession').humanTurn).toBe(0)
    })

    test('the newest 400 calls are kept and the oldest dropped', () => {
        noteHumanPrompt('l-cap', 'go', 1)
        for (let i = 0; i <= 400; i++) {
            noteCallStart('l-cap', { tool: 'Bash', startMs: i })
        }
        const entries = view('l-cap').entries
        expect(entries).toHaveLength(400)
        expect(entries[0].startMs).toBe(1)
        expect(entries[399].startMs).toBe(400)
    })

    test('the view is a copy of the entries', () => {
        noteHumanPrompt('l-copy', 'go', 1)
        const v = view('l-copy')
        noteCallStart('l-copy', { tool: 'Bash', startMs: 1 })
        expect(v.entries).toHaveLength(0)
        expect(view('l-copy').entries).toHaveLength(1)
    })
})

describe('ledger agent progress', () => {
    test('a repeated fingerprint keeps the progress time and a change moves it', () => {
        noteAgentResult('l-agent', 'ag1', 'f1', 100)
        expect(agentProgress('l-agent', [{ agentId: 'ag1', type: 'Explore' }], 150)).toEqual([
            { agentId: 'ag1', type: 'Explore', lastProgressMs: 100 },
        ])
        noteAgentResult('l-agent', 'ag1', 'f1', 200)
        expect(agentProgress('l-agent', [{ agentId: 'ag1', type: 'Explore' }], 210)[0].lastProgressMs).toBe(100)
        noteAgentResult('l-agent', 'ag1', 'f2', 300)
        expect(agentProgress('l-agent', [{ agentId: 'ag1', type: 'Explore' }], 310)[0].lastProgressMs).toBe(300)
    })

    test('an agent that leaves the running list is forgotten and counts as first seen again', () => {
        noteAgentResult('l-forget', 'ag1', 'f1', 100)
        expect(agentProgress('l-forget', [{ agentId: 'ag2', type: 'general' }], 400)).toEqual([
            { agentId: 'ag2', type: 'general', lastProgressMs: 400 },
        ])
        noteAgentResult('l-forget', 'ag1', 'f1', 500)
        expect(agentProgress('l-forget', [{ agentId: 'ag1', type: 'Explore' }], 510)).toEqual([
            { agentId: 'ag1', type: 'Explore', lastProgressMs: 500 },
        ])
    })

    test('an agent still running keeps its record across polls', () => {
        noteAgentResult('l-keep', 'ag1', 'f1', 100)
        agentProgress('l-keep', [{ agentId: 'ag1', type: 'Explore' }], 150)
        agentProgress('l-keep', [{ agentId: 'ag1', type: 'Explore' }], 200)
        noteAgentResult('l-keep', 'ag1', 'f1', 250)
        expect(agentProgress('l-keep', [{ agentId: 'ag1', type: 'Explore' }], 300)[0].lastProgressMs).toBe(100)
    })

    test('progress follows the running order and an empty list forgets everyone', () => {
        const progress = agentProgress('l-order', [{ agentId: 'z', type: 'a' }, { agentId: 'a', type: 'b' }], 10)
        expect(progress.map((p) => p.agentId)).toEqual(['z', 'a'])
        expect(agentProgress('l-order', [], 20)).toEqual([])
        expect(agentProgress('l-order', [], 30)).toEqual([])
    })
})
