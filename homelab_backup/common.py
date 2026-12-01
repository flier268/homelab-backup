import datetime as dt
import fcntl
import os
import shlex
import stat
import subprocess
import sys
import time
from pathlib import Path

import yaml


# Archive mode without -D: sockets, FIFOs and device nodes are skipped (rsync
# reports each one) instead of being copied or failing the whole backup.
RSYNC_ARCHIVE = '-rlptgoHAX'
MIN_FREE_BYTES = 1024**3


def format_bytes(value):
    amount = float(value)
    for unit in ('B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'):
        if amount < 1024 or unit == 'PiB':
            return f'{amount:.2f} {unit}'
        amount /= 1024


def format_remediable_error(context, error):
    message = f'{context}: {error}'
    command = getattr(error, 'suggested_command', None)
    if command:
        message += f'\n    suggested fix: {shlex.join(command)}'
    else:
        action = getattr(error, 'suggested_action', None)
        if action:
            message += f'\n    suggested action: {action}'
    return message


def die(msg):
    print(f'ERROR: {msg}', file=sys.stderr)
    raise SystemExit(1)


class CommandError(RuntimeError):
    def __init__(self, cmd, returncode, cwd=None, stdout='', stderr=''):
        self.cmd = [str(x) for x in cmd]
        self.returncode = returncode
        self.cwd = str(cwd) if cwd else None
        self.stdout = stdout or ''
        self.stderr = stderr or ''
        self.reported = False
        super().__init__(f'command failed with exit code {returncode}')


def _print_command_failure(err, *, context=None):
    err.reported = True
    if context:
        print(f'ERROR: {context}', file=sys.stderr)
    print(f'ERROR: command exited with status {err.returncode}', file=sys.stderr)
    if err.cwd:
        print(f'  working directory: {err.cwd}', file=sys.stderr)
    print('  command: ' + ' '.join(shlex.quote(x) for x in err.cmd), file=sys.stderr)
    if err.stderr.strip():
        print('  stderr:', file=sys.stderr)
        for line in err.stderr.rstrip().splitlines():
            print(f'    {line}', file=sys.stderr)
    if err.stdout.strip():
        print('  stdout:', file=sys.stderr)
        for line in err.stdout.rstrip().splitlines():
            print(f'    {line}', file=sys.stderr)


class FailureSummary:
    def __init__(self):
        self.items = []

    def append(self, operation, error):
        self.items.append((operation, error))

    def record_exception(
            self, operation, error, *, message, command_context=None,
            summary_error=None,
    ):
        if command_context is not None and isinstance(error, CommandError):
            _print_command_failure(error, context=command_context)
        else:
            print(message.format(error=error), file=sys.stderr)
        self.append(operation, summary_error or str(error))

    def has_failures(self):
        return bool(self.items)

    def raise_if_any(self, title):
        if not self.items:
            return
        print(f'\n{title}', file=sys.stderr)
        for operation, error in self.items:
            print(f'  - {operation}: {error}', file=sys.stderr)
        raise SystemExit(1)


def add_exception_note(error, note):
    """Attach context to an exception on every supported Python version."""
    add_note = getattr(error, 'add_note', None)
    if callable(add_note):
        add_note(note)
        return
    notes = getattr(error, '__notes__', None)
    if notes is None:
        notes = []
        error.__notes__ = notes
    notes.append(note)


def run_cleanup(action, context):
    """Run cleanup without replacing an exception already in flight."""
    primary_error = sys.exc_info()[1]
    try:
        action()
    except Exception as cleanup_error:
        if primary_error is None:
            raise
        message = f'{context} cleanup also failed'
        if isinstance(cleanup_error, CommandError):
            _print_command_failure(cleanup_error, context=message)
        else:
            print(
                f'ERROR: {message}: {type(cleanup_error).__name__}: {cleanup_error}',
                file=sys.stderr,
            )
        add_exception_note(
            primary_error,
            f'{message}: {type(cleanup_error).__name__}: {cleanup_error}',
        )


def run(cmd, *, cwd=None, env=None, check=True, capture=False, pass_fds=()):
    printable = ' '.join(shlex.quote(str(x)) for x in cmd)
    print('+', printable)
    must_capture = capture or check
    result = subprocess.run(
        cmd, cwd=cwd, env=env, check=False, text=True,
        capture_output=must_capture, pass_fds=pass_fds,
    )
    if check and result.returncode != 0:
        raise CommandError(cmd, result.returncode, cwd=cwd, stdout=result.stdout, stderr=result.stderr)
    if must_capture and not capture:
        if result.stdout:
            print(result.stdout, end='')
        if result.stderr:
            print(result.stderr, end='', file=sys.stderr)
    return result


def load_yaml(path, *, protected=False):
    if protected:
        from .security import read_control_text
        content = read_control_text(path)
        return yaml.safe_load(content) or {}
    with open(path, encoding='utf-8') as f:
        return yaml.safe_load(f) or {}


