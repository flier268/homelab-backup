import tempfile
import unittest
from contextlib import redirect_stderr
from io import StringIO
from pathlib import Path
from unittest import mock

import yaml

from homelab_backup import config, manifest as manifest_module
from tests.helpers import manifest


class ManifestValidationTests(unittest.TestCase):
    def test_only_files_mode_avoids_docker_capability(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for mode in ('stop', 'hooks', 'external', 'live', 'snapshot'):
                with self.subTest(mode=mode):
                    self.assertTrue(manifest_module.requires_docker(
                        manifest(root, consistency={'mode': mode}),
                    ))
            self.assertFalse(manifest_module.requires_docker(
                manifest(root, consistency={'mode': 'files'}, sources={
                    'paths': [], 'volumes': [],
                }),
            ))

    def test_retired_manifest_field_is_accepted_and_ignored(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(
                Path(tmp), consistency={'mode': 'files'},
                create_snapshot_if_unchanged=False,
            )
            self.assertTrue(manifest_module.validate_manifest(value))

            with self.assertRaisesRegex(ValueError, 'unsupported manifest fields'):
                manifest_module.validate_manifest({**value, 'bogus': 1})

    def test_files_mode_accepts_paths_and_rejects_docker_sections(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            value = manifest(root, consistency={'mode': 'files'}, sources={
                'paths': [{'id': 'data', 'path': 'data'}],
                'volumes': [],
            })
            self.assertTrue(manifest_module.validate_manifest(value))

            with self.assertRaisesRegex(ValueError, 'compose is not supported'):
                manifest_module.validate_manifest({
                    **value, 'compose': {'files': ['compose.yaml']},
                })
            with self.assertRaisesRegex(ValueError, 'compose is not supported'):
                manifest_module.validate_manifest({
                    **value, 'compose': None,
                })
            with self.assertRaisesRegex(ValueError, 'volumes is not supported'):
                manifest_module.validate_manifest({
                    **value,
                    'sources': {
                        'paths': [],
                        'volumes': [{'id': 'data', 'name': 'demo_data'}],
                    },
                })
            with self.assertRaisesRegex(ValueError, 'only valid with mode hooks'):
                manifest_module.validate_manifest({
                    **value,
                    'consistency': {
                        'mode': 'files', 'before': ['systemctl stop demo'],
                    },
                })

    def test_validation_precedence_keeps_consistency_before_compose(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(Path(tmp))
            value['consistency'] = {'mode': 'invalid'}
            value['compose'] = []
            with self.assertRaisesRegex(
                ValueError, 'invalid consistency.mode',
            ):
                manifest_module.validate_manifest(value)

    def test_version_must_be_one(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for version in (None, 2, True):
                value = manifest(root)
                if version is None:
                    value.pop('version')
                else:
                    value['version'] = version
                with self.subTest(version=version), \
                        self.assertRaisesRegex(ValueError, 'version must be 1'):
                    manifest_module.validate_manifest(value)

    def test_impossible_calendar_schedule_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(Path(tmp), schedule={'cron': '0 0 31 2 *'})
            with self.assertRaisesRegex(ValueError, 'never matches'):
                manifest_module.validate_manifest(value)

    def test_service_must_be_a_string(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ValueError):
                manifest_module.validate_manifest(manifest(Path(tmp), service=123))

    def test_consistency_schema_is_validated(self):
        invalid = (
            [],
            {'mode': 'stop', 'services': 'db'},
            {'mode': 'hooks', 'before': 'echo freeze'},
            {'mode': 'hooks', 'after': [1]},
            {'mode': 'stop', 'timeout': True},
            {'mode': 'stop', 'timeout': 0},
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for consistency in invalid:
                with self.subTest(consistency=consistency):
                    with self.assertRaises(ValueError):
                        manifest_module.validate_manifest(manifest(root, consistency=consistency))

    def test_boolean_is_not_a_retention_count(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ValueError):
                manifest_module.validate_manifest(manifest(Path(tmp), retention={'keep_last': True}))

    def test_sources_must_be_a_mapping(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ValueError):
                manifest_module.validate_manifest(manifest(Path(tmp), sources=[]))

    def test_source_id_must_be_a_safe_single_component(self):
        with tempfile.TemporaryDirectory() as tmp:
            for unsafe in ('/etc', '../etc', 'a/b', '.', '..'):
                with self.subTest(unsafe=unsafe):
                    value = manifest(Path(tmp), sources={
                        'paths': [{'id': unsafe, 'path': 'data'}],
                        'volumes': [],
                    })
                    with self.assertRaises(ValueError):
                        manifest_module.validate_manifest(value)

    def test_path_and_volume_required_fields_are_validated(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            invalid_sources = (
                {'paths': [{'id': 'data'}], 'volumes': []},
                {'paths': [], 'volumes': [{'id': 'data'}]},
                {'paths': [], 'volumes': [
                    {'id': 'data', 'name': 'one', 'compose_volume': 'two'}
                ]},
            )
            for sources in invalid_sources:
                with self.subTest(sources=sources):
                    with self.assertRaises(ValueError):
                        manifest_module.validate_manifest(manifest(root, sources=sources))

    def test_path_include_must_be_a_non_empty_list_of_non_empty_strings(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            valid = manifest(root, sources={
                'paths': [{
                    'id': 'data', 'path': 'data',
                    'include': ['world/**', 'server.properties'],
                }],
                'volumes': [],
            })
            self.assertTrue(manifest_module.validate_manifest(valid))

            for include in ([], 'world/**', [1], ['']):
                with self.subTest(include=include), self.assertRaisesRegex(
                    ValueError, 'include must be',
                ):
                    manifest_module.validate_manifest(manifest(root, sources={
                        'paths': [{
                            'id': 'data', 'path': 'data', 'include': include,
                        }],
                        'volumes': [],
                    }))

    def test_path_source_must_not_cover_protected_control_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for source_path, control_name in (
                ('.', 'manifest'),
                ('backup.yaml', 'manifest'),
                ('config', 'Compose control'),
            ):
                with self.subTest(source_path=source_path):
                    value = manifest(
                        root,
                        compose={'files': ['config/compose.yaml']},
                        sources={
                            'paths': [{'id': 'data', 'path': source_path}],
                            'volumes': [],
                        },
                    )
                    with self.assertRaisesRegex(ValueError, control_name):
                        manifest_module.validate_manifest(value)

    def test_exact_compose_controls_remain_valid_deferred_sources(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(
                Path(tmp),
                compose={
                    'files': ['compose.yaml'],
                    'env_file': 'compose.env',
                },
                sources={
                    'paths': [
                        {'id': 'compose', 'path': 'compose.yaml'},
                        {'id': 'env', 'path': 'compose.env'},
                    ],
                    'volumes': [],
                },
            )
            self.assertTrue(manifest_module.validate_manifest(value))

    def test_volume_include_is_not_supported(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(Path(tmp), sources={
                'paths': [],
                'volumes': [{
                    'id': 'db', 'name': 'demo-db', 'include': ['data/**'],
                }],
            })
            with self.assertRaisesRegex(ValueError, 'unsupported'):
                manifest_module.validate_manifest(value)

    def test_docker_volume_name_cannot_be_a_host_path_or_mount_option(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for unsafe in ('/etc', '../data', 'name,readonly', 'name:/dst'):
                with self.subTest(unsafe=unsafe):
                    value = manifest(root, sources={
                        'paths': [],
                        'volumes': [{'id': 'data', 'name': unsafe}],
                    })
                    with self.assertRaisesRegex(ValueError, 'Docker volume name'):
                        manifest_module.validate_manifest(value)

    def test_unknown_manifest_fields_are_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            invalid = (
                {'unexpected': True},
                {'compose': {'files': ['compose.yaml'], 'file': 'compose.yml'}},
                {'sources': {'path': [], 'paths': [], 'volumes': []}},
                {'sources': {
                    'paths': [{'id': 'data', 'path': 'data', 'excludes': ['secret']}],
                    'volumes': [],
                }},
                {'sources': {
                    'paths': [],
                    'volumes': [{'id': 'db', 'name': 'db', 'optional': True}],
                }},
            )
            for override in invalid:
                with self.subTest(override=override):
                    with self.assertRaisesRegex(ValueError, 'unsupported'):
                        manifest_module.validate_manifest(manifest(root, **override))

    def test_hooks_are_only_allowed_in_hooks_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for mode in ('external', 'stop', 'live', 'snapshot'):
                with self.subTest(mode=mode):
                    value = manifest(root, consistency={
                        'mode': mode, 'before': ['echo freeze'], 'after': [],
                    })
                    with self.assertRaisesRegex(ValueError, 'only valid with mode hooks'):
                        manifest_module.validate_manifest(value)

    def test_none_mode_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaisesRegex(ValueError, 'invalid consistency.mode'):
                manifest_module.validate_manifest(manifest(
                    Path(tmp), consistency={'mode': 'none'},
                ))

    def test_before_actions_schema_is_validated(self):
        valid = {
            'before': [{
                'name': 'save', 'command': ['curl', '--fail', 'http://localhost'],
                'timeout': 10, 'required': False, 'run_as': 'root',
            }],
            'finally': [{
                'name': 'resume', 'command': ['docker', 'exec', 'app', 'resume'],
                'run_as': 'root',
            }],
            'on_success': [{
                'name': 'success', 'command': ['notify', 'success'], 'run_as': 'root',
            }],
            'on_failure': [{
                'name': 'failure', 'command': ['notify', 'failure'], 'run_as': 'root',
            }],
        }
        invalid = (
            [],
            {'during': []},
            {'before': 'save'},
            {'before': [{}]},
            {'before': [{
                'name': 'save', 'command': [], 'run_as': 'root',
            }]},
            {'before': [{
                'name': 'save', 'command': ['curl', 1], 'run_as': 'root',
            }]},
            {'before': [{
                'name': 'save', 'command': ['curl'], 'timeout': True,
                'run_as': 'root',
            }]},
            {'before': [{
                'name': 'save', 'command': ['curl'], 'required': 1,
                'run_as': 'root',
            }]},
            {'before': [
                {'name': 'save', 'command': ['one'], 'run_as': 'root'},
                {'name': 'save', 'command': ['two'], 'run_as': 'root'},
            ]},
            {
                'before': [{
                    'name': 'same', 'command': ['one'], 'run_as': 'root',
                }],
                'finally': [{
                    'name': 'same', 'command': ['two'], 'run_as': 'root',
                }],
            },
            {
                'finally': [
                    {'name': 'same', 'command': ['one'], 'run_as': 'root'},
                    {'name': 'same', 'command': ['two'], 'run_as': 'root'},
                ],
            },
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.assertTrue(manifest_module.validate_manifest(
                manifest(root, actions=valid),
            ))
            for actions in invalid:
                with self.subTest(actions=actions), self.assertRaises(ValueError):
                    manifest_module.validate_manifest(
                        manifest(root, actions=actions),
                    )

    def test_nested_backup_restore_actions_support_command_and_script(self):
        actions = {
            'backup': {
                'before': [{
                    'name': 'dump', 'script': 'echo dump',
                    'timeout': 60, 'required': True, 'run_as': 'root',
                }],
                'after': [],
                'finally': [],
                'on_success': [],
                'on_failure': [],
            },
            'restore': {
                'after': [{
                    'name': 'import', 'command': ['/usr/bin/true'],
                    'run_as': 'root',
                }],
            },
        }
        with tempfile.TemporaryDirectory() as tmp:
            self.assertTrue(manifest_module.validate_manifest(
                manifest(Path(tmp), actions=actions),
            ))

    def test_nested_actions_reject_mixed_shapes_and_ambiguous_execution(self):
        invalid = (
            {
                'backup': {},
                'before': [],
            },
            {
                'backup': {'before': [{
                    'name': 'missing-execution', 'run_as': 'root',
                }]},
            },
            {
                'backup': {'before': [{
                    'name': 'ambiguous', 'command': ['/usr/bin/true'],
                    'script': 'true', 'run_as': 'root',
                }]},
            },
            {
                'backup': {'before': [{
                    'name': 'same', 'command': ['/usr/bin/true'],
                    'run_as': 'root',
                }]},
                'restore': {'after': [{
                    'name': 'same', 'script': 'true', 'run_as': 'root',
                }]},
            },
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for actions in invalid:
                with self.subTest(actions=actions), self.assertRaises(ValueError):
                    manifest_module.validate_manifest(
                        manifest(root, actions=actions),
                    )

    def test_nested_actions_reject_falsy_non_mapping_operations(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for section in (None, [], '', 0, False):
                with self.subTest(section=section), self.assertRaisesRegex(
                        ValueError, 'actions.backup must be a mapping',
                ):
                    manifest_module.validate_manifest(
                        manifest(root, actions={'backup': section}),
                    )

    def test_nested_actions_reject_legacy_consistency_hooks(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(
                Path(tmp),
                consistency={
                    'mode': 'hooks', 'before': ['true'], 'after': [],
                },
                actions={'backup': {'before': []}},
            )
            with self.assertRaisesRegex(ValueError, 'cannot be mixed'):
                manifest_module.validate_manifest(value)

    def test_execution_section_is_not_supported(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(ValueError, 'unsupported manifest fields'):
                manifest_module.validate_manifest(manifest(
                    root, execution={'user': 'root', 'allow_root': True},
                ))

    def test_action_identity_uses_single_run_as_field(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            invalid = (
                {'user': 1000, 'before': []},
                {'group': 1000, 'before': []},
                {'before': [{
                    'name': 'missing', 'command': ['/usr/bin/true'],
                }]},
                {'before': [{
                    'name': 'numeric', 'command': ['/usr/bin/true'],
                    'run_as': 1000,
                }]},
                {'before': [{
                    'name': 'old-shape', 'command': ['/usr/bin/true'],
                    'run_as': '2000:2000', 'run_group': 2000,
                }]},
            )
            for actions in invalid:
                with self.subTest(actions=actions), self.assertRaises(ValueError):
                    manifest_module.validate_manifest(manifest(
                        root, actions=actions,
                    ))
            self.assertTrue(manifest_module.validate_manifest(manifest(
                root, actions={
                    'before': [{
                        'name': 'numeric', 'command': ['/usr/bin/true'],
                        'run_as': '2000:3000',
                    }],
                },
            )))

    def test_duplicate_or_overlapping_path_targets_are_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for second in ('data', 'data/child'):
                with self.subTest(second=second):
                    value = manifest(root, sources={
                        'paths': [
                            {'id': 'first', 'path': './data'},
                            {'id': 'second', 'path': second},
                        ],
                        'volumes': [],
                    })
                    with self.assertRaisesRegex(ValueError, 'overlapping path target'):
                        manifest_module.validate_manifest(value)

    def test_manifest_directory_is_independent_from_service(self):
        with tempfile.TemporaryDirectory() as tmp:
            value = manifest(Path(tmp))
            value['_dir'] = str(Path(tmp) / 'other-name')
            self.assertTrue(manifest_module.validate_manifest(value))

    def test_optional_display_name_is_validated(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in (
                'Advent of Ascension Plus-2026',
                'Minecraft_Server 2.0',
            ):
                with self.subTest(name=name):
                    self.assertTrue(manifest_module.validate_manifest(
                        manifest(root, name=name),
                    ))
            for name in (
                '', ' leading', 'trailing ', 'two  spaces', 'a/b', 'line\nbreak',
            ):
                with self.subTest(name=name), self.assertRaisesRegex(
                    ValueError, 'name contains unsupported characters',
                ):
                    manifest_module.validate_manifest(manifest(root, name=name))

    def test_service_label_uses_name_without_changing_service_id(self):
        self.assertEqual(
            manifest_module.service_label({
                'service': 'advent-plus',
                'name': 'Advent Plus',
            }),
            'Advent Plus [advent-plus]',
        )
        self.assertEqual(
            manifest_module.service_label({'service': 'demo'}),
            'demo',
        )


class GlobalConfigValidationTests(unittest.TestCase):
    def test_secure_config_read_error_includes_suggested_fix(self):
        error = ValueError('control file is group/world writable')
        error.suggested_command = (
            'sudo', 'chmod', 'go-w', '--', '/etc/homelab-backup/config.yaml',
        )
        output = StringIO()

        with mock.patch.object(config, 'load_yaml', side_effect=error), \
                redirect_stderr(output), self.assertRaises(SystemExit):
            config._load_config()

        self.assertIn(
            'suggested fix: sudo chmod go-w -- '
            '/etc/homelab-backup/config.yaml',
            output.getvalue(),
        )

    @staticmethod
    def config_data(root):
        return {
            'version': 1,
            'host_id': 'host', 'repository': 'repo',
            'password_file': str(root / 'password'),
            'rclone_config': str(root / 'rclone.conf'),
            'cache_root': str(root / 'cache'),
            'volume_helper_image': 'helper',
            'state_root': str(root / 'state'),
            'lock_file': str(root / 'lock'),
            'services_root': str(root / 'services'),
            'staging_root': str(root / 'staging'),
            'restore_root': str(root / 'restore'),
        }

    def test_global_version_must_be_one(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            for version in (None, 2, True):
                config_data = self.config_data(root)
                if version is None:
                    config_data.pop('version')
                else:
                    config_data['version'] = version
                with self.subTest(version=version), \
                        mock.patch.object(config, 'CFG', config_path), \
                        mock.patch.object(config, 'load_yaml', return_value=config_data), \
                        self.assertRaisesRegex(SystemExit, '1'):
                    config.cfg()

    def test_global_config_symlink_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            target = root / 'target.yaml'
            target.write_text(
                yaml.safe_dump(self.config_data(root)), encoding='utf-8',
            )
            config_path = root / 'config.yaml'
            config_path.symlink_to(target)

            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch(
                        'homelab_backup.security.validate_control_directory',
                    ), \
                    self.assertRaises(SystemExit):
                config.cfg()

    def test_group_writable_global_config_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.write_text(
                yaml.safe_dump(self.config_data(root)), encoding='utf-8',
            )
            config_path.chmod(0o660)

            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch(
                        'homelab_backup.security.validate_control_directory',
                    ), \
                    self.assertRaises(SystemExit):
                config.cfg()

    def test_lock_selection_uses_the_same_protected_config_read(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            target = root / 'target.yaml'
            target.write_text(
                yaml.safe_dump(self.config_data(root)), encoding='utf-8',
            )
            config_path = root / 'config.yaml'
            config_path.symlink_to(target)

            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch(
                        'homelab_backup.security.validate_control_directory',
                    ), self.assertRaises(SystemExit):
                config.config_lock_file()

    def test_installed_release_helper_image_overrides_persistent_config(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            value = self.config_data(root)
            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch.object(config, 'load_yaml', return_value=value), \
                    mock.patch.dict(
                        'os.environ',
                        {
                            'HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE':
                                'homelab/volume-rsync:release.test',
                        },
                    ):
                loaded = config.cfg()

        self.assertEqual(
            loaded['volume_helper_image'],
            'homelab/volume-rsync:release.test',
        )

    def test_trusted_data_roots_is_ignored_with_one_deprecation_warning(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            value = self.config_data(root)
            value['trusted_data_roots'] = ['relative']
            output = StringIO()
            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch.object(config, 'load_yaml', return_value=value), \
                    mock.patch.object(
                        config, '_TRUSTED_ROOTS_WARNING_SHOWN', False,
                    ), redirect_stderr(output):
                loaded = config.cfg()
                config.cfg()

        self.assertNotIn('trusted_data_roots', loaded)
        self.assertEqual(output.getvalue().count('deprecated and ignored'), 1)

    def test_optional_sections_must_be_mappings_with_known_fields(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            invalid = (
                {'rclone': ['not-a-mapping']},
                {'check': 'not-a-mapping'},
                {'rclone': {'unknown': 'value'}},
                {'check': {'unknown': 'value'}},
                {'rclone': {'bwlimit': 10}},
                {'check': {'read_data_subset': 5}},
            )
            for override in invalid:
                values = dict(self.config_data(root), **override)
                with self.subTest(override=override), \
                        mock.patch.object(config, 'CFG', config_path), \
                        mock.patch.object(config, 'load_yaml', return_value=values), \
                        self.assertRaises(SystemExit):
                    config.cfg()

    def test_unknown_global_config_field_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            values = dict(self.config_data(root), unexpected=True)
            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch.object(config, 'load_yaml', return_value=values), \
                    self.assertRaises(SystemExit):
                config.cfg()

    def test_optional_section_errors_precede_root_separation_errors(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            values = self.config_data(root)
            values['rclone'] = []
            values['staging_root'] = values['restore_root']
            error = StringIO()
            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch.object(config, 'load_yaml', return_value=values), \
                    redirect_stderr(error), self.assertRaises(SystemExit):
                config.cfg()

            self.assertEqual(
                error.getvalue(),
                f'ERROR: {config_path}: rclone must be a mapping\n',
            )

    def test_primary_roots_must_be_pairwise_separate(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            base = self.config_data(root)
            names = ('services_root', 'staging_root', 'restore_root')
            for pair_index, left_name in enumerate(names):
                for right_name in names[pair_index + 1:]:
                    for relation in ('equal', 'left-parent', 'right-parent'):
                        roots = {name: root / name for name in names}
                        shared = root / f'{left_name}-{right_name}'
                        if relation == 'equal':
                            roots[left_name] = shared
                            roots[right_name] = shared
                        elif relation == 'left-parent':
                            roots[left_name] = shared
                            roots[right_name] = shared / 'child'
                        else:
                            roots[left_name] = shared / 'child'
                            roots[right_name] = shared
                        config_data = dict(base, **{
                            name: str(path) for name, path in roots.items()
                        })
                        with self.subTest(pair=(left_name, right_name), relation=relation), \
                                mock.patch.object(config, 'CFG', config_path), \
                                mock.patch.object(config, 'load_yaml', return_value=config_data):
                            with self.assertRaises(SystemExit):
                                config.cfg()

    def test_destructive_roots_must_not_overlap_control_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config_path = root / 'config.yaml'
            config_path.touch()
            base = self.config_data(root)
            destructive_roots = ('staging_root', 'restore_root')
            protected_paths = (
                'password_file', 'rclone_config', 'cache_root',
                'state_root', 'lock_file',
            )
            for destructive in destructive_roots:
                for protected in protected_paths:
                    for relation in ('equal', 'control-inside', 'root-inside'):
                        shared = root / f'{destructive}-{protected}'
                        values = dict(base)
                        if relation == 'equal':
                            values[destructive] = str(shared)
                            values[protected] = str(shared)
                        elif relation == 'control-inside':
                            values[destructive] = str(shared)
                            values[protected] = str(shared / 'control')
                        else:
                            values[destructive] = str(shared / 'work')
                            values[protected] = str(shared)
                        with self.subTest(
                            destructive=destructive,
                            protected=protected,
                            relation=relation,
                        ), mock.patch.object(config, 'CFG', config_path), \
                                mock.patch.object(config, 'load_yaml', return_value=values):
                            with self.assertRaises(SystemExit):
                                config.cfg()


if __name__ == '__main__':
    unittest.main()
