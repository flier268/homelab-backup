package install

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	homelabbackup "github.com/flier268/homelab-backup"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

// Packages are the APT packages install installs before anything else.
var Packages = []string{
	"rsync", "restic", "rclone", "age", "ca-certificates", "curl", "openssl",
	"btrfs-progs", "util-linux",
}

// guide is the embedded GUIDE.html (nil in builds without it); tests
// replace it.
var guide = homelabbackup.Guide

// GuideEmbedded reports whether this binary carries GUIDE.html.
func GuideEmbedded() bool { return len(guide) > 0 }

// asset returns an embedded repository file.
func asset(name string) ([]byte, error) {
	return homelabbackup.Files.ReadFile(name)
}

// installer is the state of one installation; its fields record
// what has been published so far, which drives the rollback.
type installer struct {
	oldRelease                              string // resolved current release, "" on a first install
	releaseNext                             string // the new release directory, "" once published
	helperImage                             string // its helper image tag, "" once published
	currentNext, previousNext, launcherNext string
	backup                                  string // copies of what publication replaces
	unitNexts                               []string

	currentPublished, previousPublished, launcherPublished, unitsPublished bool
	hadPrevious, hadLauncher                                               bool
}

// Install installs this binary as a new release and makes it current. See the package comment.
func Install() (err error) {
	if err := quiet("apt-get", "update"); err != nil {
		return err
	}
	if err := quiet(append([]string{"apt-get", "install", "-y"}, Packages...)...); err != nil {
		return err
	}
	for _, dir := range []string{libRoot, releasesRoot} {
		if err := os.MkdirAll(at(dir), 0o755); err != nil {
			return errs.FromOS(err)
		}
		if err := os.Chmod(at(dir), 0o755); err != nil {
			return errs.FromOS(err)
		}
	}
	lock, err := takeInstallLock()
	if err != nil {
		return err
	}
	if lock == nil {
		return fail("another homelab-backup installation is already running.")
	}
	defer lock.Close()

	in := &installer{}
	if exists(at(currentRoot)) {
		info, _ := os.Lstat(at(currentRoot))
		if info.Mode()&os.ModeSymlink == 0 {
			return fail("current release is not a symbolic link: %s", at(currentRoot))
		}
		resolved, err := filepath.EvalSymlinks(at(currentRoot))
		if err != nil {
			target, _ := os.Readlink(at(currentRoot))
			return fail("current release does not exist: %s", filepath.Join(at(libRoot), target))
		}
		store, err := filepath.EvalSymlinks(at(releasesRoot))
		if err != nil {
			return errs.FromOS(err)
		}
		if filepath.Dir(resolved) != store || !strings.HasPrefix(filepath.Base(resolved), "release.") {
			return fail("current release points outside %s", at(releasesRoot))
		}
		if !isRealDir(resolved) {
			return fail("current release does not exist: %s", resolved)
		}
		in.oldRelease = resolved
	}
	defer func() {
		if in.releaseNext != "" || in.backup != "" || in.unitNexts != nil {
			in.rollback()
		}
	}()
	return in.run()
}

func (in *installer) run() error {
	next, err := os.MkdirTemp(at(releasesRoot), "release.")
	if err != nil {
		return errs.FromOS(err)
	}
	in.releaseNext = next
	name := filepath.Base(next)
	in.helperImage = "homelab/volume-rsync:" + name
	pid := getpid()
	in.currentNext = fmt.Sprintf("%s/.current.next.%d", at(libRoot), pid)
	in.previousNext = fmt.Sprintf("%s/.previous.next.%d", at(libRoot), pid)
	in.launcherNext = fmt.Sprintf("%s/.backupctl.next.%d", filepath.Dir(at(launcherPath)), pid)
	if in.backup, err = os.MkdirTemp(at(libRoot), ".install-backup."); err != nil {
		in.backup = ""
		return errs.FromOS(err)
	}

	// The binary and its runtime files form one immutable release; nothing
	// shared is switched to it before every artifact is ready.
	if err := os.Chmod(next, 0o755); err != nil {
		return errs.FromOS(err)
	}
	if err := writeFile(filepath.Join(next, ".lease"), nil, 0o644); err != nil {
		return errs.FromOS(err)
	}
	if err := copySelf(filepath.Join(next, "backupctl")); err != nil {
		return err
	}
	if GuideEmbedded() {
		if err := writeFile(filepath.Join(next, "GUIDE.html"), guide, 0o644); err != nil {
			return errs.FromOS(err)
		}
	} else {
		warn("this backupctl was built without GUIDE.html; `backupctl docs` will not be available for this release")
	}

	// Prepare every shared runtime dependency before publishing. A failure
	// here leaves the existing current release active.
	if exists(in.launcherNext) {
		return fail("temporary launcher already exists: %s", in.launcherNext)
	}
	// The launcher is a symlink to this release's binary, not to current:
	// the binary pins the release it belongs to, so a process started at
	// any moment of an upgrade runs one consistent release.
	if err := os.Symlink(filepath.Join(at(releasesRoot), name, "backupctl"), in.launcherNext); err != nil {
		in.launcherNext = ""
		return errs.FromOS(err)
	}
	if err := prepareHost(); err != nil {
		return err
	}
	if err := in.buildHelper(); err != nil {
		return err
	}
	// The installed binary pins its release (lease, helper image tag), so
	// this also checks the release layout it will run with.
	out, err := capture(filepath.Join(next, "backupctl"), "--version")
	if err != nil || out != "backupctl "+version.Version+"\n" {
		if errs.Is(err, errs.UserInterrupt) {
			return err
		}
		return fail("the release binary does not run from %s", next)
	}
	if err := errs.TakeInterrupt(); err != nil {
		return err
	}
	return in.publish()
}

