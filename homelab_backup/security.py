import json
import errno
import os
import secrets
import stat
import subprocess
import shutil
from dataclasses import dataclass
from pathlib import Path


MOUNTINFO_PATH = Path('/proc/self/mountinfo')
_DIR_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
ROOT_DIRECTORY_UID = os.stat('/').st_uid
_MOUNTINFO_ESCAPES = {
    r'\040': ' ', r'\011': '\t', r'\012': '\n', r'\134': '\\',
}


def _decode_mountinfo(value):
    for escaped, decoded in _MOUNTINFO_ESCAPES.items():
        value = value.replace(escaped, decoded)
    return value


@dataclass(frozen=True)
class MountRecord:
    mount_id: int
    parent_id: int
    device: str
    filesystem_root: Path
    mount_point: Path
    filesystem_type: str
    source: str


class RemediableValidationError(ValueError):
    def __init__(
            self, message, *, suggested_command=None, suggested_action=None,
    ):
        super().__init__(message)
        if (suggested_command is None) == (suggested_action is None):
            raise ValueError(
                'a remediable validation error needs exactly one suggestion'
            )
        self.suggested_command = (
            None if suggested_command is None
            else tuple(str(item) for item in suggested_command)
        )
        self.suggested_action = suggested_action


def _permission_error(
        message, operation, path, *, owner_uid=0, command_allowed=True,
):
    if not command_allowed:
        return RemediableValidationError(
            message,
            suggested_action=(
                'review this directory manually or relocate the configured '
                f'path; do not automatically modify directory permissions: {path}'
            ),
        )
    if operation == 'chown':
        owner = 'root' if owner_uid == 0 else str(owner_uid)
        command = ('sudo', 'chown', owner, '--', str(path))
    else:
        command = ('sudo', 'chmod', 'go-w', '--', str(path))
    return RemediableValidationError(message, suggested_command=command)


def mount_records(path=None):
    path = MOUNTINFO_PATH if path is None else path
    try:
        lines = Path(path).read_text(encoding='utf-8').splitlines()
    except OSError as err:
        raise RuntimeError(f'cannot inspect mounted filesystems: {err}') from err
    records = []
    for line in lines:
        fields = line.split()
        try:
            separator = fields.index('-')
            record = MountRecord(
                int(fields[0]), int(fields[1]), fields[2],
                Path(_decode_mountinfo(fields[3])),
                Path(_decode_mountinfo(fields[4])),
                fields[separator + 1], _decode_mountinfo(fields[separator + 2]),
            )
        except (ValueError, IndexError) as err:
            raise RuntimeError(
                f'cannot parse mounted filesystems: malformed {path}'
            ) from err
        records.append(record)
    return tuple(records)


def lexical_absolute(path):
    path = Path(path).expanduser()
    if not path.is_absolute():
        raise ValueError(f'path must be absolute: {path}')
    return Path(os.path.normpath(path))


def path_contains(root, path):
    root = lexical_absolute(root)
    path = lexical_absolute(path)
    return path == root or root in path.parents


def paths_overlap(left, right):
    return path_contains(left, right) or path_contains(right, left)


def _components(path):
    path = lexical_absolute(path)
    current = Path('/')
    yield current
    for part in path.parts[1:]:
        current /= part
        yield current


def validate_control_directory(path, *, allow_missing=False, owner_uid=None):
    """Validate every existing component without following symlinks."""
    path = lexical_absolute(path)
    effective_uid = os.geteuid()
    owner_uid = 0 if owner_uid is None else owner_uid
    allowed_owners = {owner_uid}
    if owner_uid == 0 and effective_uid != 0:
        # Sandboxed/user-namespace hosts may expose the host root as an
        # unmapped overflow UID while the process itself remains unprivileged.
        allowed_owners.add(ROOT_DIRECTORY_UID)
    if effective_uid != 0:
        # Unit tests call library functions without the root-only CLI boundary.
        # Production always has effective_uid == 0.
        allowed_owners.add(effective_uid)
    missing = False
    for component in _components(path):
        if missing:
            continue
        try:
            metadata = os.lstat(component)
        except FileNotFoundError:
            if allow_missing:
                missing = True
                continue
            raise ValueError(f'control directory does not exist: {component}')
        if not stat.S_ISDIR(metadata.st_mode):
            raise ValueError(f'control path component is not a real directory: {component}')
        if metadata.st_uid not in allowed_owners:
            raise _permission_error(
                f'control directory is not owned by root: {component}',
                'chown', component, owner_uid=owner_uid,
                command_allowed=False,
            )
        if metadata.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
            if not (
                effective_uid != 0
                and metadata.st_uid == 0
                and metadata.st_mode & stat.S_ISVTX
            ):
                raise _permission_error(
                    f'control directory is group/world writable: {component}',
                    'chmod', component, command_allowed=False,
                )
    return path


