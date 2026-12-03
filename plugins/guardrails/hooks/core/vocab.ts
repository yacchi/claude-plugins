// Shared vocabulary of guardrails' rules (frozen; measure/transcripts.py repeats five of these sources).

// A completion claim in the final message (tested on its last 1500 chars).
export const CLAIM = /(完了しました|完了です|完了。|完了しています|対応しました|対応済み|修正しました|修正済み|直しました|直りました|解消しました|実装しました|終わりました|できました|通りました|動きました|確認しました|確認済み|デプロイしました|デプロイ済み|反映しました|反映済み|プッシュしました|push ?しました|マージしました|リリースしました|公開しました|\bdone\b|\bdeployed\b|\bfixed\b|\bpushed\b|\bmerged\b|\bshipped\b|\ball tests pass)/i

// The final message ends by asking for leave or a choice (tested on its last 400 chars).
export const ASK = /(してよいですか|して良いですか|してもよいですか|してもいいですか|しても良いですか|よろしいですか|よろしいでしょうか|進めますか|進めてよいですか|進めましょうか|しましょうか|しますか[？?]|どちらにしますか|どれにしますか|どうしますか|いかがしますか|ご指示ください|ご判断ください|\bshall I\b|\bshould I\b|\bdo you want me to\b|\bwould you like me to\b|\bwant me to\b)/i

// Actions the global rules reserve for an explicit user instruction: any match in the final message
// means the question is never blocked.
export const PROTECTED = /(本番|ステージング|\bstaging\b|\bstg\b|\bprod\b|production|push|プッシュ|destroy|破棄|--force|\bforce\b|reset --hard|rm -rf|リリース|\brelease\b|顧客|customer|課金|billing|drop table|delete stack)/i
// A deploy question stays eligible only when its last 400 chars name the sandbox.
export const DEPLOY = /(deploy|デプロイ|\bapply\b|適用)/i
export const SANDBOX = /(sandbox|サンドボックス|検証環境)/i

// A review spawn, tested on `${subagent_type} ${description}` of an Agent or Task call.
export const REVIEW_AGENT = /(review|レビュー|critic)/i

// A wait: a Bash command (WAIT_BASH) or a tool name (WAIT_TOOL; Poll is Code Mode's wait).
export const WAIT_BASH = /(^\s*sleep\s+\d|\bwhile\b[^\n]*\bsleep\b|\buntil\b[^\n]*\bsleep\b|\bagent-exec\s+wave\s+(wait|status)\b|\bgh\s+run\s+watch\b|--watch\b)/i
export const WAIT_TOOL = /^(TaskOutput|BashOutput|ReadNotifications|Poll)$/

// The escape marker [guardrails:<rule-id>: <reason>]: group 1 the id, group 2 the non-empty reason.
export const ESCAPE = /\[guardrails:([a-z0-9-]+):\s*([^\]\n]*[^\]\s])\s*\]/g

// The first word of every text guardrails puts in front of the model.
export const PREFIX = '[guardrails]'

// prompt.submit origins that are a person typing; any other origin (a plugin's prompt included)
// never opens a human turn.
export const USER_ORIGINS: ReadonlySet<string> = new Set(['composer', 'bridge', 'sdk', 'slack-ping'])
