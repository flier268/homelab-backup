import contextlib
import hashlib
import io
import subprocess
import tarfile
import unittest
from pathlib import Path
from unittest import mock
from urllib.error import URLError

from homelab_backup import upgrade


def release_archive(version='9.9.9', members=None):
    root = f'homelab-backup-{version}'
    if members is None:
        members = {f'{root}/install.sh': b'#!/bin/bash\n'}
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode='w:gz') as archive:
        for name, content in members.items():
            info = tarfile.TarInfo(name)
            info.mode = 0o755
            if isinstance(content, str):
                info.type = tarfile.SYMTYPE
                info.linkname = content
                archive.addfile(info)
                continue
            info.size = len(content)
            archive.addfile(info, io.BytesIO(content))
    return buffer.getvalue()


def checksums(archive, version='9.9.9'):
    digest = hashlib.sha256(archive).hexdigest()
    return f'{digest}  homelab-backup-{version}.tar.gz\n'.encode()


class UpgradeTests(unittest.TestCase):
    def run_upgrade(self, files, *, installer_status=0):
        """Run upgrade() against fake release assets; return (calls, stdout)."""
        requested = []
        installs = []

        def fake_open(name):
            requested.append(name)
            content = files[name]
            if isinstance(content, Exception):
                raise content
            return io.BytesIO(content)

        def fake_run(argv, *, cwd, check):
            installs.append((argv, Path(cwd), (Path(cwd) / 'install.sh').is_file()))
            return subprocess.CompletedProcess(argv, installer_status)

        stdout = io.StringIO()
        with mock.patch.object(upgrade, 'VERSION', '1.2.3'), \
                mock.patch.object(upgrade, '_open', fake_open), \
                mock.patch.object(upgrade.subprocess, 'run', fake_run), \
                contextlib.redirect_stdout(stdout):
            try:
                upgrade.upgrade()
            finally:
                self.requested = requested
                self.installs = installs
                self.stdout = stdout.getvalue()

    def test_newer_release_is_verified_unpacked_and_installed(self):
        archive = release_archive()
        self.run_upgrade({
            'SHA256SUMS': checksums(archive),
            'homelab-backup-9.9.9.tar.gz': archive,
        })

        self.assertEqual(
            self.requested, ['SHA256SUMS', 'homelab-backup-9.9.9.tar.gz'],
        )
        (argv, cwd, had_installer), = self.installs
        self.assertEqual(argv, ['/bin/bash', 'install.sh'])
        self.assertEqual(cwd.name, 'homelab-backup-9.9.9')
        self.assertTrue(had_installer)
        self.assertFalse(cwd.exists(), 'temporary tree must be removed')
        self.assertIn('1.2.3 -> 9.9.9', self.stdout)

    def test_same_or_older_release_downloads_and_installs_nothing(self):
        for version in ('1.2.3', '1.2.2', '0.9.9'):
            with self.subTest(version=version):
                archive = release_archive(version)
                self.run_upgrade({'SHA256SUMS': checksums(archive, version)})

                self.assertEqual(self.requested, ['SHA256SUMS'])
                self.assertEqual(self.installs, [])
                self.assertIn('Already up to date', self.stdout)

    def test_versions_compare_numerically(self):
        archive = release_archive('1.10.0')
        self.run_upgrade({
            'SHA256SUMS': checksums(archive, '1.10.0'),
            'homelab-backup-1.10.0.tar.gz': archive,
        })

        self.assertEqual(len(self.installs), 1)

    def test_malformed_checksum_file_is_rejected(self):
        archive = release_archive()
        record = checksums(archive)
        for content in (
            b'',
            b'not a checksum\n',
            record + record,
            record.replace(b'homelab-backup-', b'../evil-'),
            record.replace(b'.tar.gz', b'-rc1.tar.gz'),
        ):
            with self.subTest(content=content), \
                    self.assertRaisesRegex(upgrade.UpgradeError, 'SHA256SUMS'):
                self.run_upgrade({'SHA256SUMS': content})
            self.assertEqual(self.requested, ['SHA256SUMS'])

    def test_digest_mismatch_or_truncation_never_reaches_the_installer(self):
        archive = release_archive()
        for served in (archive[:-10], release_archive(members={
            'homelab-backup-9.9.9/install.sh': b'#!/bin/bash\nexit 1\n',
        })):
            with self.subTest(size=len(served)), \
                    self.assertRaisesRegex(upgrade.UpgradeError, 'SHA-256 mismatch'):
                self.run_upgrade({
                    'SHA256SUMS': checksums(archive),
                    'homelab-backup-9.9.9.tar.gz': served,
                })
            self.assertEqual(self.installs, [])

    def test_absolute_member_is_confined_to_the_temporary_tree(self):
        outside = Path('/tmp/homelab-backup-upgrade-test-escape')
        archive = release_archive(members={
            'homelab-backup-9.9.9/install.sh': b'#!/bin/bash\n',
            str(outside): b'escaped\n',
        })
        self.run_upgrade({
            'SHA256SUMS': checksums(archive),
            'homelab-backup-9.9.9.tar.gz': archive,
        })

        self.assertFalse(outside.exists())

    def test_archive_escaping_its_directory_is_rejected(self):
        for name, content in (
            ('../escape.sh', b'escaped\n'),
            ('homelab-backup-9.9.9/link', '/etc/passwd'),
            ('homelab-backup-9.9.9/link', '../../outside'),
        ):
            archive = release_archive(members={
                'homelab-backup-9.9.9/install.sh': b'#!/bin/bash\n',
                name: content,
            })
            with self.subTest(name=name, content=content), \
                    self.assertRaisesRegex(upgrade.UpgradeError, 'upgrade failed'):
                self.run_upgrade({
                    'SHA256SUMS': checksums(archive),
                    'homelab-backup-9.9.9.tar.gz': archive,
                })
            self.assertEqual(self.installs, [])

    def test_archive_without_installer_is_rejected(self):
        archive = release_archive(members={
            'homelab-backup-9.9.9/README.md': b'hello\n',
        })
        with self.assertRaisesRegex(upgrade.UpgradeError, 'install.sh'):
            self.run_upgrade({
                'SHA256SUMS': checksums(archive),
                'homelab-backup-9.9.9.tar.gz': archive,
            })
        self.assertEqual(self.installs, [])

    def test_installer_failure_is_reported_and_temporary_tree_removed(self):
        archive = release_archive()
        with self.assertRaisesRegex(
                upgrade.UpgradeError, 'exit status 7.*1.2.3 is still installed'):
            self.run_upgrade({
                'SHA256SUMS': checksums(archive),
                'homelab-backup-9.9.9.tar.gz': archive,
            }, installer_status=7)

        (_argv, cwd, _had_installer), = self.installs
        self.assertFalse(cwd.exists())

    def test_network_failure_is_reported_as_upgrade_error(self):
        with self.assertRaisesRegex(upgrade.UpgradeError, 'no route'):
            self.run_upgrade({'SHA256SUMS': URLError('no route')})


if __name__ == '__main__':
    unittest.main()