def restic_env(c):
    from .security import lexical_absolute, validate_control_file

    password_file = validate_control_file(lexical_absolute(c['password_file']))
    rclone_config = validate_control_file(lexical_absolute(c['rclone_config']))
    env = os.environ.copy()
    env.update({
        'RESTIC_REPOSITORY': c['repository'],
        'RESTIC_PASSWORD_FILE': str(password_file),
        'RESTIC_CACHE_DIR': c['cache_root'],
        'RCLONE_CONFIG': str(rclone_config),
    })
    bwlimit = (c.get('rclone') or {}).get('bwlimit')
    if bwlimit:
        env['RCLONE_BWLIMIT'] = str(bwlimit)
    return env


def clear_stale_restic_locks(c):
    """Remove stale restic locks once our own flock is held.

    Deliberately runs plain ``restic unlock`` (never ``--remove-all``): restic
    only deletes locks whose owner is gone or that are older than its stale
    threshold, so a live backup from another host is never broken. A failure
    is reported but does not abort the caller; the real restic command will
    surface any lasting repository problem.
    """
    try:
        run(['restic', 'unlock'], env=restic_env(c))
        return True
    except Exception as err:  # noqa: BLE001 - best effort by design
        print(
            f'WARNING: could not clear stale restic locks: '
            f'{type(err).__name__}: {err}',
            file=sys.stderr,
        )
        return False


def global_lock_holder(path):
    """Describe who holds the global lock, without blocking or writing.

    Returns None when the lock file is missing or no other process holds it;
    otherwise ``{'pid': int|None, 'started': str|None}`` parsed from the
    ``pid=... started=...`` line GlobalLock writes. Never creates the file.
    """
    try:
        fd = os.open(
            path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC,
        )
    except FileNotFoundError:
        return None
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return None
        try:
            fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            fcntl.flock(fd, fcntl.LOCK_UN)
            return None
        content = os.read(fd, 4096).decode('utf-8', errors='replace')
    finally:
        os.close(fd)
    fields = dict(
        item.split('=', 1) for item in content.split() if '=' in item
    )
    pid = fields.get('pid')
    return {
        'pid': int(pid) if pid and pid.isdigit() else None,
        'started': fields.get('started'),
    }


RUN_DUE_LOCK_RETRIES = 3
LOCK_RETRY_SECONDS = 0.1


def lock_retry_sleep(seconds):
    time.sleep(seconds)


class GlobalLock:
    """Process-wide backup lock; reentrant within one process.

    With ``nonblocking=True`` a busy lock is retried ``retries`` more times,
    ``LOCK_RETRY_SECONDS`` apart, before giving up (``__enter__`` -> False).
    """
    _held = {}

    def __init__(self, path, nonblocking=False, retries=0):
        self.path = Path(path)
        self.nonblocking = nonblocking
        self.retries = retries
        self.handle = None
        self._key = (os.getpid(), os.path.abspath(self.path))
        self._nested = False

    def __enter__(self):
        from .security import ensure_control_directory

        held = self._held.get(self._key)
        if held is not None:
            held['depth'] += 1
            self._nested = True
            return True
        ensure_control_directory(self.path.parent)
        parent_fd = os.open(
            self.path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
        )
        try:
            fd = os.open(
                self.path.name,
                os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW,
                0o600,
                dir_fd=parent_fd,
            )
        finally:
            os.close(parent_fd)
        os.fchmod(fd, 0o600)
        self.handle = os.fdopen(fd, 'a+', encoding='utf-8')
        flags = fcntl.LOCK_EX | (fcntl.LOCK_NB if self.nonblocking else 0)
        attempt = 0
        while True:
            try:
                fcntl.flock(self.handle.fileno(), flags)
                break
            except BlockingIOError:
                if attempt >= self.retries:
                    self.handle.close()
                    self.handle = None
                    return False
                attempt += 1
                lock_retry_sleep(LOCK_RETRY_SECONDS)
        self.handle.seek(0)
        self.handle.truncate()
        self.handle.write(f'pid={os.getpid()} started={dt.datetime.now().astimezone().isoformat()}\n')
        self.handle.flush()
        self._held[self._key] = {'depth': 1, 'handle': self.handle}
        return True

    def __exit__(self, exc_type, exc, tb):
        held = self._held.get(self._key)
        if held is None:
            return
        held['depth'] -= 1
        if held['depth']:
            return
        self._held.pop(self._key, None)
        handle = held['handle']
        try:
            # Clear the holder line first so a stale pid/started never
            # survives a release.
            handle.seek(0)
            handle.truncate()
            handle.flush()
        finally:
            fcntl.flock(handle.fileno(), fcntl.LOCK_UN)
            handle.close()
