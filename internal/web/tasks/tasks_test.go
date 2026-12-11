package tasks

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

func TestSpecCheckAndArgv(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		spec Spec
		argv string
	}{
		{Spec{Kind: Validate}, "validate"},
		{Spec{Kind: Backup}, "backup"},
		{Spec{Kind: Backup, Services: []string{"web", "db"}}, "backup web db"},
		{Spec{Kind: RepoTest}, "repo test"},
		{Spec{Kind: RepoInit}, "repo init"},
		{Spec{Kind: RepoCheck}, "repo check --no-wait"},
		{Spec{Kind: RepoMaintain}, "repo maintain --no-wait"},
		{Spec{Kind: RepoMaintain, DryRun: true}, "repo maintain --no-wait --dry-run"},
		{Spec{Kind: RepoUnlock}, "repo unlock"},
		{Spec{Kind: Restore, Services: []string{"web"}}, "restore web --snapshot latest --yes"},
		{Spec{Kind: Restore, Services: []string{"web"}, Snapshot: "0123abcd"}, "restore web --snapshot 0123abcd --yes"},
		{Spec{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001"},
			"restore apply web /r/web/20261203-120000-000000001 --yes"},
		{Spec{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001", Start: true},
			"restore apply web /r/web/20261203-120000-000000001 --yes --start"},
		{Spec{Kind: RestoreInstallManifest, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001", SHA256: sha},
			"restore install-manifest web /r/web/20261203-120000-000000001 --sha256 " + sha + " --yes"},
		{Spec{Kind: SnapshotDelete, Services: []string{"web"}, Snapshot: "0123abcd"}, "snapshots delete web 0123abcd --yes"},
		{Spec{Kind: SnapshotDelete, Services: []string{"web"}, Snapshot: "0123abcd", Prune: true}, "snapshots delete web 0123abcd --yes --prune"},
		{Spec{Kind: RestoreClean, Targets: []string{"web/20261203-120000-000000001", "db/20261203-120000-000000002"}},
			"restore clean web/20261203-120000-000000001 db/20261203-120000-000000002 --yes"},
		{Spec{Kind: RestoreClean, Targets: []string{"all"}}, "restore clean --all --yes"},
	} {
		if err := tc.spec.Check(); err != nil {
			t.Errorf("%+v: %v", tc.spec, err)
			continue
		}
		if got := strings.Join(Argv(tc.spec), " "); got != tc.argv {
			t.Errorf("%+v: %q, want %q", tc.spec, got, tc.argv)
		}
	}
	for _, bad := range []Spec{
		{Kind: "delete-snapshot"},
		{Kind: "apply"},
		{Kind: ""},
		{Kind: Backup, Services: []string{"../etc"}},
		{Kind: Backup, Services: []string{"--all"}},
		{Kind: Validate, Services: []string{"web"}},
		{Kind: RepoCheck, Snapshot: "0123abcd"},
		{Kind: Backup, DryRun: true},
		{Kind: Restore},
		{Kind: Restore, Services: []string{"a", "b"}},
		{Kind: Restore, Services: []string{"web"}, Snapshot: "--apply"},
		{Kind: Restore, Services: []string{"web"}, Snapshot: "0123"},
		{Kind: RestoreApply, Services: []string{"web"}},
		{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "relative/web/20261203-120000-000000001"},
		{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "/r/db/20261203-120000-000000001"},
		{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "/r/web/--start"},
		{Kind: Restore, Services: []string{"web"}, Start: true},
		{Kind: Backup, RestoreDir: "/r/web/20261203-120000-000000001"},
		{Kind: SnapshotDelete, Services: []string{"web"}, Snapshot: "latest"},
		{Kind: SnapshotDelete, Services: []string{"web"}},
		{Kind: SnapshotDelete, Snapshot: "0123abcd"},
		{Kind: Backup, Prune: true},
		{Kind: RestoreClean},
		{Kind: RestoreClean, Targets: []string{"all", "web/20261203-120000-000000001"}},
		{Kind: RestoreClean, Targets: []string{"web/../x"}},
		{Kind: RestoreClean, Targets: []string{"--all"}},
		{Kind: Backup, Targets: []string{"all"}},
		{Kind: RestoreInstallManifest, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001"},
		{Kind: RestoreInstallManifest, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001", SHA256: "--yes"},
		{Kind: RestoreInstallManifest, Services: []string{"web"}, RestoreDir: "/r/db/20261203-120000-000000001", SHA256: sha},
		{Kind: RestoreApply, Services: []string{"web"}, RestoreDir: "/r/web/20261203-120000-000000001", SHA256: sha},
	} {
		if err := bad.Check(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if !ReadOnly(Validate) || !ReadOnly(RepoTest) || ReadOnly(Backup) || ReadOnly(Restore) {
		t.Error("ReadOnly")
	}
	if Destructive(Restore) || !Destructive(RestoreApply) || !Destructive(SnapshotDelete) || !Destructive(RestoreClean) ||
		!Destructive(RestoreInstallManifest) {
		t.Error("Destructive")
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newStore(t *testing.T) (*Store, *clock, map[int]bool) {
	c := &clock{time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	alive := map[int]bool{}
	s := &Store{Root: filepath.Join(t.TempDir(), "tasks"), Now: c.Now, Alive: func(pid int, _ string) bool { return alive[pid] }}
	return s, c, alive
}

func create(t *testing.T, s *Store, c *clock, spec Spec) string {
	t.Helper()
	spec.ID, spec.CreatedAt = NewID(c.now), c.now
	if err := s.Create(spec); err != nil {
		t.Fatal(err)
	}
	return spec.ID
}

func TestStoreLifecycle(t *testing.T) {
	s, c, alive := newStore(t)
	id := create(t, s, c, Spec{Kind: Backup, Services: []string{"web"}})
	if !ValidID(id) {
		t.Fatal(id)
	}
	if st, _ := os.Stat(s.Root); st.Mode().Perm() != 0o700 {
		t.Errorf("root mode %v", st.Mode())
	}
	if st, _ := os.Stat(s.LogPath(id)); st.Mode().Perm() != 0o600 {
		t.Errorf("log mode %v", st.Mode())
	}
	status := func() Status {
		info, err := s.Load(id)
		if err != nil {
			t.Fatal(err)
		}
		return info.Status
	}
	if status() != Starting {
		t.Fatal(status())
	}
	c.now = c.now.Add(time.Minute)
	if status() != Lost {
		t.Fatal("never started:", status())
	}
	s.WriteState(id, State{PID: 99, StartedAt: c.now})
	alive[99] = true
	if status() != Running {
		t.Fatal(status())
	}
	alive[99] = false
	if status() != Lost {
		t.Fatal("died:", status())
	}
	s.WriteResult(id, Result{ExitCode: 0, FinishedAt: c.now})
	if status() != Succeeded {
		t.Fatal(status())
	}
	s.WriteResult(id, Result{ExitCode: 1, FinishedAt: c.now})
	if status() != Failed {
		t.Fatal(status())
	}
	s.RequestCancel(id)
	info, _ := s.Load(id)
	if info.Status != Cancelled || !info.CancelRequested || *info.ExitCode != 1 || strings.Join(info.Argv, " ") != "backup web" {
		t.Fatalf("%+v", info)
	}
}

// A tampered spec.json is refused when loaded (task-exec reads it as root).
func TestStoreRechecksTheSpec(t *testing.T) {
	s, c, _ := newStore(t)
	id := create(t, s, c, Spec{Kind: Validate})
	os.WriteFile(filepath.Join(s.Dir(id), "spec.json"), []byte(`{"id":"`+id+`","kind":"backup","services":["--all; rm -rf /"]}`), 0o600)
	if _, err := s.Spec(id); err == nil {
		t.Fatal("tampered spec accepted")
	}
	if _, err := s.Spec("../../etc"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if err := s.Create(Spec{ID: "x", Kind: Validate}); err == nil {
		t.Fatal("bad ID accepted")
	}
}

func TestListAndPrune(t *testing.T) {
	s, c, alive := newStore(t)
	var ids []string
	for i := 0; i < 5; i++ {
		id := create(t, s, c, Spec{Kind: Validate})
		s.WriteState(id, State{PID: 1000 + i})
		if i == 0 {
			alive[1000] = true // the oldest is still running
		} else {
			s.WriteResult(id, Result{})
		}
		ids = append(ids, id)
		c.now = c.now.Add(time.Hour)
	}
	list, _ := s.List()
	if len(list) != 5 || list[0].ID != ids[4] || list[4].ID != ids[0] {
		t.Fatalf("order %v", list)
	}
	if err := s.Prune(2, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	list, _ = s.List()
	var kept []string
	for _, i := range list {
		kept = append(kept, i.ID)
	}
	if !reflect.DeepEqual(kept, []string{ids[4], ids[3], ids[0]}) {
		t.Fatalf("kept %v", kept)
	}
	c.now = c.now.Add(31 * 24 * time.Hour)
	s.Prune(200, 30*24*time.Hour)
	if list, _ = s.List(); len(list) != 1 || list[0].ID != ids[0] {
		t.Fatalf("after max age: %v", list)
	}
}

func TestReadLogKeepsCharactersWhole(t *testing.T) {
	s, c, _ := newStore(t)
	id := create(t, s, c, Spec{Kind: Validate})
	os.WriteFile(s.LogPath(id), []byte("ab備份"), 0o600) // 2 + 3 + 3 bytes
	chunk, _ := s.ReadLog(id, 0, 4)
	if chunk.Data != "ab" || chunk.Offset != 2 || chunk.Size != 8 {
		t.Fatalf("%+v", chunk)
	}
	chunk, _ = s.ReadLog(id, chunk.Offset, 100)
	if chunk.Data != "備份" || chunk.Offset != 8 {
		t.Fatalf("%+v", chunk)
	}
	chunk, _ = s.ReadLog(id, 8, 100)
	if chunk.Data != "" || chunk.Offset != 8 {
		t.Fatalf("at end %+v", chunk)
	}
	if chunk, _ = s.ReadLog(id, 99, 100); chunk.Offset != 8 {
		t.Fatalf("past end %+v", chunk)
	}
}

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backupctl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExecRecordsTheExitStatus(t *testing.T) {
	s, c, _ := newStore(t)
	id := create(t, s, c, Spec{Kind: Backup, Services: []string{"web"}})
	exe := script(t, `echo "args: $*"; echo oops >&2; exit 3`+"\n")
	var out bytes.Buffer
	if code := Exec(s, id, exe, &out); code != 3 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	for _, want := range []string{"$ backupctl backup web\n", "args: backup web\n", "oops\n", "[exit status 3"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	info, _ := s.Load(id)
	if info.Status != Failed || *info.ExitCode != 3 || info.StartedAt == nil {
		t.Fatalf("%+v", info)
	}
}

// The child executor runs task-exec in its own process group; Cancel sends
// one SIGINT to the group, which the command sees once.
func TestChildExecutorCancel(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "output.log")
	os.WriteFile(log, nil, 0o600)
	pidFile := filepath.Join(dir, "pid")
	exe := script(t, `echo $$ > `+pidFile+`.tmp; mv `+pidFile+`.tmp `+pidFile+`
trap 'echo "INT once"; exit 130' INT
while :; do sleep 0.05; done
`)
	e := Child{Exe: exe}
	if err := e.Launch("20261203T120000-00000000", log); err != nil {
		t.Fatal(err)
	}
	var pid int
	for i := 0; i < 100 && pid == 0; i++ {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("child did not start")
	}
	if err := e.Cancel("", pid); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if data, _ := os.ReadFile(log); strings.Contains(string(data), "INT once") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(log)
	t.Fatalf("no INT seen: %q", data)
}

func TestSystemdExecutorCommands(t *testing.T) {
	run := runner.Func(nil)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, nil)
	fake.Push(runner.Result{}, nil)
	fake.Push(runner.Result{ReturnCode: 1, Stderr: "Failed to start transient service unit\n"}, nil)
	e := Systemd{Exe: "/usr/local/lib/homelab-backup/releases/release.X/backupctl", Run: run}
	id := "20261203T120000-0123abcd"
	if err := e.Launch(id, "/var/lib/homelab-backup/web/tasks/"+id+"/output.log"); err != nil {
		t.Fatal(err)
	}
	if err := e.Cancel(id, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.Launch(id, "/x"); err == nil || !strings.Contains(err.Error(), "Failed to start transient") {
		t.Fatal(err)
	}
	argvs := fake.Argvs()
	launch := strings.Join(argvs[0], " ")
	for _, want := range []string{
		"systemd-run --unit=homelab-backup-task-" + id + ".service --collect",
		"--property=KillSignal=SIGINT",
		"--property=StandardOutput=append:/var/lib/homelab-backup/web/tasks/" + id + "/output.log",
		"--property=StandardInput=null",
		" /usr/local/lib/homelab-backup/releases/release.X/backupctl web task-exec " + id,
	} {
		if !strings.Contains(launch, want) {
			t.Errorf("launch %q lacks %q", launch, want)
		}
	}
	if got := strings.Join(argvs[1], " "); got != "systemctl kill --signal=SIGINT homelab-backup-task-"+id+".service" {
		t.Errorf("cancel %q", got)
	}
}

func TestParseSystemdVersion(t *testing.T) {
	for out, want := range map[string]int{
		"systemd 252 (252.22-1~deb12u1)\n+PAM +AUDIT\n": 252,
		"systemd 249 (249.11-0ubuntu3.12)\n":            249,
		"systemd 239\n":                                 239,
		"systemd 256~rc3 (256~rc3)\n":                   256,
	} {
		if got, err := parseSystemdVersion(out); err != nil || got != want {
			t.Errorf("%q: %d %v", out, got, err)
		}
	}
	for _, bad := range []string{"", "upstart 1.0", "systemd x"} {
		if _, err := parseSystemdVersion(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
