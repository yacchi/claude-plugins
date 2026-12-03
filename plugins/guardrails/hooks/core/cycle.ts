// The learning cycle: on an idle tick, at most once an hour across sessions, it evaluates the learned layer with
// the model-free CLI, sends the strongest signals to one Sonnet call, applies the entries that pass the code bounds
// and the identifier scan, and commits promotable entries on a local branch of the plugin's dev repo. No `$`:
// wiring calls it on every idle-timer tick without awaiting it, so it never rejects.
import { idleSince } from './ledger.ts'
import { stateDir } from './log.ts'
import { PROMOTED } from '../rules/promoted.ts'
import {
    acquireLock,
    appendHistory,
    applyEntries,
    endRun,
    invalidate,
    loadSnapshot,
    readLayer,
    readState,
    removeEntries,
    setStages,
    writeState,
} from './store.ts'
import { actionsOf, isSignal, learnRequest, parseDecisions } from './learn-prompt.ts'
import { keyOf, snapshotOf, withEntry } from './learned.ts'
import { validateEntry } from './validate.ts'
import type { Io, SessionFacts } from './io.ts'
import type { Rule } from './types.ts'
import type { HistoryEvent, LearnState } from './store.ts'
import type { Signal } from './learn-prompt.ts'
import type { LearnedEntry, Stage } from './learned.ts'

export const LEARN_IDLE_MS = 300_000        // the main loop has been idle at least this long
export const LEARN_GAP_MS = 3_600_000       // between runs across sessions (state.lastRunMs)
export const LABEL_GAP_MS = 86_400_000      // a labels-only model call at most this often
export const PROMOTE_GAP_MS = 86_400_000
export const MIN_WEIGHT = 3                 // summed weight of the learn signals that starts a model call
export const MAX_SIGNALS = 6
export const MAX_LABELS = 3
export const PY_TIMEOUT_MS = 300_000        // under $.process.run's 600_000 cap; store's LOCK_MS covers 4 runs + the model call

type Obj = Record<string, unknown>
type Py = (args: readonly string[], stdin?: string) => Promise<Obj | undefined>
type Ctx = { io: Io, rules: readonly Rule[], s: SessionFacts, now: number, st: LearnState, py: Py, common: readonly string[] }

const ID_CHARS = '0123456789abcdefghijklmnopqrstuvwxyz'

// One run per process: the timer ticks every minute, and a run can outlast many ticks.
let active = false

const isObj = (x: unknown): x is Obj => typeof x === 'object' && x !== null && !Array.isArray(x)

const arr = (x: unknown): readonly unknown[] => Array.isArray(x) ? x : []

const strs = (x: unknown): string[] => arr(x).filter((v): v is string => typeof v === 'string')

const hasOwn = (o: object, key: string): boolean => Object.prototype.hasOwnProperty.call(o, key)

const isManaged = (rule: Rule): boolean => rule.managed === true

const byTs = (a: Signal, b: Signal): number => a.ts < b.ts ? -1 : b.ts < a.ts ? 1 : 0

const newId = (): string => {
    let id = 'L'
    for (let i = 0; i < 10; i += 1) {
        id += ID_CHARS[Math.floor(Math.random() * 36)]
    }

    return id
}

async function projectsDir(io: Io): Promise<string | undefined> {
    const config = await io.env('CLAUDE_CONFIG_DIR')
    if (config) {
        return `${config}/projects`
    }
    const base = (await io.env('HOME')) || (await io.env('USERPROFILE'))

    return base ? `${base}/.claude/projects` : undefined
}

// Another session may have taken an expired lock while this run waited on the CLI or the model.
async function owns(c: Ctx): Promise<boolean> {
    const cur = await readState(c.io)
    const t = await c.io.now()

    return cur.lock.session === c.s.id && cur.lock.untilMs > t
}

export async function onLearnTick(io: Io, rules: readonly Rule[], s: SessionFacts): Promise<void> {
    if (active) {
        return
    }
    active = true
    try {
        await tick(io, rules, s)
    } catch {
        // fail open
    } finally {
        active = false
    }
}

async function tick(io: Io, rules: readonly Rule[], s: SessionFacts): Promise<void> {
    const now = await io.now()
    const idle = idleSince(s.id)
    if (idle === undefined || now - idle < LEARN_IDLE_MS) {
        return
    }
    if ((await io.subscription()) !== true) {
        return
    }
    const st = await readState(io)
    if (now - st.lastRunMs < LEARN_GAP_MS) {
        return
    }
    if (!(await acquireLock(io, s.id, now))) {
        return
    }
    try {
        await lockedRun(io, rules, s, now, st)
    } finally {
        await endRun(io, s.id, now)
    }
}

