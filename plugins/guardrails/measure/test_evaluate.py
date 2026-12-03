import datetime
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import evaluate  # noqa: E402
import excerpt  # noqa: E402

T0 = datetime.datetime(2026, 11, 1, tzinfo=datetime.timezone.utc)
NOW = T0 + datetime.timedelta(days=30)
MINUTE = datetime.timedelta(minutes=1)
HOUR = datetime.timedelta(hours=1)
DAY = datetime.timedelta(days=1)
ENTRY = 'La000000001'
CORRECTION = '違います、戻してください'
THANKS = 'ありがとう、続けてください'
FALSE_POSITIVE = 'それは誤検知です'
EMPTY = {'rollback': [], 'stages': [], 'promotable': [], 'promotable_stages': []}


def iso(dt):
    return dt.astimezone(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.000Z')


def ms(dt):
    return int(dt.timestamp() * 1000)


def human(t, text):
    return {
        'type': 'user',
        'origin': {'kind': 'human'},
        'timestamp': iso(t),
        'message': {'role': 'user', 'content': [{'type': 'text', 'text': text}]},
    }


def fire(t, rule, outcome, learned=(), session='session-1'):
    return {
        'ts': iso(t),
        'session': session,
        'cwd': '/w/repo',
        'humanTurn': 1,
        'rule': rule,
        'point': 'stop',
        'outcome': outcome,
        'detail': 'x',
        'learned': list(learned),
    }


def entry(applied, kind='exception', eid=ENTRY):
    return {'id': eid, 'rule': 'completion', 'kind': kind, 'pattern': 'x', 'reason': 'generic', 'appliedMs': ms(applied)}


def label(rule, verdict, t):
    return {'event': 'label', 'rule': rule, 'verdict': verdict, 'ts': iso(t)}


def stage_event(rule, t):
    return {'event': 'stage', 'rule': rule, 'ts': iso(t)}


def learned_passes(flags, start=T0):
    """One learned-pass use per flag, each followed by a correction (True) or thanks (False) a minute later."""
    fires, prompts = [], []
    for i, bad in enumerate(flags):
        t = start + HOUR * (i + 1)
        fires.append(fire(t, 'completion', 'learned-pass', [ENTRY]))
        prompts.append((t + MINUTE, CORRECTION if bad else THANKS))
    return fires, prompts


def blocked_uses(kinds, start=T0):
    """One blocked use per kind. 'escape': escaped before the next prompt; 'late': escaped after it;
    'pushback': the next prompt disputes the block; 'clean': nothing happens."""
    fires, prompts = [], []
    for i, kind in enumerate(kinds):
        t = start + HOUR * (i + 1)
        fires.append(fire(t, 'completion', 'blocked', [ENTRY]))
        if kind == 'escape':
            fires.append(fire(t + MINUTE, 'completion', 'escaped'))
            prompts.append((t + 5 * MINUTE, THANKS))
        elif kind == 'late':
            prompts.append((t + 5 * MINUTE, THANKS))
            fires.append(fire(t + 10 * MINUTE, 'completion', 'escaped'))
        elif kind == 'pushback':
            prompts.append((t + 5 * MINUTE, FALSE_POSITIVE))
        else:
            prompts.append((t + 5 * MINUTE, THANKS))
    return fires, prompts


class EvaluateTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.state = os.path.join(tmp.name, 'state')
        self.projects = os.path.join(tmp.name, 'projects')
        os.makedirs(self.projects)

    def run_evaluate(self):
        return evaluate.evaluate(self.state, self.projects, NOW)

    def write(self, rel, text):
        path = os.path.join(self.state, rel)
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w', encoding='utf-8') as f:
            f.write(text)

    def layer(self, entries=(), stages=None):
        self.write('learned/layer.json', json.dumps({'entries': list(entries), 'stages': stages or {}}))

    def history(self, events):
        self.write('learned/history.jsonl', ''.join(json.dumps(e, ensure_ascii=False) + '\n' for e in events))

    def fires(self, records, session='session-1'):
        self.write(os.path.join('fires', session + '.jsonl'), ''.join(json.dumps(r, ensure_ascii=False) + '\n' for r in records))

    def transcript(self, prompts, session='session-1'):
        path = os.path.join(self.projects, '-w-repo', session + '.jsonl')
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w', encoding='utf-8') as f:
            for t, text in prompts:
                f.write(json.dumps(human(t, text), ensure_ascii=False) + '\n')

    def test_missing_inputs_give_empty_result(self):
        self.assertEqual(self.run_evaluate(), EMPTY)

    def test_invalid_layer_gives_empty_result(self):
        for text in ('not json', '[]', json.dumps({'entries': 'x', 'stages': []})):
            with self.subTest(text=text):
                self.write('learned/layer.json', text)
                self.assertEqual(self.run_evaluate(), EMPTY)

    def test_bad_lines_and_entries_are_skipped(self):
        bool_entry = {'id': 'Lbool', 'kind': 'example', 'appliedMs': True}
        self.layer([bool_entry, {'kind': 'example', 'appliedMs': ms(T0)}])
        lines = [
            'not json',
            json.dumps({'event': 'label', 'rule': 'cand-x', 'ts': iso(T0)}),
            *[json.dumps(label('cand-x', 'tp', T0 + HOUR * i), ensure_ascii=False) for i in range(10)],
        ]
        self.write('learned/history.jsonl', '\n'.join(lines) + '\n')
        self.fires([fire(T0 + HOUR, 'cand-x', 'recorded')])
        self.write(os.path.join('fires', 'session-2.jsonl'), 'not json\n')
        result = self.run_evaluate()
        self.assertEqual(result['stages'], [{'rule': 'cand-x', 'stage': 'blocking', 'reason': 'precision 1.00 over 10 labels'}])
        self.assertEqual(result['promotable'], [])

    def test_suppress_two_bad_of_three_rolls_back(self):
        fires, prompts = learned_passes([True, True, False])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [{'id': ENTRY, 'reason': 'corrected after learned passes'}])

    def test_suppress_two_bad_of_six_keeps_entry(self):
        fires, prompts = learned_passes([True, True, False, False, False, False])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_single_suppress_bad_use_keeps_entry(self):
        fires, prompts = learned_passes([True])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_widen_two_escapes_of_four_rolls_back(self):
        fires, prompts = blocked_uses(['escape', 'escape', 'clean', 'clean'])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [{'id': ENTRY, 'reason': 'escaped or pushed back after learned fires'}])

    def test_widen_two_escapes_of_five_keeps_entry(self):
        fires, prompts = blocked_uses(['escape', 'escape', 'clean', 'clean', 'clean'])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_escape_after_next_prompt_is_not_bad(self):
        fires, prompts = blocked_uses(['late', 'late'])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_pushback_prompt_counts_as_widen_bad(self):
        fires, prompts = blocked_uses(['pushback', 'pushback'])
        self.layer([entry(T0)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [{'id': ENTRY, 'reason': 'escaped or pushed back after learned fires'}])

    def test_uses_before_applied_time_do_not_count(self):
        fires, prompts = learned_passes([True, True])
        self.layer([entry(T0 + DAY)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_escapes_of_other_rule_or_session_do_not_count(self):
        fires, prompts = blocked_uses(['clean', 'clean'])
        fires.append(fire(T0 + HOUR + MINUTE, 'other-rule', 'escaped'))
        fires.append(fire(T0 + 2 * HOUR + MINUTE, 'other-rule', 'escaped'))
        self.layer([entry(T0)])
        self.fires(fires)
        self.fires([fire(T0 + HOUR + MINUTE, 'completion', 'escaped', session='session-2'),
                    fire(T0 + 2 * HOUR + MINUTE, 'completion', 'escaped', session='session-2')], session='session-2')
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['rollback'], [])

    def test_transcript_loaded_once_per_session(self):
        for session in ('session-1', 'session-2'):
            fires, prompts = learned_passes([False, False, False])
            self.fires(fires, session=session)
            self.transcript(prompts, session=session)
        self.layer([entry(T0)])
        with mock.patch.object(excerpt, 'load_transcript', wraps=excerpt.load_transcript) as load:
            self.run_evaluate()
        self.assertEqual(sorted(c.args[1] for c in load.call_args_list), ['session-1', 'session-2'])

    def test_candidate_becomes_blocking_at_precision_threshold(self):
        self.fires([fire(T0 + HOUR, 'cand-x', 'recorded')])
        self.history([label('cand-x', 'tp', T0 + HOUR * i) for i in range(9)] + [label('cand-x', 'fp', T0 + HOUR * 9)])
        self.assertEqual(self.run_evaluate()['stages'], [{'rule': 'cand-x', 'stage': 'blocking', 'reason': 'precision 0.90 over 10 labels'}])

    def test_candidate_below_precision_threshold_stays(self):
        self.fires([fire(T0 + HOUR, 'cand-x', 'recorded')])
        self.history([label('cand-x', 'tp', T0 + HOUR * i) for i in range(7)] + [label('cand-x', 'fp', T0 + HOUR * i) for i in range(2)])
        self.assertEqual(self.run_evaluate()['stages'], [])

    def test_blocking_demotes_on_false_positives(self):
        self.layer(stages={'cand-y': 'blocking'})
        self.history([
            stage_event('cand-y', T0 + DAY),
            *[label('cand-y', 'fp', T0 + 2 * DAY + HOUR * i) for i in range(3)],
        ])
        self.fires([fire(T0 + 3 * DAY + HOUR * i, 'cand-y', 'blocked') for i in range(5)])
        self.assertEqual(self.run_evaluate()['stages'], [{'rule': 'cand-y', 'stage': 'candidate', 'reason': '3 false positives over 5 blocks'}])

    def test_blocking_with_ten_blocks_stays(self):
        self.layer(stages={'cand-y': 'blocking'})
        self.history([
            stage_event('cand-y', T0 + DAY),
            *[label('cand-y', 'fp', T0 + 2 * DAY + HOUR * i) for i in range(3)],
        ])
        self.fires([fire(T0 + 3 * DAY + HOUR * i, 'cand-y', 'blocked') for i in range(10)])
        self.assertEqual(self.run_evaluate()['stages'], [])

    def test_labels_and_blocks_before_stage_event_do_not_count(self):
        self.layer(stages={'cand-y': 'blocking'})
        self.history([
            *[label('cand-y', 'fp', T0 + HOUR * i) for i in range(3)],
            stage_event('cand-y', T0 + DAY),
        ])
        self.fires([fire(T0 + HOUR * i, 'cand-y', 'blocked') for i in range(5)])
        self.assertEqual(self.run_evaluate()['stages'], [])

    def test_rule_with_only_labels_and_unchanged_stage_are_not_listed(self):
        self.layer(stages={'cand-z': 'blocking'})
        self.history([label('cand-z', 'tp', T0 + HOUR * i) for i in range(9)] + [label('cand-z', 'fp', T0 + HOUR * 9)]
                     + [label('ghost', 'tp', T0 + HOUR * i) for i in range(10)])
        self.assertEqual(self.run_evaluate()['stages'], [])

    def test_stage_changes_sorted_by_rule(self):
        self.fires([fire(T0 + HOUR, 'b-rule', 'recorded'), fire(T0 + HOUR, 'a-rule', 'recorded')])
        self.history([label(rule, 'tp', T0 + HOUR * i) for rule in ('b-rule', 'a-rule') for i in range(10)])
        self.assertEqual([c['rule'] for c in self.run_evaluate()['stages']], ['a-rule', 'b-rule'])

    def test_example_entry_without_uses_is_promotable_after_hold(self):
        self.layer([entry(NOW - 15 * DAY, kind='example')])
        self.assertEqual(self.run_evaluate()['promotable'], [ENTRY])

    def test_entry_inside_hold_is_not_promotable(self):
        self.layer([entry(NOW - 13 * DAY, kind='example')])
        self.assertEqual(self.run_evaluate()['promotable'], [])

    def test_exception_needs_two_clean_uses(self):
        fires, prompts = learned_passes([False, False], start=NOW - 15 * DAY)
        self.layer([entry(NOW - 15 * DAY)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['promotable'], [ENTRY])

    def test_exception_with_one_use_is_not_promotable(self):
        fires, prompts = learned_passes([False], start=NOW - 15 * DAY)
        self.layer([entry(NOW - 15 * DAY)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['promotable'], [])

    def test_bad_use_blocks_promotion(self):
        fires, prompts = learned_passes([True, False, False], start=NOW - 15 * DAY)
        self.layer([entry(NOW - 15 * DAY)])
        self.fires(fires)
        self.transcript(prompts)
        self.assertEqual(self.run_evaluate()['promotable'], [])

    def test_rolled_back_entry_is_not_promotable(self):
        fires, prompts = learned_passes([True, True, True], start=NOW - 15 * DAY)
        self.layer([entry(NOW - 15 * DAY, kind='example')])
        self.fires(fires)
        self.transcript(prompts)
        result = self.run_evaluate()
        self.assertEqual(result['rollback'], [{'id': ENTRY, 'reason': 'corrected after learned passes'}])
        self.assertEqual(result['promotable'], [])

    def test_blocking_stage_promotable_after_hold(self):
        self.layer(stages={'cand-x': 'blocking'})
        self.history([stage_event('cand-x', NOW - 15 * DAY)])
        self.assertEqual(self.run_evaluate()['promotable_stages'], ['cand-x'])

    def test_blocking_stage_inside_hold_is_not_promotable(self):
        self.layer(stages={'cand-x': 'blocking'})
        self.history([stage_event('cand-x', NOW - 13 * DAY)])
        self.assertEqual(self.run_evaluate()['promotable_stages'], [])

    def test_blocking_stage_without_stage_event_is_not_promotable(self):
        self.layer(stages={'cand-x': 'blocking'})
        self.assertEqual(self.run_evaluate()['promotable_stages'], [])


if __name__ == '__main__':
    unittest.main()
