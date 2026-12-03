"""Commits chosen learned entries and candidate stages as promoted.ts plus a patch bump on a new local promote branch."""

import json
import os
import re
import shutil
import subprocess

import scan

# Frozen: promote-api.
BRANCH_PREFIX = 'feature/guardrails-promote-'
PROMOTED_PATH = 'plugins/guardrails/hooks/rules/promoted.ts'
PLUGIN_JSON = 'plugins/guardrails/.claude-plugin/plugin.json'
MARKETPLACE_JSON = '.claude-plugin/marketplace.json'
PREFIX = 'export const PROMOTED: Layer = '
IDENTITY_NAME = 'guardrails-promote'  # a fixed machine identity: no person's or company's name or address reaches the commit
IDENTITY_EMAIL = 'guardrails-promote@localhost'

_HEADER = (
    '// Learned entries promoted into the plugin by guardrails-measure promote (generated: change it only through promotion).\n'
    "import type { Layer } from '../core/learned.ts'\n"
    '\n'
)
_SUBJECT = 'feat(guardrails): 学習した判定をプラグインへ昇格する (v%s)'
_BODY = 'ローカルの学習層で保持期間を通して差し戻されなかった例外・語彙・閾値・判定例と候補ルールの段階を、汎化済みのデータとして同梱する。'
_VERSION = re.compile(r'^(\d+)\.(\d+)\.(\d+)$')
_VERSION_FIELD = re.compile(r'"version"\s*:\s*"([^"]*)"')
_GUARDRAILS_NAME = re.compile(r'"name"\s*:\s*"guardrails"')
_CALL_FIELDS = ('command', 'description', 'prompt', 'filePath', 'subagentType')


class _Failed(Exception):
    def __init__(self, step):
        super().__init__(step)
        self.step = step


