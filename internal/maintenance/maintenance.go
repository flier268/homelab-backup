package maintenance

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/backup"
	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

const (
	// StaleExitCode is the exit status of status for stale or stalled backups.
	StaleExitCode     = 2
	defaultMaxLockAge = "13h"
	BackupUnit        = "homelab-backup.service"
	MaintenanceUnit   = "homelab-backup-maintenance.service"
	CheckUnit         = "homelab-backup-check.service"
	errorLineLimit    = 200
	// NotifyBodyLimit is the byte cap of one ping body, title included.
	NotifyBodyLimit = 3900
)

func str(v any) string {
	s, _ := v.(string)
	return s
}

func printf(format string, args ...any) { fmt.Fprintf(stdio.Out, format, args...) }

func warnf(format string, args ...any) { fmt.Fprintf(stdio.Err, format, args...) }

func debug() bool { return os.Getenv("BACKUPCTL_DEBUG") == "1" }

// record adds err to the failure summary. It returns err when it must
// propagate: it is not an errs.Recoverable, or BACKUPCTL_DEBUG is 1.
func record(f *runner.FailureSummary, operation string, err error, opts runner.RecordOptions) error {
	if !errs.Is(err, errs.Recoverable) {
		return err
	}
	f.RecordException(operation, err, opts)
	if debug() {
		return err
	}
	return nil
}

// manifestErrorRecorder returns the callback that notes a manifest that
// failed to load in f and warns about it.
func manifestErrorRecorder(f *runner.FailureSummary) func(string, error) {
	return func(path string, err error) {
		f.Append(path, "manifest loading failed: "+err.Error())
		warnf("ERROR: manifest loading failed for %s: %v\n", path, err)
	}
}

// manifestName returns m's service, or "<unnamed>" when it has none.
func manifestName(m types.ServiceManifest) string {
	v, ok := m["service"]
	if !ok {
		return "<unnamed>"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// serviceName returns the validated service name of m.
func serviceName(m types.ServiceManifest) (string, error) {
	if !manifest.ValidServiceName(m["service"]) {
		return "", errs.Invalidf("invalid manifest service name: %s", errs.Quote(manifestName(m)))
	}
	return str(m["service"]), nil
}

// locked runs fn under the global lock; busy runs when it is held elsewhere.
func locked(c types.GlobalConfig, opts lock.Options, busy, fn func() error) error {
	held, err := acquire(str(c["lock_file"]), opts)
	if errors.Is(err, lock.ErrBusy) {
		return busy()
	}
	if err != nil {
		return err
	}
	defer held.Release()
	return fn()
}

func skip(message string) func() error {
	return func() error {
		printf("SKIP: %s\n", message)
		return nil
	}
}

// CmdList prints each enabled service with its cron schedule and whether it
// is due. Failures are summarised at the end (exit status 1).
func CmdList(c types.GlobalConfig) error {
	at := now()
	var failures runner.FailureSummary
	ms, err := loadManifests(c, false, manifestErrorRecorder(&failures))
	if err != nil {
		return err
	}
	for _, m := range ms {
		service := manifestName(m)
		err := func() error {
			var err error
			if service, err = serviceName(m); err != nil {
				return err
			}
			due, err := dueStatus(c, m, at)
			if err != nil {
				return err
			}
			sched, _ := m["schedule"].(map[string]any)
			cron, ok := sched["cron"]
			if !ok {
				return errs.Errorf(errs.MissingKey, "schedule for service %s has no cron", service)
			}
			status := due.Reason
			if due.Due {
				status = "DUE"
			}
			printf("%s: cron %v; %s; %v\n", manifest.ServiceLabel(m), cron, status, m["_path"])
			return nil
		}()
		if err != nil {
			if err := record(&failures, service, err, runner.RecordOptions{
				Message:      "ERROR: list failed for " + service + ": {error}",
				SummaryError: "listing failed: " + err.Error(),
			}); err != nil {
				return err
			}
		}
	}
	return failures.RaiseIfAny("LIST FAILURES")
}

// stalledLockAlert returns the alert text when the global
// lock holder has held it longer than alert.max_lock_age, otherwise "".
func stalledLockAlert(c types.GlobalConfig, at time.Time) (string, error) {
	lockFile := str(c["lock_file"])
	if lockFile == "" {
		return "", nil
	}
	holder, err := lock.Holder(lockFile)
	if err != nil {
		warnf("WARNING: could not inspect global lock %s: %v\n", lockFile, err)
		return "", nil
	}
	if holder == nil {
		return "", nil
	}
	var pid any // JSON null when the holder line has no pid
	if holder.PID != 0 {
		pid = holder.PID
	}
	started, ok := backupstate.ParseISO(holder.Started)
	if !ok {
		warnf("WARNING: global lock held by pid=%v with unknown start time (%q); cannot tell if it is stalled\n",
			holder.PID, holder.Started)
		return "", nil
	}
	held := int64(at.Sub(started).Seconds())
	line, _ := json.Marshal(map[string]any{"lock_holder": map[string]any{
		"pid": pid, "started": holder.Started, "held_seconds": held,
	}})
	warnf("%s\n", line)
	alert, _ := c["alert"].(map[string]any)
	maxAge, ok := alert["max_lock_age"]
	if !ok {
		maxAge = defaultMaxLockAge
	}
	maxSeconds, err := schedule.ParseDuration(maxAge, "alert.max_lock_age")
	if err != nil {
		return "", err
	}
	if held <= maxSeconds {
		return "", nil
	}
	return fmt.Sprintf("global lock held by pid=%v since %s (%ds > %ds); backup or check may be stalled",
		holder.PID, holder.Started, held, maxSeconds), nil
}

func isPySpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// firstLine returns the first non-empty line of an error,
// truncated (by characters) for notification bodies.
func firstLine(text string) string {
	lines := strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("\n\r\v\f\x1c\x1d\x1e\u0085  ", r)
	})
	for _, line := range lines {
		if line = strings.TrimFunc(line, isPySpace); line != "" {
			if runes := []rune(line); len(runes) > errorLineLimit {
				return string(runes[:errorLineLimit-1]) + "…"
			}
			return line
		}
	}
	return "-"
}

