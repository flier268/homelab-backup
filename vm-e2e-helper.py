#!/usr/bin/env python3
"""Helpers for vm-guest-e2e.sh (stdlib only; run as root in the test VM).

  tree ROOT [--only PREFIX] [--drop PREFIX]... [--skip-types T,...]
        Print a canonical JSON description of the tree under ROOT: type,
        mode, numeric owner, size, content hash, symlink target, rdev,
        xattrs (POSIX ACLs included as system.posix_acl_*), hardlink groups
        and file mtimes. --only keeps PREFIX and everything below it;
        --drop removes PREFIX and everything below it.
  tree-diff A.json B.json [--ignore-types T,...] [--ignore-root]
        Compare two tree descriptions; print differences, exit 1 if any.
  json-diff A.json B.json [--ignore KEY]...
        Compare two JSON documents recursively, ignoring the named keys at
        any depth; print differences, exit 1 if any.
  status-norm FILE
        Parse "backupctl status" stdout (one JSON object per line) and print
        it as one sorted JSON document without per-run fields.
  pty-run --input TEXT [--timeout S] -- CMD...
        Run CMD on a new pseudo-terminal, type TEXT into it, echo its
        output, exit with its status.
"""
import argparse
import hashlib
import json
import os
import pty
import select
import signal
import stat
import sys
import time


def _kind(mode):
    for test, name in (
        (stat.S_ISREG, 'file'), (stat.S_ISDIR, 'dir'), (stat.S_ISLNK, 'symlink'),
        (stat.S_ISFIFO, 'fifo'), (stat.S_ISSOCK, 'socket'),
        (stat.S_ISCHR, 'chardev'), (stat.S_ISBLK, 'blockdev'),
    ):
        if test(mode):
            return name
    return 'unknown'


def _xattrs(path):
    try:
        names = os.listxattr(path, follow_symlinks=False)
    except OSError:
        return {}
    values = {}
    for name in sorted(names):
        try:
            values[name] = os.getxattr(path, name, follow_symlinks=False).hex()
        except OSError as err:
            values[name] = f'<error {err.errno}>'
    return values


def _sha256(path):
    digest = hashlib.sha256()
    with open(path, 'rb') as source:
        for chunk in iter(lambda: source.read(1 << 20), b''):
            digest.update(chunk)
    return digest.hexdigest()


def _selected(relative, only, drops):
    if only and not (relative == '.' or relative == only
                     or relative.startswith(only + '/')):
        return False
    return not any(relative == d or relative.startswith(d + '/') for d in drops)


def tree(root, only=None, drops=(), skip_types=()):
    entries = {}
    inodes = {}
    root_stat = os.lstat(root)
    paths = [('.', root)]
    if stat.S_ISDIR(root_stat.st_mode):
        for directory, dirnames, filenames in os.walk(root):
            dirnames.sort()
            for name in sorted(dirnames + filenames):
                full = os.path.join(directory, name)
                paths.append((os.path.relpath(full, root), full))
    for relative, full in sorted(paths):
        if not _selected(relative, only, drops):
            continue
        info = os.lstat(full)
        kind = _kind(info.st_mode)
        if kind in skip_types:
            continue
        entry = {
            'type': kind,
            'mode': oct(stat.S_IMODE(info.st_mode)),
            'uid': info.st_uid,
            'gid': info.st_gid,
            'xattrs': _xattrs(full),
        }
        if kind == 'file':
            entry['size'] = info.st_size
            entry['sha256'] = _sha256(full)
            entry['mtime'] = int(info.st_mtime)
            if info.st_nlink > 1:
                inodes.setdefault((info.st_dev, info.st_ino), []).append(relative)
        elif kind == 'symlink':
            entry['target'] = os.readlink(full)
            entry['mtime'] = int(info.st_mtime)
        elif kind in ('chardev', 'blockdev'):
            entry['rdev'] = [os.major(info.st_rdev), os.minor(info.st_rdev)]
        entries[relative] = entry
    for group in inodes.values():
        if len(group) > 1:
            for relative in group:
                entries[relative]['hardlink_group'] = sorted(group)
    return entries


def tree_diff(left, right, ignore_types=(), ignore_root=False):
    problems = []
    for relative in sorted(set(left) | set(right)):
        if ignore_root and relative == '.':
            continue
        a, b = left.get(relative), right.get(relative)
        if a is not None and a['type'] in ignore_types:
            a = None if b is None else a
        if b is not None and b['type'] in ignore_types:
            b = None if a is None else b
        if a is None and b is None:
            continue
        if a is None:
            problems.append(f'only in second: {relative} ({b["type"]})')
            continue
        if b is None:
            problems.append(f'only in first: {relative} ({a["type"]})')
            continue
        for key in sorted(set(a) | set(b)):
            if key == 'mtime' and a['type'] == 'dir':
                continue
            if a.get(key) != b.get(key):
                problems.append(
                    f'{relative}: {key} differs: {a.get(key)!r} != {b.get(key)!r}'
                )
    return problems


