import type { Rule } from '../core/types.ts'
import { assertionEvidence, restateNegation } from './candidates.ts'
import { completion } from './completion.ts'
import { permission } from './permission.ts'
import { reviewLoop } from './review-loop.ts'
import { silentWait, stalledAgents } from './waits.ts'

// Every rule guardrails runs, in evaluation order. A rule that does not earn its keep is deleted
// here and in its file: there is no switch.
// assertionEvidence and restateNegation are data-defined (managed): they only record until the learning cycle stages them 'blocking'.
export const RULES: readonly Rule[] = [completion, permission, reviewLoop, silentWait, stalledAgents, assertionEvidence, restateNegation]