// systemdFailedUnits returns the backup units systemd reports
// as failed. Without a usable systemctl nothing is reported.
func systemdFailedUnits() []string {
	units := []string{BackupUnit, MaintenanceUnit, CheckUnit}
	result, err := run(append([]string{"systemctl", "is-failed"}, units...), runner.Options{
		Capture: true, NoCheck: true, Quiet: true, Timeout: 30 * time.Second,
	})
	states := strings.Fields(result.Stdout)
	if errs.KeepPending(err) || err != nil || len(states) != len(units) {
		return nil
	}
	var failed []string
	for i, unit := range units {
		if states[i] == "failed" {
			failed = append(failed, unit)
		}
	}
	return failed
}

// or is "a or b" for a state value.
func or(v any, fallback string) string {
	if v == nil || v == "" {
		return fallback
	}
	return fmt.Sprint(v)
}

type staleService struct {
	service string
	state   types.BackupState
	max     *int64
}

// notifyStatus sends the success ping, or a /fail ping
// describing every problem. failing services and failed units only hold the
// success ping back; they do not change the exit status.
func notifyStatus(c types.GlobalConfig, stale []staleService, failing []staleService, lockAlert string, statusErrors []runner.Failure) {
	host := or(c["host_id"], "?")
	var heldBack []string
	for _, f := range failing {
		heldBack = append(heldBack, fmt.Sprintf("%s: latest backup attempt failed; last error %s",
			f.service, firstLine(or(f.state["last_error"], "-"))))
	}
	for _, unit := range failedUnits() {
		heldBack = append(heldBack, unit+" is in failed state")
	}
	for _, line := range heldBack {
		warnf("not sending a success ping: %s\n", line)
	}
	var problems []string
	for _, p := range []struct {
		when bool
		text string
	}{
		{len(stale) > 0, "backups are stale"},
		{lockAlert != "", "backup appears stalled"},
		{len(statusErrors) > 0, "status check failed"},
		{len(heldBack) > 0, "latest run failed"},
	} {
		if p.when {
			problems = append(problems, p.text)
		}
	}
	if len(problems) == 0 {
		notify(c, fmt.Sprintf("homelab-backup on %s: OK\n\nall scheduled backups are fresh", host), true)
		emit(c, alerting.NewEvent(alerting.EventStatusOK, fmt.Sprintf("homelab-backup on %s: OK", host),
			"all scheduled backups are fresh", ""))
		return
	}
	var lines []string
	for _, s := range stale {
		lines = append(lines, fmt.Sprintf("%s: last success %s; last error %s",
			s.service, or(s.state["last_success_at"], "never"), firstLine(or(s.state["last_error"], "-"))))
	}
	if lockAlert != "" {
		lines = append(lines, lockAlert)
	}
	for _, e := range statusErrors {
		lines = append(lines, fmt.Sprintf("status error: %s: %s", e.Operation, firstLine(e.Error)))
	}
	lines = append(lines, heldBack...)
	title := fmt.Sprintf("homelab-backup on %s: %s", host, strings.Join(problems, "; "))
	notify(c, notificationBody(title, strings.Join(lines, "\n"), ""), false)
	emit(c, alerting.NewEvent(alerting.EventStatusAlert, title, strings.Join(lines, "\n"), ""))
}

