import type { Io } from '../lib/io.ts'
import { agentExec } from '../lib/config.ts'
import type { Verdict } from '../router/verdict.ts'

// The stall watch (docs/design-stall-watch.md). Every agent the main loop
// spawns is put in the session's ledger at agent.spawn, so nobody has to
// remember to watch it; a timer the module starts at session.start asks
// `agent-exec hook stall-check` once a minute, and this file carries out what
// it answers: the instructor is told through a prompt (it enters a running
// turn at its next step, or starts one), the person through their own
// notification channel. It never stops or starts an agent itself: the
// instructor decides that. Everything fails open.

// The tick period: a stall is found at most this long after its limit.
export const STALL_TICK_MS = 60_000

// What the watch does beyond the Io: the module builds these from `$`.
export type StallActs = {
    // A prompt for the main loop ($.prompt.submit with wait: false).
    submit: (text: string) => Promise<void>,
    // A notification for the person (PushNotification, else $.ui.notify); false when it was not sent.
    notify: (text: string) => Promise<boolean>,
    toast: (text: string) => void,
    // Whether the session is watched now (sessionWatched, built from `$`).
    watched: () => Promise<boolean>,
    // Whether the session records spawns (spawnRecorded): not a hosted worker.
    records: () => Promise<boolean>,
}

type Action = {
    kind: string,
    agent: string,
    prompt?: string,
    notify?: string,
    toast?: string,
}

// The switches, read as agent-exec reads them (enforcement.stall: off is
// agent-exec's to honour).
const envOff = async (io: Io, name: 'ORCHESTRA_STALL_GUARD' | 'ORCHESTRA_ENFORCEMENT'): Promise<boolean> =>
    await io.env(name).catch(() => undefined) === 'off'
const isOff = async (io: Io): Promise<boolean> =>
    await envOff(io, 'ORCHESTRA_STALL_GUARD') || await envOff(io, 'ORCHESTRA_ENFORCEMENT')

// What the module keeps between ticks, per module instance (a reload starts
// over, and the first tick after it asks once whatever the count). `gen`
// counts finished registrations: a check that started before one finished
// may not have seen it, so its count of 0 is not taken.
const state = { watching: -1, running: false, gen: 0, reason: '', session: undefined as boolean | undefined, timer: undefined as (() => void) | undefined, touchOff: false }

// For the tests.
export const resetStallState = (): void => {
    state.watching = -1
    state.running = false
    state.gen = 0
    state.reason = ''
    state.session = undefined
    state.timer = undefined
    state.touchOff = false
}

// Whether a spawn goes in the ledger: everywhere but a hosted worker
// session. A session that draws nowhere yet still records its spawns: the
// timer always runs, and the tick after a screen attaches judges them
// (sessionWatched); one that never draws only keeps the ledger's check time,
// and the ledger expires with the others.
export const spawnRecorded = async (verdict: () => Promise<Verdict>): Promise<boolean> => await verdict() !== 'worker'

// Whether this session is watched at all: not one that draws nowhere (a -p
// run: nobody to tell, and a prompt put into it would only stretch the run)
// nor a hosted worker session (the wave that started it watches it); the
// board leaves out the same two. Only a definite answer is kept: no surface
// may be a session a screen attaches to later, and an unknown verdict
// watches, so both are asked again at the next tick.
export const sessionWatched = async (surfaces: () => Promise<number>, verdict: () => Promise<Verdict>): Promise<boolean> => {
    if (state.session !== undefined) {
        return state.session
    }
    if (await surfaces() === 0) {
        return false
    }
    const v = await verdict()
    if (v !== 'unknown') {
        state.session = v !== 'worker'
    }

    return v !== 'worker'
}

// The watch's one timer per module instance, started at session.start or,
// should a seated hook hold that back, at the first main-loop turn. It runs
// in every session: whether the session is watched is asked at each tick
// (stallTick), so a screen that attaches later is watched from the next
// minute, with no turn needed.
export const ensureStallTimer = (every: (ms: number, fn: () => void) => () => void, tick: () => void): void => {
    if (state.timer === undefined) {
        state.timer = every(STALL_TICK_MS, tick)
    }
}

// Puts a spawn in the ledger unless this session records none.
export const recordSpawn = async (io: Io, verdict: () => Promise<Verdict>, spawn: SpawnSeen, agentId: string | undefined): Promise<void> => {
    if (await spawnRecorded(verdict).catch(() => true)) {
        await registerSpawn(io, spawn, agentId)
    }
}

// agent-exec's answer, or undefined when it is not a JSON object.
const parsed = (stdout: string): Record<string, unknown> | undefined => {
    try {
        const v: unknown = JSON.parse(stdout)

        return typeof v === 'object' && v !== null ? v as Record<string, unknown> : undefined
    } catch {
        return undefined
    }
}

// The spawn as agent.spawn gives it, and its answer.
export type SpawnSeen = {
    parentAgentId?: string,
    subagentType: string,
    description: string,
    prompt: string,
    background: boolean,
    isTeammate?: boolean,
    workflow?: unknown,
    resume?: unknown,
}