async function lockedRun(io: Io, rules: readonly Rule[], s: SessionFacts, now: number, st: LearnState): Promise<void> {
    const state = await stateDir(io)
    const projects = await projectsDir(io)
    if (state === undefined || projects === undefined) {
        return
    }
    const cli = ['python3', io.pluginRoot + '/bin/guardrails-measure']
    const common = ['--json', '--state', state, '--projects', projects]
    const py: Py = async (args, stdin) => {
        try {
            const argv = [...cli, ...args]
            const r = stdin === undefined ? await io.run(argv, PY_TIMEOUT_MS) : await io.run(argv, PY_TIMEOUT_MS, stdin)
            if (r.exitCode !== 0) {
                return undefined
            }
            const text = typeof r.stdout === 'string' ? r.stdout : ''
            const v: unknown = JSON.parse(text.trim())

            return isObj(v) ? v : undefined
        } catch {
            return undefined
        }
    }
    const c: Ctx = { io, rules, s, now, st, py, common }

    const ev = await evaluate(c)
    const go = await learn(c)
    if (!go) {
        return
    }
    await promote(c, ev)
}

// Step 4: shipped stages are seeded first so evaluate sees them; a local key always wins.
async function evaluate(c: Ctx): Promise<Obj | undefined> {
    const { io, rules, now } = c
    const seedLayer = await readLayer(io)
    for (const rule of rules) {
        const stage = PROMOTED.stages[rule.id]
        if (!isManaged(rule) || stage === undefined || hasOwn(seedLayer.stages, rule.id)) {
            continue
        }
        await setStages(io, [{ rule: rule.id, stage, reason: 'shipped' }], now)
    }

    const ev = await c.py(['evaluate', ...c.common])
    if (ev === undefined) {
        return undefined
    }
    for (const item of arr(ev.rollback)) {
        if (isObj(item) && typeof item.id === 'string' && typeof item.reason === 'string') {
            await removeEntries(io, [item.id], 'rollback', item.reason, now)
        }
    }
    const stages: { rule: string, stage: Stage, reason: string }[] = []
    for (const item of arr(ev.stages)) {
        if (!isObj(item) || typeof item.rule !== 'string' || typeof item.reason !== 'string') {
            continue
        }
        if (item.stage !== 'candidate' && item.stage !== 'blocking') {
            continue
        }
        const name = item.rule
        if (!rules.some(r => r.id === name && isManaged(r))) {
            continue
        }
        stages.push({ rule: name, stage: item.stage, reason: item.reason })
    }
    if (stages.length > 0) {
        await setStages(io, stages, now)
    }
    // Read after the rollbacks: a shipped copy of a local entry makes the local one redundant.
    const layer = await readLayer(io)
    const shippedIds = new Set(PROMOTED.entries.map(e => e.id))
    const drop = layer.entries.filter(e => shippedIds.has(e.id)).map(e => e.id)
    if (drop.length > 0) {
        await removeEntries(io, drop, 'drop', 'shipped', now)
    }

    return ev
}

const textsOf = (e: LearnedEntry): string[] => {
    const out: string[] = []
    const add = (v: unknown): void => {
        if (typeof v === 'string') {
            out.push(v)
        }
    }
    add(e.pattern)
    add(e.example?.text)
    const f = e.fixture
    add(f?.finalText)
    add(f?.promptText)
    add(f?.turnPrompt)
    const calls = [...arr(f?.calls), f?.pending]
    for (const call of calls) {
        if (!isObj(call)) {
            continue
        }
        add(call.command)
        add(call.description)
        add(call.prompt)
        add(call.filePath)
        add(call.subagentType)
    }
    add(e.reason)

    return out
}

