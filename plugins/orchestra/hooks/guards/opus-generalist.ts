import type { Io } from '../lib/io.ts'
import { field } from '../lib/agents.ts'
import { isOff, loadEnforcement } from '../lib/config.ts'
import { hasEscape } from '../lib/shell.ts'
import { verdictOf } from '../router/verdict.ts'

// A generic subagent (general-purpose, claude, Explore, or no type) on Opus or
// Fable: named, or inherited by omitting `model`. Sonnet is the default for
// this work; the top tier needs a stated reason.
//
// Every such spawn is denied, by the main loop and by subagents alike, and the
// retry too. A 30-day review (2026-12) found 776 generalists on Opus, 43% of
// all subagent cost: 749 of them named `model: opus`, and most were spawned by
// another subagent, one per review round. A guard that spoke once, to the main
// loop, about omitted models only, saw almost none of them.
//
// The way through is `[orchestra:allow-opus: <reason>]` in the prompt or
// description. Agent types with a pinned tier (orchestra-deep, another
// plugin's agents) are not generic and never reach this check.
// ORCHESTRA_OPUS_NUDGE=off or enforcement.opus_generalist: off; fail-open.
//
// Scope: a session whose verdict (router/verdict.ts) is "instructor". On a
// Sonnet session an omitted model is not an Opus spawn.

const disabled = new Map<string, boolean>()

const how = (model: string): string => model === ''
    ? 'leaves `model` out, so it inherits this session\'s Opus/Fable model'
    : `names \`model: ${model}\``

const reason = (model: string, isExplore: boolean): string =>
    `orchestra: this ${isExplore ? 'Explore' : 'general-purpose'} subagent ${how(model)}. `
        + 'Sonnet is the default for generic subagents (half the price of Opus per token). Re-issue the call with '
        + (isExplore
            ? '`model: "haiku"` to locate files or symbols, or `model: "sonnet"` to read and understand the code. '
            : '`model: "sonnet"`: reviews and re-review rounds, investigation, sandbox checks, test runs, and '
                + 'implementing a change whose design is settled; `model: "haiku"` for a mechanical lookup. ')
        + 'Only when the work needs design judgment Sonnet has failed at or cannot be trusted with, put '
        + '`[orchestra:allow-opus: <reason>]` in the description and name `model: "opus"`.'

export const checkOpusGeneralist = async (
    io: Io,
    input: Readonly<Record<string, unknown>>,
    sessionId: string,
): Promise<string | undefined> => {
    if (!sessionId) {
        return undefined
    }
    const subagentType = field(input, 'subagent_type').trim().toLowerCase()
    const model = field(input, 'model').trim().toLowerCase()
    const isExplore = subagentType === 'explore'
    const isGeneric = isExplore || ['', 'general-purpose', 'claude'].includes(subagentType)
    const isTopTier = model === '' || /opus|fable/.test(model)
    if (!isGeneric || !isTopTier || hasEscape('opus', field(input, 'prompt'), field(input, 'description'))) {
        return undefined
    }
    if (await io.env('ORCHESTRA_OPUS_NUDGE') === 'off') {
        return undefined
    }
    if (await verdictOf(io, sessionId) !== 'instructor') {
        return undefined
    }
    let off = disabled.get(sessionId)
    if (off === undefined) {
        const lookup = await loadEnforcement(io, sessionId)
        off = lookup.kind === 'ok' && isOff(lookup.enforcement.opus_generalist)
        disabled.set(sessionId, off)
    }

    return off ? undefined : reason(model, isExplore)
}
