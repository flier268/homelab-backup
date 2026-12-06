package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// purgedPaths are removed by "uninstall --purge" only.
var purgedPaths = []string{"/etc/homelab-backup", "/etc/homelab-backup-web", "/var/lib/homelab-backup", "/var/cache/homelab-backup"}

// Uninstall stops and disables the units, refuses while a process uses
// any release, then removes the units, the launcher, the releases and
// their helper images. purge also removes the configuration,
// state and cache. Restic repositories, data below /srv and the APT
// packages are never touched.
func Uninstall(purge bool) error {
	// Serialise with install whenever an installation root exists.
	if isRealDir(at(libRoot)) {
		lock, err := takeInstallLock()
		if err != nil {
			return err
		}
		if lock == nil {
			return fail("another homelab-backup installation or removal is running.")
		}
		defer lock.Close()
	} else if exists(at(libRoot)) {
		return fail("installation root is not a real directory: %s", at(libRoot))
	}

	installed := func(unit string) bool { return exists(filepath.Join(at(unitRoot), unit)) }
	// The web UI service is enabled like a timer, so it is disabled too.
	for _, unit := range append(append([]string{}, TimerNames...), WebService) {
		if !installed(unit) {
			continue
		}
		if err := ignoreFailure("systemctl", "disable", "--now", unit); err != nil {
			return err
		}
		active, err := succeeds("systemctl", "is-active", "--quiet", unit)
		if err != nil {
			return err
		}
		enabled, err := succeeds("systemctl", "is-enabled", "--quiet", unit)
		if err != nil {
			return err
		}
		if active || enabled {
			return fail("could not disable and stop systemd unit: %s", unit)
		}
	}
	for _, unit := range ServiceNames {
		if !installed(unit) {
			continue
		}
		if err := ignoreFailure("systemctl", "stop", unit); err != nil {
			return err
		}
		active, err := succeeds("systemctl", "is-active", "--quiet", unit)
		if err != nil {
			return err
		}
		if active {
			return fail("systemd unit is still active: %s", unit)
		}
	}

	// Refuse to remove releases that a manually started process still uses.
	store := at(releasesRoot)
	var all []string
	if isRealDir(store) {
		var err error
		if all, err = releases(); err != nil {
			return errs.FromOS(err)
		}
		for _, release := range all {
			if !isRealDir(release) || !isRegular(filepath.Join(release, ".lease")) {
				return fail("unsafe installed release; refusing removal: %s", release)
			}
			lease, err := lockExclusive(filepath.Join(release, ".lease"))
			if err != nil {
				return errs.FromOS(err)
			}
			if lease == nil {
				if tasks := runningWebTasks(); len(tasks) > 0 {
					// The web UI is already stopped here; systemctl stop
					// cancels a task cleanly (its KillSignal is SIGINT).
					return fail("web UI tasks are still running; wait for them or cancel them with: systemctl stop %s",
						strings.Join(tasks, " "))
				}
				return fail("an active process still uses release: %s", release)
			}
			defer lease.Close()
		}
	} else if exists(store) {
		return fail("release store is not a real directory: %s", store)
	}

	// Read the installer-owned image tags before deleting their metadata.
	var images []string
	for _, release := range all {
		metadata := filepath.Join(release, "volume-helper-image")
		if !isRegular(metadata) {
			continue
		}
		tag, err := helperTagFromMetadata(metadata)
		if err != nil {
			warn("invalid helper image metadata; image was not removed: %s", metadata)
			continue
		}
		if !helperTagRE.MatchString(tag) {
			warn("unsafe helper image tag; image was not removed: %s", tag)
			continue
		}
		images = append(images, tag)
	}

	if err := os.Remove(at(launcherPath)); err != nil && !os.IsNotExist(err) {
		return errs.FromOS(err)
	}
	for _, unit := range UnitNames {
		if err := os.Remove(filepath.Join(at(unitRoot), unit)); err != nil && !os.IsNotExist(err) {
			return errs.FromOS(err)
		}
	}
	if err := quiet("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := bestEffort(append([]string{"systemctl", "reset-failed"}, UnitNames...)...); err != nil {
		return err
	}
	for _, image := range images {
		removed, err := succeeds(runner.DockerCommand(), "image", "rm", image)
		if err != nil {
			return err
		}
		if !removed {
			warn("helper image is absent or still in use: %s", image)
		}
	}

	if isRealDir(at(libRoot)) {
		if err := os.RemoveAll(at(libRoot)); err != nil {
			return errs.FromOS(err)
		}
	}
	if err := os.RemoveAll(at("/run/homelab-backup")); err != nil {
		return errs.FromOS(err)
	}
	if purge {
		for _, path := range purgedPaths {
			if err := os.RemoveAll(at(path)); err != nil {
				return errs.FromOS(err)
			}
		}
		fmt.Fprintln(stdio.Out, "Uninstalled homelab-backup and purged its local configuration and working data.")
	} else {
		fmt.Fprintln(stdio.Out, "Uninstalled homelab-backup.")
		fmt.Fprintln(stdio.Out, "Preserved /etc/homelab-backup, /etc/homelab-backup-web, /var/lib/homelab-backup, and /var/cache/homelab-backup.")
	}
	fmt.Fprintln(stdio.Out, "System packages, Restic repositories, and data below /srv were not removed.")
	return nil
}

// ignoreFailure is `cmd || true` with the command's output shown: only an
// interrupt is returned.
func ignoreFailure(argv ...string) error {
	err := quiet(argv...)
	if errs.Is(err, errs.UserInterrupt) {
		return err
	}
	return nil
}

// runningWebTasks lists the transient units of web UI tasks that still
// run (they hold the release lease). Best effort: nil on any failure.
func runningWebTasks() []string {
	result, err := run([]string{"systemctl", "list-units", "--plain", "--no-legend", "--state=active", "homelab-backup-task-*"},
		runner.Options{Quiet: true, Capture: true, NoCheck: true})
	if err != nil || result.ReturnCode != 0 {
		return nil
	}
	var names []string
	for _, line := range strings.Split(result.Stdout, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && strings.HasPrefix(fields[0], "homelab-backup-task-") {
			names = append(names, fields[0])
		}
	}
	return names
}
