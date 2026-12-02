"""Regenerate the golden fixtures for pure logic from the Python implementation.

Run inside the parity container (``parity/run.sh fixtures``); it needs root
because config/manifest/state cases go through the real protected loaders at
real paths. Writes ``<area>.json`` next to this file. Output is
byte-deterministic: ``parity/run.sh check-fixtures`` regenerates and diffs.

File format (every area):

    {"meta": {...}, "cases": [CASE, ...]}
    CASE = {"id": str, "function": "module.qualname", "input": {...},
            "expected": EXPECTED, ...optional extra fields}
    EXPECTED = {"ok": true,  "result": VALUE, "match": "exact"}
             | {"ok": false, "error_type": str, "error": str,
                "match": "exact" | "prefix" | "outcome",
                "error_prefix": str (only for match=prefix)}

Values use tagged JSON where plain JSON would lose information; see
TAGS in meta.
"""
import contextlib
import copy
import datetime as dt
import importlib.metadata
import io
import json
import math
import os
import re
import shutil
import stat
import sys
from pathlib import Path
from zoneinfo import ZoneInfo

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
sys.path.insert(0, str(REPO))

import yaml  # noqa: E402

from homelab_backup import (  # noqa: E402
    VERSION, actions, alerting, backup, backup_state, btrfs_snapshot, common,
    config, identity, inventory_models, maintenance, manifest, restore,
    restore_inventory, restore_plan, schedule, security, storage,
)

UTC = dt.timezone.utc
FIXTURE_ROOT = Path('/srv/parity-fixtures')
STATE_ROOT = Path('/var/lib/homelab-backup-fixtures/state')
CONFIG_DIR = Path('/etc/homelab-backup')

TAGS = {
    '$datetime': 'aware datetime: {"$datetime": UTC instant ISO-8601, '
                 '"zone": IANA zone or fixed offset "UTC+HH:MM", '
                 '"local": local ISO-8601 with offset (informational)}',
    '$naive': 'naive datetime: {"$naive": ISO-8601 without offset}',
    '$date': 'date: {"$date": "YYYY-MM-DD"} (PyYAML turns 2026-01-01 into a date)',
    '$float': 'float: {"$float": repr} so 1.0 stays distinct from 1 and '
              'nan/inf/-inf are representable',
    '$map': 'mapping with a non-string key: {"$map": [[key, value], ...]} '
            '(PyYAML turns on:/yes: keys into True, 1: into 1)',
    '$tuple': 'tuple: {"$tuple": [...]} (only where a tuple is returned)',
    '$bytes': 'bytes: {"$bytes": hex}',
    '$set': 'set: {"$set": sorted list}',
}


# --------------------------------------------------------------------------
# tagging

def zone_name(tzinfo):
    if tzinfo is None:
        return None
    key = getattr(tzinfo, 'key', None)
    if key:
        return key
    offset = tzinfo.utcoffset(None)
    if offset is None:
        return str(tzinfo)
    if offset == dt.timedelta(0):
        return 'UTC'
    total = int(offset.total_seconds())
    sign = '+' if total >= 0 else '-'
    total = abs(total)
    return f'UTC{sign}{total // 3600:02d}:{total % 3600 // 60:02d}'


def tag(value):
    if value is None or isinstance(value, (bool, str)):
        return value
    if isinstance(value, int):
        return value
    if isinstance(value, float):
        return {'$float': repr(value)}
    if isinstance(value, dt.datetime):
        if value.tzinfo is None or value.utcoffset() is None:
            return {'$naive': value.isoformat()}
        return {
            '$datetime': value.astimezone(UTC).isoformat(),
            'zone': zone_name(value.tzinfo),
            'local': value.isoformat(),
        }
    if isinstance(value, dt.date):
        return {'$date': value.isoformat()}
    if isinstance(value, bytes):
        return {'$bytes': value.hex()}
    if isinstance(value, Path):
        return str(value)
    if isinstance(value, tuple):
        return {'$tuple': [tag(item) for item in value]}
    if isinstance(value, (set, frozenset)):
        return {'$set': sorted(tag(item) for item in value)}
    if isinstance(value, list):
        return [tag(item) for item in value]
    if isinstance(value, dict):
        if all(isinstance(key, str) for key in value):
            return {key: tag(item) for key, item in value.items()}
        return {'$map': [[tag(key), tag(item)] for key, item in value.items()]}
    if isinstance(value, security.MountRecord):
        return {
            'mount_id': value.mount_id, 'parent_id': value.parent_id,
            'device': value.device,
            'filesystem_root': str(value.filesystem_root),
            'mount_point': str(value.mount_point),
            'filesystem_type': value.filesystem_type, 'source': value.source,
        }
    if hasattr(value, 'model_dump'):
        return tag(value.model_dump(mode='json'))
    raise TypeError(f'cannot tag {type(value).__name__}')


def instant(value):
    return tag(value)


# --------------------------------------------------------------------------
# case recording

class Area:
    def __init__(self, name, description, policy):
        self.name = name
        self.description = description
        self.policy = policy
        self.cases = []
        self.ids = set()

    def add(self, case_id, function, inputs, expected, **extra):
        if case_id in self.ids:
            raise SystemExit(f'{self.name}: duplicate case id {case_id}')
        self.ids.add(case_id)
        case = {'id': case_id, 'function': function, 'input': inputs,
                'expected': expected}
        case.update(extra)
        self.cases.append(case)

    def call(self, case_id, function, inputs, fn, *, prefix=None,
             outcome=False, result=tag, **extra):
        expected = capture(fn, prefix=prefix, outcome=outcome, result=result)
        self.add(case_id, function, inputs, expected, **extra)
        return expected


def capture(fn, *, prefix=None, outcome=False, result=tag):
    try:
        value = fn()
    except Exception as err:  # noqa: BLE001
        return error_expectation(type(err).__name__, str(err),
                                 prefix=prefix, outcome=outcome)
    return {'ok': True, 'result': result(value), 'match': 'exact'}


def error_expectation(error_type, message, *, prefix=None, outcome=False):
    expected = {'ok': False, 'error_type': error_type, 'error': message}
    if outcome:
        expected['match'] = 'outcome'
    elif prefix is not None and message.startswith(prefix):
        # Only messages that really embed third-party text after the
        # backupctl prefix are relaxed; anything else stays exact.
        expected['match'] = 'prefix'
        expected['error_prefix'] = prefix
    else:
        expected['match'] = 'exact'
    return expected


def versions():
    tzdata = None
    try:
        with open('/usr/share/zoneinfo/tzdata.zi', encoding='utf-8') as handle:
            first = handle.readline().strip()
        tzdata = first.removeprefix('# version ').strip()
    except OSError:
        pass
    return {
        'backupctl': VERSION,
        'python': sys.version.split()[0],
        'PyYAML': yaml.__version__,
        'PyYAML_libyaml': bool(getattr(yaml, '__with_libyaml__', False)),
        'cronsim': importlib.metadata.version('cronsim'),
        'pydantic': importlib.metadata.version('pydantic'),
        'tzdata': tzdata,
        'zoneinfo_source': 'system /usr/share/zoneinfo (Debian tzdata)',
    }


COMMON_META = {
    'format': 'CASE = {id, function, input, expected}; see parity/README.md',
    'expected': {
        'ok=true': 'result is compared exactly after tag decoding',
        'match=exact': 'error_type and error text must match byte for byte '
                       '(error_type is the Python exception class; a Go port '
                       'only needs the message, the type tells which family)',
        'match=prefix': 'the message embeds text from PyYAML, json, cronsim, '
                        'pydantic or the OS; only error_prefix (composed by '
                        'backupctl) must match, plus ok=false',
        'match=outcome': 'only ok=false must match',
    },
    'tags': TAGS,
}


# --------------------------------------------------------------------------
# Enforcement level (docs/go-port/PLAN.md, "Parity level: behaviour, not
# text"). Every case is enforced as an outcome: accept/reject, plus the
# returned value when accepted. Error text, error_type and the `match`
# field are informational. A case carrying `waived` tags depends on a YAML
# 1.1 resolution that the plan leaves to the Go library and is not enforced.

ENFORCEMENT = {
    'level': 'outcome',
    'rule': (
        'Enforce ok (accept/reject) and, when ok=true, the returned value. '
        'Do not compare error text, error_prefix or error_type; `match` is '
        'kept for information only. Skip every case that has a non-empty '
        '`waived` list.'
    ),
    'waived': (
        'A case is waived when any plain YAML scalar in its input text '
        'resolves differently under PyYAML (YAML 1.1) than under the YAML '
        '1.2 core schema, except booleans spelled yes/no/on/off (enforced: '
        'they must be booleans). Duplicate keys (last wins) are enforced. '
        'Tags: yaml11-octal-int (010 is 8), yaml11-base60 (1:30 is 90), '
        'yaml11-underscore-number (1_000), yaml11-binary-int (0b11), '
        'yaml11-date (bare 2026-01-01), yaml12-number-string (08, 0o10, 1e3 '
        'are strings in PyYAML but numbers in YAML 1.2).'
    ),
}

_Y12_INT = re.compile(r'[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+')
_Y12_FLOAT = re.compile(
    r'[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?'
    r'|[-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN)'
)
_Y11_BOOL_WORDS = re.compile(
    r'yes|Yes|YES|no|No|NO|on|On|ON|off|Off|OFF'
)


def _yaml12_kind(value):
    if value in ('', '~', 'null', 'Null', 'NULL'):
        return 'null', None
    if value in ('true', 'True', 'TRUE', 'false', 'False', 'FALSE'):
        return 'bool', value.lower() == 'true'
    if _Y12_INT.fullmatch(value):
        if value.startswith('0o'):
            return 'int', int(value[2:], 8)
        if value.startswith('0x'):
            return 'int', int(value[2:], 16)
        return 'int', int(value, 10)
    if _Y12_FLOAT.fullmatch(value):
        return 'float', None
    return 'str', None


_Y11_TAGS = {
    'tag:yaml.org,2002:null': 'null', 'tag:yaml.org,2002:bool': 'bool',
    'tag:yaml.org,2002:int': 'int', 'tag:yaml.org,2002:float': 'float',
    'tag:yaml.org,2002:timestamp': 'timestamp',
}


def _scalar_waivers(value):
    resolver = yaml.resolver.Resolver()
    tag = resolver.resolve(yaml.ScalarNode, value, (True, False))
    kind11 = _Y11_TAGS.get(tag, 'str')
    kind12, value12 = _yaml12_kind(value)
    if kind11 == 'timestamp':
        return {'yaml11-date'}
    if kind11 == 'bool' and kind12 == 'str' and _Y11_BOOL_WORDS.fullmatch(value):
        return set()  # enforced by the plan
    if kind11 in ('int', 'float') and ':' in value:
        return {'yaml11-base60'}
    if kind11 in ('int', 'float') and '_' in value:
        return {'yaml11-underscore-number'}
    if kind11 == 'int' and value.lstrip('+-').startswith('0b'):
        return {'yaml11-binary-int'}
    if kind11 == 'int' and kind12 == 'int':
        loaded = yaml.safe_load(value)
        return set() if loaded == value12 else {'yaml11-octal-int'}
    if kind11 == 'str' and kind12 in ('int', 'float'):
        return {'yaml12-number-string'}
    if kind11 != kind12 and not (kind11 == 'int' and kind12 == 'float'):
        return {f'yaml11-{kind11}-vs-yaml12-{kind12}'}
    return set()


def yaml_waivers(text):
    tags = set()
    try:
        tokens = list(yaml.scan(text))
    except yaml.YAMLError:
        return tags  # unparsable text: rejected by both, enforced
    for token in tokens:
        if isinstance(token, yaml.ScalarToken) and token.plain:
            tags |= _scalar_waivers(token.value)
    return tags


def case_yaml_texts(case):
    data = case.get('input')
    if not isinstance(data, dict):
        return []
    texts = []
    if isinstance(data.get('text'), str):
        texts.append(data['text'])
    if isinstance(data.get('files'), dict):
        texts.extend(v for v in data['files'].values() if isinstance(v, str))
    return texts


def tag_waivers(cases):
    for case in cases:
        tags = set()
        for text in case_yaml_texts(case):
            tags |= yaml_waivers(text)
        if tags:
            case['waived'] = sorted(tags)
        else:
            case.pop('waived', None)


def write_area(area):
    tag_waivers(area.cases)
    payload = {
        'meta': {
            'area': area.name,
            'description': area.description,
            'policy': area.policy,
            'generator': 'parity/fixtures/generate.py',
            'versions': versions(),
            **COMMON_META,
            'enforcement': ENFORCEMENT,
            'case_count': len(area.cases),
        },
        'cases': area.cases,
    }
    text = json.dumps(payload, indent=1, ensure_ascii=False) + '\n'
    (HERE / f'{area.name}.json').write_text(text, encoding='utf-8')
    print(f'{area.name}: {len(area.cases)} cases', file=sys.stderr)


def reset_dir(path, mode=0o755):
    if path.exists() or path.is_symlink():
        shutil.rmtree(path)
    path.mkdir(parents=True)
    os.chown(path, 0, 0)
    os.chmod(path, mode)


def write_file(path, text, mode=0o600):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding='utf-8')
    os.chown(path, 0, 0)
    os.chmod(path, mode)


def yaml_parse(text):
    try:
        return {'ok': True, 'value': tag(yaml.safe_load(text))}
    except yaml.YAMLError as err:
        return {'ok': False, 'error_type': type(err).__name__,
                'error': str(err)}


# --------------------------------------------------------------------------
# config

CONFIG_BASE = {
    'version': 1,
    'host_id': 'host-a',
    'services_root': '/srv/stacks',
    'repository': 'rclone:remote:repo',
    'password_file': '/etc/homelab-backup/restic-password',
    'rclone_config': '/etc/homelab-backup/rclone/rclone.conf',
    'staging_root': '/var/lib/homelab-backup/staging',
    'restore_root': '/var/lib/homelab-backup/restores',
    'state_root': '/var/lib/homelab-backup/state',
    'cache_root': '/var/cache/homelab-backup/restic',
    'lock_file': '/run/homelab-backup/backupctl.lock',
    'volume_helper_image': 'homelab/volume-rsync:1',
}
CONFIG_BASE_TEXT = yaml.safe_dump(CONFIG_BASE, sort_keys=False)


def _config_variant(**changes):
    value = copy.deepcopy(CONFIG_BASE)
    for key, item in changes.items():
        if item is _DELETE:
            value.pop(key, None)
        else:
            value[key] = item
    return yaml.safe_dump(value, sort_keys=False)


_DELETE = object()


def run_cfg(text, *, env=None, function='cfg'):
    """Feed raw text through config.cfg() at the real protected path."""
    CONFIG_DIR.mkdir(mode=0o700, exist_ok=True)
    os.chmod(CONFIG_DIR, 0o700)
    path = CONFIG_DIR / 'config.yaml'
    if text is None:
        if path.exists():
            path.unlink()
    else:
        write_file(path, text)
    config._TRUSTED_ROOTS_WARNING_SHOWN = False
    saved = {}
    for key, value in (env or {}).items():
        saved[key] = os.environ.get(key)
        os.environ[key] = value
    stderr = io.StringIO()
    try:
        with contextlib.redirect_stderr(stderr):
            try:
                result = (config.cfg if function == 'cfg'
                          else config.config_lock_file)()
            except SystemExit as err:
                lines = stderr.getvalue().splitlines()
                errors = [line for line in lines if line.startswith('ERROR: ')]
                message = errors[-1].removeprefix('ERROR: ') if errors else str(err)
                return {'ok': False, 'error_type': 'SystemExit',
                        'exit_code': err.code, 'error': message,
                        'stderr': lines}
            except Exception as err:  # noqa: BLE001 - escapes cfg() uncaught
                # The CLI prints these as "ERROR: <Class>: <message>".
                return {'ok': False, 'error_type': type(err).__name__,
                        'exit_code': None, 'error': str(err),
                        'stderr': stderr.getvalue().splitlines(),
                        'uncaught': True}
    finally:
        for key, value in saved.items():
            if value is None:
                os.environ.pop(key, None)
            else:
                os.environ[key] = value
    return {'ok': True, 'result': tag(result), 'match': 'exact',
            'stderr': stderr.getvalue().splitlines()}