// StatusArgs are the arguments of "backupctl status". MaxAge is the
// --max-age duration; "" means the flag was not given.
type StatusArgs struct {
	MaxAge string
	Notify bool
}

// CmdStatus prints one JSON line per service on stdout, ALERT
// lines on stderr. Exit status: 2 (errs.Exit(StaleExitCode)) when a service
// is stale or the lock is stalled; 1 for status's own failures or an
// invalid --max-age or alert.max_lock_age; 0 otherwise. A stale exit takes
// the lower precedence: failures are reported first.
func CmdStatus(c types.GlobalConfig, args StatusArgs) error {
	at := now()
	var failures runner.FailureSummary
	var maxAge int64
	if args.MaxAge != "" {
		var err error
		if maxAge, err = schedule.ParseDuration(args.MaxAge, "--max-age"); err != nil {
			return err
		}
	}
	ms, err := loadManifests(c, false, manifestErrorRecorder(&failures))
	if err != nil {
		return err
	}
	var stale, failing []staleService
	enc := json.NewEncoder(stdio.Out)
	enc.SetEscapeHTML(false)
	for _, m := range ms {
		service := manifestName(m)
		due, err := func() (backupstate.Due, error) {
			var err error
			if service, err = serviceName(m); err != nil {
				return backupstate.Due{}, err
			}
			return dueStatus(c, m, at)
		}()
		if err != nil {
			if err := record(&failures, service, err, runner.RecordOptions{
				Message:      "ERROR: status schedule failed for " + service + ": {error}",
				SummaryError: "schedule status failed: " + err.Error(),
			}); err != nil {
				return err
			}
			continue
		}
		state, staleness, err := func() (types.BackupState, backupstate.Staleness, error) {
			state, err := loadState(c, service)
			if err != nil {
				return nil, backupstate.Staleness{}, err
			}
			staleness, err := backupstate.SuccessStaleness(c, m, state, at, maxAge)
			return state, staleness, err
		}()
		if err != nil {
			if err := record(&failures, service, err, runner.RecordOptions{
				Message:      "ERROR: state loading failed for " + service + ": {error}",
				SummaryError: "state loading failed: " + err.Error(),
			}); err != nil {
				return err
			}
			continue
		}
		if err := enc.Encode(map[string]any{
			"service": service, "due": due.Due, "schedule_status": due.Reason,
			"last_result":              state["last_result"],
			"last_success_at":          state["last_success_at"],
			"last_duration_seconds":    state["last_duration_seconds"],
			"last_error":               state["last_error"],
			"last_retention_error":     state["last_retention_error"],
			"stale":                    staleness.Stale,
			"last_success_age_seconds": staleness.LastSuccessAge,
			"max_success_age_seconds":  staleness.MaxSuccessAge,
		}); err != nil {
			return errs.FromOS(err)
		}
		entry := staleService{service, state, staleness.MaxSuccessAge}
		sched, _ := m["schedule"].(map[string]any)
		if staleness.Stale {
			stale = append(stale, entry)
		} else if state["last_result"] == "failed" && sched["enabled"] != false {
			// run-due retries it; until that succeeds the failure is ongoing.
			failing = append(failing, entry)
		}
	}
	for _, s := range stale {
		var limit int64
		if s.max != nil {
			limit = *s.max
		}
		warnf("ALERT: %s: no successful backup within %ds (last success: %s; last error: %s)\n",
			s.service, limit, or(s.state["last_success_at"], "never"), or(s.state["last_error"], "-"))
	}
	lockAlert, err := stalledLockAlert(c, at)
	if err != nil {
		return err
	}
	if lockAlert != "" {
		warnf("ALERT: %s\n", lockAlert)
	}
	if args.Notify {
		notifyStatus(c, stale, failing, lockAlert, failures.Items)
		// The ping leaves an interrupt pending (errs.KeepPending).
		if err := errs.TakeInterrupt(); err != nil {
			return err
		}
	}
	if err := failures.RaiseIfAny("STATUS FAILURES"); err != nil {
		return err
	}
	if len(stale) > 0 || lockAlert != "" {
		return errs.Exit(StaleExitCode)
	}
	return nil
}

