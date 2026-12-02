package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/flier268/homelab-backup/internal/errs"
)

// DocsError is the error kind for documentation failures (a RuntimeError).
var DocsError = errs.NewKind("DocsError", errs.RuntimeError)

// installRoot is the installation root; tests replace it.
var installRoot = "/usr/local/lib/homelab-backup"

// geteuid is os.Geteuid; tests replace it.
var geteuid = os.Geteuid

// openURL starts the browser; tests replace it.
// A non-nil error means no browser could be started.
var openURL = startXdgOpen

var releaseNameRE = regexp.MustCompile(`^release\.[A-Za-z0-9]+$`)

func docsError(format string, args ...any) error {
	return errs.Errorf(DocsError, format, args...)
}

// resolveStrict returns the absolute path with symlinks resolved; every
// component must exist.
func resolveStrict(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", errs.FromOS(err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", errs.FromOS(err)
	}
	return resolved, nil
}

// installedGuide validates the installed release layout and returns the
// path of its GUIDE.html.
func installedGuide() (string, error) {
	rawRelease := os.Getenv("HOMELAB_BACKUP_RELEASE_ROOT")
	if rawRelease == "" {
		return "", docsError("docs is only available from the installed /usr/local/sbin/backupctl")
	}
	release, err := resolveStrict(rawRelease)
	var releasesRoot string
	if err == nil {
		releasesRoot, err = resolveStrict(filepath.Join(installRoot, "releases"))
	}
	if err != nil {
		return "", docsError("installed release layout is invalid: %w", err)
	}
	if filepath.Dir(release) != releasesRoot || !releaseNameRE.MatchString(filepath.Base(release)) {
		return "", docsError("installed release layout is invalid")
	}

	guide := filepath.Join(release, "GUIDE.html")
	info, err := os.Lstat(guide)
	if err != nil {
		return "", docsError("installed documentation is unavailable: %w", errs.FromOS(err))
	}
	uid := ^uint32(0)
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		uid = st.Uid
	}
	// The owner must be root or the effective user; 0o022 is the group and
	// other write bits.
	allowedOwner := uid == 0 || int(uid) == geteuid()
	if !info.Mode().IsRegular() || !allowedOwner || info.Mode().Perm()&0o022 != 0 {
		return "", docsError("installed documentation is not a protected regular file")
	}
	return guide, nil
}

// fileURI returns the file:// URI of an absolute path: the UTF-8 bytes
// percent-encoded with "/" kept, so everything but ASCII letters, digits and
// "_.-~/" is percent-encoded.
func fileURI(path string) string {
	const hex = "0123456789ABCDEF"
	out := []byte("file://")
	for _, b := range []byte(path) {
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9',
			b == '_', b == '.', b == '-', b == '~', b == '/':
			out = append(out, b)
		default:
			out = append(out, '%', hex[b>>4], hex[b&15])
		}
	}
	return string(out)
}

// OpenDocs opens the installed guide in a browser.
func OpenDocs() error {
	guide, err := installedGuide()
	if err != nil {
		return err
	}
	if err := openURL(fileURI(guide)); err != nil {
		return docsError("could not find a browser; open this file manually: %s", guide)
	}
	return nil
}

// CmdDocs runs the docs subcommand.
func CmdDocs() error { return OpenDocs() }
