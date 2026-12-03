"""Finds work identifiers in texts and builds the machine-local denylist that keeps them out of promotions."""

import getpass
import glob
import json
import os
import re
import subprocess
import urllib.parse

# Frozen: scan-api. Changing a tuple changes what promotions refuse.
KINDS = ('email', 'url-host', 'ip', 'aws-account', 'arn', 'ticket', 'company', 'mention', 'local')
ALLOWED_HOSTS = ('example.com', 'example.org', 'example.net', 'localhost')
TLDS = ('com', 'net', 'org', 'io', 'dev', 'app', 'jp', 'co', 'ai', 'cloud', 'info', 'biz', 'me', 'us', 'uk', 'de')
GENERIC = ('users', 'home', 'projects', 'private', 'work', 'src', 'repos', 'documents', 'desktop', 'claude', 'plugins', 'github', 'worktrees', 'config', 'profiles', 'local', 'state', 'default')

_TLD_ALT = '|'.join(TLDS)
_EMAIL = re.compile(r'[\w.+-]+@[\w-]+(\.[\w-]+)+')
_URL_SCHEME = re.compile(r'[a-z][a-z0-9+.-]*://([^/\s:?#]+)', re.I)
_URL_BARE = re.compile(r'\b[a-z0-9-]+(\.[a-z0-9-]+)*\.(' + _TLD_ALT + r')\b', re.I)
_IP = re.compile(r'\b(\d{1,3}\.){3}\d{1,3}\b')
_AWS_ACCOUNT = re.compile(r'(?<!\d)\d{12}(?!\d)')
_ARN = re.compile(r'\barn:aws[\w-]*:')
_TICKET = re.compile(r'#\d{2,}|\bPR ?\d+\b|pull/\d+|issues/\d+')
_COMPANY = re.compile(r'株式会社|有限会社|合同会社|\(株\)|（株）|\bInc\.|\bCo\., ?Ltd\.|\bK\.K\.')
_MENTION = re.compile(r'(?<![\w.+-])@\w')
_FIXED = {
    'email': _EMAIL,
    'ip': _IP,
    'aws-account': _AWS_ACCOUNT,
    'arn': _ARN,
    'ticket': _TICKET,
    'company': _COMPANY,
    'mention': _MENTION,
}

_SSH_HOST = re.compile(r'^\s*host(?:\s*=\s*|\s+)(.+)$', re.I)
_AWS_HEADER = re.compile(r'^\s*\[\s*(?:profile|sso-session)\s+([^\]]+?)\s*\]')
_AWS_ACCOUNT_ID = re.compile(r'^\s*sso_account_id\s*=\s*(\S+)')
_AWS_START_URL = re.compile(r'^\s*sso_start_url\s*=\s*(\S+)')


def _normalize(text):
    # Escaped text in a regex source (\b, \s, \.) must not look like a host, mention or ticket.
    return re.sub(r'\\(.)', lambda m: '.' if m.group(1) == '.' else ' ', text, flags=re.S)


def _host_hit(host):
    host = host.lower()
    if host in ALLOWED_HOSTS:
        return False
    return not any(host.endswith('.' + allowed) for allowed in ALLOWED_HOSTS)


def _url_host_hit(text):
    for m in _URL_SCHEME.finditer(text):
        if _host_hit(m.group(1)):
            return True
    for m in _URL_BARE.finditer(text):
        if _host_hit(m.group(0)):
            return True
    return False


def _local_patterns(deny):
    return [
        re.compile(r'(?<![A-Za-z0-9_])' + re.escape(token) + r'(?![A-Za-z0-9_])', re.I)
        for token in deny
        if token
    ]


def _kind_hit(kind, text, local):
    if kind == 'url-host':
        return _url_host_hit(text)
    if kind == 'local':
        return any(p.search(text) for p in local)
    return _FIXED[kind].search(text) is not None


def scan(texts, deny):
    local = _local_patterns(deny)
    hits = []
    for i, text in enumerate(texts):
        normalized = _normalize(text)
        for kind in KINDS:
            if _kind_hit(kind, normalized, local):
                hits.append({'index': i, 'kind': kind})
    return hits


def _git_config(key):
    proc = subprocess.run(['git', 'config', '--global', key], capture_output=True, text=True, timeout=5)
    if proc.returncode != 0:
        return ''
    return proc.stdout.strip()


def _git_identity(home, state):
    out = []
    for key in ('user.email', 'user.name'):
        try:
            value = _git_config(key)
        except Exception:
            continue
        if not value:
            continue
        out.append(value)
        if key == 'user.email':
            out.extend(value.split('@', 1))
    return out


def _login(home, state):
    return [getpass.getuser()]


def _home_name(home, state):
    if not home:
        return []
    return [os.path.basename(home)]


def _ssh_hosts(home, state):
    if not home:
        return []
    with open(os.path.join(home, '.ssh', 'config'), encoding='utf-8', errors='replace') as f:
        lines = f.read().splitlines()
    out = []
    for line in lines:
        m = _SSH_HOST.match(line)
        if not m:
            continue
        for name in m.group(1).split():
            if '*' in name or '?' in name or name.startswith('!'):
                continue
            out.append(name)
    return out


def _aws_names(home, state):
    if not home:
        return []
    with open(os.path.join(home, '.aws', 'config'), encoding='utf-8', errors='replace') as f:
        lines = f.read().splitlines()
    out = []
    for line in lines:
        header = _AWS_HEADER.match(line)
        if header:
            out.append(header.group(1))
            continue
        account = _AWS_ACCOUNT_ID.match(line)
        if account:
            out.append(account.group(1))
            continue
        start = _AWS_START_URL.match(line)
        if start:
            try:
                host = urllib.parse.urlsplit(start.group(1)).hostname
            except ValueError:
                continue
            if host is not None:
                out.append(host)
    return out


def _fire_cwds(home, state):
    cwds = set()
    for path in sorted(glob.glob(os.path.join(os.fspath(state), 'fires', '*.jsonl'))):
        try:
            with open(path, encoding='utf-8', errors='replace') as f:
                lines = f.readlines()
        except Exception:
            continue
        for line in lines:
            try:
                record = json.loads(line)
            except Exception:
                continue
            if not isinstance(record, dict):
                continue
            cwd = record.get('cwd')
            if isinstance(cwd, str) and cwd:
                cwds.add(cwd)
    out = []
    for cwd in sorted(cwds):
        rest = cwd
        if home and (cwd == home or cwd.startswith(home + '/')):
            rest = cwd[len(home):]
        for component in rest.split('/'):
            if component and not component.startswith('.'):
                out.append(component)
    return out


_SOURCES = (_git_identity, _login, _home_name, _ssh_hosts, _aws_names, _fire_cwds)


def local_denylist(state):
    home = os.environ.get('HOME', '').rstrip('/')
    raw = []
    for source in _SOURCES:
        try:
            raw.extend(source(home, state))
        except Exception:
            # One unreadable source must not cost the others their tokens.
            continue
    kept = set()
    for text in raw:
        for part in text.lower().split():
            if len(part) >= 4 and part not in GENERIC:
                kept.add(part)
    return sorted(kept)