// copySelf installs the running binary as the release binary (0755).
func copySelf(destination string) error {
	in, err := os.Open(selfExecutable)
	if err != nil {
		return errs.FromOS(err)
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errs.FromOS(err)
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return errs.FromOS(err)
	}
	return errs.FromOS(os.Chmod(destination, 0o755))
}

// prepareHost creates the configuration, state and data directories and
// the secrets, leaving existing content alone.
func prepareHost() error {
	steps := []struct {
		mode os.FileMode
		dirs []string
	}{
		{0o700, []string{"/etc/homelab-backup", "/etc/homelab-backup/rclone"}},
		{0o700, []string{"/var/lib/homelab-backup/staging", "/var/lib/homelab-backup/restores", "/var/lib/homelab-backup/state"}},
		{0o700, []string{"/run/homelab-backup"}},
		{0o700, []string{"/var/cache/homelab-backup/restic"}},
		{0o755, []string{"/srv/stacks", "/srv/data"}},
	}
	for _, step := range steps {
		if err := ensureDirs(step.mode, step.dirs...); err != nil {
			return err
		}
	}
	password := at("/etc/homelab-backup/restic-password")
	if info, err := os.Stat(password); err != nil || !info.Mode().IsRegular() {
		// openssl rand -base64 48: 64 characters and a newline.
		random := make([]byte, 48)
		if _, err := rand.Read(random); err != nil {
			return errs.FromOS(err)
		}
		if err := os.WriteFile(password, []byte(base64.StdEncoding.EncodeToString(random)+"\n"), 0o600); err != nil {
			return errs.FromOS(err)
		}
	}
	if err := protect(password); err != nil {
		return err
	}
	if rclone := at("/etc/homelab-backup/rclone/rclone.conf"); fileExists(rclone) {
		if err := protect(rclone); err != nil {
			return err
		}
	}
	if config := at("/etc/homelab-backup/config.yaml"); !fileExists(config) {
		example, err := asset("config.yaml.example")
		if err != nil {
			return err
		}
		if err := writeFile(config, example, 0o600); err != nil {
			return errs.FromOS(err)
		}
	}
	return nil
}

// fileExists is [[ -f path ]] (symlinks followed).
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// protect is chown root:root and chmod 0600.
func protect(path string) error {
	if err := os.Chown(path, rootUID, rootGID); err != nil {
		return errs.FromOS(err)
	}
	return errs.FromOS(os.Chmod(path, 0o600))
}

// buildHelper builds, records and smoke-tests the release's helper image.
func (in *installer) buildHelper() error {
	dockerfile := filepath.Join(in.releaseNext, "Dockerfile.volume-rsync")
	content, err := asset("Dockerfile.volume-rsync")
	if err != nil {
		return err
	}
	// Bundled so backupctl can rebuild the helper after docker image prune -a.
	if err := writeFile(dockerfile, content, 0o644); err != nil {
		return errs.FromOS(err)
	}
	// The Dockerfile copies nothing in, so the build context is empty.
	context, err := os.MkdirTemp(at(libRoot), ".helper-context.")
	if err != nil {
		return errs.FromOS(err)
	}
	defer os.RemoveAll(context)
	if err := quiet("docker", "build", "-t", in.helperImage, "-f", dockerfile, context); err != nil {
		return err
	}
	id, err := capture("docker", "image", "inspect", "--format", "{{.Id}}", in.helperImage)
	if err != nil {
		return err
	}
	id = strings.TrimRight(id, "\n")
	if !imageIDRE.MatchString(id) {
		return fail("Docker returned an invalid helper image ID: %s", id)
	}
	if _, err := capture("docker", "run", "--rm", "--network", "none", id, "rsync", "--version"); err != nil {
		return err
	}
	// Both values are checked ([A-Za-z0-9] release name, sha256 hex), so
	// they need no JSON escaping. image_id is ignored by backupctl but kept
	// so the format stays the one every earlier release wrote.
	metadata := fmt.Sprintf("{\"tag\":\"%s\",\"image_id\":\"%s\"}\n", in.helperImage, id)
	return errs.FromOS(writeFile(filepath.Join(in.releaseNext, "volume-helper-image"), []byte(metadata), 0o644))
}