def gen_config():
    area = Area(
        'config',
        'global /etc/homelab-backup/config.yaml: raw YAML text loaded through '
        'homelab_backup.config.cfg() at the real path (root-owned, 0600, '
        'parent 0700). expected.stderr lists every line written to stderr '
        '(ERROR and WARNING lines); expected.error is the last ERROR line '
        'without the "ERROR: " prefix. input.parsed is what PyYAML made of '
        'the text, so the YAML library can be checked separately.',
        'Errors composed by config.py are exact (including Python list repr '
        'of unknown fields). Errors that embed PyYAML text are prefix.',
    )
    cases = []

    def case(case_id, text, *, prefix=None, env=None, note=None,
             function='cfg'):
        cases.append((case_id, text, prefix, env, note, function))

    case('base-ok', CONFIG_BASE_TEXT)
    case('missing-file', None)
    case('empty-file', '')
    case('comments-only', '# nothing here\n')
    case('null-document', '~\n')
    case('list-document', '- a\n- b\n')
    case('scalar-document', 'hello\n')
    case('invalid-yaml', 'version: 1\nhost_id: [unclosed\n',
         prefix='cannot securely read /etc/homelab-backup/config.yaml: ')
    case('tab-indentation', 'version: 1\nalert:\n\tmax_lock_age: 1h\n',
         prefix='cannot securely read /etc/homelab-backup/config.yaml: ')
    case('multi-document', CONFIG_BASE_TEXT + '---\nversion: 1\n',
         prefix='cannot securely read /etc/homelab-backup/config.yaml: ')
    case('unknown-fields', _config_variant(zeta=1, alpha=2, beta=None))
    case('unknown-non-string-key', CONFIG_BASE_TEXT + 'on: true\n',
         note='PyYAML parses the key "on" as boolean True; the message '
              'contains the Python repr [True]')
    for key in ('host_id', 'services_root', 'repository', 'password_file',
                'rclone_config', 'staging_root', 'restore_root', 'cache_root',
                'volume_helper_image', 'state_root', 'lock_file'):
        case(f'missing-{key}', _config_variant(**{key: _DELETE}))
    case('empty-host-id', _config_variant(host_id=''))
    case('numeric-host-id', _config_variant(host_id=123))
    case('null-repository', _config_variant(repository=None))
    case('missing-version', _config_variant(version=_DELETE))
    case('version-2', _config_variant(version=2))
    case('version-string', _config_variant(version='1'))
    case('version-float', CONFIG_BASE_TEXT.replace('version: 1', 'version: 1.0'))
    case('version-true', CONFIG_BASE_TEXT.replace('version: 1', 'version: true'))
    case('version-octal-01', CONFIG_BASE_TEXT.replace('version: 1', 'version: 01'),
         note='YAML 1.1: 01 is octal 1')
    case('version-hex', CONFIG_BASE_TEXT.replace('version: 1', 'version: 0x1'))
    case('version-0o1', CONFIG_BASE_TEXT.replace('version: 1', 'version: 0o1'),
         note='0o1 is not an int in YAML 1.1 (string)')
    case('version-underscore', CONFIG_BASE_TEXT.replace('version: 1', 'version: 0_1'))
    case('version-sexagesimal', CONFIG_BASE_TEXT.replace('version: 1', 'version: 0:1'),
         note='YAML 1.1 base 60: 0:1 == 1')
    case('duplicate-key-last-wins',
         CONFIG_BASE_TEXT + 'host_id: second-host\n',
         note='PyYAML keeps the last duplicate key')
    case('anchors-and-merge',
         'defaults: &d\n  x: 1\n' + CONFIG_BASE_TEXT,
         note='an anchor on an unknown key still fails the unknown-field check')
    case('merge-key',
         'version: 1\n<<: {host_id: merged-host, services_root: /srv/stacks}\n'
         + '\n'.join(line for line in CONFIG_BASE_TEXT.splitlines()
                     if not line.startswith(('version', 'host_id', 'services_root')))
         + '\n', note='merge key << supplies host_id and services_root')
    case('alias-value',
         CONFIG_BASE_TEXT.replace(
             'staging_root: /var/lib/homelab-backup/staging',
             'staging_root: &s /var/lib/homelab-backup/staging',
         ).replace('host_id: host-a', 'host_id: *s'))
    case('quoted-strings', CONFIG_BASE_TEXT.replace(
        'host_id: host-a', "host_id: 'host-a'"))
    case('trusted-data-roots-retired', _config_variant(trusted_data_roots=['/srv']))
    case('renotify-after-retired',
         _config_variant(alert={'renotify_after': '6h', 'max_success_age': '36h'}))
    case('both-retired', _config_variant(
        trusted_data_roots=[], alert={'renotify_after': 'x'}))
    case('renotify-after-only-alert-empty-after',
         _config_variant(alert={'renotify_after': '6h'}))
    case('helper-image-env-override', CONFIG_BASE_TEXT,
         env={'HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE':
              'homelab/volume-rsync:release.Abc123'})
    case('helper-image-env-empty', CONFIG_BASE_TEXT,
         env={'HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE': ''})
    for section in ('rclone', 'check', 'alert'):
        case(f'{section}-not-mapping', _config_variant(**{section: 'yes'}))
        case(f'{section}-list', _config_variant(**{section: [1]}))
        case(f'{section}-null', _config_variant(**{section: None}),
             note='a null section is not a mapping')
        case(f'{section}-unknown', _config_variant(**{section: {'zz': 1, 'aa': 2}}))
        case(f'{section}-empty-mapping', _config_variant(**{section: {}}))
    case('bwlimit-string', _config_variant(rclone={'bwlimit': '10M'}))
    case('bwlimit-empty-string', _config_variant(rclone={'bwlimit': ''}))
    case('bwlimit-number', _config_variant(rclone={'bwlimit': 10}))
    case('bwlimit-null', _config_variant(rclone={'bwlimit': None}))
    case('read-data-subset-ok', _config_variant(check={'read_data_subset': '5%'}))
    case('read-data-subset-empty', _config_variant(check={'read_data_subset': ''}))
    case('read-data-subset-number', _config_variant(check={'read_data_subset': 5}))
    for field in ('max_success_age', 'max_lock_age'):
        for label, value in (('ok', '36h'), ('weeks', '2w'), ('upper', '36H'),
                             ('spaces', ' 1d '), ('seconds', '36s'),
                             ('zero', '0h'), ('number', 36), ('empty', ''),
                             ('null', None), ('fraction', '1.5h'),
                             ('leading-zero', '01h'), ('bool', True)):
            case(f'{field}-{label}', _config_variant(alert={field: value}))
    case('notify-url-file-ok', _config_variant(
        alert={'notify_url_file': '/etc/homelab-backup/notify-url'}))
    case('notify-url-file-relative', _config_variant(
        alert={'notify_url_file': 'notify-url'}))
    case('notify-url-file-number', _config_variant(alert={'notify_url_file': 5}))
    case('notify-url-file-empty', _config_variant(alert={'notify_url_file': ''}))
    case('section-error-before-root-overlap', _config_variant(
        alert={'max_lock_age': 'bad'}, staging_root='/srv/stacks/stage'))
    overlaps = [
        ('staging-in-services', {'staging_root': '/srv/stacks/stage'}),
        ('services-in-staging', {'services_root': '/var/lib/homelab-backup/staging/x'}),
        ('staging-equals-restore', {'restore_root': '/var/lib/homelab-backup/staging'}),
        ('restore-in-services', {'restore_root': '/srv/stacks/restores'}),
        ('services-equals-restore', {'services_root': '/var/lib/homelab-backup/restores'}),
        ('staging-contains-state', {'staging_root': '/var/lib/homelab-backup'}),
        ('restore-contains-state', {'restore_root': '/var/lib/homelab-backup'}),
        ('staging-contains-password', {'staging_root': '/etc/homelab-backup'}),
        ('restore-contains-rclone', {'restore_root': '/etc/homelab-backup/rclone'}),
        ('staging-in-cache', {'staging_root': '/var/cache/homelab-backup/restic/x'}),
        ('restore-contains-lock', {'restore_root': '/run/homelab-backup'}),
        ('staging-is-root', {'staging_root': '/'}),
        ('dotdot-normalised-overlap', {'staging_root': '/srv/other/../stacks/s'}),
        ('trailing-slash', {'staging_root': '/srv/stacks/'}),
        ('prefix-not-overlap', {'staging_root': '/srv/stacks-staging'}),
        ('relative-staging', {'staging_root': 'staging'}),
        ('relative-password', {'password_file': 'restic-password'}),
        ('tilde-staging', {'staging_root': '~/staging'}),
        ('services-overlaps-state-allowed', {'services_root': '/var/lib/homelab-backup/state/x'}),
    ]
    for case_id, changes in overlaps:
        case(f'roots-{case_id}', _config_variant(**changes))
    case('lock-file-select', CONFIG_BASE_TEXT, function='config_lock_file')
    case('lock-file-select-bad-version', _config_variant(version=2),
         function='config_lock_file')
    case('lock-file-select-ignores-sections',
         _config_variant(alert={'max_lock_age': 'bad'}),
         function='config_lock_file')

    for case_id, text, prefix, env, note, function in cases:
        expected = run_cfg(text, env=env, function=function)
        if not expected['ok']:
            stderr = expected.pop('stderr')
            exit_code = expected.pop('exit_code')
            error = expected.pop('error')
            error_type = expected.pop('error_type')
            uncaught = expected.pop('uncaught', False)
            expected.update(error_expectation(error_type, error, prefix=prefix))
            expected['exit_code'] = exit_code
            if uncaught:
                expected['uncaught'] = True
                expected['cli_stderr'] = f'ERROR: {error_type}: {error}'
            expected['stderr'] = stderr
            if prefix is not None:
                expected['stderr_match'] = 'prefix'
        inputs = {'text': text, 'parsed': yaml_parse(text) if text is not None else None}
        if env:
            inputs['env'] = env
        extra = {'note': note} if note else {}
        area.add(case_id, f'homelab_backup.config.{function}', inputs, expected, **extra)
    path = CONFIG_DIR / 'config.yaml'
    if path.exists():
        path.unlink()

    # security failures of the protected read (file mode / owner / symlink)
    for case_id, mode, owner, symlink in (
            ('config-mode-0620', 0o620, 0, False),
            ('config-mode-0602', 0o602, 0, False),
            ('config-mode-0644-ok', 0o644, 0, False),
            ('config-owner-1500', 0o600, 1500, False),
            ('config-symlink', 0o600, 0, True),
    ):
        write_file(CONFIG_DIR / 'real.yaml', CONFIG_BASE_TEXT, mode)
        os.chown(CONFIG_DIR / 'real.yaml', owner, owner)
        if symlink:
            os.symlink('real.yaml', path)
        else:
            os.rename(CONFIG_DIR / 'real.yaml', path)
        expected = run_cfg_existing()
        area.add(case_id, 'homelab_backup.config.cfg',
                 {'text': CONFIG_BASE_TEXT, 'file_mode': f'{mode:04o}',
                  'file_owner': f'{owner}:{owner}', 'symlink': symlink},
                 expected)
        for name in ('config.yaml', 'real.yaml'):
            if (CONFIG_DIR / name).exists() or (CONFIG_DIR / name).is_symlink():
                (CONFIG_DIR / name).unlink()
    for case_id, mode in (('config-dir-0770', 0o770), ('config-dir-0757', 0o757),
                          ('config-dir-1777', 0o1777)):
        write_file(path, CONFIG_BASE_TEXT)
        os.chmod(CONFIG_DIR, mode)
        expected = run_cfg_existing()
        os.chmod(CONFIG_DIR, 0o700)
        area.add(case_id, 'homelab_backup.config.cfg',
                 {'text': CONFIG_BASE_TEXT, 'dir_mode': f'{mode:04o}'}, expected)
        path.unlink()
    write_area(area)


def run_cfg_existing():
    stderr = io.StringIO()
    config._TRUSTED_ROOTS_WARNING_SHOWN = False
    with contextlib.redirect_stderr(stderr):
        try:
            result = config.cfg()
        except SystemExit as err:
            lines = stderr.getvalue().splitlines()
            errors = [line for line in lines if line.startswith('ERROR: ')]
            expected = error_expectation(
                'SystemExit', errors[0].removeprefix('ERROR: ') if errors else '')
            expected['exit_code'] = err.code
            expected['stderr'] = lines
            return expected
    return {'ok': True, 'result': tag(result), 'match': 'exact',
            'stderr': stderr.getvalue().splitlines()}


# --------------------------------------------------------------------------
# manifest

SERVICES = FIXTURE_ROOT / 'services'
MANIFEST_BASE = {
    'version': 1,
    'service': 'demo',
    'schedule': {'cron': '0 3 * * *'},
    'retention': {'keep_last': 3},
    'consistency': {'mode': 'files'},
    'sources': {'paths': [{'id': 'data', 'path': '/srv/data/demo'}]},
}
DOCKER_BASE = {
    'version': 1,
    'service': 'demo',
    'schedule': {'cron': '0 3 * * *'},
    'retention': {'keep_last': 3},
    'consistency': {'mode': 'stop'},
    'sources': {
        'paths': [{'id': 'config', 'path': './config'}],
        'volumes': [{'id': 'db', 'compose_volume': 'dbdata'}],
    },
}
MANIFEST_TEXT = yaml.safe_dump(MANIFEST_BASE, sort_keys=False)


def discover(files):
    """Write files under SERVICES and run real discovery + validation."""
    reset_dir(FIXTURE_ROOT)
    reset_dir(SERVICES)
    for relative, text in files.items():
        path = SERVICES / relative
        current = SERVICES
        for part in Path(relative).parent.parts:
            current = current / part
            if not current.exists():
                current.mkdir()
                os.chown(current, 0, 0)
                os.chmod(current, 0o755)
        write_file(path, text)
    errors = []
    c = {'services_root': str(SERVICES)}

    def on_error(path, err):
        errors.append({'path': str(path), 'error_type': type(err).__name__,
                       'error': str(err)})

    loaded = manifest.manifests(c, include_disabled=True, on_error=on_error)
    results = []
    for m in loaded:
        try:
            manifest.validate_manifest(m)
        except Exception as err:  # noqa: BLE001
            results.append({'path': m['_path'], 'ok': False,
                            'error_type': type(err).__name__, 'error': str(err)})
        else:
            results.append({'path': m['_path'], 'ok': True, 'manifest': tag(m)})
    return errors, results


