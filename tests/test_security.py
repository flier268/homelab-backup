import os
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

from homelab_backup import common, security


class MountPolicyTests(unittest.TestCase):
    def record(self, mount_point, filesystem='ext4', mount_id=1):
        return security.MountRecord(
            mount_id, 0, '8:1', Path('/'), Path(mount_point), filesystem,
            '/dev/test',
        )

    def test_no_filesystem_type_is_blocked(self):
        for filesystem in ('ext4', 'btrfs', 'xfs', 'zfs', 'nfs', 'fuse', 'ntfs3'):
            with self.subTest(filesystem=filesystem):
                anchor = security.validate_mount_boundary(
                    '/srv/data', records=[self.record('/', filesystem)],
                )
                self.assertEqual(anchor.filesystem_type, filesystem)

    def test_same_device_bind_mount_below_payload_is_rejected(self):
        records = [
            self.record('/', 'ext4', 1),
            self.record('/srv/data/app/cache', 'ext4', 2),
        ]
        with self.assertRaisesRegex(ValueError, 'nested mount'):
            security.validate_data_mount_boundary(
                '/srv/data', records=records,
            )

    def test_data_path_may_itself_be_a_mount_point(self):
        records = [
            self.record('/', 'ext4', 1),
            self.record('/mnt/media', 'ntfs3', 2),
        ]
        security.validate_data_mount_boundary('/mnt/media', records=records)

    def test_control_root_accepts_any_filesystem_and_rejects_nested_mount(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            security.validate_control_root(root, records=[self.record('/', 'nfs')])

            nested = [
                self.record('/', 'ext4', 1),
                self.record(root / 'nested', 'ext4', 2),
            ]
            with self.assertRaisesRegex(ValueError, 'nested mount'):
                security.validate_control_root(root, records=nested)


class ControlPathPermissionTests(unittest.TestCase):
    def test_writable_shared_ancestor_does_not_suggest_chmod(self):
        shared = Path('/tmp')
        target = shared / 'homelab-backup'
        metadata = SimpleNamespace(
            st_mode=security.stat.S_IFDIR | 0o1777,
            st_uid=0,
        )

        with mock.patch.object(
            security, '_components', return_value=(shared, target),
        ), mock.patch.object(
            security.os, 'lstat', return_value=metadata,
        ), mock.patch.object(
            security.os, 'geteuid', return_value=0,
        ), self.assertRaises(ValueError) as caught:
            security.validate_control_directory(target)

        self.assertIsNone(
            getattr(caught.exception, 'suggested_command', None),
        )
        self.assertIn(str(shared), caught.exception.suggested_action)

    def test_user_owned_shared_ancestor_does_not_suggest_chown(self):
        shared = Path('/home/alice')
        target = shared / 'homelab-backup'
        metadata = SimpleNamespace(
            st_mode=security.stat.S_IFDIR | 0o755,
            st_uid=1000,
        )

        with mock.patch.object(
            security, '_components', return_value=(shared, target),
        ), mock.patch.object(
            security.os, 'lstat', return_value=metadata,
        ), mock.patch.object(
            security.os, 'geteuid', return_value=0,
        ), self.assertRaises(ValueError) as caught:
            security.validate_control_directory(target)

        self.assertIsNone(
            getattr(caught.exception, 'suggested_command', None),
        )
        self.assertIn(str(shared), caught.exception.suggested_action)

    def test_writable_control_file_provides_a_safe_chmod_command(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'secret with spaces'
            path.write_text('secret', encoding='utf-8')
            path.chmod(0o666)

            with mock.patch.object(security, 'validate_control_directory'), \
                    self.assertRaises(ValueError) as caught:
                security.validate_control_file(path)

            self.assertEqual(
                caught.exception.suggested_command,
                ('sudo', 'chmod', 'go-w', '--', str(path)),
            )

    def test_writable_control_directory_requires_manual_review(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'writable'
            path.mkdir()
            path.chmod(0o777)
            try:
                with mock.patch.object(
                    security, '_components', return_value=(path,),
                ), self.assertRaises(ValueError) as caught:
                    security.validate_control_directory(path)
            finally:
                path.chmod(0o755)

            self.assertIsNone(caught.exception.suggested_command)
            self.assertIn(
                str(path), caught.exception.suggested_action,
            )


class SourceTreePolicyTests(unittest.TestCase):
    def test_btrfs_nested_subvolume_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            payload = Path(tmp) / 'payload'
            payload.mkdir()
            result = SimpleNamespace(returncode=0, stdout='ID 257 path child\n')
            fd = os.open(payload, os.O_RDONLY | os.O_DIRECTORY)
            try:
                with mock.patch.object(security.os, 'geteuid', return_value=0), \
                        mock.patch.object(
                            security, 'validate_data_mount_boundary'), \
                        self.assertRaisesRegex(ValueError, 'nested Btrfs'):
                    security.validate_source_tree(
                        fd, payload, filesystem_type='btrfs',
                        run=lambda *_a, **_k: result,
                    )
            finally:
                os.close(fd)

    def test_symlinked_path_component_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            (root / 'real' / 'data').mkdir(parents=True)
            (root / 'link').symlink_to(root / 'real')

            fd, metadata = security.open_data_path(root / 'real' / 'data')
            os.close(fd)
            self.assertTrue(security.stat.S_ISDIR(metadata.st_mode))
            with self.assertRaisesRegex(ValueError, 'not a real directory'):
                security.open_data_path(root / 'link' / 'data')
            with self.assertRaisesRegex(ValueError, 'not a real directory'):
                security.validate_data_parent(root / 'link' / 'data' / 'leaf')
            with self.assertRaisesRegex(ValueError, 'not a real directory'):
                security.open_data_parent(root / 'link' / 'data' / 'leaf')


class RuntimeCredentialTests(unittest.TestCase):
    def test_restic_environment_requires_protected_regular_credentials(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            password = root / 'password'
            rclone = root / 'rclone.conf'
            for path in (password, rclone):
                path.write_text('secret', encoding='utf-8')
                path.chmod(0o600)
            config = {
                'repository': 'rclone:test:repo',
                'password_file': str(password),
                'rclone_config': str(rclone),
                'cache_root': str(root / 'cache'),
            }

            environment = common.restic_env(config)
            self.assertEqual(environment['RESTIC_PASSWORD_FILE'], str(password))

            password.chmod(0o666)
            with self.assertRaisesRegex(ValueError, 'group/world writable'):
                common.restic_env(config)

            password.unlink()
            password.symlink_to(rclone)
            with self.assertRaisesRegex(ValueError, 'regular file'):
                common.restic_env(config)


class DataPathTests(unittest.TestCase):
    def test_container_owned_ancestors_are_allowed(self):
        with tempfile.TemporaryDirectory() as tmp:
            trusted = Path(tmp) / 'data'
            saved = trusted / 'palworld' / 'Pal' / 'Saved'
            saved.mkdir(parents=True)
            (saved / 'world.sav').write_text('world', encoding='utf-8')
            (trusted / 'palworld').chmod(0o777)
            (trusted / 'palworld' / 'Pal').chmod(0o777)
            try:
                fd, metadata = security.open_data_path(saved)
                try:
                    self.assertTrue(security.stat.S_ISDIR(metadata.st_mode))
                finally:
                    security.os.close(fd)
            finally:
                (trusted / 'palworld' / 'Pal').chmod(0o755)
                (trusted / 'palworld').chmod(0o755)

    def test_intermediate_symlink_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            trusted = root / 'data'
            outside = root / 'outside'
            trusted.mkdir()
            (outside / 'Saved').mkdir(parents=True)
            (trusted / 'palworld').symlink_to(outside, target_is_directory=True)

            with self.assertRaisesRegex(ValueError, 'real directory'):
                security.open_data_path(trusted / 'palworld' / 'Saved')

    def test_filesystem_root_is_not_a_data_path(self):
        with self.assertRaisesRegex(ValueError, 'filesystem root'):
            security.open_data_path('/')


class AtomicPublicationTests(unittest.TestCase):
    def test_publish_callback_runs_before_parent_fsync_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / 'source'
            target = root / 'target'
            source.write_text('snapshot', encoding='utf-8')
            events = []
            real_fsync = security.os.fsync
            calls = 0

            def fsync(fd):
                nonlocal calls
                calls += 1
                if calls == 2:
                    raise OSError('late fsync failure')
                return real_fsync(fd)

            with mock.patch.object(security.os, 'fsync', side_effect=fsync), \
                    self.assertRaisesRegex(OSError, 'late fsync'):
                security.atomic_copy_file(
                    source, target, require_absent=True,
                    on_publish=lambda identity: events.append(identity),
                )

            self.assertEqual(len(events), 1)
            self.assertEqual(events[0], (
                target.stat().st_dev, target.stat().st_ino,
            ))

    def test_require_absent_publish_does_not_overwrite_racing_target(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / 'source'
            target = root / 'target'
            source.write_text('snapshot', encoding='utf-8')
            real_link = security.os.link

            def race(*args, **kwargs):
                target.write_text('concurrent', encoding='utf-8')
                return real_link(*args, **kwargs)

            with mock.patch.object(security.os, 'link', side_effect=race), \
                    self.assertRaises(FileExistsError):
                security.atomic_copy_file(source, target, require_absent=True)

            self.assertEqual(target.read_text(encoding='utf-8'), 'concurrent')

    def test_json_fsyncs_file_before_replace_and_parent_after(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / 'state.json'
            events = []
            real_fsync = security.os.fsync
            real_replace = security.os.replace

            def fsync(fd):
                events.append('fsync')
                return real_fsync(fd)

            def replace(*args, **kwargs):
                events.append('replace')
                return real_replace(*args, **kwargs)

            with mock.patch.object(security.os, 'fsync', side_effect=fsync), \
                    mock.patch.object(security.os, 'replace', side_effect=replace):
                security.atomic_write_json(target, {'ok': True})

            self.assertEqual(events, ['fsync', 'replace', 'fsync'])

    def test_replace_failure_preserves_old_json(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / 'state.json'
            target.write_text('{"old": true}\n', encoding='utf-8')
            with mock.patch.object(
                security.os, 'replace', side_effect=OSError('injected failure'),
            ), self.assertRaisesRegex(OSError, 'injected'):
                security.atomic_write_json(target, {'old': False})
            self.assertEqual(target.read_text(encoding='utf-8'), '{"old": true}\n')
            self.assertEqual(list(Path(tmp).glob('.*.tmp')), [])


class DockerWriterTests(unittest.TestCase):
    def test_writable_parent_bind_is_a_writer_for_nested_target(self):
        responses = iter([
            SimpleNamespace(returncode=0, stdout='container\n'),
            SimpleNamespace(returncode=0, stdout='''[{
              "Id": "container",
              "Mounts": [
                {"Type": "bind", "Source": "/srv/stacks/Palworld/palworld", "RW": true}
              ]
            }]'''),
        ])
        self.assertEqual(
            security.docker_mount_users(
                ['/srv/stacks/Palworld/palworld/Pal/Saved'], [],
                run=lambda *_a, **_k: next(responses),
            ),
            ('container',),
        )

    def test_writable_child_bind_is_a_writer_for_parent_target(self):
        responses = iter([
            SimpleNamespace(returncode=0, stdout='container\n'),
            SimpleNamespace(returncode=0, stdout='''[{
              "Id": "container",
              "Mounts": [
                {"Type": "bind", "Source": "/srv/data/app/cache", "RW": true}
              ]
            }]'''),
        ])
        self.assertEqual(
            security.docker_mount_users(
                ['/srv/data/app'], [], run=lambda *_a, **_k: next(responses),
            ),
            ('container',),
        )

    def test_readonly_bind_and_volume_mounts_are_not_writers(self):
        responses = iter([
            SimpleNamespace(returncode=0, stdout='container\n'),
            SimpleNamespace(returncode=0, stdout='''[{
              "Id": "container",
              "Mounts": [
                {"Type": "bind", "Source": "/srv/data/app", "RW": false},
                {"Type": "volume", "Name": "demo_data", "RW": false}
              ]
            }]'''),
        ])
        self.assertEqual(
            security.docker_mount_users(
                ['/srv/data/app'], ['demo_data'], run=lambda *_a, **_k: next(responses),
            ),
            (),
        )


if __name__ == '__main__':
    unittest.main()