// publish switches the units, the launcher, previous and current to the
// new release, in that order; the deferred rollback undoes whatever was
// published when a step fails.
func (in *installer) publish() error {
	if exists(in.currentNext) {
		return fail("temporary release link already exists: %s", in.currentNext)
	}
	if exists(in.previousNext) {
		return fail("temporary previous link already exists: %s", in.previousNext)
	}
	if exists(at(previousRoot)) {
		in.hadPrevious = true
		if err := copyPreserving(at(previousRoot), filepath.Join(in.backup, "previous")); err != nil {
			return errs.FromOS(err)
		}
	}
	if exists(at(launcherPath)) {
		in.hadLauncher = true
		if err := copyPreserving(at(launcherPath), filepath.Join(in.backup, "backupctl")); err != nil {
			return errs.FromOS(err)
		}
	}
	in.unitNexts = []string{}
	for _, unit := range UnitNames {
		path := filepath.Join(at(unitRoot), unit)
		next := fmt.Sprintf("%s.next.%d", path, getpid())
		if exists(next) {
			return fail("temporary systemd unit already exists: %s", next)
		}
		if exists(path) {
			if err := copyPreserving(path, filepath.Join(in.backup, unit)); err != nil {
				return errs.FromOS(err)
			}
		}
		content, err := asset("systemd/" + unit)
		if err != nil {
			return err
		}
		if err := writeFile(next, content, 0o644); err != nil {
			return errs.FromOS(err)
		}
		in.unitNexts = append(in.unitNexts, next)
	}

	in.unitsPublished = true
	for i, unit := range UnitNames {
		if err := os.Rename(in.unitNexts[i], filepath.Join(at(unitRoot), unit)); err != nil {
			return errs.FromOS(err)
		}
	}
	in.unitNexts = []string{}
	if err := quiet("systemctl", "daemon-reload"); err != nil {
		return err
	}

	in.launcherPublished = true
	if err := os.Rename(in.launcherNext, at(launcherPath)); err != nil {
		return errs.FromOS(err)
	}
	in.launcherNext = ""

	if in.oldRelease != "" {
		if err := os.Symlink("releases/"+filepath.Base(in.oldRelease), in.previousNext); err != nil {
			return errs.FromOS(err)
		}
		in.previousPublished = true
		if err := os.Rename(in.previousNext, at(previousRoot)); err != nil {
			return errs.FromOS(err)
		}
		in.previousNext = ""
	}
	if err := os.Symlink("releases/"+filepath.Base(in.releaseNext), in.currentNext); err != nil {
		return errs.FromOS(err)
	}
	in.currentPublished = true
	if err := os.Rename(in.currentNext, at(currentRoot)); err != nil {
		return errs.FromOS(err)
	}

	// Publication is complete: disarm the rollback.
	newRelease := in.releaseNext
	in.releaseNext, in.helperImage, in.currentNext, in.unitNexts = "", "", "", nil
	if err := os.RemoveAll(in.backup); err != nil {
		warn("could not remove installer rollback data: %s", in.backup)
	}
	in.backup = ""
	// Cleanup is deliberately best-effort so a pruning problem cannot turn
	// a successful activation into a reported failed install.
	if err := pruneReleases(newRelease, in.oldRelease); err != nil {
		return err
	}
	// A running web UI moves to the new release; a stopped one stays off.
	if err := bestEffort("systemctl", "try-restart", WebService); err != nil {
		return err
	}
	fmt.Fprintln(stdio.Out, "Installed. Timers are not enabled yet.")
	fmt.Fprintln(stdio.Out, "Web UI: sudo backupctl web passwd, then sudo systemctl enable --now "+WebService+
		", then open http://127.0.0.1:8765/ (from another computer: ssh -L 8765:127.0.0.1:8765 this-host).")
	return nil
}