def _open_control_file(path, *, require_protected=True, private=False):
    """Open a protected regular file without following its leaf symlink.

    ``private`` additionally refuses files readable by group or others
    (``mode & 0o077``). All checks use fstat on the returned descriptor.
    """
    path = lexical_absolute(path)
    if require_protected:
        validate_control_directory(path.parent)
    parent_fd = os.open(path.parent, _DIR_FLAGS)
    try:
        try:
            fd = os.open(
                path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                dir_fd=parent_fd,
            )
        except FileNotFoundError:
            raise
        except OSError as err:
            if err.errno == errno.ELOOP:
                raise ValueError(f'control file must be a regular file: {path}') from err
            raise ValueError(f'control file could not be opened: {path}: {err}') from err
    finally:
        os.close(parent_fd)
    try:
        metadata = os.fstat(fd)
        if not stat.S_ISREG(metadata.st_mode):
            raise ValueError(f'control file must be a regular file: {path}')
        if require_protected:
            allowed_owners = {0}
            if os.geteuid() != 0:
                allowed_owners.add(os.geteuid())
            if metadata.st_uid not in allowed_owners:
                raise _permission_error(
                    f'control file is not owned by root: {path}',
                    'chown', path,
                )
            if metadata.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
                raise _permission_error(
                    f'control file is group/world writable: {path}',
                    'chmod', path,
                )
        if private and metadata.st_mode & 0o077:
            raise RemediableValidationError(
                f'control file must not be accessible by group/others '
                f'(mode {stat.S_IMODE(metadata.st_mode):04o}): {path}',
                suggested_command=('sudo', 'chmod', '600', '--', str(path)),
            )
    except Exception:
        os.close(fd)
        raise
    return fd


def read_control_text(
        path, *, encoding='utf-8', require_protected=True, private=False,
):
    """Read a protected regular file without following its leaf symlink."""
    fd = _open_control_file(
        path, require_protected=require_protected, private=private,
    )
    with os.fdopen(fd, 'r', encoding=encoding) as source:
        return source.read()


def validate_control_file(path, *, require_protected=True):
    """Validate a regular control file without following its leaf symlink."""
    os.close(_open_control_file(path, require_protected=require_protected))
    return lexical_absolute(path)


def containing_mount(path, records=None):
    path = lexical_absolute(path)
    matches = [
        item for item in (records or mount_records())
        if path == item.mount_point or item.mount_point in path.parents
    ]
    if not matches:
        raise RuntimeError(f'cannot determine filesystem for {path}')
    return max(
        matches,
        key=lambda item: (len(item.mount_point.parts), item.mount_id),
    )


def validate_mount_boundary(root, *, records=None):
    records = tuple(records or mount_records())
    root = lexical_absolute(root)
    anchor = containing_mount(root, records)
    nested = sorted(
        item.mount_point for item in records
        if item.mount_point != anchor.mount_point
        and path_contains(root, item.mount_point)
    )
    if nested:
        raise ValueError(f'nested mount is not supported: {nested[0]}')
    return anchor


def validate_control_root(path, *, allow_missing=False, records=None):
    path = lexical_absolute(path)
    if path.exists() or path.is_symlink():
        validate_control_directory(path)
    elif allow_missing:
        validate_control_directory(path.parent)
    else:
        raise ValueError(f'control root does not exist: {path}')
    validate_mount_boundary(path, records=records)
    return path


