// The only file that touches `$`: it turns engine events into calls of the entry points in runtime.ts
// and stop.ts and holds no rule logic. Every helper that takes `$` is a function declaration, because
// the engine follows `$` only into those.
import type { EngineInterface, On, Timer } from 'claude-code'
import type { Io, SessionFacts } from './io.ts'
import { onLearnTick } from './cycle.ts'
import { inScope, isHumanPrompt } from './context.ts'
import { onAgentResult, onPrompt, onToolCall, onToolResult, onTurnStart } from './runtime.ts'
import { onIdle, onStop, onTurnEnd } from './stop.ts'
import { RULES } from '../rules/index.ts'

const IDLE_TICK_MS = 60_000
const MEASURE_TIMEOUT_MS = 600_000

// Scope is computed once per session, from its first main-loop event; a rejection is cached as out of scope.
const facts = new Map<string, Promise<SessionFacts | undefined>>()
const timers = new Map<string, Timer>()

export function ioOf($: EngineInterface): Io {
    return {
        env: (name) => {
            switch (name) {
                case 'CLAUDE_CONFIG_DIR': return $.env.get('CLAUDE_CONFIG_DIR')
                case 'HOME': return $.env.get('HOME')
                case 'USERPROFILE': return $.env.get('USERPROFILE')
                case 'XDG_STATE_HOME': return $.env.get('XDG_STATE_HOME')
            }
        },
        read: (path) => $.fs.read(path),
        write: (path, text) => $.fs.write(path, text),
        run: async (argv, timeoutMs, stdin) => {
            const r = await $.process.run(argv, stdin === undefined ? { timeoutMs } : { timeoutMs, stdin })

            return { exitCode: r.exitCode, stdout: r.stdout ?? '', stderr: r.stderr ?? '' }
        },
        now: () => $.clock.now(),
        complete: (req) => $.model.complete(req),
        subscription: async () => ((await $.session.usage()).rateLimits ?? []).length > 0,
        messages: () => $.session.messages(),
        pluginRoot: $.plugin.root,
    }
}

async function mainFacts($: EngineInterface): Promise<SessionFacts | undefined> {
    const id = await $.session.id()
    if (id === '') {
        return undefined
    }
    const cached = facts.get(id)
    if (cached !== undefined) {
        return cached
    }
    // Set before it settles, so concurrent first events share one computation.
    const computed = (async () => {
        const [cwd, root, surfaces, home, userProfile, xdgStateHome] = await Promise.all([
            $.session.cwd(),
            $.session.root(),
            $.session.surfaces(),
            $.env.get('HOME'),
            $.env.get('USERPROFILE'),
            $.env.get('XDG_STATE_HOME'),
        ])
        const accepted = inScope({
            surfaces: surfaces.length,
            cwd,
            home: home || userProfile || undefined,
            xdgStateHome: xdgStateHome || undefined,
        })

        return accepted ? { id, cwd, root } : undefined
    })().catch(() => undefined)
    facts.set(id, computed)

    return computed
}

// Never computes: a subagent's cwd is its own tree, not the session's.
async function cachedFacts($: EngineInterface): Promise<SessionFacts | undefined> {
    const pending = facts.get(await $.session.id())

    return pending === undefined ? undefined : await pending
}

// Not awaited and without `wait`: the default queues the re-prompt as the next turn once this one ends.
function submit($: EngineInterface, text: string | undefined): void {
    if (text) {
        void $.prompt.submit({ text }).catch(() => undefined)
    }
}

function startIdle($: EngineInterface, s: SessionFacts): void {
    if (!timers.has(s.id)) {
        timers.set(s.id, $.clock.every(IDLE_TICK_MS, () => {
            void idleTick($, s).catch(() => undefined)
        }))
    }
}

async function idleTick($: EngineInterface, s: SessionFacts): Promise<void> {
    const io = ioOf($)
    // Not awaited: a learning run can take minutes and must never delay or drop the stall check.
    void onLearnTick(io, RULES, s).catch(() => undefined)
    const running = (await $.agent.list())
        .filter(a => a.status === 'running')
        .map(a => ({ agentId: a.id, type: a.type ?? '' }))
    submit($, await onIdle(io, RULES, s, running))
}

