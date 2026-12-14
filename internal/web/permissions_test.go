package web

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/shlex"
)

func TestServicePermissionFix(t *testing.T) {
	f := newFilesFixture(t)
	os.WriteFile(f.cfg, []byte(f.configText("a")), 0o600)
	dir := filepath.Join(f.services, "new")
	compose := filepath.Join(dir, "compose.yaml")
	get := func(method, path string, body any) (int, permissionFix, *composeSummary) {
		t.Helper()
		data, _ := json.Marshal(body)
		w := f.do(req{method: method, path: path, cookie: f.cookie, body: string(data),
			headers: map[string]string{csrfHeader: f.csrf, "If-Match": `"` + absentETag + `"`}})
		var fix permissionFix
		var doc fileDoc
		json.Unmarshal(w.Body.Bytes(), &fix)
		json.Unmarshal(w.Body.Bytes(), &doc)
		return w.Code, fix, doc.Compose
	}
	chmod := func(paths ...string) []string {
		return []string{shlex.Join(append([]string{"sudo", "chmod", "go-w", "--"}, paths...))}
	}

	// The directory fails first; the Compose file is listed with it.
	os.Chmod(dir, 0o775)
	os.Chmod(compose, 0o664)
	if code, fix, _ := get("GET", "/api/manifest?dir=new", nil); code != 400 || fix.ManualReview ||
		!reflect.DeepEqual(fix.FixCommands, chmod(dir, compose)) {
		t.Errorf("directory: %d %+v", code, fix)
	}
	os.Chmod(dir, 0o755)
	if code, _, summary := get("GET", "/api/manifest?dir=new", nil); code != 200 || summary == nil || summary.Error == "" ||
		!reflect.DeepEqual(summary.FixCommands, chmod(compose)) {
		t.Errorf("compose: %d %+v", code, summary)
	}
	body := fileWrite{"version: 1\nservice: new\nschedule: {cron: \"0 3 * * *\"}\nretention: {keep_last: 3}\n"}
	if code, fix, _ := get("PUT", "/api/manifest?dir=new", body); code != 422 || !reflect.DeepEqual(fix.FixCommands, chmod(compose)) {
		t.Errorf("save: %d %+v", code, fix)
	}
	// The manifest's env_file gets chmod 600 when group/others can read it,
	// with the other files of the same error; an unused .env is left alone.
	env, unused := filepath.Join(dir, "app.env"), filepath.Join(dir, ".env")
	for _, path := range []string{env, unused} {
		os.WriteFile(path, []byte("TOKEN=secret\n"), 0o600)
		os.Chmod(path, 0o644)
	}
	os.Chmod(compose, 0o664)
	withEnv := fileWrite{body.Content + "compose: {env_file: app.env}\n"}
	want := append(chmod(compose), shlex.Join([]string{"sudo", "chmod", "600", "--", env}))
	if code, fix, _ := get("PUT", "/api/manifest?dir=new", withEnv); code != 422 || !reflect.DeepEqual(fix.FixCommands, want) {
		t.Errorf("env with compose: %d %+v", code, fix)
	}
	os.Chmod(compose, 0o644)
	if code, fix, _ := get("PUT", "/api/manifest?dir=new", withEnv); code != 422 || !reflect.DeepEqual(fix.FixCommands, want[1:]) {
		t.Errorf("env: %d %+v", code, fix)
	}
	// An env file named only by the error is still covered.
	_, err := security.ValidatePrivateControlFile(unused)
	if fix := servicePermissionFix(err, f.services, dir, ""); !reflect.DeepEqual(fix.FixCommands, []string{shlex.Join([]string{"sudo", "chmod", "600", "--", unused})}) {
		t.Errorf("named by the error: %+v", fix)
	}
	os.Remove(env)
	os.Remove(unused)

	os.Chmod(compose, 0o644)
	if code, fix, _ := get("PUT", "/api/manifest?dir=new", body); code != 200 || fix.FixCommands != nil {
		t.Errorf("fixed: %d %+v", code, fix)
	}

	// Nothing is suggested for a directory above services_root.	// Nothing is suggested for a directory above services_root.
	os.Chmod(f.dir, 0o777)
	_, err = security.ValidateControlDirectory(dir, false)
	if fix := servicePermissionFix(err, f.services, dir, ""); fix.FixCommands != nil || !fix.ManualReview {
		t.Errorf("above: %v %+v", err, fix)
	}
	os.Chmod(f.dir, 0o700)
	if fix := servicePermissionFix(errors.New("other"), f.services, dir, ""); fix.FixCommands != nil || fix.ManualReview {
		t.Errorf("other error: %+v", fix)
	}
	outside := errs.NewRemediableCommand("x", "sudo", "chown", "root", "--", "/etc/x")
	if fix := servicePermissionFix(outside, f.services, "/etc", ""); !reflect.DeepEqual(fix.FixCommands, []string{"sudo chown root -- /etc/x"}) {
		t.Errorf("outside: %+v", fix)
	}
}