def validate_data_mount_boundary(path, *, records=None):
    """Reject nested mounts while allowing the data path itself to be a mount.

    rsync runs with --one-file-system, so a mount below a source would be
    left out of the backup without any error.
    """
    path = lexical_absolute(path)
    records = mount_records() if records is None else records
    nested = sorted(
        str(item.mount_point) for item in records
        if item.mount_point != path and path_contains(path, item.mount_point)
    )
    if nested:
        raise ValueError(f'nested mount is not supported: {nested[0]}')


def _walk_directories(parts, *, missing=None, visit=None):
    """Open ``/parts[0]/.../parts[-1]`` one component at a time.

    No component may be a symlink. ``missing(parent_fd, name, relative)``
    may create and return a descriptor for an absent component, or return
    None to stop the walk. ``visit(relative, fd)`` sees every opened
    component. Returns the last directory descriptor, or None if stopped.
    """
    current_fd = os.open('/', _DIR_FLAGS)
    try:
        for index, component in enumerate(parts):
            relative = Path(*parts[:index + 1])
            try:
                next_fd = os.open(component, _DIR_FLAGS, dir_fd=current_fd)
            except FileNotFoundError:
                if missing is None:
                    raise
                next_fd = missing(current_fd, component, relative)
                if next_fd is None:
                    return None
            except OSError as err:
                if err.errno in (errno.ELOOP, errno.ENOTDIR):
                    raise ValueError(
                        'data path component is not a real directory: '
                        f'{Path("/") / relative}'
                    ) from err
                raise
            os.close(current_fd)
            current_fd = next_fd
            if visit is not None:
                visit(relative, current_fd)
        result, current_fd = current_fd, None
        return result
    finally:
        if current_fd is not None:
            os.close(current_fd)


def _open_data_path(path, *, capture_parent_metadata=False):
    """Open a payload and optionally describe the exact ancestor chain used."""
    path = lexical_absolute(path)
    if path == Path('/'):
        raise ValueError('data path must not be the filesystem root: /')
    ancestors = []

    def record(relative, fd):
        opened = os.fstat(fd)
        ancestors.append({
            'path': relative.as_posix(),
            'uid': opened.st_uid,
            'gid': opened.st_gid,
            'mode': stat.S_IMODE(opened.st_mode),
        })

    parent_fd = _walk_directories(
        path.parts[1:-1],
        visit=record if capture_parent_metadata else None,
    )
    try:
        metadata = os.stat(path.name, dir_fd=parent_fd, follow_symlinks=False)
        if stat.S_ISDIR(metadata.st_mode):
            flags = _DIR_FLAGS
        elif stat.S_ISREG(metadata.st_mode):
            flags = os.O_RDONLY | os.O_NOFOLLOW
        elif stat.S_ISLNK(metadata.st_mode):
            flags = os.O_PATH | os.O_NOFOLLOW
        else:
            raise ValueError(f'unsupported payload object: {path}')
        fd = os.open(path.name, flags, dir_fd=parent_fd)
    finally:
        os.close(parent_fd)
    opened = os.fstat(fd)
    if stat.S_IFMT(opened.st_mode) != stat.S_IFMT(metadata.st_mode):
        os.close(fd)
        raise RuntimeError(f'data path changed while being opened: {path}')
    return fd, opened, ancestors


def open_data_path(path):
    """Open an absolute payload path without following path-component links."""
    fd, metadata, _ancestors = _open_data_path(path)
    return fd, metadata


def open_data_path_with_parent_metadata(path):
    """Open a payload and return metadata for the pinned ancestor chain."""
    return _open_data_path(path, capture_parent_metadata=True)


def validate_data_path(path):
    fd, _metadata = open_data_path(path)
    os.close(fd)
    return lexical_absolute(path)


def data_object_metadata_state(fd):
    """Return mutation-sensitive metadata for one already pinned object."""
    metadata = os.fstat(fd)
    return (
        metadata.st_dev, metadata.st_ino, stat.S_IFMT(metadata.st_mode),
        metadata.st_uid, metadata.st_gid, stat.S_IMODE(metadata.st_mode),
        metadata.st_size, metadata.st_mtime_ns, metadata.st_ctime_ns,
    )


