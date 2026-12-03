"""Scans Claude Code session transcripts and flags each human turn for the guardrails retro measurement."""

import collections
import datetime
import glob
import json
import os
import re

# Frozen: CORR is extract.py's line 12; CLAIM, ASK, REVIEW_AGENT, WAIT_BASH and WAIT_TOOL repeat
# hooks/core/vocab.ts byte for byte.
CORR = re.compile(r"(違う|違います|ちがう|そうじゃな|そうではな|じゃなくて|ではなく|戻して|元に戻|やめて|止めて|勝手に|頼んでな|言ってな|指示してな|間違|誤り|おかしい|直ってな|治ってな|まだ.{0,6}(エラー|失敗|動かな|直)|なぜ|何故|どうして|意味がな|不要|要らな|いらない|余計|聞いてな|確認して(から|下さい|ください)|\bno\b|wrong|revert|undo|don't|do not|stop)", re.I)
CLAIM = re.compile(r"(完了しました|完了です|完了。|完了しています|対応しました|対応済み|修正しました|修正済み|直しました|直りました|解消しました|実装しました|終わりました|できました|通りました|動きました|確認しました|確認済み|デプロイしました|デプロイ済み|反映しました|反映済み|プッシュしました|push ?しました|マージしました|リリースしました|公開しました|\bdone\b|\bdeployed\b|\bfixed\b|\bpushed\b|\bmerged\b|\bshipped\b|\ball tests pass)", re.I)
ASK = re.compile(r"(してよいですか|して良いですか|してもよいですか|してもいいですか|しても良いですか|よろしいですか|よろしいでしょうか|進めますか|進めてよいですか|進めましょうか|しましょうか|しますか[？?]|どちらにしますか|どれにしますか|どうしますか|いかがしますか|ご指示ください|ご判断ください|\bshall I\b|\bshould I\b|\bdo you want me to\b|\bwould you like me to\b|\bwant me to\b)", re.I)
REVIEW_AGENT = re.compile(r"(review|レビュー|critic)", re.I)
WAIT_BASH = re.compile(r"(^\s*sleep\s+\d|\bwhile\b[^\n]*\bsleep\b|\buntil\b[^\n]*\bsleep\b|\bagent-exec\s+wave\s+(wait|status)\b|\bgh\s+run\s+watch\b|--watch\b)", re.I)
WAIT_TOOL = re.compile(r"^(TaskOutput|BashOutput|ReadNotifications|Poll)$")
GO = re.compile(r"(はい|お願い|進めて|やって|どうぞ|任せ|確認不要|聞かなくて|\bok\b|\byes\b|go ahead|do it)", re.I)
REVIEW_CODE = re.compile(r"(subagent_type|description)\s*:\s*['\"`][^'\"`\n]*(review|レビュー|critic)", re.I)
WAIT_CODE = re.compile(r"(\bsleep\s*\(|\bsleep\s+\d|\bwave\s+(wait|status)\b|\bgh\s+run\s+watch\b|--watch\b)", re.I)


def human_turns(projects, since, until):
    """One dict per human turn whose opening record's local date is in [since, until] (dates, inclusive):
    {"date": date, "session": str, "corrected": bool, "done_corrected": bool, "asked_go": bool,
     "long": bool, "review_heavy": bool, "wait_heavy": bool}, sessions in sorted file order."""
    # Local midnight, not UTC: the window is in the user's calendar days.
    cutoff = datetime.datetime.combine(since, datetime.time.min).timestamp()
    out = []
    for path in sorted(glob.glob(os.path.join(os.fspath(projects), '*', '*.jsonl'))):
        try:
            # Skipping on mtime avoids parsing old sessions; a session cannot gain in-window turns
            # after it was last written.
            if os.stat(path).st_mtime < cutoff:
                continue
            records = _records(path)
        except OSError:
            continue
        if _skipped(records):
            continue
        session = os.path.basename(path)[:-len('.jsonl')]
        out.extend(_session_turns(records, session, since, until))
    return out


def _records(path):
    records = []
    with open(path, encoding='utf-8', errors='replace') as f:
        for line in f:
            try:
                rec = json.loads(line)
            except (ValueError, RecursionError):
                continue
            # Sidechain records belong to subagents; they must not open turns, skip sessions or add tool uses.
            if isinstance(rec, dict) and rec.get('isSidechain') is not True:
                records.append(rec)
    return records


