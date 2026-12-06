package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	homelabbackup "github.com/flier268/homelab-backup"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

type filesFixture struct {
	*harness
	cookie, csrf string
	dir          string // root of the temporary tree
	cfg          string // config.yaml
	services     string // services_root
	lockFile     string
}

func (f *filesFixture) configText(host string) string {
	return fmt.Sprintf("version: 1\nhost_id: %s\nrepository: /mnt/backup/restic\nservices_root: %s\nlock_file: %s\n", host, f.services, f.lockFile)
}

func newFilesFixture(t *testing.T) *filesFixture {
	h := defaultHarness(t)
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	f := &filesFixture{harness: h, dir: dir, cfg: filepath.Join(dir, "etc", "config.yaml"),
		services: filepath.Join(dir, "stacks"), lockFile: filepath.Join(dir, "run", "backupctl.lock")}
	for _, d := range []string{"etc", "stacks/app", "stacks/new", "stacks/empty"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(f.services, "app", "compose.yaml"), []byte("services: {}\n"), 0o644)
	os.WriteFile(filepath.Join(f.services, "new", "compose.yaml"), []byte("services: {}\n"), 0o644)
	os.WriteFile(filepath.Join(f.services, "app", "backup.yaml"), []byte(appManifest), 0o600)
	h.server.configPath = f.cfg
	h.server.defaultLock = f.lockFile
	h.server.loadConfig = func() (types.GlobalConfig, error) {
		text, err := security.ReadControlText(f.cfg, security.ControlFileOptions{})
		if err != nil {
			return nil, err
		}
		c, _, err := config.Parse([]byte(text), f.cfg)
		return c, err
	}
	f.cookie, f.csrf = h.login()
	return f
}

const appManifest = `version: 1
# The application.
service: app
name: App
enabled: true

schedule:
  # nightly
  cron: "30 3 * * *"
  retry_after: 30m # keep

# How long to keep snapshots.
retention:
  keep_last: 8

consistency:
  mode: files

sources:
  paths:
    - id: data
      path: /srv/data/app
      required: true
`

type fileResult struct {
	Code     int
	ETag     string
	Doc      fileDoc
	Error    string
	Problems []string
}

