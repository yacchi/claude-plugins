import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import scan  # noqa: E402


def _write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w', encoding='utf-8') as f:
        f.write(text)


def _env(home, git_config):
    return mock.patch.dict(os.environ, {
        'HOME': home,
        'GIT_CONFIG_GLOBAL': git_config,
        'GIT_CONFIG_NOSYSTEM': '1',
        'LOGNAME': 'sampleuser',
    })


def _kinds(texts, deny=()):
    return [h['kind'] for h in scan.scan(texts, list(deny))]


class ScanExamplesTest(unittest.TestCase):
    def test_mixed_hits_by_index_and_kind(self):
        self.assertEqual(
            scan.scan(['mail alex@mail.example about #12', '', 'all clear'], []),
            [{'index': 0, 'kind': 'email'}, {'index': 0, 'kind': 'ticket'}],
        )

    def test_one_entry_per_kind_per_text(self):
        self.assertEqual(
            scan.scan(['PR 7 and PR 8', 'see https://git.corp.io/x'], []),
            [{'index': 0, 'kind': 'ticket'}, {'index': 1, 'kind': 'url-host'}],
        )

    def test_url_host_misses_for_allowed_hosts(self):
        texts = [
            'https://example.com/a',
            'https://api.example.org',
            'http://localhost:3000/x',
            'http://dev.localhost',
            'Example.COM',
            'see example.net.',
        ]
        self.assertEqual(scan.scan(texts, []), [])

    def test_url_host_hits(self):
        texts = ['notexample.com', 'https://example.com.corp.io', 'build.corp.dev', 'https://Corp.IO']
        self.assertEqual(
            scan.scan(texts, []),
            [{'index': i, 'kind': 'url-host'} for i in range(len(texts))],
        )

    def test_ip_and_url_host_for_loopback_address(self):
        self.assertEqual(
            scan.scan(['http://127.0.0.1:8080/'], []),
            [{'index': 0, 'kind': 'url-host'}, {'index': 0, 'kind': 'ip'}],
        )
        self.assertEqual(scan.scan(['1.2.3'], []), [])
        self.assertEqual(_kinds(['10.0.0.1']), ['ip'])

    def test_aws_account_digits(self):
        self.assertEqual(_kinds(['123456789012']), ['aws-account'])
        self.assertEqual(_kinds(['12345678901', '1234567890123']), [])

    def test_arn(self):
        self.assertEqual(_kinds(['arn:aws:iam::role/x']), ['arn'])
        self.assertEqual(_kinds(['arn:aws-cn:s3:']), ['arn'])
        self.assertEqual(_kinds(['barn:aws:']), [])

    def test_ticket(self):
        for text in ['#12', 'PR12', 'PR 3', 'pull/3', 'issues/45']:
            with self.subTest(text=text):
                self.assertEqual(_kinds([text]), ['ticket'])
        for text in ['#1', 'pr 12']:
            with self.subTest(text=text):
                self.assertEqual(_kinds([text]), [])

    def test_company(self):
        for text in ['株式会社', '(株)', '（株）', 'Sample Inc.', 'Co., Ltd.', 'Co.,Ltd.', 'K.K.']:
            with self.subTest(text=text):
                self.assertEqual(_kinds([text]), ['company'])

    def test_mention(self):
        for text in ['ask @someone', '(@someone)']:
            with self.subTest(text=text):
                self.assertEqual(_kinds([text]), ['mention'])
        for text in ['a@b', 'x.@y']:
            with self.subTest(text=text):
                self.assertEqual(_kinds([text]), [])

    def test_regex_source_is_not_read_as_identifiers(self):
        texts = [
            r'\bgit\s+push\b|\bgh\s+release\b',
            r'\w+@\w+\.com',
            r'#\d{2,}',
            r'\d{12}',
        ]
        self.assertEqual(scan.scan(texts, []), [])

    def test_escaped_dot_is_normalized_to_a_host(self):
        self.assertEqual(_kinds([r'example\.io']), ['url-host'])

    def test_escaped_word_boundary_is_normalized_for_deny_token(self):
        self.assertEqual(_kinds([r'\bmain\b'], ['main']), ['local'])

    def test_japanese_negation_and_plain_path_are_clean(self):
        self.assertEqual(scan.scan(['テストはまだ実行していません', 'src/app.ts at /w/repo on feature/x'], []), [])

    def test_local_whole_word_case_insensitive(self):
        self.assertEqual(_kinds(['ping alex later'], ['alex']), ['local'])
        self.assertEqual(_kinds(['ALEX'], ['alex']), ['local'])
        self.assertEqual(_kinds(['開発alex環境'], ['alex']), ['local'])

    def test_local_whole_word_misses(self):
        self.assertEqual(_kinds(['alexander'], ['alex']), [])
        self.assertEqual(_kinds(['x_alex'], ['alex']), [])

    def test_local_token_is_escaped(self):
        self.assertEqual(_kinds(['axb+c'], ['a.b+c']), [])
        self.assertEqual(_kinds(['a.b+c'], ['a.b+c']), ['local'])

    def test_hit_keys_and_output_never_carry_matched_text(self):
        result = scan.scan(['alex@mail.example'], ['alex'])
        self.assertEqual(result, [{'index': 0, 'kind': 'email'}, {'index': 0, 'kind': 'local'}])
        for hit in result:
            self.assertEqual(set(hit.keys()), {'index', 'kind'})
        self.assertNotIn('alex', json.dumps(result))

    def test_scan_prints_nothing(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            scan.scan(['alex@mail.example'], ['alex'])
        self.assertEqual(buf.getvalue(), '')


class LocalDenylistTest(unittest.TestCase):
    def test_fixture_a_collects_every_source(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = os.path.join(tmp, 'alexhome')
            state = os.path.join(tmp, 'state')
            git_config = os.path.join(tmp, 'gitconfig')
            _write(git_config, '[user]\n\tname = Alex Sample\n\temail = alex.sample@mail.example\n')
            _write(os.path.join(home, '.ssh', 'config'), '\n'.join([
                'Host buildbox bastion-*',
                '    HostName build.internal.example',
                'Host *',
                'Host gw',
                'Host=jumphost',
            ]) + '\n')
            _write(os.path.join(home, '.aws', 'config'), '\n'.join([
                '[default]',
                'region = us-east-1',
                '[profile sample-dev]',
                'sso_session = corp-sso',
                'sso_account_id = 123456789012',
                '[sso-session corp-sso]',
                'sso_start_url = https://corp-sso.awsapps.example/start',
            ]) + '\n')
            _write(os.path.join(state, 'fires', 'session-1.jsonl'), '\n'.join([
                json.dumps({'cwd': os.path.join(home, 'projects', 'widget-api', '.claude', 'worktrees', 'feature-x')}),
                json.dumps({'cwd': os.path.join(home, 'projects', 'widget-api', '.claude', 'worktrees', 'feature-x')}),
                json.dumps({'cwd': '/srv/data-lake'}),
                'not json',
                json.dumps({'rule': 'x'}),
            ]) + '\n')
            _write(os.path.join(state, 'fires', 'session-2.jsonl'), json.dumps({'cwd': home}) + '\n')
            with _env(home, git_config):
                denylist = scan.local_denylist(state)
        self.assertEqual(denylist, [
            '123456789012',
            'alex',
            'alex.sample',
            'alex.sample@mail.example',
            'alexhome',
            'buildbox',
            'corp-sso',
            'corp-sso.awsapps.example',
            'data-lake',
            'feature-x',
            'jumphost',
            'mail.example',
            'sample',
            'sample-dev',
            'sampleuser',
            'widget-api',
        ])

    def test_fixture_b_cwds_outside_home_and_missing_home_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            state = os.path.join(tmp, 'state')
            git_config = os.path.join(tmp, 'gitconfig')
            _write(git_config, '')
            _write(os.path.join(state, 'fires', 'session-1.jsonl'), '\n'.join([
                json.dumps({'cwd': '/h/alexhome/widget-api'}),
                json.dumps({'cwd': '/h/alexhome2/tools'}),
                json.dumps({'cwd': '/w/repo'}),
            ]) + '\n')
            with _env('/h/alexhome', git_config):
                denylist = scan.local_denylist(state)
        self.assertEqual(denylist, ['alexhome', 'alexhome2', 'repo', 'sampleuser', 'tools', 'widget-api'])

    def test_missing_fires_dir_and_missing_git_config_do_not_abort(self):
        with tempfile.TemporaryDirectory() as tmp:
            state = os.path.join(tmp, 'state')
            git_config = os.path.join(tmp, 'does-not-exist')
            with _env(os.path.join(tmp, 'nohome'), git_config):
                denylist = scan.local_denylist(state)
        self.assertEqual(denylist, ['nohome', 'sampleuser'])

    def test_generic_and_short_components_are_dropped(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = '/h/alexhome'
            state = os.path.join(tmp, 'state')
            git_config = os.path.join(tmp, 'gitconfig')
            _write(git_config, '')
            _write(os.path.join(state, 'fires', 'session-1.jsonl'),
                   json.dumps({'cwd': home + '/Projects/Default/My App'}) + '\n')
            with _env(home, git_config):
                denylist = scan.local_denylist(state)
        for token in ('projects', 'default', 'my', 'app'):
            with self.subTest(token=token):
                self.assertNotIn(token, denylist)


if __name__ == '__main__':
    unittest.main()
