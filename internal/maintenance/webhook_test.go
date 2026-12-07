package maintenance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
)

// recordEvents replaces the webhook seams and returns the events as
// "name service" (backups), "name" (commands) or "name: title".
func recordEvents(t *testing.T, delivered int) *[]string {
	t.Helper()
	var got []string
	patch(t, &emit, func(_ types.GlobalConfig, ev alerting.Event) int {
		got = append(got, ev.Name+": "+ev.Title)
		return delivered
	})
	patch(t, &backupResult, func(_ types.GlobalConfig, service, _ string, err error, _ string) {
		got = append(got, fmt.Sprintf("backup %s ok=%v", service, err == nil))
	})
	patch(t, &commandResult, func(_ types.GlobalConfig, success, failed, _ string, err error, detail string) {
		if err != nil {
			got = append(got, failed+": "+detail)
		} else {
			got = append(got, success)
		}
	})
	return &got
}

func TestRunDueReportsEachBackupResult(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 0)
	f.manifest = []types.ServiceManifest{svc("first"), svc("second")}
	dueAlways(f, true)
	patch(t, &backupOne, func(_ types.GlobalConfig, m types.ServiceManifest, _ bool) error {
		if m["service"] == "first" {
			return &runner.CommandError{Cmd: []string{"restic", "backup"}, ReturnCode: 1}
		}
		return nil
	})
	_ = CmdRunDue(f.cfg)
	if !slices.Equal(*events, []string{"backup first ok=false", "backup second ok=true"}) {
		t.Fatal(*events)
	}
}

func TestMaintenanceAndCheckReportTheirResult(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 0)
	patch(t, &snapshotStateServices, func(types.GlobalConfig) ([]string, error) { return nil, nil })
	if err := CmdMaintenance(f.cfg, MaintenanceArgs{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 0 {
		t.Fatalf("dry run reported %v", *events)
	}
	f.fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"restic", "prune"}, ReturnCode: 1})
	_ = CmdMaintenance(f.cfg, MaintenanceArgs{})
	f.fake.Push(runner.Result{}, nil)
	_ = CmdCheck(f.cfg, CheckArgs{})
	if !slices.Equal(*events, []string{alerting.EventMaintenanceFailed +
		": repository prune: command failed with exit code 1\ncommand: restic prune (exit status 1)",
		alerting.EventCheckSuccess}) {
		t.Fatal(*events)
	}
}

func TestStatusNotifyEmitsOKOrAlert(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 0)
	runStatus(t, f, types.BackupState{"last_success_at": ago(2 * time.Hour), "last_result": "success"}, StatusArgs{Notify: true})
	f = newFixture(t)
	events2 := recordEvents(t, 0)
	runStatus(t, f, types.BackupState{"last_success_at": ago(5 * 24 * time.Hour), "last_error": "RuntimeError: boom"},
		StatusArgs{Notify: true})
	if !slices.Equal(*events, []string{"status.ok: homelab-backup on h: OK"}) ||
		len(*events2) != 1 || !strings.HasPrefix((*events2)[0], "status.alert: homelab-backup on h: backups are stale") {
		t.Fatal(*events, *events2)
	}
}

func TestStatusWithoutNotifyEmitsNothing(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 0)
	runStatus(t, f, types.BackupState{"last_success_at": ago(5 * 24 * time.Hour)}, StatusArgs{})
	if len(*events) != 0 {
		t.Fatal(*events)
	}
}

// A webhook that delivers the unit failure counts as delivered even when
// no healthchecks URL is configured.
func TestNotifyFailureDeliveredByWebhookOnly(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 1)
	notifyFailure(t, f, "homelab-backup.service", "journal line\n", false)
	if len(*events) != 1 || !strings.HasPrefix((*events)[0], "unit.failed: homelab-backup on h: homelab-backup.service failed") {
		t.Fatal(*events)
	}
	if strings.Contains(f.err.String(), "not delivered") {
		t.Fatal(f.err.String())
	}
}

func TestNotifyFailureWarningNamesWebhooksWhenConfigured(t *testing.T) {
	f := newFixture(t)
	recordEvents(t, 0)
	f.cfg["alert"] = map[string]any{"webhooks": []any{map[string]any{"name": "a", "type": "generic", "url_file": "/x"}}}
	notifyFailure(t, f, "homelab-backup.service", "", false)
	if !strings.Contains(f.err.String(), "alert.notify_url_file and alert.webhooks not configured, filtered out or unreachable") {
		t.Fatal(f.err.String())
	}
}

func TestNotifyTestReportsEachWebhook(t *testing.T) {
	f := newFixture(t)
	patch(t, &sendTest, func(types.GlobalConfig, string) ([]alerting.TestResult, error) {
		return []alerting.TestResult{{Name: "a", Type: "discord"}, {Name: "b", Type: "teams", Err: errors.New("HTTP status 400")}}, nil
	})
	if code := f.exitCode(CmdNotifyTest(f.cfg, "")); code != 1 {
		t.Fatal(code)
	}
	if f.out.String() != "OK: webhook a (discord) accepted the test notification\n" ||
		f.err.String() != "ERROR: webhook b (teams): HTTP status 400\n" {
		t.Fatalf("%q %q", f.out.String(), f.err.String())
	}
}

func TestNotifyTestWithRealWebhookFile(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(path, []byte("https://example.invalid/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cfg["alert"] = map[string]any{"webhooks": []any{map[string]any{"name": "a", "type": "generic", "url_file": path}}}
	if err := CmdNotifyTest(f.cfg, "nope"); err == nil || !strings.Contains(f.err.String(), "no webhook named") {
		t.Fatal(err, f.err.String())
	}
}

func TestCheckReportsAnUnusableEnvironment(t *testing.T) {
	f := newFixture(t)
	events := recordEvents(t, 0)
	patch(t, &resticEnv, func(types.GlobalConfig) (map[string]string, error) { return nil, errors.New("password file missing") })
	if err := CmdCheck(f.cfg, CheckArgs{}); err == nil {
		t.Fatal("no error")
	}
	if !slices.Equal(*events, []string{alerting.EventCheckFailed + ": password file missing"}) {
		t.Fatal(*events)
	}
}
