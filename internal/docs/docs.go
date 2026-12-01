package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/flier268/homelab-backup/internal/errs"
)

// DocsError is docs.DocsError (a RuntimeError).
var DocsError = errs.NewKind("DocsError", errs.RuntimeError)

// installRoot is INSTALL_ROOT; tests replace it.
var installRoot = "/usr/local/lib/homelab-backup"

// geteuid is os.geteuid, replaceable like mock.patch of os.geteuid.
var geteuid = os.Geteuid

// openURL is webbrowser.open; tests replace it. It returns whether a
// launcher accepted the URL, and an error where Python would raise
// (OSError or webbrowser.Error).
var openURL = webbrowserOpen

var releaseNameRE = regexp.MustCompile(`^release\.[A-Za-z0-9]+$`)

func docsError(format string, args ...any) error {
	return errs.Errorf(DocsError, format, args...)
}

// resolveStrict is Path(p).resolve(strict=True): absolute, symlinks
// resolved, every component must exist.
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

// installedGuide ports _installed_guide.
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
	// allowed_owners = {0, os.geteuid()}; st_mode & 0o022 is the group and
	// other write bits.
	allowedOwner := uid == 0 || int(uid) == geteuid()
	if !info.Mode().IsRegular() || !allowedOwner || info.Mode().Perm()&0o022 != 0 {
		return "", docsError("installed documentation is not a protected regular file")
	}
	return guide, nil
}

// fileURI is Path.as_uri() for an absolute path: urllib.parse.quote of the
// UTF-8 bytes with "/" kept, so everything but ASCII letters, digits and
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

// OpenDocs ports docs.open_docs.
func OpenDocs() error {
	guide, err := installedGuide()
	if err != nil {
		return err
	}
	opened, err := openURL(fileURI(guide))
	if err != nil {
		// except (OSError, webbrowser.Error) as err:
		return docsError("could not open installed documentation: %w", err)
	}
	if !opened {
		return docsError("could not find a browser; open this file manually: %s", guide)
	}
	return nil
}

// CmdDocs ports cmd_docs.
func CmdDocs() error { return OpenDocs() }
