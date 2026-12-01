"""Stop-the-bleeding change 5: stale-success alert and optional notify URL."""
import argparse
import datetime as dt
import json
import tempfile
import unittest
import urllib.error
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
from pathlib import Path
from unittest import mock

from homelab_backup import alerting, backup_state, cli, config, maintenance

TZ = dt.timezone(dt.timedelta(hours=8))
NOW = dt.datetime(2026, 10, 11, 12, 0, tzinfo=TZ)
DAILY = {'service': 'demo', 'schedule': {'cron': '0 4 * * *'}}


def ago(**kwargs):
    return (NOW - dt.timedelta(**kwargs)).isoformat()


class StalenessTests(unittest.TestCase):
    def test_default_threshold_is_two_periods_plus_grace(self):
        self.assertEqual(
            backup_state.success_age_threshold({}, DAILY, NOW), 49 * 3600,
        )
        weekly = {'service': 'w', 'schedule': {'cron': '0 4 * * 0'}}
        self.assertEqual(
            backup_state.success_age_threshold({}, weekly, NOW),
            14 * 86400 + 3600,
        )

    def test_config_override_only_raises_schedule_floor(self):
        c = {'alert': {'max_success_age': '36h'}}
        self.assertEqual(
            backup_state.success_age_threshold(c, DAILY, NOW), 49 * 3600,
        )
        c = {'alert': {'max_success_age': '72h'}}
        self.assertEqual(
            backup_state.success_age_threshold(c, DAILY, NOW), 72 * 3600,
        )

    def test_global_override_does_not_false_alert_weekly_jobs(self):
        weekly = {'service': 'w', 'schedule': {'cron': '0 4 * * 0'}}
        c = {'alert': {'max_success_age': '36h'}}
        self.assertEqual(
            backup_state.success_age_threshold(c, weekly, NOW),
            14 * 86400 + 3600,
        )
        self.assertFalse(backup_state.success_staleness(
            c, weekly, {'last_success_at': ago(days=6)}, NOW,
        )['stale'])

    def test_without_cron_the_global_value_applies(self):
        no_cron = {'service': 'n', 'schedule': {}}
        c = {'alert': {'max_success_age': '36h'}}
        self.assertEqual(
            backup_state.success_age_threshold(c, no_cron, NOW), 36 * 3600,
        )
        self.assertIsNone(backup_state.success_age_threshold({}, no_cron, NOW))

    def test_fresh_success_is_not_stale(self):
        result = backup_state.success_staleness(
            {}, DAILY, {'last_success_at': ago(hours=8)}, NOW,
        )
        self.assertFalse(result['stale'])
        self.assertEqual(result['last_success_age_seconds'], 8 * 3600)

    def test_success_older_than_threshold_is_stale(self):
        # The incident: last success 2026-08-11, two months ago.
        result = backup_state.success_staleness(
            {}, DAILY, {'last_success_at': '2026-08-11T04:00:00+08:00',
                        'last_result': 'failed'}, NOW,
        )
        self.assertTrue(result['stale'])

    def test_never_succeeded_counts_from_first_seen(self):
        self.assertTrue(backup_state.success_staleness(
            {}, DAILY, {'first_seen_at': ago(days=3)}, NOW,
        )['stale'])
        self.assertFalse(backup_state.success_staleness(
            {}, DAILY, {'first_seen_at': ago(hours=1)}, NOW,
        )['stale'])
        self.assertFalse(backup_state.success_staleness({}, DAILY, {}, NOW)['stale'])

    def test_disabled_schedule_never_alerts(self):
        m = {'service': 'd', 'schedule': {'cron': '0 4 * * *', 'enabled': False}}
        self.assertFalse(backup_state.success_staleness(
            {}, m, {'last_success_at': ago(days=90)}, NOW,
        )['stale'])

    def test_explicit_max_age_override(self):
        self.assertTrue(backup_state.success_staleness(
            {}, DAILY, {'last_success_at': ago(hours=8)}, NOW,
            max_age_seconds=3600,
        )['stale'])


