"""Black-box CLI parity runner (runs inside the parity container as root).

    runner.py record [--impl IMPL] [NAME...]   record goldens from IMPL
    runner.py verify [--impl IMPL] [NAME...]   compare IMPL against goldens
    runner.py list                             list scenarios

IMPL is ``python`` (the in-tree ./backupctl launcher, the default; only
while the Python implementation is in the tree) or an absolute path to any
backupctl executable. backupctl is only ever executed; nothing here imports
homelab_backup.
"""
import argparse
import copy
import datetime as dt
import difflib
import fcntl
import glob
import json
import os
import re
import shutil
import subprocess
import sys

import yaml

HERE = os.path.dirname(os.path.abspath(__file__))
PARITY = os.path.dirname(HERE)
REPO = os.path.dirname(PARITY)
sys.path.insert(0, HERE)

from fake import _copy_tree as copy_tree, tree  # noqa: E402
from normalize import (JSON_DOCUMENT_RE, canonical_json, env_item, normalize_text,
                       render_line, subjects)  # noqa: E402

SCENARIO_DIR = os.path.join(PARITY, 'scenarios')
GOLDEN_DIR = os.path.join(PARITY, 'golden')
OUT_DIR = os.path.join(PARITY, 'out')
RUN = '/parity-run'
TOOLS_DIR = '/usr/local/sbin'
HIDDEN_TOOLS_DIR = '/opt/parity/hidden-tools'
BTRFS_ROOT = '/srv/parity-btrfs'
SANDBOX_ROOTS = (
    '/etc/homelab-backup', '/srv/parity', '/var/lib/homelab-backup',
    '/var/cache/homelab-backup', '/run/homelab-backup',
)
# Trees recorded after every run (BTRFS_ROOT is added when mounted).
CAPTURE_ROOTS = SANDBOX_ROOTS
SERVICES_ROOT = '/srv/parity/services'
BASE_CONFIG = {
    'version': 1,
    'host_id': 'parity-host',
    'services_root': SERVICES_ROOT,
    'repository': 'rclone:remote:parity',
    'password_file': '/etc/homelab-backup/restic-password',
    'rclone_config': '/etc/homelab-backup/rclone/rclone.conf',
    'staging_root': '/var/lib/homelab-backup/staging',
    'restore_root': '/var/lib/homelab-backup/restores',
    'state_root': '/var/lib/homelab-backup/state',
    'cache_root': '/var/cache/homelab-backup/restic',
    'lock_file': '/run/homelab-backup/backupctl.lock',
    'volume_helper_image': 'homelab/volume-rsync:parity',
}
BASE_ENV = {
    'PATH': '/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
    'HOME': '/root',
    # Set explicitly: with LANG unset CPython coerces LC_CTYPE (PEP 538)
    # into the environment of every child, which a Go binary would not.
    'LANG': 'C.UTF-8',
    # Lets the fakes see when backupctl hands a child a replaced environment.
    'PARITY_MARKER': '1',
}
DEFAULT_CAPTURE = (
    r'^ALERT:', r'^SKIP:', r'^WARNING:', r'^ERROR:', r'^\+ ',
    r'^\{',                    # machine-readable JSON lines (status)
    r'^[A-Z][A-Z ]+ FAILURES$', r'^VALIDATION FAILED$',
    r'^  - ',                  # failure summary items
)
TEMPLATE_RE = re.compile(r'\{\{now(?:([+-])(\d+)([smhdw]))?\}\}')
UNITS = {'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}


# --------------------------------------------------------------------------
# scenario loading

def deep_merge(base, override):
    if not isinstance(base, dict) or not isinstance(override, dict):
        return copy.deepcopy(override)
    merged = copy.deepcopy(base)
    for key, value in override.items():
        if key in ('state', 'files', 'trees') and isinstance(value, dict) \
                and isinstance(merged.get(key), dict):
            # one level only: each state file / path / tree is replaced
            # whole, and null removes it
            merged[key] = dict(merged[key])
            for item, spec in value.items():
                if spec is None:
                    merged[key].pop(item, None)
                else:
                    merged[key][item] = copy.deepcopy(spec)
        elif value is None and key in merged:
            merged.pop(key)
        elif key in merged and isinstance(merged[key], dict) \
                and isinstance(value, dict):
            merged[key] = deep_merge(merged[key], value)
        else:
            merged[key] = copy.deepcopy(value)
    return merged


def load_scenarios():
    scenarios = {}
    for path in sorted(glob.glob(os.path.join(SCENARIO_DIR, '*.yaml'))):
        with open(path, encoding='utf-8') as handle:
            document = yaml.safe_load(handle) or {}
        defaults = document.get('defaults') or {}
        for raw in document.get('scenarios') or []:
            scenario = deep_merge(defaults, raw)
            # list-valued keys concatenate: the scenario's own rules are
            # tried before the file defaults (first match wins)
            for key in ('fakes', 'http'):
                scenario[key] = list(raw.get(key) or []) \
                    + list(defaults.get(key) or [])
            name = scenario['name']
            if name in scenarios:
                raise SystemExit(f'duplicate scenario name: {name}')
            scenario['_file'] = os.path.relpath(path, PARITY)
            scenarios[name] = scenario
    return scenarios


def expand(value, now):
    if isinstance(value, str):
        def replace(match):
            sign, number, unit = match.groups()
            moment = now
            if sign:
                delta = dt.timedelta(seconds=int(number) * UNITS[unit])
                moment = now + delta if sign == '+' else now - delta
            return moment.isoformat()
        return TEMPLATE_RE.sub(replace, value)
    if isinstance(value, list):
        return [expand(item, now) for item in value]
    if isinstance(value, dict):
        return {key: expand(item, now) for key, item in value.items()}
    return value


# --------------------------------------------------------------------------
# sandbox

def _rm(path):
    if os.path.islink(path) or not os.path.isdir(path):
        if os.path.lexists(path):
            os.unlink(path)
        return
    shutil.rmtree(path)


def reset_sandbox():
    for root in SANDBOX_ROOTS:
        _rm(root)
    if os.path.isdir(BTRFS_ROOT):
        for name in os.listdir(BTRFS_ROOT):
            _rm(os.path.join(BTRFS_ROOT, name))
    for name in os.listdir('/tmp'):
        _rm(os.path.join('/tmp', name))
    _rm(RUN)
    os.makedirs(f'{RUN}/trees')
    os.chmod(RUN, 0o755)
    # Fakes also run as the unprivileged action user.
    for name in ('calls.jsonl', 'fake-counters.json', 'http.jsonl'):
        with open(f'{RUN}/{name}', 'w', encoding='utf-8'):
            pass
        os.chmod(f'{RUN}/{name}', 0o666)
    os.makedirs(HIDDEN_TOOLS_DIR, exist_ok=True)
    for name in os.listdir(HIDDEN_TOOLS_DIR):
        shutil.move(os.path.join(HIDDEN_TOOLS_DIR, name),
                    os.path.join(TOOLS_DIR, name))


def _owner(spec, default='0:0'):
    uid, gid = str(spec.get('owner', default)).split(':')
    return int(uid), int(gid)


def _ensure_parents(path):
    parent = os.path.dirname(path)
    missing = []
    while not os.path.exists(parent):
        missing.append(parent)
        parent = os.path.dirname(parent)
    for directory in reversed(missing):
        os.mkdir(directory)
        os.chown(directory, 0, 0)
        os.chmod(directory, 0o755)


def materialize(path, spec):
    """Create one sandbox object with an explicit type, mode and owner."""
    if not isinstance(spec, dict):
        spec = {'content': '' if spec is None else str(spec)}
    kind = spec.get('type', 'file')
    _ensure_parents(path)
    if os.path.lexists(path) and kind != 'dir':
        _rm(path)
    uid, gid = _owner(spec)
    if kind == 'dir':
        if not os.path.isdir(path):
            os.mkdir(path)
        os.chown(path, uid, gid)
        os.chmod(path, int(str(spec.get('mode', '0755')), 8))
    elif kind == 'file':
        with open(path, 'w', encoding='utf-8') as handle:
            handle.write(spec.get('content', ''))
        os.chown(path, uid, gid)
        os.chmod(path, int(str(spec.get('mode', '0644')), 8))
    elif kind == 'symlink':
        os.symlink(spec['target'], path)
        os.lchown(path, uid, gid)
    elif kind == 'fifo':
        os.mkfifo(path)
        os.chown(path, uid, gid)
        os.chmod(path, int(str(spec.get('mode', '0644')), 8))
    elif kind == 'hardlink':
        os.link(spec['target'], path)
    else:
        raise SystemExit(f'unknown file type {kind!r} for {path}')


def _check_sandbox_path(path):
    if not any(path == root or path.startswith(root + '/')
               for root in (*SANDBOX_ROOTS, BTRFS_ROOT)):
        raise SystemExit(f'scenario path outside the sandbox roots: {path}')


def build_sandbox(scenario):
    config = deep_merge(BASE_CONFIG, scenario.get('config') or {})
    # control files and directories as install.sh lays them out
    materialize('/etc/homelab-backup', {'type': 'dir', 'mode': '0700'})
    materialize('/etc/homelab-backup/rclone', {'type': 'dir', 'mode': '0700'})
    if not scenario.get('bare'):
        for directory in (
                '/var/lib/homelab-backup', '/var/lib/homelab-backup/staging',
                '/var/lib/homelab-backup/restores',
                '/var/lib/homelab-backup/state', '/run/homelab-backup',
                '/var/cache/homelab-backup', '/var/cache/homelab-backup/restic',
        ):
            materialize(directory, {'type': 'dir', 'mode': '0700'})
    if 'config_text' in scenario:
        config_text = scenario['config_text']
    else:
        config_text = yaml.safe_dump(config, sort_keys=False)
    if config_text is not None:
        materialize('/etc/homelab-backup/config.yaml',
                    {'content': config_text,
                     'mode': scenario.get('config_mode', '0600')})
    materialize('/etc/homelab-backup/restic-password',
                {'content': 'parity-password\n', 'mode': '0600'})
    materialize('/etc/homelab-backup/rclone/rclone.conf',
                {'content': '[remote]\ntype = local\n', 'mode': '0600'})
    materialize(SERVICES_ROOT, {'type': 'dir', 'mode': '0755'})
    for service in scenario.get('services') or []:
        directory = os.path.join(SERVICES_ROOT, service['dir'])
        materialize(directory, {'type': 'dir', 'mode': service.get('dir_mode', '0755')})
        if service.get('manifest') is not None:
            materialize(os.path.join(directory, 'backup.yaml'), {
                'content': service['manifest'],
                'mode': service.get('manifest_mode', '0600'),
                'owner': service.get('manifest_owner', '0:0'),
            })
        compose = service.get('compose', 'services: {}\n')
        if compose is not None:
            materialize(os.path.join(directory, 'compose.yaml'),
                        {'content': compose, 'mode': '0644'})
        for relative, spec in (service.get('files') or {}).items():
            materialize(os.path.join(directory, relative), spec)
    for path, spec in (scenario.get('files') or {}).items():
        _check_sandbox_path(path)
        materialize(path, spec)
    state_root = config.get('state_root', BASE_CONFIG['state_root'])
    for service, value in (scenario.get('state') or {}).items():
        materialize(state_root, {'type': 'dir', 'mode': '0700'})
        text = value if isinstance(value, str) else json.dumps(value, indent=2) + '\n'
        materialize(os.path.join(state_root, f'{service}.json'),
                    {'content': text, 'mode': '0600'})
    for name, entries in (scenario.get('trees') or {}).items():
        root = os.path.join(RUN, 'trees', name)
        entries = dict(entries)
        root_spec = entries.pop('.', None) or {'mode': '0700'}
        materialize(root, {**root_spec, 'type': 'dir'})
        for relative, spec in entries.items():
            materialize(os.path.join(root, relative), spec)
    for tool in scenario.get('remove_tools') or []:
        shutil.move(os.path.join(TOOLS_DIR, tool),
                    os.path.join(HIDDEN_TOOLS_DIR, tool))
    for name, destination in (scenario.get('setup_trees') or {}).items():
        # a scripted tree copied into the sandbox before the run, e.g. a
        # prepared restore directory for `apply`
        _check_sandbox_path(destination)
        _ensure_parents(destination)
        copy_tree(os.path.join(RUN, 'trees', name), destination)
    for path, spec in (scenario.get('run_files') or {}).items():
        materialize(os.path.join(RUN, path), spec)
    return config


# --------------------------------------------------------------------------
# fakes

def default_rules(scenario, config):
    """Baseline behaviour of every fake; scenario rules are tried first."""
    rules = []
    docker = scenario.get('docker') or {}
    for service in scenario.get('services') or []:
        directory = os.path.join(SERVICES_ROOT, service['dir'])
        model = service.get('compose_model')
        if model is None:
            model = {'name': os.path.basename(service['dir']), 'services': {}}
        rules.append({
            'tool': 'docker',
            'regex': rf'^compose --project-directory {re.escape(directory)} .* config --format json$',
            'stdout': json.dumps(model) + '\n',
        })
        rules.append({
            'tool': 'docker',
            'regex': rf'^compose --project-directory {re.escape(directory)} .* ps --services --filter status=running$',
            'stdout': ''.join(f'{name}\n' for name in service.get('running', [])),
        })
    for name, details in (docker.get('volumes') or {}).items():
        value = {'Name': name, 'Driver': 'local', 'Labels': {}, 'Options': None,
                 'Mountpoint': f'/var/lib/docker/volumes/{name}/_data'}
        value.update(details or {})
        rules.append({'tool': 'docker', 'prefix': ['volume', 'inspect', name],
                      'stdout': json.dumps([value]) + '\n'})
    for name, running in (docker.get('containers') or {}).items():
        rules.append({
            'tool': 'docker',
            'prefix': ['inspect', '--type', 'container', '--format',
                       '{{.State.Running}}', name],
            'stdout': f'{str(bool(running)).lower()}\n',
        })
    snapshots = scenario.get('restic_snapshots')
    rules += [
        {'tool': 'restic', 'prefix': ['snapshots', '--json'],
         'stdout': json.dumps(snapshots or []) + '\n'},
        {'tool': 'restic', 'prefix': ['stats'],
         'stdout': json.dumps({'total_size': scenario.get('restore_size', 4096),
                               'total_file_count': 3}) + '\n'},
        {'tool': 'restic', 'prefix': ['backup'],
         'effects': [{'kind': 'record_tree', 'at': 'cwd'}],
         'stdout': 'snapshot 0123abcd saved\n'},
    ]
    if 'snapshot' in (scenario.get('trees') or {}):
        rules.append({'tool': 'restic', 'prefix': ['restore'],
                      'effects': [{'kind': 'copy_tree', 'tree': 'snapshot',
                                   'at': 'option:--target'}]})
    rules += [
        {'tool': 'restic'},
        {'tool': 'docker', 'prefix': ['context', 'inspect'],
         'stdout': '"unix:///var/run/docker.sock"\n'},
        {'tool': 'docker', 'prefix': ['info'],
         'stdout': '["name=seccomp,profile=builtin","name=cgroupns"]\n'},
        {'tool': 'docker', 'prefix': ['compose', 'version'],
         'stdout': 'Docker Compose version v2.29.7\n'},
        {'tool': 'docker', 'prefix': ['image', 'inspect'], 'stdout': '[]\n'},
        {'tool': 'docker', 'prefix': ['volume', 'inspect'], 'exit': 1,
         'stderr': 'Error response from daemon: get missing: no such volume\n'},
        {'tool': 'docker', 'prefix': ['volume', 'create'], 'stdout_arg': -1},
        {'tool': 'docker', 'prefix': ['inspect', '--type', 'container'],
         'exit': 1, 'stderr': 'Error: No such object: container\n'},
        {'tool': 'docker', 'prefix': ['inspect'], 'stdout': '[]\n'},
        {'tool': 'docker', 'prefix': ['ps'], 'stdout': ''},
        {'tool': 'docker', 'prefix': ['run'], 'contains': ['du'],
         'stdout': f"{scenario.get('volume_du', 8192)}\t/src\n"},
        {'tool': 'docker', 'prefix': ['run'], 'contains': ['/src/', '/dst/'],
         'regex': r'dst=/src,readonly',
         'effects': [{'kind': 'record_tree', 'at': 'bind:/src'}]},
        {'tool': 'docker'},
        {'tool': 'systemctl', 'prefix': ['is-failed'],
         'stdout': 'active\nactive\nactive\n', 'exit': 1},
        {'tool': 'systemctl'},
        {'tool': 'journalctl', 'stdout': 'journal line 1\njournal line 2\n'},
        {'tool': 'btrfs', 'exit': 1,
         'stderr': 'ERROR: not a btrfs filesystem\n'},
        {'tool': 'findmnt', 'exit': 1},
        {'tool': 'rclone'},
        {'tool': 'du', 'stdout': '4096\t.\n'},
        {'tool': 'parity-action'},
        {'tool': 'rsync'},
    ]
    return rules


def write_rules(scenario, config):
    rules = list(scenario.get('fakes') or []) + default_rules(scenario, config)
    with open(f'{RUN}/fakes.json', 'w', encoding='utf-8') as handle:
        json.dump(rules, handle, indent=1)
    with open(f'{RUN}/http.json', 'w', encoding='utf-8') as handle:
        json.dump(scenario.get('http') or [], handle)
    env = dict(BASE_ENV)
    env.update(scenario.get('env') or {})
    with open(f'{RUN}/base-env.json', 'w', encoding='utf-8') as handle:
        json.dump(env, handle)
    return env


# --------------------------------------------------------------------------
# execution

def implementation_command(impl):
    if impl == 'python':
        launcher = os.path.join(REPO, 'backupctl')
        if not os.path.isdir(os.path.join(REPO, 'homelab_backup')) or not os.path.isfile(launcher):
            raise SystemExit('the Python implementation (homelab_backup/, backupctl) is not in '
                             'this tree; pass --impl /path/to/backupctl')
        return [launcher]
    if not os.path.isabs(impl) or not os.access(impl, os.X_OK):
        raise SystemExit(f'implementation is not an executable absolute path: {impl}')
    return [impl]


def version_of(impl):
    result = subprocess.run(
        [*implementation_command(impl), '--version'], env=BASE_ENV,
        capture_output=True, text=True, stdin=subprocess.DEVNULL, check=False,
    )
    match = re.search(r'(\d+\.\d+\.\d+)', result.stdout + result.stderr)
    return match.group(1) if match else None


def _prepare_upgrade(scenario):
    release = scenario.get('release')
    if not release:
        return
    version = release['version']
    root_name = f'homelab-backup-{version}'
    build = f'{RUN}/release-build/{root_name}'
    os.makedirs(build)
    installer = release.get('install_sh', (
        '#!/bin/bash\n'
        'printf \'%s\\n\' "{\\"tool\\": \\"install.sh\\", \\"argv\\": [], '
        '\\"cwd\\": \\"$PWD\\", \\"uid\\": $(id -u), \\"gid\\": $(id -g), '
        '\\"groups\\": [], \\"env\\": [], \\"fds\\": [], \\"rule\\": null}" '
        '>> /parity-run/calls.jsonl\n'
        f"exit {release.get('install_exit', 0)}\n"
    ))
    with open(f'{build}/install.sh', 'w', encoding='utf-8') as handle:
        handle.write(installer)
    os.chmod(f'{build}/install.sh', 0o755)
    archive = f'{RUN}/http-files/{root_name}.tar.gz'
    os.makedirs(os.path.dirname(archive))
    subprocess.run(
        ['tar', '--owner=0', '--group=0', '--mtime=2026-01-01', '-czf',
         archive, '-C', f'{RUN}/release-build', root_name], check=True,
    )
    digest = subprocess.run(['sha256sum', archive], check=True,
                            capture_output=True, text=True).stdout.split()[0]
    if release.get('bad_digest'):
        digest = '0' * 64
    sums = release.get('sha256sums', f'{digest}  {root_name}.tar.gz\n')
    with open(f'{RUN}/http-files/SHA256SUMS', 'w', encoding='utf-8') as handle:
        handle.write(sums)
    base = r'^/flier268/homelab-backup/releases/latest/download/'
    scenario['http'] = [
        {'path_regex': base + 'SHA256SUMS$',
         'body_file': f'{RUN}/http-files/SHA256SUMS',
         'status': release.get('sums_status', 200)},
        {'path_regex': base + re.escape(root_name) + r'\.tar\.gz$',
         'body_file': archive},
    ] + list(scenario.get('http') or [])


def _hold_lock(spec, config):
    path = config['lock_file']
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    os.chmod(os.path.dirname(path), 0o700)
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    os.fchmod(fd, 0o600)
    fcntl.flock(fd, fcntl.LOCK_EX)
    os.ftruncate(fd, 0)
    os.write(fd, spec.get('content', '').encode())
    return fd


def run_scenario(scenario, impl):
    reset_sandbox()
    now = dt.datetime.now().astimezone()
    scenario = expand(copy.deepcopy(scenario), now)
    config = build_sandbox(scenario)
    _prepare_upgrade(scenario)
    env = write_rules(scenario, config)
    lock_fd = _hold_lock(scenario['lock'], config) if scenario.get('lock') else None
    before = {}
    for root, entries in snapshot_files().items():
        for entry in entries:
            label = root if entry['path'] == '.' else f"{root}/{entry['path']}"
            before[label] = entry
    if not all(isinstance(item, str) for item in scenario['command']):
        raise SystemExit(f"{scenario['name']}: command items must be strings "
                         '(quote YAML 1.1 words such as off/yes/no)')
    command = [*implementation_command(impl), *scenario['command']]
    try:
        result = subprocess.run(
            command, env=env, cwd='/', stdin=subprocess.DEVNULL,
            capture_output=True, timeout=scenario.get('timeout', 180),
            check=False,
        )
    finally:
        if lock_fd is not None:
            os.close(lock_fd)
    return collect(scenario, result, before)


def _read_jsonl(path):
    try:
        with open(path, encoding='utf-8') as handle:
            return [json.loads(line) for line in handle if line.strip()]
    except FileNotFoundError:
        return []


def _filter_lines(text, patterns):
    regexes = [re.compile(pattern) for pattern in patterns]
    return [line for line in text.splitlines()
            if any(regex.search(line) for regex in regexes)]


def subject_vocabulary(scenario):
    """Identifiers a free-form line can be about (see README "subject keys").

    Taken from the scenario inputs only, so Python and Go are keyed alike:
    service IDs (manifest ``service:``, service directory names, state file
    names), action names, the host ID, and the non-flag command arguments
    after the subcommand. Words shorter than 3 characters are ignored.
    """
    words = set()
    host_id = (scenario.get('config') or {}).get('host_id', BASE_CONFIG['host_id'])
    if isinstance(host_id, str):
        words.add(host_id)
    for service in scenario.get('services') or []:
        words.add(service['dir'])
        try:
            manifest = yaml.safe_load(service.get('manifest') or '')
        except yaml.YAMLError:
            manifest = None
        if isinstance(manifest, dict):
            if isinstance(manifest.get('service'), str):
                words.add(manifest['service'])
            words.update(_action_names(manifest.get('actions')))
    words.update(str(name) for name in (scenario.get('state') or {}))
    words.update(arg for arg in scenario['command'][1:] if not arg.startswith('-'))
    return sorted(word for word in words if len(word) >= 3)


def _action_names(value):
    if isinstance(value, dict):
        names = set()
        for item in value.values():
            names |= _action_names(item)
        return names
    if isinstance(value, list):
        return {item['name'] for item in value
                if isinstance(item, dict) and isinstance(item.get('name'), str)}
    return set()


def _json_document(label, entry):
    """Canonical content of a JSON document entry, or None."""
    if entry['type'] != 'f' or not entry.get('content') \
            or not JSON_DOCUMENT_RE.search(label):
        return None
    return canonical_json(entry['content'], indent=2)


def _same_entry(label, old, new):
    if old is None:
        return False
    canonical = _json_document(label, new)
    if canonical is None:
        return old == new
    strip = ('content', 'size')
    return ({k: v for k, v in old.items() if k not in strip}
            == {k: v for k, v in new.items() if k not in strip}
            and _json_document(label, old) == canonical)


def render_tree(entries, indent, root_label=None, unchanged=None):
    lines = []
    for entry in entries or []:
        label = entry['path']
        if root_label is not None:
            label = root_label if label == '.' else f'{root_label}/{label}'
        head = f"{indent}{entry['type']} {entry['mode']} {entry['owner']} {label}"
        if unchanged is not None and _same_entry(label, unchanged.get(label), entry):
            lines.append(head + ' (unchanged)')
            continue
        if entry.get('content') == '':
            lines.append(head + ' (empty)')
            continue
        if entry['type'] == 'l':
            head += f" -> {entry['target']}"
        if entry.get('nlink'):
            head += f" (links={entry['nlink']})"
        if entry.get('rdev'):
            head += f" (rdev={entry['rdev']})"
        if entry['type'] == 'f' and 'content' not in entry:
            if 'content_hex' in entry:
                head += f" hex:{entry['content_hex'][:128]}"
            else:
                head += f" ({entry['size']} bytes)"
        lines.append(head)
        canonical = _json_document(label, entry)
        if canonical is not None:
            # parsed data: key order and whitespace are not compared
            lines.extend(f'{indent}    | {line}' for line in canonical.split('\n'))
            continue
        if 'content' in entry:
            content = entry['content']
            for line in content.split('\n')[:-1] if content.endswith('\n') \
                    else content.split('\n'):
                lines.append(f'{indent}    | {line}')
            if content and not content.endswith('\n'):
                lines.append(f'{indent}    \\ (no newline at end)')
    return lines


def collect(scenario, result, before):
    stdout = result.stdout.decode('utf-8', 'replace')
    stderr = result.stderr.decode('utf-8', 'replace')
    extra = list(scenario.get('capture') or [])
    patterns = list(DEFAULT_CAPTURE) + extra
    vocabulary = subject_vocabulary(scenario)
    out = [
        f"scenario: {scenario['name']}",
        f"description: {scenario.get('description', '')}",
        f"command: backupctl {' '.join(scenario['command'])}",
        f'exit: {result.returncode}',
        '',
        '== calls ==',
    ]
    for index, call in enumerate(_read_jsonl(f'{RUN}/calls.jsonl'), 1):
        out.append(f"[{index}] {call['tool']} {' '.join(call['argv'])}".rstrip())
        out.append(f"    cwd: {call['cwd']}")
        identity = f"{call['uid']}:{call['gid']}"
        if call.get('groups') is not None and call['tool'] in ('parity-action', 'install.sh'):
            identity += f" groups={','.join(str(g) for g in call['groups'])}"
        out.append(f'    id: {identity}')
        for item in call.get('env') or []:
            out.append(f'    env: {env_item(item)}')
        for item in call.get('fds') or []:
            out.append(f'    fd: {item}')
        if call.get('effect_error'):
            out.append(f"    effect error: {call['effect_error']}")
        for recorded in call.get('trees') or []:
            out.append(f"    tree {recorded['at']} = {recorded['root']}:")
            if recorded['entries'] is None:
                out.append('        <missing>')
            out.extend(render_tree(recorded['entries'], '        '))
    out += ['', '== http ==']
    for request in _read_jsonl(f'{RUN}/http.jsonl'):
        out.append(f"{request['method']} https://{request['host']}{request['path']} "
                   f"content-type={request['content_type']}")
        # the message is free text: presence plus the subjects it names
        out.append(f"    body: <TEXT> {subjects(request['body'], vocabulary)}"
                   if request['body'] else '    body: (empty)')
    out += ['', '== stdout (selected lines) ==']
    out += [render_line(line, extra, vocabulary) for line in _filter_lines(stdout, patterns)]
    out += ['', '== stderr (selected lines) ==']
    out += [render_line(line, extra, vocabulary) for line in _filter_lines(stderr, patterns)]
    out += ['', '== files ==']
    after = snapshot_files()
    for root, entries in after.items():
        out.extend(render_tree(entries, '', root_label=root, unchanged=before))
    after_labels = {
        (root if entry['path'] == '.' else f"{root}/{entry['path']}")
        for root, entries in after.items() for entry in entries
    }
    for label in sorted(set(before) - after_labels):
        out.append(f'deleted: {label}')
    leftovers = sorted(os.listdir('/tmp'))
    out.append(f"/tmp entries: {' '.join(leftovers) if leftovers else '(none)'}")
    raw = {'stdout': stdout, 'stderr': stderr}
    return '\n'.join(out) + '\n', raw


def snapshot_files():
    roots = list(CAPTURE_ROOTS)
    if _btrfs_available():
        roots.append(BTRFS_ROOT)
    return {root: tree(root) for root in roots if os.path.lexists(root)}


def _btrfs_available():
    try:
        with open('/proc/self/mountinfo', encoding='utf-8') as handle:
            for line in handle:
                fields = line.split()
                separator = fields.index('-')
                if fields[4] == BTRFS_ROOT and fields[separator + 1] == 'btrfs':
                    return True
    except OSError:
        pass
    return False


# --------------------------------------------------------------------------
# modes

def selected(scenarios, names):
    if not names:
        return list(scenarios.values())
    missing = [name for name in names if name not in scenarios]
    if missing:
        raise SystemExit(f'unknown scenarios: {", ".join(missing)}')
    return [scenarios[name] for name in names]


def execute(scenario, impl, version):
    text, raw = run_scenario(scenario, impl)
    return normalize_text(text, version=version), raw


def skip_reason(scenario):
    if scenario.get('requires') == 'btrfs' and not _btrfs_available():
        return f'{BTRFS_ROOT} is not a Btrfs mount'
    return None


def mode_record(names, impl):
    scenarios = load_scenarios()
    version = version_of(impl)
    os.makedirs(GOLDEN_DIR, exist_ok=True)
    wanted = selected(scenarios, names)
    for scenario in wanted:
        reason = skip_reason(scenario)
        if reason:
            print(f'SKIPPED {scenario["name"]}: {reason}', file=sys.stderr)
            continue
        text, raw = execute(scenario, impl, version)
        if 'expect_exit' in scenario:
            exit_line = f"exit: {scenario['expect_exit']}\n"
            if exit_line not in text:
                print(f'--- stderr of {scenario["name"]}:\n{raw["stderr"]}', file=sys.stderr)
                raise SystemExit(
                    f'{scenario["name"]}: expected exit {scenario["expect_exit"]}; '
                    'scenario does not do what it says'
                )
        for needle in scenario.get('expect_text') or []:
            if needle not in text:
                print(f'--- stderr of {scenario["name"]}:\n{raw["stderr"]}', file=sys.stderr)
                raise SystemExit(f'{scenario["name"]}: expected text missing: {needle!r}')
        with open(os.path.join(GOLDEN_DIR, f"{scenario['name']}.txt"), 'w',
                  encoding='utf-8') as handle:
            handle.write(text)
        print(f'recorded {scenario["name"]}', file=sys.stderr)
    if not names:
        known = {f'{name}.txt' for name in scenarios}
        for stale in sorted(set(os.listdir(GOLDEN_DIR)) - known):
            os.unlink(os.path.join(GOLDEN_DIR, stale))
            print(f'removed stale golden {stale}', file=sys.stderr)


def mode_verify(names, impl):
    scenarios = load_scenarios()
    version = version_of(impl)
    os.makedirs(OUT_DIR, exist_ok=True)
    passed, failed, skipped = [], [], []
    for scenario in selected(scenarios, names):
        name = scenario['name']
        reason = skip_reason(scenario)
        if reason:
            skipped.append((name, reason))
            continue
        golden_path = os.path.join(GOLDEN_DIR, f'{name}.txt')
        try:
            with open(golden_path, encoding='utf-8') as handle:
                expected = handle.read()
        except FileNotFoundError:
            failed.append(name)
            print(f'FAIL {name}: no golden file (run record)', file=sys.stderr)
            continue
        actual, raw = execute(scenario, impl, version)
        with open(os.path.join(OUT_DIR, f'{name}.txt'), 'w', encoding='utf-8') as handle:
            handle.write(actual)
        with open(os.path.join(OUT_DIR, f'{name}.raw.json'), 'w', encoding='utf-8') as handle:
            json.dump(raw, handle, indent=1)
        if actual == expected:
            passed.append(name)
            continue
        failed.append(name)
        print(f'FAIL {name}', file=sys.stderr)
        sys.stderr.writelines(difflib.unified_diff(
            expected.splitlines(True), actual.splitlines(True),
            f'golden/{name}.txt', f'actual/{name}.txt',
        ))
    print('', file=sys.stderr)
    print(f'parity verify impl={impl}: {len(passed)} passed, '
          f'{len(failed)} failed, {len(skipped)} skipped', file=sys.stderr)
    for name, reason in skipped:
        print(f'  skipped {name}: {reason}', file=sys.stderr)
    for name in failed:
        print(f'  failed {name}', file=sys.stderr)
    return 1 if failed else 0


def main():
    if os.geteuid() != 0 or os.environ.get('PARITY_CONTAINER') != '1':
        raise SystemExit(
            'refusing to run: the runner rewrites /etc/homelab-backup, /srv, '
            '/var/lib/homelab-backup and /tmp; run it through parity/run.sh '
            '(or as root in a throwaway container with PARITY_CONTAINER=1)'
        )
    parser = argparse.ArgumentParser()
    parser.add_argument('mode', choices=('record', 'verify', 'list'))
    parser.add_argument('names', nargs='*')
    parser.add_argument('--impl', default=os.environ.get('PARITY_IMPL', 'python'))
    args = parser.parse_args()
    if args.mode == 'list':
        for name, scenario in load_scenarios().items():
            print(f"{name}: {scenario.get('description', '')}")
        return 0
    if args.mode == 'record':
        mode_record(args.names, args.impl)
        return 0
    return mode_verify(args.names, args.impl)


if __name__ == '__main__':
    raise SystemExit(main())