def gen_manifest():
    area = Area(
        'manifest',
        'backup.yaml documents: raw YAML text written under services_root '
        f'{SERVICES} (root-owned 0755 dirs, 0600 files) and loaded through '
        'manifest.manifests(c, include_disabled=True, on_error=...) followed '
        'by manifest.validate_manifest() on every loaded document. '
        'expected.load_errors are on_error calls (discovery/YAML/mapping '
        'checks); expected.validated is one entry per loaded manifest with '
        'either the full manifest (including _path/_dir/_relative_dir) or '
        'the validation error. input.parsed is the PyYAML result for the '
        'single-file cases.',
        'Every error string composed by manifest.py/schedule.py/identity.py '
        'is exact (including Python reprs such as [\'x\'] and \'name\'). '
        'Errors containing PyYAML or cronsim text are prefix: '
        'error_prefix holds the backupctl part.',
    )
    path = str(SERVICES / 'demo' / 'backup.yaml')

    def single(case_id, text, *, prefix=None, note=None, relative='demo/backup.yaml'):
        errors, results = discover({relative: text})
        expected = {'load_errors': errors, 'validated': results}
        for item in errors + [r for r in results if not r['ok']]:
            if prefix is not None:
                if not item['error'].startswith(prefix):
                    raise SystemExit(f'{case_id}: prefix mismatch {item["error"]!r}')
                item['match'] = 'prefix'
                item['error_prefix'] = prefix
            else:
                item['match'] = 'exact'
        extra = {'note': note} if note else {}
        area.add(case_id, 'homelab_backup.manifest.manifests+validate_manifest',
                 {'files': {relative: text}, 'parsed': yaml_parse(text)},
                 expected, **extra)

    def variant(case_id, mutate, base=MANIFEST_BASE, **kwargs):
        value = copy.deepcopy(base)
        mutate(value)
        single(case_id, yaml.safe_dump(value, sort_keys=False), **kwargs)

    def setter(*keys, value=None, delete=False):
        def mutate(target):
            node = target
            for key in keys[:-1]:
                node = node.setdefault(key, {}) if isinstance(node, dict) else node[key]
            if delete:
                node.pop(keys[-1], None)
            else:
                node[keys[-1]] = copy.deepcopy(value)
        return mutate

    yaml_prefix = f'{path}: invalid manifest YAML: '
    single('base-files-ok', MANIFEST_TEXT)
    single('base-docker-ok', yaml.safe_dump(DOCKER_BASE, sort_keys=False))
    # --- YAML 1.1 edge cases (raw text)
    base_lines = MANIFEST_TEXT
    edges = {
        'enabled-yes': 'enabled: yes\n', 'enabled-no': 'enabled: no\n',
        'enabled-on': 'enabled: on\n', 'enabled-off': 'enabled: off\n',
        'enabled-y': 'enabled: y\n', 'enabled-n': 'enabled: n\n',
        'enabled-True': 'enabled: True\n', 'enabled-TRUE': 'enabled: TRUE\n',
        'enabled-quoted-yes': 'enabled: "yes"\n', 'enabled-1': 'enabled: 1\n',
        'enabled-null': 'enabled: ~\n', 'enabled-empty': 'enabled:\n',
        'name-yes': 'name: yes\n', 'name-null': 'name: null\n',
        'name-spaces': 'name: My Demo App\n', 'name-double-space': 'name: My  App\n',
        'name-unicode': 'name: Démo\n', 'name-number': 'name: 123\n',
        'create-snapshot-if-unchanged-true': 'create_snapshot_if_unchanged: true\n',
        'create-snapshot-if-unchanged-junk': 'create_snapshot_if_unchanged: [1, 2]\n',
        'unknown-date-field': 'built: 2026-01-01\n',
        'unknown-on-key': 'on: x\n',
        'unknown-numeric-key': '1: x\n',
    }
    for case_id, extra in edges.items():
        single(f'yaml-{case_id}', base_lines + extra)
    replacements = {
        'version-01': ('version: 1', 'version: 01'),
        'version-0x1': ('version: 1', 'version: 0x1'),
        'version-0o1': ('version: 1', 'version: 0o1'),
        'version-1.0': ('version: 1', 'version: 1.0'),
        'version-quoted': ('version: 1', "version: '1'"),
        'version-true': ('version: 1', 'version: true'),
        'version-sexagesimal': ('version: 1', 'version: 0:1'),
        'version-plus': ('version: 1', 'version: +1'),
        'keep-last-010': ('keep_last: 3', 'keep_last: 010'),
        'keep-last-08': ('keep_last: 3', 'keep_last: 08'),
        'keep-last-0o10': ('keep_last: 3', 'keep_last: 0o10'),
        'keep-last-0x1F': ('keep_last: 3', 'keep_last: 0x1F'),
        'keep-last-0b11': ('keep_last: 3', 'keep_last: 0b11'),
        'keep-last-1_000': ('keep_last: 3', 'keep_last: 1_000'),
        'keep-last-1:30': ('keep_last: 3', 'keep_last: 1:30'),
        'keep-last-quoted': ('keep_last: 3', "keep_last: '3'"),
        'keep-last-float': ('keep_last: 3', 'keep_last: 3.0'),
        'keep-last-exp': ('keep_last: 3', 'keep_last: 1e3'),
        'keep-last-null': ('keep_last: 3', 'keep_last: ~'),
        'keep-last-true': ('keep_last: 3', 'keep_last: true'),
        'keep-last-negative': ('keep_last: 3', 'keep_last: -1'),
        'keep-last-zero': ('keep_last: 3', 'keep_last: 0'),
        'keep-last-inf': ('keep_last: 3', 'keep_last: .inf'),
        'keep-last-nan': ('keep_last: 3', 'keep_last: .nan'),
        'cron-unquoted': ("cron: 0 3 * * *", 'cron: 0 3 * * *'),
        'cron-int': ("cron: 0 3 * * *", 'cron: 5'),
        'service-int': ('service: demo', 'service: 123'),
        'service-yes': ('service: demo', 'service: yes'),
        'service-null': ('service: demo', 'service: null'),
        'service-quoted-int': ('service: demo', "service: '123'"),
        'service-float-like': ('service: demo', 'service: 1.5'),
        'service-date': ('service: demo', 'service: 2026-01-01'),
        'path-tilde': ('path: /srv/data/demo', 'path: ~'),
        'mode-quoted': ('mode: files', "mode: 'files'"),
        'mode-off': ('mode: files', 'mode: off'),
    }
    for case_id, (old, new) in replacements.items():
        if old not in base_lines:
            raise SystemExit(f'replacement {case_id}: {old!r} not in base')
        single(f'yaml-{case_id}', base_lines.replace(old, new, 1))
    single('yaml-duplicate-key-last-wins', base_lines + 'service: other\n',
           note='PyYAML keeps the last duplicate key')
    single('yaml-duplicate-nested-key',
           base_lines.replace('keep_last: 3', 'keep_last: 3\n  keep_last: 5'))
    single('yaml-empty-document', '')
    single('yaml-comments-only', '# just a comment\n')
    single('yaml-explicit-null', '~\n')
    single('yaml-document-markers', '---\n' + base_lines + '...\n')
    single('yaml-multi-document', base_lines + '---\nversion: 1\n', prefix=yaml_prefix)
    single('yaml-tab-indent', base_lines.replace('  cron', '\tcron'), prefix=yaml_prefix)
    single('yaml-unclosed-flow', 'version: 1\nservice: [demo\n', prefix=yaml_prefix)
    single('yaml-list-document', '- 1\n- 2\n')
    single('yaml-scalar-document', 'demo\n')
    single('yaml-anchor-alias', (
        'version: 1\nservice: demo\nschedule: &s {cron: "0 3 * * *"}\n'
        'retention: {keep_last: 3}\nconsistency: {mode: files}\n'
        'sources:\n  paths:\n    - &p {id: a, path: /srv/a}\n'
        '    - {<<: *p, id: b, path: /srv/b}\n'
    ))
    single('yaml-merge-top-level', (
        'version: 1\nservice: demo\n'
        '<<: {schedule: {cron: "0 3 * * *"}, retention: {keep_last: 1}}\n'
        'consistency: {mode: files}\n'
    ))
    single('yaml-merge-list', (
        'version: 1\nservice: demo\n'
        '<<: [{retention: {keep_last: 1}}, {retention: {keep_last: 9}, schedule: {cron: "0 3 * * *"}}]\n'
        'consistency: {mode: files}\n'
    ), note='with a list of merge mappings the first one wins for a key')
    single('yaml-alias-unknown-anchor', 'version: *nope\n', prefix=yaml_prefix)
    single('yaml-binary-tag', base_lines + 'blob: !!binary aGVsbG8=\n')
    single('yaml-python-tag-rejected', base_lines + 'x: !!python/object:os.system {}\n',
           prefix=yaml_prefix)
    single('yaml-bom', '﻿' + base_lines)
    single('yaml-crlf', base_lines.replace('\n', '\r\n'))
    single('yaml-flow-style', (
        '{version: 1, service: demo, schedule: {cron: "0 3 * * *"}, '
        'retention: {keep_last: 3}, consistency: {mode: files}}\n'))
    single('yaml-block-scalar-script', (
        base_lines + 'actions:\n  backup:\n    before:\n'
        '      - name: dump\n        run_as: root\n        script: |\n'
        '          echo one\n          echo two\n'))
    single('yaml-run-as-sexagesimal', (
        base_lines + 'actions:\n  backup:\n    before:\n'
        '      - {name: a, run_as: 1000:1000, command: [/bin/true]}\n'),
        note='unquoted 1000:1000 is a base-60 integer in YAML 1.1')
    single('yaml-run-as-quoted', (
        base_lines + 'actions:\n  backup:\n    before:\n'
        '      - {name: a, run_as: "1000:1000", command: [/bin/true]}\n'))
    single('yaml-timeout-octal', yaml.safe_dump(
        {**MANIFEST_BASE, 'consistency': {'mode': 'hooks'}}, sort_keys=False
    ).replace('mode: hooks', 'mode: hooks\n  timeout: 010'))

    # --- schema branches (dict mutations dumped with safe_dump)
    S = setter
    branch = [
        ('unknown-fields', S('zzz', value=1)),
        ('version-missing', S('version', delete=True)),
        ('version-2', S('version', value=2)),
        ('service-missing', S('service', delete=True)),
        ('service-empty', S('service', value='')),
        ('service-bad-chars', S('service', value='de mo')),
        ('service-leading-dot', S('service', value='.demo')),
        ('service-slash', S('service', value='a/b')),
        ('service-dots-ok', S('service', value='a.b-c_d')),
        ('name-bad', S('name', value=' x')),
        ('name-trailing-space', S('name', value='x ')),
        ('name-ok', S('name', value='Demo App 2')),
        ('enabled-string', S('enabled', value='true')),
        ('enabled-false-ok', S('enabled', value=False)),
        ('consistency-list', S('consistency', value=['files'])),
        ('consistency-null', S('consistency', value=None)),
        ('consistency-unknown', S('consistency', 'zz', value=1)),
        ('consistency-mode-none', S('consistency', 'mode', value='none')),
        ('consistency-mode-upper', S('consistency', 'mode', value='FILES')),
        ('consistency-timeout-zero', S('consistency', 'timeout', value=0)),
        ('consistency-timeout-bool', S('consistency', 'timeout', value=True)),
        ('consistency-timeout-float', S('consistency', 'timeout', value=1.5)),
        ('consistency-timeout-string', S('consistency', 'timeout', value='10')),
        ('consistency-before-in-files', S('consistency', 'before', value=['true'])),
        ('consistency-before-empty-list-files-ok', S('consistency', 'before', value=[])),
        ('consistency-before-not-list', S('consistency', 'before', value='x')),
        ('consistency-before-empty-string', S('consistency', 'before', value=[''])),
        ('schedule-missing', S('schedule', delete=True)),
        ('schedule-list', S('schedule', value=['0 3 * * *'])),
        ('schedule-unknown', S('schedule', 'every', value='1d')),
        ('schedule-interval-unknown', S('schedule', 'interval', value='1d')),
        ('schedule-enabled-string', S('schedule', 'enabled', value='no')),
        ('schedule-disabled-no-cron-ok', lambda v: v.update(schedule={'enabled': False})),
        ('schedule-disabled-bad-cron-ok', lambda v: v.update(schedule={'enabled': False, 'cron': 'x'})),
        ('schedule-cron-missing', S('schedule', 'cron', delete=True)),
        ('schedule-cron-empty', S('schedule', 'cron', value='')),
        ('schedule-cron-4-fields', S('schedule', 'cron', value='0 3 * *')),
        ('schedule-cron-6-fields', S('schedule', 'cron', value='0 0 3 * * *')),
        ('schedule-cron-macro', S('schedule', 'cron', value='@daily')),
        ('schedule-cron-never', S('schedule', 'cron', value='0 0 30 2 *')),
        ('schedule-cron-feb-29-ok', S('schedule', 'cron', value='0 0 29 2 *')),
        ('schedule-cron-bad-value', S('schedule', 'cron', value='61 * * * *')),
        ('schedule-retry-after-ok', S('schedule', 'retry_after', value='2h')),
        ('schedule-retry-after-bad', S('schedule', 'retry_after', value='2 hours')),
        ('schedule-retry-after-zero', S('schedule', 'retry_after', value='0m')),
        ('schedule-retry-after-int', S('schedule', 'retry_after', value=30)),
        ('schedule-retry-after-null', S('schedule', 'retry_after', value=None)),
        ('schedule-max-lateness-ok', S('schedule', 'max_lateness', value='3h')),
        ('schedule-max-lateness-null-ok', S('schedule', 'max_lateness', value=None)),
        ('schedule-max-lateness-bad', S('schedule', 'max_lateness', value='3x')),
        ('retention-missing', S('retention', delete=True)),
        ('retention-empty', S('retention', value={})),
        ('retention-list', S('retention', value=[1])),
        ('retention-unknown', S('retention', 'keep_forever', value=1)),
        ('retention-keep-within-unsupported', S('retention', 'keep_within', value='1d')),
        ('retention-all-zero', S('retention', 'keep_last', value=0)),
        ('retention-bool', S('retention', 'keep_last', value=True)),
        ('retention-negative', S('retention', 'keep_daily', value=-1)),
        ('retention-multi-ok', lambda v: v.update(retention={
            'keep_yearly': 1, 'keep_last': 0, 'keep_hourly': 2})),
        ('actions-list', S('actions', value=[])),
        ('actions-null-ok', S('actions', value=None)),
        ('actions-empty-mapping-ok', S('actions', value={})),
        ('actions-mixed', S('actions', value={'backup': {}, 'before': []})),
        ('actions-unknown-nested', S('actions', value={'backup': {}, 'deploy': {}})),
        ('actions-unknown-legacy', S('actions', value={'before': [], 'after': []})),
        ('actions-operation-not-mapping', S('actions', value={'backup': []})),
        ('actions-operation-null', S('actions', value={'backup': None})),
        ('actions-phase-unknown', S('actions', value={'backup': {'during': []}})),
        ('actions-phase-not-list', S('actions', value={'backup': {'before': {}}})),
        ('actions-legacy-phase-not-list', S('actions', value={'before': 'x'})),
        ('action-not-mapping', S('actions', value={'backup': {'before': ['x']}})),
        ('action-unknown-field', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'command': ['/bin/true'], 'env': {}}]}})),
        ('action-name-missing', S('actions', value={'backup': {'before': [
            {'run_as': 'root', 'command': ['/bin/true']}]}})),
        ('action-name-number', S('actions', value={'backup': {'before': [
            {'name': 5, 'run_as': 'root', 'command': ['/bin/true']}]}})),
        ('action-duplicate-name', S('actions', value={'backup': {
            'before': [{'name': 'a', 'run_as': 'root', 'command': ['/bin/true']}],
            'after': [{'name': 'a', 'run_as': 'root', 'command': ['/bin/true']}]}})),
        ('action-duplicate-across-operations', S('actions', value={
            'backup': {'before': [{'name': 'a', 'run_as': 'root', 'command': ['/bin/true']}]},
            'restore': {'after': [{'name': 'a', 'run_as': 'root', 'command': ['/bin/true']}]}})),
        ('action-run-as-missing', S('actions', value={'backup': {'before': [
            {'name': 'a', 'command': ['/bin/true']}]}})),
        ('action-run-as-uppercase', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'Root', 'command': ['/bin/true']}]}})),
        ('action-run-as-numeric-ok', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': '1000:1000', 'command': ['/bin/true']}]}})),
        ('action-run-as-numeric-too-big', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': '4294967295:0', 'command': ['/bin/true']}]}})),
        ('action-run-as-max-ok', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': '4294967294:4294967294', 'command': ['/bin/true']}]}})),
        ('action-run-as-int', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 0, 'command': ['/bin/true']}]}})),
        ('action-run-as-unknown-user-ok', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'nosuchuser', 'command': ['/bin/true']}]}}),),
        ('action-both-command-script', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'command': ['/bin/true'], 'script': 'true'}]}})),
        ('action-neither', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root'}]}})),
        ('action-command-string', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'command': '/bin/true'}]}})),
        ('action-command-empty', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'command': []}]}})),
        ('action-command-empty-item', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'command': ['/bin/true', '']}]}})),
        ('action-script-empty', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': ''}]}})),
        ('action-script-null', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': None}]}})),
        ('action-timeout-zero', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'timeout': 0}]}})),
        ('action-timeout-string', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'timeout': '30'}]}})),
        ('action-required-string', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'required': 'no'}]}})),
        ('action-skip-ok-string', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'skip_if_not_running': 'db'}]}})),
        ('action-skip-ok-list', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'skip_if_not_running': ['db', 'web.1']}]}})),
        ('action-skip-empty-list', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'skip_if_not_running': []}]}})),
        ('action-skip-bad-name', S('actions', value={'backup': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'skip_if_not_running': ['-db']}]}})),
        ('action-skip-restore', S('actions', value={'restore': {'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true', 'skip_if_not_running': 'db'}]}})),
        ('action-legacy-ok', S('actions', value={'before': [
            {'name': 'a', 'run_as': 'root', 'script': 'true'}]})),
        ('action-legacy-after-unsupported', S('actions', value={'after': [
            {'name': 'a', 'run_as': 'root', 'script': 'true'}]})),
        ('action-legacy-error-field-path', S('actions', value={'before': [
            {'name': 'a', 'run_as': 'root'}]})),
        ('sources-list', S('sources', value=[])),
        ('sources-null-ok', S('sources', value=None)),
        ('sources-unknown', S('sources', 'files', value=[])),
        ('sources-paths-not-list', S('sources', 'paths', value={})),
        ('source-not-mapping', S('sources', 'paths', value=['x'])),
        ('source-unknown-field', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'mode': 1}])),
        ('source-id-missing', S('sources', 'paths', value=[{'path': '/a'}])),
        ('source-id-bad', S('sources', 'paths', value=[{'id': 'a/b', 'path': '/a'}])),
        ('source-id-number', S('sources', 'paths', value=[{'id': 5, 'path': '/a'}])),
        ('source-id-duplicate', S('sources', 'paths', value=[
            {'id': 'a', 'path': '/a'}, {'id': 'a', 'path': '/b'}])),
        ('source-exclude-not-list', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'exclude': '*.log'}])),
        ('source-exclude-empty-string-ok', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'exclude': ['']}])),
        ('source-include-empty', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'include': []}])),
        ('source-include-empty-item', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'include': ['']}])),
        ('source-required-string', S('sources', 'paths', value=[{'id': 'a', 'path': '/a', 'required': 'yes'}])),
        ('source-path-missing', S('sources', 'paths', value=[{'id': 'a'}])),
        ('source-path-empty', S('sources', 'paths', value=[{'id': 'a', 'path': ''}])),
        ('source-path-overlap', S('sources', 'paths', value=[
            {'id': 'a', 'path': '/srv/a'}, {'id': 'b', 'path': '/srv/a/b'}])),
        ('source-path-same', S('sources', 'paths', value=[
            {'id': 'a', 'path': '/srv/a'}, {'id': 'b', 'path': '/srv/x/../a'}])),
        ('source-path-relative-ok', S('sources', 'paths', value=[{'id': 'a', 'path': 'data'}])),
        ('source-path-covers-manifest', S('sources', 'paths', value=[{'id': 'a', 'path': '.'}])),
        ('source-path-is-manifest', S('sources', 'paths', value=[{'id': 'a', 'path': 'backup.yaml'}])),
        ('source-path-root', S('sources', 'paths', value=[{'id': 'a', 'path': '/'}])),
        ('volumes-in-files-mode', S('sources', 'volumes', value=[{'id': 'v', 'name': 'x'}])),
        ('volumes-empty-in-files-mode-ok', S('sources', 'volumes', value=[])),
        ('compose-in-files-mode', S('compose', value={'files': ['compose.yaml']})),
    ]
    for case_id, mutate in branch:
        variant(f'files-{case_id}', mutate)
    docker_branch = [
        ('ok', lambda v: None),
        ('compose-not-mapping', S('compose', value='compose.yaml')),
        ('compose-null-ok', S('compose', value=None)),
        ('compose-unknown', S('compose', 'project', value='x')),
        ('compose-files-empty', S('compose', 'files', value=[])),
        ('compose-files-string', S('compose', 'files', value='compose.yaml')),
        ('compose-env-file-empty', S('compose', 'env_file', value='')),
        ('compose-env-file-ok', S('compose', 'env_file', value='.env')),
        ('source-covers-compose', S('sources', 'paths', value=[{'id': 'c', 'path': '.'}])),
        ('source-is-compose-ok', S('sources', 'paths', value=[{'id': 'c', 'path': 'compose.yaml'}])),
        ('source-covers-env-file', lambda v: v.update(
            compose={'env_file': 'env/.env'},
            sources={'paths': [{'id': 'e', 'path': 'env'}]})),
        ('source-is-env-file-ok', lambda v: v.update(
            compose={'env_file': '.env'},
            sources={'paths': [{'id': 'e', 'path': '.env'}]})),
        ('volume-both-name-and-compose', S('sources', 'volumes', value=[
            {'id': 'v', 'name': 'x', 'compose_volume': 'y'}])),
        ('volume-neither', S('sources', 'volumes', value=[{'id': 'v'}])),
        ('volume-empty-name', S('sources', 'volumes', value=[{'id': 'v', 'name': ''}])),
        ('volume-name-number', S('sources', 'volumes', value=[{'id': 'v', 'name': 5}])),
        ('volume-compose-number', S('sources', 'volumes', value=[{'id': 'v', 'compose_volume': 5}])),
        ('volume-name-path', S('sources', 'volumes', value=[{'id': 'v', 'name': '/var/lib/x'}])),
        ('volume-name-mount-syntax', S('sources', 'volumes', value=[{'id': 'v', 'name': 'a,b=c'}])),
        ('volume-duplicate', S('sources', 'volumes', value=[
            {'id': 'v', 'name': 'x'}, {'id': 'w', 'name': 'x'}])),
        ('volume-name-and-compose-same-target-ok', S('sources', 'volumes', value=[
            {'id': 'v', 'name': 'x'}, {'id': 'w', 'compose_volume': 'x'}])),
        ('volume-include-unsupported', S('sources', 'volumes', value=[
            {'id': 'v', 'name': 'x', 'include': ['a']}])),
        ('volume-id-collides-with-path', S('sources', 'volumes', value=[{'id': 'config', 'name': 'x'}])),
        ('hooks-mode-hooks-ok', lambda v: v.update(
            consistency={'mode': 'hooks', 'before': ['echo a'], 'after': ['echo b']})),
        ('hooks-in-stop-mode', S('consistency', 'before', value=['echo'])),
        ('nested-actions-with-hooks', lambda v: v.update(
            consistency={'mode': 'hooks', 'before': ['echo a']},
            actions={'backup': {}})),
        ('legacy-actions-with-hooks-ok', lambda v: v.update(
            consistency={'mode': 'hooks', 'before': ['echo a']},
            actions={'before': [{'name': 'a', 'run_as': 'root', 'script': 'true'}]})),
        ('mode-snapshot-ok', S('consistency', 'mode', value='snapshot')),
        ('mode-live-ok', S('consistency', 'mode', value='live')),
        ('mode-external-ok', S('consistency', 'mode', value='external')),
        ('mode-default-stop', S('consistency', delete=True)),
        ('precedence-consistency-before-compose', lambda v: v.update(
            consistency={'mode': 'bogus'}, compose={'files': []})),
    ]
    for case_id, mutate in docker_branch:
        variant(f'docker-{case_id}', mutate, base=DOCKER_BASE)

    # --- discovery
    def multi(case_id, files, note=None):
        errors, results = discover(files)
        for item in errors + [r for r in results if not r['ok']]:
            item['match'] = 'exact'
        extra = {'note': note} if note else {}
        area.add(case_id, 'homelab_backup.manifest.manifests+validate_manifest',
                 {'files': files}, {'load_errors': errors, 'validated': results},
                 **extra)

    other = MANIFEST_TEXT.replace('service: demo', 'service: other')
    multi('discovery-two-services', {'demo/backup.yaml': MANIFEST_TEXT,
                                     'other/backup.yaml': other})
    multi('discovery-sorted-paths', {'b/backup.yaml': other,
                                     'a/backup.yaml': MANIFEST_TEXT})
    multi('discovery-nested-directory', {'group/demo/backup.yaml': MANIFEST_TEXT})
    multi('discovery-duplicate-service', {'one/backup.yaml': MANIFEST_TEXT,
                                          'two/backup.yaml': MANIFEST_TEXT})
    multi('discovery-duplicate-and-valid', {
        'one/backup.yaml': MANIFEST_TEXT, 'two/backup.yaml': MANIFEST_TEXT,
        'three/backup.yaml': other})
    multi('discovery-bad-directory-name', {'bad dir/backup.yaml': MANIFEST_TEXT,
                                           'other/backup.yaml': other})
    multi('discovery-leading-dash-directory', {'-x/backup.yaml': MANIFEST_TEXT})
    multi('discovery-service-differs-from-directory', {'folder/backup.yaml': MANIFEST_TEXT})
    multi('discovery-root-manifest', {'backup.yaml': MANIFEST_TEXT},
          note='a backup.yaml directly in services_root has relative dir "."')
    multi('discovery-disabled-included', {
        'demo/backup.yaml': MANIFEST_TEXT + 'enabled: false\n'})
    multi('discovery-enabled-string', {'demo/backup.yaml': MANIFEST_TEXT + 'enabled: "no"\n'})
    multi('discovery-other-filenames-ignored', {
        'demo/backup.yml': MANIFEST_TEXT, 'demo/Backup.yaml': MANIFEST_TEXT})

    # discovery security: group-writable directory and symlinked manifest
    errors_extra = []
    reset_dir(FIXTURE_ROOT)
    reset_dir(SERVICES)
    write_file(SERVICES / 'demo' / 'backup.yaml', MANIFEST_TEXT)
    os.chmod(SERVICES / 'demo', 0o775)
    write_file(SERVICES / 'link' / 'real.yaml', other)
    os.chmod(SERVICES / 'link', 0o755)
    os.symlink('real.yaml', SERVICES / 'link' / 'backup.yaml')
    errors_extra = []
    loaded = manifest.manifests(
        {'services_root': str(SERVICES)}, include_disabled=True,
        on_error=lambda p, e: errors_extra.append(
            {'path': str(p), 'error_type': type(e).__name__, 'error': str(e),
             'suggested_command': list(getattr(e, 'suggested_command', None) or []) or None,
             'suggested_action': getattr(e, 'suggested_action', None),
             'match': 'exact'}),
    )
    area.add('discovery-unsafe-directory-and-symlink',
             'homelab_backup.manifest.manifests',
             {'files': {'demo/backup.yaml': MANIFEST_TEXT, 'link/real.yaml': other},
              'modes': {'demo': '0775', 'link': '0755'},
              'symlinks': {'link/backup.yaml': 'real.yaml'}},
             {'load_errors': errors_extra, 'loaded': [m['_path'] for m in loaded]})

    # manifest() / find_manifest()
    discover({'demo/backup.yaml': MANIFEST_TEXT,
              'off/backup.yaml': MANIFEST_TEXT.replace('service: demo', 'service: off')
              + 'enabled: false\n',
              'd1/backup.yaml': MANIFEST_TEXT.replace('service: demo', 'service: dup'),
              'd2/backup.yaml': MANIFEST_TEXT.replace('service: demo', 'service: dup')})
    c = {'services_root': str(SERVICES)}
    for name in ('demo', 'off', 'dup', 'missing', 'bad name', ''):
        area.call(f'manifest-lookup-{name or "empty"}', 'homelab_backup.manifest.manifest',
                  {'name': name, 'files': ['demo', 'off (disabled)', 'd1+d2 (service dup)']},
                  lambda name=name: manifest.manifest(c, name)['_path'])
        area.call(f'find-manifest-include-disabled-{name or "empty"}',
                  'homelab_backup.manifest.find_manifest',
                  {'name': name, 'include_disabled': True},
                  lambda name=name: (lambda m: m and m['_path'])(
                      manifest.find_manifest(c, name, include_disabled=True)))
    shutil.rmtree(FIXTURE_ROOT)
    write_area(area)