async function measure($: EngineInterface, args: string): Promise<{ text: string }> {
    const r = await $.process.run(
        ['python3', $.plugin.root + '/bin/guardrails-measure', ...args.split(/\s+/).filter(a => a !== '')],
        { timeoutMs: MEASURE_TIMEOUT_MS },
    )
    if (r.exitCode === 0) {
        return { text: r.stdout.trim() === '' ? 'guardrails-measure printed nothing.' : r.stdout }
    }
    const detail = (r.stderr || r.stdout).trim()

    return { text: 'guardrails-measure exited with code ' + r.exitCode + (detail ? ':\n' + detail : '') }
}

export function registerGuardrails(on: On): void {
    on('session.start', { isInteractive: true }, async ($, e, next) => {
        try {
            await $.command.register({
                name: 'measure',
                description: 'Show guardrails trends: human-turn signals and rule outcomes from the transcripts and the fire log',
                argumentHint: '[--since YYYY-MM-DD] [--until YYYY-MM-DD] [--bucket week|day] [--json]',
            })
        } catch {
            // the command must never break a session start
        }

        return next(e)
    }).catch(($, e, next) => next(e))

    on('command.run', { command: 'measure' }, ($, e) => measure($, String(e.args ?? '')))
        .catch(() => ({ text: 'guardrails: /guardrails:measure could not run (it needs python3 3.9+ on PATH).' }))

    // Context goes in through `next`: added to the answer after `next`, it is dropped.
    on('prompt.submit', async ($, e, next) => {
        if (!isHumanPrompt(e)) {
            return next(e)
        }
        const s = await mainFacts($)
        if (s === undefined) {
            return next(e)
        }
        const text = await onPrompt(ioOf($), RULES, s, String(e.text))

        return next(text ? { ...e, context: [...(e.context ?? []), text] } : e)
    }).catch(($, e, next) => next(e))

    on('turn.start', async ($, e, next) => {
        if (!e.agentId) {
            const s = await mainFacts($)
            if (s !== undefined) {
                await onTurnStart(ioOf($), s)
            }
        }

        return next(e)
    }).catch(($, e, next) => next(e))

    // `e` reaches `next` as received: auto mode reviewed that input. Nothing after `next` may throw, or the
    // `.catch` would run `next(e)` and so the tool a second time.
    on('tool.call', async ($, e, next) => {
        const io = ioOf($)
        const input = e as unknown as Readonly<Record<string, unknown>>
        if (e.agentId) {
            const s = await cachedFacts($)
            const answer = await next(e)
            if (s !== undefined) {
                await onAgentResult(io, s, String(e.agentId), answer.result).catch(() => undefined)
            }

            return answer
        }
        const s = await mainFacts($)
        if (s === undefined) {
            return next(e)
        }
        const call = await onToolCall(io, RULES, s, String(e.tool), input)
        if (call.deny) {
            return { deny: call.deny }
        }
        const answer = await next(e)
        if (call.entry) {
            await onToolResult(io, s, call.entry, answer.deny !== undefined || answer.isError === true, answer.result).catch(() => undefined)
        }

        return call.context ? { ...answer, context: [...(answer.context ?? []), call.context] } : answer
    }).catch(($, e, next) => next(e))

    on('turn.complete', async ($, e, next) => {
        if (!e.agentId) {
            const s = await mainFacts($)
            if (s !== undefined) {
                const io = ioOf($)
                startIdle($, s)
                if (e.reason === 'answer' && e.isAborted !== true) {
                    submit($, await onStop(io, RULES, s, String(e.answer ?? '')))
                } else {
                    await onTurnEnd(io, s)
                }
            }
        }

        return next(e)
    }).catch(($, e, next) => next(e))

    on('session.end', async ($, e, next) => {
        const id = String(e.sessionId ?? '')
        timers.get(id)?.cancel()
        timers.delete(id)
        facts.delete(id)

        return next(e)
    }).catch(($, e, next) => next(e))
}
