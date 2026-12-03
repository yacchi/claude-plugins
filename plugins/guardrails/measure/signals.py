"""Turns fire logs and transcripts into the learning signals the learning cycle reads.

Fires join their transcript by time only: a fire log's humanTurn restarts on resume, so it does not line up with the transcript's turns.
"""

import datetime
import glob
import hashlib
import json
import os

import excerpt
import transcripts

CAP = 200
PROMPT_MAX = 400
REPLY_MAX = 1200
GUARD_MAX = 200
REASON_MAX = 200
NEXT_MAX = 300
CAUGHT = ('blocked', 'denied')
SEEN = ('escaped', 'blocked', 'denied', 'recorded')
# The candidate rules a missed turn can be checked against, with the transcript flag that marks each one.
MISSED_RULES = (('completion', 'done_corrected'), ('permission', 'asked_go'))


def collect(state, projects, now, days=14):
    state_dir = os.fspath(state)
    start = now - datetime.timedelta(days=days)
    processed = _processed(state_dir)
    found = []
    for path in sorted(glob.glob(os.path.join(glob.escape(state_dir), 'fires', '*.jsonl'))):
        session = os.path.basename(path)[:-len('.jsonl')]
        try:
            found.extend(_session(path, session, projects, start, now))
        except Exception:
            # One broken session must not take the others down; it contributes nothing.
            continue
    found = [pair for pair in found if pair[1]['id'] not in processed]
    found.sort(key=lambda pair: (pair[0], pair[1]['id']))
    return [signal for _, signal in found[-CAP:]]


def _processed(state_dir):
    try:
        with open(os.path.join(state_dir, 'learned', 'state.json'), encoding='utf-8', errors='replace') as f:
            data = json.load(f)
    except Exception:
        return set()
    if not isinstance(data, dict) or not isinstance(data.get('processed'), list):
        return set()
    return {item for item in data['processed'] if isinstance(item, str)}


def _session(path, session, projects, start, now):
    try:
        fires = _read_fires(path)
    except OSError:
        return []
    records = excerpt.load_transcript(projects, session)
    if not records:
        return []
    prompts = excerpt.human_prompts(records)
    out = []
    for fire in fires:
        when = fire['time']
        if not start <= when <= now:
            continue
        signal = _fire_signal(records, prompts, session, fires, fire)
        if signal is not None:
            out.append((when, signal))
    out.extend(_missed(records, session, fires, start, now))
    return out


def _read_fires(path):
    fires = []
    with open(path, encoding='utf-8', errors='replace') as f:
        for line in f:
            try:
                rec = json.loads(line)
            except (ValueError, RecursionError):
                continue
            fire = _fire(rec)
            if fire is not None:
                fires.append(fire)
    return fires


def _fire(rec):
    if not isinstance(rec, dict):
        return None
    fields = {key: rec.get(key) for key in ('rule', 'outcome', 'point', 'ts')}
    if not all(isinstance(value, str) for value in fields.values()):
        return None
    when = transcripts._parse_ts(fields['ts'])
    if when is None:
        return None
    detail = rec.get('detail')
    return {
        'time': when,
        'rule': fields['rule'],
        'outcome': fields['outcome'],
        'point': fields['point'],
        'ts': fields['ts'],
        'detail': detail if isinstance(detail, str) else '',
    }