def _git(d, *args, env=None):
    # Built per call: an inherited GIT_DIR or index would point every command at another repository.
    e = {k: v for k, v in os.environ.items() if k not in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE')}
    e['GIT_TERMINAL_PROMPT'] = '0'
    if env:
        e.update(env)
    return subprocess.run(
        ['git', '-C', d, *args],
        capture_output=True,
        encoding='utf-8',
        errors='replace',
        timeout=60,
        env=e,
    )


def _must(step, d, *args, env=None):
    proc = _git(d, *args, env=env)
    if proc.returncode != 0:
        raise _Failed(step)
    return proc


def _quiet(d, *args):
    try:
        _git(d, *args)
    except Exception:
        pass


def _unique(values):
    out = []
    for v in values:
        if v and v not in out:
            out.append(v)
    return out


def _lines(text):
    return [line for line in text.split('\n') if line.strip()]


def _shipped(repo):
    empty = {'version': 1, 'entries': [], 'stages': {}}
    proc = _git(repo, 'show', 'main:' + PROMOTED_PATH)
    if proc.returncode != 0:
        return empty
    lines = proc.stdout.split('\n')
    if len(lines) < 4 or not lines[3].startswith(PREFIX):
        return empty
    try:
        layer = json.loads(lines[3][len(PREFIX):])
    except ValueError:
        return empty
    if not isinstance(layer, dict) or not isinstance(layer.get('entries'), list) or not isinstance(layer.get('stages'), dict):
        return empty
    return layer


def _local(state):
    try:
        with open(os.path.join(state, 'learned', 'layer.json'), encoding='utf-8') as f:
            layer = json.load(f)
    except (OSError, ValueError):
        return []
    if not isinstance(layer, dict) or not isinstance(layer.get('entries'), list):
        return []
    return [e for e in layer['entries'] if isinstance(e, dict)]


def _texts(entry):
    out = []

    def add(container, *keys):
        if not isinstance(container, dict):
            return
        for k in keys:
            v = container.get(k)
            if isinstance(v, str):
                out.append(v)

    add(entry, 'pattern')
    add(entry.get('example'), 'text')
    fixture = entry.get('fixture')
    add(fixture, 'finalText', 'promptText', 'turnPrompt')
    if isinstance(fixture, dict):
        for key in ('calls', 'pending'):
            items = fixture.get(key)
            if isinstance(items, list):
                for call in items:
                    add(call, *_CALL_FIELDS)
    add(entry, 'reason')
    return out


def _refused(hits):
    return {'status': 'refused', 'detail': ','.join(sorted({h['kind'] for h in hits}))}


def _bump(path, version, anchor):
    with open(path, encoding='utf-8', newline='') as f:
        text = f.read()
    start = 0
    if anchor is not None:
        a = anchor.search(text)
        if a is None:
            raise _Failed('version')
        start = a.end()
    m = _VERSION_FIELD.search(text, start)
    if m is None:
        raise _Failed('version')
    with open(path, 'w', encoding='utf-8', newline='') as f:
        f.write(text[:m.start(1)] + version + text[m.end(1):])


def _cleanup(repo, wt):
    _quiet(repo, 'worktree', 'remove', '--force', '--force', wt)
    if os.path.lexists(wt):
        shutil.rmtree(wt, ignore_errors=True)


def promote(repo, state, ids, stages, now):
    try:
        return _promote(repo, state, ids, stages, now)
    except _Failed as e:
        return {'status': 'failed', 'detail': e.step}
    except Exception as e:
        return {'status': 'failed', 'detail': type(e).__name__}


def _promote(repo, state, ids, stages, now):
    ids = _unique(ids)
    stages = _unique(stages)
    # Absolute: `git -C repo worktree add` would resolve a relative path inside repo's working tree.
    wt = os.path.join(os.path.abspath(state), 'promote-worktree')
    if not ids and not stages:
        return {'status': 'nothing'}

    # Forced twice: a killed `worktree add` leaves its worktree locked.
    _cleanup(repo, wt)
    _must('cleanup', repo, 'worktree', 'prune')
    listed = _must('cleanup', repo, 'branch', '--list', BRANCH_PREFIX + '*', '--format=%(refname:short)')
    for name in _lines(listed.stdout):
        name = name.strip()
        if int(_must('cleanup', repo, 'rev-list', '--count', 'main..' + name).stdout) == 0:
            _quiet(repo, 'branch', '-D', name)

    pending = _must(
        'pending', repo, 'branch', '--list', BRANCH_PREFIX + '*', '--no-merged', 'main', '--format=%(refname:short)',
    )
    names = _lines(pending.stdout)
    if names:
        return {'status': 'pending', 'branch': names[0].strip()}

    shipped = _shipped(repo)
    shipped_ids = {e.get('id') for e in shipped['entries'] if isinstance(e, dict)}
    local = _local(state)
    new = []
    for i in ids:
        if i in shipped_ids:
            continue
        found = next((e for e in local if e.get('id') == i), None)
        if found is None:
            continue
        e = dict(found)
        e['appliedMs'] = 0
        e.pop('signals', None)
        new.append(e)
    new_stages = [r for r in stages if shipped['stages'].get(r) != 'blocking']
    if not new and not new_stages:
        return {'status': 'nothing'}

    texts = []
    for e in new:
        texts.extend(_texts(e))
    hits = scan.scan(texts, scan.local_denylist(state))
    if hits:
        return _refused(hits)

    try:
        plugin = json.loads(_must('version', repo, 'show', 'main:' + PLUGIN_JSON).stdout)
    except ValueError:
        raise _Failed('version')
    current = plugin.get('version') if isinstance(plugin, dict) else None
    m = _VERSION.match(current) if isinstance(current, str) else None
    if m is None:
        raise _Failed('version')
    version = '%d.%d.%d' % (int(m.group(1)), int(m.group(2)), int(m.group(3)) + 1)
    base = BRANCH_PREFIX + now.strftime('%Y%m%d')
    branch = base
    n = 1
    while _git(repo, 'rev-parse', '--verify', '--quiet', 'refs/heads/' + branch).returncode == 0:
        n += 1
        branch = '%s-%d' % (base, n)

    created = False
    committed = False
    try:
        created = True
        _must('worktree', repo, 'worktree', 'add', '-b', branch, wt, 'main')

        layer = dict(shipped)
        layer['entries'] = list(shipped['entries']) + new
        layer['stages'] = dict(shipped['stages'])
        for r in new_stages:
            layer['stages'][r] = 'blocking'
        target = os.path.join(wt, PROMOTED_PATH)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with open(target, 'w', encoding='utf-8') as f:
            f.write(_HEADER + PREFIX + json.dumps(layer, ensure_ascii=False, separators=(',', ':')) + '\n')

        # As text, not through json: every other byte of both manifests must stay as it is.
        _bump(os.path.join(wt, PLUGIN_JSON), version, None)
        _bump(os.path.join(wt, MARKETPLACE_JSON), version, _GUARDRAILS_NAME)

        # Staged first so a promoted.ts that main lacks shows up in the diff too.
        _must('add', wt, 'add', '--', PROMOTED_PATH, PLUGIN_JSON, MARKETPLACE_JSON)
        diff = _must('diff', wt, 'diff', '--cached', '--no-color', '--no-ext-diff')
        added = [
            line[1:]
            for line in diff.stdout.split('\n')
            if line.startswith('+') and not line.startswith('+++')
        ]
        # No denylist: JSON keys and rule ids are deny tokens; step 5 checked every new value against it.
        hits = scan.scan(added, [])
        if hits:
            return _refused(hits)

        identity = {
            'GIT_AUTHOR_NAME': IDENTITY_NAME,
            'GIT_COMMITTER_NAME': IDENTITY_NAME,
            'GIT_AUTHOR_EMAIL': IDENTITY_EMAIL,
            'GIT_COMMITTER_EMAIL': IDENTITY_EMAIL,
        }
        # --no-gpg-sign: a signing key from the global config would tie the commit to a person.
        _must(
            'commit', wt, 'commit', '-q', '--no-gpg-sign', '-m', _SUBJECT % version, '-m', _BODY, env=identity,
        )
        committed = True
        return {'status': 'committed', 'branch': branch, 'version': version, 'ids': [e['id'] for e in new]}
    finally:
        _cleanup(repo, wt)
        # A stale registration keeps the branch checked out, and `branch -D` would fail.
        _quiet(repo, 'worktree', 'prune')
        if created and not committed:
            _quiet(repo, 'branch', '-D', branch)