// restorePath puts the backed-up source back at destination through a
// temporary name and an atomic rename.
func restorePath(source, destination, description string) {
	rollback := fmt.Sprintf("%s.rollback.%d", destination, getpid())
	os.Remove(rollback)
	if err := copyPreserving(source, rollback); err == nil {
		if err := os.Rename(rollback, destination); err == nil {
			return
		}
	}
	os.Remove(rollback)
	warn("could not roll back %s", description)
}

// rollback runs when Install fails or is interrupted: undo every published step, then
// remove the temporary files, the unpublished release and its helper image.
func (in *installer) rollback() {
	if in.currentPublished {
		rollbackCurrent := fmt.Sprintf("%s/.current.rollback.%d", at(libRoot), getpid())
		if in.oldRelease != "" {
			if os.Symlink("releases/"+filepath.Base(in.oldRelease), rollbackCurrent) == nil &&
				os.Rename(rollbackCurrent, at(currentRoot)) == nil {
				in.currentPublished = false
			} else {
				warn("could not roll back current release; retaining new release")
			}
		} else if err := os.Remove(at(currentRoot)); err == nil || os.IsNotExist(err) {
			in.currentPublished = false
		} else {
			warn("could not remove newly published current release")
		}
	}
	if in.launcherPublished {
		if in.hadLauncher {
			restorePath(filepath.Join(in.backup, "backupctl"), at(launcherPath), "launcher")
		} else if err := os.Remove(at(launcherPath)); err != nil && !os.IsNotExist(err) {
			warn("could not remove newly published launcher")
		}
	}
	if in.previousPublished {
		if in.hadPrevious {
			restorePath(filepath.Join(in.backup, "previous"), at(previousRoot), "previous release link")
		} else if err := os.Remove(at(previousRoot)); err != nil && !os.IsNotExist(err) {
			warn("could not remove newly published previous release link")
		}
	}
	if in.unitsPublished {
		for _, unit := range UnitNames {
			path := filepath.Join(at(unitRoot), unit)
			if saved := filepath.Join(in.backup, unit); exists(saved) {
				restorePath(saved, path, "systemd unit: "+unit)
			} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				warn("could not remove newly published systemd unit: %s", unit)
			}
		}
		if err := quiet("systemctl", "daemon-reload"); err != nil {
			warn("systemd daemon-reload failed during rollback")
		}
	}
	for _, path := range append([]string{in.currentNext, in.previousNext, in.launcherNext}, in.unitNexts...) {
		if path != "" {
			os.Remove(path)
		}
	}
	if in.releaseNext != "" && !in.currentPublished {
		os.RemoveAll(in.releaseNext)
	}
	if in.helperImage != "" && !in.currentPublished {
		_ = bestEffort("docker", "image", "rm", in.helperImage)
	}
	if in.backup != "" {
		os.RemoveAll(in.backup)
	}
}

// pruneReleases removes every release that is neither newRelease nor
// oldRelease and that no process uses, together with its helper image.
// Problems are warnings; only an interrupt is returned.
func pruneReleases(newRelease, oldRelease string) error {
	all, err := releases()
	if err != nil {
		return nil
	}
	for _, release := range all {
		if release == newRelease || release == oldRelease {
			continue
		}
		if err := pruneRelease(release); err != nil {
			return err
		}
	}
	return nil
}

func pruneRelease(release string) error {
	leasePath := filepath.Join(release, ".lease")
	if !isRegular(leasePath) {
		warn("release lease is missing or unsafe; retaining release: %s", release)
		return nil
	}
	lease, err := lockExclusive(leasePath)
	if err != nil || lease == nil {
		warn("active process still uses release; retaining it: %s", release)
		return nil
	}
	defer lease.Close()
	tag := ""
	if metadata := filepath.Join(release, "volume-helper-image"); fileExists(metadata) {
		if tag, err = helperTagFromMetadata(metadata); err != nil {
			warn("invalid obsolete helper image metadata; retaining release for inspection: %s", release)
			return nil
		}
	}
	if tag != "" && !helperTagRE.MatchString(tag) {
		warn("invalid obsolete helper image metadata; retaining release for inspection: %s", release)
		return nil
	}
	if tag != "" {
		id, err := capture("docker", "image", "ls", "--quiet", "--no-trunc", tag)
		if errs.Is(err, errs.UserInterrupt) {
			return err
		}
		if err != nil {
			warn("could not inspect obsolete helper image; retaining release metadata for retry: %s", tag)
			return nil
		}
		if id != "" {
			removed, err := succeeds("docker", "image", "rm", tag)
			if err != nil {
				return err
			}
			if !removed {
				warn("could not remove obsolete helper image; retaining release metadata for retry: %s", tag)
				return nil
			}
		}
	}
	if err := os.RemoveAll(release); err != nil {
		warn("could not remove obsolete release: %s", release)
	}
	return nil
}
