"""Judges the learned layer against fire logs and transcripts: rollbacks, rule stage changes and what is ready to promote."""

import collections
import datetime
import glob
import json
import os

import excerpt
import transcripts

HOLD_DAYS = 14
MIN_USES = 2

SUPPRESS_REASON = 'corrected after learned passes'
WIDEN_REASON = 'escaped or pushed back after learned fires'

MIN_BAD = 2
SUPPRESS_BAD_RATIO = 0.34
WIDEN_BAD_RATIO = 0.5
WIDEN_OUTCOMES = ('blocked', 'denied', 'recorded')

PROMOTE_MIN_LABELS = 10
PROMOTE_PRECISION = 0.8
DEMOTE_MIN_FP = 3
DEMOTE_FP_RATIO = 0.3

Uses = collections.namedtuple('Uses', 'suppress suppress_bad widen widen_bad')


def evaluate(state, projects, now):
    try:
        return _evaluate(os.fspath(state), os.fspath(projects), now)
    except Exception:
        return _empty()


def _empty():
    return {'rollback': [], 'stages': [], 'promotable': [], 'promotable_stages': []}


def _evaluate(state, projects, now):
    entries, layer_stages = _layer(state)
    history = _history(state)
    fires = _fires(state)
    escapes = _escapes(fires)
    cache = {}
    uses = [_judge(entry, fires, escapes, projects, cache) for entry in entries]
    reasons = [_rollback_reason(u) for u in uses]
    rollback = [{'id': entry['id'], 'reason': reason} for entry, reason in zip(entries, reasons) if reason]

    promotable = []
    for entry, u, reason in zip(entries, uses, reasons):
        if reason or u.suppress_bad + u.widen_bad:
            continue
        if now - entry['applied'] < datetime.timedelta(days=HOLD_DAYS):
            continue
        if entry['kind'] == 'example' or u.suppress + u.widen >= MIN_USES:
            promotable.append(entry['id'])

    return {
        'rollback': rollback,
        'stages': _stage_changes(layer_stages, history, fires),
        'promotable': promotable,
        'promotable_stages': _promotable_stages(layer_stages, history, now),
    }


def _layer(state):
    try:
        with open(os.path.join(state, 'learned', 'layer.json'), encoding='utf-8', errors='replace') as f:
            data = json.load(f)
    except (OSError, ValueError, RecursionError):
        return [], {}
    if not isinstance(data, dict):
        return [], {}
    entries = []
    if isinstance(data.get('entries'), list):
        for raw in data['entries']:
            applied = _applied(raw.get('appliedMs')) if isinstance(raw, dict) else None
            if isinstance(raw, dict) and isinstance(raw.get('id'), str) and applied is not None:
                entries.append({'id': raw['id'], 'kind': raw.get('kind'), 'applied': applied})
    stages = data.get('stages')
    return entries, stages if isinstance(stages, dict) else {}


def _applied(value):
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    try:
        return datetime.datetime.fromtimestamp(value / 1000, datetime.timezone.utc)
    except (OverflowError, OSError, ValueError):
        return None


def _history(state):
    out = []
    for rec in _lines(os.path.join(state, 'learned', 'history.jsonl')):
        event = rec.get('event')
        rule = rec.get('rule')
        when = transcripts._parse_ts(rec.get('ts'))
        if not isinstance(event, str) or not isinstance(rule, str) or when is None:
            continue
        if event == 'label' and isinstance(rec.get('verdict'), str):
            out.append({'event': 'label', 'rule': rule, 'time': when, 'verdict': rec['verdict']})
        elif event == 'stage':
            out.append({'event': 'stage', 'rule': rule, 'time': when})
    return out


def _fires(state):
    out = []
    for path in sorted(glob.glob(os.path.join(glob.escape(state), 'fires', '*.jsonl'))):
        session = os.path.basename(path)[:-len('.jsonl')]
        for rec in _lines(path):
            rule = rec.get('rule')
            outcome = rec.get('outcome')
            when = transcripts._parse_ts(rec.get('ts'))
            if not isinstance(rule, str) or not isinstance(outcome, str) or when is None:
                continue
            learned = rec.get('learned')
            out.append({
                'session': session,
                'rule': rule,
                'outcome': outcome,
                'time': when,
                'learned': [x for x in learned if isinstance(x, str)] if isinstance(learned, list) else [],
            })
    return out


