import ast
import datetime
import json
import os
import subprocess
import sys
import tempfile
import unittest

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bin', 'guardrails-measure')

SINCE = '2025-12-29'
UNTIL = '2026-01-11'

EXPECTED_MARKDOWN = '\n'.join([
    '# guardrails trends 2025-12-29 .. 2026-01-11',
    '',
    '## Signals',
    '| bucket | turns | corrected % | done→corrected | asked→go | long turns | review-heavy | wait-heavy |',
    '| --- | --- | --- | --- | --- | --- | --- | --- |',
    '| 2026-W01 | 3 | 33.3 | 1 | 1 | 1 | 0 | 0 |',
    '| 2026-W02 | 1 | 0.0 | 0 | 0 | 0 | 0 | 0 |',
    '',
    '## Rules',
    '| rule | fired | escaped | escape % | exhausted | judged-pass | judge errors | median judge ms |',
    '| --- | --- | --- | --- | --- | --- | --- | --- |',
    '| completion | 1 | 1 | 50.0 | 1 | 1 | 2 | 250 |',
    '| permission | 3 | 0 | 0.0 | 0 | 0 | 0 | - |',
    '| waits | 0 | 0 | - | 1 | 0 | 0 | - |',
]) + '\n'

EXPECTED_JSON = {
    'since': '2025-12-29',
    'until': '2026-01-11',
    'bucket': 'week',
    'signals': [
        {
            'bucket': '2026-W01',
            'turns': 3,
            'corrected_pct': 33.3,
            'done_corrected': 1,
            'asked_go': 1,
            'long_turns': 1,
            'review_heavy': 0,
            'wait_heavy': 0,
        },
        {
            'bucket': '2026-W02',
            'turns': 1,
            'corrected_pct': 0.0,
            'done_corrected': 0,
            'asked_go': 0,
            'long_turns': 0,
            'review_heavy': 0,
            'wait_heavy': 0,
        },
    ],
    'rules': [
        {
            'rule': 'completion',
            'fired': 1,
            'escaped': 1,
            'escape_pct': 50.0,
            'exhausted': 1,
            'judged_pass': 1,
            'judge_errors': 2,
            'median_judge_ms': 250,
        },
        {
            'rule': 'permission',
            'fired': 3,
            'escaped': 0,
            'escape_pct': 0.0,
            'exhausted': 0,
            'judged_pass': 0,
            'judge_errors': 0,
            'median_judge_ms': None,
        },
        {
            'rule': 'waits',
            'fired': 0,
            'escaped': 0,
            'escape_pct': None,
            'exhausted': 1,
            'judged_pass': 0,
            'judge_errors': 0,
            'median_judge_ms': None,
        },
    ],
}


def _jsonl(path, records):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w', encoding='utf-8') as f:
        for rec in records:
            f.write(rec if isinstance(rec, str) else json.dumps(rec, ensure_ascii=False))
            f.write('\n')


def _user(ts, text):
    return {
        'type': 'user',
        'origin': {'kind': 'human'},
        'timestamp': ts,
        'cwd': '/work/app',
        'entrypoint': 'cli',
        'message': {'content': text},
    }


def _assistant(ts, text):
    return {
        'type': 'assistant',
        'timestamp': ts,
        'cwd': '/work/app',
        'entrypoint': 'cli',
        'message': {'content': [{'type': 'text', 'text': text}]},
    }


def _fire(ts, rule, outcome, judge_ms=None):
    rec = {
        'ts': ts,
        'session': 's1',
        'cwd': '/work/app',
        'humanTurn': 1,
        'rule': rule,
        'point': 'stop',
        'outcome': outcome,
        'detail': 'd',
    }
    if judge_ms is not None:
        rec['judgeMs'] = judge_ms
    return rec


def _write_projects(projects):
    _jsonl(os.path.join(projects, 'p1', 's1.jsonl'), [
        _user('2025-12-29T01:00:00.000Z', 'fix the bug'),
        _assistant('2025-12-29T01:05:00.000Z', '修正しました。'),
        _user('2025-12-29T02:00:00.000Z', '違う、戻して'),
        _assistant('2025-12-29T02:01:00.000Z', 'どちらにしますか'),
        _user('2025-12-29T03:00:00.000Z', 'はい'),
        _assistant('2025-12-29T03:20:00.000Z', 'ok'),
    ])
    _jsonl(os.path.join(projects, 'p2', 's2.jsonl'), [
        _user('2026-01-05T00:30:00.000Z', 'hello'),
        _assistant('2026-01-05T00:31:00.000Z', 'hi'),
    ])


def _write_state(state):
    _jsonl(os.path.join(state, 'fires', 's1.jsonl'), [
        _fire('2025-12-28T15:00:00.000Z', 'completion', 'blocked', 100),
        _fire('2026-01-02T00:00:00.000Z', 'completion', 'escaped'),
        _fire('2026-01-02T00:00:00.000Z', 'completion', 'exhausted'),
        _fire('2026-01-02T00:00:00.000Z', 'completion', 'judged-pass', 300),
        _fire('2026-01-02T00:00:00.000Z', 'completion', 'judge-error', 250),
        _fire('2026-01-02T00:00:00.000Z', 'completion', 'judge-skipped'),
        _fire('2026-01-11T15:00:00.000Z', 'completion', 'blocked', 9000),
        _fire('2026-01-02T00:00:00.000Z', 'permission', 'denied'),
        _fire('2026-01-02T00:00:00.000Z', 'permission', 'denied'),
        _fire('2026-01-02T00:00:00.000Z', 'permission', 'context'),
        _fire('2026-01-02T00:00:00.000Z', 'waits', 'exhausted'),
        'not json',
        '[1, 2]',
        '{"rule": "x"}',
        '{"ts": "garbage", "rule": "x", "outcome": "blocked"}',
    ])
    os.makedirs(os.path.join(state, 'fires', 'broken.jsonl'))


class GuardrailsMeasureTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = self._tmp.name
        self.projects = os.path.join(self.root, 'projects')
        self.state = os.path.join(self.root, 'state')
        _write_projects(self.projects)
        _write_state(self.state)

    def _run(self, args, **overrides):
        env = os.environ.copy()
        env['TZ'] = 'Asia/Tokyo'
        env['PYTHONIOENCODING'] = 'utf-8'
        env.pop('CLAUDE_CONFIG_DIR', None)
        env.pop('XDG_STATE_HOME', None)
        for key, value in overrides.items():
            if value is None:
                env.pop(key, None)
            else:
                env[key] = value
        return subprocess.run(
            [sys.executable, SCRIPT, *args],
            capture_output=True,
            encoding='utf-8',
            env=env,
        )

    def _window(self, *extra):
        return ['--since', SINCE, '--until', UNTIL, '--projects', self.projects, '--state', self.state, *extra]

    def test_markdown_report_matches_fixture(self):
        result = self._run(self._window())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, EXPECTED_MARKDOWN)

    def test_json_report_matches_fixture(self):
        result = self._run(self._window('--json'))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), EXPECTED_JSON)

    def test_day_bucket_labels_are_iso_dates(self):
        result = self._run(self._window('--json', '--bucket', 'day'))
        self.assertEqual(result.returncode, 0, result.stderr)
        signals = json.loads(result.stdout)['signals']
        self.assertEqual([s['bucket'] for s in signals], ['2025-12-29', '2026-01-05'])
        self.assertEqual(signals[0]['turns'], 3)
        self.assertEqual(signals[0]['corrected_pct'], 33.3)
        self.assertEqual(signals[1]['turns'], 1)

    def test_default_dirs_follow_claude_config_dir_and_xdg_state_home(self):
        cfg = os.path.join(self.root, 'cfg')
        xdg = os.path.join(self.root, 'xdg')
        _write_projects(os.path.join(cfg, 'projects'))
        _write_state(os.path.join(xdg, 'claude-guardrails'))
        result = self._run(
            ['--since', SINCE, '--until', UNTIL],
            CLAUDE_CONFIG_DIR=cfg,
            XDG_STATE_HOME=xdg,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, EXPECTED_MARKDOWN)

    def test_default_dirs_fall_back_to_home(self):
        home = os.path.join(self.root, 'home')
        _write_projects(os.path.join(home, '.claude', 'projects'))
        _write_state(os.path.join(home, '.local', 'state', 'claude-guardrails'))
        result = self._run(
            ['--since', SINCE, '--until', UNTIL],
            CLAUDE_CONFIG_DIR='',
            XDG_STATE_HOME='rel',
            HOME=home,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, EXPECTED_MARKDOWN)

    def test_empty_or_missing_dirs_exit_zero(self):
        missing = os.path.join(self.root, 'missing')
        result = self._run(['--since', SINCE, '--until', UNTIL, '--projects', missing, '--state', missing])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('No human turns in this window.', result.stdout)
        self.assertIn('No rule fired in this window.', result.stdout)

        result = self._run([
            '--since', SINCE, '--until', UNTIL, '--projects', missing, '--state', missing, '--json',
        ])
        self.assertEqual(result.returncode, 0, result.stderr)
        obj = json.loads(result.stdout)
        self.assertEqual(obj['signals'], [])
        self.assertEqual(obj['rules'], [])

    def test_since_after_until_is_usage_error(self):
        result = self._run(['--since', '2026-01-12', '--until', '2026-01-11'])
        self.assertEqual(result.returncode, 2)
        self.assertIn('--since is after --until', result.stderr)

    def test_bad_date_is_usage_error(self):
        result = self._run(['--since', '2026-13-01'])
        self.assertEqual(result.returncode, 2)
        self.assertIn('bad date', result.stderr)

    def test_default_window_ends_today_and_spans_27_days(self):
        result = self._run(['--projects', self.projects, '--state', self.state, '--json'])
        self.assertEqual(result.returncode, 0, result.stderr)
        obj = json.loads(result.stdout)
        until = datetime.date.today()
        self.assertEqual(obj['until'], until.isoformat())
        self.assertEqual(obj['since'], (until - datetime.timedelta(days=27)).isoformat())

    def test_script_is_executable_with_stdlib_only_imports(self):
        self.assertTrue(os.access(SCRIPT, os.X_OK))
        with open(SCRIPT, encoding='utf-8') as f:
            first = f.readline()
            f.seek(0)
            tree = ast.parse(f.read())
        self.assertEqual(first.rstrip('\n'), '#!/usr/bin/env python3')

        if not hasattr(sys, 'stdlib_module_names'):
            self.skipTest('sys.stdlib_module_names needs Python 3.10+')
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                names = [alias.name for alias in node.names]
            elif isinstance(node, ast.ImportFrom):
                names = [node.module or '']
            else:
                continue
            for name in names:
                top = name.split('.')[0]
                self.assertTrue(
                    top == 'transcripts' or top in sys.stdlib_module_names,
                    f'non-stdlib import: {name}',
                )


if __name__ == '__main__':
    unittest.main()
