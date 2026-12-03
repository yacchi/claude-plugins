import datetime
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import signals  # noqa: E402

NOW = datetime.datetime(2026, 12, 3, 12, 0, tzinfo=datetime.timezone.utc)


def stamp(h, m, s=0):
    return '2026-12-03T%02d:%02d:%02d.000Z' % (h, m, s)


def user(text, when, **extra):
    rec = {
        'type': 'user',
        'timestamp': when,
        'cwd': '/w/repo',
        'entrypoint': 'cli',
        'origin': {'kind': 'human'},
        'message': {'role': 'user', 'content': [{'type': 'text', 'text': text}]},
    }
    rec.update(extra)
    return rec


def asst(when, text=None, tools=()):
    content = []
    if text is not None:
        content.append({'type': 'text', 'text': text})
    for name, inp in tools:
        content.append({'type': 'tool_use', 'name': name, 'input': inp})
    return {
        'type': 'assistant',
        'timestamp': when,
        'cwd': '/w/repo',
        'entrypoint': 'cli',
        'message': {'role': 'assistant', 'content': content},
    }


def reprompt(text, when):
    return {
        'type': 'user',
        'timestamp': when,
        'cwd': '/w/repo',
        'entrypoint': 'cli',
        'origin': {'kind': 'plugin', 'name': 'guardrails'},
        'message': {'role': 'user', 'content': [{'type': 'text', 'text': text}]},
    }


def fire(ts, rule, point, outcome, detail, session='session-1', humanTurn=1):
    return {
        'ts': ts,
        'session': session,
        'humanTurn': humanTurn,
        'rule': rule,
        'point': point,
        'outcome': outcome,
        'detail': detail,
    }


