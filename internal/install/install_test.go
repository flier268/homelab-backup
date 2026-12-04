package install

// Tests of Install. Each runs the real
// installer against a sandbox root in a temporary directory, with docker,
// systemctl, apt-get and the release binary faked through the runner seam.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

var repoRoot = func() string {
	abs, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		panic(err)
	}
	return abs
}()

func readRepo(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, rel))
	must(t, err)
	return string(data)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	must(t, err)
	return info.Mode()
}

// host is one sandboxed installation target.
type host struct {
	// taskUnits is what "systemctl list-units homelab-backup-task-*" prints.
	taskUnits string
	t         *testing.T
	root      string
	fake      *runnertest.Fake
	out       *bytes.Buffer
	err       *bytes.Buffer
	// fail, when set, decides the result of a call: a non-nil error makes
	// it fail. Calls it does not fail get the default answers below.
	fail func(argv []string) error
	// observe is called before every faked command.
	observe func(argv []string)
	// images are the helper image tags docker "has".
	images map[string]bool
	// active units for systemctl is-active / is-enabled.
	active, enabled map[string]bool
	idCounter       int
}

func newHost(t *testing.T) *host {
	t.Helper()
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "CONTAINER_HOST", "CONTAINER_CONNECTION"} {
		t.Setenv(key, "")
	}
	h := &host{t: t, root: t.TempDir(), images: map[string]bool{}, active: map[string]bool{}, enabled: map[string]bool{}}
	for _, dir := range []string{"usr/local/sbin", "etc/systemd/system", "run"} {
		must(t, os.MkdirAll(filepath.Join(h.root, dir), 0o755))
	}
	self := filepath.Join(t.TempDir(), "backupctl-linux-amd64")
	must(t, os.WriteFile(self, []byte("backupctl binary"), 0o755))
	saved := []any{root, rootUID, rootGID, selfExecutable}
	root, rootUID, rootGID, selfExecutable = h.root, os.Geteuid(), os.Getegid(), self
	t.Cleanup(func() {
		root, rootUID, rootGID, selfExecutable = saved[0].(string), saved[1].(int), saved[2].(int), saved[3].(string)
	})
	h.out, h.err = &bytes.Buffer{}, &bytes.Buffer{}
	t.Cleanup(stdio.Swap(h.out, h.err))
	h.fake = runnertest.Install(t, &run)
	h.fake.Handler = h.handle
	return h
}

func (h *host) path(rel string) string { return filepath.Join(h.root, rel) }

func (h *host) handle(argv []string, opts runner.Options) (runner.Result, error) {
	if h.observe != nil {
		h.observe(argv)
	}
	if h.fail != nil {
		if err := h.fail(argv); err != nil {
			return runner.Result{}, err
		}
	}
	cmd := strings.Join(argv, " ")
	switch {
	case strings.HasSuffix(argv[0], "/backupctl") && len(argv) == 2 && argv[1] == "--version":
		return runner.Result{Stdout: "backupctl " + version.Version + "\n"}, nil
	case cmd == "docker info --format {{json .}}":
		return runner.Result{Stdout: `{"SecurityOptions":[]}`}, nil
	case strings.HasPrefix(cmd, "docker context inspect "):
		return runner.Result{Stdout: `"unix:///var/run/docker.sock"`}, nil
	case strings.HasPrefix(cmd, "docker build -t "):
		h.images[argv[3]] = true
	case strings.HasPrefix(cmd, "docker image inspect --format {{.Id}} "):
		h.idCounter++
		return runner.Result{Stdout: fmt.Sprintf("sha256:%064x\n", h.idCounter)}, nil
	case strings.HasPrefix(cmd, "docker image ls --quiet --no-trunc "):
		if h.images[argv[5]] {
			return runner.Result{Stdout: "sha256:" + strings.Repeat("f", 64) + "\n"}, nil
		}
	case strings.HasPrefix(cmd, "docker image rm "):
		if !h.images[argv[3]] {
			return runner.Result{ReturnCode: 1}, nil
		}
		delete(h.images, argv[3])
	case strings.HasPrefix(cmd, "systemctl is-active --quiet "):
		if !h.active[argv[3]] {
			return runner.Result{ReturnCode: 3}, nil
		}
	case strings.HasPrefix(cmd, "systemctl is-enabled --quiet "):
		if !h.enabled[argv[3]] {
			return runner.Result{ReturnCode: 1}, nil
		}
	case strings.HasPrefix(cmd, "systemctl disable --now "):
		delete(h.active, argv[3])
		delete(h.enabled, argv[3])
	case strings.HasPrefix(cmd, "systemctl list-units --plain --no-legend --state=active homelab-backup-task-*"):
		return runner.Result{Stdout: h.taskUnits}, nil
	case strings.HasPrefix(cmd, "systemctl stop "):
		delete(h.active, argv[2])
	}
	return runner.Result{}, nil
}