def _lines(path):
    try:
        with open(path, encoding='utf-8', errors='replace') as f:
            for line in f:
                try:
                    value = json.loads(line)
                except (ValueError, RecursionError):
                    continue
                if isinstance(value, dict):
                    yield value
    except OSError:
        return


def _escapes(fires):
    out = {}
    for fire in fires:
        if fire['outcome'] == 'escaped':
            out.setdefault((fire['session'], fire['rule']), []).append(fire['time'])
    return out


def _records(session, projects, cache):
    if session not in cache:
        cache[session] = excerpt.load_transcript(projects, session)
    return cache[session]


def _judge(entry, fires, escapes, projects, cache):
    suppress = suppress_bad = widen = widen_bad = 0
    for fire in fires:
        if entry['id'] not in fire['learned'] or fire['time'] < entry['applied']:
            continue
        if fire['outcome'] == 'learned-pass':
            suppress += 1
            records = _records(fire['session'], projects, cache)
            if transcripts.CORR.search(excerpt.next_human(records, fire['time'])[:600]):
                suppress_bad += 1
        elif fire['outcome'] in WIDEN_OUTCOMES:
            widen += 1
            if _widen_bad(fire, escapes, projects, cache):
                widen_bad += 1
    return Uses(suppress, suppress_bad, widen, widen_bad)


def _widen_bad(fire, escapes, projects, cache):
    records = _records(fire['session'], projects, cache)
    when = fire['time']
    bound = next((t for t, _ in excerpt.human_prompts(records) if t > when), None)
    for escaped in escapes.get((fire['session'], fire['rule']), []):
        if escaped > when and (bound is None or escaped < bound):
            return True
    return excerpt.PUSHBACK.search(excerpt.next_human(records, when)[:300]) is not None


def _rollback_reason(u):
    if u.suppress_bad >= MIN_BAD and u.suppress_bad / u.suppress >= SUPPRESS_BAD_RATIO:
        return SUPPRESS_REASON
    if u.widen_bad >= MIN_BAD and u.widen_bad / u.widen >= WIDEN_BAD_RATIO:
        return WIDEN_REASON
    return None


def _stage_changes(layer_stages, history, fires):
    rules = {fire['rule'] for fire in fires if fire['outcome'] == 'recorded'} | set(layer_stages)
    changes = []
    for rule in sorted(rules):
        current = 'blocking' if layer_stages.get(rule) == 'blocking' else 'candidate'
        since = _latest(h['time'] for h in history if h['event'] == 'stage' and h['rule'] == rule)
        verdicts = [
            h['verdict'] for h in history
            if h['event'] == 'label' and h['rule'] == rule and (since is None or h['time'] > since)
        ]
        tp = verdicts.count('tp')
        fp = verdicts.count('fp')
        blocked = sum(
            1 for fire in fires
            if fire['rule'] == rule and fire['outcome'] == 'blocked' and (since is None or fire['time'] > since)
        )
        if current == 'candidate':
            labels = tp + fp
            if labels >= PROMOTE_MIN_LABELS and tp / labels >= PROMOTE_PRECISION:
                changes.append({
                    'rule': rule,
                    'stage': 'blocking',
                    'reason': f'precision {tp / labels:.2f} over {labels} labels',
                })
        elif fp >= DEMOTE_MIN_FP and fp / max(blocked, 1) > DEMOTE_FP_RATIO:
            changes.append({
                'rule': rule,
                'stage': 'candidate',
                'reason': f'{fp} false positives over {blocked} blocks',
            })
    return changes


def _promotable_stages(layer_stages, history, now):
    out = []
    for rule in sorted(layer_stages):
        if layer_stages[rule] != 'blocking':
            continue
        latest = _latest(h['time'] for h in history if h['event'] == 'stage' and h['rule'] == rule)
        if latest is not None and now - latest >= datetime.timedelta(days=HOLD_DAYS):
            out.append(rule)
    return out


def _latest(times):
    return max(times, default=None)
