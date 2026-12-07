package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

type storageFixture struct {
	*filesFixture
	password, env, rclone string
}

func newStorageFixture(t *testing.T) *storageFixture {
	f := newFilesFixture(t)
	s := &storageFixture{filesFixture: f, password: filepath.Join(f.dir, "etc", "restic-password"),
		env: filepath.Join(f.dir, "etc", "repository.env"), rclone: filepath.Join(f.dir, "etc", "rclone.conf")}
	text := f.configText("a") + "password_file: " + s.password + "\nrepository_env_file: " + s.env + "\nrclone_config: " + s.rclone + "\n"
	text = strings.Replace(text, "repository: /mnt/backup/restic", "repository: s3:https://AKIA:hunter2@s3.example.com/bucket", 1)
	os.WriteFile(f.cfg, []byte(text), 0o600)
	run := runner.Func(nil)
	fake := runnertest.Install(t, &run)
	fake.Handler = func([]string, runner.Options) (runner.Result, error) {
		return runner.Result{Stdout: "rclone v1.68.2\n- os/version: debian 12\n"}, nil
	}
	f.server.run = run
	return s
}

func (s *storageFixture) storage() Storage {
	s.t.Helper()
	w := s.do(req{method: "GET", path: "/api/storage", cookie: s.cookie})
	if w.Code != 200 {
		s.t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out Storage
	json.Unmarshal(w.Body.Bytes(), &out)
	if strings.Contains(w.Body.String(), "hunter2") || strings.Contains(w.Body.String(), "secret-value") {
		s.t.Fatalf("a secret leaked: %s", w.Body)
	}
	return out
}

func (s *storageFixture) put(path, version string, body any) fileResult {
	s.t.Helper()
	return s.call("PUT", path, version, body)
}

func TestStorageSecretsAreWriteOnly(t *testing.T) {
	s := newStorageFixture(t)
	st := s.storage()
	if st.Password.Exists || st.Password.Version != absentETag || st.EnvFile.Exists || len(st.EnvKeys) != 0 ||
		!strings.Contains(*st.Repository, "s3.example.com") || st.RcloneVersion == nil || *st.RcloneVersion != "v1.68.2" || !st.RcloneRequired {
		t.Fatalf("%+v", st)
	}

	// The repository password needs the administrator password (403, not
	// 401, when it is wrong) and the file's version.
	if got := s.put("/api/storage/restic-password", absentETag, resticPasswordWrite{AdminPassword: "wrong one!!!!", Password: "repo pass"}); got.Code != 403 {
		t.Fatalf("wrong admin password: %+v", got)
	}
	if got := s.put("/api/storage/restic-password", absentETag, resticPasswordWrite{AdminPassword: testPassword, Password: "two\nlines"}); got.Code != 422 {
		t.Fatalf("multi-line: %+v", got)
	}
	if got := s.put("/api/storage/restic-password", absentETag, resticPasswordWrite{AdminPassword: testPassword, Password: "secret-value"}); got.Code != 200 {
		t.Fatalf("set: %+v", got)
	}
	if readFile(t, s.password) != "secret-value\n" {
		t.Fatal("password file content")
	}
	st = s.storage()
	if !st.Password.Exists || st.Password.Version == absentETag || st.Password.ModifiedAt == nil {
		t.Fatalf("%+v", st.Password)
	}
	if got := s.put("/api/storage/restic-password", absentETag, resticPasswordWrite{AdminPassword: testPassword, Password: "other"}); got.Code != 412 {
		t.Fatalf("stale: %+v", got)
	}
	if got := s.put("/api/storage/restic-password", st.Password.Version, resticPasswordWrite{AdminPassword: testPassword, Password: "secret-value 2"}); got.Code != 200 {
		t.Fatalf("replace: %+v", got)
	}
	backups, _ := filepath.Glob(s.password + ".bak.*")
	if len(backups) != 1 || readFile(t, backups[0]) != "secret-value\n" {
		t.Fatalf("previous password not kept: %v", backups)
	}
	if strings.Contains(s.log.String(), "secret-value") {
		t.Fatal("password in the audit log")
	}

	// The env file: keys are listed, values never.
	if got := s.put("/api/storage/env", absentETag, envWrite{Set: map[string]string{"AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "secret-value"}}); got.Code != 200 {
		t.Fatalf("env: %+v", got)
	}
	st = s.storage()
	if strings.Join(st.EnvKeys, ",") != "AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY" {
		t.Fatalf("keys %v %+v", st.EnvKeys, st.EnvFile)
	}
	if info, _ := os.Stat(s.env); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	for _, bad := range []envWrite{
		{Set: map[string]string{"RESTIC_PASSWORD": "x"}},
		{Set: map[string]string{"LD_PRELOAD": "x"}},
		{Set: map[string]string{"lower": "x"}},
		{Set: map[string]string{"A": "multi\nline"}},
	} {
		if got := s.put("/api/storage/env", st.EnvFile.Version, bad); got.Code != 422 {
			t.Errorf("%v: %+v", bad, got)
		}
	}
	if got := s.put("/api/storage/env", st.EnvFile.Version, envWrite{Remove: []string{"AWS_ACCESS_KEY_ID"}}); got.Code != 200 {
		t.Fatalf("remove: %+v", got)
	}
	if readFile(t, s.env) != "AWS_SECRET_ACCESS_KEY=secret-value\n" {
		t.Fatalf("env %q", readFile(t, s.env))
	}
}

func TestMergeEnvKeepsCommentsAndOrder(t *testing.T) {
	got, err := mergeEnv("# S3\nB=1\n\nA=2\n", map[string]string{"A": "3", "C": "4"}, []string{"B"})
	if err != nil || got != "# S3\n\nA=3\nC=4\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := mergeEnv("", map[string]string{"A": "1"}, []string{"A"}); err == nil {
		t.Fatal("set and remove accepted")
	}
}

func TestRcloneConfigMerge(t *testing.T) {
	s := newStorageFixture(t)
	os.WriteFile(s.rclone, []byte("# mine\n[onedrive]\ntype = onedrive\ntoken = {\"secret-value\":1}\n\n[old]\ntype = local\n"), 0o600)
	st := s.storage()
	if len(st.RcloneRemotes) != 2 || st.RcloneRemotes[0] != (RcloneRemote{"onedrive", "onedrive"}) {
		t.Fatalf("%+v", st)
	}
	got := s.put("/api/storage/rclone", st.RcloneConfig.Version, rcloneWrite{Content: "[nas]\r\ntype = sftp\r\nhost = nas.lan\r\n", Remove: []string{"old"}})
	if got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	want := "[onedrive]\ntype = onedrive\ntoken = {\"secret-value\":1}\n\n[nas]\ntype = sftp\nhost = nas.lan\n"
	if text := readFile(t, s.rclone); text != want {
		t.Fatalf("got %q", text)
	}
	st = s.storage()
	for _, bad := range []string{"type = x\n", "[a b ]\ntype = x\n", "[x]\nhost = y\n", "RCLONE_ENCRYPT_V0:\nabc\n", "[x]\ntype = a\n[x]\ntype = b\n", ""} {
		if got := s.put("/api/storage/rclone", st.RcloneConfig.Version, rcloneWrite{Content: bad}); got.Code != 422 {
			t.Errorf("%q: %+v", bad, got)
		}
	}
	// A replaced remote moves to the end with its new content.
	if got := s.put("/api/storage/rclone", st.RcloneConfig.Version, rcloneWrite{Content: "[onedrive]\ntype = onedrive\ntoken = new\n"}); got.Code != 200 {
		t.Fatalf("%+v", got)
	}
	if text := readFile(t, s.rclone); text != "[nas]\ntype = sftp\nhost = nas.lan\n\n[onedrive]\ntype = onedrive\ntoken = new\n" {
		t.Fatalf("got %q", text)
	}
}

func TestStorageNeedsTheFieldsConfigured(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	if got := f.call("PUT", "/api/storage/env", absentETag, envWrite{Set: map[string]string{"A": "1"}}); got.Code != 409 || !strings.Contains(got.Error, "repository_env_file") {
		t.Fatalf("%+v", got)
	}
	w := f.do(req{method: "GET", path: "/api/storage", cookie: f.cookie})
	var st Storage
	json.Unmarshal(w.Body.Bytes(), &st)
	if w.Code != 200 || st.EnvFile.Path != nil || st.RcloneRequired {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestInventory(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	os.MkdirAll(filepath.Join(f.services, "app", "data", "db"), 0o755)
	os.Symlink(filepath.Join(f.dir, "etc"), filepath.Join(f.services, "app", "etc-link"))
	os.Symlink(filepath.Join(f.dir, "etc"), filepath.Join(f.services, "outside"))
	w := f.do(req{method: "GET", path: "/api/inventory?dir=app", cookie: f.cookie})
	body := w.Body.String()
	if w.Code != 200 || !strings.HasPrefix(body, `{"format": "homelab-backup-inventory"`) ||
		!strings.Contains(body, `"path": "data/db", "type": "directory"`) || !strings.Contains(body, `"path": "etc-link", "type": "symlink"`) ||
		strings.Contains(body, "config.yaml") {
		t.Fatalf("%d %s", w.Code, body)
	}
	for dir, code := range map[string]int{"outside": 404, "app/etc-link": 404, "../etc": 400, "missing": 404} {
		if w := f.do(req{method: "GET", path: "/api/inventory?dir=" + dir, cookie: f.cookie}); w.Code != code {
			t.Errorf("%s: %d %s", dir, w.Code, w.Body)
		}
	}
}

// A secret file the CLI would refuse shows its error and the command that
// fixes it; the repository env file must be private, the others protected.
func TestStorageSecretPermissionsShowTheFix(t *testing.T) {
	s := newStorageFixture(t)
	os.WriteFile(s.password, []byte("pw\n"), 0o666)
	os.WriteFile(s.env, []byte("AWS_ACCESS_KEY_ID=secret-value\n"), 0o640)
	os.WriteFile(s.rclone, []byte("[r]\ntype = drive\n"), 0o644)
	os.Chmod(s.password, 0o666) // past the umask
	st := s.storage()
	if st.Password.Error == nil || st.Password.SuggestedCommand != "sudo chmod go-w -- "+s.password {
		t.Errorf("password %+v", st.Password)
	}
	if st.EnvFile.Error == nil || st.EnvFile.SuggestedCommand != "sudo chmod 600 -- "+s.env || len(st.EnvKeys) != 0 {
		t.Errorf("env %+v %v", st.EnvFile, st.EnvKeys)
	}
	if st.RcloneConfig.Error != nil || len(st.RcloneRemotes) != 1 {
		t.Errorf("rclone %+v", st.RcloneConfig)
	}
	// Writing through the refused file reports the same fix.
	w := s.do(req{method: "PUT", path: "/api/storage/env", cookie: s.cookie,
		headers: map[string]string{csrfHeader: s.csrf, "If-Match": `"` + st.EnvFile.Version + `"`},
		body:    `{"set": {"B": "1"}}`})
	var body apiError
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 500 || body.SuggestedCommand != "sudo chmod 600 -- "+s.env {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
