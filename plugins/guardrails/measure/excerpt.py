"""Pure helpers that cut one session's transcript records into the excerpts the learning steps read."""

import glob
import os
import re

import transcripts

PUSHBACK = re.compile(r"(見当違い|的外れ|関係ない|関係なし|無関係|誤検知|余計な|不要な確認|そうじゃな|そうではな|違う|違います|irrelevant|false positive|not applicable|unnecessary|that's wrong)", re.I)

# The tool_use inputs an excerpt line can name, in the order a line prefers them: a command beats a description.
DETAIL_KEYS = ('file_path', 'command', 'pattern', 'url', 'description', 'prompt', 'query')
LINE_MAX = 100
CALL_LINES = 12


def load_transcript(projects, session):
    try:
        paths = sorted(glob.glob(os.path.join(os.fspath(projects), '*', session + '.jsonl')))
        if not paths:
            return []
        return transcripts._records(paths[0])
    except Exception:
        return []


def human_prompts(records):
    try:
        out = []
        for rec in records:
            t = _time(rec)
            if t is None:
                continue
            text = transcripts._opening_prompt(rec)
            if text is not None:
                out.append((t, text))
        return out
    except Exception:
        return []


def prompt_at(records, t):
    try:
        text = ''
        for when, prompt in human_prompts(records):
            if when <= t:
                text = prompt
        return text
    except Exception:
        return ''


def next_human(records, t):
    try:
        for when, prompt in human_prompts(records):
            if when > t:
                return prompt
        return ''
    except Exception:
        return ''


def reply_at(records, t, strict=False):
    try:
        text = ''
        for rec in records:
            when = _time(rec)
            if when is None or not (when < t if strict else when <= t):
                continue
            for block in transcripts._assistant_content(rec) or []:
                if (
                    isinstance(block, dict)
                    and block.get('type') == 'text'
                    and isinstance(block.get('text'), str)
                    and block['text'].strip()
                ):
                    text = block['text']
        return text
    except Exception:
        return ''


def reprompt_between(records, t0, t1):
    try:
        found = None
        for rec in records:
            if not isinstance(rec, dict) or rec.get('type') != 'user':
                continue
            origin = rec.get('origin')
            if not isinstance(origin, dict) or origin.get('kind') != 'plugin' or origin.get('name') != 'guardrails':
                continue
            when = _time(rec)
            if when is None or not (t0 is None or t0 < when) or when > t1:
                continue
            found = when
        return found
    except Exception:
        return None


def calls_between(records, t0, t1):
    try:
        lines = []
        for rec in records:
            when = _time(rec)
            if when is None or not (t0 is None or t0 <= when) or when > t1:
                continue
            for block in transcripts._assistant_content(rec) or []:
                if isinstance(block, dict) and block.get('type') == 'tool_use':
                    lines.append(_call_line(block))
        return '\n'.join(lines[-CALL_LINES:])
    except Exception:
        return ''


def _call_line(block):
    name = block.get('name')
    name = name if isinstance(name, str) else ''
    inp = block.get('input')
    inp = inp if isinstance(inp, dict) else {}
    detail = ''
    for key in DETAIL_KEYS:
        value = inp.get(key)
        if isinstance(value, str):
            detail = value
            break
    # Cut after joining so the name and detail share one budget; a line is what the learner reads.
    return (name + ' ' + detail)[:LINE_MAX]


def _time(rec):
    if not isinstance(rec, dict):
        return None
    return transcripts._parse_ts(rec.get('timestamp'))
