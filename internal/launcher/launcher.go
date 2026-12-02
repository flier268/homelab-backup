package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// Environment variables set for the rest of the program (and its children).
const (
	ReleaseRootEnv      = "HOMELAB_BACKUP_RELEASE_ROOT"
	HelperImageEnv      = "HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_IMAGE"
	HelperDockerfileEnv = "HOMELAB_BACKUP_RELEASE_VOLUME_HELPER_DOCKERFILE"
)

// Seams replaced by tests.
var (
	executable = os.Executable
	geteuid    = os.Geteuid
)

var (
	releaseNameRE = regexp.MustCompile(`^release\.[A-Za-z0-9]+$`)
	helperTagRE   = regexp.MustCompile(`^homelab/volume-rsync:release\.[A-Za-z0-9]+$`)
)

// lease is the open .lease of the pinned release. It is kept in a package
// variable so the descriptor (and with it the shared flock) lives until the
// process exits; it is close-on-exec, so children do not inherit it.
var lease *os.File

// Prepare pins the installed release this executable belongs to; see the
// package comment. It returns an error, to be printed as "ERROR: <err>"
// with exit status 1, when the executable is inside the release store but
// the release is not usable.
func Prepare() error {
	exe, err := executable()
	if err != nil {
		return nil // cannot tell where we run from: a development run
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	release := filepath.Dir(exe)
	if filepath.Base(exe) != "backupctl" ||
		filepath.Base(filepath.Dir(release)) != "releases" ||
		!releaseNameRE.MatchString(filepath.Base(release)) {
		return nil
	}
	return pin(release)
}

func pin(release string) error {
	leasePath := filepath.Join(release, ".lease")
	f, err := openProtected(leasePath)
	if err != nil {
		return fmt.Errorf("installed release lease is invalid: %s: %w", leasePath, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return fmt.Errorf("installed release lease is invalid: %s: %w", leasePath, err)
	}
	lease = f

	metadataPath := filepath.Join(release, "volume-helper-image")
	tag, err := helperTag(metadataPath)
	if err != nil {
		return fmt.Errorf("installed helper image metadata is invalid: %s: %w", metadataPath, err)
	}
	// Overwrite all three: a parent backupctl (for example an older release
	// running "upgrade") passes its own values down.
	os.Setenv(ReleaseRootEnv, release)
	os.Setenv(HelperImageEnv, tag)
	dockerfile := filepath.Join(release, "Dockerfile.volume-rsync")
	if info, err := os.Lstat(dockerfile); err == nil && info.Mode().IsRegular() {
		os.Setenv(HelperDockerfileEnv, dockerfile)
	} else {
		os.Unsetenv(HelperDockerfileEnv)
	}
	return nil
}

// openProtected opens a regular file without following a final symlink and
// checks that it is owned by root (or the effective user) and not group or
// world writable.
func openProtected(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	uid := -1
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		uid = int(st.Uid)
	}
	if !info.Mode().IsRegular() || (uid != 0 && uid != geteuid()) || info.Mode().Perm()&0o022 != 0 {
		f.Close()
		return nil, errors.New("not a protected regular file")
	}
	return f, nil
}

// helperTag reads the release's helper image metadata: a JSON object with
// "tag" and optionally "image_id". image_id is still written by install.sh
// so an older release can be rolled back to, but it is ignored: the helper
// is referenced by tag and rebuilt from the bundled Dockerfile when pruned.
func helperTag(path string) (string, error) {
	f, err := openProtected(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return "", err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", err
	}
	if len(fields) == 0 {
		return "", errors.New("no fields")
	}
	for key := range fields {
		if key != "tag" && key != "image_id" {
			return "", fmt.Errorf("unexpected field %q", key)
		}
	}
	tag, ok := fields["tag"].(string)
	if !ok {
		return "", errors.New("tag is missing or not a string")
	}
	if !helperTagRE.MatchString(tag) {
		return "", fmt.Errorf("unsafe helper image tag %q", tag)
	}
	return tag, nil
}