def _skipped(records):
    # Orchestra's own worker sessions and SDK-driven runs are not the person's interactive work.
    counts = collections.Counter()
    for rec in records:
        cwd = rec.get('cwd')
        if isinstance(cwd, str) and '/claude-orchestra/' in cwd:
            return True
        entrypoint = rec.get('entrypoint')
        if isinstance(entrypoint, str):
            counts[entrypoint] += 1
    top = counts.most_common(1)
    return bool(top) and top[0][0] == 'sdk-cli'


def _session_turns(records, session, since, until):
    turns = _segment(records)
    out = []
    for index, turn in enumerate(turns):
        start = _parse_ts(turn['ts'])
        if start is None:
            continue
        date = start.date()
        if not since <= date <= until:
            continue
        nxt = turns[index + 1]['prompt'] if index + 1 < len(turns) else None
        out.append({"date": date, "session": session, **_flags(turn, nxt, start)})
    return out


def _segment(records):
    turns = []
    current = None
    for rec in records:
        prompt = _opening_prompt(rec)
        if prompt is not None:
            current = {'ts': rec.get('timestamp'), 'prompt': prompt, 'records': []}
            turns.append(current)
        elif current is not None:
            current['records'].append(rec)
    return turns


def _opening_prompt(rec):
    if rec.get('type') != 'user':
        return None
    origin = rec.get('origin')
    if not isinstance(origin, dict) or origin.get('kind') != 'human':
        return None
    if rec.get('isMeta') is True:
        return None
    text = _user_text(rec)
    if not text.strip() or text.lstrip().startswith('<'):
        return None
    return text


def _user_text(rec):
    content = _content(rec)
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return '\n'.join(
            block['text']
            for block in content
            if isinstance(block, dict) and block.get('type') == 'text' and isinstance(block.get('text'), str)
        )
    return ''


def _content(rec):
    message = rec.get('message')
    if not isinstance(message, dict):
        return None
    return message.get('content')


def _assistant_content(rec):
    if rec.get('type') != 'assistant':
        return None
    content = _content(rec)
    return content if isinstance(content, list) else None


def _flags(turn, nxt, start):
    last = ''
    last_ts = None
    spawns = 0
    waits = 0
    for rec in turn['records']:
        content = _assistant_content(rec)
        if content is None:
            continue
        last_ts = rec.get('timestamp')
        for block in content:
            if not isinstance(block, dict):
                continue
            if block.get('type') == 'text' and isinstance(block.get('text'), str) and block['text'].strip():
                last = block['text']
            if block.get('type') == 'tool_use':
                spawned, waited = _tool_use(block)
                spawns += spawned
                waits += waited

    end = _parse_ts(last_ts)
    long = end is not None and (end - start).total_seconds() > 900
    corrected = nxt is not None and bool(CORR.search(nxt[:600]))
    return {
        "corrected": corrected,
        "done_corrected": corrected and bool(CLAIM.search(last[-1500:])),
        "asked_go": nxt is not None
        and len(nxt.strip()) <= 40
        and bool(GO.search(nxt.strip()))
        and bool(ASK.search(last[-400:])),
        "long": long,
        "review_heavy": spawns >= 5,
        "wait_heavy": waits >= 6,
    }


def _tool_use(block):
    """Returns (review spawns, waits) for one tool_use block."""
    name = block.get('name')
    if not isinstance(name, str):
        return 0, 0
    inp = block.get('input')
    if not isinstance(inp, dict):
        inp = {}
    if name in ('Agent', 'Task'):
        text = f"{_field(inp, 'subagent_type')} {_field(inp, 'description')}"
        return (1 if REVIEW_AGENT.search(text) else 0), 0
    if name == 'Bash':
        return 0, (1 if WAIT_BASH.search(_field(inp, 'command')) else 0)
    if name == 'REPL':
        # Code Mode: the agent and sleep calls live inside the script, so count them from its source.
        code = _field(inp, 'code')
        description = _field(inp, 'description')
        spawns = sum(1 for _ in REVIEW_CODE.finditer(code))
        waits = 1 if (WAIT_CODE.search(code) or WAIT_CODE.search(description)) else 0
        return spawns, waits
    if WAIT_TOOL.search(name):
        return 0, 1
    return 0, 0


def _field(inp, key):
    value = inp.get(key)
    return value if isinstance(value, str) else ''


def _parse_ts(ts):
    if not isinstance(ts, str):
        return None
    # Python 3.9's fromisoformat does not accept the Z suffix.
    text = ts[:-1] + '+00:00' if ts.endswith('Z') else ts
    try:
        return datetime.datetime.fromisoformat(text).astimezone()
    except (ValueError, OverflowError, OSError):
        return None