def data_object_state(fd):
    """Return a recursive metadata state for one already pinned data object."""
    metadata = os.fstat(fd)
    own_state = data_object_metadata_state(fd)
    if not stat.S_ISDIR(metadata.st_mode):
        return own_state, ()
    children = []
    with os.scandir(fd) as iterator:
        entries = sorted(iterator, key=lambda item: item.name)
    for entry in entries:
        is_directory = entry.is_dir(follow_symlinks=False)
        child_fd = os.open(
            entry.name,
            _DIR_FLAGS if is_directory else os.O_PATH | os.O_NOFOLLOW,
            dir_fd=fd,
        )
        try:
            if stat.S_ISDIR(os.fstat(child_fd).st_mode) != is_directory:
                raise RuntimeError('data object changed while capturing state')
            children.append((entry.name, data_object_state(child_fd)))
        finally:
            os.close(child_fd)
    return own_state, tuple(children)


def validate_data_parent(path, *, allow_missing=False):
    """Validate existing payload ancestors without imposing ownership policy."""
    path = lexical_absolute(path)
    if path == Path('/'):
        raise ValueError('data path must not be the filesystem root: /')
    fd = _walk_directories(
        path.parts[1:-1],
        missing=(lambda *_args: None) if allow_missing else None,
    )
    if fd is not None:
        os.close(fd)
    return Path('/')


def open_data_parent(
        path, *, create_metadata=None, on_create=None,
):
    """Pin a payload parent, optionally recreating missing ancestors safely."""
    path = lexical_absolute(path)
    if path == Path('/'):
        raise ValueError('data path must not be the filesystem root: /')
    records = list(create_metadata or [])

    def expected_record(relative):
        # Recorded ancestor paths may be relative to a different root, so
        # fall back to the longest recorded path that is a suffix.
        relative_parts = relative.parts
        matches = [
            item for item in records
            if relative_parts[-len(Path(item['path']).parts):]
            == Path(item['path']).parts
        ]
        return max(
            matches, key=lambda item: len(Path(item['path']).parts),
            default=None,
        )

    def create(parent_fd, component, relative):
        record = expected_record(relative)
        if record is None:
            raise RuntimeError(
                f'snapshot lacks metadata for missing data ancestor: '
                f'{Path("/") / relative}'
            )
        os.mkdir(component, 0o700, dir_fd=parent_fd)
        fd = os.open(component, _DIR_FLAGS, dir_fd=parent_fd)
        try:
            os.fchown(fd, record['uid'], record['gid'])
            os.fchmod(fd, record['mode'])
            os.fsync(fd)
            os.fsync(parent_fd)
            if on_create is not None:
                metadata = os.fstat(fd)
                on_create(
                    Path('/') / relative, (metadata.st_dev, metadata.st_ino),
                )
        except BaseException:
            os.close(fd)
            raise
        return fd

    return _walk_directories(path.parts[1:-1], missing=create), path.name


def remove_data_entry(parent_fd, name):
    """Remove one payload entry relative to a pinned parent directory."""
    try:
        parent_metadata = os.fstat(parent_fd)
        _remove_entry_at(parent_fd, name, parent_metadata.st_dev)
    except FileNotFoundError:
        pass
    os.fsync(parent_fd)


def validate_source_tree(fd, display_path, *, filesystem_type=None, run=None):
    """Reject nested mounts and nested Btrfs subvolumes below a pinned source.

    Both would be left out of the copy without any error: rsync does not
    cross filesystem boundaries and a Btrfs snapshot is not recursive.
    """
    display_path = Path(display_path)
    validate_data_mount_boundary(display_path)
    if not stat.S_ISDIR(os.fstat(fd).st_mode):
        return
    if filesystem_type == 'btrfs' and os.geteuid() == 0:
        runner = run or subprocess.run
        result = runner(
            ['btrfs', 'subvolume', 'list', '-o', f'/proc/self/fd/{fd}'],
            text=True, capture_output=True, check=False, pass_fds=(fd,),
        )
        if result.returncode != 0:
            raise RuntimeError(
                f'cannot inspect Btrfs subvolumes below {display_path}'
            )
        if result.stdout.strip():
            raise ValueError(
                f'nested Btrfs subvolume is not supported: {display_path}; '
                'declare each nested subvolume as a separate source'
            )