// commandError is what runner.Run returns for a failed command.
func commandError(argv []string) error {
	return &runner.CommandError{Cmd: argv, ReturnCode: 1}
}

func (h *host) install() error {
	h.t.Helper()
	return Install()
}

func TestInstallDefersHelperWhenEngineIsUnavailable(t *testing.T) {
	for _, step := range []string{"info", "build"} {
		t.Run(step, func(t *testing.T) {
			h := newHost(t)
			h.fail = func(argv []string) error {
				if argv[0] == "docker" && argv[1] == step {
					if step == "info" {
						return errs.FromOS(&os.PathError{Op: "exec", Path: "docker", Err: os.ErrNotExist})
					}
					return commandError(argv)
				}
				return nil
			}
			release := h.mustInstall()
			if !isRegular(filepath.Join(release, "Dockerfile.volume-rsync")) ||
				readFile(t, filepath.Join(release, "volume-helper-image")) != fmt.Sprintf("{\"tag\":\"%s\"}\n", tagOf(release)) ||
				!strings.Contains(h.err.String(), "first named-volume use") {
				t.Fatalf("missing lazy helper artifacts or warning: %s", h.err.String())
			}
		})
	}
}

func (h *host) mustInstall() string {
	h.t.Helper()
	if err := h.install(); err != nil {
		h.t.Fatalf("install: %v\nstderr: %s", err, h.err.String())
	}
	return h.current()
}

// current returns the resolved release current points to.
func (h *host) current() string {
	h.t.Helper()
	resolved, err := filepath.EvalSymlinks(h.path(currentRoot))
	must(h.t, err)
	return resolved
}

func (h *host) releaseNames() []string {
	h.t.Helper()
	matches, err := filepath.Glob(h.path(releasesRoot + "/release.*"))
	must(h.t, err)
	var names []string
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	sort.Strings(names)
	return names
}

func tagOf(release string) string { return "homelab/volume-rsync:" + filepath.Base(release) }