// PrintUnitFailureAlert prints the ALERT line for a failed systemd unit.
func PrintUnitFailureAlert(unit string) {
	warnf("ALERT: systemd unit failed: %s\n", unit)
}

// NotifyFailureArgs are the arguments of "backupctl notify-failure".
// AlertPrinted is set by the CLI after it called PrintUnitFailureAlert
// itself, before loading the config.
type NotifyFailureArgs struct {
	Unit         string
	AlertPrinted bool
}

// CmdNotifyFailure is the OnFailure= entry point: log
// the ALERT line and send a /fail ping with the unit and its journal tail.
// A ping that is not delivered is a warning; the exit status stays 0.
func CmdNotifyFailure(c types.GlobalConfig, args NotifyFailureArgs) error {
	if !args.AlertPrinted {
		PrintUnitFailureAlert(args.Unit)
	}
	journal := ""
	result, err := run([]string{"journalctl", "--unit", args.Unit, "--lines", "30", "--no-pager", "--output", "cat"},
		runner.Options{Capture: true, NoCheck: true})
	if err != nil && !errs.Is(err, errs.Recoverable) {
		return err
	}
	if err != nil {
		journal = fmt.Sprintf("(journal unavailable: %v)", err)
	} else {
		journal = result.Stdout
	}
	// The failed run's result, passed by systemd >= 251 to OnFailure= units.
	var parts []string
	for _, p := range [][2]string{
		{"result", "MONITOR_SERVICE_RESULT"}, {"exit_code", "MONITOR_EXIT_CODE"}, {"exit_status", "MONITOR_EXIT_STATUS"},
	} {
		if v := os.Getenv(p[1]); v != "" {
			parts = append(parts, p[0]+"="+v)
		}
	}
	title := fmt.Sprintf("homelab-backup on %s: %s failed", or(c["host_id"], "?"), args.Unit)
	body := notificationBody(title, strings.Join(parts, ", "), journal)
	delivered := notify(c, body, false)
	// Webhooks get the summary and journal without the title, which is
	// shown separately.
	delivered = emit(c, alerting.NewEvent(alerting.EventUnitFailed, title,
		strings.TrimPrefix(strings.TrimPrefix(body, title), "\n\n"), "")) > 0 || delivered
	// The ping leaves an interrupt pending (errs.KeepPending).
	if err := errs.TakeInterrupt(); err != nil {
		return err
	}
	if !delivered {
		if len(alerting.Webhooks(c)) == 0 {
			warnf("WARNING: failure notification was not delivered (alert.notify_url_file not configured or unreachable)\n")
		} else {
			warnf("WARNING: failure notification was not delivered (alert.notify_url_file and alert.webhooks not configured, filtered out or unreachable)\n")
		}
	}
	return nil
}

const marker = "…"

func utf8Bytes(text string) []byte { return []byte(strings.ToValidUTF8(text, "�")) }

// utf8Head cuts text to at most limit UTF-8 bytes, keeping its start, on a
// character boundary.
func utf8Head(text string, limit int) string {
	data := utf8Bytes(text)
	if len(data) <= limit {
		return string(data)
	}
	if limit < len(marker) {
		return ""
	}
	data = data[:limit-len(marker)]
	for !utf8.Valid(data) {
		data = data[:len(data)-1]
	}
	return string(data) + marker
}

// utf8Tail cuts text to at most limit UTF-8 bytes, keeping its end, on a
// character boundary.
func utf8Tail(text string, limit int) string {
	data := utf8Bytes(text)
	if len(data) <= limit {
		return string(data)
	}
	if limit < len(marker) {
		return ""
	}
	data = data[len(data)-limit+len(marker):]
	for len(data) > 0 && !utf8.RuneStart(data[0]) {
		data = data[1:]
	}
	return marker + string(data)
}