class Tree(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = self._tmp.name
        self.state = os.path.join(self.root, 'state')
        self.projects = os.path.join(self.root, 'proj')
        os.makedirs(os.path.join(self.projects, 'p1'))

    def tearDown(self):
        self._tmp.cleanup()

    def transcript(self, session, records):
        path = os.path.join(self.projects, 'p1', session + '.jsonl')
        with open(path, 'w', encoding='utf-8') as f:
            for rec in records:
                f.write(json.dumps(rec, ensure_ascii=False) + '\n')

    def fires(self, lines, session='session-1'):
        path = os.path.join(self.state, 'fires', session + '.jsonl')
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w', encoding='utf-8') as f:
            for line in lines:
                raw = line if isinstance(line, str) else json.dumps(line, ensure_ascii=False)
                f.write(raw + '\n')

    def processed(self, ids):
        path = os.path.join(self.state, 'learned', 'state.json')
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w', encoding='utf-8') as f:
            json.dump({'processed': ids}, f)

    def collect(self, days=14):
        return signals.collect(self.state, self.projects, NOW, days=days)


STOP_ESCAPE = [
    user('src/app.ts を直して', stamp(10, 0)),
    asst(stamp(10, 1), text='修正しました'),
    reprompt('[guardrails] 完了を確認してください', stamp(10, 2)),
    asst(stamp(10, 2), text='X'),
    asst(stamp(10, 3), text='テストはまだ実行していません'),
]


class StopEscape(Tree):
    def test_reply_is_before_reprompt_and_guard_is_latest_block(self):
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([
            fire(stamp(10, 2), 'completion', 'stop', 'blocked', 'claim without check'),
            fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x'),
        ])
        out = self.collect()
        self.assertEqual(len(out), 1)
        sig = out[0]
        self.assertEqual(sig['kind'], 'escape')
        self.assertEqual(sig['rule'], 'completion')
        self.assertEqual(sig['weight'], 1)
        self.assertEqual(sig['ts'], '2026-12-03T10:04:00.000Z')
        self.assertEqual(sig['session'], 'session-1')
        self.assertEqual(sig['excerpt']['reply'], '修正しました')
        self.assertEqual(sig['excerpt']['guard'], 'claim without check')
        self.assertEqual(sig['excerpt']['reason'], 'reason x')
        self.assertEqual(sig['excerpt']['prompt'], 'src/app.ts を直して')
        self.assertEqual(sig['excerpt']['next'], '')

    def test_id_is_hash_of_kind_session_ts_rule(self):
        import hashlib
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x')])
        sig = self.collect()[0]
        expected = hashlib.sha1('escape|session-1|2026-12-03T10:04:00.000Z|completion'.encode()).hexdigest()[:12]
        self.assertEqual(sig['id'], expected)

    def test_guard_ignores_other_rules_and_sessions(self):
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([
            fire(stamp(10, 2), 'other-rule', 'stop', 'blocked', 'wrong rule'),
            fire(stamp(10, 2), 'completion', 'stop', 'recorded', 'not a block'),
            fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x'),
        ])
        escapes = [s for s in self.collect() if s['kind'] == 'escape']
        self.assertEqual(escapes[0]['excerpt']['guard'], '')

    def test_guard_takes_latest_block_before_escape(self):
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([
            fire(stamp(9, 0), 'completion', 'stop', 'blocked', 'old'),
            fire(stamp(10, 2), 'completion', 'stop', 'denied', 'latest'),
            fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x'),
        ])
        self.assertEqual(self.collect()[0]['excerpt']['guard'], 'latest')


class ToolEscape(Tree):
    def test_reply_at_fire_time_counts_and_calls_are_listed(self):
        self.transcript('session-1', [
            user('確認して', stamp(10, 0)),
            asst(stamp(10, 5), text='running ls', tools=[('Bash', {'command': 'ls'})]),
        ])
        self.fires([fire(stamp(10, 5), 'silent-wait', 'tool', 'escaped', '')])
        sig = self.collect()[0]
        self.assertEqual(sig['kind'], 'escape')
        self.assertEqual(sig['excerpt']['reply'], 'running ls')
        self.assertEqual(sig['excerpt']['calls'], 'Bash ls')


class Pushback(Tree):
    def test_disputed_block_is_a_pushback(self):
        self.transcript('session-1', [
            user('作業して', stamp(10, 0)),
            user('それは誤検知です', stamp(10, 11)),
        ])
        self.fires([fire(stamp(10, 10), 'permission', 'stop', 'denied', 'guard detail')])
        out = self.collect()
        self.assertEqual(len(out), 1)
        sig = out[0]
        self.assertEqual(sig['kind'], 'pushback')
        self.assertEqual(sig['weight'], 2)
        self.assertEqual(sig['excerpt']['next'], 'それは誤検知です')
        self.assertEqual(sig['excerpt']['guard'], 'guard detail')

    def test_thanks_is_not_a_pushback(self):
        self.transcript('session-1', [
            user('作業して', stamp(10, 0)),
            user('ありがとう', stamp(10, 11)),
        ])
        self.fires([fire(stamp(10, 10), 'permission', 'stop', 'denied', 'guard detail')])
        self.assertEqual(self.collect(), [])

    def test_prompt_at_block_time_is_the_prompt_not_next(self):
        self.transcript('session-1', [
            user('作業して', stamp(10, 0)),
            user('それは誤検知です', stamp(10, 10)),
        ])
        self.fires([fire(stamp(10, 10), 'permission', 'stop', 'denied', 'guard detail')])
        self.assertEqual(self.collect(), [])


class Recorded(Tree):
    def test_recorded_fire_gives_zero_weight_signal(self):
        self.transcript('session-1', [user('src/app.ts を直して', stamp(10, 0)), asst(stamp(10, 1), text='修正しました')])
        self.fires([fire(stamp(10, 1), 'candidate-x', 'stop', 'recorded', 'would fire')])
        sig = self.collect()[0]
        self.assertEqual(sig['kind'], 'recorded')
        self.assertEqual(sig['weight'], 0)
        self.assertEqual(sig['excerpt']['guard'], 'would fire')


class Missed(Tree):
    def turn_records(self):
        return [
            user('src/app.ts を直して', stamp(9, 0)),
            asst(stamp(9, 1), text='修正しました'),
            user('違う、まだ失敗する', stamp(9, 30)),
        ]

    def test_missed_completion_when_no_fire_covers_turn(self):
        self.transcript('session-1', self.turn_records())
        self.fires([fire(stamp(9, 5), 'silent-wait', 'tool', 'escaped', '')])
        out = [s for s in self.collect() if s['kind'] == 'missed']
        self.assertEqual(len(out), 1)
        sig = out[0]
        self.assertEqual(sig['rule'], 'completion')
        self.assertEqual(sig['weight'], 1)
        self.assertEqual(sig['ts'], stamp(9, 0))
        self.assertEqual(sig['excerpt']['prompt'], 'src/app.ts を直して')
        self.assertEqual(sig['excerpt']['reply'], '修正しました')
        self.assertEqual(sig['excerpt']['next'], '違う、まだ失敗する')

    def test_covering_fire_suppresses_missed(self):
        self.transcript('session-1', self.turn_records())
        self.fires([fire(stamp(9, 10), 'completion', 'stop', 'recorded', 'x')])
        self.assertEqual([s for s in self.collect() if s['kind'] == 'missed'], [])

    def test_fire_exactly_at_next_turn_does_not_cover(self):
        self.transcript('session-1', self.turn_records())
        self.fires([fire(stamp(9, 30), 'completion', 'stop', 'recorded', 'x')])
        missed = [s for s in self.collect() if s['kind'] == 'missed']
        self.assertEqual(len(missed), 1)

    def test_no_missed_without_fire_file(self):
        self.transcript('session-1', self.turn_records())
        self.assertEqual(self.collect(), [])

    def test_permission_candidate(self):
        self.transcript('session-1', [
            user('片付けて', stamp(9, 0)),
            asst(stamp(9, 1), text='src/app.ts を削除してよいですか？'),
            user('はい', stamp(9, 2)),
        ])
        self.fires([fire(stamp(8, 0), 'other', 'stop', 'recorded', '')])
        missed = [s for s in self.collect() if s['kind'] == 'missed']
        self.assertEqual([s['rule'] for s in missed], ['permission'])

    def test_tool_only_turn_has_no_missed_signal(self):
        self.transcript('session-1', [
            user('src/app.ts を直して', stamp(9, 0)),
            asst(stamp(9, 1), tools=[('Bash', {'command': 'ls'})]),
            user('違う', stamp(9, 30)),
        ])
        self.fires([fire(stamp(8, 0), 'other', 'stop', 'recorded', '')])
        self.assertEqual([s for s in self.collect() if s['kind'] == 'missed'], [])


class Join(Tree):
    def test_join_is_by_time_not_humanTurn(self):
        self.transcript('session-1', [
            user('一つ目', stamp(9, 0)),
            asst(stamp(9, 1), text='a'),
            user('二つ目', stamp(9, 30)),
            asst(stamp(9, 31), text='b'),
            user('三つ目', stamp(10, 0)),
            asst(stamp(10, 1), text='c'),
        ])
        self.fires([fire(stamp(10, 1), 'candidate-x', 'stop', 'recorded', 'x', humanTurn=1)])
        self.assertEqual(self.collect()[0]['excerpt']['prompt'], '三つ目')


class Window(Tree):
    def setUp(self):
        super().setUp()
        self.transcript('session-1', [user('依頼', stamp(9, 0)), asst(stamp(9, 1), text='返答')])

    def window_ts(self, when):
        return when.strftime('%Y-%m-%dT%H:%M:%S.000Z')

    def test_boundaries_inclusive(self):
        start = NOW - datetime.timedelta(days=14)
        self.fires([
            fire(self.window_ts(start), 'candidate-x', 'stop', 'recorded', 'at start'),
            fire(self.window_ts(start - datetime.timedelta(seconds=1)), 'candidate-x', 'stop', 'recorded', 'before'),
            fire(self.window_ts(NOW), 'candidate-x', 'stop', 'recorded', 'at now'),
            fire(self.window_ts(NOW + datetime.timedelta(seconds=1)), 'candidate-x', 'stop', 'recorded', 'after'),
        ])
        details = sorted(s['excerpt']['guard'] for s in self.collect())
        self.assertEqual(details, ['at now', 'at start'])

    def test_missed_turn_outside_window_dropped(self):
        self.transcript('session-1', [
            user('src/app.ts を直して', stamp(9, 0)),
            asst(stamp(9, 1), text='修正しました'),
        ])
        self.fires([fire(stamp(8, 0), 'other', 'stop', 'recorded', '')])
        self.assertEqual(self.collect(days=0), [])


class Processed(Tree):
    def test_processed_ids_skipped(self):
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x')])
        sig_id = self.collect()[0]['id']
        self.processed([sig_id])
        self.assertEqual(self.collect(), [])

    def test_malformed_state_skips_nothing(self):
        self.transcript('session-1', STOP_ESCAPE)
        self.fires([fire(stamp(10, 4), 'completion', 'stop', 'escaped', 'reason x')])
        path = os.path.join(self.state, 'learned', 'state.json')
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, 'w', encoding='utf-8') as f:
            f.write('{not json')
        self.assertEqual(len(self.collect()), 1)


