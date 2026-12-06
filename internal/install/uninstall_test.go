package install

// Tests of Uninstall.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/runner"
)

// installedHost is a sandbox with two installed releases, enabled and
// running timers, and some local state and data.
func installedHost(t *testing.T) (*host, []string) {
	t.Helper()
	h := newHost(t)
	first := h.mustInstall()
	second := h.mustInstall()
	for _, unit := range TimerNames {
		h.active[unit], h.enabled[unit] = true, true
	}
	h.active["homelab-backup.service"] = true
	for _, rel := range []string{"etc/homelab-backup-web/web.yaml", "var/lib/homelab-backup/state/svc.json", "var/cache/homelab-backup/restic/x", "srv/stacks/app/backup.yaml", "srv/data/blob"} {
		must(t, os.MkdirAll(filepath.Dir(h.path(rel)), 0o755))
		must(t, os.WriteFile(h.path(rel), []byte("x"), 0o600))
	}
	h.fake.Calls = nil
	h.out.Reset()
	h.err.Reset()
	return h, []string{first, second}
}

// Uninstall removes the installed assets and preserves data by default.
func TestUninstallerRemovesInstalledAssetsButPreservesDataByDefault(t *testing.T) {
	h, releases := installedHost(t)
	if err := Uninstall(false); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, h.err.String())
	}
	for _, unit := range TimerNames {
		if h.active[unit] || h.enabled[unit] {
			t.Errorf("%s still active or enabled", unit)
		}
	}
	if len(h.argvs("systemctl disable --now ")) != len(TimerNames)+1 {
		t.Errorf("disable calls = %q", h.argvs("systemctl disable --now "))
	}
	if len(h.argvs("systemctl stop ")) != len(ServiceNames) {
		t.Errorf("stop calls = %q", h.argvs("systemctl stop "))
	}
	if !reflect.DeepEqual(h.argvs("systemctl daemon-reload"), [][]string{{"systemctl", "daemon-reload"}}) {
		t.Errorf("daemon-reload calls = %q", h.argvs("systemctl daemon-reload"))
	}
	if !reflect.DeepEqual(h.argvs("systemctl reset-failed"), [][]string{append([]string{"systemctl", "reset-failed"}, UnitNames...)}) {
		t.Errorf("reset-failed = %q", h.argvs("systemctl reset-failed"))
	}
	for _, release := range releases {
		if h.images[tagOf(release)] {
			t.Errorf("helper image of %s kept", release)
		}
	}
	for _, gone := range append([]string{libRoot, launcherPath, "/run/homelab-backup"}, unitPaths()...) {
		if exists(h.path(gone)) {
			t.Errorf("%s was not removed", gone)
		}
	}
	for _, kept := range []string{
		"etc/homelab-backup/config.yaml", "etc/homelab-backup/restic-password",
		"etc/homelab-backup-web/web.yaml",
		"var/lib/homelab-backup/state/svc.json", "var/cache/homelab-backup/restic/x",
		"srv/stacks/app/backup.yaml", "srv/data/blob",
	} {
		if !exists(h.path(kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
	for _, argv := range h.fake.Argvs() {
		if argv[0] == "apt-get" || strings.Contains(strings.Join(argv, " "), "/srv") {
			t.Errorf("unexpected command %q", argv)
		}
	}
	want := "Uninstalled homelab-backup.\n" +
		"Preserved /etc/homelab-backup, /etc/homelab-backup-web, /var/lib/homelab-backup, and /var/cache/homelab-backup.\n" +
		"System packages, Restic repositories, and data below /srv were not removed.\n"
	if h.out.String() != want {
		t.Errorf("stdout = %q", h.out.String())
	}
}

func unitPaths() []string {
	var paths []string
	for _, unit := range UnitNames {
		paths = append(paths, filepath.Join(unitRoot, unit))
	}
	return paths
}

func TestUninstallPurgeRemovesLocalConfigurationButNotSrv(t *testing.T) {
	h, _ := installedHost(t)
	if err := Uninstall(true); err != nil {
		t.Fatalf("uninstall --purge: %v", err)
	}
	for _, gone := range append([]string{libRoot}, purgedPaths...) {
		if exists(h.path(gone)) {
			t.Errorf("%s was not purged", gone)
		}
	}
	for _, kept := range []string{"srv/stacks/app/backup.yaml", "srv/data/blob"} {
		if !exists(h.path(kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
	if !strings.HasPrefix(h.out.String(), "Uninstalled homelab-backup and purged its local configuration and working data.\n") {
		t.Errorf("stdout = %q", h.out.String())
	}
}

// Uninstall refuses to remove an active release: a process
// holding a release lease blocks removal of everything.
func TestUninstallerRefusesToRemoveAnActiveRelease(t *testing.T) {
	h, releases := installedHost(t)
	holder, err := os.Open(filepath.Join(releases[0], ".lease"))
	must(t, err)
	defer holder.Close()
	must(t, unix.Flock(int(holder.Fd()), unix.LOCK_SH))
	err = Uninstall(true)
	if err == nil || err.Error() != "ERROR: an active process still uses release: "+releases[0] {
		t.Fatalf("uninstall = %v", err)
	}
	// A web UI task holds the lease: the refusal names its unit.
	h.taskUnits = "homelab-backup-task-20261203T040417-accd7749.service loaded active running homelab-backup web task\n"
	err = Uninstall(true)
	if err == nil || !strings.Contains(err.Error(), "web UI tasks are still running; wait for them or cancel them with: systemctl stop homelab-backup-task-20261203T040417-accd7749.service") {
		t.Fatalf("uninstall with a task = %v", err)
	}
	h.taskUnits = ""
	for _, kept := range append([]string{launcherPath, currentRoot, "etc/homelab-backup/config.yaml"}, unitPaths()...) {
		if !exists(h.path(kept)) {
			t.Errorf("%s was removed", kept)
		}
	}
	if !h.images[tagOf(releases[0])] {
		t.Error("a helper image was removed")
	}
	// The timers were already stopped and disabled, as the shell
	// uninstaller of 1.1.0 did.
	if h.enabled["homelab-backup.timer"] {
		t.Error("timers were not disabled before the lease check")
	}
	holder.Close()
	if err := Uninstall(false); err != nil {
		t.Fatalf("uninstall after the holder exited: %v", err)
	}
}

func TestUninstallRefusesWhenATimerStaysActive(t *testing.T) {
	h, _ := installedHost(t)
	previous := h.fake.Handler
	h.fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		if strings.Join(argv, " ") == "systemctl is-enabled --quiet homelab-backup-check.timer" {
			return runner.Result{}, nil // still enabled
		}
		return previous(argv, opts)
	}
	err := Uninstall(false)
	if err == nil || err.Error() != "ERROR: could not disable and stop systemd unit: homelab-backup-check.timer" {
		t.Fatalf("uninstall = %v", err)
	}
	if !exists(h.path(launcherPath)) {
		t.Error("launcher removed")
	}
}

func TestUninstallRefusesUnsafeReleaseStore(t *testing.T) {
	h, releases := installedHost(t)
	must(t, os.Remove(filepath.Join(releases[1], ".lease")))
	err := Uninstall(false)
	if err == nil || err.Error() != "ERROR: unsafe installed release; refusing removal: "+releases[1] {
		t.Fatalf("uninstall = %v", err)
	}
	if !exists(h.path(libRoot)) {
		t.Error("library root removed")
	}
}

func TestUninstallSerialisesWithInstall(t *testing.T) {
	h, _ := installedHost(t)
	holder, err := os.OpenFile(h.path(installLock), os.O_WRONLY, 0)
	must(t, err)
	defer holder.Close()
	must(t, unix.Flock(int(holder.Fd()), unix.LOCK_EX))
	err = Uninstall(false)
	if err == nil || err.Error() != "ERROR: another homelab-backup installation or removal is running." {
		t.Fatalf("uninstall = %v", err)
	}
}

func TestUninstallWithoutAnInstallationSucceeds(t *testing.T) {
	h := newHost(t)
	if err := Uninstall(false); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !strings.HasPrefix(h.out.String(), "Uninstalled homelab-backup.\n") {
		t.Errorf("stdout = %q", h.out.String())
	}
}

func TestUninstallRefusesASymlinkedLibraryRoot(t *testing.T) {
	h := newHost(t)
	must(t, os.MkdirAll(h.path("elsewhere"), 0o755))
	must(t, os.MkdirAll(filepath.Dir(h.path(libRoot)), 0o755))
	must(t, os.Symlink(h.path("elsewhere"), h.path(libRoot)))
	err := Uninstall(false)
	if err == nil || !strings.Contains(err.Error(), "installation root is not a real directory") {
		t.Fatalf("uninstall = %v", err)
	}
}