// libEntries lists the library root, which must hold no temporary files
// after an installation.
func (h *host) libEntries() []string {
	h.t.Helper()
	entries, err := os.ReadDir(h.path(libRoot))
	must(h.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func (h *host) argvs(prefix string) [][]string {
	var out [][]string
	for _, argv := range h.fake.Argvs() {
		if strings.HasPrefix(strings.Join(argv, " "), prefix) {
			out = append(out, argv)
		}
	}
	return out
}

// Install publishes one release with the binary, lease,
// Dockerfile and helper metadata as current, running the
// expected commands in order.
func TestInstallPublishesTheBinaryAsOneRelease(t *testing.T) {
	h := newHost(t)
	release := h.mustInstall()

	if filepath.Dir(release) != h.path(releasesRoot) || !strings.HasPrefix(filepath.Base(release), "release.") {
		t.Fatalf("current -> %s", release)
	}
	if target, _ := os.Readlink(h.path(currentRoot)); target != "releases/"+filepath.Base(release) {
		t.Errorf("current link target = %q, want a relative releases/ link", target)
	}
	if target, _ := os.Readlink(h.path(launcherPath)); target != filepath.Join(h.path(releasesRoot), filepath.Base(release), "backupctl") {
		t.Errorf("launcher -> %q, want the release binary itself (not current)", target)
	}
	if exists(h.path(previousRoot)) {
		t.Error("a first install published previous")
	}
	for name, want := range map[string]struct {
		content string
		mode    os.FileMode
	}{
		"backupctl":               {"backupctl binary", 0o755},
		".lease":                  {"", 0o644},
		"Dockerfile.volume-rsync": {readRepo(t, "Dockerfile.volume-rsync"), 0o644},
	} {
		path := filepath.Join(release, name)
		if got := readFile(t, path); got != want.content {
			t.Errorf("%s = %q", name, got)
		}
		if got := mode(t, path); got != want.mode {
			t.Errorf("%s mode = %v, want %v", name, got, want.mode)
		}
	}
	if got := mode(t, release).Perm(); got != 0o755 {
		t.Errorf("release mode = %v", got)
	}
	var metadata map[string]string
	must(t, json.Unmarshal([]byte(readFile(t, filepath.Join(release, "volume-helper-image"))), &metadata))
	want := map[string]string{"tag": tagOf(release), "image_id": fmt.Sprintf("sha256:%064x", 1)}
	if !reflect.DeepEqual(metadata, want) {
		t.Errorf("volume-helper-image = %v, want %v", metadata, want)
	}
	if !strings.HasSuffix(readFile(t, filepath.Join(release, "volume-helper-image")), "}\n") {
		t.Error("volume-helper-image lacks its trailing newline")
	}
	for _, unit := range UnitNames {
		path := h.path(filepath.Join(unitRoot, unit))
		if readFile(t, path) != readRepo(t, "systemd/"+unit) {
			t.Errorf("%s differs from systemd/%s", path, unit)
		}
		if mode(t, path) != 0o644 {
			t.Errorf("%s mode = %v", unit, mode(t, path))
		}
	}

	dockerfile := filepath.Join(release, "Dockerfile.volume-rsync")
	got := h.fake.Argvs()
	wantPrefix := [][]string{
		{"apt-get", "update"},
		append([]string{"apt-get", "install", "-y"}, Packages...),
	}
	if !reflect.DeepEqual(got[:2], wantPrefix) {
		t.Fatalf("first commands = %q", got[:2])
	}
	// The Dockerfile goes in on stdin with no build context: a snap docker
	// CLI cannot see paths under /usr/local/lib.
	stdin, err := io.ReadAll(h.fake.Calls[4].Opts.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := os.ReadFile(dockerfile); len(want) == 0 || !bytes.Equal(stdin, want) {
		t.Errorf("docker build stdin = %q, want the bundled Dockerfile", stdin)
	}
	wantRest := [][]string{
		{"docker", "info", "--format", "{{json .}}"},
		{"docker", "context", "inspect", "--format", "{{json .Endpoints.docker.Host}}"},
		{"docker", "build", "-t", tagOf(release), "-"},
		{"docker", "image", "inspect", "--format", "{{.Id}}", tagOf(release)},
		{"docker", "run", "--rm", "--network", "none", fmt.Sprintf("sha256:%064x", 1), "rsync", "--version"},
		{filepath.Join(release, "backupctl"), "--version"},
		{"systemctl", "daemon-reload"},
		{"systemctl", "try-restart", WebService},
	}
	if len(got) != 2+len(wantRest) || !reflect.DeepEqual(got[2:], wantRest) {
		t.Errorf("commands = %q\nwant %q", got[2:], wantRest)
	}
	if entries := h.libEntries(); !reflect.DeepEqual(entries, []string{"current", "install.lock", "releases"}) {
		t.Errorf("library root holds %v", entries)
	}
	if !strings.HasPrefix(h.out.String(), "Installed. Timers are not enabled yet.\nWeb UI: sudo backupctl web passwd") {
		t.Errorf("stdout = %q", h.out.String())
	}
	if h.err.String() != "" {
		t.Errorf("stderr = %q", h.err.String())
	}
}

// The APT list includes age and has no Python or minisign.
func TestInstallerInstallsNoPythonRuntime(t *testing.T) {
	joined := " " + strings.Join(Packages, " ") + " "
	for _, want := range []string{" age ", " restic ", " rsync ", " util-linux "} {
		if !strings.Contains(joined, want) {
			t.Errorf("Packages lacks%s", want)
		}
	}
	for _, unwanted := range []string{"python", "minisign", "pip"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("Packages contains %s", unwanted)
		}
	}
}

// Install prepares private config,
// state, runtime and cache directories, a generated Restic password, the
// example config, and existing secrets kept but protected.
func TestInstallPreparesConfigurationAndStateDirectories(t *testing.T) {
	h := newHost(t)
	must(t, os.MkdirAll(h.path("etc/homelab-backup/rclone"), 0o755))
	must(t, os.WriteFile(h.path("etc/homelab-backup/rclone/rclone.conf"), []byte("[remote]\n"), 0o644))
	h.mustInstall()

	for dir, want := range map[string]os.FileMode{
		"etc/homelab-backup":              0o700,
		"etc/homelab-backup/rclone":       0o700,
		"var/lib/homelab-backup/staging":  0o700,
		"var/lib/homelab-backup/restores": 0o700,
		"var/lib/homelab-backup/state":    0o700,
		"run/homelab-backup":              0o700,
		"var/cache/homelab-backup/restic": 0o700,
		"srv/stacks":                      0o755,
		"srv/data":                        0o755,
	} {
		if got := mode(t, h.path(dir)); got != os.ModeDir|want {
			t.Errorf("%s mode = %v, want %v", dir, got, want)
		}
	}
	password := readFile(t, h.path("etc/homelab-backup/restic-password"))
	if len(password) != 65 || !strings.HasSuffix(password, "\n") || strings.Count(password, "\n") != 1 {
		t.Errorf("restic-password = %q, want 64 base64 characters and a newline", password)
	}
	for _, secret := range []string{"etc/homelab-backup/restic-password", "etc/homelab-backup/rclone/rclone.conf", "etc/homelab-backup/config.yaml"} {
		if got := mode(t, h.path(secret)); got != 0o600 {
			t.Errorf("%s mode = %v", secret, got)
		}
	}
	if readFile(t, h.path("etc/homelab-backup/config.yaml")) != readRepo(t, "config.yaml.example") {
		t.Error("config.yaml is not the example")
	}

	// A second install keeps the existing secrets and config.
	must(t, os.WriteFile(h.path("etc/homelab-backup/config.yaml"), []byte("edited\n"), 0o644))
	h.mustInstall()
	if readFile(t, h.path("etc/homelab-backup/restic-password")) != password {
		t.Error("the Restic password was replaced")
	}
	if readFile(t, h.path("etc/homelab-backup/config.yaml")) != "edited\n" {
		t.Error("an existing config.yaml was replaced")
	}
	if readFile(t, h.path("etc/homelab-backup/rclone/rclone.conf")) != "[remote]\n" {
		t.Error("rclone.conf changed")
	}
}

// Publication is ordered: while the helper is built
// and tested and the release binary checked, nothing shared points at the
// new release; units are reloaded before the launcher and current switch.
func TestInstallPublishesNothingBeforeTheReleaseIsReady(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	firstLauncher, _ := os.Readlink(h.path(launcherPath))
	h.fake.Calls = nil
	unit := h.path(filepath.Join(unitRoot, "homelab-backup.service"))
	must(t, os.WriteFile(unit, []byte("old unit\n"), 0o644))

	h.observe = func(argv []string) {
		cmd := strings.Join(argv, " ")
		launcher, _ := os.Readlink(h.path(launcherPath))
		currentNow := h.current()
		switch {
		case strings.HasPrefix(cmd, "docker run "), strings.HasSuffix(argv[0], "/backupctl"):
			if launcher != firstLauncher || currentNow != first {
				t.Errorf("%s: launcher or current already switched", cmd)
			}
			if readFile(t, unit) != "old unit\n" {
				t.Errorf("%s: units already replaced", cmd)
			}
			if strings.HasSuffix(argv[0], "/backupctl") && !isRegular(filepath.Join(filepath.Dir(argv[0]), "volume-helper-image")) {
				t.Error("release binary checked before its helper metadata exists")
			}
		case cmd == "systemctl daemon-reload":
			if readFile(t, unit) == "old unit\n" {
				t.Error("daemon-reload before the units were replaced")
			}
			if launcher != firstLauncher || currentNow != first {
				t.Error("launcher or current switched before daemon-reload")
			}
		}
	}
	second := h.mustInstall()
	if second == first {
		t.Fatal("no new release")
	}
	if target, _ := os.Readlink(h.path(previousRoot)); target != "releases/"+filepath.Base(first) {
		t.Errorf("previous -> %q, want the first release", target)
	}
}

// A release binary that does not report this version is never
// published, and the new release and its helper image are discarded.
func TestReleaseBinaryVersionMismatchPublishesNothing(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	firstLauncher, _ := os.Readlink(h.path(launcherPath))
	var newTag string
	h.fail = func(argv []string) error {
		if strings.HasSuffix(argv[0], "/backupctl") {
			newTag = tagOf(filepath.Dir(argv[0]))
			return commandError(argv)
		}
		return nil
	}
	err := h.install()
	if err == nil || !strings.Contains(err.Error(), "the release binary does not run from") {
		t.Fatalf("install = %v", err)
	}
	if h.current() != first {
		t.Error("current switched")
	}
	if launcher, _ := os.Readlink(h.path(launcherPath)); launcher != firstLauncher {
		t.Error("launcher switched")
	}
	if names := h.releaseNames(); !reflect.DeepEqual(names, []string{filepath.Base(first)}) {
		t.Errorf("releases = %v", names)
	}
	if h.images[newTag] {
		t.Errorf("helper image %s of the discarded release was kept", newTag)
	}
	if !h.images[tagOf(first)] {
		t.Error("the current release's helper image was removed")
	}
	if entries := h.libEntries(); !reflect.DeepEqual(entries, []string{"current", "install.lock", "releases"}) {
		t.Errorf("library root holds %v", entries)
	}
}

// When a step after the units were published fails, the units, launcher and
// previous link are put back, daemon-reload runs again, and the release
// and its helper image are discarded.
func TestFailureAfterUnitPublicationRollsBackSharedAssets(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	second := h.mustInstall()
	launcherBefore, _ := os.Readlink(h.path(launcherPath))
	previousBefore, _ := os.Readlink(h.path(previousRoot))
	unit := h.path(filepath.Join(unitRoot, "homelab-backup.timer"))
	must(t, os.WriteFile(unit, []byte("customised\n"), 0o640))
	must(t, os.Chmod(unit, 0o640))
	extra := h.path(filepath.Join(unitRoot, "homelab-backup-status.timer"))
	must(t, os.Remove(extra))
	reloads := 0
	h.fail = func(argv []string) error {
		if strings.Join(argv, " ") == "systemctl daemon-reload" {
			reloads++
			if reloads == 1 {
				return commandError(argv)
			}
		}
		return nil
	}
	if err := h.install(); err == nil {
		t.Fatal("install succeeded")
	}
	if reloads != 2 {
		t.Errorf("daemon-reload ran %d times, want 2 (publish and rollback)", reloads)
	}
	if readFile(t, unit) != "customised\n" || mode(t, unit) != 0o640 {
		t.Error("the replaced unit was not restored")
	}
	if exists(extra) {
		t.Error("a newly published unit was not removed")
	}
	if h.current() != second {
		t.Error("current changed")
	}
	if l, _ := os.Readlink(h.path(launcherPath)); l != launcherBefore {
		t.Error("launcher changed")
	}
	if p, _ := os.Readlink(h.path(previousRoot)); p != previousBefore || p != "releases/"+filepath.Base(first) {
		t.Errorf("previous = %q", p)
	}
	if names := h.releaseNames(); !reflect.DeepEqual(names, sorted(filepath.Base(first), filepath.Base(second))) {
		t.Errorf("releases = %v", names)
	}
	leftovers, _ := filepath.Glob(h.path(unitRoot + "/*.next.*"))
	if len(leftovers) != 0 {
		t.Errorf("temporary units left: %v", leftovers)
	}
	if entries := h.libEntries(); !reflect.DeepEqual(entries, []string{"current", "install.lock", "previous", "releases"}) {
		t.Errorf("library root holds %v", entries)
	}
	if len(h.images) != 2 {
		t.Errorf("helper images = %v, want the two installed releases'", h.images)
	}
}

func sorted(s ...string) []string {
	sort.Strings(s)
	return s
}

// Only the current and previous releases are kept: the third
// install removes the first release and its helper image.
func TestInstallerKeepsOnlyCurrentAndPreviousReleases(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	second := h.mustInstall()
	third := h.mustInstall()
	if names := h.releaseNames(); !reflect.DeepEqual(names, sorted(filepath.Base(second), filepath.Base(third))) {
		t.Errorf("releases = %v", names)
	}
	if h.images[tagOf(first)] || !h.images[tagOf(second)] || !h.images[tagOf(third)] {
		t.Errorf("helper images = %v", h.images)
	}
	if p, _ := os.Readlink(h.path(previousRoot)); p != "releases/"+filepath.Base(second) {
		t.Errorf("previous = %q", p)
	}
}

// A release with an active lease is not pruned.
func TestInstallerDoesNotPruneAReleaseWithAnActiveLease(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	h.mustInstall()
	holder, err := os.Open(filepath.Join(first, ".lease"))
	must(t, err)
	defer holder.Close()
	must(t, unix.Flock(int(holder.Fd()), unix.LOCK_SH))
	h.mustInstall()
	if !isRealDir(first) || !h.images[tagOf(first)] {
		t.Error("a leased release or its helper image was pruned")
	}
	if !strings.Contains(h.err.String(), "WARNING: active process still uses release; retaining it: "+first) {
		t.Errorf("stderr = %q", h.err.String())
	}
	// Once the lease is released, the next install prunes it.
	holder.Close()
	h.mustInstall()
	if exists(first) {
		t.Error("the released release was not pruned")
	}
}

// When the obsolete helper image cannot be inspected or removed, the release
// (with its metadata) stays for a later retry.
func TestInstallerRetainsHelperMetadataWhenImagePruningFails(t *testing.T) {
	for _, step := range []string{"docker image ls", "docker image rm"} {
		t.Run(step, func(t *testing.T) {
			h := newHost(t)
			first := h.mustInstall()
			h.mustInstall()
			previous := h.fake.Handler
			h.fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
				if strings.HasPrefix(strings.Join(argv, " "), step+" ") && argv[len(argv)-1] == tagOf(first) {
					if step == "docker image ls" {
						return runner.Result{}, commandError(argv)
					}
					return runner.Result{ReturnCode: 1}, nil
				}
				return previous(argv, opts)
			}
			h.mustInstall()
			if !isRegular(filepath.Join(first, "volume-helper-image")) {
				t.Error("the release and its helper metadata were removed")
			}
			if !strings.Contains(h.err.String(), "retaining release metadata for retry: "+tagOf(first)) {
				t.Errorf("stderr = %q", h.err.String())
			}
		})
	}
}

// Prune keeps releases whose lease or metadata is unsafe for inspection.
func TestInstallerRetainsReleasesWithUnsafeLeaseOrMetadata(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	h.mustInstall()
	bad := filepath.Join(h.path(releasesRoot), "release.bad")
	must(t, os.Mkdir(bad, 0o755))
	must(t, os.WriteFile(filepath.Join(bad, ".lease"), nil, 0o644))
	must(t, os.WriteFile(filepath.Join(bad, "volume-helper-image"), []byte(`{"tag":"evil/image:1"}`), 0o644))
	must(t, os.Remove(filepath.Join(first, ".lease")))
	must(t, os.Symlink("/dev/null", filepath.Join(first, ".lease")))
	h.mustInstall()
	if !exists(bad) || !exists(first) {
		t.Error("an unsafe release was pruned")
	}
	for _, want := range []string{
		"WARNING: release lease is missing or unsafe; retaining release: " + first,
		"WARNING: invalid obsolete helper image metadata; retaining release for inspection: " + bad,
	} {
		if !strings.Contains(h.err.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, h.err.String())
		}
	}
}

