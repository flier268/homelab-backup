import datetime as dt
import json
import os
import subprocess
import sys

from .backup import backup_one, retention_cmd
from .alerting import notify
from .backup_state import (
    due_status, load_state, save_state, success_staleness,
)
from .btrfs_snapshot import cleanup_snapshot_state, snapshot_state_services
from .common import (
    RUN_DUE_LOCK_RETRIES, CommandError, FailureSummary, GlobalLock,
    _print_command_failure, clear_stale_restic_locks, die, global_lock_holder,
    restic_env, run,
)
from .manifest import (
    manifest, manifests, service_label, valid_service_name, validate_manifest,
)
from .schedule import local_now, parse_duration


def _manifest_error_recorder(failures):
    def record(path, err):
        failures.append(str(path), f'manifest loading failed: {err}')
        print(f'ERROR: manifest loading failed for {path}: {err}', file=sys.stderr)

    return record


def _service_name(m):
    service = m.get('service')
    if not valid_service_name(service):
        raise ValueError(f'invalid manifest service name: {service!r}')
    return service


def cmd_list(c, args):
    now = local_now()
    failures = FailureSummary()
    for m in manifests(c, on_error=_manifest_error_recorder(failures)):
        service = m.get('service', '<unnamed>')
        try:
            service = _service_name(m)
            due, reason, _ = due_status(c, m, now)
            schedule = m['schedule']
            schedule_text = f"cron {schedule['cron']}"
            print(
                f"{service_label(m)}: {schedule_text}; "
                f"{'DUE' if due else reason}; {m['_path']}"
            )
        except Exception as err:
            failures.record_exception(
                service, err,
                message=f'ERROR: list failed for {service}: {{error}}',
                summary_error=f'listing failed: {err}',
            )
            if os.environ.get('BACKUPCTL_DEBUG') == '1':
                raise
    failures.raise_if_any('LIST FAILURES')


STALE_EXIT_CODE = 2
DEFAULT_MAX_LOCK_AGE = '13h'


def _stalled_lock_alert(c, now):
    """Report the global lock holder.

    Returns the alert line when the lock is stalled, otherwise None.
    """
    lock_file = c.get('lock_file')
    if not lock_file:
        return None
    try:
        holder = global_lock_holder(lock_file)
    except OSError as err:
        print(
            f'WARNING: could not inspect global lock {lock_file}: {err}',
            file=sys.stderr,
        )
        return None
    if holder is None:
        return None
    try:
        started = dt.datetime.fromisoformat(holder['started'])
        if started.tzinfo is None:
            raise ValueError('timestamp has no timezone')
    except (TypeError, ValueError):
        print(
            f"WARNING: global lock held by pid={holder['pid']} with unknown "
            f"start time ({holder['started']!r}); cannot tell if it is stalled",
            file=sys.stderr,
        )
        return None
    held_seconds = int((now - started).total_seconds())
    print(json.dumps({
        'lock_holder': {
            'pid': holder['pid'], 'started': holder['started'],
            'held_seconds': held_seconds,
        },
    }), file=sys.stderr)
    max_age = (c.get('alert') or {}).get('max_lock_age', DEFAULT_MAX_LOCK_AGE)
    max_age_seconds = parse_duration(max_age, 'alert.max_lock_age')
    if held_seconds <= max_age_seconds:
        return None
    return (
        f"global lock held by pid={holder['pid']} since {holder['started']} "
        f"({held_seconds}s > {max_age_seconds}s); backup or check may be stalled"
    )


BACKUP_UNIT = 'homelab-backup.service'
MAINTENANCE_UNIT = 'homelab-backup-maintenance.service'
CHECK_UNIT = 'homelab-backup-check.service'
ERROR_LINE_LIMIT = 200
# Bytes per ping body, title included. healthchecks truncates large bodies;
# this stays far below its limit and keeps the end of the journal readable.
NOTIFY_BODY_LIMIT = 3900


def _first_line(error, limit=ERROR_LINE_LIMIT):
    """First non-empty line of an error, truncated for notification bodies."""
    lines = [line.strip() for line in str(error).splitlines() if line.strip()]
    line = lines[0] if lines else '-'
    return line if len(line) <= limit else line[:limit - 1] + '…'