# --------------------------------------------------------------------------
# schedule

ZONES = ('UTC', 'Asia/Taipei', 'America/New_York', 'Europe/Berlin',
         'Australia/Lord_Howe', 'America/Sao_Paulo')


def transitions(zone, year):
    tz = ZoneInfo(zone)
    found = []
    start = dt.datetime(year, 1, 1, tzinfo=UTC)
    previous = start.astimezone(tz).utcoffset()
    moment = start
    while moment.year == year:
        nxt = moment + dt.timedelta(minutes=30)
        offset = nxt.astimezone(tz).utcoffset()
        if offset != previous:
            # refine to the minute
            low = moment
            while (nxt - low) > dt.timedelta(minutes=1):
                mid = low + (nxt - low) / 2
                mid = mid.replace(second=0, microsecond=0)
                if mid.astimezone(tz).utcoffset() == previous:
                    low = mid
                else:
                    nxt = mid
            found.append(nxt)
            previous = offset
        moment = moment + dt.timedelta(minutes=30)
    return found


def gen_schedule():
    area = Area(
        'schedule',
        'durations, cron parsing, cron previous/next occurrence (cronsim '
        'semantics incl. DST), due/retry/lateness decisions and staleness '
        'thresholds. Every instant is an aware datetime tagged with its UTC '
        'instant and IANA zone; construct it as UTC instant converted to the '
        'zone (this fixes the PEP 495 fold). Results are compared as '
        'instants AND zone (the local field shows the wall time/offset).',
        'parse_duration/parse_cron/validate_schedule messages are exact; '
        'parse_cron errors embed cronsim text, so they are prefix '
        '("<field> is invalid or never matches a real calendar date: ").',
    )
    for value in ('30m', '6h', '1d', '2w', '1m', ' 30m ', '30M', '1D', '01h',
                  '0m', '00h', '1.5h', '30', 'm', '30s', '1y', '10 m', '',
                  '-1h', '+1h', '999999999w', '\t2h\n', '1h30m', '١h'):
        area.call(f'duration-{value!r}', 'homelab_backup.schedule.parse_duration',
                  {'value': value, 'field': 'f'},
                  lambda value=value: schedule.parse_duration(value, 'f'))
    for value in (30, None, True, 1.5, ['1h']):
        area.call(f'duration-type-{type(value).__name__}-{value!r}',
                  'homelab_backup.schedule.parse_duration',
                  {'value': tag(value), 'field': 'f'},
                  lambda value=value: schedule.parse_duration(value, 'f'))
    cron_prefix = 'schedule.cron is invalid or never matches a real calendar date: '
    expressions = [
        '* * * * *', '*/15 * * * *', '0 */6 * * *', '5/10 * * * *', '0 0 * * mon',
        '0 0 * * MON-FRI', '0 0 * * fri-sun', '0 0 * * Fri-Sun', '0 0 * * sat-sun',
        '0 0 * * 5-7', '0 0 * * 7', '0 0 * * 0', '0 0 * * 0-6', '0 0 * * 1-7',
        '0 0 * * sun', '0 0 * * sun,mon', '0 0 * * fri-sun/2', '0 0 * * 6-sun',
        '0 0 * jan *', '0 0 1 JAN-MAR *', '0 0 1 */3 *', '0 0 29 2 *',
        '0 0 30 2 *', '0 0 31 4 *', '0 0 31 * *', '0 0 31 2,4 *', '0 0 L * *',
        '0 0 15W * *', '0 0 * * 5L', '0 0 * * 5#2', '0 0 * * mon#1',
        '0 0 1 * mon', '0 0 */1 * mon', '0 0 * * *', '0 0 1-31 * *',
        '0 3 * * *', '60 * * * *', '* 24 * * *', '* * 0 * *', '* * * 13 *',
        '* * * * 8', '0 0 * * mon-sun', '0 0 * * sun-mon', '5-1 * * * *',
        '@daily', '@hourly', '0 0 * *', '0 0 * * * *', '', '   ',
        'a b c d e', '0,15,30,45 * * * *', '0-59/20 * * * *', '*/0 * * * *',
        '1-5/2 2-4 * * *', '0 0 ? * *', '0 0 * * ?', 'H * * * *',
        '0 0 1,15 * 3', '0 12 * * 1-5', '0 0 1 1 *', '0 0 29 2 1',
        '0  3  *  *  *', '0\t3 * * *', '0 0 * * SUN-SAT', '0 0 * * thu-sun',
        '0 0 * * -sun', '0 0 * * 1-sun', '0 0 * * mon-sun,tue',
    ]
    for expression in expressions:
        area.call(f'parse-cron-{expression!r}', 'homelab_backup.schedule.parse_cron',
                  {'expression': expression, 'field': 'schedule.cron'},
                  lambda e=expression: schedule.parse_cron(e), prefix=cron_prefix)
    for value in (None, 5, ['* * * * *']):
        area.call(f'parse-cron-type-{type(value).__name__}', 'homelab_backup.schedule.parse_cron',
                  {'expression': tag(value), 'field': 'schedule.cron'},
                  lambda e=value: schedule.parse_cron(e))
    for expression in ('0 0 30 2 *', '0 0 31 4 *', '0 0 31 2,4 *', '0 0 29 2 *',
                       '* * * * *', '0 0 31 * *', '0 0 30 2 mon'):
        try:
            spec = schedule.parse_cron(expression)
        except ValueError:
            continue
        area.call(f'has-occurrence-{expression!r}',
                  'homelab_backup.schedule.cron_has_occurrence',
                  {'spec': spec}, lambda s=spec: schedule.cron_has_occurrence(s))

    # cron previous / next
    def occurrences(group, expression, zone, moment_utc, note=None):
        spec = schedule.parse_cron(expression)
        now = moment_utc.astimezone(ZoneInfo(zone)) if zone != 'UTC' \
            else moment_utc.astimezone(UTC)
        for function, fn in (('cron_previous', schedule.cron_previous),
                             ('cron_next', schedule.cron_next)):
            case_id = f'{function}-{group}-{expression}-{zone}-{moment_utc.isoformat()}'
            extra = {'note': note} if note else {}
            area.call(case_id, f'homelab_backup.schedule.{function}',
                      {'spec': spec, 'now': instant(now)},
                      lambda fn=fn, now=now: fn(spec, now), **extra)

    dst_expressions = ('* * * * *', '*/15 * * * *', '30 2 * * *', '0 2 * * *',
                       '30 1 * * *', '0 3 * * *', '15 2,3 * * *', '0 0 * * 0',
                       '0 * * * *', '45 1 * * *')
    offsets = (-90, -61, -60, -59, -30, -1, 0, 1, 30, 59, 60, 61, 90, 150)
    for zone in ZONES[2:]:
        for transition in transitions(zone, 2026):
            for expression in dst_expressions:
                for minutes in offsets:
                    moment = transition + dt.timedelta(minutes=minutes, seconds=17)
                    occurrences('dst', expression, zone, moment)
    calendar_expressions = (
        '0 0 29 2 *', '0 0 31 * *', '0 0 L * *', '0 0 1 * mon', '0 0 */1 * mon',
        '0 0 13 * 5', '0 12 * * 1-5', '0 0 * * fri-sun', '0 0 1 1 *',
        '30 23 28-31 * *', '0 0 15W * *', '0 0 * * 5L', '0 0 * * 5#2',
        '0 0 1,15 * 3', '0 0 29 2 1', '0 0 31 2,4,6 *',
    )
    calendar_instants = (
        dt.datetime(2027, 2, 28, 23, 59, 30, tzinfo=UTC),
        dt.datetime(2027, 3, 1, 0, 0, tzinfo=UTC),
        dt.datetime(2028, 2, 28, 12, 0, tzinfo=UTC),
        dt.datetime(2028, 2, 29, 0, 0, 59, tzinfo=UTC),
        dt.datetime(2028, 3, 1, 0, 0, tzinfo=UTC),
        dt.datetime(2026, 12, 31, 23, 30, tzinfo=UTC),
        dt.datetime(2026, 4, 30, 23, 59, tzinfo=UTC),
        dt.datetime(2026, 7, 13, 12, 7, tzinfo=UTC),
    )
    for zone in ('UTC', 'Asia/Taipei', 'America/New_York'):
        for expression in calendar_expressions:
            try:
                schedule.parse_cron(expression)
            except ValueError:
                continue
            for moment in calendar_instants:
                occurrences('calendar', expression, zone, moment)
    # search window boundary (5 years of 366 days)
    for expression, moment in (
            ('0 0 29 2 *', dt.datetime(2029, 3, 1, tzinfo=UTC)),
            ('0 0 29 2 1', dt.datetime(2026, 7, 1, tzinfo=UTC)),
            ('0 0 31 12 *', dt.datetime(2026, 7, 1, tzinfo=UTC)),
    ):
        occurrences('window', expression, 'UTC', moment)
    # small search windows
    spec = schedule.parse_cron('0 0 1 1 *')
    now = dt.datetime(2026, 7, 1, tzinfo=UTC)
    for minutes in (60, 60 * 24 * 200, 60 * 24 * 182):
        for function, fn in (('cron_previous', schedule.cron_previous),
                             ('cron_next', schedule.cron_next)):
            area.call(f'{function}-search-{minutes}', f'homelab_backup.schedule.{function}',
                      {'spec': spec, 'now': instant(now), 'search_minutes': minutes},
                      lambda fn=fn, m=minutes: fn(spec, now, search_minutes=m))

    # validate_schedule
    for case_id, sched in (
            ('ok', {'cron': '0 3 * * *'}), ('not-mapping', '0 3 * * *'),
            ('unknown', {'cron': '0 3 * * *', 'interval': '1d', 'at': 'x'}),
            ('enabled-string', {'cron': '0 3 * * *', 'enabled': 'yes'}),
            ('disabled', {'enabled': False}), ('cron-missing', {}),
            ('cron-never', {'cron': '0 0 30 2 *'}),
            ('cron-bad', {'cron': 'x'}), ('retry-bad', {'cron': '* * * * *', 'retry_after': 'x'}),
            ('lateness-bad', {'cron': '* * * * *', 'max_lateness': 0}),
            ('lateness-null', {'cron': '* * * * *', 'max_lateness': None}),
    ):
        m = {'_path': '/srv/stacks/demo/backup.yaml', 'schedule': sched}
        area.call(f'validate-schedule-{case_id}', 'homelab_backup.schedule.validate_schedule',
                  {'manifest': tag(m)}, lambda m=m: schedule.validate_schedule(m),
                  prefix='/srv/stacks/demo/backup.yaml: schedule.cron is invalid '
                         'or never matches a real calendar date: '
                  if case_id == 'cron-bad' else None)
    area.call('validate-schedule-no-path', 'homelab_backup.schedule.validate_schedule',
              {'manifest': {'schedule': None}},
              lambda: schedule.validate_schedule({'schedule': None}))

    # due_status
    taipei = ZoneInfo('Asia/Taipei')
    base_now = dt.datetime(2026, 7, 14, 12, 7, 30, 123456, tzinfo=taipei)

    def iso(delta_minutes, tz=taipei, base=base_now):
        return (base + dt.timedelta(minutes=delta_minutes)).astimezone(tz).isoformat()

    due_cases = [
        ('never-run', {'cron': '0 3 * * *'}, {}),
        ('success-after-occurrence', {'cron': '0 3 * * *'},
         {'last_result': 'success', 'last_success_at': iso(-60)}),
        ('success-before-occurrence', {'cron': '0 3 * * *'},
         {'last_result': 'success', 'last_success_at': iso(-60 * 24)}),
        ('success-exactly-at-occurrence', {'cron': '0 12 * * *'},
         {'last_result': 'success', 'last_success_at': '2026-07-14T12:00:00+08:00'}),
        ('success-utc-offset', {'cron': '0 12 * * *'},
         {'last_result': 'success', 'last_success_at': '2026-07-14T04:00:00+00:00'}),
        ('success-z-suffix', {'cron': '0 12 * * *'},
         {'last_result': 'success', 'last_success_at': '2026-07-14T04:00:00Z'}),
        ('failed-retry-pending', {'cron': '0 3 * * *'},
         {'last_result': 'failed', 'last_attempt_at': iso(-10)}),
        ('failed-retry-elapsed', {'cron': '0 3 * * *'},
         {'last_result': 'failed', 'last_attempt_at': iso(-31)}),
        ('failed-retry-custom', {'cron': '0 3 * * *', 'retry_after': '2h'},
         {'last_result': 'failed', 'last_attempt_at': iso(-90)}),
        ('failed-retry-exact-boundary', {'cron': '0 3 * * *'},
         {'last_result': 'failed', 'last_attempt_at': iso(-30)}),
        ('failed-retry-pending-but-success-fresh', {'cron': '0 3 * * *'},
         {'last_result': 'failed', 'last_attempt_at': iso(-5),
          'last_success_at': iso(-120)}),
        ('failed-no-attempt-time', {'cron': '0 3 * * *'}, {'last_result': 'failed'}),
        ('running-current-occurrence', {'cron': '0 3 * * *'},
         {'last_result': 'running', 'last_attempt_at': iso(-60)}),
        ('running-previous-occurrence', {'cron': '0 3 * * *'},
         {'last_result': 'running', 'last_attempt_at': iso(-60 * 24)}),
        ('running-no-attempt', {'cron': '0 3 * * *'}, {'last_result': 'running'}),
        ('lateness-within', {'cron': '0 11 * * *', 'max_lateness': '2h'}, {}),
        ('lateness-missed', {'cron': '0 3 * * *', 'max_lateness': '3h'}, {}),
        ('lateness-missed-with-old-success', {'cron': '0 3 * * *', 'max_lateness': '1h'},
         {'last_result': 'success', 'last_success_at': iso(-60 * 48)}),
        ('disabled', {'cron': '0 3 * * *', 'enabled': False}, {}),
        ('disabled-no-cron', {'enabled': False}, {}),
        ('never-matching-window', {'cron': '0 0 29 2 1'},
         {'last_result': 'success', 'last_success_at': iso(-1)}),
        ('every-minute-fresh', {'cron': '* * * * *'},
         {'last_result': 'success', 'last_success_at': iso(0)}),
        ('every-minute-stale', {'cron': '* * * * *'},
         {'last_result': 'success', 'last_success_at': iso(-1)}),
        ('invalid-state-result', {'cron': '0 3 * * *'}, {'last_result': 'unknown'}),
        ('invalid-state-timestamp', {'cron': '0 3 * * *'}, {'last_success_at': 'yesterday'}),
        ('naive-state-timestamp', {'cron': '0 3 * * *'},
         {'last_success_at': '2026-07-14T10:00:00'}),
        ('state-wrong-service', {'cron': '0 3 * * *'}, {'service': 'other'}),
        ('fri-sun', {'cron': '0 0 * * fri-sun'}, {}),
        ('bad-cron', {'cron': '61 * * * *'}, {}),
    ]
    for case_id, sched, state in due_cases:
        m = {'service': 'demo', 'schedule': sched}
        area.call(f'due-{case_id}', 'homelab_backup.backup_state.due_status',
                  {'config': {}, 'manifest': tag(m), 'state': tag(state),
                   'now': instant(base_now)},
                  lambda m=m, state=state: backup_state.due_status(
                      {}, m, base_now, state_loader=lambda _c, _s: dict(state)),
                  prefix='schedule.cron is invalid or never matches a real calendar date: '
                  if case_id == 'bad-cron' else None)
    ny = ZoneInfo('America/New_York')
    for minutes in (-120, -30, 0, 30, 61, 120, 180):
        now = dt.datetime(2026, 3, 8, 7, 0, tzinfo=UTC) + dt.timedelta(minutes=minutes)
        now = now.astimezone(ny)
        for case_id, state in (('never', {}), ('yesterday', {
                'last_result': 'success', 'last_success_at': '2026-03-07T02:31:00-05:00'})):
            m = {'service': 'demo', 'schedule': {'cron': '30 2 * * *', 'max_lateness': '1h'}}
            area.call(f'due-dst-spring-{case_id}-{minutes}', 'homelab_backup.backup_state.due_status',
                      {'config': {}, 'manifest': tag(m), 'state': tag(state), 'now': instant(now)},
                      lambda m=m, state=state, now=now: backup_state.due_status(
                          {}, m, now, state_loader=lambda _c, _s: dict(state)))
    for minutes in (-60, 0, 30, 60, 90, 150):
        now = (dt.datetime(2026, 11, 1, 6, 0, tzinfo=UTC)
               + dt.timedelta(minutes=minutes)).astimezone(ny)
        state = {'last_result': 'success', 'last_success_at': '2026-11-01T05:35:00+00:00'}
        m = {'service': 'demo', 'schedule': {'cron': '30 1 * * *'}}
        area.call(f'due-dst-fall-{minutes}', 'homelab_backup.backup_state.due_status',
                  {'config': {}, 'manifest': tag(m), 'state': tag(state), 'now': instant(now)},
                  lambda m=m, state=state, now=now: backup_state.due_status(
                      {}, m, now, state_loader=lambda _c, _s: dict(state)))

    # success_age_threshold / success_staleness
    for case_id, cfg_alert, sched in (
            ('daily', None, {'cron': '0 3 * * *'}),
            ('hourly', None, {'cron': '0 * * * *'}),
            ('weekly', None, {'cron': '0 3 * * 0'}),
            ('weekly-global-36h', {'max_success_age': '36h'}, {'cron': '0 3 * * 0'}),
            ('hourly-global-36h', {'max_success_age': '36h'}, {'cron': '0 * * * *'}),
            ('no-cron-global', {'max_success_age': '36h'}, {'enabled': False}),
            ('no-cron-none', None, {}),
            ('irregular', None, {'cron': '0 3,4 * * *'}),
            ('monthly-31', None, {'cron': '0 0 31 * *'}),
            ('empty-global', {'max_success_age': ''}, {'cron': '0 3 * * *'}),
    ):
        c = {'alert': cfg_alert} if cfg_alert is not None else {}
        m = {'service': 'demo', 'schedule': sched}
        area.call(f'threshold-{case_id}', 'homelab_backup.backup_state.success_age_threshold',
                  {'config': tag(c), 'manifest': tag(m), 'now': instant(base_now)},
                  lambda c=c, m=m: backup_state.success_age_threshold(c, m, base_now))
    for case_id, m_sched, state, max_age in (
            ('fresh', {'cron': '0 3 * * *'}, {'last_success_at': iso(-60)}, None),
            ('stale', {'cron': '0 3 * * *'}, {'last_success_at': iso(-60 * 50)}, None),
            ('boundary', {'cron': '0 3 * * *'},
             {'last_success_at': (base_now - dt.timedelta(seconds=176400)).isoformat()}, None),
            ('never-recent-first-seen', {'cron': '0 3 * * *'}, {'first_seen_at': iso(-60)}, None),
            ('never-old-first-seen', {'cron': '0 3 * * *'}, {'first_seen_at': iso(-60 * 72)}, None),
            ('never-no-first-seen', {'cron': '0 3 * * *'}, {}, None),
            ('disabled', {'cron': '0 3 * * *', 'enabled': False},
             {'last_success_at': iso(-60 * 500)}, None),
            ('override-max-age', {'cron': '0 3 * * *'}, {'last_success_at': iso(-60 * 2)}, 3600),
            ('override-zero-falls-back', {'cron': '0 3 * * *'},
             {'last_success_at': iso(-60 * 2)}, 0),
            ('future-success', {'cron': '0 3 * * *'}, {'last_success_at': iso(60)}, None),
            ('rounding-half', {'cron': '0 3 * * *'},
             {'last_success_at': (base_now - dt.timedelta(seconds=100.5)).isoformat()}, None),
            ('rounding-1.5', {'cron': '0 3 * * *'},
             {'last_success_at': (base_now - dt.timedelta(seconds=101.5)).isoformat()}, None),
    ):
        m = {'service': 'demo', 'schedule': m_sched}
        area.call(f'staleness-{case_id}', 'homelab_backup.backup_state.success_staleness',
                  {'config': {}, 'manifest': tag(m), 'state': tag(state),
                   'now': instant(base_now), 'max_age_seconds': max_age},
                  lambda m=m, state=state, max_age=max_age: backup_state.success_staleness(
                      {}, m, state, base_now, max_age_seconds=max_age),
                  note='Python round() is banker\'s rounding (half to even)'
                  if case_id.startswith('rounding') else None)
    write_area(area)