// A concurrent installer is refused before anything changes.
func TestInstallLockRefusesAConcurrentInstaller(t *testing.T) {
	h := newHost(t)
	must(t, os.MkdirAll(h.path(libRoot), 0o755))
	holder, err := os.OpenFile(h.path(installLock), os.O_WRONLY|os.O_CREATE, 0o644)
	must(t, err)
	defer holder.Close()
	must(t, unix.Flock(int(holder.Fd()), unix.LOCK_EX))
	err = h.install()
	if err == nil || err.Error() != "ERROR: another homelab-backup installation is already running." {
		t.Fatalf("install = %v", err)
	}
	if exists(h.path(releasesRoot+"/release.")) || len(h.releaseNames()) != 0 {
		t.Error("a release was created")
	}
}

func TestCurrentMustBeASymlinkIntoTheReleaseStore(t *testing.T) {
	for name, setup := range map[string]func(h *host){
		"directory": func(h *host) { must(t, os.Mkdir(h.path(currentRoot), 0o755)) },
		"outside": func(h *host) {
			must(t, os.Mkdir(h.path("elsewhere"), 0o755))
			must(t, os.Symlink(h.path("elsewhere"), h.path(currentRoot)))
		},
		"dangling": func(h *host) { must(t, os.Symlink("releases/release.gone", h.path(currentRoot))) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			must(t, os.MkdirAll(h.path(releasesRoot), 0o755))
			setup(h)
			err := h.install()
			if err == nil || !strings.Contains(err.Error(), "current release") {
				t.Fatalf("install = %v", err)
			}
			if len(h.releaseNames()) != 0 {
				t.Error("a release was created")
			}
		})
	}
}

