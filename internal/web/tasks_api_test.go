package web

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/web/tasks"
)

// fakeExecutor records launches and cancels; tests drive the task files.
type fakeExecutor struct {
	mu        sync.Mutex
	launched  []string
	cancelled []string
	fail      error
}

func (*fakeExecutor) Name() string          { return "fake" }
func (*fakeExecutor) SurvivesRestart() bool { return true }
func (e *fakeExecutor) Launch(id, _ string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.launched = append(e.launched, id)
	return e.fail
}
func (e *fakeExecutor) Cancel(id string, _ int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancelled = append(e.cancelled, id)
	return nil
}

func taskHarness(t *testing.T) (*harness, string, string, *fakeExecutor) {
	h := defaultHarness(t)
	exec := &fakeExecutor{}
	h.server.SetExecutor(exec)
	cookie, csrf := h.login()
	return h, cookie, csrf, exec
}

func (h *harness) post(path, body, cookie, csrf string) (int, map[string]any) {
	h.t.Helper()
	w := h.do(req{method: "POST", path: path, body: body, cookie: cookie, headers: map[string]string{csrfHeader: csrf}})
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestTaskCreateListLogCancel(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	code, created := h.post("/api/tasks", `{"kind":"backup","services":["web"]}`, cookie, csrf)
	if code != 201 || created["status"] != "starting" || created["kind"] != "backup" {
		t.Fatalf("%d %v", code, created)
	}
	id := created["id"].(string)
	if len(exec.launched) != 1 || exec.launched[0] != id {
		t.Fatalf("launched %v", exec.launched)
	}
	if argv, _ := json.Marshal(created["argv"]); string(argv) != `["backup","web"]` {
		t.Errorf("argv %s", argv)
	}

	// A second writer task is refused while the first runs; a read-only
	// one is not.
	if code, body := h.post("/api/tasks", `{"kind":"repo-check"}`, cookie, csrf); code != 409 || !strings.Contains(body["error"].(string), id) {
		t.Errorf("second writer: %d %v", code, body)
	}
	if code, _ := h.post("/api/tasks", `{"kind":"validate"}`, cookie, csrf); code != 201 {
		t.Errorf("read-only next to a writer: %d", code)
	}

	os.WriteFile(h.server.tasks.LogPath(id), []byte("line 1\nline 2\n"), 0o600)
	w := h.do(req{method: "GET", path: "/api/tasks/" + id + "/log?offset=7", cookie: cookie, headers: map[string]string{pollHeader: "1"}})
	var chunk taskLog
	json.Unmarshal(w.Body.Bytes(), &chunk)
	if w.Code != 200 || chunk.Data != "line 2\n" || chunk.Offset != 14 || chunk.Done {
		t.Fatalf("log %d %+v", w.Code, chunk)
	}

	h.server.tasks.WriteState(id, tasks.State{PID: 1234, StartedAt: h.clock.now})
	h.server.tasks.Alive = func(pid int, _ string) bool { return pid == 1234 }
	if code, _ := h.post("/api/tasks/"+id+"/cancel", "", cookie, csrf); code != 202 || len(exec.cancelled) != 1 {
		t.Fatalf("cancel %d %v", code, exec.cancelled)
	}
	h.server.tasks.WriteResult(id, tasks.Result{ExitCode: 130, FinishedAt: h.clock.now})
	h.server.tasks.Alive = func(int, string) bool { return false }
	w = h.do(req{method: "GET", path: "/api/tasks/" + id, cookie: cookie})
	var info tasks.Info
	json.Unmarshal(w.Body.Bytes(), &info)
	if info.Status != tasks.Cancelled || *info.ExitCode != 130 {
		t.Fatalf("%+v", info)
	}
	if code, _ := h.post("/api/tasks/"+id+"/cancel", "", cookie, csrf); code != 409 {
		t.Errorf("cancel an ended task: %d", code)
	}
	w = h.do(req{method: "GET", path: "/api/tasks/" + id + "/log?offset=14", cookie: cookie})
	json.Unmarshal(w.Body.Bytes(), &chunk)
	if !chunk.Done {
		t.Errorf("ended task log not done: %+v", chunk)
	}

	w = h.do(req{method: "GET", path: "/api/tasks", cookie: cookie})
	var overview tasksOverview
	json.Unmarshal(w.Body.Bytes(), &overview)
	if overview.Backend != "fake" || len(overview.Tasks) != 2 || overview.Unavailable != nil {
		t.Fatalf("%+v", overview)
	}

	w = h.do(req{method: "GET", path: "/api/audit", cookie: cookie})
	var audit struct{ Entries []AuditEntry }
	json.Unmarshal(w.Body.Bytes(), &audit)
	var actions []string
	for _, e := range audit.Entries {
		actions = append(actions, e.Action)
	}
	if got := strings.Join(actions, ","); got != "task.cancel,task.start,task.start,login" {
		t.Errorf("audit %s", got)
	}
	if st, _ := os.Stat(h.server.audit.Path); st.Mode().Perm() != 0o600 {
		t.Errorf("audit mode %v", st.Mode())
	}
}

func TestTaskRequestsAreValidated(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	for _, body := range []string{
		`{"kind":"delete-snapshot"}`,
		`{"kind":"backup","services":["../x"]}`,
		`{"kind":"restore","services":["web"],"snapshot":"--apply"}`,
		`{"kind":"backup","argv":["rm","-rf","/"]}`,
		`not json`,
	} {
		if code, _ := h.post("/api/tasks", body, cookie, csrf); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
	if len(exec.launched) != 0 {
		t.Fatal("launched", exec.launched)
	}
	if code, _ := h.post("/api/tasks", `{"kind":"validate"}`, cookie, ""); code != 403 {
		t.Errorf("without CSRF: %d", code)
	}
	for _, path := range []string{"/api/tasks/../../etc/passwd", "/api/tasks/20261203T120000-ffffffff", "/api/tasks/x/log"} {
		if w := h.do(req{method: "GET", path: path, cookie: cookie}); w.Code != 404 && w.Code != 307 && w.Code != 301 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestTasksWithoutExecutor(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	if code, body := h.post("/api/tasks", `{"kind":"validate"}`, cookie, csrf); code != 503 || !strings.Contains(body["error"].(string), "executor") {
		t.Fatalf("%d %v", code, body)
	}
	w := h.do(req{method: "GET", path: "/api/tasks", cookie: cookie})
	var overview tasksOverview
	json.Unmarshal(w.Body.Bytes(), &overview)
	if overview.Unavailable == nil {
		t.Fatalf("%s", w.Body)
	}
}

func TestLaunchFailureEndsTheTask(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	exec.fail = os.ErrPermission
	code, body := h.post("/api/tasks", `{"kind":"validate"}`, cookie, csrf)
	if code != 502 {
		t.Fatalf("%d %v", code, body)
	}
	list, _ := h.server.tasks.List()
	if len(list) != 1 || list[0].Status != tasks.Failed {
		t.Fatalf("%+v", list)
	}
	// A failed launch does not block the next writer task.
	exec.fail = nil
	if code, _ := h.post("/api/tasks", `{"kind":"backup"}`, cookie, csrf); code != 201 {
		t.Fatalf("next task: %d", code)
	}
}

func TestTimerToggle(t *testing.T) {
	h, cookie, csrf, _ := taskHarness(t)
	var calls [][]string
	h.server.run = func(argv []string, _ runner.Options) (runner.Result, error) {
		calls = append(calls, argv)
		return runner.Result{}, nil
	}
	h.server.loadConfig = func() (types.GlobalConfig, error) { return testConfig(), nil }
	h.server.manifests = func(types.GlobalConfig, bool, func(string, error)) ([]types.ServiceManifest, error) {
		return []types.ServiceManifest{{"service": "web"}}, nil
	}
	state := types.BackupState{}
	h.server.loadState = func(types.GlobalConfig, string) (types.BackupState, error) { return state, nil }

	if code, _ := h.post("/api/timers/sshd.service", `{"enabled":false}`, cookie, csrf); code != 404 {
		t.Errorf("foreign unit: %d", code)
	}
	if code, _ := h.post("/api/timers/homelab-backup.timer", `{}`, cookie, csrf); code != 400 {
		t.Errorf("no enabled field: %d", code)
	}
	if code, body := h.post("/api/timers/homelab-backup.timer", `{"enabled":true}`, cookie, csrf); code != 409 || !strings.Contains(body["error"].(string), "backup successfully first") {
		t.Errorf("enable without a success: %d %v", code, body)
	}
	if code, _ := h.post("/api/timers/homelab-backup-check.timer", `{"enabled":true}`, cookie, csrf); code != 204 {
		t.Errorf("enable check timer: %d", code)
	}
	state["last_success_at"] = "2026-12-03T03:00:00+00:00"
	if code, _ := h.post("/api/timers/homelab-backup.timer", `{"enabled":true}`, cookie, csrf); code != 204 {
		t.Errorf("enable after a success: %d", code)
	}
	if code, _ := h.post("/api/timers/homelab-backup.timer", `{"enabled":false}`, cookie, csrf); code != 204 {
		t.Errorf("disable: %d", code)
	}
	want := []string{
		"systemctl enable --now homelab-backup-check.timer",
		"systemctl enable --now homelab-backup.timer",
		"systemctl disable --now homelab-backup.timer",
	}
	var got []string
	for _, c := range calls {
		got = append(got, strings.Join(c, " "))
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q", got)
	}
}

func TestAuditRotates(t *testing.T) {
	h := defaultHarness(t)
	a := h.server.audit
	big := strings.Repeat("x", 4096)
	for i := 0; i < 300; i++ {
		a.Record("127.0.0.1", "test", big)
	}
	if _, err := os.Stat(a.Path + ".1"); err != nil {
		t.Fatal("not rotated:", err)
	}
	entries, err := a.Recent(5)
	if err != nil || len(entries) != 5 {
		t.Fatalf("%d %v", len(entries), err)
	}
}

// A writer task is refused while another process holds the global lock;
// read-only tasks still start.
func TestWriterTasksWaitForNoOne(t *testing.T) {
	h, cookie, csrf, exec := taskHarness(t)
	h.server.loadConfig = func() (types.GlobalConfig, error) { return testConfig(), nil }
	h.server.lockHolder = func(string) (*lock.HolderInfo, error) {
		return &lock.HolderInfo{PID: 77, Started: "2026-12-03T03:00:00+00:00"}, nil
	}
	if code, body := h.post("/api/tasks", `{"kind":"backup"}`, cookie, csrf); code != 409 || !strings.Contains(body["error"].(string), "PID 77") || body["lock_busy"] != true {
		t.Fatalf("%d %v", code, body)
	}
	if code, _ := h.post("/api/tasks", `{"kind":"validate"}`, cookie, csrf); code != 201 {
		t.Fatalf("validate: %d", code)
	}
	if len(exec.launched) != 1 {
		t.Fatal(exec.launched)
	}
}

func TestLockBusyOmitsMissingHolderFields(t *testing.T) {
	for _, tc := range []struct {
		holder lock.HolderInfo
		want   string
	}{
		{lock.HolderInfo{}, "a backup, check or maintenance is running; try again when it has finished"},
		{lock.HolderInfo{PID: 88}, "a backup, check or maintenance is running (PID 88); try again when it has finished"},
		{lock.HolderInfo{Started: "2026-12-03T03:00:00+00:00"}, "a backup, check or maintenance is running (since 2026-12-03T03:00:00+00:00); try again when it has finished"},
	} {
		if got := lockBusyMessage(&tc.holder, ""); got != tc.want {
			t.Errorf("%+v: %q", tc.holder, got)
		}
	}
}
