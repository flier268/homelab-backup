package backupstate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

func utc(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.UTC)
}

func loaderOf(state types.BackupState) StateLoader {
	return func(types.GlobalConfig, string) (types.BackupState, error) { return state, nil }
}

func stateRoot(t *testing.T) (string, types.GlobalConfig) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root, types.GlobalConfig{"state_root": root}
}

func mustErrContain(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !errs.Is(err, errs.ValueError) || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want ValueError containing %q", err, want)
	}
}

func TestStatePathRejectsUnsafeServiceName(t *testing.T) {
	base := t.TempDir()
	cfg := types.GlobalConfig{"state_root": filepath.Join(base, "state")}
	_, err := StatePath(cfg, "../outside")
	mustErrContain(t, err, "invalid service name")
	mustErrContain(t, SaveState(cfg, "../outside", types.BackupState{}), "invalid service name")
	for _, name := range []string{"outside.json", "state"} {
		if _, err := os.Lstat(filepath.Join(base, name)); err == nil {
			t.Errorf("%s exists", name)
		}
	}
}

func TestLoadStateReturnsEmptyOnlyWhenFileIsMissing(t *testing.T) {
	root, cfg := stateRoot(t)
	state, err := LoadState(cfg, "missing")
	if err != nil || len(state) != 0 {
		t.Fatalf("got %v, %v", state, err)
	}
	for _, payload := range []string{"not json", "[]"} {
		if err := os.WriteFile(filepath.Join(root, "demo.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadState(cfg, "demo")
		mustErrContain(t, err, "backup state")
	}
}

func TestLoadStateDropsRetiredSnapshotFingerprintFields(t *testing.T) {
	root, cfg := stateRoot(t)
	doc := `{"service": "demo", "last_result": "success",
		"last_snapshot_fingerprint": "sha256:1", "last_snapshot_context": "sha256:2"}`
	if err := os.WriteFile(filepath.Join(root, "demo.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := LoadState(cfg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(state) != 2 || state["service"] != "demo" || state["last_result"] != "success" {
		t.Fatalf("got %v", state)
	}
	if _, err := ValidateState(state, "demo", "x"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadStateDoesNotHideReadErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads unreadable files")
	}
	root, cfg := stateRoot(t)
	path := filepath.Join(root, "demo.json")
	if err := os.WriteFile(path, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	_, err := LoadState(cfg, "demo")
	mustErrContain(t, err, "could not open backup state")
}

func TestLoadStateRefusesSymlinkFile(t *testing.T) {
	root, cfg := stateRoot(t)
	outside := filepath.Join(filepath.Dir(root), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"last_result": "success"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "demo.json")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadState(cfg, "demo")
	mustErrContain(t, err, "backup state")
}

func TestSaveStateCreatesCustomPrivateHierarchy(t *testing.T) {
	root := filepath.Join(t.TempDir(), "custom", "state")
	cfg := types.GlobalConfig{"state_root": root}
	if err := SaveState(cfg, "demo", types.BackupState{"last_result": "success"}); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(cfg, "demo")
	if err != nil || len(got) != 1 || got["last_result"] != "success" {
		t.Fatalf("got %v, %v", got, err)
	}
	if mode := modeOf(t, root); mode != "0700" {
		t.Errorf("state_root mode %s", mode)
	}
}

func TestInvalidLastSuccessTimestampFailsClosed(t *testing.T) {
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "0 * * * *"}}
	now := utc(2026, 7, 14, 12, 5)
	for _, bad := range []any{123, "2026-07-14T12:00:00"} {
		state := types.BackupState{"last_success_at": bad, "last_result": "success"}
		_, err := DueStatus(nil, m, now, loaderOf(state))
		mustErrContain(t, err, "last_success_at")
	}
}

func TestNaiveLastAttemptTimestampFailsClosed(t *testing.T) {
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "0 * * * *", "retry_after": "30m"}}
	state := types.BackupState{"last_attempt_at": "2026-07-14T12:00:00", "last_result": "failed"}
	_, err := DueStatus(nil, m, utc(2026, 7, 14, 12, 5), loaderOf(state))
	mustErrContain(t, err, "last_attempt_at")
}

func TestLoadStateRejectsUnknownFieldsAndInvalidResults(t *testing.T) {
	root, cfg := stateRoot(t)
	path := filepath.Join(root, "demo.json")
	for payload, message := range map[string]string{
		`{"unexpected": true}`:           "unsupported",
		`{"last_result": "maybe"}`:       "last_result",
		`{"last_duration_seconds": -1}`:  "last_duration_seconds",
		`{"last_duration_seconds": NaN}`: "backup state", // Go's decoder refuses the literal
	} {
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadState(cfg, "demo")
		mustErrContain(t, err, message)
	}
}