def _failed_units():
    """Backup units that systemd currently reports as failed.

    A oneshot unit stays failed until its next start, so a failed weekly
    maintenance or check is still visible here hours later. Without a usable
    systemctl nothing is reported.
    """
    units = (BACKUP_UNIT, MAINTENANCE_UNIT, CHECK_UNIT)
    try:
        states = subprocess.run(
            ['systemctl', 'is-failed', *units],
            capture_output=True, text=True, check=False, timeout=30,
        ).stdout.split()
    except (OSError, subprocess.SubprocessError):
        return []
    if len(states) != len(units):
        return []
    return [unit for unit, state in zip(units, states) if state == 'failed']


def _notify_status(c, stale, failing, lock_alert, status_errors):
    """Send the success ping, or a /fail ping describing every problem.

    This is the only sender of success pings. ``failing`` (services whose
    latest attempt failed but are not stale yet) and failed units do not
    change the exit code; they only hold the success ping back, so a failure
    that notify-failure reported keeps the check down until it is fixed.
    """
    host = c.get('host_id', '?')
    held_back = [
        f"{service}: latest backup attempt failed"
        f"; last error {_first_line(state.get('last_error') or '-')}"
        for service, state in failing
    ] + [f'{unit} is in failed state' for unit in _failed_units()]
    for line in held_back:
        print(f'not sending a success ping: {line}', file=sys.stderr)
    problems = []
    if stale:
        problems.append('backups are stale')
    if lock_alert:
        problems.append('backup appears stalled')
    if status_errors:
        problems.append('status check failed')
    if held_back:
        problems.append('latest run failed')
    if not problems:
        notify(
            c, f'homelab-backup on {host}: OK\n\nall scheduled backups are fresh',
            ok=True,
        )
        return
    lines = [
        f"{service}: last success {state.get('last_success_at') or 'never'}"
        f"; last error {_first_line(state.get('last_error') or '-')}"
        for service, state, _ in stale
    ]
    if lock_alert:
        lines.append(lock_alert)
    lines.extend(
        f'status error: {operation}: {_first_line(error)}'
        for operation, error in status_errors
    )
    lines.extend(held_back)
    title = f"homelab-backup on {host}: {'; '.join(problems)}"
    notify(c, _notification_body(title, '\n'.join(lines), ''))


def cmd_status(c, args):
    now = local_now()
    failures = FailureSummary()
    max_age = getattr(args, 'max_age', None)
    max_age_seconds = (
        parse_duration(max_age, '--max-age') if isinstance(max_age, str) else None
    )
    stale = []
    failing = []
    for m in manifests(c, on_error=_manifest_error_recorder(failures)):
        service = m.get('service', '<unnamed>')
        try:
            service = _service_name(m)
            due, reason, _ = due_status(c, m, now)
        except Exception as err:
            failures.record_exception(
                service, err,
                message=f'ERROR: status schedule failed for {service}: {{error}}',
                summary_error=f'schedule status failed: {err}',
            )
            if os.environ.get('BACKUPCTL_DEBUG') == '1':
                raise
            continue
        try:
            state = load_state(c, service)
            staleness = success_staleness(
                c, m, state, now, max_age_seconds=max_age_seconds,
            )
        except Exception as err:
            failures.record_exception(
                service, err,
                message=f'ERROR: state loading failed for {service}: {{error}}',
                summary_error=f'state loading failed: {err}',
            )
            if os.environ.get('BACKUPCTL_DEBUG') == '1':
                raise
            continue
        print(json.dumps({
            'service': service, 'due': due, 'schedule_status': reason,
            'last_result': state.get('last_result'),
            'last_success_at': state.get('last_success_at'),
            'last_duration_seconds': state.get('last_duration_seconds'),
            'last_error': state.get('last_error'),
            'last_retention_error': state.get('last_retention_error'),
            **staleness,
        }, ensure_ascii=False))
        if staleness['stale']:
            stale.append((service, state, staleness))
        elif state.get('last_result') == 'failed' \
                and (m.get('schedule') or {}).get('enabled', True) is not False:
            # run-due retries it; until that succeeds the failure is ongoing.
            failing.append((service, state))
    for service, state, staleness in stale:
        print(
            f"ALERT: {service}: no successful backup within "
            f"{staleness['max_success_age_seconds']}s "
            f"(last success: {state.get('last_success_at') or 'never'}; "
            f"last error: {state.get('last_error') or '-'})",
            file=sys.stderr,
        )
    lock_alert = _stalled_lock_alert(c, now)
    if lock_alert:
        print(f'ALERT: {lock_alert}', file=sys.stderr)
    if getattr(args, 'notify', False) is True:
        _notify_status(c, stale, failing, lock_alert, failures.items)
    failures.raise_if_any('STATUS FAILURES')
    if stale or lock_alert:
        raise SystemExit(STALE_EXIT_CODE)


