#!/usr/local/bin/python3 -I
"""Scripted stand-in for an external tool (restic, docker, btrfs, ...).

Installed by entry.sh as a copy at /usr/local/sbin/<tool> (and
/usr/local/bin/parity-action); the tool name is the basename of argv[0].
Everything it needs comes
from fixed absolute paths, never from the environment, because backupctl
replaces the environment for some children (Compose, actions).

* rules:  /parity-run/fakes.json   (written by the runner per scenario)
* log:    /parity-run/calls.jsonl  (one JSON object per invocation)

A rule matches on the tool name plus optional ``prefix`` (argv[1:] starts
with these tokens), ``contains`` (all tokens present anywhere) and
``regex`` (searched in the space-joined argv). The first matching rule
wins; ``times`` limits how often a rule may fire. The selected rule gives
``exit``, ``stdout``, ``stderr`` and ``effects``.

With tool name ``rsync`` (or a rule with ``exec``) the fake logs and then
execs the real binary, so real rsync runs against real temp trees.
"""
import fcntl
import json
import os
import re
import shutil
import stat
import sys

RUN = '/parity-run'
RULES = f'{RUN}/fakes.json'
LOG = f'{RUN}/calls.jsonl'
COUNTERS = f'{RUN}/fake-counters.json'
TREES = f'{RUN}/trees'
REAL = {'rsync': '/usr/bin/rsync'}
FD_RE = re.compile(r'/proc/self/fd/(\d+)')
SMALL = 16384


def _base_env():
    try:
        with open(f'{RUN}/base-env.json', encoding='utf-8') as handle:
            return json.load(handle)
    except OSError:
        return {}


def _env_diff():
    base = _base_env()
    current = dict(os.environ)
    diff = []
    for key in sorted(set(base) | set(current)):
        if key == 'PWD':
            # Go's exec.Cmd adds PWD=Dir when Dir is set; Python does not.
            # The working directory itself is logged as "cwd".
            continue
        if key not in current:
            diff.append(f'-{key}')
        elif base.get(key) != current[key]:
            diff.append(f'+{key}={current[key]}')
    return diff


def _fd_info(argv):
    info = []
    for token in argv:
        for match in FD_RE.finditer(token):
            number = match.group(1)
            try:
                target = os.readlink(f'/proc/self/fd/{number}')
            except OSError:
                target = '<closed>'
            info.append(f'{match.group(0)} -> {target}')
    return info


def tree(root):
    """Describe a tree: relative path, type, mode, owner, small contents."""
    entries = []
    root = os.path.abspath(root)

    def visit(path, relative):
        try:
            metadata = os.lstat(path)
        except FileNotFoundError:
            return
        mode = stat.S_IMODE(metadata.st_mode)
        entry = {
            'path': relative,
            'mode': f'{mode:04o}',
            'owner': f'{metadata.st_uid}:{metadata.st_gid}',
        }
        if stat.S_ISDIR(metadata.st_mode):
            entry['type'] = 'd'
            entries.append(entry)
            for name in sorted(os.listdir(path)):
                visit(os.path.join(path, name),
                      name if relative == '.' else f'{relative}/{name}')
            return
        if stat.S_ISLNK(metadata.st_mode):
            entry['type'] = 'l'
            entry['target'] = os.readlink(path)
        elif stat.S_ISREG(metadata.st_mode):
            entry['type'] = 'f'
            entry['size'] = metadata.st_size
            if metadata.st_nlink > 1:
                entry['nlink'] = metadata.st_nlink
            if metadata.st_size <= SMALL:
                with open(path, 'rb') as handle:
                    data = handle.read()
                try:
                    entry['content'] = data.decode('utf-8')
                except UnicodeDecodeError:
                    entry['content_hex'] = data.hex()
        elif stat.S_ISFIFO(metadata.st_mode):
            entry['type'] = 'p'
        elif stat.S_ISSOCK(metadata.st_mode):
            entry['type'] = 's'
        elif stat.S_ISCHR(metadata.st_mode) or stat.S_ISBLK(metadata.st_mode):
            entry['type'] = 'c' if stat.S_ISCHR(metadata.st_mode) else 'b'
            entry['rdev'] = f'{os.major(metadata.st_rdev)},{os.minor(metadata.st_rdev)}'
        else:
            entry['type'] = '?'
        entries.append(entry)

    visit(root, '.')
    return entries


def _option_value(argv, option):
    for index, token in enumerate(argv):
        if token == option and index + 1 < len(argv):
            return argv[index + 1]
        if token.startswith(option + '='):
            return token.split('=', 1)[1]
    return None


def _bind_source(argv, destination):
    for index, token in enumerate(argv):
        if token == '--mount' and index + 1 < len(argv):
            fields = dict(
                item.split('=', 1) for item in argv[index + 1].split(',')
                if '=' in item
            )
            if fields.get('type') == 'bind' and fields.get('dst') == destination:
                return fields.get('src')
    return None


def _resolve_location(argv, spec):
    if spec == 'cwd':
        return os.getcwd()
    if spec.startswith('option:'):
        return _option_value(argv, spec.split(':', 1)[1])
    if spec.startswith('bind:'):
        return _bind_source(argv, spec.split(':', 1)[1])
    if spec.startswith('arg:'):
        index = int(spec.split(':', 1)[1])
        return argv[index] if -len(argv) <= index < len(argv) else None
    if spec.startswith('/'):
        return spec
    raise ValueError(f'unknown location {spec!r}')