def _remove_entry_at(parent_fd, name, device):
    metadata = os.stat(name, dir_fd=parent_fd, follow_symlinks=False)
    if stat.S_ISDIR(metadata.st_mode):
        if metadata.st_dev != device:
            raise ValueError(f'refusing to remove cross-device directory: {name}')
        child_fd = os.open(
            name, _DIR_FLAGS, dir_fd=parent_fd,
        )
        try:
            for entry in os.scandir(child_fd):
                _remove_entry_at(child_fd, entry.name, device)
        finally:
            os.close(child_fd)
        os.rmdir(name, dir_fd=parent_fd)
    else:
        os.unlink(name, dir_fd=parent_fd)


def clear_control_leaf(path):
    path = lexical_absolute(path)
    parent_fd = os.open(path.parent, _DIR_FLAGS)
    try:
        try:
            parent_metadata = os.fstat(parent_fd)
            _remove_entry_at(parent_fd, path.name, parent_metadata.st_dev)
        except FileNotFoundError:
            pass
        os.fsync(parent_fd)
    finally:
        os.close(parent_fd)


def ensure_private_directory(path, *, replace=False):
    path = lexical_absolute(path)
    try:
        initial = os.lstat(path)
    except FileNotFoundError:
        initial = None
    if initial is not None and stat.S_ISLNK(initial.st_mode):
        raise ValueError(f'workspace must not be a symbolic link: {path}')
    validate_control_root(path, allow_missing=True)
    if replace:
        try:
            existing = os.lstat(path)
        except FileNotFoundError:
            existing = None
        if existing is not None and stat.S_ISLNK(existing.st_mode):
            raise ValueError(f'workspace must not be a symbolic link: {path}')
        clear_control_leaf(path)
    try:
        os.mkdir(path, 0o700)
    except FileExistsError:
        metadata = os.lstat(path)
        allowed_owners = {0}
        if os.geteuid() != 0:
            allowed_owners.add(os.geteuid())
        if stat.S_ISLNK(metadata.st_mode):
            raise ValueError(f'workspace must not be a symbolic link: {path}')
        if not stat.S_ISDIR(metadata.st_mode) or metadata.st_uid not in allowed_owners:
            raise ValueError(f'workspace is not a root-owned real directory: {path}')
        os.chmod(path, 0o700)
    validate_control_root(path)
    return path


def ensure_control_directory(path, *, mode=0o700):
    """Create a private control-directory chain without following symlinks."""
    path = lexical_absolute(path)
    validate_control_directory(path, allow_missing=True)

    existing = path
    missing = []
    while True:
        try:
            metadata = os.lstat(existing)
        except FileNotFoundError:
            missing.append(existing.name)
            existing = existing.parent
            continue
        if not stat.S_ISDIR(metadata.st_mode):
            raise ValueError(f'control path component is not a real directory: {existing}')
        break

    current_fd = os.open(
        existing, _DIR_FLAGS,
    )
    try:
        for component in reversed(missing):
            try:
                os.mkdir(component, mode, dir_fd=current_fd)
                os.fsync(current_fd)
            except FileExistsError:
                pass
            next_fd = os.open(
                component,
                _DIR_FLAGS,
                dir_fd=current_fd,
            )
            metadata = os.fstat(next_fd)
            allowed_owners = {0}
            if os.geteuid() != 0:
                allowed_owners.add(os.geteuid())
            if metadata.st_uid not in allowed_owners or \
                    metadata.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
                os.close(next_fd)
                raise ValueError(
                    f'created control directory is not protected: {path}'
                )
            os.close(current_fd)
            current_fd = next_fd
        os.fsync(current_fd)
    finally:
        os.close(current_fd)

    validate_control_directory(path)
    return path


def ensure_control_parent(path):
    """Create and validate an absolute root-protected control directory."""
    return ensure_control_directory(path, mode=0o755)