# --------------------------------------------------------------------------
# state

def gen_state():
    area = Area(
        'state',
        'per-service backup state JSON: validate_state, parse_iso, '
        f'load_state from raw file text and save_state file bytes '
        f'(state_root {STATE_ROOT}).',
        'validate_state/state_path messages are exact. load_state errors '
        'that embed json/OS text are prefix ("<path>: could not load backup '
        'state: "). Saved bytes are exact: json.dumps(indent=2, '
        'ensure_ascii=False) + "\\n", key order as inserted.',
    )
    c = {'state_root': str(STATE_ROOT)}
    good = {
        'service': 'demo', 'first_seen_at': '2026-07-01T00:00:00+08:00',
        'last_result': 'success', 'last_success_at': '2026-07-14T03:00:12.345678+08:00',
        'last_attempt_at': '2026-07-14T03:00:00.000001+08:00',
        'last_finished_at': '2026-07-14T03:00:12.345678+08:00',
        'last_duration_seconds': 12.346, 'last_error': None,
        'last_retention_error': None,
    }
    validate_cases = [
        ('good', good), ('empty', {}), ('list', []), ('null', None),
        ('unknown-fields', {'zeta': 1, 'alpha': 2}),
        ('retired-fingerprint', {'last_snapshot_fingerprint': 'abc'}),
        ('wrong-service', {'service': 'other'}),
        ('service-null', {'service': None}),
        ('result-running', {'last_result': 'running'}),
        ('result-bad', {'last_result': 'ok'}),
        ('result-null', {'last_result': None}),
        ('naive-timestamp', {'last_success_at': '2026-07-14T03:00:00'}),
        ('z-timestamp', {'last_success_at': '2026-07-14T03:00:00Z'}),
        ('date-only', {'last_success_at': '2026-07-14'}),
        ('space-separator', {'last_success_at': '2026-07-14 03:00:00+00:00'}),
        ('compact-offset', {'last_success_at': '2026-07-14T03:00:00+0800'}),
        ('empty-timestamp', {'first_seen_at': ''}),
        ('number-timestamp', {'last_attempt_at': 5}),
        ('null-timestamp', {'last_finished_at': None}),
        ('duration-int', {'last_duration_seconds': 3}),
        ('duration-zero', {'last_duration_seconds': 0}),
        ('duration-negative', {'last_duration_seconds': -0.5}),
        ('duration-bool', {'last_duration_seconds': True}),
        ('duration-string', {'last_duration_seconds': '3'}),
        ('duration-nan', {'last_duration_seconds': float('nan')}),
        ('duration-inf', {'last_duration_seconds': float('inf')}),
        ('duration-null', {'last_duration_seconds': None}),
        ('error-string', {'last_error': 'RuntimeError: boom'}),
        ('error-number', {'last_error': 1}),
        ('retention-error-list', {'last_retention_error': ['x']}),
    ]
    for case_id, data in validate_cases:
        area.call(f'validate-{case_id}', 'homelab_backup.backup_state.validate_state',
                  {'data': tag(data), 'service': 'demo', 'source': 'src'},
                  lambda data=data: backup_state.validate_state(
                      copy.deepcopy(data), service='demo', source='src'))
    for value in ('2026-07-14T03:00:00+08:00', '2026-07-14T03:00:00Z',
                  '2026-07-14T03:00:00', '2026-07-14', '', None, 5,
                  '2026-07-14T03:00:00.5+05:30', '2026-07-14T03:00+01:00',
                  '2026-07-14T03:00:00+08', '20260714T030000+0800',
                  '2026-07-14T24:00:00+00:00', 'garbage'):
        area.call(f'parse-iso-{value!r}', 'homelab_backup.backup_state.parse_iso',
                  {'value': value}, lambda v=value: backup_state.parse_iso(v))
    for service in ('demo', 'a.b-c_d', '../x', 'a/b', '', '.x', 'x y', None):
        area.call(f'state-path-{service!r}', 'homelab_backup.backup_state.state_path',
                  {'config': c, 'service': service},
                  lambda s=service: backup_state.state_path(c, s))

    reset_dir(STATE_ROOT.parent, 0o700)
    reset_dir(STATE_ROOT, 0o700)
    path = STATE_ROOT / 'demo.json'
    load_cases = [
        ('good', json.dumps(good, indent=2) + '\n'),
        ('compact', json.dumps(good)),
        ('empty-object', '{}'),
        ('retired-keys-dropped', json.dumps({
            'service': 'demo', 'last_result': 'success',
            'last_snapshot_fingerprint': 'abc', 'last_snapshot_context': {'x': 1},
            'last_success_at': '2026-07-14T03:00:00+00:00'})),
        ('retired-and-unknown', json.dumps({'last_snapshot_fingerprint': 'a', 'x': 1})),
        ('list', '[]'),
        ('empty-file', ''),
        ('invalid-json', '{"service": '),
        ('nan-literal', '{"last_duration_seconds": NaN}'),
        ('infinity-literal', '{"last_duration_seconds": Infinity}'),
        ('duplicate-keys', '{"last_result": "failed", "last_result": "success"}'),
        ('big-int-duration', '{"last_duration_seconds": 1e400}'),
        ('utf8-error', json.dumps({'last_error': 'ÉCHEC: disque plein'}, ensure_ascii=False)),
        ('bom', '﻿{}'),
    ]
    for case_id, text in load_cases:
        write_file(path, text)
        prefix = f'{path}: could not load backup state: ' \
            if case_id in ('empty-file', 'invalid-json', 'bom') else None
        area.call(f'load-{case_id}', 'homelab_backup.backup_state.load_state',
                  {'file_text': text, 'service': 'demo', 'config': c},
                  lambda: backup_state.load_state(c, 'demo'), prefix=prefix)
    path.unlink()
    area.call('load-missing', 'homelab_backup.backup_state.load_state',
              {'file_text': None, 'service': 'demo', 'config': c},
              lambda: backup_state.load_state(c, 'demo'))
    path.mkdir()
    area.call('load-directory', 'homelab_backup.backup_state.load_state',
              {'file_type': 'directory', 'service': 'demo', 'config': c},
              lambda: backup_state.load_state(c, 'demo'))
    path.rmdir()
    os.symlink('/etc/passwd', path)
    area.call('load-symlink', 'homelab_backup.backup_state.load_state',
              {'file_type': 'symlink', 'service': 'demo', 'config': c},
              lambda: backup_state.load_state(c, 'demo'),
              prefix=f'{path}: could not open backup state: ')
    path.unlink()
    os.mkfifo(path)
    area.call('load-fifo', 'homelab_backup.backup_state.load_state',
              {'file_type': 'fifo', 'service': 'demo', 'config': c},
              lambda: backup_state.load_state(c, 'demo'))
    path.unlink()

    save_cases = [
        ('good', good),
        ('insertion-order', {'last_result': 'failed', 'service': 'demo',
                             'last_error': 'boom "quoted" \\ é ✓'}),
        ('float-durations', {'last_duration_seconds': 0.0}),
        ('float-rounded', {'last_duration_seconds': round(1 / 3, 3)}),
        ('int-duration', {'last_duration_seconds': 5}),
        ('control-chars', {'last_error': 'line1\nline2\ttab\x00nul'}),
        ('invalid-rejected', {'last_result': 'bogus'}),
        ('retired-rejected-on-save', {'last_snapshot_fingerprint': 'x'}),
    ]
    for case_id, data in save_cases:
        if path.exists():
            path.unlink()

        def save(data=data):
            backup_state.save_state(c, 'demo', copy.deepcopy(data))
            raw = path.read_text(encoding='utf-8')
            mode = stat.S_IMODE(os.stat(path).st_mode)
            return {'bytes': raw, 'mode': f'{mode:04o}',
                    'files': sorted(os.listdir(STATE_ROOT))}
        area.call(f'save-{case_id}', 'homelab_backup.backup_state.save_state',
                  {'state': tag(data), 'service': 'demo', 'config': c}, save)
    # round trip: retired keys disappear on the next save
    write_file(path, json.dumps({'service': 'demo', 'last_snapshot_fingerprint': 'f',
                                 'last_result': 'success'}))

    def round_trip():
        state = backup_state.load_state(c, 'demo')
        backup_state.save_state(c, 'demo', state)
        return path.read_text(encoding='utf-8')
    area.call('round-trip-drops-retired', 'load_state+save_state',
              {'file_text': json.dumps({'service': 'demo', 'last_snapshot_fingerprint': 'f',
                                        'last_result': 'success'}), 'config': c},
              round_trip)
    shutil.rmtree(STATE_ROOT.parent)
    # state_root created on save when missing (0700)
    def create_root():
        backup_state.save_state(c, 'demo', {'service': 'demo'})
        modes = {str(p): f'{stat.S_IMODE(os.stat(p).st_mode):04o}'
                 for p in (STATE_ROOT.parent, STATE_ROOT, path)}
        return modes
    area.call('save-creates-state-root', 'homelab_backup.backup_state.save_state',
              {'state': {'service': 'demo'}, 'config': c, 'state_root_exists': False},
              create_root)
    shutil.rmtree(STATE_ROOT.parent)
    write_area(area)


# --------------------------------------------------------------------------
# inventory