// Records a spawn of the main loop. A subagent's own spawns are not entries:
// they count as their ancestor's activity, read from the transcripts. Teammates
// and workflow agents have their own lifecycles and are left out.
export const registerSpawn = async (io: Io, spawn: SpawnSeen, agentId: string | undefined): Promise<void> => {
    try {
        if (!agentId || spawn.parentAgentId || spawn.isTeammate || spawn.workflow !== undefined || await isOff(io)) {
            return
        }
        const sessionId = await io.sessionId()
        if (!sessionId) {
            return
        }
        const args = ['hook', 'stall-register', '--session', sessionId, '--agent', agentId,
            `--type=${spawn.subagentType}`, `--description=${spawn.description}`, `--prompt=${spawn.prompt.slice(0, 16000)}`]
        if (spawn.background) {
            args.push('--background')
        }
        const r = await agentExec(io, args, 10000)
        const answer = r.kind === 'ok' ? parsed(r.stdout) : undefined
        if (answer?.off === true) {
            return
        }
        if (answer !== undefined && answer.reason === undefined) {
            state.watching = Math.max(state.watching, 0) + 1
        } else {
            // the next tick asks whatever it last heard, and the person can see why
            state.watching = -1
            const why = r.kind !== 'ok' ? r.kind : typeof answer?.reason === 'string' ? answer.reason : 'no answer'
            io.log(`orchestra stall watch: could not register agent ${agentId} (${why.slice(0, 160)}); it may go unwatched`)
        }
        state.gen++
    } catch {
        // fail open: an unregistered agent is only unwatched
    }
}

// One tick. Skips while the previous one runs (a handoff probes git and gh)
// and once a check said nothing is watched, until the next spawn.
export const stallTick = async (io: Io, acts: StallActs): Promise<void> => {
    if (state.running || state.watching === 0) {
        return
    }
    state.running = true
    try {
        if (await isOff(io)) {
            return
        }
        const sessionId = await io.sessionId()
        if (!sessionId) {
            return
        }
        if (!await acts.watched()) {
            // Not watched (yet): judge nothing, but keep the ledger's check
            // time current, or the first real check after a screen attaches
            // takes the unwatched time for a suspension. Not in a hosted
            // worker, which records nothing; elsewhere a session without a
            // ledger costs one quick agent-exec run a minute (a reload
            // forgets what this module recorded, the ledger does not).
            if (!state.touchOff && await acts.records()) {
                const r = await agentExec(io, ['hook', 'stall-check', '--session', sessionId, '--touch'], 10000)
                // the watch is off in the configuration: stop asking
                if (r.kind === 'ok' && parsed(r.stdout)?.off === true) {
                    state.touchOff = true
                }
            }

            return
        }
        const gen = state.gen
        const agents = (await io.agents()).map(a => ({ id: a.id, status: a.status, ...(a.parentId ? { parentId: a.parentId } : {}), ...(a.cwd ? { cwd: a.cwd } : {}) }))
        const r = await agentExec(io, ['hook', 'stall-check', '--session', sessionId, `--agents=${JSON.stringify(agents)}`], 60000)
        if (r.kind !== 'ok') {
            return
        }
        const data = parsed(r.stdout)
        if (data === undefined) {
            return
        }
        if (typeof data.reason === 'string') {
            // the ledger could not be read or written: its count is not the
            // truth, so keep asking every tick (said once per new reason)
            if (data.reason !== state.reason) {
                state.reason = data.reason
                io.log(`orchestra stall watch: the check failed (${data.reason.slice(0, 160)}); retrying every minute`)
            }
        } else if (typeof data.watching === 'number' && (data.watching > 0 || state.gen === gen)) {
            state.reason = ''
            state.watching = data.watching
        }
        // actions are told even with a reason: agent-exec prints only those it
        // recorded, or those it must tell again if their record failed
        for (const a of Array.isArray(data.actions) ? data.actions as Action[] : []) {
            act(a, acts)
        }
    } catch {
        // fail open
    } finally {
        state.running = false
    }
}

// Neither the prompt nor the notification is awaited: a prompt resolves only
// once it enters the main loop, which a long tool call there can hold for
// minutes, and the watch must keep ticking (and escalating) meanwhile.
const act = (a: Action, acts: StallActs): void => {
    if (a.toast) {
        try {
            acts.toast(a.toast)
        } catch {
            // a toast is decoration
        }
    }
    if (a.kind === 'stall' && a.prompt) {
        const prompt = a.prompt
        void Promise.resolve()
            .then(() => acts.submit(prompt))
            // the instructor could not be told: tell the person now
            .catch(() => acts.notify(`${prompt.split('\n')[0]} (the instructor could not be told)`))
            .catch(() => false)
    } else if (a.kind === 'escalate' && a.notify) {
        const text = a.notify
        void Promise.resolve().then(() => acts.notify(text)).catch(() => false)
    }
}