func TestMaxLatenessUsesElapsedTimeAcrossFallBack(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "30 1 * * *", "max_lateness": "1h"}}
	// 01:45 EST, the second 01:xx of the fall-back day.
	now := time.Date(2026, 11, 1, 6, 45, 0, 0, time.UTC).In(ny)
	got, err := DueStatus(nil, m, now, loaderOf(types.BackupState{}))
	if err != nil || got.Due || !strings.Contains(got.Reason, "missed") {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestFrequentScheduleRunsDuringSecondFallBackHour(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "*/5 * * * *"}}
	now := time.Date(2026, 11, 1, 6, 5, 0, 0, time.UTC).In(ny) // 01:05 EST (fold 1)
	state := types.BackupState{"last_success_at": "2026-11-01T01:55:00-04:00", "last_result": "success"}
	got, err := DueStatus(nil, m, now, loaderOf(state))
	if err != nil || !got.Due || !got.At.Equal(now) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, offset := got.At.Zone(); offset != -5*3600 {
		t.Errorf("occurrence offset %d, want EST", offset)
	}
}

func TestLongBackupCompletionSkipsIntervalsReachedWhileRunning(t *testing.T) {
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "*/5 * * * *"}}
	state := types.BackupState{"last_success_at": "2026-07-15T12:17:00+00:00", "last_result": "success"}
	got, err := DueStatus(nil, m, utc(2026, 7, 15, 12, 18), loaderOf(state))
	if err != nil || got.Due || !strings.Contains(got.Reason, "next at") || !got.At.Equal(utc(2026, 7, 15, 12, 20)) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestIndeterminateRunningAttemptIsNotRepeatedInSameOccurrence(t *testing.T) {
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"cron": "0 * * * *"}}
	state := types.BackupState{"last_attempt_at": "2026-07-15T12:01:00+00:00", "last_result": "running"}
	got, err := DueStatus(nil, m, utc(2026, 7, 15, 12, 5), loaderOf(state))
	if err != nil || got.Due || !strings.Contains(got.Reason, "attempted at") || !got.At.Equal(utc(2026, 7, 15, 13, 0)) {
		t.Fatalf("got %+v, %v", got, err)
	}
	later, err := DueStatus(nil, m, utc(2026, 7, 15, 13, 5), loaderOf(state))
	if err != nil || !later.Due {
		t.Fatalf("later: %+v, %v", later, err)
	}
}

func TestDisabledScheduleIsNeverDue(t *testing.T) {
	m := types.ServiceManifest{"service": "demo", "schedule": map[string]any{"enabled": false}}
	got, err := DueStatus(nil, m, utc(2026, 7, 15, 12, 5), loaderOf(nil))
	if err != nil || got.Due || got.Reason != "schedule disabled" || !got.At.IsZero() {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// State files written by earlier (Python) releases use ISO 8601 forms that
// go beyond RFC 3339; they must still load.
func TestParseISOForms(t *testing.T) {
	want := utc(2026, 7, 13, 19, 0)
	for _, s := range []string{
		"2026-07-14T03:00:00+08:00", "2026-07-14T03:00+08:00", "2026-07-14T03+08",
		"2026-07-14 03:00:00+0800", "20260714T030000+0800", "2026-07-13T19:00:00Z",
		"2026-07-13T19:00:00.000000+00:00", "2026-07-13T19:00:00,0+00:00",
		"2026-W29-2T03:00:00+08:00", "2026W292T0300+08",
	} {
		got, ok := ParseISO(s)
		if !ok || !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("%q: got %v, %v", s, got, ok)
		}
	}
	for _, s := range []string{
		"", "2026-07-14", "2026-07-14T03:00:00", "2026-07-14T24:00:00+00:00",
		"2026-07-14T03:00:00+24:00", "2026-02-30T03:00:00Z", "2026-W54-1T00:00Z",
		"2026-07-14T03:00:00Z ", "2026-07-14T03:0+00:00", "2026-07-14T",
		"2026-07-14T03:00:00.+00:00", "0000-01-01T00:00:00Z",
	} {
		if got, ok := ParseISO(s); ok {
			t.Errorf("%q: accepted as %v", s, got)
		}
	}
	if got := FormatISO(time.Date(2026, 7, 14, 3, 0, 0, 1000, time.FixedZone("", 8*3600))); got != "2026-07-14T03:00:00.000001+08:00" {
		t.Errorf("FormatISO: %s", got)
	}
	if got := FormatISO(utc(2026, 7, 14, 3, 0)); got != "2026-07-14T03:00:00+00:00" {
		t.Errorf("FormatISO: %s", got)
	}
}

// Numbers must survive load, modify and save exactly, in both directions
// between the implementations.
func TestNumbersSurviveLoadModifySave(t *testing.T) {
	root, cfg := stateRoot(t)
	doc := `{"last_duration_seconds": 12.50, "last_result": "failed"}`
	path := filepath.Join(root, "demo.json")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := LoadState(cfg, "demo")
	if err != nil {
		t.Fatal(err)
	}
	state["last_result"] = "success"
	if err := SaveState(cfg, "demo", state); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); !strings.Contains(got, `"last_duration_seconds": 12.50`) {
		t.Errorf("duration rewritten: %s", got)
	}
}

func TestDurationNumber(t *testing.T) {
	for d, want := range map[time.Duration]string{
		12 * time.Second: "12.0", 333333333 * time.Nanosecond: "0.333", 1500 * time.Millisecond: "1.5", 0: "0.0",
	} {
		if got := DurationNumber(d); got != json.Number(want) {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}
