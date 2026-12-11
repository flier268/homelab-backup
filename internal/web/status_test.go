package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/types"
)

const systemctlShow = `Id=homelab-backup.timer
ActiveState=active
SubState=waiting
UnitFileState=enabled
Result=success
NextElapseUSecRealtime=Fri 2026-12-04 03:00:00 UTC
LastTriggerUSec=Thu 2026-12-03 03:00:00 UTC
ExecMainExitTimestamp=

Id=homelab-backup.service
ActiveState=inactive
SubState=dead
UnitFileState=static
Result=exit-code
NextElapseUSecRealtime=
LastTriggerUSec=
ExecMainExitTimestamp=Thu 2026-12-03 03:05:00 UTC
`

func testConfig() types.GlobalConfig {
	return types.GlobalConfig{
		"host_id": "server-a", "repository": "rest:https://user:secret@nas.lan:8000/server-a",
		"lock_file": "/run/x.lock", "services_root": "/srv/stacks",
	}
}

// statusHarness signs in and stubs config, manifests, state, lock and the runner.
func statusHarness(t *testing.T) (*harness, string, *runnertest.Fake) {
	h := defaultHarness(t)
	run := runner.Func(nil)
	fake := runnertest.Install(t, &run)
	h.server.run = run
	h.server.resticEnv = func(types.GlobalConfig) (map[string]string, error) {
		return map[string]string{"RESTIC_REPOSITORY": "rest:https://user:secret@nas.lan:8000/server-a"}, nil
	}
	h.server.loadConfig = func() (types.GlobalConfig, error) { return testConfig(), nil }
	h.server.manifests = func(c types.GlobalConfig, includeDisabled bool, onError func(string, error)) ([]types.ServiceManifest, error) {
		if !includeDisabled {
			t.Error("disabled services must be listed")
		}
		path := "/srv/stacks/Caddy Proxy/backup.yaml"
		onError(path, errs.NewRemediableCommand("control file is not owned by root: "+path, "sudo", "chown", "root", "--", path))
		return []types.ServiceManifest{
			{"service": "web", "name": "Web site", "_path": "/srv/stacks/web/backup.yaml", "schedule": map[string]any{"cron": "0 3 * * *"}},
			{"service": "db", "_path": "/srv/stacks/db/backup.yaml", "schedule": map[string]any{"cron": "30 2 * * *", "enabled": false}},
			{"service": "old", "enabled": false, "_path": "/srv/stacks/old/backup.yaml", "schedule": map[string]any{"cron": "0 1 * * *"}},
		}, nil
	}
	h.server.localServices = func(c types.GlobalConfig) (map[string]bool, error) {
		if c["services_root"] != "/srv/stacks" {
			t.Errorf("services_root %v", c["services_root"])
		}
		return map[string]bool{"web": true}, nil
	}
	h.server.loadState = func(_ types.GlobalConfig, service string) (types.BackupState, error) {
		if service == "web" {
			return types.BackupState{"service": "web", "last_result": "failed", "last_success_at": "2026-11-20T03:00:00+00:00", "last_error": "boom"}, nil
		}
		return types.BackupState{}, nil
	}
	h.server.lockHolder = func(path string) (*lock.HolderInfo, error) {
		if path != "/run/x.lock" {
			t.Errorf("lock path %q", path)
		}
		return &lock.HolderInfo{PID: 42, Started: "2026-12-03T11:00:00+00:00"}, nil
	}
	cookie, _ := h.login()
	return h, cookie, fake
}