class StatusCommandTests(unittest.TestCase):
    def _status(
            self, state, *, notify_flag=False, max_age=None, manifests=None,
            failed_units=(),
    ):
        out, err = StringIO(), StringIO()
        args = mock.Mock(notify=notify_flag, max_age=max_age)
        load = mock.Mock(side_effect=state) if callable(state) \
            else mock.Mock(return_value=state)
        with mock.patch.object(
                    maintenance, 'manifests', return_value=manifests or [DAILY],
                ), mock.patch.object(maintenance, 'local_now', return_value=NOW), \
                mock.patch.object(
                    maintenance, 'due_status', return_value=(False, 'next', None),
                ), mock.patch.object(maintenance, 'load_state', load), \
                mock.patch.object(
                    maintenance, '_failed_units', return_value=list(failed_units),
                ) as units, mock.patch.object(maintenance, 'notify') as notify, \
                redirect_stdout(out), redirect_stderr(err):
            code = 0
            try:
                maintenance.cmd_status({'host_id': 'h'}, args)
            except SystemExit as exc:
                code = exc.code
        self.assertEqual(units.call_count, 1 if notify_flag else 0)
        return code, out.getvalue(), err.getvalue(), notify

    def test_stale_status_exits_nonzero_and_prints_alert(self):
        code, out, err, notify = self._status(
            {'last_success_at': '2026-08-11T04:00:00+08:00',
             'last_result': 'failed', 'last_error': 'RuntimeError: boom'},
        )
        self.assertEqual(code, maintenance.STALE_EXIT_CODE)
        self.assertNotEqual(code, 0)
        self.assertTrue(json.loads(out)['stale'])
        self.assertIn('ALERT: demo', err)
        self.assertIn('RuntimeError: boom', err)
        notify.assert_not_called()

    def test_stale_status_with_notify_sends_fail_with_body(self):
        code, _, _, notify = self._status(
            {'last_success_at': ago(days=5), 'last_error': 'RuntimeError: boom'},
            notify_flag=True,
        )
        self.assertEqual(code, 2)
        notify.assert_called_once()
        text = notify.call_args.args[1]
        self.assertIn('homelab-backup on h: backups are stale', text)
        self.assertIn('demo: last success', text)
        self.assertIn('RuntimeError: boom', text)
        self.assertNotIn('ok', notify.call_args.kwargs)

    def test_fresh_status_exits_zero_and_pings_ok_when_notifying(self):
        code, out, _, notify = self._status(
            {'last_success_at': ago(hours=2), 'last_result': 'success'},
            notify_flag=True,
        )
        self.assertEqual(code, 0)
        self.assertFalse(json.loads(out)['stale'])
        notify.assert_called_once()
        self.assertTrue(notify.call_args.kwargs['ok'])

    def test_status_error_sends_fail_and_exits_one(self):
        def broken(_c, _service):
            raise ValueError('state is corrupt')

        with mock.patch.dict('os.environ', {'BACKUPCTL_DEBUG': '0'}):
            code, _, err, notify = self._status(broken, notify_flag=True)
        self.assertEqual(code, 1)
        self.assertIn('STATUS FAILURES', err)
        notify.assert_called_once()
        text = notify.call_args.args[1]
        self.assertIn('status check failed', text)
        self.assertIn('status error: demo: state loading failed', text)
        self.assertNotIn('ok', notify.call_args.kwargs)

    def test_no_success_ping_while_latest_attempt_failed(self):
        # Not stale yet, so the exit code stays 0, but notify-failure already
        # reported this failure: a success ping would flap the check.
        code, out, err, notify = self._status(
            {'last_success_at': ago(hours=20), 'last_result': 'failed',
             'last_error': 'RuntimeError: boom\nmore'},
            notify_flag=True,
        )
        self.assertEqual(code, 0)
        self.assertFalse(json.loads(out)['stale'])
        notify.assert_called_once()
        self.assertNotIn('ok', notify.call_args.kwargs)
        text = notify.call_args.args[1]
        self.assertIn('latest run failed', text)
        self.assertIn(
            'demo: latest backup attempt failed; last error RuntimeError: boom',
            text,
        )
        self.assertNotIn('more', text)
        self.assertIn('not sending a success ping: demo', err)

    def test_failed_attempt_of_disabled_schedule_does_not_block_success(self):
        disabled = {'service': 'demo', 'schedule': {
            'cron': '0 4 * * *', 'enabled': False,
        }}
        code, _, _, notify = self._status(
            {'last_success_at': ago(days=30), 'last_result': 'failed'},
            notify_flag=True, manifests=[disabled],
        )
        self.assertEqual(code, 0)
        self.assertTrue(notify.call_args.kwargs['ok'])

    def test_no_success_ping_while_a_backup_unit_is_failed(self):
        code, _, err, notify = self._status(
            {'last_success_at': ago(hours=2), 'last_result': 'success'},
            notify_flag=True, failed_units=[maintenance.CHECK_UNIT],
        )
        self.assertEqual(code, 0)
        notify.assert_called_once()
        self.assertNotIn('ok', notify.call_args.kwargs)
        self.assertIn(
            'homelab-backup-check.service is in failed state',
            notify.call_args.args[1],
        )
        self.assertIn('not sending a success ping', err)

    def test_status_body_is_capped(self):
        many = [
            {'service': f'svc-{i}', 'schedule': {'cron': '0 4 * * *'}}
            for i in range(200)
        ]
        _, _, _, notify = self._status(
            {'last_success_at': ago(days=5), 'last_error': '備份失敗' * 100},
            notify_flag=True, manifests=many,
        )
        text = notify.call_args.args[1]
        self.assertLessEqual(len(text.encode('utf-8')), maintenance.NOTIFY_BODY_LIMIT)
        self.assertTrue(text.startswith('homelab-backup on h: backups are stale'))
        self.assertTrue(text.endswith('…'))

    def test_max_age_flag_overrides_threshold(self):
        code, _, _, _ = self._status(
            {'last_success_at': ago(hours=2)}, max_age='1h',
        )
        self.assertEqual(code, 2)

    def test_status_parser_accepts_new_flags(self):
        args = cli.build_parser().parse_args(['status', '--notify', '--max-age', '36h'])
        self.assertTrue(args.notify)
        self.assertEqual(args.max_age, '36h')


