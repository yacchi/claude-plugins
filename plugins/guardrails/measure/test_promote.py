import datetime
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import promote  # noqa: E402
import scan  # noqa: E402

NOW = datetime.datetime(2026, 12, 4, 9, 30, tzinfo=datetime.timezone.utc)
HEADER1 = '// Learned entries promoted into the plugin by guardrails-measure promote (generated: change it only through promotion).'
HEADER2 = "import type { Layer } from '../core/learned.ts'"
AUTHOR = {
    'GIT_AUTHOR_NAME': 'Test Author',
    'GIT_AUTHOR_EMAIL': 'author@example.com',
    'GIT_COMMITTER_NAME': 'Test Author',
    'GIT_COMMITTER_EMAIL': 'author@example.com',
}
SUBJECT = 'feat(guardrails): 学習した判定をプラグインへ昇格する (v0.1.2)'
BODY = 'ローカルの学習層で保持期間を通して差し戻されなかった例外・語彙・閾値・判定例と候補ルールの段階を、汎化済みのデータとして同梱する。'

SHIPPED = {
    'id': 'Lold0000001', 'rule': 'completion', 'kind': 'vocab', 'facet': 'claim',
    'pattern': 'all done', 'reason': 'Shipped before.', 'appliedMs': 0,
}
OK1 = {
    'id': 'Lok00000001', 'rule': 'completion', 'kind': 'exception',
    'pattern': 'テストはまだ実行していません',
    'fixture': {'name': 'negated report', 'point': 'stop', 'fire': False, 'finalText': 'テストはまだ実行していません。'},
    'reason': 'A negated statement is not a completion claim.',
    'appliedMs': 1764800000000, 'signals': ['0123456789ab'],
}
OK2 = {
    'id': 'Lok00000002', 'rule': 'permission', 'kind': 'example',
    'example': {'text': 'Shall I push feature/x?', 'fire': True},
    'reason': 'A push question needs an answer first.', 'appliedMs': 1764800000000,
}
OTHER = {
    'id': 'Lnot0000001', 'rule': 'completion', 'kind': 'vocab', 'facet': 'claim',
    'pattern': 'finished', 'reason': 'Not chosen.', 'appliedMs': 1,
}
BAD = {
    'id': 'Lbad0000001', 'rule': 'completion', 'kind': 'exception', 'pattern': 'ask @someone',
    'fixture': {'name': 'x', 'point': 'stop', 'fire': False, 'finalText': 'denytoken again'},
    'reason': 'Seen with denytoken builds.', 'appliedMs': 1,
}
LOCAL = [dict(SHIPPED, appliedMs=5, signals=['0123456789ab']), OK1, OK2, OTHER]
BASE = {'version': 1, 'entries': [SHIPPED], 'stages': {'assertion-evidence': 'blocking'}}
PATHS = [promote.MARKETPLACE_JSON, promote.PLUGIN_JSON, promote.PROMOTED_PATH]


def PLUGIN(v):
    return '{\n  "name": "guardrails",\n  "version": "%s",\n  "keywords": ["a", "b"]\n}\n' % v


def MARKET(v):
    return (
        '{\n'
        '  "metadata": {"version": "0.1.0"},\n'
        '  "plugins": [\n'
        '    {"name": "other", "version": "0.1.1", "description": "説明"},\n'
        '    {\n'
        '      "name": "guardrails",\n'
        '      "source": "./plugins/guardrails",\n'
        '      "version": "%s"\n'
        '    },\n'
        '    {"name": "later", "version": "0.1.1"}\n'
        '  ]\n'
        '}\n'
    ) % v


def git(d, *args, env=None):
    return subprocess.run(
        ['git', '-C', d, *args], check=True, capture_output=True, text=True, env=dict(os.environ, **(env or {})),
    ).stdout.strip()


def write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w', encoding='utf-8', newline='') as f:
        f.write(text)


