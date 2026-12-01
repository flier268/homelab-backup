"""Upgrade to the latest stable GitHub release by re-running its installer.

The release's SHA256SUMS names the archive and its digest. The archive is
downloaded over HTTPS, checked against that digest, unpacked with tarfile's
``data`` filter (nothing lands outside the unpack directory; traversal,
links out of the tree and device nodes are refused), and handed to the ``install.sh`` it contains, which switches
the installed release atomically or leaves the current one active.
"""
import hashlib
import re
import subprocess
import tarfile
import tempfile
from pathlib import Path
from urllib.request import Request, urlopen

from . import VERSION


RELEASE_BASE_URL = (
    'https://github.com/flier268/homelab-backup/releases/latest/download'
)
CHECKSUM_RE = re.compile(
    r'([0-9a-f]{64})  (homelab-backup-(\d+)\.(\d+)\.(\d+))\.tar\.gz\n?',
)
CHUNK_BYTES = 1024 * 1024


class UpgradeError(RuntimeError):
    pass


def _open(name):
    request = Request(
        f'{RELEASE_BASE_URL}/{name}',
        headers={'User-Agent': f'homelab-backup/{VERSION}'},
    )
    return urlopen(request, timeout=30)


def _latest_release():
    with _open('SHA256SUMS') as response:
        text = response.read(4096).decode('ascii', 'replace')
    match = CHECKSUM_RE.fullmatch(text)
    if match is None:
        raise UpgradeError(
            'release SHA256SUMS is not a single homelab-backup archive record'
        )
    digest, root_name, *version = match.groups()
    return tuple(int(part) for part in version), root_name, digest


def _download(name, expected_digest, destination):
    digest = hashlib.sha256()
    with _open(name) as response, destination.open('xb') as output:
        while chunk := response.read(CHUNK_BYTES):
            output.write(chunk)
            digest.update(chunk)
    if digest.hexdigest() != expected_digest:
        raise UpgradeError(
            f'release archive SHA-256 mismatch: expected {expected_digest}, '
            f'got {digest.hexdigest()}'
        )


def _extract(archive_path, destination, root_name):
    if not hasattr(tarfile, 'data_filter'):
        raise UpgradeError(
            'this Python cannot unpack archives safely; download the release '
            'and run its install.sh manually'
        )
    with tarfile.open(archive_path, mode='r:gz') as archive:
        archive.extractall(destination, filter='data')
    source_root = destination / root_name
    if not (source_root / 'install.sh').is_file():
        raise UpgradeError(f'release archive has no {root_name}/install.sh')
    return source_root


def upgrade():
    current = tuple(int(part) for part in VERSION.split('.'))
    try:
        latest, root_name, digest = _latest_release()
        latest_version = '.'.join(str(part) for part in latest)
        if latest <= current:
            print(
                f'Already up to date: installed {VERSION}, '
                f'latest stable {latest_version}.'
            )
            return
        with tempfile.TemporaryDirectory(
                prefix='homelab-backup-upgrade-') as temporary:
            archive_path = Path(temporary) / f'{root_name}.tar.gz'
            print(f'Downloading homelab-backup {latest_version}...')
            _download(archive_path.name, digest, archive_path)
            source_root = _extract(archive_path, Path(temporary), root_name)
            print(f'Installing homelab-backup {latest_version}...')
            result = subprocess.run(
                ['/bin/bash', 'install.sh'], cwd=source_root, check=False,
            )
            if result.returncode:
                raise UpgradeError(
                    f'installer failed with exit status {result.returncode}; '
                    f'version {VERSION} is still installed'
                )
    except (OSError, tarfile.TarError) as err:
        # URLError and HTTPError are OSError subclasses.
        raise UpgradeError(f'upgrade failed: {err}') from err
    print(f'Upgraded homelab-backup {VERSION} -> {latest_version}.')


def cmd_upgrade(_args):
    upgrade()