def _copy_tree(source, destination):
    os.makedirs(destination, exist_ok=True)
    for name in sorted(os.listdir(source)):
        src = os.path.join(source, name)
        dst = os.path.join(destination, name)
        metadata = os.lstat(src)
        if stat.S_ISDIR(metadata.st_mode):
            if not os.path.isdir(dst):
                os.mkdir(dst)
            _copy_tree(src, dst)
        elif stat.S_ISLNK(metadata.st_mode):
            os.symlink(os.readlink(src), dst)
        elif stat.S_ISFIFO(metadata.st_mode):
            os.mkfifo(dst)
        else:
            shutil.copyfile(src, dst, follow_symlinks=False)
        os.chown(dst, metadata.st_uid, metadata.st_gid, follow_symlinks=False)
        if not stat.S_ISLNK(metadata.st_mode):
            os.chmod(dst, stat.S_IMODE(metadata.st_mode))
    metadata = os.stat(source)  # follows /proc/self/fd/N to the directory
    os.chown(destination, metadata.st_uid, metadata.st_gid)
    os.chmod(destination, stat.S_IMODE(metadata.st_mode))


def _apply_effects(argv, effects, record):
    for effect in effects or []:
        kind = effect['kind']
        location = _resolve_location(argv, effect.get('at', 'cwd'))
        if kind == 'record_tree':
            record.setdefault('trees', []).append({
                'at': effect.get('at', 'cwd'),
                'root': location,
                'entries': tree(location) if location else None,
            })
        elif kind == 'copy_tree':
            _copy_tree(os.path.join(TREES, effect['tree']), location)
        elif kind == 'copy_path':
            # e.g. a fake `btrfs subvolume snapshot -r SRC DST`
            _copy_tree(_resolve_location(argv, effect['from']), location)
        elif kind == 'mkdir':
            os.makedirs(location, exist_ok=True)
        elif kind == 'remove':
            if os.path.isdir(location) and not os.path.islink(location):
                shutil.rmtree(location)
            elif os.path.lexists(location):
                os.unlink(location)
        elif kind == 'write':
            with open(location, 'w', encoding='utf-8') as handle:
                handle.write(effect.get('content', ''))
        else:
            raise ValueError(f'unknown effect {kind!r}')


def _matches(rule, tool, args):
    if rule.get('tool') != tool:
        return False
    prefix = rule.get('prefix')
    if prefix is not None and args[:len(prefix)] != prefix:
        return False
    contains = rule.get('contains')
    if contains is not None and not all(token in args for token in contains):
        return False
    regex = rule.get('regex')
    if regex is not None and re.search(regex, ' '.join(args)) is None:
        return False
    return True


def _select(tool, args):
    with open(RULES, encoding='utf-8') as handle:
        rules = json.load(handle)
    with open(COUNTERS, 'a+', encoding='utf-8') as counter_file:
        fcntl.flock(counter_file, fcntl.LOCK_EX)
        counter_file.seek(0)
        raw = counter_file.read()
        counters = json.loads(raw) if raw.strip() else {}
        for index, rule in enumerate(rules):
            if not _matches(rule, tool, args):
                continue
            used = counters.get(str(index), 0)
            if rule.get('times') is not None and used >= rule['times']:
                continue
            counters[str(index)] = used + 1
            counter_file.seek(0)
            counter_file.truncate()
            counter_file.write(json.dumps(counters))
            return index, rule
    return None, {}


def main():
    tool = os.path.basename(sys.argv[0])
    args = sys.argv[1:]
    index, rule = _select(tool, args)
    record = {
        'tool': tool,
        'argv': args,
        'cwd': os.getcwd(),
        'uid': os.getuid(),
        'gid': os.getgid(),
        'groups': sorted(os.getgroups()),
        'env': _env_diff(),
        'fds': _fd_info(args),
        'rule': index,
        'stdin_tty': os.isatty(0),
    }
    try:
        _apply_effects(args, rule.get('effects'), record)
    except Exception as err:  # noqa: BLE001 - surfaced in the golden
        record['effect_error'] = f'{type(err).__name__}: {err}'
    with open(LOG, 'a', encoding='utf-8') as log:
        fcntl.flock(log, fcntl.LOCK_EX)
        log.write(json.dumps(record) + '\n')
    real = rule.get('exec') or REAL.get(tool)
    if real and not rule.get('no_exec'):
        sys.stdout.flush()
        os.execv(real, [tool, *args])
    if rule.get('stdout_arg') is not None:
        sys.stdout.write(args[rule['stdout_arg']] + '\n')
    sys.stdout.write(rule.get('stdout', ''))
    if rule.get('stdout_repeat'):
        text, count = rule['stdout_repeat']
        sys.stdout.write(text * count)
    sys.stdout.write(rule.get('stdout_suffix', ''))
    sys.stderr.write(rule.get('stderr', ''))
    sys.stdout.flush()
    sys.stderr.flush()
    raise SystemExit(rule.get('exit', 0))


if __name__ == '__main__':
    main()
