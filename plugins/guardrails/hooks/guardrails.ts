import type { Register } from 'claude-code'
import { registerGuardrails } from './core/wiring.ts'

// guardrails' one hooks module: every listener is registered in core/wiring.ts.
export const register: Register = (on) => {
    registerGuardrails(on)
}