// Steps 5 and 6. Returns false when the lock was lost, which ends the run before promotion.
async function learn(c: Ctx): Promise<boolean> {
    const { io, rules, now, st } = c
    const raw = (await c.py(['signals', ...c.common]))?.signals
    const list = Array.isArray(raw) ? raw.filter(isSignal) : []
    const learnSignals = list
        .filter(x => x.kind !== 'recorded')
        .sort((a, b) => b.weight - a.weight || byTs(a, b))
        .slice(0, MAX_SIGNALS)
    const sendLearn = learnSignals.reduce((n, x) => n + x.weight, 0) >= MIN_WEIGHT
    const waiting = list.filter(x => x.kind === 'recorded').sort(byTs)
    const labelSignals = sendLearn || (now - st.lastLabelMs >= LABEL_GAP_MS && waiting.length >= MAX_LABELS)
        ? waiting.slice(0, MAX_LABELS)
        : []
    const batch = [...(sendLearn ? learnSignals : []), ...labelSignals]
    if (batch.length === 0) {
        return true
    }

    invalidate()
    const snap = await loadSnapshot(io, now)
    let answer: { isAnswered: boolean, text?: string } | undefined
    try {
        answer = await io.complete(learnRequest(rules, snap, batch))
    } catch {
        answer = undefined
    }
    if (!(answer?.isAnswered === true && typeof answer.text === 'string' && answer.text !== '')) {
        // The signals stay unprocessed, so the next run sends them again.
        return true
    }
    const actions = actionsOf(rules, snap, batch, parseDecisions(answer.text, batch), now, newId)
    const rejectOf = (e: LearnedEntry, reason: string) => ({ rule: e.rule, signal: e.signals?.[0] ?? '', reason })

    const blocked = new Set(st.blocked)
    const blockedRejects: { rule: string, signal: string, reason: string }[] = []
    const candidates: LearnedEntry[] = []
    for (const e of actions.entries) {
        if (blocked.has(keyOf(e))) {
            blockedRejects.push(rejectOf(e, 'rolled back before'))
        } else {
            candidates.push(e)
        }
    }

    const identRejects: { rule: string, signal: string, reason: string }[] = []
    const rest: LearnedEntry[] = []
    if (candidates.length > 0) {
        const texts: string[] = []
        const ranges: { from: number, to: number }[] = []
        for (const e of candidates) {
            const own = textsOf(e)
            ranges.push({ from: texts.length, to: texts.length + own.length })
            texts.push(...own)
        }
        const out = await c.py(['scan', ...c.common], JSON.stringify({ texts }))
        const hits = out?.hits
        const valid = Array.isArray(hits) && hits.every(h => isObj(h)
            && typeof h.index === 'number' && Number.isInteger(h.index) && h.index >= 0 && h.index < texts.length
            && typeof h.kind === 'string')
        candidates.forEach((e, i) => {
            if (!valid) {
                identRejects.push(rejectOf(e, 'identifier:scan-failed'))

                return
            }
            const { from, to } = ranges[i]!
            const kinds = [...new Set((hits as Obj[])
                .filter(h => (h.index as number) >= from && (h.index as number) < to)
                .map(h => h.kind as string))].sort()
            if (kinds.length > 0) {
                identRejects.push(rejectOf(e, 'identifier:' + kinds.join(',')))
            } else {
                rest.push(e)
            }
        })
    }
    const rejects = [...actions.rejects, ...blockedRejects, ...identRejects]

    if (!(await owns(c))) {
        return false
    }
    if (rest.length > 0) {
        await applyEntries(io, rest, now)
    }
    const events: HistoryEvent[] = [
        ...actions.labels.map((l): HistoryEvent => ({ event: 'label', rule: l.rule, signal: l.signal, verdict: l.verdict })),
        ...rejects.map((r): HistoryEvent => ({ event: 'reject', rule: r.rule, signal: r.signal, reason: r.reason })),
    ]
    if (events.length > 0) {
        await appendHistory(io, events, now)
    }
    const cur = await readState(io)
    const seen = new Set(cur.processed)
    const added = [...new Set(batch.map(x => x.id))].filter(id => !seen.has(id))
    await writeState(io, {
        ...cur,
        processed: [...cur.processed, ...added],
        lastLabelMs: labelSignals.length > 0 ? now : cur.lastLabelMs,
    })

    return true
}

// Step 7: promotion commits on a local branch of the dev repo; the CLI never pushes.
async function promote(c: Ctx, ev: Obj | undefined): Promise<void> {
    const { io, rules, s, now, st } = c
    if (ev === undefined || now - st.lastPromoteMs < PROMOTE_GAP_MS) {
        return
    }
    if (!(await owns(c))) {
        return
    }
    if (!s.root) {
        return
    }
    try {
        const plugin: unknown = JSON.parse(await io.read(`${s.root}/plugins/guardrails/.claude-plugin/plugin.json`))
        if (!isObj(plugin) || plugin.name !== 'guardrails') {
            return
        }
        await io.read(`${s.root}/.claude-plugin/marketplace.json`)
    } catch {
        return
    }

    const layer = await readLayer(io)
    // Validated against the shipped layer alone: against the local one, every local entry is its own duplicate.
    let shipped = snapshotOf(undefined, PROMOTED)
    const ids: string[] = []
    for (const id of strs(ev.promotable)) {
        const entry = layer.entries.find(e => e.id === id)
        if (entry === undefined) {
            continue
        }
        const rule = rules.find(r => r.id === entry.rule)
        if (rule === undefined) {
            continue
        }
        const { signals: _signals, ...bare } = entry
        const e0: LearnedEntry = { ...bare, appliedMs: 0 }
        if (validateEntry(rule, shipped, e0) === undefined) {
            ids.push(id)
            shipped = withEntry(shipped, e0)
        }
    }
    const stages = strs(ev.promotable_stages)
        .filter(name => rules.some(r => r.id === name && isManaged(r)) && PROMOTED.stages[name] !== 'blocking')
    if (ids.length === 0 && stages.length === 0) {
        return
    }

    const out = await c.py(['promote', ...c.common, '--repo', s.root, '--ids', ids.join(','), '--stages', stages.join(',')])
    if (out === undefined) {
        return
    }
    if (out.status === 'committed') {
        await appendHistory(io, [{
            event: 'promote',
            branch: typeof out.branch === 'string' ? out.branch : '',
            version: typeof out.version === 'string' ? out.version : '',
            ids: strs(out.ids),
        }], now)
    }
    const cur = await readState(io)
    await writeState(io, { ...cur, lastPromoteMs: now })
}
