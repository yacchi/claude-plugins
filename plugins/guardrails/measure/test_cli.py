import ast
import contextlib
import datetime
import importlib.machinery
import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'bin', 'guardrails-measure')

SINCE = '2025-12-29'
UNTIL = '2026-01-11'

NOW = datetime.datetime(2026, 1, 2, tzinfo=datetime.timezone.utc)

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
    '| rule | fired | escaped | escape % | exhausted | judged-pass | judge errors | median judge ms | learned-pass | recorded |',
    '| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |',
    '| completion | 1 | 1 | 50.0 | 1 | 1 | 2 | 250 | 0 | 0 |',
    '| permission | 3 | 0 | 0.0 | 0 | 0 | 0 | - | 1 | 0 |',
    '| waits | 0 | 0 | - | 1 | 0 | 0 | - | 0 | 1 |',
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
            'learned_pass': 0,
            'recorded': 0,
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
            'learned_pass': 1,
            'recorded': 0,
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
            'learned_pass': 0,
            'recorded': 1,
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
        _fire('2026-01-02T00:00:00.000Z', 'permission', 'learned-pass'),
        _fire('2026-01-02T00:00:00.000Z', 'waits', 'recorded'),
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

    def _run(self, args, stdin=None, **overrides):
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
            input=stdin,
        )

    def _isolated(self):
        home = os.path.join(self.root, 'home')
        os.makedirs(home, exist_ok=True)
        git_config = os.path.join(self.root, 'gitconfig')
        with open(git_config, 'a', encoding='utf-8'):
            pass
        return {
            'HOME': home,
            'GIT_CONFIG_GLOBAL': git_config,
            'GIT_CONFIG_NOSYSTEM': '1',
            'LOGNAME': 'tester',
            'USER': 'tester',
        }

    def _load_cli(self):
        loader = importlib.machinery.SourceFileLoader('guardrails_measure_cli', SCRIPT)
        spec = importlib.util.spec_from_loader(loader.name, loader)
        module = importlib.util.module_from_spec(spec)
        loader.exec_module(module)
        return module

    def _in_process(self, cli, argv):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = cli.main(argv)
        return code, out.getvalue()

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
                    top in {'transcripts', 'signals', 'evaluate', 'scan', 'promote'}
                    or top in sys.stdlib_module_names,
                    f'non-stdlib import: {name}',
                )

    def test_signals_subcommand_prints_collected_signals_unescaped(self):
        cli = self._load_cli()
        collected = [{'id': 'a1', 'excerpt': {'prompt': 'テストはまだ実行していません'}}]
        with mock.patch.object(cli, 'signals') as signals_mod:
            signals_mod.collect.return_value = collected
            code, out = self._in_process(cli, [
                'signals', '--json', '--state', self.state, '--projects', self.projects,
                '--now', '2026-01-02T00:00:00Z',
            ])
        self.assertEqual(code, 0)
        self.assertEqual(out, json.dumps({'signals': collected}, ensure_ascii=False) + '\n')
        self.assertIn('テストはまだ実行していません', out)
        signals_mod.collect.assert_called_once_with(self.state, self.projects, NOW)

    def test_evaluate_subcommand_prints_evaluate_result(self):
        cli = self._load_cli()
        result = {'rollback': [], 'stages': [], 'promotable': ['L1'], 'promotable_stages': []}
        with mock.patch.object(cli, 'evaluate') as evaluate_mod:
            evaluate_mod.evaluate.return_value = result
            code, out = self._in_process(cli, [
                'evaluate', '--json', '--state', self.state, '--projects', self.projects,
                '--now', '2026-01-02T00:00:00Z',
            ])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out), result)
        evaluate_mod.evaluate.assert_called_once_with(self.state, self.projects, NOW)

    def test_scan_subcommand_reads_stdin_and_uses_local_denylist(self):
        cli = self._load_cli()
        with mock.patch.object(cli, 'scan') as scan_mod, \
                mock.patch.object(sys, 'stdin', io.StringIO('{"texts": ["a", "b"]}')):
            scan_mod.local_denylist.return_value = ['tester']
            scan_mod.scan.return_value = [{'index': 1, 'kind': 'email'}]
            code, out = self._in_process(cli, ['scan', '--json', '--state', self.state])
        self.assertEqual(code, 0)
        self.assertEqual(json.loads(out), {'hits': [{'index': 1, 'kind': 'email'}]})
        scan_mod.local_denylist.assert_called_once_with(self.state)
        scan_mod.scan.assert_called_once_with(['a', 'b'], ['tester'])

    def test_promote_subcommand_splits_comma_lists(self):
        cli = self._load_cli()
        with mock.patch.object(cli, 'promote') as promote_mod:
            promote_mod.promote.return_value = {'status': 'nothing'}
            code, _ = self._in_process(cli, [
                'promote', '--json', '--state', self.state, '--projects', self.projects,
                '--now', '2026-01-02T00:00:00Z', '--repo', '/w/repo',
                '--ids', 'L1,L2', '--stages', 'assertion-evidence',
            ])
            self.assertEqual(code, 0)
            promote_mod.promote.assert_called_once_with(
                '/w/repo', self.state, ['L1', 'L2'], ['assertion-evidence'], NOW,
            )

            promote_mod.promote.reset_mock()
            code, _ = self._in_process(cli, [
                'promote', '--json', '--state', self.state, '--repo', '/w/repo', '--ids', '', '--stages', '',
            ])
            self.assertEqual(code, 0)
            args = promote_mod.promote.call_args.args
            self.assertEqual(args[2], [])
            self.assertEqual(args[3], [])

    def test_zoneless_now_is_read_as_local_time(self):
        cli = self._load_cli()
        with mock.patch.dict(os.environ, {'TZ': 'Asia/Tokyo'}):
            time.tzset()
            try:
                with mock.patch.object(cli, 'evaluate') as evaluate_mod:
                    evaluate_mod.evaluate.return_value = {}
                    code, _ = self._in_process(cli, [
                        'evaluate', '--json', '--state', self.state, '--projects', self.projects,
                        '--now', '2026-01-02T09:00:00',
                    ])
            finally:
                time.tzset()
        self.assertEqual(code, 0)
        now = evaluate_mod.evaluate.call_args.args[2]
        self.assertEqual(now, NOW)
        self.assertIsNotNone(now.tzinfo)

    def test_missing_now_is_passed_as_aware_datetime(self):
        cli = self._load_cli()
        with mock.patch.object(cli, 'evaluate') as evaluate_mod:
            evaluate_mod.evaluate.return_value = {}
            code, _ = self._in_process(cli, ['evaluate', '--json', '--state', self.state, '--projects', self.projects])
        self.assertEqual(code, 0)
        now = evaluate_mod.evaluate.call_args.args[2]
        self.assertIsNotNone(now.tzinfo)

    def test_missing_state_and_projects_fall_back_to_env_defaults(self):
        cli = self._load_cli()
        with mock.patch.dict(os.environ, {'XDG_STATE_HOME': '/w/state', 'CLAUDE_CONFIG_DIR': '/w/cfg'}), \
                mock.patch.object(cli, 'evaluate') as evaluate_mod:
            evaluate_mod.evaluate.return_value = {}
            code, _ = self._in_process(cli, ['evaluate', '--json', '--now', '2026-01-02T00:00:00Z'])
        self.assertEqual(code, 0)
        evaluate_mod.evaluate.assert_called_once()
        state, projects, _ = evaluate_mod.evaluate.call_args.args
        self.assertEqual(state, '/w/state/claude-guardrails')
        self.assertEqual(projects, '/w/cfg/projects')

    def test_signals_subcommand_on_missing_dirs_prints_empty_list(self):
        missing = os.path.join(self.root, 'missing')
        result = self._run(
            ['signals', '--json', '--state', missing, '--projects', missing],
            **self._isolated(),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout), {'signals': []})

    def test_evaluate_subcommand_on_missing_dirs_prints_empty_result(self):
        missing = os.path.join(self.root, 'missing')
        result = self._run(
            ['evaluate', '--json', '--state', missing, '--projects', missing],
            **self._isolated(),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout), {
            'rollback': [], 'stages': [], 'promotable': [], 'promotable_stages': [],
        })

    def test_scan_subcommand_reports_email_by_kind(self):
        missing = os.path.join(self.root, 'missing')
        result = self._run(
            ['scan', '--json', '--state', missing],
            stdin='{"texts": ["mail a@example.com", "plain words"]}',
            **self._isolated(),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout), {'hits': [{'index': 0, 'kind': 'email'}]})

    def test_promote_subcommand_with_nothing_to_do_reports_nothing(self):
        missing = os.path.join(self.root, 'missing')
        result = self._run(
            [
                'promote', '--json', '--state', missing, '--projects', missing,
                '--repo', self.root, '--ids', '', '--stages', '',
            ],
            **self._isolated(),
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout)['status'], 'nothing')

    def test_subcommand_usage_errors_exit_2_with_one_stderr_line(self):
        missing = os.path.join(self.root, 'missing')
        cases = [
            (['signals', '--state', missing], None, '--json is required'),
            (['bogus', '--json'], None, 'guardrails-measure: unknown subcommand: bogus'),
            (['evaluate', '--json', '--repo', '/w/repo'], None, 'unrecognized arguments'),
            (['promote', '--json', '--ids', '', '--stages', ''], None, '--repo'),
            (['signals', '--json', '--now', 'garbage'], None, 'bad time: garbage'),
        ]
        for args, stdin, expected in cases:
            with self.subTest(args=args):
                result = self._run(args, stdin=stdin, **self._isolated())
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertEqual(result.stdout, '')
                self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
                self.assertIn(expected, result.stderr)

    def test_scan_rejects_stdin_that_is_not_texts_object(self):
        missing = os.path.join(self.root, 'missing')
        bad_inputs = ['not json', '[1]', '{"texts": "a"}', '{"texts": [1]}', '{}']
        for stdin in bad_inputs:
            with self.subTest(stdin=stdin):
                result = self._run(
                    ['scan', '--json', '--state', missing],
                    stdin=stdin,
                    **self._isolated(),
                )
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertEqual(result.stdout, '')
                self.assertIn('stdin must be', result.stderr)


if __name__ == '__main__':
    unittest.main()