def print_unit_failure_alert(unit):
    print(f'ALERT: systemd unit failed: {unit}', file=sys.stderr)


def cmd_notify_failure(c, args):
    """Entry point for systemd OnFailure= (homelab-backup-notify@.service).

    Every call logs the ALERT line and sends a /fail ping with the unit name
    and the tail of its journal. Nothing is throttled or remembered:
    healthchecks only notifies when the check changes state.
    """
    unit = args.unit
    if getattr(args, 'alert_printed', False) is not True:
        print_unit_failure_alert(unit)
    try:
        journal = run(
            ['journalctl', '--unit', unit, '--lines', '30', '--no-pager',
             '--output', 'cat'],
            capture=True, check=False,
        ).stdout or ''
    except Exception as err:  # noqa: BLE001 - journal is optional context
        journal = f'(journal unavailable: {err})'
    # The failed run's result, passed by systemd >= 251 to OnFailure= units.
    summary = ', '.join(
        f'{name}={value}' for name, value in (
            ('result', os.environ.get('MONITOR_SERVICE_RESULT')),
            ('exit_code', os.environ.get('MONITOR_EXIT_CODE')),
            ('exit_status', os.environ.get('MONITOR_EXIT_STATUS')),
        ) if value
    )
    title = f"homelab-backup on {c.get('host_id', '?')}: {unit} failed"
    if not notify(c, _notification_body(title, summary, journal)):
        print(
            'WARNING: failure notification was not delivered '
            '(alert.notify_url_file not configured or unreachable)',
            file=sys.stderr,
        )


def _utf8(text):
    return str(text).encode('utf-8', 'replace')


def _utf8_head(text, limit):
    """``text`` cut to at most ``limit`` UTF-8 bytes, keeping its start."""
    data = _utf8(text)
    if len(data) <= limit:
        return data.decode('utf-8')
    marker = _utf8('…')
    if limit < len(marker):
        return ''
    # Dropping the bytes of a split character keeps the result valid UTF-8.
    return (data[:limit - len(marker)] + marker).decode('utf-8', 'ignore')


def _utf8_tail(text, limit):
    """``text`` cut to at most ``limit`` UTF-8 bytes, keeping its end."""
    data = _utf8(text)
    if len(data) <= limit:
        return data.decode('utf-8')
    marker = _utf8('…')
    if limit < len(marker):
        return ''
    return (marker + data[len(data) - limit + len(marker):]).decode(
        'utf-8', 'ignore',
    )


def _notification_body(title, summary, journal):
    """Title, summary, then as much of the journal's end as fits.

    The whole text stays within NOTIFY_BODY_LIMIT bytes.
    """
    title = _utf8_head(title, NOTIFY_BODY_LIMIT)
    budget = max(0, NOTIFY_BODY_LIMIT - len(_utf8(title)) - len(b'\n\n'))
    summary = _utf8_head(summary, budget) if summary else ''
    budget -= len(_utf8(summary)) + (len(b'\n\n') if summary else 0)
    journal = _utf8_tail(journal, budget) if journal and budget > 0 else ''
    return '\n\n'.join(part for part in (title, summary, journal) if part)


def cmd_run_due(c, args):
    with GlobalLock(
        c['lock_file'], nonblocking=True, retries=RUN_DUE_LOCK_RETRIES,
    ) as acquired:
        if not acquired:
            print('SKIP: another backup or maintenance process is still running')
            return
        now = local_now()
        due = []
        failures = FailureSummary()
        for m in manifests(c, on_error=_manifest_error_recorder(failures)):
            service = m.get('service', '<unnamed>')
            try:
                service = _service_name(m)
                is_due, reason, _ = due_status(c, m, now)
            except Exception as err:
                failures.record_exception(
                    service, err,
                    message=f'ERROR: schedule planning failed for {service}: {{error}}',
                    summary_error=f'schedule planning failed: {err}',
                )
                if os.environ.get('BACKUPCTL_DEBUG') == '1':
                    raise
                continue
            print(
                f"{service_label(m)}: "
                f"{'DUE' if is_due else 'skip'} ({reason})"
            )
            if is_due:
                due.append(m)
        if not due:
            print('No backups are due.')
        else:
            clear_stale_restic_locks(c)
        for m in due:
            print(f"\n== Scheduled backup: {service_label(m)} ==")
            try:
                backup_one(c, m)
            except Exception as err:
                failures.record_exception(
                    m['service'], err,
                    message=(
                        f"ERROR: scheduled backup failed for "
                        f"{service_label(m)}: {{error}}"
                    ),
                )
                if os.environ.get('BACKUPCTL_DEBUG') == '1':
                    raise
        failures.raise_if_any('SCHEDULED BACKUP FAILURES')