// notificationBody joins title, summary, then as much
// of the journal's end as fits; the whole text stays within NotifyBodyLimit
// bytes.
func notificationBody(title, summary, journal string) string {
	const sep = "\n\n"
	title = utf8Head(title, NotifyBodyLimit)
	budget := max(0, NotifyBodyLimit-len(title)-len(sep))
	if summary != "" {
		summary = utf8Head(summary, budget)
		budget -= len(summary) + len(sep)
	}
	if journal != "" && budget > 0 {
		journal = utf8Tail(journal, budget)
	} else {
		journal = ""
	}
	var parts []string
	for _, p := range []string{title, summary, journal} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, sep)
}

// CmdRunDue backs up every service whose schedule says it
// is due, under the global lock with retries. A busy lock prints SKIP and
// returns nil. One service failing does not stop the others; failures are
// summarised at the end (exit status 1).
func CmdRunDue(c types.GlobalConfig) error {
	return locked(c, lock.Options{NonBlocking: true, Retries: lock.RunDueLockRetries},
		skip("another backup or maintenance process is still running"), func() error {
			at := now()
			var due []types.ServiceManifest
			var failures runner.FailureSummary
			ms, err := loadManifests(c, false, manifestErrorRecorder(&failures))
			if err != nil {
				return err
			}
			for _, m := range ms {
				service := manifestName(m)
				d, err := func() (backupstate.Due, error) {
					var err error
					if service, err = serviceName(m); err != nil {
						return backupstate.Due{}, err
					}
					return dueStatus(c, m, at)
				}()
				if err != nil {
					if err := record(&failures, service, err, runner.RecordOptions{
						Message:      "ERROR: schedule planning failed for " + service + ": {error}",
						SummaryError: "schedule planning failed: " + err.Error(),
					}); err != nil {
						return err
					}
					continue
				}
				verdict := "skip"
				if d.Due {
					verdict = "DUE"
					due = append(due, m)
				}
				printf("%s: %s (%s)\n", manifest.ServiceLabel(m), verdict, d.Reason)
			}
			if len(due) == 0 {
				printf("No backups are due.\n")
			} else {
				clearStaleLocks(c)
			}
			for _, m := range due {
				label := manifest.ServiceLabel(m)
				printf("\n== Scheduled backup: %s ==\n", label)
				err := backupOne(c, m, false)
				detail := ""
				if err != nil {
					detail = runner.DescribeFailure(err)
				}
				backupResult(c, str(m["service"]), label, err, detail)
				if err != nil {
					if err := record(&failures, str(m["service"]), err, runner.RecordOptions{
						Message: "ERROR: scheduled backup failed for " + label + ": {error}",
					}); err != nil {
						return err
					}
				}
			}
			return failures.RaiseIfAny("SCHEDULED BACKUP FAILURES")
		})
}

// SnapshotsArgs are the arguments of "backupctl snapshots"; Service may be
// "". MissingManifest lists only the snapshots of services that have no
// backup.yaml below services_root.
type SnapshotsArgs struct {
	Service, FromHost string
	MissingManifest   bool
}

// CmdSnapshots lists restic snapshots for the selected host. For a local host
// and one service, it also shows a retention preview. A CommandError from
// restic is returned as is (the CLI exits with its status).
func CmdSnapshots(c types.GlobalConfig, args SnapshotsArgs) error {
	env, err := resticEnv(c)
	if err != nil {
		return err
	}
	localHost := str(c["host_id"])
	host := args.FromHost
	if host == "" {
		host = localHost
	}
	if args.MissingManifest {
		if args.Service != "" {
			return errs.Die("--missing-manifest lists every service; do not name a service")
		}
		return snapshotsMissingManifest(c, env, host, host != localHost)
	}
	cmd := []string{"restic", "snapshots", "--host", host}
	if args.Service != "" {
		cmd = append(cmd, "--tag", "service:"+args.Service)
	}
	if _, err := run(cmd, runner.Options{Env: env}); err != nil {
		return err
	}
	if host != localHost {
		return nil
	}
	if args.Service == "" {
		printf("\nSpecify a service to include retention reasons: backupctl snapshots SERVICE\n")
		return nil
	}
	m, err := loadManifest(c, args.Service)
	if err == nil {
		err = validateManifest(m)
	}
	if err != nil {
		warnf("WARNING: retention preview unavailable for %s: %v\n", args.Service, err)
		return nil
	}
	printf("\n== Retention preview: %s ==\n", args.Service)
	_, err = run(backup.RetentionCmd(c, m, false, true), runner.Options{Env: env})
	return err
}