class FailedUnitsTests(unittest.TestCase):
    def _failed(self, **kwargs):
        with mock.patch.object(maintenance.subprocess, 'run', **kwargs) as run:
            return maintenance._failed_units(), run

    def test_only_units_reported_as_failed_are_returned(self):
        failed, run = self._failed(
            return_value=mock.Mock(stdout='inactive\nfailed\nactivating\n'),
        )
        self.assertEqual(failed, [maintenance.MAINTENANCE_UNIT])
        self.assertEqual(run.call_args.args[0], [
            'systemctl', 'is-failed', maintenance.BACKUP_UNIT,
            maintenance.MAINTENANCE_UNIT, maintenance.CHECK_UNIT,
        ])

    def test_unusable_systemctl_reports_nothing(self):
        self.assertEqual(self._failed(side_effect=FileNotFoundError)[0], [])
        self.assertEqual(
            self._failed(return_value=mock.Mock(stdout='failed\n'))[0], [],
        )


class NotifyTests(unittest.TestCase):
    URL_FILE = {'alert': {'notify_url_file': '/etc/homelab-backup/notify-url'}}

    def _notify(self, url, *, ok=False, opener=None, text='Title\n\nbody'):
        sent = []
        opener = opener or (lambda target, body, headers: sent.append(
            (target, body, headers)))
        with mock.patch.object(alerting, 'notification_url', return_value=url):
            delivered = alerting.notify({}, text, ok=ok, opener=opener)
        return delivered, sent

    def test_healthchecks_fail_and_success_endpoints(self):
        delivered, sent = self._notify('https://hc-ping.com/uuid', text='備份 failed')
        self.assertTrue(delivered)
        target, body, headers = sent[0]
        self.assertEqual(target, 'https://hc-ping.com/uuid/fail')
        self.assertEqual(body.decode('utf-8'), '備份 failed')
        self.assertEqual(headers, {'Content-Type': 'text/plain; charset=utf-8'})
        _, sent = self._notify('https://hc-ping.com/uuid', ok=True)
        self.assertEqual(sent[0][0], 'https://hc-ping.com/uuid')
        _, sent = self._notify('https://hc.example.org/ping/abc/')
        self.assertEqual(sent[0][0], 'https://hc.example.org/ping/abc/fail')

    def test_healthchecks_urls_are_recognised(self):
        for url in (
            'https://hc-ping.com/uuid', 'https://eu.hc-ping.com/uuid',
            'https://hc.example.org/ping/abc',
        ):
            self.assertTrue(alerting.is_healthchecks_url(url), url)
        for url in (
            'https://ntfy.sh/topic', 'https://nothc-ping.com/uuid',
            'https://example.org/hooks/abc',
        ):
            self.assertFalse(alerting.is_healthchecks_url(url), url)

    def test_non_healthchecks_url_is_refused_and_nothing_is_sent(self):
        sent = []
        with mock.patch.object(
            alerting, 'read_control_text',
            return_value='https://ntfy.sh/secret-topic\n',
        ), redirect_stderr(StringIO()) as err:
            self.assertIsNone(alerting.notification_url(self.URL_FILE))
            delivered = alerting.notify(
                self.URL_FILE, 'text', opener=lambda *args: sent.append(args),
            )
        self.assertFalse(delivered)
        self.assertEqual(sent, [])
        self.assertIn('WARNING', err.getvalue())
        self.assertIn('only healthchecks ping URLs', err.getvalue())
        self.assertIn('/etc/homelab-backup/notify-url', err.getvalue())
        self.assertNotIn('secret-topic', err.getvalue())

    def test_no_url_configured_is_a_quiet_noop(self):
        self.assertIsNone(alerting.notification_url({}))
        delivered, sent = self._notify(None)
        self.assertFalse(delivered)
        self.assertEqual(sent, [])

    def test_delivery_failure_is_only_a_warning(self):
        def boom(*_args):
            raise urllib.error.URLError('offline')

        with redirect_stderr(StringIO()) as err:
            delivered, _ = self._notify('https://hc-ping.com/uuid', opener=boom)
        self.assertFalse(delivered)
        self.assertIn(
            'WARNING: notification delivery failed: URLError', err.getvalue(),
        )

    def test_any_delivery_exception_is_caught_without_leaking_url(self):
        secret = 'https://hc-ping.com/secret-uuid'
        for error in (
            urllib.error.URLError(f'bad {secret}'),
            RuntimeError(f'unexpected {secret}'),
            KeyError(secret),
        ):
            def boom(*_args, error=error):
                raise error

            with self.subTest(error=type(error).__name__), \
                    redirect_stderr(StringIO()) as err:
                delivered, _ = self._notify(secret, opener=boom)
            self.assertFalse(delivered)
            self.assertEqual(
                err.getvalue().strip(),
                f'WARNING: notification delivery failed: {type(error).__name__}',
            )
            self.assertNotIn('secret-uuid', err.getvalue())

    def test_url_is_read_from_protected_file(self):
        c = self.URL_FILE
        with mock.patch.object(
            alerting, 'read_control_text',
            return_value='\nhttps://hc-ping.com/uuid\n',
        ) as read:
            self.assertEqual(alerting.notification_url(c), 'https://hc-ping.com/uuid')
        read.assert_called_once_with(
            '/etc/homelab-backup/notify-url', private=True,
        )
        with mock.patch.object(
            alerting, 'read_control_text', return_value='not a url',
        ), redirect_stderr(StringIO()):
            self.assertIsNone(alerting.notification_url(c))
        with mock.patch.object(
            alerting, 'read_control_text', side_effect=FileNotFoundError,
        ), redirect_stderr(StringIO()):
            self.assertIsNone(alerting.notification_url(c))

    def test_plain_http_url_is_rejected(self):
        with mock.patch.object(
            alerting, 'read_control_text',
            return_value='http://hc-ping.com/secret-uuid\n',
        ), redirect_stderr(StringIO()) as err:
            self.assertIsNone(alerting.notification_url(self.URL_FILE))
        self.assertIn('https', err.getvalue())
        self.assertNotIn('secret-uuid', err.getvalue())

    def _url_file(self, tmp, mode):
        # Temp files are owned by the test user, which read_control_text
        # accepts for non-root callers just like root ownership in production.
        path = Path(tmp) / 'notify-url'
        path.write_text('https://hc-ping.com/secret-uuid\n', encoding='utf-8')
        path.chmod(mode)
        return {'alert': {'notify_url_file': str(path)}}

    def test_private_url_file_is_accepted(self):
        with tempfile.TemporaryDirectory() as tmp:
            c = self._url_file(tmp, 0o600)
            self.assertEqual(
                alerting.notification_url(c), 'https://hc-ping.com/secret-uuid',
            )

    def test_group_or_world_readable_url_file_is_refused(self):
        for mode in (0o640, 0o644, 0o604):
            with self.subTest(mode=oct(mode)), \
                    tempfile.TemporaryDirectory() as tmp, \
                    redirect_stderr(StringIO()) as err:
                c = self._url_file(tmp, mode)
                self.assertIsNone(alerting.notification_url(c))
            self.assertIn('WARNING: notification URL file is unusable', err.getvalue())
            self.assertIn('group/others', err.getvalue())
            self.assertNotIn('secret-uuid', err.getvalue())