def compact(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


class PromoteTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.tmp, True)
        write(self.tmp + '/gitconfig', '[user]\n\tname = Global Person\n\temail = global@example.com\n')
        env = mock.patch.dict(os.environ, {
            'HOME': self.tmp + '/home',
            'CLAUDE_CONFIG_DIR': self.tmp + '/claude',
            'GIT_CONFIG_GLOBAL': self.tmp + '/gitconfig',
            'GIT_CONFIG_NOSYSTEM': '1',
        })
        env.start()
        self.addCleanup(env.stop)
        deny = mock.patch.object(scan, 'local_denylist', return_value=['appliedms', 'denytoken', 'permission'])
        deny.start()
        self.addCleanup(deny.stop)
        self.state = self.tmp + '/state'
        self.wt = self.state + '/promote-worktree'

    def make_repo(self, shipped, version='0.1.1'):
        repo = self.tmp + '/repo'
        os.makedirs(repo)
        git(repo, 'init', '-q', '-b', 'main', repo)
        write(os.path.join(repo, promote.PLUGIN_JSON), PLUGIN(version))
        write(os.path.join(repo, promote.MARKETPLACE_JSON), MARKET('0.1.1'))
        write(
            os.path.join(repo, promote.PROMOTED_PATH),
            HEADER1 + '\n' + HEADER2 + '\n\n' + promote.PREFIX + compact(shipped) + '\n',
        )
        git(repo, 'add', '-A')
        git(repo, 'commit', '-q', '-m', 'init', env=AUTHOR)
        return repo, git(repo, 'rev-parse', 'main')

    def make_state(self, entries):
        write(
            self.state + '/learned/layer.json',
            compact({'version': 1, 'entries': entries, 'stages': {}}) + '\n',
        )

    def setup_default(self):
        self.make_state(LOCAL)
        return self.make_repo(BASE)

    def untouched(self, repo, sha):
        self.assertEqual(git(repo, 'symbolic-ref', '--short', 'HEAD'), 'main')
        self.assertEqual(git(repo, 'status', '--porcelain'), '')
        self.assertEqual(git(repo, 'rev-parse', 'main'), sha)

    def promote_branches(self, repo):
        out = git(repo, 'branch', '--list', 'feature/guardrails-promote-*', '--format=%(refname:short)')
        return [line for line in out.split('\n') if line]

    def clean(self, repo):
        self.assertFalse(os.path.lexists(self.wt))
        listed = git(repo, 'worktree', 'list', '--porcelain').split('\n')
        self.assertEqual(len([line for line in listed if line.startswith('worktree ')]), 1)

    def no_git(self):
        p = mock.patch.dict(os.environ, {'PATH': self.tmp + '/nobin'})
        p.start()
        self.addCleanup(p.stop)

    def test_committed(self):
        repo, sha = self.setup_default()
        result = promote.promote(
            repo, self.state,
            ['Lok00000002', 'Lold0000001', 'Lok00000001', 'Lmissing001'],
            ['assertion-evidence', 'restate-negation'],
            NOW,
        )
        branch = 'feature/guardrails-promote-20261204'
        self.assertEqual(result, {
            'status': 'committed', 'branch': branch, 'version': '0.1.2', 'ids': ['Lok00000002', 'Lok00000001'],
        })
        self.assertEqual(
            git(repo, 'log', '-1', '--format=%an|%ae|%cn|%ce', branch),
            'guardrails-promote|guardrails-promote@localhost|guardrails-promote|guardrails-promote@localhost',
        )
        self.assertEqual(git(repo, 'log', '-1', '--format=%s', branch), SUBJECT)
        self.assertEqual(git(repo, 'log', '-1', '--format=%b', branch), BODY)
        self.assertEqual(git(repo, 'rev-parse', branch + '^'), sha)
        self.assertEqual(sorted(git(repo, 'diff', '--name-only', 'main', branch).split('\n')), PATHS)
        self.assertEqual(git(repo, 'show', branch + ':' + promote.PLUGIN_JSON) + '\n', PLUGIN('0.1.2'))
        self.assertEqual(git(repo, 'show', branch + ':' + promote.MARKETPLACE_JSON) + '\n', MARKET('0.1.2'))
        text = subprocess.run(
            ['git', '-C', repo, 'show', branch + ':' + promote.PROMOTED_PATH],
            check=True, capture_output=True, encoding='utf-8',
        ).stdout
        lines = text.split('\n')
        self.assertEqual(len(lines), 5)
        self.assertEqual(lines[:3], [HEADER1, HEADER2, ''])
        self.assertEqual(lines[4], '')
        self.assertTrue(lines[3].startswith(promote.PREFIX))
        layer = json.loads(lines[3][len(promote.PREFIX):])
        self.assertEqual(lines[3], promote.PREFIX + compact(layer))
        ok1 = dict(OK1, appliedMs=0)
        del ok1['signals']
        self.assertEqual(layer, {
            'version': 1,
            'entries': [SHIPPED, dict(OK2, appliedMs=0), ok1],
            'stages': {'assertion-evidence': 'blocking', 'restate-negation': 'blocking'},
        })
        self.untouched(repo, sha)
        self.clean(repo)

    def test_nothing(self):
        repo, sha = self.setup_default()
        with mock.patch.dict(os.environ, {'PATH': self.tmp + '/nobin'}):
            self.assertEqual(promote.promote(repo, self.state, [], [], NOW), {'status': 'nothing'})
        result = promote.promote(repo, self.state, ['Lold0000001', 'Lmissing001'], ['assertion-evidence'], NOW)
        self.assertEqual(result, {'status': 'nothing'})
        self.assertEqual(self.promote_branches(repo), [])
        self.untouched(repo, sha)

    def test_pending(self):
        repo, _ = self.setup_default()
        c = git(repo, 'commit-tree', 'main^{tree}', '-p', 'main', '-m', 'wip', env=AUTHOR)
        git(repo, 'branch', 'feature/guardrails-promote-20261201', c)
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'pending', 'branch': 'feature/guardrails-promote-20261201'})
        self.assertEqual(git(repo, 'rev-parse', 'feature/guardrails-promote-20261201'), c)
        self.assertEqual(self.promote_branches(repo), ['feature/guardrails-promote-20261201'])

    def test_refused_by_entry(self):
        self.make_state(LOCAL + [BAD])
        repo, sha = self.make_repo(BASE)
        result = promote.promote(repo, self.state, ['Lok00000001', 'Lbad0000001'], [], NOW)
        self.assertEqual(result, {'status': 'refused', 'detail': 'local,mention'})
        dumped = json.dumps(result)
        self.assertNotIn('denytoken', dumped)
        self.assertNotIn('someone', dumped)
        self.assertEqual(self.promote_branches(repo), [])
        self.untouched(repo, sha)

    def test_refused_by_diff(self):
        self.make_state(LOCAL)
        shipped = dict(SHIPPED, reason='Ask owner@example.com first.')
        repo, sha = self.make_repo(dict(BASE, entries=[shipped]))
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'refused', 'detail': 'email'})
        self.assertEqual(self.promote_branches(repo), [])
        self.untouched(repo, sha)
        self.clean(repo)

    def test_failed_bad_version(self):
        self.make_state(LOCAL)
        repo, _ = self.make_repo(BASE, version='0.1')
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'failed', 'detail': 'version'})
        self.assertEqual(self.promote_branches(repo), [])
        self.clean(repo)

    def test_failed_after_branch(self):
        repo, sha = self.setup_default()
        hook = os.path.join(repo, '.git', 'hooks', 'pre-commit')
        write(hook, '#!/bin/sh\nexit 1\n')
        os.chmod(hook, 0o755)
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'failed', 'detail': 'commit'})
        self.assertEqual(self.promote_branches(repo), [])
        self.untouched(repo, sha)
        self.clean(repo)

    def test_killed_run_cleaned(self):
        repo, _ = self.setup_default()
        git(repo, 'worktree', 'add', '-b', 'feature/guardrails-promote-20261130', self.wt, 'main')
        write(self.wt + '/junk.txt', 'x\n')
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result['status'], 'committed')
        self.assertEqual(result['branch'], 'feature/guardrails-promote-20261204')
        self.assertEqual(self.promote_branches(repo), ['feature/guardrails-promote-20261204'])
        self.clean(repo)

    def test_name_taken(self):
        repo, _ = self.setup_default()
        git(repo, 'worktree', 'add', '-b', 'feature/guardrails-promote-20261204', self.tmp + '/other', 'main')
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result['status'], 'committed')
        self.assertEqual(result['branch'], 'feature/guardrails-promote-20261204-2')

    def test_relative_state_stages_only(self):
        repo, sha = self.setup_default()
        old = os.getcwd()
        os.chdir(self.tmp)
        self.addCleanup(os.chdir, old)
        result = promote.promote(repo, 'state', [], ['restate-negation'], NOW)
        self.assertEqual(result['status'], 'committed')
        self.assertEqual(result['ids'], [])
        self.assertFalse(os.path.lexists(os.path.join(repo, 'state')))
        self.untouched(repo, sha)
        self.clean(repo)

    def test_git_missing(self):
        repo, _ = self.setup_default()
        self.no_git()
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'failed', 'detail': 'FileNotFoundError'})

    def test_version_arithmetic(self):
        cases = [
            ('0.1.1', {'status': 'committed', 'version': '0.1.2'}),
            ('0.1.9', {'status': 'committed', 'version': '0.1.10'}),
            ('0.1', {'status': 'failed', 'detail': 'version'}),
            ('v0.1.1', {'status': 'failed', 'detail': 'version'}),
            ('0.1.1-rc1', {'status': 'failed', 'detail': 'version'}),
        ]
        self.make_state(LOCAL)
        for version, want in cases:
            with self.subTest(version=version):
                shutil.rmtree(self.tmp + '/repo', True)
                repo, _ = self.make_repo(BASE, version=version)
                result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
                self.assertEqual({k: result.get(k) for k in want}, want)

    def test_version_number_fails(self):
        self.make_state(LOCAL)
        repo, _ = self.make_repo(BASE)
        write(os.path.join(repo, promote.PLUGIN_JSON), '{"name": "guardrails", "version": 112}\n')
        git(repo, 'commit', '-q', '-am', 'number', env=AUTHOR)
        result = promote.promote(repo, self.state, ['Lok00000001'], [], NOW)
        self.assertEqual(result, {'status': 'failed', 'detail': 'version'})


if __name__ == '__main__':
    unittest.main()