def inventory_base(**changes):
    value = {
        'version': 1, 'service': 'demo',
        'service_directory': '/srv/stacks/demo',
        'service_relative_directory': 'demo',
        'paths': [{
            'id': 'config', 'path': './config', 'type': 'directory',
            'present': True, 'capture_method': 'quiesced-copy',
            'ancestors': [
                {'path': 'srv', 'uid': 0, 'gid': 0, 'mode': 0o755},
                {'path': 'srv/stacks', 'uid': 0, 'gid': 0, 'mode': 0o755},
            ],
        }],
        'volumes': [{
            'id': 'db', 'name': None, 'compose_volume': 'dbdata',
            'actual_name': 'demo_dbdata', 'present': True,
            'capture_method': 'quiesced-copy',
        }],
        'compose': {
            'project_name': 'demo', 'services': ['app', 'db'],
            'compose_files': ['compose.yaml'],
            'volumes': [{'id': 'db', 'logical_name': 'dbdata',
                         'actual_name': 'demo_dbdata'}],
        },
        'consistency': {
            'mode': 'stop', 'guarantee': 'quiesced-copy',
            'optional_action_failures': [], 'writers': [],
        },
    }
    for key, item in changes.items():
        if item is _DELETE:
            value.pop(key, None)
        else:
            value[key] = item
    return value