def cmd_snapshots(c, args):
    env = restic_env(c)
    cmd = ['restic', 'snapshots', '--host', c['host_id']]
    if args.service:
        cmd += ['--tag', f'service:{args.service}']
    run(cmd, env=env)
    if not args.service:
        print('\nSpecify a service to include retention reasons: '
              'backupctl snapshots SERVICE')
        return

    try:
        m = manifest(c, args.service)
        validate_manifest(m)
    except Exception as err:
        print(
            f'WARNING: retention preview unavailable for {args.service}: {err}',
            file=sys.stderr,
        )
        return

    print(f'\n== Retention preview: {args.service} ==')
    run(retention_cmd(c, m, dry_run=True), env=env)


def cmd_maintenance(c, args):
    with GlobalLock(c['lock_file'], nonblocking=args.no_wait) as acquired:
        if not acquired:
            print('SKIP: backup or maintenance is still running')
            return
        clear_stale_restic_locks(c)
        failures = FailureSummary()
        if not args.dry_run:
            try:
                snapshot_services = snapshot_state_services(c)
            except Exception as err:
                failures.record_exception(
                    'Btrfs snapshot recovery', err,
                    message='ERROR: Btrfs snapshot journal scan failed: {error}',
                )
                snapshot_services = []
            for service in snapshot_services:
                try:
                    cleanup_snapshot_state(c, service)
                except Exception as err:
                    failures.record_exception(
                        service, err,
                        message=(
                            'ERROR: Btrfs snapshot recovery failed for '
                            f'{service}: {{error}}'
                        ),
                        summary_error=f'Btrfs snapshot recovery failed: {err}',
                    )
                    if os.environ.get('BACKUPCTL_DEBUG') == '1':
                        raise
        for m in manifests(c, on_error=_manifest_error_recorder(failures)):
            service = m.get('service', '<unnamed>')
            print(f"\n== Retention: {service_label(m)} ==")
            try:
                service = _service_name(m)
            except Exception as err:
                failures.record_exception(
                    service, err,
                    command_context=f'Retention failed for {service}',
                    message=f'ERROR: retention failed for {service}: {{error}}',
                )
                if os.environ.get('BACKUPCTL_DEBUG') == '1':
                    raise
                continue
            try:
                run(retention_cmd(c, m, dry_run=args.dry_run), env=restic_env(c))
            except Exception as err:
                failures.record_exception(
                    service, err,
                    command_context=f'Retention failed for {service}',
                    message=f'ERROR: retention failed for {service}: {{error}}',
                )
                if os.environ.get('BACKUPCTL_DEBUG') == '1':
                    raise
                continue
            if not args.dry_run:
                try:
                    state = load_state(c, service)
                    if state.get('last_retention_error') is not None:
                        state['last_retention_error'] = None
                        save_state(c, service, state)
                except Exception as err:
                    failures.record_exception(
                        service, err,
                        message=(
                            'ERROR: retention state update failed for '
                            f'{service}: {{error}}'
                        ),
                        summary_error=f'retention state update failed: {err}',
                    )
                    if os.environ.get('BACKUPCTL_DEBUG') == '1':
                        raise
        if not args.dry_run:
            try:
                run(['restic', 'prune'], env=restic_env(c))
            except Exception as err:
                failures.record_exception(
                    'repository prune', err,
                    command_context='Repository prune failed',
                    message='ERROR: repository prune failed: {error}',
                )
                if os.environ.get('BACKUPCTL_DEBUG') == '1':
                    raise
        failures.raise_if_any('MAINTENANCE FAILURES')


def cmd_check(c, args):
    with GlobalLock(c['lock_file'], nonblocking=args.no_wait) as acquired:
        if not acquired:
            print('SKIP: backup or maintenance is still running')
            return
        clear_stale_restic_locks(c)
        cmd = ['restic', 'check']
        subset = (c.get('check') or {}).get('read_data_subset')
        if subset:
            cmd += ['--read-data-subset', str(subset)]
        run(cmd, env=restic_env(c))


def cmd_unlock(c, args):
    with GlobalLock(c['lock_file'], nonblocking=True) as acquired:
        if not acquired:
            die('another backupctl process is running')
        run(['restic', 'unlock'], env=restic_env(c))
