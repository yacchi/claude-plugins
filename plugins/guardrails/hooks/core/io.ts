// The host as guardrails' core files see it (frozen). Type-only: importers write `import type`.

export type EnvName = 'HOME' | 'USERPROFILE' | 'XDG_STATE_HOME' | 'CLAUDE_CONFIG_DIR'

export type CompleteRequest = { model: string, system: string, prompt: string, maxTokens: number, timeoutMs: number }

export type RunResult = { exitCode: number, stdout: string, stderr: string }

// What wiring learns once per session from a main-loop event.
export type SessionFacts = { id: string, cwd: string, root: string }

export type Io = {
    env: (name: EnvName) => Promise<string | undefined>,
    // Rejects when the file is missing or unreadable.
    read: (path: string) => Promise<string>,
    // Writes the whole file; rejects on failure, a missing directory included.
    write: (path: string, text: string) => Promise<void>,
    // Runs argv without a shell; stdin, when given, is written to the process. Rejects when it cannot start or runs past timeoutMs.
    run: (argv: readonly string[], timeoutMs: number, stdin?: string) => Promise<RunResult>,
    // Milliseconds since the epoch.
    now: () => Promise<number>,
    // One model request on the session's own sign-in; rejects for a model outside the organization's allowlist.
    complete: (req: CompleteRequest) => Promise<{ isAnswered: boolean, text?: string }>,
    // True when the session reports plan rate-limit windows (a subscription sign-in).
    subscription: () => Promise<boolean>,
    // The main conversation as { role, text } items, newest last.
    messages: () => Promise<readonly unknown[]>,
    // The installed plugin's root ($.plugin.root); bin/guardrails-measure lives under it.
    pluginRoot: string,
}