def gen_inventory():
    area = Area(
        'inventory',
        '_meta/inventory.json models (inventory_models.RestoreInventoryModel, '
        'pydantic strict/frozen/extra=forbid) and restore_inventory helpers. '
        'model cases: from_snapshot_data(data).to_snapshot_dict() (the bytes '
        'written into a snapshot, exclude_none + exclude_defaults). '
        'restore cases go through restore_inventory._as_inventory_model which '
        'maps pydantic errors to backupctl messages.',
        'to_snapshot_dict results are exact. Raw pydantic ValidationError text '
        'is outcome-only. Mapped restore_inventory messages: the fixed ones '
        '(capture method / ancestor / version) are exact; the ones that '
        'append the pydantic message are prefix.',
    )
    P = lambda **kw: inventory_base(paths=[{**inventory_base()['paths'][0], **kw}])  # noqa: E731
    V = lambda **kw: inventory_base(volumes=[{**inventory_base()['volumes'][0], **kw}])  # noqa: E731

    def without(entry_key, field):
        value = inventory_base()
        value[entry_key][0].pop(field)
        return value

    cases = [
        ('base', inventory_base()),
        ('minimal', {'version': 1, 'service': 'demo', 'paths': [], 'volumes': []}),
        ('files-mode', inventory_base(volumes=[], compose=_DELETE, consistency={
            'mode': 'files', 'guarantee': 'best-effort',
            'optional_action_failures': [{'phase': 'before', 'name': 'a', 'result': 'timeout'}],
            'writers': []})),
        ('absent-path', P(type=None, present=False, ancestors=[])),
        ('absent-path-with-type', P(present=False)),
        ('present-path-without-type', P(type=None)),
        ('path-type-socket', P(type='socket')),
        ('path-capture-bad', P(capture_method='copy')),
        ('path-capture-null', P(capture_method=None)),
        ('path-writers-ok', P(writers=['b', 'a'])),
        ('path-writers-dup', P(writers=['a', 'a'])),
        ('path-writers-empty-string', P(writers=[''])),
        ('path-extra-field', P(extra=1)),
        ('path-id-int', P(id=5)),
        ('path-present-int', P(present=1)),
        ('ancestor-absolute', P(ancestors=[{'path': '/srv', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-dotdot', P(ancestors=[{'path': 'srv/..', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-negative-uid', P(ancestors=[{'path': 'srv', 'uid': -1, 'gid': 0, 'mode': 493}])),
        ('ancestor-mode-too-big', P(ancestors=[{'path': 'srv', 'uid': 0, 'gid': 0, 'mode': 0o10000}])),
        ('ancestor-mode-string', P(ancestors=[{'path': 'srv', 'uid': 0, 'gid': 0, 'mode': '0755'}])),
        ('ancestor-chain-broken', P(ancestors=[
            {'path': 'srv', 'uid': 0, 'gid': 0, 'mode': 493},
            {'path': 'opt/x', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-chain-not-from-root', P(ancestors=[
            {'path': 'srv/stacks', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-empty-path', P(ancestors=[{'path': '', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-dot-component', P(ancestors=[{'path': 'srv/./x', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('ancestor-trailing-slash', P(ancestors=[{'path': 'srv/', 'uid': 0, 'gid': 0, 'mode': 493}])),
        ('volume-name-and-compose', V(name='x')),
        ('volume-writers-dup', V(writers=['w', 'w'])),
        ('volume-capture-bad', V(capture_method='snapshot')),
        ('volume-missing-actual', without('volumes', 'actual_name')),
        ('volume-missing-present', without('volumes', 'present')),
        ('path-missing-present', without('paths', 'present')),
        ('duplicate-path-ids', inventory_base(paths=[
            inventory_base()['paths'][0], inventory_base()['paths'][0]])),
        ('empty-path-id', P(id='')),
        ('duplicate-volume-ids', inventory_base(volumes=[
            inventory_base()['volumes'][0], inventory_base()['volumes'][0]])),
        ('path-and-volume-share-id-ok', P(id='db')),
        ('version-2', inventory_base(version=2)),
        ('version-string', inventory_base(version='1')),
        ('version-true', inventory_base(version=True)),
        ('version-float', inventory_base(version=1.0)),
        ('version-missing', inventory_base(version=_DELETE)),
        ('service-missing', inventory_base(service=_DELETE)),
        ('service-int', inventory_base(service=1)),
        ('unknown-top-level', inventory_base(extra={})),
        ('paths-not-list', inventory_base(paths={})),
        ('compose-services-unsorted', inventory_base(compose={
            **inventory_base()['compose'], 'services': ['db', 'app']})),
        ('compose-services-dup', inventory_base(compose={
            **inventory_base()['compose'], 'services': ['a', 'a']})),
        ('compose-volume-ids-dup', inventory_base(compose={
            **inventory_base()['compose'], 'volumes': [
                {'id': 'db', 'actual_name': 'x'}, {'id': 'db', 'actual_name': 'y'}]})),
        ('compose-missing-files', inventory_base(compose={
            k: v for k, v in inventory_base()['compose'].items() if k != 'compose_files'})),
        ('consistency-mode-bad', inventory_base(consistency={
            **inventory_base()['consistency'], 'mode': 'none'})),
        ('consistency-writers-unsorted', inventory_base(consistency={
            **inventory_base()['consistency'], 'writers': ['b', 'a']})),
        ('consistency-action-result-bad', inventory_base(consistency={
            **inventory_base()['consistency'],
            'optional_action_failures': [{'phase': 'before', 'name': 'a', 'result': 'skipped'}]})),
        ('consistency-action-name-empty', inventory_base(consistency={
            **inventory_base()['consistency'],
            'optional_action_failures': [{'phase': 'before', 'name': '', 'result': 'failed'}]})),
        ('consistency-action-phase-bad', inventory_base(consistency={
            **inventory_base()['consistency'],
            'optional_action_failures': [{'phase': 'during', 'name': 'a', 'result': 'failed'}]})),
        ('consistency-missing-guarantee', inventory_base(consistency={
            k: v for k, v in inventory_base()['consistency'].items() if k != 'guarantee'})),
        ('defaults-dropped', inventory_base(service_directory=None,
                                            service_relative_directory=None)),
        ('relative-directory-nested', inventory_base(service_relative_directory='group/demo')),
    ]
    for case_id, data in cases:
        area.call(f'model-{case_id}',
                  'homelab_backup.inventory_models.RestoreInventoryModel.from_snapshot_data+to_snapshot_dict',
                  {'data': tag(data)},
                  lambda data=data: inventory_models.RestoreInventoryModel
                  .from_snapshot_data(data).to_snapshot_dict(), outcome=True)
        expected = capture(lambda data=data: restore_inventory._as_inventory_model(data)
                           .to_snapshot_dict())
        if not expected['ok']:
            fixed = expected['error'] in (
                'restore inventory capture method is invalid',
                'restore inventory ancestor is invalid',
                'restore inventory version must be 1',
            )
            if not fixed:
                message = expected['error']
                for prefix in ('restore inventory consistency metadata is invalid: ',
                               'restore inventory paths are invalid: ',
                               'restore inventory volumes are invalid: ',
                               'restore inventory is invalid: '):
                    if message.startswith(prefix):
                        expected = error_expectation(expected['error_type'], message,
                                                     prefix=prefix)
                        break
        area.add(f'restore-{case_id}', 'homelab_backup.restore_inventory._as_inventory_model',
                 {'data': tag(data)}, expected)

    # load_restore_inventory from files
    root = FIXTURE_ROOT / 'restore'
    for case_id, text, expected_service in (
            ('good', json.dumps(inventory_base()), 'demo'),
            ('wrong-service', json.dumps(inventory_base()), 'other'),
            ('not-object', '[]', None),
            ('invalid-json', '{', None),
            ('validation-error', json.dumps(inventory_base(version=2)), None),
            ('no-expected-service', json.dumps(inventory_base()), None),
    ):
        reset_dir(FIXTURE_ROOT)
        write_file(root / '_meta' / 'inventory.json', text, 0o644)
        path = root / '_meta' / 'inventory.json'
        prefix = f'cannot read restore inventory {path}: ' \
            if case_id == 'invalid-json' else None
        area.call(f'load-{case_id}', 'homelab_backup.restore_inventory.load_restore_inventory',
                  {'file_text': text, 'root': str(root), 'expected_service': expected_service},
                  lambda: restore_inventory.load_restore_inventory(
                      root, expected_service=expected_service).to_snapshot_dict(),
                  prefix=prefix)
    reset_dir(FIXTURE_ROOT)
    area.call('load-missing', 'homelab_backup.restore_inventory.load_restore_inventory',
              {'file_text': None, 'root': str(root)},
              lambda: restore_inventory.load_restore_inventory(root))
    shutil.rmtree(FIXTURE_ROOT)

    for case_id, inventory, service in (
            ('dict-ok', inventory_base(), 'demo'),
            ('dict-default', inventory_base(service_relative_directory=_DELETE), 'demo'),
            ('dict-null-relative', inventory_base(service_relative_directory=None), 'demo'),
            ('dict-nested', inventory_base(service_relative_directory='a/b'), 'demo'),
            ('dict-absolute', inventory_base(service_relative_directory='/a'), 'demo'),
            ('dict-dotdot', inventory_base(service_relative_directory='a/../b'), 'demo'),
            ('dict-trailing-slash', inventory_base(service_relative_directory='a/'), 'demo'),
            ('dict-space-component', inventory_base(service_relative_directory='my app'), 'demo'),
            ('dict-bad-component', inventory_base(service_relative_directory='-x'), 'demo'),
            ('dict-wrong-service', inventory_base(), 'other'),
            ('dict-bad-version', inventory_base(version='1'), 'demo'),
            ('bad-service-id', inventory_base(), 'bad id'),
            ('not-dict', [], 'demo'),
    ):
        area.call(f'service-directory-{case_id}',
                  'homelab_backup.restore_inventory.restore_inventory_service_directory',
                  {'inventory': tag(inventory), 'service': service},
                  lambda i=inventory, s=service: restore_inventory
                  .restore_inventory_service_directory(i, s).as_posix())
    model_default = inventory_models.RestoreInventoryModel.from_snapshot_data(
        inventory_base(service_relative_directory=_DELETE))
    area.call('service-directory-model-default',
              'homelab_backup.restore_inventory.restore_inventory_service_directory',
              {'inventory_model': tag(inventory_base(service_relative_directory=_DELETE)),
               'service': 'demo'},
              lambda: restore_inventory.restore_inventory_service_directory(
                  model_default, 'demo').as_posix())

    # authorize_inventory_against_manifest
    docker_m = {
        'service': 'demo', '_dir': '/srv/stacks/demo',
        'consistency': {'mode': 'stop'},
        'sources': {'paths': [{'id': 'config', 'path': './config'}],
                    'volumes': [{'id': 'db', 'compose_volume': 'dbdata'}]},
    }
    files_m = {
        'service': 'demo', '_dir': '/srv/stacks/demo',
        'consistency': {'mode': 'files'},
        'sources': {'paths': [{'id': 'config', 'path': './config'}]},
    }
    files_inventory = inventory_base(volumes=[], compose=_DELETE, consistency={
        'mode': 'files', 'guarantee': 'best-effort',
        'optional_action_failures': [], 'writers': []})
    named_m = copy.deepcopy(docker_m)
    named_m['sources']['volumes'] = [{'id': 'db', 'name': 'shared_db'}]
    named_inventory = inventory_base(
        volumes=[{'id': 'db', 'name': 'shared_db', 'actual_name': 'shared_db', 'present': True}],
        compose={**inventory_base()['compose'], 'volumes': [
            {'id': 'db', 'actual_name': 'shared_db'}]})
    auth_cases = [
        ('docker-ok', docker_m, inventory_base()),
        ('files-ok', files_m, files_inventory),
        ('named-ok', named_m, named_inventory),
        ('path-ids-differ', docker_m, P(id='other')),
        ('volume-ids-differ', docker_m, V(id='other')),
        ('path-differs', docker_m, P(path='./conf')),
        ('required-path-absent', docker_m, P(present=False, type=None, ancestors=[])),
        ('optional-path-absent-ok', {**docker_m, 'sources': {
            'paths': [{'id': 'config', 'path': './config', 'required': False}],
            'volumes': docker_m['sources']['volumes']}},
         P(present=False, type=None, ancestors=[])),
        ('files-with-volumes', files_m, inventory_base(compose=_DELETE, consistency={
            'mode': 'files', 'guarantee': 'best-effort',
            'optional_action_failures': [], 'writers': []})),
        ('files-with-compose', files_m, inventory_base(volumes=[], consistency={
            'mode': 'files', 'guarantee': 'best-effort',
            'optional_action_failures': [], 'writers': []})),
        ('files-wrong-mode', files_m, inventory_base(volumes=[], compose=_DELETE)),
        ('files-no-consistency', files_m, inventory_base(volumes=[], compose=_DELETE,
                                                         consistency=_DELETE)),
        ('docker-no-compose', docker_m, inventory_base(compose=_DELETE)),
        ('compose-volume-map-differs', docker_m, inventory_base(compose={
            **inventory_base()['compose'], 'volumes': []})),
        ('required-volume-absent', docker_m, V(present=False)),
        ('volume-actual-name-bad', docker_m, inventory_base(
            volumes=[{**inventory_base()['volumes'][0], 'actual_name': '/bad'}])),
        ('volume-declaration-both', docker_m, V(name='demo_dbdata')),
        ('volume-name-target-differs', named_m, inventory_base(
            volumes=[{'id': 'db', 'name': 'shared_db', 'actual_name': 'other_db', 'present': True}],
            compose={**inventory_base()['compose'], 'volumes': [
                {'id': 'db', 'actual_name': 'other_db'}]})),
        ('volume-identity-differs', docker_m, inventory_base(compose={
            **inventory_base()['compose'], 'volumes': [
                {'id': 'db', 'logical_name': 'dbdata', 'actual_name': 'x'}]})),
        ('manifest-name-differs', {**named_m, 'sources': {
            'paths': named_m['sources']['paths'],
            'volumes': [{'id': 'db', 'name': 'renamed_db'}]}}, named_inventory),
        ('manifest-compose-volume-differs', {**docker_m, 'sources': {
            'paths': docker_m['sources']['paths'],
            'volumes': [{'id': 'db', 'compose_volume': 'other'}]}},
         inventory_base(volumes=[{**inventory_base()['volumes'][0]}],
                        compose={**inventory_base()['compose'], 'volumes': [
                            {'id': 'db', 'logical_name': 'dbdata',
                             'actual_name': 'demo_dbdata'}]})),
        ('compose-files-differ', {**docker_m, 'compose': {'files': ['a.yaml']}},
         inventory_base()),
        ('wrong-service', {**docker_m, 'service': 'other'}, inventory_base()),
    ]
    for case_id, m, inventory in auth_cases:
        area.call(f'authorize-{case_id}',
                  'homelab_backup.restore_inventory.validate_restore_inventory',
                  {'manifest': tag(m), 'inventory': tag(inventory)},
                  lambda m=m, i=inventory: restore_inventory.validate_restore_inventory(
                      m, i).to_snapshot_dict())

    # restored_path_details / validate_restore_path_separation (lexical)
    m = {'service': 'demo', '_dir': '/srv/stacks/demo',
         'sources': {'paths': [{'id': 'config', 'path': './config'},
                               {'id': 'env', 'path': '/srv/stacks/demo/.env'},
                               {'id': 'link', 'path': 'current'},
                               {'id': 'gone', 'path': 'gone', 'required': False}]}}
    inventory = inventory_base(paths=[
        {'id': 'config', 'path': './config', 'type': 'directory', 'present': True},
        {'id': 'env', 'path': '/srv/stacks/demo/.env', 'type': 'file', 'present': True},
        {'id': 'link', 'path': 'current', 'type': 'symlink', 'present': True},
        {'id': 'gone', 'path': 'gone', 'present': False},
    ])
    model = inventory_models.RestoreInventoryModel.from_snapshot_data(inventory)
    root = '/var/lib/homelab-backup/restores/demo/20260714-030000-000000001'
    for source in m['sources']['paths']:
        area.call(f'path-details-{source["id"]}',
                  'homelab_backup.restore_inventory.restored_path_details',
                  {'manifest': m, 'root': root, 'source': source, 'inventory': inventory},
                  lambda s=source: [str(x) for x in restore_inventory.restored_path_details(
                      m, root, s, model)])
    area.call('path-details-unknown-source', 'homelab_backup.restore_inventory.restored_path_details',
              {'manifest': m, 'root': root, 'source': {'id': 'nope', 'path': 'x'},
               'inventory': inventory},
              lambda: restore_inventory.restored_path_details(
                  m, root, {'id': 'nope', 'path': 'x'}, model))
    for case_id, check_root, paths in (
            ('separate', root, m['sources']['paths']),
            ('root-inside-target', '/srv/stacks/demo/config/restore/x', m['sources']['paths']),
            ('target-inside-root', root, [{'id': 'config', 'path': root + '/paths'}]),
    ):
        mm = {**m, 'sources': {'paths': paths}}
        inv = inventory_base(paths=[{'id': p['id'], 'path': p['path'], 'type': 'directory',
                                     'present': True} for p in paths])
        model2 = inventory_models.RestoreInventoryModel.from_snapshot_data(inv)
        area.call(f'path-separation-{case_id}',
                  'homelab_backup.restore_inventory.validate_restore_path_separation',
                  {'manifest': mm, 'root': check_root, 'inventory': inv},
                  lambda mm=mm, r=check_root, model2=model2:
                  restore_inventory.validate_restore_path_separation(mm, r, model2))
    write_area(area)


# --------------------------------------------------------------------------
# restore plan

def gen_restore_plan():
    area = Area(
        'restore_plan',
        'pure parts of restore_plan.py: authorization/filter/compose '
        'projections, inventory_volumes, deferred_compose_sources, and the '
        'files-mode deployment decision of prepare_restore_plan driven on '
        f'real files under {FIXTURE_ROOT} with an empty config (no '
        'services_root, so no Docker or manifest lookup).',
        'Projection results are exact. Error messages are exact.',
    )
    m = {
        'service': 'demo', '_dir': '/srv/stacks/demo',
        'compose': {'files': ['compose.yaml', 'override.yaml'], 'env_file': '.env'},
        'consistency': {'mode': 'stop', 'timeout': 30},
        'actions': {'restore': {
            'before': [{'name': 'a', 'run_as': 'root', 'command': ['/bin/true']}],
            'after': [{'name': 'b', 'run_as': '1000:1000', 'script': 'x',
                       'timeout': 5, 'required': False}],
        }, 'backup': {'before': [{'name': 'ignored', 'run_as': 'root', 'script': 'x'}]}},
        'sources': {
            'paths': [{'id': 'compose', 'path': 'compose.yaml'},
                      {'id': 'env', 'path': '/srv/stacks/demo/.env', 'required': True},
                      {'id': 'data', 'path': './data', 'include': ['*.db'],
                       'exclude': ['tmp/']}],
            'volumes': [{'id': 'db', 'compose_volume': 'dbdata', 'exclude': ['x']},
                        {'id': 'cache', 'name': 'cache', 'required': False}],
        },
    }
    variants = {
        'full': m,
        'minimal': {'service': 'demo', '_dir': '/srv/stacks/demo'},
        'legacy-actions': {**m, 'actions': {'before': [{'name': 'x', 'run_as': 'root',
                                                        'script': 'y'}]}},
        'actions-not-mapping': {**m, 'actions': ['x']},
        'restore-null-phase': {**m, 'actions': {'restore': {'before': None}}},
    }
    for case_id, value in variants.items():
        area.call(f'authorization-{case_id}',
                  'homelab_backup.restore_plan.restore_authorization_projection',
                  {'manifest': tag(value)},
                  lambda v=value: restore_plan.restore_authorization_projection(v))
        area.call(f'filters-{case_id}', 'homelab_backup.restore_plan.restore_filter_projection',
                  {'manifest': tag(value)},
                  lambda v=value: restore_plan.restore_filter_projection(v))
        area.call(f'deferred-{case_id}', 'homelab_backup.restore_plan.deferred_compose_sources',
                  {'manifest': tag(value)},
                  lambda v=value: restore_plan.deferred_compose_sources(v))
    identity = inventory_base()['compose']
    area.call('compose-projection-dict', 'homelab_backup.restore_plan.compose_authorization_projection',
              {'identity': identity},
              lambda: restore_plan.compose_authorization_projection(identity))
    model = inventory_models.ComposeIdentityModel(**{
        **identity, 'compose_files': tuple(identity['compose_files']),
        'services': tuple(identity['services']),
        'volumes': tuple(inventory_models.ComposeVolumeIdentityModel(**v)
                         for v in identity['volumes'])})
    area.call('compose-projection-model', 'homelab_backup.restore_plan.compose_authorization_projection',
              {'identity_model': identity},
              lambda: restore_plan.compose_authorization_projection(model))
    inv = inventory_models.RestoreInventoryModel.from_snapshot_data(inventory_base(volumes=[
        {'id': 'cache', 'name': 'cache', 'actual_name': 'cache', 'present': False},
        {'id': 'db', 'compose_volume': 'dbdata', 'actual_name': 'demo_dbdata', 'present': True},
    ]))
    area.call('inventory-volumes', 'homelab_backup.restore_plan.inventory_volumes',
              {'manifest': tag(m), 'inventory_volumes': [
                  {'id': 'cache', 'actual_name': 'cache', 'present': False},
                  {'id': 'db', 'actual_name': 'demo_dbdata', 'present': True}]},
              lambda: restore_plan.inventory_volumes(m, inv))

    # files-mode prepare_restore_plan, c = {}
    data_root = FIXTURE_ROOT / 'data'
    service_dir = FIXTURE_ROOT / 'services' / 'demo'
    restore_root = FIXTURE_ROOT / 'restores' / 'demo' / '20260714-030000-000000001'
    manifest_text = yaml.safe_dump({
        'version': 1, 'service': 'demo', 'schedule': {'cron': '0 3 * * *'},
        'retention': {'keep_last': 1}, 'consistency': {'mode': 'files'},
        'sources': {'paths': [
            {'id': 'a', 'path': str(data_root / 'a')},
            {'id': 'b', 'path': str(data_root / 'b'), 'required': False},
        ]},
    }, sort_keys=False)
    files_inventory = {
        'version': 1, 'service': 'demo', 'service_relative_directory': 'demo',
        'paths': [
            {'id': 'a', 'path': str(data_root / 'a'), 'type': 'directory', 'present': True},
            {'id': 'b', 'path': str(data_root / 'b'), 'type': 'file', 'present': True},
        ],
        'volumes': [],
        'consistency': {'mode': 'files', 'guarantee': 'best-effort',
                        'optional_action_failures': [], 'writers': []},
    }

    def plan_case(case_id, *, existing, local_manifest=True, inventory=files_inventory,
                  artifacts=('a', 'b')):
        reset_dir(FIXTURE_ROOT)
        for name in ('data', 'services', 'services/demo', 'restores', 'restores/demo'):
            (FIXTURE_ROOT / name).mkdir(exist_ok=True)
        if local_manifest:
            write_file(service_dir / 'backup.yaml', manifest_text)
        for name in existing:
            if name == 'a':
                (data_root / 'a').mkdir()
            else:
                write_file(data_root / name, 'old\n', 0o644)
        restore_root.mkdir(parents=True)
        write_file(restore_root / '_meta' / 'inventory.json', json.dumps(inventory), 0o644)
        write_file(restore_root / '_meta' / 'backup.yaml', manifest_text, 0o644)
        if 'a' in artifacts:
            (restore_root / 'paths' / 'a').mkdir(parents=True)
        if 'b' in artifacts:
            write_file(restore_root / 'paths' / 'b' / 'b', 'new\n', 0o644)
        mm = yaml.safe_load(manifest_text)
        mm.update({'_path': str(service_dir / 'backup.yaml'), '_dir': str(service_dir),
                   '_relative_dir': 'demo'})

        def run():
            plan = restore_plan.prepare_restore_plan({}, mm, restore_root)
            return {'mode': plan.mode, 'volumes': list(plan.volumes),
                    'deferred_sources': list(plan.deferred_sources),
                    'project_name': plan.project_name,
                    'running_services': list(plan.running_services)}
        area.call(f'prepare-files-{case_id}', 'homelab_backup.restore_plan.prepare_restore_plan',
                  {'config': {}, 'manifest_text': manifest_text,
                   'inventory': files_inventory if inventory is files_inventory else inventory,
                   'existing_targets': list(existing), 'local_manifest': local_manifest,
                   'artifacts': list(artifacts), 'root': str(restore_root)},
                  run)
    plan_case('all-existing', existing=('a', 'b'))
    plan_case('none-existing', existing=())
    plan_case('mixed', existing=('a',))
    plan_case('no-local-manifest-ok', existing=(), local_manifest=False)
    plan_case('missing-artifact', existing=('a', 'b'), artifacts=('a',))
    plan_case('b-absent-in-snapshot', existing=('a',), inventory={
        **files_inventory, 'paths': [files_inventory['paths'][0],
                                     {'id': 'b', 'path': str(data_root / 'b'), 'present': False}]},
        artifacts=('a',))
    plan_case('wrong-service-inventory', existing=('a', 'b'),
              inventory={**files_inventory, 'service': 'other'})
    shutil.rmtree(FIXTURE_ROOT)
    area.add('skipped', 'n/a', {}, {'ok': True, 'result': [
        'prepare_restore_plan Docker modes (need docker compose/volume/ps)',
        '_authorize_existing_restore / _authorize_rebuild_restore (docker)',
        '_validate_path_targets with services_root (covered by CLI scenarios)',
    ], 'match': 'exact'}, note='not covered here; see the CLI scenarios')
    write_area(area)


# --------------------------------------------------------------------------
# security

MOUNTINFO = (
    '22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n'
    '23 22 0:21 / /proc rw,nosuid - proc proc rw\n'
    '30 22 8:2 / /srv rw shared:5 master:2 - btrfs /dev/sdb rw,subvol=/\n'
    '31 30 8:2 /@data /srv/data rw - btrfs /dev/sdb rw,subvol=/@data\n'
    '40 22 0:40 / /mnt/with\\040space rw - tmpfs tmp\\040fs rw\n'
    '41 22 0:41 / /mnt/tab\\011x rw - tmpfs none rw\n'
    '42 22 0:42 / /mnt/nl\\012x rw - tmpfs none rw\n'
    '43 22 0:43 / /mnt/back\\134slash rw - tmpfs none rw\n'
    '44 22 0:44 /sub\\040dir /mnt/bind rw - ext4 /dev/sda1 rw\n'
    '45 22 0:45 / /var/lib/docker rw - overlay overlay rw\n'
    '46 45 0:46 / /var/lib/docker/x rw - overlay overlay rw\n'
)


def records_from(text):
    path = FIXTURE_ROOT / 'mountinfo'
    write_file(path, text, 0o644)
    return security.mount_records(path)


def gen_security():
    area = Area(
        'security',
        'pure security helpers: mountinfo parsing (synthetic files), '
        'lexical path handling, containment/overlap, containing mount and '
        'nested-mount detection from given records. Records are given as '
        'parsed MountRecord dicts (input.records) and as the mountinfo text '
        'they came from.',
        'Messages are exact. lexical_absolute expands "~" using HOME, which '
        f'was {os.environ.get("HOME")!r} at generation time (input.home).',
    )
    reset_dir(FIXTURE_ROOT)
    mountinfo_cases = [
        ('sample', MOUNTINFO),
        ('empty', ''),
        ('blank-line', MOUNTINFO + '\n'),
        ('missing-separator', '22 1 8:1 / / rw shared:1 ext4 /dev/sda1 rw\n'),
        ('separator-at-end', '22 1 8:1 / / rw -\n'),
        ('non-numeric-id', 'x 1 8:1 / / rw - ext4 /dev/sda1 rw\n'),
        ('many-optional-fields', '22 1 8:1 / / rw a:1 b:2 c:3 - ext4 /dev/sda1 rw\n'),
        ('no-super-options', '22 1 8:1 / / rw - ext4 /dev/sda1\n'),
        ('escaped-source', '22 1 8:1 / / rw - fuse.sshfs user@host:/a\\040b rw\n'),
        ('double-escape', '22 1 8:1 / /mnt/a\\134040b rw - tmpfs t rw\n'),
        ('unknown-escape-kept', '22 1 8:1 / /mnt/a\\101b rw - tmpfs t rw\n'),
        ('too-few-fields', '22 1 8:1 /\n'),
    ]
    for case_id, text in mountinfo_cases:
        area.call(f'mount-records-{case_id}', 'homelab_backup.security.mount_records',
                  {'mountinfo': text}, lambda text=text: records_from(text),
                  prefix=None)
    area.call('mount-records-unreadable', 'homelab_backup.security.mount_records',
              {'path': '/nonexistent/mountinfo'},
              lambda: security.mount_records('/nonexistent/mountinfo'),
              prefix='cannot inspect mounted filesystems: ')
    records = records_from(MOUNTINFO)
    shutil.rmtree(FIXTURE_ROOT)

    home = os.environ.get('HOME')
    for value in ('/a/b', '/a/./b/', '/a/../b', '//a', '///a', '/../a', '/', '/a//b',
                  'a/b', '', '.', '~', '~/x', '~root/x', '/a/b/..', '/a\\b'):
        area.call(f'lexical-{value!r}', 'homelab_backup.security.lexical_absolute',
                  {'path': value, 'home': home},
                  lambda v=value: str(security.lexical_absolute(v)))
    pairs = [('/a', '/a'), ('/a', '/a/b'), ('/a/b', '/a'), ('/a', '/ab'),
             ('/', '/x'), ('/x', '/'), ('/a/', '/a/b'), ('/a/b/../c', '/a/c/d'),
             ('//a', '/a/b'), ('/a', 'a'), ('/srv/stacks', '/srv/stacks-staging')]
    for left, right in pairs:
        area.call(f'path-contains-{left}-{right}', 'homelab_backup.security.path_contains',
                  {'root': left, 'path': right},
                  lambda l=left, r=right: security.path_contains(l, r))
        area.call(f'paths-overlap-{left}-{right}', 'homelab_backup.security.paths_overlap',
                  {'left': left, 'right': right},
                  lambda l=left, r=right: security.paths_overlap(l, r))
    rec = [tag(r) for r in records]
    for path in ('/', '/srv', '/srv/data', '/srv/data/x', '/srv/database', '/proc/1',
                 '/mnt/with space/a', '/mnt/tab\tx', '/mnt/back\\slash',
                 '/var/lib/docker/x/y', '/home/user', 'relative'):
        area.call(f'containing-mount-{path!r}', 'homelab_backup.security.containing_mount',
                  {'path': path, 'records': rec, 'mountinfo': MOUNTINFO},
                  lambda p=path: security.containing_mount(p, records))
    dup = (
        security.MountRecord(10, 1, '0:1', Path('/'), Path('/'), 'ext4', 'a'),
        security.MountRecord(20, 10, '0:2', Path('/'), Path('/srv'), 'tmpfs', 'b'),
        security.MountRecord(15, 10, '0:3', Path('/'), Path('/srv'), 'btrfs', 'c'),
    )
    area.call('containing-mount-tie-highest-id', 'homelab_backup.security.containing_mount',
              {'path': '/srv/x', 'records': [tag(r) for r in dup]},
              lambda: security.containing_mount('/srv/x', dup),
              note='same mount point twice (over-mount): the higher mount_id wins')
    no_root = (security.MountRecord(20, 10, '0:2', Path('/'), Path('/srv'), 'tmpfs', 'b'),)
    area.call('containing-mount-none', 'homelab_backup.security.containing_mount',
              {'path': '/etc', 'records': [tag(r) for r in no_root]},
              lambda: security.containing_mount('/etc', no_root))
    for path in ('/srv', '/srv/data', '/mnt', '/var/lib', '/var/lib/docker',
                 '/var/lib/docker/x', '/home', '/'):
        area.call(f'mount-boundary-{path}', 'homelab_backup.security.validate_mount_boundary',
                  {'root': path, 'records': rec},
                  lambda p=path: security.validate_mount_boundary(p, records=records))
        area.call(f'data-mount-boundary-{path}',
                  'homelab_backup.security.validate_data_mount_boundary',
                  {'path': path, 'records': rec},
                  lambda p=path: security.validate_data_mount_boundary(p, records=records))
    area.call('data-mount-boundary-empty-records',
              'homelab_backup.security.validate_data_mount_boundary',
              {'path': '/srv', 'records': []},
              lambda: security.validate_data_mount_boundary('/srv', records=()),
              note='an empty record list is used as is (no nested mounts)')
    # RemediableValidationError and _permission_error
    for case_id, args in (
            ('chown-root', ('msg', 'chown', '/etc/x')),
            ('chown-uid', ('msg', 'chown', '/etc/x', 1000)),
            ('chmod', ('msg', 'chmod', '/etc/x y')),
            ('no-command', ('msg', 'chmod', '/etc/x', 0, False)),
    ):
        def make(args=args):
            error = security._permission_error(
                args[0], args[1], args[2],
                **({'owner_uid': args[3]} if len(args) > 3 else {}),
                **({'command_allowed': args[4]} if len(args) > 4 else {}))
            return {'message': str(error),
                    'suggested_command': list(error.suggested_command)
                    if error.suggested_command else None,
                    'suggested_action': error.suggested_action,
                    'formatted': common.format_remediable_error('ctx', error)}
        area.call(f'permission-error-{case_id}', 'homelab_backup.security._permission_error',
                  {'args': list(args)}, make)
    area.call('remediable-needs-one-suggestion', 'homelab_backup.security.RemediableValidationError',
              {'message': 'x'}, lambda: security.RemediableValidationError('x'))
    write_area(area)


# --------------------------------------------------------------------------
# common and other pure helpers

def gen_common():
    area = Area(
        'common',
        'small pure helpers across modules: byte formatting, remediable '
        'error formatting, notification body truncation, healthchecks URL '
        'recognition, name/identity validators, restic retention command, '
        'rsync filter arguments, size-estimate parsers, Btrfs output parsers '
        'and journal entry validation, restore target parsing, release '
        'checksum record parsing, action helpers.',
        'Results and messages are exact.',
    )
    for value in (0, 1, 1023, 1024, 1536, 1024 ** 2 - 1, 1024 ** 2, 1024 ** 3 - 1,
                  1024 ** 3, int(1.5 * 1024 ** 3), 1024 ** 4, 1024 ** 5, 1024 ** 6,
                  10 ** 21, 1023.995, 1023.994, 0.5, 2 ** 64, -1, -2048):
        area.call(f'format-bytes-{value!r}', 'homelab_backup.common.format_bytes',
                  {'value': tag(value)}, lambda v=value: common.format_bytes(v))
    err_cmd = security.RemediableValidationError(
        'bad mode', suggested_command=('sudo', 'chmod', 'go-w', '--', '/etc/a b'))
    err_action = security.RemediableValidationError('bad dir', suggested_action='review it')
    for case_id, error in (('plain', ValueError('boom')), ('command', err_cmd),
                           ('action', err_action), ('empty', RuntimeError(''))):
        area.call(f'remediable-{case_id}', 'homelab_backup.common.format_remediable_error',
                  {'context': 'ctx', 'error': str(error),
                   'suggested_command': list(getattr(error, 'suggested_command', None) or []) or None,
                   'suggested_action': getattr(error, 'suggested_action', None)},
                  lambda e=error: common.format_remediable_error('ctx', e))
    for value in ('', '\n\n', 'one', '  first  \nsecond', '\n  \nthird',
                  'x' * 199, 'x' * 200, 'x' * 201, 'é' * 250):
        area.call(f'first-line-{value[:20]!r}-{len(value)}', 'homelab_backup.maintenance._first_line',
                  {'error': value}, lambda v=value: maintenance._first_line(v))
    for value, limit in (('hello', 10), ('hello', 5), ('hello', 4), ('hello', 3),
                         ('hello', 2), ('hello', 0), ('héllo', 4), ('héllo', 5),
                         ('日本語テキスト', 7), ('日本語テキスト', 8), ('😀😀😀', 6)):
        area.call(f'utf8-head-{value}-{limit}', 'homelab_backup.maintenance._utf8_head',
                  {'text': value, 'limit': limit},
                  lambda v=value, n=limit: maintenance._utf8_head(v, n))
        area.call(f'utf8-tail-{value}-{limit}', 'homelab_backup.maintenance._utf8_tail',
                  {'text': value, 'limit': limit},
                  lambda v=value, n=limit: maintenance._utf8_tail(v, n))
    long_journal = '\n'.join(f'line {i} ünïcødé' for i in range(400))
    for case_id, title, summary, journal in (
            ('all', 'title', 'result=exit-code', 'j1\nj2'),
            ('no-summary', 'title', '', 'journal'),
            ('no-journal', 'title', 'summary', ''),
            ('long-journal', 'homelab-backup on h: unit failed', 'result=x', long_journal),
            ('long-title', 'T' * 5000, 'summary', 'journal'),
            ('long-summary', 'title', 'S' * 5000, 'journal'),
            ('exact-fit', 'a' * 3898, '', 'jjj'),
    ):
        area.call(f'notification-body-{case_id}', 'homelab_backup.maintenance._notification_body',
                  {'title': title, 'summary': summary, 'journal': journal},
                  lambda t=title, s=summary, j=journal: maintenance._notification_body(t, s, j))
    for url in ('https://hc-ping.com/uuid', 'https://x.hc-ping.com/uuid',
                'https://hc-ping.com.evil/uuid', 'https://evil.com/hc-ping.com',
                'https://hc.example.com/ping/uuid', 'https://example.com/pingx/uuid',
                'https://HC-PING.COM/uuid', 'http://hc-ping.com/uuid', '', 'not a url',
                'https://example.com/a/ping/'):
        area.call(f'healthchecks-url-{url!r}', 'homelab_backup.alerting.is_healthchecks_url',
                  {'url': url}, lambda u=url: alerting.is_healthchecks_url(u))
    names = ('demo', 'Demo-1', 'a.b_c', '.x', '-x', '_x', 'a b', '', 'a/b', 'é', '1', None, 5)
    for name in names:
        area.call(f'service-name-{name!r}', 'homelab_backup.manifest.valid_service_name',
                  {'value': name}, lambda n=name: manifest.valid_service_name(n))
        area.call(f'volume-name-{name!r}', 'homelab_backup.manifest.validate_docker_volume_name',
                  {'value': name}, lambda n=name: manifest.validate_docker_volume_name(n))
    for name in ('My App', 'My  App', ' x', 'x ', 'a b c', 'App-1 v2.0', '', 'x\ty'):
        area.call(f'display-name-{name!r}', 'homelab_backup.manifest.valid_display_name',
                  {'value': name}, lambda n=name: manifest.valid_display_name(n))
    for value in ('demo', 'group/demo', 'a/b/c', '/abs', 'a/', './a', 'a/../b', 'a//b',
                  '', '.', 'my app/x', '-a', None):
        area.call(f'relative-dir-{value!r}',
                  'homelab_backup.manifest.validate_service_relative_directory',
                  {'value': value, 'field': 'f'},
                  lambda v=value: manifest.validate_service_relative_directory(v, 'f').as_posix())
    for value in ('root', 'user_1', 'a-b', '_x', 'Root', '1abc', 'a' * 32, 'a' * 33,
                  '0:0', '1000:1000', '4294967294:4294967294', '4294967295:0',
                  '1000', '-1:0', '1000:', ' root', None, 0):
        area.call(f'identity-{value!r}', 'homelab_backup.identity.validate_identity',
                  {'value': value, 'field': 'run_as'},
                  lambda v=value: identity.validate_identity(v, 'run_as'))
    for value in ('0:0', '1500:1500', '12:34'):
        area.call(f'account-numeric-{value}', 'homelab_backup.identity.account',
                  {'value': value},
                  lambda v=value: tag(identity.account(v).__dict__))
        area.call(f'fixed-env-{value}', 'homelab_backup.identity.fixed_environment',
                  {'value': value}, lambda v=value: identity.fixed_environment(v))
    area.call('account-missing-user', 'homelab_backup.identity.account',
              {'value': 'nosuchuser'}, lambda: identity.account('nosuchuser'))
    c = {'host_id': 'host-a'}
    for case_id, retention, prune, dry in (
            ('last', {'keep_last': 3}, False, False),
            ('all-order', {'keep_yearly': 1, 'keep_last': 2, 'keep_daily': 7,
                           'keep_hourly': 0, 'keep_weekly': 4, 'keep_monthly': 6}, False, False),
            ('prune', {'keep_last': 1}, True, False),
            ('dry-run', {'keep_last': 1}, False, True),
            ('both', {'keep_last': 1}, True, True),
    ):
        m = {'service': 'demo', 'retention': retention}
        area.call(f'retention-cmd-{case_id}', 'homelab_backup.backup.retention_cmd',
                  {'config': c, 'manifest': m, 'prune': prune, 'dry_run': dry},
                  lambda m=m, p=prune, d=dry: backup.retention_cmd(c, m, prune=p, dry_run=d))
    for case_id, source, protect in (
            ('none', {}, False), ('exclude', {'exclude': ['*.log', 'cache/']}, False),
            ('include', {'include': ['*.db', 'conf/**']}, False),
            ('include-protect', {'include': ['*.db']}, True),
            ('both', {'exclude': ['tmp'], 'include': ['a']}, False),
            ('empty-include', {'include': []}, True),
    ):
        area.call(f'filter-args-{case_id}', 'homelab_backup.storage.build_path_filter_args',
                  {'source': source, 'protect_destination_dirs': protect},
                  lambda s=source, p=protect: storage.build_path_filter_args(
                      s, protect_destination_dirs=p))
    for value in ('/srv/repo', 'local:/srv/repo', 'local:relative', 'rclone:x:y',
                  's3:host/bucket', '/a/../b', None, 5):
        area.call(f'local-repository-{value!r}', 'homelab_backup.storage._local_repository_path',
                  {'repository': value},
                  lambda v=value: (lambda p: str(p) if p is not None else None)(
                      storage._local_repository_path(v)))
    stats = (
        'Number of files: 10 (reg: 8, dir: 2)\n'
        'Number of created files: 1,234 (reg: 1,000, dir: 234)\n'
        'Total file size: 5,678,901 bytes\n'
    )
    for case_id, output in (('ok', stats), ('no-commas', stats.replace(',', '')),
                            ('created-zero', 'Number of created files: 0\nTotal file size: 0 bytes\n'),
                            ('missing-size', 'Number of created files: 3\n'),
                            ('localised', 'Number of created files: 1.234\nTotal file size: 5 bytes\n')):
        area.call(f'filtered-size-{case_id}', 'homelab_backup.storage._parse_filtered_size_stats',
                  {'output': output}, lambda o=output: storage._parse_filtered_size_stats(
                      o, {'id': 'data'}))

    class Result:
        def __init__(self, stdout):
            self.stdout = stdout
    for case_id, output in (('ok', '12345\t/src\n'), ('empty', ''), ('text', 'x /src'),
                            ('negative', '-1\t/src'), ('spaces', '  42  /src')):
        area.call(f'du-size-{case_id}', 'homelab_backup.storage._parse_du_size',
                  {'stdout': output}, lambda o=output: storage._parse_du_size(Result(o), 'vol'))
    show = (
        '@/srv/data\n\tName: \t\t\tdata\n\tUUID: \t\t\t0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0\n'
        '\tParent UUID: \t\t-\n\tReceived UUID: \t\t-\n\tFlags: \t\t\t-\n'
        '\tSubvolume ID: \t\t256\n'
    )
    for case_id, output in (
            ('plain', show),
            ('readonly-snapshot', show.replace('Parent UUID: \t\t-',
                                               'Parent UUID: \t\tAABBCCDD-EEFF-0011-2233-445566778899')
             .replace('Flags: \t\t\t-', 'Flags: \t\t\treadonly')),
            ('missing-id', show.replace('\tSubvolume ID: \t\t256\n', '')),
            ('zero-id', show.replace('256', '0')),
            ('bad-uuid', show.replace('0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0', 'xyz')),
            ('no-uuid', show.replace('0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0', '-')),
            ('flags-multiple', show.replace('Flags: \t\t\t-', 'Flags: \t\t\tnoatime readonly')),
    ):
        area.call(f'subvolume-show-{case_id}', 'homelab_backup.btrfs_snapshot._parse_subvolume_show',
                  {'path': '/srv/data', 'output': output},
                  lambda o=output: btrfs_snapshot._parse_subvolume_show('/srv/data', o))
    for text in ('ERROR: Not a Btrfs subvolume: x', 'not a subvolume', 'not btrfs subvolume',
                 'is not a btrfs filesystem', 'not a btrfs subvolumes', ''):
        area.call(f'not-subvolume-{text!r}', 'homelab_backup.btrfs_snapshot._is_not_subvolume_error',
                  {'output': text}, lambda t=text: btrfs_snapshot._is_not_subvolume_error(t))
    entry = {
        'phase': 'ready', 'source_id': 'data', 'source_path': '/srv/data',
        'source_subvolume_id': 256, 'source_uuid': '0b1c2d3e-4f50-6172-8394-a5b6c7d8e9f0',
        'filesystem_uuid': '11111111-2222-3333-4444-555555555555',
        'workspace_anchor': '/srv', 'workspace_path': '/srv/.homelab-backup-snapshots',
        'snapshot_path': '/srv/.homelab-backup-snapshots/demo-' + 'a' * 32 + '-data',
        'snapshot_subvolume_id': 300, 'snapshot_uuid': 'abcdefab-cdef-abcd-efab-cdefabcdefab',
    }
    for case_id, change in (
            ('ready-ok', {}), ('creating-ok', {'phase': 'creating', 'snapshot_subvolume_id': None,
                                               'snapshot_uuid': None}),
            ('creating-with-id', {'phase': 'creating'}), ('deleting-ok', {'phase': 'deleting'}),
            ('bad-phase', {'phase': 'done'}), ('ready-no-id', {'snapshot_subvolume_id': None}),
            ('bool-id', {'source_subvolume_id': True}), ('zero-id', {'source_subvolume_id': 0}),
            ('short-uuid', {'source_uuid': 'abc'}), ('bad-source-id', {'source_id': '-x'}),
            ('empty-anchor', {'workspace_anchor': ''}), ('extra-field', {'x': 1}),
    ):
        value = {**entry, **change}
        area.call(f'btrfs-entry-{case_id}', 'homelab_backup.btrfs_snapshot._validate_state_entry',
                  {'entry': value}, lambda v=value: btrfs_snapshot._validate_state_entry(v))
    for value in ('demo/20260714-030000-000000001', 'demo/20260714-030000-00000001',
                  '/demo/20260714-030000-000000001', 'demo', 'bad name/20260714-030000-000000001',
                  'demo/20260714-030000-000000001/x', 'demo/../20260714-030000-000000001',
                  'demo//20260714-030000-000000001'):
        area.call(f'restore-target-{value!r}', 'homelab_backup.restore._parse_restore_target',
                  {'value': value}, lambda v=value: list(restore._parse_restore_target(v)))
    from homelab_backup import upgrade
    digest = 'a' * 64
    for case_id, text in (
            ('ok', f'{digest}  homelab-backup-1.2.3.tar.gz\n'),
            ('no-newline', f'{digest}  homelab-backup-1.2.3.tar.gz'),
            ('two-records', f'{digest}  homelab-backup-1.2.3.tar.gz\n{digest}  x.tar.gz\n'),
            ('uppercase-digest', f'{digest.upper()}  homelab-backup-1.2.3.tar.gz\n'),
            ('one-space', f'{digest} homelab-backup-1.2.3.tar.gz\n'),
            ('prerelease', f'{digest}  homelab-backup-1.2.3-rc1.tar.gz\n'),
            ('double-newline', f'{digest}  homelab-backup-1.2.3.tar.gz\n\n'),
            ('leading-zero-version', f'{digest}  homelab-backup-01.002.3.tar.gz\n'),
    ):
        def parse(text=text):
            match = upgrade.CHECKSUM_RE.fullmatch(text)
            if match is None:
                return None
            digest_value, root_name, *version = match.groups()
            return {'digest': digest_value, 'root_name': root_name,
                    'version': [int(part) for part in version]}
        area.call(f'checksum-record-{case_id}', 'homelab_backup.upgrade.CHECKSUM_RE.fullmatch',
                  {'text': text}, parse,
                  note='upgrade._latest_release raises "release SHA256SUMS is not a single '
                       'homelab-backup archive record" when this is None')
    nested = {'service': 'demo', 'actions': {
        'backup': {'before': [{'name': 'b'}], 'after': [{'name': 'a'}]},
        'restore': {'after': [{'name': 'r'}]}}}
    legacy = {'service': 'demo', 'actions': {'before': [{'name': 'b'}], 'finally': [{'name': 'f'}]},
              'consistency': {'mode': 'hooks', 'before': ['x']}}
    for case_id, m in (('nested', nested), ('legacy', legacy), ('none', {'service': 'demo'})):
        area.call(f'action-style-{case_id}', 'homelab_backup.actions.action_style',
                  {'manifest': m}, lambda m=m: actions.action_style(m))
        area.call(f'legacy-messages-{case_id}', 'homelab_backup.actions.legacy_action_messages',
                  {'manifest': m}, lambda m=m: actions.legacy_action_messages(m))
        for operation in ('backup', 'restore'):
            for phase in ('before', 'after', 'finally'):
                area.call(f'action-entries-{case_id}-{operation}-{phase}',
                          'homelab_backup.actions.action_entries',
                          {'manifest': m, 'operation': operation, 'phase': phase},
                          lambda m=m, o=operation, p=phase: actions.action_entries(m, o, p))
    error = RuntimeError('first line\nsecond\x00line')
    common.add_exception_note(error, 'note one')
    common.add_exception_note(error, 'note two')
    area.call('failure-environment', 'homelab_backup.actions.failure_environment',
              {'error_type': 'RuntimeError', 'error': 'first line\nsecond\x00line',
               'notes': ['note one', 'note two'], 'phase': 'staging'},
              lambda: actions.failure_environment({'service': 'demo'}, error=error,
                                                  phase='staging'))
    long_error = ValueError('x' * 5000)
    area.call('failure-environment-truncated', 'homelab_backup.actions.failure_environment',
              {'error_type': 'ValueError', 'error': 'x' * 5000, 'phase': 'restic'},
              lambda: actions.failure_environment({'service': 'demo'}, error=long_error,
                                                  phase='restic'))
    for case_id, m in (('plain', {'service': 'demo'}), ('named', {'service': 'demo', 'name': 'Demo'}),
                       ('same-name', {'service': 'demo', 'name': 'demo'}), ('unnamed', {})):
        area.call(f'service-label-{case_id}', 'homelab_backup.manifest.service_label',
                  {'manifest': m}, lambda m=m: manifest.service_label(m))
    for case_id, m in (
            ('default', {'_dir': '/srv/stacks/demo'}),
            ('files-and-env', {'_dir': '/srv/stacks/demo',
                               'compose': {'files': ['a.yaml', '/abs/b.yaml', '../c.yaml'],
                                           'env_file': '.env'}})):
        area.call(f'compose-control-paths-{case_id}', 'homelab_backup.manifest.compose_control_paths',
                  {'manifest': m}, lambda m=m: [str(p) for p in manifest.compose_control_paths(m)])
    for case_id, m in (('files', {'consistency': {'mode': 'files'}}),
                       ('default', {}), ('not-mapping', {'consistency': 'files'}),
                       ('null', {'consistency': None})):
        area.call(f'requires-docker-{case_id}', 'homelab_backup.manifest.requires_docker',
                  {'manifest': m}, lambda m=m: manifest.requires_docker(m))
    write_area(area)


def main():
    if os.geteuid() != 0:
        raise SystemExit('generate.py must run as root inside the parity container')
    for key in ('HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE',):
        os.environ.pop(key, None)
    gen_common()
    gen_security()
    gen_state()
    gen_inventory()
    gen_restore_plan()
    gen_schedule()
    gen_manifest()
    gen_config()
    for path in (FIXTURE_ROOT, CONFIG_DIR):
        if path.exists():
            shutil.rmtree(path)


if __name__ == '__main__':
    main()
