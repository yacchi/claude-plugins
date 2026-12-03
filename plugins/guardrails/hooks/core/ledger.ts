// Per-session ledger of the main loop's tool calls, human turns and agent
// progress. State lives in module-level Maps keyed by session id and is never
// persisted. Every function is synchronous and never throws: a failure leaves
// the state alone and returns the empty value of its type, because a guard
// that throws would break the session it is meant to protect.

// One main-loop tool call (field lengths per context.ts entryOf).
export type Entry = {
    tool: string,
    command?: string,
    description?: string,
    subagentType?: string,
    prompt?: string,
    filePath?: string,
    isError?: boolean,       // undefined until the result is in
    fingerprint?: string,    // undefined until the result is in
    startMs: number,
    endMs?: number,
}

// The current human turn: since the last person's prompt (plugin prompts never open one).
export type TurnView = {
    humanTurn: number,          // 1-based; 0 before the first person's prompt
    startedMs: number,
    prompt: string,             // the opening prompt, first 2000 chars
    entries: readonly Entry[],  // main-loop calls, oldest first
}

export type AgentProgress = { agentId: string, type: string, lastProgressMs: number }

// Per human turn; evaluate updates it.
export type TurnState = { blocked: Set<string>, escaped: Set<string> }

type AgentRecord = { type: string, lastProgressMs: number, fingerprint?: string }

type Session = {
    humanTurn: number,
    startedMs: number,
    prompt: string,
    entries: Entry[],
    state: TurnState,
    idleSince: number | undefined,
    agents: Map<string, AgentRecord>,
}

// The newest calls kept per turn; a long turn must not grow the ledger without bound.
const MAX_ENTRIES = 400
const MAX_PROMPT = 2000

const sessions = new Map<string, Session>()

const freshState = (): TurnState => ({ blocked: new Set(), escaped: new Set() })

const emptyView = (): TurnView => ({ humanTurn: 0, startedMs: 0, prompt: '', entries: [] })

// Creates the session on first use. Readers must not call this.
const get = (session: string): Session => {
    let found = sessions.get(session)
    if (found === undefined) {
        found = {
            humanTurn: 0,
            startedMs: 0,
            prompt: '',
            entries: [],
            state: freshState(),
            idleSince: undefined,
            agents: new Map(),
        }
        sessions.set(session, found)
    }
    return found
}

export function noteHumanPrompt(session: string, text: string, nowMs: number): void {
    try {
        const s = get(session)
        s.humanTurn += 1
        s.startedMs = nowMs
        s.prompt = text.slice(0, MAX_PROMPT)
        s.entries = []
        // A new object, not a cleared one: a judge still running on the previous
        // turn holds the old object and must not reach this turn's sets.
        s.state = freshState()
    } catch {
        // fail open: keep the previous turn
    }
}

export function noteTurnStart(session: string, nowMs: number): void {
    try {
        get(session).idleSince = undefined
    } catch {
        // fail open
    }
}

export function noteTurnEnd(session: string, nowMs: number): void {
    try {
        get(session).idleSince = nowMs
    } catch {
        // fail open
    }
}

export function noteCallStart(session: string, entry: Entry): void {
    try {
        const s = get(session)
        s.entries.push(entry)
        const excess = s.entries.length - MAX_ENTRIES
        if (excess > 0) {
            s.entries.splice(0, excess)
        }
    } catch {
        // fail open
    }
}

export function noteCallEnd(session: string, entry: Entry, isError: boolean, fingerprint: string, nowMs: number): void {
    try {
        const s = sessions.get(session)
        if (s === undefined || !s.entries.includes(entry)) {
            return
        }
        entry.isError = isError
        entry.fingerprint = fingerprint
        entry.endMs = nowMs
    } catch {
        // fail open
    }
}

export function noteAgentResult(session: string, agentId: string, fingerprint: string, nowMs: number): void {
    try {
        const s = get(session)
        const previous = s.agents.get(agentId)
        const unchanged = previous !== undefined && previous.fingerprint === fingerprint
        s.agents.set(agentId, {
            type: previous?.type ?? '',
            lastProgressMs: unchanged ? previous.lastProgressMs : nowMs,
            fingerprint,
        })
    } catch {
        // fail open
    }
}

export function view(session: string): TurnView {
    try {
        const s = sessions.get(session)
        if (s === undefined) {
            return emptyView()
        }
        return {
            humanTurn: s.humanTurn,
            startedMs: s.startedMs,
            prompt: s.prompt,
            entries: s.entries.slice(),
        }
    } catch {
        return emptyView()
    }
}

export function turnState(session: string): TurnState {
    try {
        return get(session).state
    } catch {
        return freshState()
    }
}

export function idleSince(session: string): number | undefined {
    try {
        return sessions.get(session)?.idleSince
    } catch {
        return undefined
    }
}

export function agentProgress(session: string, running: readonly { agentId: string, type: string }[], nowMs: number): AgentProgress[] {
    try {
        const s = get(session)
        const next = new Map<string, AgentRecord>()
        const result: AgentProgress[] = []
        for (const item of running) {
            const previous = s.agents.get(item.agentId)
            // First seen here: progress starts now. A known agent keeps its progress
            // time and fingerprint, so reporting it again does not count as progress.
            const lastProgressMs = previous === undefined ? nowMs : previous.lastProgressMs
            const record: AgentRecord = { type: item.type, lastProgressMs }
            if (previous?.fingerprint !== undefined) {
                record.fingerprint = previous.fingerprint
            }
            next.set(item.agentId, record)
            result.push({ agentId: item.agentId, type: item.type, lastProgressMs })
        }
        // Agents absent from `running` are forgotten.
        s.agents = next
        return result
    } catch {
        return []
    }
}