func (f *filesFixture) call(method, path, etag string, body any) fileResult {
	f.t.Helper()
	data, _ := json.Marshal(body)
	headers := map[string]string{csrfHeader: f.csrf}
	if etag != "" {
		headers["If-Match"] = `"` + etag + `"`
	}
	r := req{method: method, path: path, cookie: f.cookie, headers: headers}
	if body != nil {
		r.body = string(data)
	}
	w := f.do(r)
	out := fileResult{Code: w.Code, ETag: strings.Trim(w.Header().Get("ETag"), `"`)}
	json.Unmarshal(w.Body.Bytes(), &out.Doc)
	var e writeProblem
	json.Unmarshal(w.Body.Bytes(), &e)
	out.Error, out.Problems = e.Error, e.Problems
	return out
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestConfigEditWritePipeline(t *testing.T) {
	f := newFilesFixture(t)
	got := f.call("GET", "/api/config", "", nil)
	if got.Code != 200 || got.Doc.Exists || got.Doc.ETag != absentETag || got.ETag != absentETag || got.Doc.IsExample {
		t.Fatalf("absent: %+v", got)
	}
	// The example "install" writes is reported as such.
	example, _ := homelabbackup.Files.ReadFile("config.yaml.example")
	os.WriteFile(f.cfg, example, 0o600)
	if got := f.call("GET", "/api/config", "", nil); !got.Doc.Exists || !got.Doc.IsExample {
		t.Fatalf("example: %+v", got.Doc.Exists)
	}
	os.Remove(f.cfg)
	// A missing If-Match is a stale one.
	if got := f.call("PUT", "/api/config", "", fileWrite{f.configText("a")}); got.Code != 412 {
		t.Fatalf("no If-Match: %+v", got)
	}
	created := f.call("PUT", "/api/config", absentETag, fileWrite{strings.ReplaceAll(f.configText("a"), "\n", "\r\n")})
	if created.Code != 200 || created.Doc.Content != f.configText("a") || created.ETag != etagOf([]byte(f.configText("a"))) {
		t.Fatalf("create: %+v", created)
	}
	if info, _ := os.Stat(f.cfg); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if m, _ := filepath.Glob(f.cfg + ".bak.*"); len(m) != 0 {
		t.Errorf("backup of a file that did not exist: %v", m)
	}

	// Invalid content: 422 with the validator's message, nothing written.
	bad := f.call("PUT", "/api/config", created.ETag, fileWrite{"version: 1\nhost_id: a\n"})
	if bad.Code != 422 || len(bad.Problems) != 1 || !strings.Contains(bad.Problems[0], "repository") {
		t.Fatalf("invalid: %+v", bad)
	}
	if readFile(t, f.cfg) != f.configText("a") {
		t.Fatal("invalid content written")
	}
	// Someone else changed the file: 412 with the current ETag.
	if stale := f.call("PUT", "/api/config", etagOf([]byte("old")), fileWrite{f.configText("b")}); stale.Code != 412 || stale.ETag != created.ETag {
		t.Fatalf("stale: %+v", stale)
	}

	// The global lock is held by another open file description (another
	// process, as far as flock is concerned): 409, nothing written.
	fd, err := unix.Open(f.lockFile, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		os.MkdirAll(filepath.Dir(f.lockFile), 0o700)
		fd, err = unix.Open(f.lockFile, unix.O_RDWR|unix.O_CREAT, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	unix.Flock(fd, unix.LOCK_EX)
	if busy := f.call("PUT", "/api/config", created.ETag, fileWrite{f.configText("b")}); busy.Code != 409 {
		t.Fatalf("lock held: %+v", busy)
	}
	unix.Close(fd)
	if readFile(t, f.cfg) != f.configText("a") {
		t.Fatal("written while the lock was held")
	}

	// Seven more versions: the five newest previous versions are kept.
	etag := created.ETag
	for i := 0; i < 7; i++ {
		f.clock.add(time.Second)
		w := f.call("PUT", "/api/config", etag, fileWrite{f.configText(fmt.Sprintf("h%d", i))})
		if w.Code != 200 {
			t.Fatalf("write %d: %+v", i, w)
		}
		etag = w.ETag
	}
	// Two saves within one clock tick keep both previous versions.
	w := f.call("PUT", "/api/config", etag, fileWrite{f.configText("same1")})
	w = f.call("PUT", "/api/config", w.ETag, fileWrite{f.configText("h6")})
	etag = w.ETag
	backups, _ := filepath.Glob(f.cfg + ".bak.*")
	if len(backups) != keepBackups || readFile(t, backups[len(backups)-1]) != f.configText("same1") ||
		readFile(t, backups[len(backups)-2]) != f.configText("h6") {
		t.Fatalf("same-second backups %v", backups)
	}
	if len(backups) != keepBackups {
		t.Fatalf("backups %v", backups)
	}
	for _, b := range backups {
		if info, _ := os.Stat(b); info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", b, info.Mode())
		}
	}
	if !strings.Contains(f.log.String(), "config.write "+f.cfg+" (previous version: config.yaml.bak.") {
		t.Errorf("audit: %s", f.log)
	}
	if got := f.call("GET", "/api/config", "", nil); got.Doc.Content != f.configText("h6") || got.ETag != etag {
		t.Errorf("read back: %+v", got)
	}
}

func TestConfigEditNeedsCSRF(t *testing.T) {
	f := newFilesFixture(t)
	f.csrf = "wrong"
	if got := f.call("PUT", "/api/config", absentETag, fileWrite{f.configText("a")}); got.Code != 403 {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(f.cfg); err == nil {
		t.Fatal("written without CSRF")
	}
}

func TestManifestListGetPut(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	w := f.do(req{method: "GET", path: "/api/manifests", cookie: f.cookie})
	var list struct {
		Root      string         `json:"services_root"`
		Manifests []ManifestFile `json:"manifests"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if w.Code != 200 || list.Root != f.services || len(list.Manifests) != 2 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	app, fresh := list.Manifests[0], list.Manifests[1]
	if app.Dir != "app" || !app.Exists || app.Service == nil || *app.Service != "app" ||
		fresh.Dir != "new" || fresh.Exists || fresh.Path != filepath.Join(f.services, "new", "backup.yaml") {
		t.Fatalf("%+v %+v", app, fresh)
	}

	got := f.call("GET", "/api/manifest?dir=app", "", nil)
	if got.Code != 200 || got.Doc.Content != appManifest {
		t.Fatalf("%+v", got)
	}
	// A second manifest may not reuse the service ID.
	dup := f.call("PUT", "/api/manifest?dir=new", absentETag, fileWrite{appManifest})
	if dup.Code != 422 || !strings.Contains(dup.Problems[0], "already used") {
		t.Fatalf("duplicate: %+v", dup)
	}
	created := f.call("PUT", "/api/manifest?dir=new", absentETag, fileWrite{strings.ReplaceAll(appManifest, "service: app", "service: new")})
	if created.Code != 200 {
		t.Fatalf("create: %+v", created)
	}
	// Rewriting a manifest with its own service ID is fine.
	if again := f.call("PUT", "/api/manifest?dir=app", got.ETag, fileWrite{appManifest + "\n"}); again.Code != 200 {
		t.Fatalf("rewrite: %+v", again)
	}

	for dir, code := range map[string]int{"../etc": 400, "/etc": 400, "": 400, "missing": 404} {
		if got := f.call("GET", "/api/manifest?dir="+dir, "", nil); got.Code != code {
			t.Errorf("dir %q: %+v", dir, got)
		}
		if got := f.call("PUT", "/api/manifest?dir="+dir, absentETag, fileWrite{appManifest}); got.Code != code {
			t.Errorf("PUT dir %q: %+v", dir, got)
		}
	}
	// A new backup.yaml needs a Compose file next to it.
	if got := f.call("PUT", "/api/manifest?dir=empty", absentETag, fileWrite{strings.ReplaceAll(appManifest, "service: app", "service: empty")}); got.Code != 422 {
		t.Errorf("no compose: %+v", got)
	}
	// A symlinked service directory is refused.
	os.Symlink(filepath.Join(f.dir, "etc"), filepath.Join(f.services, "link"))
	if got := f.call("PUT", "/api/manifest?dir=link", absentETag, fileWrite{appManifest}); got.Code < 400 {
		t.Errorf("symlink: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "etc", "backup.yaml")); err == nil {
		t.Error("written through a symlink")
	}
}

func TestManifestSaveRejectsMissingComposeFile(t *testing.T) {
	f := newFilesFixture(t)
	if err := os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/manifest?dir=app"
	before := f.call("GET", endpoint, "", nil)
	content := strings.Replace(appManifest, "mode: files", "mode: live", 1) + "\ncompose:\n  files: [compose.yaml, missing.yaml]\n"
	w := f.call("PUT", endpoint, before.ETag, fileWrite{content})
	if w.Code != 422 || !strings.Contains(strings.Join(w.Problems, "\n"), "missing.yaml") {
		t.Fatalf("%+v", w)
	}
	after := f.call("GET", endpoint, "", nil)
	if after.ETag != before.ETag || after.Doc.Content != before.Doc.Content {
		t.Fatalf("manifest changed after rejected save: %+v", after)
	}
}

func TestScheduleEditKeepsTheRestOfTheFile(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	path := filepath.Join(f.services, "app", "backup.yaml")
	etag := etagOf([]byte(appManifest))
	got := f.call("PUT", "/api/manifest/schedule?dir=app", etag, ScheduleEdit{Cron: "15 4 * * 1-5", Enabled: true, MaxLateness: "3h"})
	if got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	want := strings.Replace(appManifest, "schedule:\n  # nightly\n  cron: \"30 3 * * *\"\n  retry_after: 30m # keep\n",
		"schedule:\n  cron: \"15 4 * * 1-5\"\n  enabled: true\n  max_lateness: \"3h\"\n", 1)
	if text := readFile(t, path); text != want {
		t.Fatalf("got\n%s\nwant\n%s", text, want)
	}
	if !strings.Contains(f.log.String(), "schedule.write "+path) {
		t.Errorf("audit: %s", f.log)
	}
	if stale := f.call("PUT", "/api/manifest/schedule?dir=app", etag, ScheduleEdit{Enabled: false}); stale.Code != 412 {
		t.Fatalf("stale: %+v", stale)
	}
	if bad := f.call("PUT", "/api/manifest/schedule?dir=app", got.ETag, ScheduleEdit{Cron: "61 * * * *", Enabled: true}); bad.Code != 422 {
		t.Fatalf("bad cron: %+v", bad)
	}
	// Disabled without a cron expression is valid.
	if off := f.call("PUT", "/api/manifest/schedule?dir=app", got.ETag, ScheduleEdit{Enabled: false}); off.Code != 200 {
		t.Fatalf("disable: %+v", off)
	}
	if missing := f.call("PUT", "/api/manifest/schedule?dir=new", absentETag, ScheduleEdit{Enabled: false}); missing.Code != 404 {
		t.Fatalf("no manifest: %+v", missing)
	}
}

func TestGlobalLockBlocksConfigAndManifestButAllowsSchedule(t *testing.T) {
	f := newFilesFixture(t)
	if err := os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(f.lockFile), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(f.lockFile, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	line := "pid=4242 started=2026-12-03T11:00:00+00:00\n"
	if err := unix.Ftruncate(fd, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Pwrite(fd, []byte(line), 0); err != nil {
		t.Fatal(err)
	}

	cfgETag := etagOf([]byte(f.configText("a")))
	w := f.do(req{
		method:  "PUT",
		path:    "/api/config",
		body:    fmt.Sprintf(`{"content":%q}`, f.configText("b")),
		cookie:  f.cookie,
		headers: map[string]string{csrfHeader: f.csrf, "If-Match": `"` + cfgETag + `"`},
	})
	if w.Code != 409 {
		t.Fatalf("config under lock: %d %s", w.Code, w.Body)
	}
	var busy struct {
		Error    string    `json:"error"`
		LockBusy bool      `json:"lock_busy"`
		Lock     *LockInfo `json:"lock"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &busy); err != nil {
		t.Fatal(err)
	}
	if !busy.LockBusy || busy.Lock == nil || busy.Lock.PID != 4242 || !strings.Contains(busy.Error, "PID 4242") {
		t.Fatalf("busy body = %+v", busy)
	}

	schedGot := f.call("PUT", "/api/manifest/schedule?dir=app", etagOf([]byte(appManifest)), ScheduleEdit{Cron: "30 3 * * *", Enabled: false})
	if schedGot.Code != 200 {
		t.Fatalf("schedule under lock: %+v", schedGot)
	}
	manifestPath := filepath.Join(f.services, "app", "backup.yaml")
	if !strings.Contains(readFile(t, manifestPath), "enabled: false") {
		t.Fatalf("schedule update not persisted:\n%s", readFile(t, manifestPath))
	}

	updatedManifest := strings.Replace(schedGot.Doc.Content, "name: App", "name: App Updated", 1)
	manGot := f.call("PUT", "/api/manifest?dir=app", schedGot.ETag, fileWrite{updatedManifest})
	if manGot.Code != 409 {
		t.Fatalf("manifest under lock: %+v", manGot)
	}
	if strings.Contains(readFile(t, manifestPath), "name: App Updated") {
		t.Fatalf("manifest written under lock:\n%s", readFile(t, manifestPath))
	}
}

func TestReplaceTopLevel(t *testing.T) {
	block := "schedule:\n  enabled: false\n"
	for _, tc := range []struct{ name, in, want string }{
		{"middle", "a: 1\nschedule:\n  cron: x\n\n# about b\nb: 2\n", "a: 1\nschedule:\n  enabled: false\n\n# about b\nb: 2\n"},
		{"last", "a: 1\nschedule:\n  cron: x\n  # trailing\n", "a: 1\nschedule:\n  enabled: false\n  # trailing\n"},
		{"flow value", "schedule: {cron: x}\nb: 2\n", "schedule:\n  enabled: false\nb: 2\n"},
		{"missing", "a: 1\n", "a: 1\nschedule:\n  enabled: false\n"},
		{"missing, no newline", "a: 1", "a: 1\nschedule:\n  enabled: false\n"},
		{"empty", "", "schedule:\n  enabled: false\n"},
		{"nested key of the same name stays", "a:\n  schedule: 1\nschedule: 2\n", "a:\n  schedule: 1\nschedule:\n  enabled: false\n"},
	} {
		got, err := replaceTopLevel(tc.in, "schedule", block)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.name, got, err, tc.want)
		}
	}
	for _, in := range []string{"{a: 1, schedule: 2}\n", "- a\n", "a: [\n"} {
		if _, err := replaceTopLevel(in, "schedule", block); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestZoneLabel(t *testing.T) {
	taipei := time.Date(2026, 12, 3, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if got := zoneLabel("Asia/Taipei", taipei); got != "Asia/Taipei (UTC+08:00)" {
		t.Errorf("got %q", got)
	}
	india := time.Date(2026, 12, 3, 12, 0, 0, 0, time.FixedZone("", -(3*3600+30*60)))
	if got := zoneLabel("", india); got != "UTC-03:30" {
		t.Errorf("got %q", got)
	}
}

func TestCronPreview(t *testing.T) {
	f := newFilesFixture(t)
	w := f.do(req{method: "POST", path: "/api/schedule/preview", body: `{"cron":"0  3 * * mon-sun"}`, cookie: f.cookie, headers: map[string]string{csrfHeader: f.csrf}})
	var out struct {
		Cron string      `json:"cron"`
		Next []time.Time `json:"next"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out.Cron != "0 3 * * mon-7" || len(out.Next) != 5 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var shown struct {
		Timezone  string   `json:"timezone"`
		NextLocal []string `json:"next_local"`
	}
	json.Unmarshal(w.Body.Bytes(), &shown)
	if !strings.Contains(shown.Timezone, "UTC") || len(shown.NextLocal) != 5 || !strings.Contains(shown.NextLocal[0], " 03:00 ") {
		t.Errorf("timezone %q, next_local %q", shown.Timezone, shown.NextLocal)
	}
	for i, at := range out.Next {
		if !at.After(f.clock.now) || at.Minute() != 0 || at.Hour() != 3 || (i > 0 && !at.After(out.Next[i-1])) {
			t.Errorf("run %d: %v", i, at)
		}
	}
	w = f.do(req{method: "POST", path: "/api/schedule/preview", body: `{"cron":"* *"}`, cookie: f.cookie, headers: map[string]string{csrfHeader: f.csrf}})
	if w.Code != 422 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPasswordChange(t *testing.T) {
	h := defaultHarness(t)
	cookie, csrf := h.login()
	other, _ := h.login()
	post := func(body string) (int, string) {
		w := h.do(req{method: "POST", path: "/api/password", body: body, cookie: cookie, headers: map[string]string{csrfHeader: csrf}})
		for _, c := range w.Result().Cookies() {
			if c.Name == h.server.cookieName(plainRequest()) {
				return w.Code, c.Value
			}
		}
		return w.Code, ""
	}
	// 403, not 401: the browser would take a 401 for an ended session.
	if code, _ := post(`{"current":"wrong password!","new":"another password"}`); code != 403 {
		t.Fatalf("wrong current: %d", code)
	}
	if code, _ := post(`{"current":"` + testPassword + `","new":"short"}`); code != 422 {
		t.Fatalf("short: %d", code)
	}
	code, fresh := post(`{"current":"` + testPassword + `","new":"another password"}`)
	if code != 200 || fresh == "" {
		t.Fatalf("change: %d", code)
	}
	for name, c := range map[string]string{"this": cookie, "other": other} {
		if w := h.do(req{method: "GET", path: "/api/session", cookie: c}); w.Code != 401 {
			t.Errorf("%s session survived: %d", name, w.Code)
		}
	}
	if w := h.do(req{method: "GET", path: "/api/session", cookie: fresh}); w.Code != 200 {
		t.Errorf("new session: %d", w.Code)
	}
	if w := h.do(req{method: "POST", path: "/api/login", body: `{"password":"another password"}`}); w.Code != 200 {
		t.Errorf("new password: %d", w.Code)
	}
	if !strings.Contains(h.log.String(), "password.change.failed") || !strings.Contains(h.log.String(), " password.change") {
		t.Errorf("audit: %s", h.log)
	}
}
