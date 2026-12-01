import contextlib
import io
import json
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import cronsim
import annotated_types
import pydantic
import pydantic_core
import typing_extensions
import typing_inspection
import yaml

from homelab_backup import VERSION
from homelab_backup import cli
from homelab_backup import common


ROOT = Path(__file__).resolve().parents[1]


class LauncherTests(unittest.TestCase):
    def test_docs_parser_accepts_no_options(self):
        args = cli.build_parser().parse_args(['docs'])

        self.assertEqual(args.cmd, 'docs')

    def test_docs_runs_without_root_config_or_backup_lock(self):
        with mock.patch.object(cli.os, 'geteuid', return_value=1000), \
                mock.patch.object(cli, 'cmd_docs') as command, \
                mock.patch.object(cli, 'config_lock_file') as lock_file, \
                mock.patch.object(cli, 'cfg') as cfg_mock, \
                mock.patch.object(cli, 'GlobalLock') as global_lock:
            cli.main(['docs'])

        command.assert_called_once()
        lock_file.assert_not_called()
        cfg_mock.assert_not_called()
        global_lock.assert_not_called()

    def test_upgrade_requires_root_and_bypasses_config_and_backup_lock(self):
        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(cli, 'cmd_upgrade') as command, \
                mock.patch.object(cli, 'config_lock_file') as lock_file, \
                mock.patch.object(cli, 'cfg') as cfg_mock, \
                mock.patch.object(cli, 'GlobalLock') as global_lock:
            cli.main(['upgrade'])

        command.assert_called_once()
        lock_file.assert_not_called()
        cfg_mock.assert_not_called()
        global_lock.assert_not_called()

        with mock.patch.object(cli.os, 'geteuid', return_value=1000), \
                mock.patch.object(cli, 'cmd_upgrade') as command, \
                self.assertRaises(SystemExit), \
                contextlib.redirect_stderr(io.StringIO()):
            cli.main(['upgrade'])
        command.assert_not_called()

    def test_backup_parser_accepts_explicit_low_space_override(self):
        args = cli.build_parser().parse_args([
            'backup', 'demo', '--allow-low-space',
        ])

        self.assertTrue(args.allow_low_space)

    def test_restore_parser_accepts_explicit_low_space_override(self):
        args = cli.build_parser().parse_args([
            'restore', 'demo', '--allow-low-space', '--yes',
        ])

        self.assertTrue(args.allow_low_space)

    def test_cleanup_restores_parser_supports_selected_and_batch_modes(self):
        selected = cli.build_parser().parse_args([
            'cleanup-restores', 'demo/20260717-120000-000000001', '--yes',
        ])
        batch = cli.build_parser().parse_args([
            'cleanup-restores', '--all', '--yes',
        ])

        self.assertEqual(
            selected.targets, ['demo/20260717-120000-000000001'],
        )
        self.assertFalse(selected.all)
        self.assertTrue(selected.yes)
        self.assertEqual(batch.targets, [])
        self.assertTrue(batch.all)
        self.assertTrue(batch.yes)

    def test_delete_snapshot_parser_accepts_confirmation_and_prune(self):
        args = cli.build_parser().parse_args([
            'delete-snapshot', 'demo', '01234567', '--prune', '--yes',
        ])

        self.assertEqual(args.service, 'demo')
        self.assertEqual(args.snapshot, '01234567')
        self.assertTrue(args.prune)
        self.assertTrue(args.yes)

    def test_non_root_subcommand_is_rejected_before_loading_config(self):
        with mock.patch.object(cli.os, 'geteuid', return_value=1000), \
                mock.patch.object(cli, 'cfg') as cfg_mock, \
                self.assertRaisesRegex(SystemExit, '1'):
            cli.main(['list'])
        cfg_mock.assert_not_called()

    def test_main_reloads_config_if_lock_file_changes_before_acquisition(self):
        old = {'lock_file': '/run/old.lock'}
        current = {'lock_file': '/run/current.lock'}

        class TrackingLock:
            paths = []

            def __init__(self, path, nonblocking=False, retries=0):
                self.path = path

            def __enter__(self):
                self.paths.append(self.path)
                return True

            def __exit__(self, *_args):
                pass

        command = mock.Mock()
        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(
                    cli, 'config_lock_file',
                    side_effect=[old['lock_file'], current['lock_file']],
                ), mock.patch.object(
                    cli, 'cfg', side_effect=[current, current],
                ), mock.patch.object(cli, 'GlobalLock', TrackingLock), \
                mock.patch.dict(cli.COMMANDS, {'list': command}):
            cli.main(['list'])

        self.assertEqual(
            TrackingLock.paths, [old['lock_file'], current['lock_file']],
        )
        command.assert_called_once_with(current, mock.ANY)

    def test_no_wait_does_not_block_while_loading_consistent_config(self):
        class BusyLock:
            def __init__(self, _path, nonblocking=False, retries=0):
                self.nonblocking = nonblocking

            def __enter__(self):
                self.assert_nonblocking = self.nonblocking
                return False

            def __exit__(self, *_args):
                pass

        command = mock.Mock()
        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(
                    cli, 'config_lock_file', return_value='/run/current.lock',
                ), mock.patch.object(cli, 'cfg') as cfg_mock, \
                mock.patch.object(cli, 'GlobalLock', BusyLock), \
                mock.patch.dict(cli.COMMANDS, {'check': command}):
            cli.main(['check', '--no-wait'])

        cfg_mock.assert_not_called()
        command.assert_not_called()

    def test_global_lock_is_reentrant_for_command_level_locking(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'locks' / 'backupctl.lock'
            with common.GlobalLock(path) as outer:
                with common.GlobalLock(path, nonblocking=True) as inner:
                    self.assertTrue(outer)
                    self.assertTrue(inner)
            with common.GlobalLock(path, nonblocking=True) as acquired_again:
                self.assertTrue(acquired_again)

    def test_repository_launcher_supports_help_and_version(self):
        for argument in ('--help', '--version'):
            with self.subTest(argument=argument):
                result = subprocess.run(
                    [sys.executable, str(ROOT / 'backupctl'), argument],
                    text=True, capture_output=True, check=False,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                if argument == '--version':
                    self.assertEqual(
                        result.stdout.strip(), f'backupctl {VERSION}',
                    )

    def test_installed_layout_launcher_supports_help_and_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            prefix = Path(tmp)
            sbin = prefix / 'sbin'
            install_root = prefix / 'lib' / 'homelab-backup'
            release_root = install_root / 'releases' / 'release.test'
            package_root = release_root / 'app'
            venv_root = release_root / 'venv'
            sbin.mkdir()
            package_root.mkdir(parents=True)
            (install_root / 'current').symlink_to(
                Path('releases') / release_root.name,
                target_is_directory=True,
            )
            (release_root / 'volume-helper-image').write_text(
                json.dumps({
                    'tag': 'homelab/volume-rsync:release.test',
                    'image_id': 'sha256:' + 'a' * 64,
                }) + '\n',
                encoding='utf-8',
            )
            (release_root / 'volume-helper-image').chmod(0o600)
            (release_root / '.lease').touch(mode=0o644)
            subprocess.run(
                [sys.executable, '-m', 'venv', '--without-pip', str(venv_root)],
                check=True,
            )
            venv_python = venv_root / 'bin' / 'python'
            site_packages = Path(subprocess.run(
                [
                    str(venv_python), '-c',
                    'import site; print(site.getsitepackages()[0])',
                ],
                text=True, capture_output=True, check=True,
            ).stdout.strip())
            for dependency in (
                cronsim, yaml, annotated_types, pydantic, pydantic_core,
                typing_extensions, typing_inspection,
            ):
                dependency_file = Path(dependency.__file__)
                if dependency_file.name == '__init__.py':
                    dependency_path = dependency_file.parent
                    shutil.copytree(
                        dependency_path,
                        site_packages / dependency_path.name,
                    )
                else:
                    shutil.copy2(
                        dependency_file,
                        site_packages / dependency_file.name,
                    )
            shutil.copy2(ROOT / 'backupctl', sbin / 'backupctl')
            shutil.copytree(ROOT / 'homelab_backup', package_root / 'homelab_backup')
            for argument in ('--help', '--version'):
                with self.subTest(argument=argument):
                    result = subprocess.run(
                        [str(sbin / 'backupctl'), argument],
                        cwd=prefix, text=True, capture_output=True, check=False,
                    )
                    self.assertEqual(result.returncode, 0, result.stderr)
                    if argument == '--version':
                        self.assertEqual(
                            result.stdout.strip(), f'backupctl {VERSION}',
                        )


if __name__ == '__main__':
    unittest.main()