func TestDashboard(t *testing.T) {
	t.Setenv("TZ", "UTC")
	h, cookie, fake := statusHarness(t)
	fake.Push(runner.Result{Stdout: systemctlShow}, nil)
	w := h.do(req{method: "GET", path: "/api/dashboard", cookie: cookie, headers: map[string]string{pollHeader: "1"}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if argv := fake.Argvs()[0]; argv[0] != "systemctl" || argv[1] != "show" || !strings.Contains(strings.Join(argv, " "), "homelab-backup.timer") {
		t.Errorf("argv %q", argv)
	}
	var d struct {
		HostID         string            `json:"host_id"`
		Repository     string            `json:"repository"`
		ConfigError    *string           `json:"config_error"`
		Lock           *LockInfo         `json:"lock"`
		Services       []json.RawMessage `json:"services"`
		ManifestErrors []ManifestProblem `json:"manifest_errors"`
		Units          []UnitStatus      `json:"units"`
		UnitsError     *string           `json:"units_error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.HostID != "server-a" || d.Repository != "rest:https://user:***@nas.lan:8000/server-a" || d.ConfigError != nil {
		t.Errorf("%+v", d)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Error("repository password leaked")
	}
	if d.Lock == nil || d.Lock.PID != 42 {
		t.Errorf("lock %+v", d.Lock)
	}
	if len(d.ManifestErrors) != 1 || d.ManifestErrors[0].Path != "/srv/stacks/Caddy Proxy/backup.yaml" ||
		d.ManifestErrors[0].SuggestedCommand != "sudo chown root -- '/srv/stacks/Caddy Proxy/backup.yaml'" {
		t.Errorf("manifest errors %+v", d.ManifestErrors)
	}
	if d.UnitsError != nil || len(d.Units) != 2 || d.Units[0].NextRun != "Fri 2026-12-04 03:00:00 UTC" ||
		d.Units[1].LastRun != "Thu 2026-12-03 03:05:00 UTC" || d.Units[1].Result != "exit-code" {
		t.Errorf("units %+v %v", d.Units, d.UnitsError)
	}
	services := map[string]ServiceStatus{}
	for _, raw := range d.Services {
		var s ServiceStatus
		json.Unmarshal(raw, &s)
		services[s.Service] = s
	}
	web := services["web"]
	if web.Name != "Web site" || web.LastResult != "failed" || web.LastError != "boom" || !web.Stale ||
		web.NextRunAt == nil || *web.NextRunAt != "2026-12-04T03:00:00Z" || web.Error != nil {
		t.Errorf("web %+v", web)
	}
	if db := services["db"]; db.ScheduleEnabled || db.Due || db.ScheduleStatus != "schedule disabled" || db.Stale {
		t.Errorf("db %+v", db)
	}
	if old := services["old"]; old.Enabled || old.ScheduleStatus != "service disabled" {
		t.Errorf("old %+v", old)
	}
	// Polling the dashboard does not keep the session alive.
	h.clock.add(15 * time.Minute)
	if w := h.do(req{method: "GET", path: "/api/dashboard", cookie: cookie, headers: map[string]string{pollHeader: "1"}}); w.Code != 401 {
		t.Errorf("after idle: %d", w.Code)
	}
}

func TestDashboardWithoutConfigOrSystemd(t *testing.T) {
	h, cookie, fake := statusHarness(t)
	h.server.loadConfig = func() (types.GlobalConfig, error) {
		return nil, errs.Invalidf("missing /etc/homelab-backup/config.yaml")
	}
	fake.Push(runner.Result{ReturnCode: 1, Stderr: "System has not been booted with systemd\n"}, nil)
	w := h.do(req{method: "GET", path: "/api/dashboard", cookie: cookie})
	var d Dashboard
	json.Unmarshal(w.Body.Bytes(), &d)
	if w.Code != 200 || d.ConfigError == nil || !strings.Contains(*d.ConfigError, "missing") || d.UnitsError == nil ||
		!strings.Contains(*d.UnitsError, "not been booted") || d.Services == nil || d.Units == nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestDashboardNeedsASession(t *testing.T) {
	h := defaultHarness(t)
	if w := h.do(req{method: "GET", path: "/api/dashboard"}); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := h.do(req{method: "GET", path: "/api/snapshots"}); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

const resticSnapshots = `[
 {"time":"2026-12-01T03:00:01.5+00:00","hostname":"server-a","paths":["/stage/web"],"tags":["homelab-backup","service:web"],"id":"aaaaaaaa11111111","short_id":"aaaaaaaa"},
 {"time":"2026-12-02T03:00:00+08:00","hostname":"server-a","paths":["/stage/db"],"tags":["service:db"],"id":"bbbbbbbb22222222","short_id":"bbbbbbbb"},
 {"time":"2026-12-02T03:00:00+00:00","hostname":"server-a","paths":null,"tags":null,"id":"cccccccc33333333"}
]`

func TestSnapshots(t *testing.T) {
	h, cookie, fake := statusHarness(t)
	fake.Push(runner.Result{Stdout: resticSnapshots}, nil)
	w := h.do(req{method: "GET", path: "/api/snapshots?service=web", cookie: cookie})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	call := fake.Calls[0]
	if strings.Join(call.Argv, " ") != "restic snapshots --json --no-lock --host server-a --tag service:web" {
		t.Errorf("argv %q", call.Argv)
	}
	if call.Opts.Timeout != snapshotTimeout || !call.Opts.Capture || call.Opts.Env["RESTIC_REPOSITORY"] == "" {
		t.Errorf("opts %+v", call.Opts)
	}
	var body struct{ Snapshots []Snapshot }
	json.Unmarshal(w.Body.Bytes(), &body)
	ids := []string{}
	for _, s := range body.Snapshots {
		ids = append(ids, s.ShortID)
	}
	// Newest first, by instant: 02T03:00Z, then 02T03:00+08 (= 01T19:00Z), then 01T03:00Z.
	if strings.Join(ids, ",") != "cccccccc,bbbbbbbb,aaaaaaaa" {
		t.Errorf("order %v", ids)
	}
	if s := body.Snapshots[2]; s.Service == nil || *s.Service != "web" {
		t.Errorf("service %+v", s)
	}
	if s := body.Snapshots[0]; s.Service != nil || s.Paths == nil || s.Tags == nil || s.ManifestMissing != nil {
		t.Errorf("untagged %+v", s)
	}
	// web has a local backup.yaml; db lost its own and is still listed.
	if s := body.Snapshots[2]; s.ManifestMissing == nil || *s.ManifestMissing {
		t.Errorf("web %+v", s)
	}
	if s := body.Snapshots[1]; s.Service == nil || *s.Service != "db" || s.ManifestMissing == nil || !*s.ManifestMissing {
		t.Errorf("db %+v", s)
	}
	if !strings.Contains(w.Body.String(), `"manifest_error":null`) {
		t.Errorf("body %s", w.Body)
	}
}

func TestSnapshotsListedWhenServicesRootCannotBeRead(t *testing.T) {
	h, cookie, fake := statusHarness(t)
	h.server.localServices = func(types.GlobalConfig) (map[string]bool, error) {
		return nil, errs.Invalidf("control directory is group/world writable: /srv/stacks")
	}
	fake.Push(runner.Result{Stdout: resticSnapshots}, nil)
	w := h.do(req{method: "GET", path: "/api/snapshots", cookie: cookie})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var body struct {
		Snapshots     []Snapshot
		ManifestError *string `json:"manifest_error"`
	}
	json.Unmarshal(w.Body.Bytes(), &body)
	if len(body.Snapshots) != 3 || body.ManifestError == nil || !strings.Contains(*body.ManifestError, "writable") {
		t.Fatalf("%s", w.Body)
	}
	for _, s := range body.Snapshots {
		if s.ManifestMissing != nil {
			t.Errorf("unknown state reported as known: %+v", s)
		}
	}
}

func TestSnapshotsErrors(t *testing.T) {
	h, cookie, fake := statusHarness(t)
	if w := h.do(req{method: "GET", path: "/api/snapshots?service=../x", cookie: cookie}); w.Code != 400 {
		t.Errorf("bad service: %d", w.Code)
	}
	fake.Push(runner.Result{ReturnCode: 1, Stderr: "Fatal: unable to open config file\nIs there a repository at the following location?\n"}, nil)
	if w := h.do(req{method: "GET", path: "/api/snapshots", cookie: cookie}); w.Code != 502 || !strings.Contains(w.Body.String(), "Is there a repository") {
		t.Errorf("restic failure: %d %s", w.Code, w.Body)
	}
	fake.Push(runner.Result{}, errs.New(errs.TimedOut, "timed out"))
	if w := h.do(req{method: "GET", path: "/api/snapshots", cookie: cookie}); w.Code != 504 {
		t.Errorf("timeout: %d", w.Code)
	}
	h.server.snapshotsBusy.Lock()
	if w := h.do(req{method: "GET", path: "/api/snapshots", cookie: cookie}); w.Code != 409 {
		t.Errorf("busy: %d", w.Code)
	}
	h.server.snapshotsBusy.Unlock()
	h.server.loadConfig = func() (types.GlobalConfig, error) { return nil, errs.Invalidf("missing config") }
	if w := h.do(req{method: "GET", path: "/api/snapshots", cookie: cookie}); w.Code != 503 {
		t.Errorf("no config: %d", w.Code)
	}
}
