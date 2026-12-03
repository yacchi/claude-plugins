// guardrails' rule API (frozen). Type-only: importers write `import type`.
import type { AgentProgress, Entry, TurnView } from './ledger.ts'
import type { Fixture, LearnSpec, LearnedView } from './learned.ts'

export type Point = 'prompt' | 'tool' | 'stop' | 'idle'

export type RuleContext = {
    point: Point,
    nowMs: number,
    turn: TurnView,                     // the current human turn
    pending?: Entry,                    // tool: the call about to run, not in turn.entries
    finalText?: string,                 // stop: the turn's answer
    promptText?: string,                // prompt: the person's prompt
    agents?: readonly AgentProgress[],  // idle: the running subagents
    idleSinceMs?: number,               // idle: when the main loop's last turn ended
    replyIndex?: number,                // stop: 1 for the human turn's first answer, 2 for the next, ...
    learned?: LearnedView,              // the rule's view of the learned layer; absent: code only
}

export type Evidence = 'prompts' | 'memory'

export type Finding =
    | { kind: 'fire', message: string }
    | { kind: 'ask', question: string, message: string, evidence: readonly Evidence[] }

export type Rule = {
    id: string,                         // kebab-case, unique
    point: Point,
    action: 'block' | 'context',
    detect: (ctx: RuleContext) => Finding | undefined,
    learn?: LearnSpec,                  // what the learned layer may change; absent: nothing
    fixtures?: readonly Fixture[],      // cases every learned change must keep
    managed?: true,                     // data-defined: its stage is system-managed and starts 'candidate'
}

export type Outcome = 'blocked' | 'denied' | 'context' | 'escaped' | 'exhausted' | 'judged-pass' | 'judge-error' | 'judge-skipped' | 'learned-pass' | 'recorded'

// learned: ids of the learned entries behind this outcome (a learned-pass, or a finding only the learned layer made).
export type FireRecord = { rule: string, point: Point, outcome: Outcome, detail: string, judgeMs?: number, learned?: readonly string[] }