class AlertConfigTests(unittest.TestCase):
    def _load(self, alert):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            path = root / 'config.yaml'
            path.touch()
            data = {
                'version': 1, 'host_id': 'host', 'repository': 'repo',
                'password_file': str(root / 'password'),
                'rclone_config': str(root / 'rclone.conf'),
                'cache_root': str(root / 'cache'),
                'volume_helper_image': 'helper',
                'state_root': str(root / 'state'),
                'lock_file': str(root / 'lock'),
                'services_root': str(root / 'services'),
                'staging_root': str(root / 'staging'),
                'restore_root': str(root / 'restore'),
                'alert': alert,
            }
            with mock.patch.object(config, 'CFG', path), \
                    mock.patch.object(config, 'load_yaml', return_value=data), \
                    redirect_stderr(StringIO()) as err:
                self.stderr = err
                return config.cfg()

    def test_alert_section_is_accepted(self):
        loaded = self._load({
            'max_success_age': '36h',
            'notify_url_file': '/etc/homelab-backup/notify-url',
        })
        self.assertEqual(loaded['alert']['max_success_age'], '36h')

    def test_retired_renotify_after_is_ignored_with_warning(self):
        loaded = self._load({'renotify_after': '24h', 'max_lock_age': '13h'})
        self.assertEqual(loaded['alert'], {'max_lock_age': '13h'})
        self.assertIn(
            'alert.renotify_after is no longer used', self.stderr.getvalue(),
        )

    def test_invalid_alert_values_are_rejected(self):
        for alert in (
            {'max_success_age': 'soon'},
            {'notify_url_file': 'relative/path'},
            {'unknown': 1},
        ):
            with self.subTest(alert=alert), self.assertRaises(SystemExit):
                self._load(alert)