// The offline guide is gone: the web UI is part of the binary.
func TestInstallWritesNoGuide(t *testing.T) {
	h := newHost(t)
	release := h.mustInstall()
	if exists(filepath.Join(release, "GUIDE.html")) {
		t.Error("GUIDE.html installed")
	}
}

// An interrupt during the helper build rolls back like any failure.
func TestInterruptDuringHelperBuildDiscardsTheRelease(t *testing.T) {
	h := newHost(t)
	first := h.mustInstall()
	h.fail = func(argv []string) error {
		if argv[0] == "docker" && argv[1] == "build" {
			errs.Interrupt()
			return errs.TakeInterrupt()
		}
		return nil
	}
	err := h.install()
	if !errs.Is(err, errs.UserInterrupt) {
		t.Fatalf("install = %v", err)
	}
	if h.current() != first || len(h.releaseNames()) != 1 {
		t.Error("the interrupted release was not discarded")
	}
}

// The helper metadata parser reads every format any release wrote (Install
// and Uninstall share it).
func TestHelperMetadataParserReadsEveryWrittenFormat(t *testing.T) {
	const tag = "homelab/volume-rsync:release.AbC123"
	samples := []struct {
		raw  string
		want string // "" means the parser must fail
	}{
		{`{"tag":"` + tag + `","image_id":"sha256:` + strings.Repeat("a", 64) + "\"}\n", tag},
		{`{"tag": "` + tag + `", "image_id": "sha256:` + strings.Repeat("b", 64) + "\"}\n", tag},
		{`{"image_id": "sha256:` + strings.Repeat("c", 64) + `", "tag": "` + tag + `"}`, tag},
		{tag + "\n", tag},
		{"{\"tag\": 1}\n", ""},
		{"{\"image_id\": \"x\"}\n", ""},
	}
	for _, sample := range samples {
		path := filepath.Join(t.TempDir(), "volume-helper-image")
		must(t, os.WriteFile(path, []byte(sample.raw), 0o644))
		got, err := helperTagFromMetadata(path)
		if sample.want == "" {
			if err == nil {
				t.Errorf("accepted %q as %q", sample.raw, got)
			}
			continue
		}
		if err != nil || got != sample.want {
			t.Errorf("parsed %q as %q, %v", sample.raw, got, err)
		}
	}
}