def json_diff(left, right, ignore, path='$'):
    problems = []
    if isinstance(left, dict) and isinstance(right, dict):
        for key in sorted(set(left) | set(right)):
            if key in ignore:
                continue
            if key not in left:
                problems.append(f'{path}.{key}: only in second: {right[key]!r}')
            elif key not in right:
                problems.append(f'{path}.{key}: only in first: {left[key]!r}')
            else:
                problems += json_diff(left[key], right[key], ignore, f'{path}.{key}')
    elif isinstance(left, list) and isinstance(right, list):
        if len(left) != len(right):
            problems.append(f'{path}: length {len(left)} != {len(right)}')
        for index, (a, b) in enumerate(zip(left, right)):
            problems += json_diff(a, b, ignore, f'{path}[{index}]')
    elif left != right or type(left) is not type(right):
        problems.append(f'{path}: {left!r} != {right!r}')
    return problems


STATUS_VOLATILE = ('last_success_age_seconds',)


def status_norm(text):
    rows = []
    for line in text.splitlines():
        line = line.strip()
        if not line.startswith('{'):
            continue
        row = json.loads(line)
        for key in STATUS_VOLATILE:
            row.pop(key, None)
        rows.append(row)
    return sorted(rows, key=lambda row: row.get('service', ''))


def pty_run(text, timeout, command):
    pid, fd = pty.fork()
    if pid == 0:
        try:
            os.execvp(command[0], command)
        finally:
            os._exit(127)
    # Give the child a moment to print its first prompt, then type each line
    # with a short pause so line-oriented reads see them one at a time.
    deadline = time.monotonic() + timeout
    # A line holding only Ctrl-D is typed without a newline: it ends a
    # pasted key (EOF for the reader) and leaves nothing behind for the
    # next prompt.
    pending = [line if line == '\x04' else line + '\n' for line in text.split('\n')] if text else []
    next_write = time.monotonic() + 1.0
    status = None
    while True:
        now = time.monotonic()
        if now > deadline:
            os.kill(pid, signal.SIGKILL)
            print('\npty-run: timeout', file=sys.stderr)
        wait = 0.2
        ready, _, _ = select.select([fd], [], [], wait)
        if ready:
            try:
                data = os.read(fd, 65536)
            except OSError:
                data = b''
            if data:
                sys.stdout.buffer.write(data)
                sys.stdout.flush()
        if pending and time.monotonic() >= next_write:
            os.write(fd, pending.pop(0).encode())
            next_write = time.monotonic() + 0.5
        done, raw = os.waitpid(pid, os.WNOHANG)
        if done:
            status = raw
            break
    try:
        while True:
            ready, _, _ = select.select([fd], [], [], 0.1)
            if not ready:
                break
            data = os.read(fd, 65536)
            if not data:
                break
            sys.stdout.buffer.write(data)
    except OSError:
        pass
    sys.stdout.flush()
    return os.waitstatus_to_exitcode(status)


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest='cmd', required=True)
    p = sub.add_parser('tree')
    p.add_argument('root')
    p.add_argument('--only')
    p.add_argument('--drop', action='append', default=[])
    p.add_argument('--skip-types', default='')
    p = sub.add_parser('tree-diff')
    p.add_argument('left')
    p.add_argument('right')
    p.add_argument('--ignore-types', default='')
    p.add_argument('--ignore-root', action='store_true')
    p = sub.add_parser('json-diff')
    p.add_argument('left')
    p.add_argument('right')
    p.add_argument('--ignore', action='append', default=[])
    p = sub.add_parser('status-norm')
    p.add_argument('file')
    p = sub.add_parser('pty-run')
    p.add_argument('--input', default='')
    p.add_argument('--timeout', type=float, default=300)
    p.add_argument('command', nargs=argparse.REMAINDER)
    args = parser.parse_args()

    if args.cmd == 'tree':
        skip = tuple(filter(None, args.skip_types.split(',')))
        json.dump(tree(args.root, args.only, args.drop, skip), sys.stdout,
                  indent=1, sort_keys=True)
        print()
        return 0
    if args.cmd == 'tree-diff':
        with open(args.left, encoding='utf-8') as a, open(args.right, encoding='utf-8') as b:
            problems = tree_diff(
                json.load(a), json.load(b),
                tuple(filter(None, args.ignore_types.split(','))),
                args.ignore_root,
            )
    elif args.cmd == 'json-diff':
        with open(args.left, encoding='utf-8') as a, open(args.right, encoding='utf-8') as b:
            problems = json_diff(json.load(a), json.load(b), set(args.ignore))
    elif args.cmd == 'status-norm':
        with open(args.file, encoding='utf-8') as source:
            json.dump(status_norm(source.read()), sys.stdout, indent=1, sort_keys=True)
        print()
        return 0
    else:
        command = args.command[1:] if args.command[:1] == ['--'] else args.command
        return pty_run(args.input, args.timeout, command)
    for line in problems:
        print(f'  {line}')
    return 1 if problems else 0


if __name__ == '__main__':
    sys.exit(main())
