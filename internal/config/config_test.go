package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/flier268/homelab-backup/internal/types"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// skipFixtures lists fixture cases whose outcome depends on a YAML 1.1
// number form that Go's library resolves differently from earlier
// releases' YAML library (the difference is left to the library): 0o1 is an
// integer here and was a string before. Nothing else is skipped.
var skipFixtures = map[string]string{
	"version-0o1": "Go library reads 0o1 as a YAML 1.2 octal integer; earlier releases read a string",
}

// capture swaps stdio and returns the stderr buffer.
func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &errOut
}

// useConfig points CFG at a fresh path and resets the once-per-process flag.
func useConfig(t *testing.T) string {
	t.Helper()
	old, oldLoad := CFG, loadYAML
	CFG = filepath.Join(t.TempDir(), "config.yaml")
	trustedRootsWarningShown = false
	t.Setenv("HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE", "")
	t.Cleanup(func() { CFG, loadYAML = old, oldLoad })
	return CFG
}

func baseData(root string) map[string]any {
	return map[string]any{
		"version": 1, "host_id": "host", "repository": "repo",
		"password_file": root + "/password", "rclone_config": root + "/rclone.conf",
		"cache_root": root + "/cache", "volume_helper_image": "helper",
		"state_root": root + "/state", "lock_file": root + "/lock",
		"services_root": root + "/services", "staging_root": root + "/staging",
		"restore_root": root + "/restore",
	}
}

func with(base map[string]any, over map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func mockLoad(data map[string]any) {
	loadYAML = func(string, bool) (any, error) { return data, nil }
}

func wantDie(t *testing.T, err error) {
	t.Helper()
	if !errs.Is(err, errs.ExitRequest) {
		t.Fatalf("want SystemExit, got %v", err)
	}
}

// fixture types, see parity/fixtures/generate.py.
type fixtureCase struct {
	ID       string `json:"id"`
	Function string `json:"function"`
	Input    struct {
		Text      *string           `json:"text"`
		FileMode  string            `json:"file_mode"`
		FileOwner string            `json:"file_owner"`
		DirMode   string            `json:"dir_mode"`
		Symlink   bool              `json:"symlink"`
		Env       map[string]string `json:"env"`
	} `json:"input"`
	Expected struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Stderr []string        `json:"stderr"`
	} `json:"expected"`
}

func decodeTagged(raw json.RawMessage) any {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		panic(err)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return int(n)
			}
			f, _ := x.Float64()
			return f
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			if f, ok := x["$float"].(string); ok && len(x) == 1 {
				n, _ := strconv.ParseFloat(f, 64)
				return n
			}
			for k := range x {
				x[k] = walk(x[k])
			}
		}
		return v
	}
	return walk(v)
}

func prefixes(lines []string) []string {
	var out []string
	for _, l := range lines {
		for _, p := range []string{"WARNING", "ERROR"} {
			if strings.HasPrefix(l, p+": ") {
				out = append(out, p)
			}
		}
	}
	return out
}

func TestConfigFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../parity/fixtures/config.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []fixtureCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	counts := map[string][2]int{}
	for _, c := range doc.Cases {
		c := c
		t.Run(c.ID, func(t *testing.T) {
			name := c.Function[strings.LastIndex(c.Function, ".")+1:]
			tally := counts[name]
			tally[1]++
			defer func() {
				if !t.Failed() && !t.Skipped() {
					tally[0]++
				}
				counts[name] = tally
			}()
			if why, ok := skipFixtures[c.ID]; ok {
				t.Skip(why)
			}
			if c.Input.FileOwner != "" && c.Input.FileOwner != "0:0" && os.Geteuid() != 0 {
				t.Skip("requires root to chown the fixture file")
			}
			errOut := capture(t)
			path := useConfig(t)
			for k, v := range c.Input.Env {
				t.Setenv(k, v)
			}
			dir := filepath.Dir(path)
			if c.Input.Text != nil {
				target := path
				if c.Input.Symlink {
					target = filepath.Join(dir, "target.yaml")
				}
				mode := os.FileMode(0o600)
				if c.Input.FileMode != "" {
					n, _ := strconv.ParseUint(c.Input.FileMode, 8, 32)
					mode = os.FileMode(n)
				}
				if err := os.WriteFile(target, []byte(*c.Input.Text), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(target, mode); err != nil {
					t.Fatal(err)
				}
				if c.Input.FileOwner != "" && os.Geteuid() == 0 {
					// Only root can give the fixture file another owner; as
					// non-root these cases are skipped above.
					owner, group, _ := strings.Cut(c.Input.FileOwner, ":")
					uid, uidErr := strconv.Atoi(owner)
					gid, gidErr := strconv.Atoi(group)
					if uidErr != nil || gidErr != nil {
						t.Fatalf("bad file_owner %q", c.Input.FileOwner)
					}
					if err := os.Chown(target, uid, gid); err != nil {
						t.Fatal(err)
					}
				}
				if c.Input.Symlink {
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.Input.DirMode != "" {
				n, _ := strconv.ParseUint(c.Input.DirMode, 8, 32)
				mode := os.FileMode(n & 0o777)
				if n&0o1000 != 0 {
					mode |= os.ModeSticky
				}
				if err := os.Chmod(dir, mode); err != nil {
					t.Fatal(err)
				}
			}

			var got any
			if strings.HasSuffix(c.Function, "config_lock_file") {
				got, err = LockFile()
			} else {
				got, err = Cfg()
			}
			if c.Expected.OK != (err == nil) {
				t.Fatalf("accept=%v, want %v (err %v)", err == nil, c.Expected.OK, err)
			}
			wantLines := prefixes(c.Expected.Stderr)
			if gotLines := prefixes(strings.Split(strings.TrimSpace(errOut.String()), "\n")); !reflect.DeepEqual(gotLines, wantLines) {
				t.Errorf("stderr prefixes %v, want %v", gotLines, wantLines)
			}
			if err != nil {
				return
			}
			var want any = decodeTagged(c.Expected.Result)
			if c, ok := got.(types.GlobalConfig); ok {
				got = map[string]any(c)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("result %v, want %v", got, want)
			}
		})
	}
	t.Cleanup(func() {
		for name, n := range counts {
			t.Logf("fixtures %s: %d/%d passed", name, n[0], n[1])
		}
	})
}

// Global configuration validation.

func TestSecureConfigReadErrorIncludesSuggestedFix(t *testing.T) {
	errOut := capture(t)
	useConfig(t)
	loadYAML = func(string, bool) (any, error) {
		return nil, errs.NewRemediableCommand("control file is group/world writable",
			"sudo", "chmod", "go-w", "--", "/etc/homelab-backup/config.yaml")
	}
	_, err := Cfg()
	wantDie(t, err)
	if !strings.Contains(errOut.String(), "suggested fix: sudo chmod go-w -- /etc/homelab-backup/config.yaml") {
		t.Errorf("stderr: %q", errOut.String())
	}
}

func TestGlobalVersionMustBeOne(t *testing.T) {
	for _, version := range []any{nil, 2, true} {
		capture(t)
		root := useConfig(t)
		mockLoad(with(baseData(filepath.Dir(root)), map[string]any{"version": version}))
		_, err := Cfg()
		wantDie(t, err)
	}
}

func TestGlobalConfigSymlinkAndWritableAreRejected(t *testing.T) {
	for _, name := range []string{"symlink", "group-writable", "lock-symlink"} {
		capture(t)
		path := useConfig(t)
		target := path
		if name != "group-writable" {
			target = filepath.Join(filepath.Dir(path), "target.yaml")
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(target, []byte("version: 1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if name == "group-writable" {
			if err := os.Chmod(target, 0o660); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		if name == "lock-symlink" {
			_, err = LockFile()
		} else {
			_, err = Cfg()
		}
		wantDie(t, err)
	}
}

func TestReleaseHelperImageOverridesPersistentConfig(t *testing.T) {
	capture(t)
	path := useConfig(t)
	t.Setenv("HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE", "homelab/volume-rsync:release.test")
	mockLoad(baseData(filepath.Dir(path)))
	c, err := Cfg()
	if err != nil || c["volume_helper_image"] != "homelab/volume-rsync:release.test" {
		t.Fatalf("%v %v", c["volume_helper_image"], err)
	}
}

func TestTrustedDataRootsIsIgnoredWithOneDeprecationWarning(t *testing.T) {
	errOut := capture(t)
	path := useConfig(t)
	data := with(baseData(filepath.Dir(path)), map[string]any{"trusted_data_roots": []any{"relative"}})
	mockLoad(data)
	c, err := Cfg()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c["trusted_data_roots"]; ok {
		t.Error("trusted_data_roots kept")
	}
	data["trusted_data_roots"] = []any{"relative"}
	if _, err := Cfg(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(errOut.String(), "deprecated and ignored"); n != 1 {
		t.Errorf("warning printed %d times: %q", n, errOut.String())
	}
}

func TestOptionalSectionsMustBeMappingsWithKnownFields(t *testing.T) {
	for _, over := range []map[string]any{
		{"rclone": []any{"not-a-mapping"}},
		{"check": "not-a-mapping"},
		{"rclone": map[string]any{"unknown": "value"}},
		{"check": map[string]any{"unknown": "value"}},
		{"rclone": map[string]any{"bwlimit": 10}},
		{"check": map[string]any{"read_data_subset": 5}},
		{"unexpected": true},
	} {
		capture(t)
		path := useConfig(t)
		mockLoad(with(baseData(filepath.Dir(path)), over))
		_, err := Cfg()
		wantDie(t, err)
	}
}

func TestOptionalSectionErrorsPrecedeRootSeparationErrors(t *testing.T) {
	errOut := capture(t)
	path := useConfig(t)
	data := baseData(filepath.Dir(path))
	data["rclone"] = []any{}
	data["staging_root"] = data["restore_root"]
	mockLoad(data)
	_, err := Cfg()
	wantDie(t, err)
	if got := errOut.String(); !strings.HasPrefix(got, "ERROR: ") || !strings.Contains(got, "rclone must be a mapping") || strings.Contains(got, "overlap") {
		t.Errorf("stderr: %q", got)
	}
}

func TestPrimaryRootsMustBePairwiseSeparate(t *testing.T) {
	names := []string{"services_root", "staging_root", "restore_root"}
	for i, left := range names {
		for _, right := range names[i+1:] {
			for _, relation := range []string{"equal", "left-parent", "right-parent"} {
				capture(t)
				path := useConfig(t)
				root := filepath.Dir(path)
				data := baseData(root)
				shared := root + "/" + left + "-" + right
				switch relation {
				case "equal":
					data[left], data[right] = shared, shared
				case "left-parent":
					data[left], data[right] = shared, shared+"/child"
				default:
					data[left], data[right] = shared+"/child", shared
				}
				mockLoad(data)
				_, err := Cfg()
				if !errs.Is(err, errs.ExitRequest) {
					t.Errorf("%s %s %s accepted", left, right, relation)
				}
			}
		}
	}
}

func TestDestructiveRootsMustNotOverlapControlPaths(t *testing.T) {
	for _, destructive := range []string{"staging_root", "restore_root"} {
		for _, protected := range []string{"password_file", "rclone_config", "cache_root", "state_root", "lock_file"} {
			for _, relation := range []string{"equal", "control-inside", "root-inside"} {
				capture(t)
				path := useConfig(t)
				root := filepath.Dir(path)
				data := baseData(root)
				shared := root + "/" + destructive + "-" + protected
				switch relation {
				case "equal":
					data[destructive], data[protected] = shared, shared
				case "control-inside":
					data[destructive], data[protected] = shared, shared+"/control"
				default:
					data[destructive], data[protected] = shared+"/work", shared
				}
				mockLoad(data)
				_, err := Cfg()
				if !errs.Is(err, errs.ExitRequest) {
					t.Errorf("%s %s %s accepted", destructive, protected, relation)
				}
			}
		}
	}
}

func TestOptionalPathsAndLocalRepository(t *testing.T) {
	for name, over := range map[string]map[string]any{
		"relative rclone_config":       {"rclone_config": "rclone.conf"},
		"empty repository_env_file":    {"repository_env_file": ""},
		"numeric repository_env_file":  {"repository_env_file": 1},
		"env file inside restore_root": {"repository_env_file": "RESTORE/repository.env"},
		"repository inside staging":    {"repository": "STAGING/restic"},
		"local: repository in restore": {"repository": "local:RESTORE/restic"},
		"restore_root inside repo":     {"repository": "ROOT"},
	} {
		capture(t)
		path := useConfig(t)
		root := filepath.Dir(path)
		data := baseData(root)
		for k, v := range over {
			if s, ok := v.(string); ok {
				s = strings.ReplaceAll(s, "RESTORE", data["restore_root"].(string))
				s = strings.ReplaceAll(s, "STAGING", data["staging_root"].(string))
				v = strings.ReplaceAll(s, "ROOT", root)
			}
			data[k] = v
		}
		mockLoad(data)
		if _, err := Cfg(); !errs.Is(err, errs.ExitRequest) {
			t.Errorf("%s accepted", name)
		}
	}
	for _, repository := range []string{"/mnt/backup/restic", "sftp:user@host:/srv/restic", "s3:s3.amazonaws.com/bucket"} {
		capture(t)
		path := useConfig(t)
		data := with(baseData(filepath.Dir(path)), map[string]any{"repository": repository, "rclone_config": nil,
			"repository_env_file": "/etc/homelab-backup/repository.env"})
		mockLoad(data)
		if _, err := Cfg(); err != nil {
			t.Errorf("%s: %v", repository, err)
		}
	}
}

func TestDockerCommandValidation(t *testing.T) {
	const base = "version: 1\nhost_id: h\nrepository: repo\n"
	for _, value := range []string{"podman", "/snap/bin/docker"} {
		c, _, err := Parse([]byte(base+"docker_command: "+value+"\n"), "candidate.yaml")
		if err != nil || c["docker_command"] != value {
			t.Fatalf("docker_command %q: config %v, error %v", value, c, err)
		}
	}
	for _, value := range []string{`""`, `null`, `42`, `./docker`, `bin/docker`, `"podman --remote"`, `"/opt/docker cli"`} {
		_, _, err := Parse([]byte(base+"docker_command: "+value+"\n"), "candidate.yaml")
		if err == nil || !strings.Contains(err.Error(), "docker_command") {
			t.Errorf("docker_command %s: error %v", value, err)
		}
	}
}

func TestMinimalConfigGetsDefaults(t *testing.T) {
	capture(t)
	useConfig(t)
	mockLoad(map[string]any{"version": 1, "host_id": "h", "repository": "/mnt/backup/restic"})
	c, err := Cfg()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range Defaults {
		if c[d.Key] != d.Value {
			t.Errorf("%s = %v, want %s", d.Key, c[d.Key], d.Value)
		}
	}
	if _, ok := c["rclone_config"]; ok {
		t.Error("rclone_config defaulted")
	}
}

func TestParseValidatesWithoutPrintingOrReadingTheFile(t *testing.T) {
	errOut := capture(t)
	useConfig(t)
	c, warnings, err := Parse([]byte("version: 1\nhost_id: h\nrepository: /mnt/r\ntrusted_data_roots: [/x]\n"), "candidate.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c["lock_file"] != "/run/homelab-backup/backupctl.lock" || len(warnings) != 1 ||
		!strings.HasPrefix(warnings[0], "candidate.yaml: trusted_data_roots is deprecated") {
		t.Fatalf("config %v, warnings %q", c, warnings)
	}
	for text, want := range map[string]string{
		"version: 1\nhost_id: h\n":                            "candidate.yaml: repository must be a non-empty string",
		"version: 1\nhost_id: h\nrepository: r\nbogus: 1\n":   "candidate.yaml: unsupported fields: [bogus]",
		"version: 1\nhost_id: h\nrepository: r\nrclone: []\n": "candidate.yaml: rclone must be a mapping",
		"- a\n- b\n":               "candidate.yaml must contain a YAML mapping",
		"version: 1\nhost_id: [\n": "candidate.yaml: invalid YAML",
		"version: 1\nhost_id: h\nrepository: r\nrestore_root: /var/lib/homelab-backup/staging/x\n": "staging_root must not overlap restore_root",
	} {
		_, _, err := Parse([]byte(text), "candidate.yaml")
		var p *Problem
		if !errors.As(err, &p) || !strings.Contains(p.Message, want) {
			t.Errorf("%q: got %v, want %q", text, err, want)
		}
	}
	if _, _, err := Parse([]byte{0xff}, "candidate.yaml"); err == nil {
		t.Error("invalid UTF-8 accepted")
	}
	if errOut.Len() != 0 {
		t.Fatalf("Parse printed %q", errOut)
	}
}