def atomic_copy_file(
        source, target, *, mode=0o600, require_absent=False,
        on_publish=None,
):
    source = Path(source)
    target = lexical_absolute(target)
    source_metadata = os.lstat(source)
    if not stat.S_ISREG(source_metadata.st_mode):
        raise ValueError(f'atomic source is not a regular file: {source}')
    validate_control_directory(target.parent)
    parent_fd = os.open(target.parent, _DIR_FLAGS)
    tmp_name = f'.{target.name}.{secrets.token_hex(8)}.tmp'
    fd = None
    published_identity = None
    try:
        fd = os.open(
            tmp_name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
            mode, dir_fd=parent_fd,
        )
        with source.open('rb') as input_handle, os.fdopen(fd, 'wb', closefd=False) as output:
            shutil.copyfileobj(input_handle, output)
            output.flush()
            os.fsync(output.fileno())
            metadata = os.fstat(output.fileno())
            published_identity = (metadata.st_dev, metadata.st_ino)
        os.close(fd)
        fd = None
        if require_absent:
            os.link(
                tmp_name, target.name,
                src_dir_fd=parent_fd, dst_dir_fd=parent_fd,
                follow_symlinks=False,
            )
            if on_publish is not None:
                on_publish(published_identity)
            os.unlink(tmp_name, dir_fd=parent_fd)
        else:
            os.replace(
                tmp_name, target.name,
                src_dir_fd=parent_fd, dst_dir_fd=parent_fd,
            )
            if on_publish is not None:
                on_publish(published_identity)
        os.fsync(parent_fd)
        return published_identity
    finally:
        if fd is not None:
            os.close(fd)
        try:
            os.unlink(tmp_name, dir_fd=parent_fd)
        except FileNotFoundError:
            pass
        os.close(parent_fd)


def atomic_write_json(path, data):
    path = lexical_absolute(path)
    validate_control_directory(path.parent)
    parent_fd = os.open(path.parent, _DIR_FLAGS)
    tmp_name = f'.{path.name}.{secrets.token_hex(8)}.tmp'
    fd = None
    try:
        fd = os.open(
            tmp_name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
            0o600, dir_fd=parent_fd,
        )
        payload = (json.dumps(data, ensure_ascii=False, indent=2) + '\n').encode()
        with os.fdopen(fd, 'wb', closefd=False) as handle:
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.close(fd)
        fd = None
        os.replace(tmp_name, path.name, src_dir_fd=parent_fd, dst_dir_fd=parent_fd)
        os.fsync(parent_fd)
    finally:
        if fd is not None:
            os.close(fd)
        try:
            os.unlink(tmp_name, dir_fd=parent_fd)
        except FileNotFoundError:
            pass
        os.close(parent_fd)


def docker_mount_users(
    target_paths, volume_names, *, include_stopped=False, writable_only=True,
    run=None,
):
    """Return containers whose mounts intersect protected paths or volumes."""
    if not target_paths and not volume_names:
        return ()
    runner = run or subprocess.run
    command = ['docker', 'ps', '-aq'] if include_stopped else ['docker', 'ps', '-q']
    listed = runner(command, text=True, capture_output=True, check=False)
    if listed.returncode != 0:
        raise RuntimeError('cannot enumerate Docker containers')
    ids = listed.stdout.split()
    if not ids:
        return ()
    inspected = runner(
        ['docker', 'inspect', *ids], text=True, capture_output=True, check=False,
    )
    if inspected.returncode != 0:
        raise RuntimeError('cannot inspect Docker containers')
    targets = tuple(lexical_absolute(path) for path in target_paths)
    volumes = set(volume_names)
    users = []
    for container in json.loads(inspected.stdout):
        for mount in container.get('Mounts') or []:
            if writable_only and mount.get('RW') is False:
                continue
            if mount.get('Type') == 'volume' and mount.get('Name') in volumes:
                users.append(container.get('Id') or container.get('Name'))
                break
            if mount.get('Type') == 'bind' and mount.get('Source'):
                source = lexical_absolute(mount['Source'])
                if any(paths_overlap(source, target) for target in targets):
                    users.append(container.get('Id') or container.get('Name'))
                    break
    return tuple(users)