// snapshotsMissingManifest lists host's snapshots of the services that have
// no backup.yaml below services_root: lost, or not installed yet on a new
// host during disaster recovery. Such a snapshot can still be downloaded;
// its _meta/backup.yaml is the manifest to review and install.
func snapshotsMissingManifest(c types.GlobalConfig, env map[string]string, host string, otherHost bool) error {
	local, err := localServices(c)
	if err != nil {
		return err
	}
	res, err := run([]string{"restic", "snapshots", "--json", "--host", host}, runner.Options{Env: env, Capture: true})
	if err != nil {
		return err
	}
	stdout := strings.TrimSpace(res.Stdout)
	if stdout == "" {
		stdout = "[]"
	}
	var snapshots []struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal([]byte(stdout), &snapshots); err != nil {
		return errs.Errorf(errs.Failed, "invalid JSON from restic snapshots: %w", err)
	}
	var missing []string
	for _, snapshot := range snapshots {
		for _, tag := range snapshot.Tags {
			if name, ok := strings.CutPrefix(tag, "service:"); ok && manifest.ValidServiceName(name) && !local[name] {
				missing = append(missing, name)
			}
		}
	}
	slices.Sort(missing)
	missing = slices.Compact(missing)
	root := str(c["services_root"])
	if len(missing) == 0 {
		printf("Every service with snapshots on host %s has a backup.yaml under %s.\n", host, root)
		return nil
	}
	printf("Services with snapshots on host %s but no backup.yaml under %s: %s\n\n", host, root, strings.Join(missing, ", "))
	cmd := []string{"restic", "snapshots", "--host", host}
	for _, name := range missing {
		cmd = append(cmd, "--tag", "service:"+name)
	}
	if _, err := run(cmd, runner.Options{Env: env}); err != nil {
		return err
	}
	from := ""
	if otherHost {
		from = " --from-host " + host
	}
	printf("\nDownload one with: backupctl restore SERVICE%s --yes\n"+
		"Then review its _meta/backup.yaml, install it under services_root, run backupctl validate and backupctl restore apply.\n", from)
	return nil
}

// MaintenanceArgs are the arguments of "backupctl repo maintain".
type MaintenanceArgs struct{ NoWait, DryRun bool }

// CmdMaintenance recovers leftover Btrfs snapshot
// journals (not with DryRun), forget per service, clear a stale
// last_retention_error, then prune. Failures are summarised at the end
// (exit status 1); a busy lock with NoWait prints SKIP and returns nil.
func CmdMaintenance(c types.GlobalConfig, args MaintenanceArgs) error {
	return locked(c, lock.Options{NonBlocking: args.NoWait},
		skip("backup or maintenance is still running"), func() error {
			clearStaleLocks(c)
			var failures runner.FailureSummary
			if !args.DryRun {
				services, err := snapshotStateServices(c)
				if err != nil {
					failures.RecordException("Btrfs snapshot recovery", err, runner.RecordOptions{
						Message: "ERROR: Btrfs snapshot journal scan failed: {error}",
					})
				}
				for _, service := range services {
					if err := cleanupSnapshotState(c, service); err != nil {
						if err := record(&failures, service, err, runner.RecordOptions{
							Message:      "ERROR: Btrfs snapshot recovery failed for " + service + ": {error}",
							SummaryError: "Btrfs snapshot recovery failed: " + err.Error(),
						}); err != nil {
							return err
						}
					}
				}
			}
			ms, err := loadManifests(c, false, manifestErrorRecorder(&failures))
			if err != nil {
				return err
			}
			for _, m := range ms {
				printf("\n== Retention: %s ==\n", manifest.ServiceLabel(m))
				if err := retain(c, m, args.DryRun, &failures); err != nil {
					return err
				}
			}
			if !args.DryRun {
				err := func() error {
					env, err := resticEnv(c)
					if err != nil {
						return err
					}
					_, err = run([]string{"restic", "prune"}, runner.Options{Env: env})
					return err
				}()
				if err != nil {
					if err := record(&failures, "repository prune", err, runner.RecordOptions{
						CommandContext: "Repository prune failed",
						Message:        "ERROR: repository prune failed: {error}",
					}); err != nil {
						return err
					}
				}
			}
			// RaiseIfAny's error is only the exit status; the items say
			// what failed.
			var lines []string
			for _, item := range failures.Items {
				detail := item.Detail
				if detail == "" {
					detail = item.Error
				}
				lines = append(lines, item.Operation+": "+detail)
			}
			err = failures.RaiseIfAny("MAINTENANCE FAILURES")
			if !args.DryRun {
				commandResult(c, alerting.EventMaintenanceSuccess, alerting.EventMaintenanceFailed,
					"repository maintenance", err, strings.Join(lines, "\n"))
			}
			return err
		})
}

