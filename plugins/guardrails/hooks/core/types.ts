// guardrails' rule API (frozen). Type-only: importers write `import type`.
import type { AgentProgress, Entry, TurnView } from './ledger.ts'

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
}

export type Outcome = 'blocked' | 'denied' | 'context' | 'escaped' | 'exhausted' | 'judged-pass' | 'judge-error' | 'judge-skipped'

export type FireRecord = { rule: string, point: Point, outcome: Outcome, detail: string, judgeMs?: number }