def _fire_signal(records, prompts, session, fires, fire):
    when = fire['time']
    rule = fire['rule']
    outcome = fire['outcome']
    detail = fire['detail']
    if outcome not in SEEN:
        return None
    if outcome == 'escaped':
        t0 = _last_prompt_time(prompts, when)
        reprompt = excerpt.reprompt_between(records, t0, when) if fire['point'] == 'stop' else None
        if reprompt is not None:
            reply = excerpt.reply_at(records, reprompt, strict=True)
        else:
            reply = excerpt.reply_at(records, when)
        return _signal(
            'escape', 1, fire, session,
            prompt=excerpt.prompt_at(records, when),
            reply=reply,
            calls=excerpt.calls_between(records, t0, when),
            guard=_guard(fires, rule, when),
            reason=detail,
            nxt=excerpt.next_human(records, when),
        )
    if outcome == 'recorded':
        t0 = _last_prompt_time(prompts, when)
        return _signal(
            'recorded', 0, fire, session,
            prompt=excerpt.prompt_at(records, when),
            reply=excerpt.reply_at(records, when),
            calls=excerpt.calls_between(records, t0, when),
            guard=detail,
            reason='',
            nxt=excerpt.next_human(records, when),
        )
    # blocked or denied: only a pushback, i.e. the person disputing the block in their next prompt, is a signal.
    nxt = excerpt.next_human(records, when)
    if outcome not in CAUGHT or not excerpt.PUSHBACK.search(nxt[:300]):
        return None
    t0 = _last_prompt_time(prompts, when)
    return _signal(
        'pushback', 2, fire, session,
        prompt=excerpt.prompt_at(records, when),
        reply=excerpt.reply_at(records, when),
        calls=excerpt.calls_between(records, t0, when),
        guard=detail,
        reason='',
        nxt=nxt,
    )


def _last_prompt_time(prompts, when):
    t0 = None
    for at, _ in prompts:
        if at <= when:
            t0 = at
    return t0


def _guard(fires, rule, when):
    # The latest block of the same rule before this escape is the one the person walked past.
    latest = None
    for other in fires:
        if other['rule'] != rule or other['outcome'] not in CAUGHT or not other['time'] < when:
            continue
        if latest is None or other['time'] > latest['time']:
            latest = other
    return latest['detail'] if latest is not None else ''


def _missed(records, session, fires, start, now):
    turns = transcripts._segment(records)
    out = []
    for index, turn in enumerate(turns):
        opened = transcripts._parse_ts(turn['ts'])
        if opened is None or not start <= opened <= now:
            continue
        has_next = index + 1 < len(turns)
        nxt = turns[index + 1]['prompt'] if has_next else None
        closed = transcripts._parse_ts(turns[index + 1]['ts']) if has_next else None
        flags = transcripts._flags(turn, nxt, opened)
        reply = _last_text(turn['records'])
        if reply is None:
            continue
        for rule, flag in MISSED_RULES:
            if not flags[flag] or _covered(fires, rule, opened, closed):
                continue
            out.append((opened, _build(
                'missed', 1, rule, turn['ts'], session,
                prompt=turn['prompt'],
                reply=reply,
                calls=excerpt.calls_between(records, opened, closed or now),
                guard='',
                reason='',
                nxt=nxt or '',
            )))
    return out


def _covered(fires, rule, opened, closed):
    for fire in fires:
        if fire['rule'] != rule:
            continue
        when = fire['time']
        if opened <= when and (closed is None or when < closed):
            return True
    return False


def _last_text(records):
    text = None
    for rec in records:
        for block in transcripts._assistant_content(rec) or []:
            if (
                isinstance(block, dict)
                and block.get('type') == 'text'
                and isinstance(block.get('text'), str)
                and block['text'].strip()
            ):
                text = block['text']
    return text


def _signal(kind, weight, fire, session, prompt, reply, calls, guard, reason, nxt):
    return _build(kind, weight, fire['rule'], fire['ts'], session, prompt, reply, calls, guard, reason, nxt)


def _build(kind, weight, rule, ts, session, prompt, reply, calls, guard, reason, nxt):
    digest = hashlib.sha1(f"{kind}|{session}|{ts}|{rule}".encode()).hexdigest()[:12]
    return {
        'id': digest,
        'kind': kind,
        'rule': rule,
        'ts': ts,
        'session': session,
        'weight': weight,
        'excerpt': {
            'prompt': prompt[:PROMPT_MAX],
            'reply': reply[-REPLY_MAX:],
            'calls': calls,
            'guard': guard[:GUARD_MAX],
            'reason': reason[:REASON_MAX],
            'next': nxt[:NEXT_MAX],
        },
    }