// retain runs forget for one service and clears its last_retention_error.
// The returned error is one that must abort the command.
func retain(c types.GlobalConfig, m types.ServiceManifest, dryRun bool, failures *runner.FailureSummary) error {
	service, err := serviceName(m)
	if err == nil {
		var env map[string]string
		if env, err = resticEnv(c); err == nil {
			_, err = run(backup.RetentionCmd(c, m, false, dryRun), runner.Options{Env: env})
		}
	}
	if err != nil {
		name := service
		if name == "" {
			name = manifestName(m)
		}
		return record(failures, name, err, runner.RecordOptions{
			CommandContext: "Retention failed for " + name,
			Message:        "ERROR: retention failed for " + name + ": {error}",
		})
	}
	if dryRun {
		return nil
	}
	err = func() error {
		state, err := loadState(c, service)
		if err != nil || state["last_retention_error"] == nil {
			return err
		}
		state["last_retention_error"] = nil
		return saveState(c, service, state)
	}()
	if err != nil {
		return record(failures, service, err, runner.RecordOptions{
			Message:      "ERROR: retention state update failed for " + service + ": {error}",
			SummaryError: "retention state update failed: " + err.Error(),
		})
	}
	return nil
}

// CheckArgs are the arguments of "backupctl repo check".
type CheckArgs struct{ NoWait bool }

// CmdCheck runs restic check, with --read-data-subset from the
// config. A busy lock with NoWait prints SKIP and returns nil; a failing
// restic returns its CommandError (the CLI exits with its status).
func CmdCheck(c types.GlobalConfig, args CheckArgs) error {
	return locked(c, lock.Options{NonBlocking: args.NoWait},
		skip("backup or maintenance is still running"), func() error {
			clearStaleLocks(c)
			cmd := []string{"restic", "check"}
			check, _ := c["check"].(map[string]any)
			if subset := or(check["read_data_subset"], ""); subset != "" {
				cmd = append(cmd, "--read-data-subset", subset)
			}
			err := func() error {
				env, err := resticEnv(c)
				if err != nil {
					return err
				}
				_, err = run(cmd, runner.Options{Env: env})
				return err
			}()
			detail := ""
			if err != nil {
				detail = runner.DescribeFailure(err)
			}
			commandResult(c, alerting.EventCheckSuccess, alerting.EventCheckFailed, "repository check", err, detail)
			return err
		})
}

// CmdUnlock runs a plain restic unlock; refused (exit 1) while
// another process holds the global lock.
func CmdUnlock(c types.GlobalConfig) error {
	return locked(c, lock.Options{NonBlocking: true},
		func() error { return errs.Die("another backupctl process is running") }, func() error {
			env, err := resticEnv(c)
			if err != nil {
				return err
			}
			_, err = run([]string{"restic", "unlock"}, runner.Options{Env: env})
			return err
		})
}

// CmdNotifyTest sends a test notification to the webhook named name, or
// to every webhook when name is "". It prints one line per webhook and
// fails (exit status 1) when any did not accept it.
func CmdNotifyTest(c types.GlobalConfig, name string) error {
	results, err := sendTest(c, name)
	if err != nil {
		return errs.Die(err.Error())
	}
	failed := 0
	for _, r := range results {
		if r.Err != nil {
			if errs.Is(r.Err, errs.UserInterrupt) {
				return r.Err
			}
			failed++
			warnf("ERROR: webhook %s (%s): %s\n", r.Name, r.Type, r.Err.Error()+errs.Suggestion(r.Err))
			continue
		}
		printf("OK: webhook %s (%s) accepted the test notification\n", r.Name, r.Type)
	}
	if failed > 0 {
		return errs.Exit(1)
	}
	return nil
}