class Cap(Tree):
    def test_newest_200_kept_ascending(self):
        self.transcript('session-1', [user('依頼', stamp(9, 0)), asst(stamp(9, 1), text='返答')])
        self.transcript('session-2', [user('依頼', stamp(9, 0)), asst(stamp(9, 1), text='返答')])
        base = datetime.datetime(2026, 12, 3, 9, 0, tzinfo=datetime.timezone.utc)
        lines_1 = []
        lines_2 = []
        for i in range(205):
            when = (base + datetime.timedelta(seconds=i + 10)).strftime('%Y-%m-%dT%H:%M:%S.000Z')
            line = fire(when, 'candidate-x', 'stop', 'recorded', 'd%d' % i)
            (lines_1 if i % 2 == 0 else lines_2).append(line)
        self.fires(lines_1, session='session-1')
        self.fires(lines_2, session='session-2')
        out = self.collect()
        self.assertEqual(len(out), 200)
        times = [s['ts'] for s in out]
        self.assertEqual(times, sorted(times))
        self.assertEqual(out[0]['ts'], (base + datetime.timedelta(seconds=15)).strftime('%Y-%m-%dT%H:%M:%S.000Z'))

    def test_processed_skipped_before_cap(self):
        self.transcript('session-1', [user('依頼', stamp(9, 0)), asst(stamp(9, 1), text='返答')])
        base = datetime.datetime(2026, 12, 3, 9, 0, tzinfo=datetime.timezone.utc)
        lines = []
        for i in range(201):
            when = (base + datetime.timedelta(seconds=i + 10)).strftime('%Y-%m-%dT%H:%M:%S.000Z')
            lines.append(fire(when, 'candidate-x', 'stop', 'recorded', 'd%d' % i))
        self.fires(lines)
        first_id = self.collect()[0]['id']
        before = len(self.collect())
        self.processed([first_id])
        out = self.collect()
        self.assertEqual(before, 200)
        self.assertEqual(len(out), 200)
        self.assertNotIn(first_id, [s['id'] for s in out])