// Install and Uninstall ship every unit: the unit lists name
// every file of systemd/, the timers, and the check service; and each
// embedded file is the repository's.
func TestInstallerAndUninstallerShipEveryUnit(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot, "systemd"))
	must(t, err)
	var shipped, timers []string
	for _, e := range entries {
		shipped = append(shipped, e.Name())
		if strings.HasSuffix(e.Name(), ".timer") {
			timers = append(timers, e.Name())
		}
	}
	if got := sorted(UnitNames...); !reflect.DeepEqual(got, sorted(shipped...)) {
		t.Errorf("UnitNames = %v, want %v", got, shipped)
	}
	if got := sorted(TimerNames...); !reflect.DeepEqual(got, sorted(timers...)) {
		t.Errorf("TimerNames = %v, want %v", got, timers)
	}
	found := false
	for _, s := range ServiceNames {
		found = found || s == "homelab-backup-check.service"
	}
	if !found {
		t.Error("ServiceNames lacks homelab-backup-check.service")
	}
	for _, name := range append(shipped, "Dockerfile.volume-rsync", "config.yaml.example") {
		rel := name
		if !strings.Contains(name, ".volume-rsync") && !strings.HasSuffix(name, ".example") {
			rel = "systemd/" + name
		}
		data, err := asset(rel)
		if err != nil || string(data) != readRepo(t, rel) {
			t.Errorf("embedded %s differs from the repository: %v", rel, err)
		}
	}
}