class NotifyFailureCommandTests(unittest.TestCase):
    def test_notify_failure_bypasses_global_lock(self):
        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(cli, 'cfg', return_value={'host_id': 'h'}), \
                mock.patch.object(
                    cli, 'GlobalLock', side_effect=AssertionError('locked'),
                ), mock.patch.object(cli, 'cmd_notify_failure') as handler:
            cli.main(['notify-failure', 'homelab-backup.service'])
        self.assertEqual(handler.call_args.args[1].unit, 'homelab-backup.service')

    def _notify_failure(self, unit, *, journal='line1\nline2\n', delivered=True):
        with mock.patch.object(
            maintenance, 'run', return_value=mock.Mock(stdout=journal),
        ) as run, mock.patch.object(
            maintenance, 'notify', return_value=delivered,
        ) as notify, redirect_stderr(StringIO()) as err:
            maintenance.cmd_notify_failure({'host_id': 'h'}, mock.Mock(unit=unit))
        return run, notify, err.getvalue()

    def test_notify_failure_sends_unit_and_journal_tail(self):
        run, notify, _ = self._notify_failure('homelab-backup.service')
        self.assertIn('homelab-backup.service', run.call_args.args[0])
        text = notify.call_args.args[1]
        self.assertTrue(
            text.startswith('homelab-backup on h: homelab-backup.service failed'),
        )
        self.assertIn('line2', text)
        self.assertNotIn('ok', notify.call_args.kwargs)

    def test_every_failure_pings_and_logs(self):
        # Nothing is remembered between runs: the same unit failing again,
        # minutes later, pings and logs again.
        for _ in range(3):
            _, notify, err = self._notify_failure('homelab-backup.service')
            notify.assert_called_once()
            self.assertEqual(
                err, 'ALERT: systemd unit failed: homelab-backup.service\n',
            )

    def test_undelivered_ping_still_logs_alert(self):
        _, notify, err = self._notify_failure(
            'homelab-backup-check.service', delivered=False,
        )
        notify.assert_called_once()
        self.assertIn('ALERT: systemd unit failed: homelab-backup-check.service', err)
        self.assertIn('WARNING: failure notification was not delivered', err)

    def test_systemd_result_is_included(self):
        with mock.patch.dict('os.environ', {
            'MONITOR_SERVICE_RESULT': 'timeout', 'MONITOR_EXIT_CODE': 'killed',
            'MONITOR_EXIT_STATUS': 'TERM',
        }):
            _, notify, _ = self._notify_failure('homelab-backup.service')
        self.assertIn(
            'result=timeout, exit_code=killed, exit_status=TERM',
            notify.call_args.args[1],
        )

    def test_long_journal_is_capped_through_the_command(self):
        journal = ''.join(f'第{i}行：備份失敗\n' for i in range(2000))
        _, notify, _ = self._notify_failure('homelab-backup.service', journal=journal)
        text = notify.call_args.args[1]
        self.assertLessEqual(len(text.encode('utf-8')), maintenance.NOTIFY_BODY_LIMIT)
        self.assertIn('homelab-backup.service failed', text)
        self.assertIn('第1999行', text)

    def body(self, summary, journal):
        """Text after the title, as _notification_body builds it."""
        text = maintenance._notification_body('h: check failed', summary, journal)
        size = len(text.encode('utf-8'))
        self.assertLessEqual(size, maintenance.NOTIFY_BODY_LIMIT)
        self.assertNotIn('�', text)
        title, body = text.split('\n\n', 1)
        self.assertEqual(title, 'h: check failed')
        return body, size

    def test_long_multibyte_journal_keeps_summary_and_journal_end(self):
        journal = ''.join(f'第{i}行：備份失敗，無法連線到儲存庫\n' for i in range(400))
        body, size = self.body('- svc-a: 錯誤', journal)
        # Cut on a character boundary, so at most 3 bytes short of the limit.
        self.assertGreater(size, maintenance.NOTIFY_BODY_LIMIT - 4)
        summary, tail = body.split('\n\n', 1)
        self.assertEqual(summary, '- svc-a: 錯誤')
        self.assertTrue(tail.startswith('…'))
        self.assertTrue(journal.endswith(tail[1:]))
        self.assertIn('第399行', tail)

    def test_oversized_summary_is_cut_and_journal_dropped(self):
        summary = '服務失敗' * 2000
        body, _ = self.body(summary, 'journal line\n')
        self.assertTrue(body.endswith('…'))
        self.assertTrue(summary.startswith(body[:-1]))
        self.assertNotIn('journal line', body)

    def test_short_body_is_unchanged(self):
        body, _ = self.body('- svc-a: x', 'line1\nline2\n')
        self.assertEqual(body, '- svc-a: x\n\nline1\nline2\n')

    def test_utf8_cuts_never_split_a_character(self):
        text = 'a備份é😀' * 50
        for limit in range(0, 40):
            for cut in (maintenance._utf8_head, maintenance._utf8_tail):
                result = cut(text, limit)
                self.assertLessEqual(len(result.encode('utf-8')), limit)
                self.assertTrue(
                    result.strip('…') in text, (cut.__name__, limit, result),
                )

    def test_alert_is_logged_before_config_loading_fails(self):
        def broken_cfg():
            raise SystemExit(1)

        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(cli, 'cfg', side_effect=broken_cfg), \
                mock.patch.object(cli, 'cmd_notify_failure') as handler, \
                redirect_stderr(StringIO()) as err, \
                self.assertRaises(SystemExit):
            cli.main(['notify-failure', 'homelab-backup.service'])
        handler.assert_not_called()
        self.assertIn(
            'ALERT: systemd unit failed: homelab-backup.service', err.getvalue(),
        )

    def test_alert_is_printed_once_through_the_cli(self):
        with mock.patch.object(cli.os, 'geteuid', return_value=0), \
                mock.patch.object(cli, 'cfg', return_value={'host_id': 'h'}), \
                mock.patch.object(
                    maintenance, 'run', return_value=mock.Mock(stdout=''),
                ), mock.patch.object(maintenance, 'notify', return_value=True), \
                redirect_stderr(StringIO()) as err:
            cli.main(['notify-failure', 'homelab-backup.service'])
        self.assertEqual(err.getvalue().count('ALERT: systemd unit failed'), 1)

    def test_help_mentions_journal_lines(self):
        parser = cli.build_parser()
        sub = next(
            action for action in parser._actions
            if isinstance(action, argparse._SubParsersAction)
        )
        help_text = ' '.join(sub.choices['notify-failure'].format_help().split())
        self.assertIn('last 30 journal lines', help_text)


if __name__ == '__main__':
    unittest.main()