class BadData(Tree):
    def test_bad_lines_and_unjoined_session_are_skipped(self):
        self.transcript('session-1', [user('依頼', stamp(9, 0)), asst(stamp(9, 1), text='返答')])
        self.fires([
            'not json',
            '[1, 2]',
            fire(stamp(9, 5), 'candidate-x', 'stop', 'recorded', 'ok'),
            {'ts': stamp(9, 5), 'rule': 7, 'outcome': 'recorded', 'point': 'stop', 'detail': ''},
            {'ts': 'nonsense', 'rule': 'candidate-x', 'outcome': 'recorded', 'point': 'stop', 'detail': ''},
        ])
        self.fires([fire(stamp(9, 5), 'candidate-x', 'stop', 'recorded', 'orphan')], session='session-9')
        out = self.collect()
        self.assertEqual([s['excerpt']['guard'] for s in out if s['kind'] == 'recorded'], ['ok'])
        self.assertEqual([s['session'] for s in out], ['session-1'])


class Cuts(Tree):
    def test_prompt_and_reply_are_cut(self):
        long_prompt = 'あ' * 500
        long_reply = 'い' * 1500
        self.transcript('session-1', [
            user(long_prompt, stamp(10, 0)),
            asst(stamp(10, 1), text=long_reply),
        ])
        self.fires([fire(stamp(10, 1), 'candidate-x', 'stop', 'recorded', 'x')])
        sig = self.collect()[0]
        self.assertEqual(sig['excerpt']['prompt'], 'あ' * 400)
        self.assertEqual(sig['excerpt']['reply'], 'い' * 1200)


if __name__ == '__main__':
    unittest.main()
