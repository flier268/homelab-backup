package docs

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// installedLayout ports the InstalledLayout context manager of
// tests/test_docs.py: <tmp>/lib/homelab-backup/{releases/release.current,
// current -> releases/release.current}, a 0644 GUIDE.html, INSTALL_ROOT and
// HOMELAB_BACKUP_RELEASE_ROOT pointed at it.
type installedLayout struct {
	installRoot string
	release     string
	guide       string
}

func newLayout(t *testing.T) *installedLayout {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := &installedLayout{installRoot: filepath.Join(tmp, "lib", "homelab-backup")}
	l.release = filepath.Join(l.installRoot, "releases", "release.current")
	if err := os.MkdirAll(l.release, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("releases", "release.current"), filepath.Join(l.installRoot, "current")); err != nil {
		t.Fatal(err)
	}
	l.guide = filepath.Join(l.release, "GUIDE.html")
	if err := os.WriteFile(l.guide, []byte("<!doctype html>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(l.guide, 0o644); err != nil {
		t.Fatal(err)
	}
	previousRoot := installRoot
	installRoot = l.installRoot
	t.Cleanup(func() { installRoot = previousRoot })
	t.Setenv("HOMELAB_BACKUP_RELEASE_ROOT", l.release)
	return l
}

// fakeOpener replaces webbrowser.open.
func fakeOpener(t *testing.T, result bool, err error) *[]string {
	t.Helper()
	var calls []string
	previous := openURL
	openURL = func(url string) (bool, error) {
		calls = append(calls, url)
		return result, err
	}
	t.Cleanup(func() { openURL = previous })
	return &calls
}

func assertDocsError(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want DocsError matching %q", pattern)
	}
	if !errs.Is(err, DocsError) || !errs.Is(err, errs.RuntimeError) || errs.KindOf(err).Name() != "DocsError" {
		t.Fatalf("error %v is %s, want DocsError", err, errs.KindOf(err).Name())
	}
	if !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("error %q does not match %q", err, pattern)
	}
}

func TestDocsOpensInstalledGuideInDefaultBrowser(t *testing.T) {
	layout := newLayout(t)
	calls := fakeOpener(t, true, nil)
	if err := OpenDocs(); err != nil {
		t.Fatal(err)
	}
	if want := "file://" + layout.guide; len(*calls) != 1 || (*calls)[0] != want {
		t.Fatalf("calls %v, want [%s]", *calls, want)
	}
}

func TestDocsKeepsUsingReleasePinnedByLauncher(t *testing.T) {
	layout := newLayout(t)
	newer := filepath.Join(layout.installRoot, "releases", "release.newer")
	if err := os.Mkdir(newer, 0o755); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(layout.installRoot, "current")
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("releases", "release.newer"), current); err != nil {
		t.Fatal(err)
	}
	calls := fakeOpener(t, true, nil)
	if err := OpenDocs(); err != nil {
		t.Fatal(err)
	}
	if want := "file://" + layout.guide; len(*calls) != 1 || (*calls)[0] != want {
		t.Fatalf("calls %v, want [%s]", *calls, want)
	}
}

func TestDocsRejectsMissingGuide(t *testing.T) {
	layout := newLayout(t)
	if err := os.Remove(layout.guide); err != nil {
		t.Fatal(err)
	}
	err := OpenDocs()
	assertDocsError(t, err, "documentation is unavailable")
	want := "installed documentation is unavailable: [Errno 2] No such file or directory: '" + layout.guide + "'"
	if err.Error() != want {
		t.Fatalf("%q, want %q", err, want)
	}
}

func TestDocsRejectsSymlinkedGuide(t *testing.T) {
	layout := newLayout(t)
	if err := os.Remove(layout.guide); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(layout.release, "other.html")
	if err := os.WriteFile(target, []byte("<!doctype html>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.html", layout.guide); err != nil {
		t.Fatal(err)
	}
	assertDocsError(t, OpenDocs(), "protected regular file")
}

func TestDocsReportsMissingBrowserWithManualPath(t *testing.T) {
	layout := newLayout(t)
	fakeOpener(t, false, nil)
	err := OpenDocs()
	assertDocsError(t, err, regexp.QuoteMeta(layout.guide))
	if want := "could not find a browser; open this file manually: " + layout.guide; err.Error() != want {
		t.Fatalf("%q, want %q", err, want)
	}
}

// Cases beyond tests/test_docs.py: the remaining validation in
// _installed_guide and the error path of webbrowser.open.

func TestDocsOutsideAnInstalledRelease(t *testing.T) {
	t.Setenv("HOMELAB_BACKUP_RELEASE_ROOT", "")
	err := OpenDocs()
	assertDocsError(t, err, "")
	want := "docs is only available from the installed /usr/local/sbin/backupctl" // parity golden docs-not-installed
	if err.Error() != want {
		t.Fatalf("%q, want %q", err, want)
	}
	os.Unsetenv("HOMELAB_BACKUP_RELEASE_ROOT")
	if err := OpenDocs(); err == nil || err.Error() != want {
		t.Fatalf("unset variable: %v", err)
	}
}

func TestDocsRejectsAnInvalidReleaseLayout(t *testing.T) {
	layout := newLayout(t)
	releases := filepath.Join(layout.installRoot, "releases")
	for name, root := range map[string]string{
		"not a release name": filepath.Join(releases, "current"),
		"extra characters":   filepath.Join(releases, "release.a-b"),
		"outside releases":   layout.installRoot,
		"nested":             filepath.Join(layout.release, "sub"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOMELAB_BACKUP_RELEASE_ROOT", root)
			err := OpenDocs()
			assertDocsError(t, err, "^installed release layout is invalid$")
		})
	}
}

func TestDocsRejectsAMissingReleaseRoot(t *testing.T) {
	layout := newLayout(t)
	missing := filepath.Join(layout.installRoot, "releases", "release.gone")
	t.Setenv("HOMELAB_BACKUP_RELEASE_ROOT", missing)
	err := OpenDocs()
	want := "installed release layout is invalid: [Errno 2] No such file or directory: '" + missing + "'"
	if err == nil || err.Error() != want || !errs.Is(err, DocsError) {
		t.Fatalf("%v, want %q", err, want)
	}
}

func TestDocsRejectsAMissingInstallRoot(t *testing.T) {
	layout := newLayout(t)
	installRoot = filepath.Join(layout.installRoot, "nowhere")
	err := OpenDocs()
	assertDocsError(t, err, `^installed release layout is invalid: \[Errno 2\] No such file or directory: `)
}

func TestDocsRejectsAWritableOrForeignGuide(t *testing.T) {
	layout := newLayout(t)
	for _, mode := range []os.FileMode{0o664, 0o646, 0o666, 0o622} {
		if err := os.Chmod(layout.guide, mode); err != nil {
			t.Fatal(err)
		}
		assertDocsError(t, OpenDocs(), "^installed documentation is not a protected regular file$")
	}
	// A directory is not a regular file.
	if err := os.Remove(layout.guide); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(layout.guide, 0o755); err != nil {
		t.Fatal(err)
	}
	assertDocsError(t, OpenDocs(), "^installed documentation is not a protected regular file$")
}

func TestDocsRejectsAGuideOwnedByAnotherUser(t *testing.T) {
	layout := newLayout(t)
	if os.Geteuid() == 0 {
		t.Skip("owner 0 is always allowed (Python: allowed_owners = {0, geteuid()})")
	}
	_ = layout
	// The guide is owned by the test user; pretend to be someone else.
	previous := geteuid
	geteuid = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { geteuid = previous })
	assertDocsError(t, OpenDocs(), "^installed documentation is not a protected regular file$")
	// Running as the owner (or root) is accepted.
	geteuid = previous
	fakeOpener(t, true, nil)
	if err := OpenDocs(); err != nil {
		t.Fatal(err)
	}
}

func TestDocsReportsAnOpenFailure(t *testing.T) {
	newLayout(t)
	fakeOpener(t, false, errs.OSErrorFor(13, "firefox"))
	err := OpenDocs()
	want := "could not open installed documentation: [Errno 13] Permission denied: 'firefox'"
	if err == nil || err.Error() != want || !errs.Is(err, DocsError) {
		t.Fatalf("%v, want %q", err, want)
	}
	var kinded errs.Kinded
	if !errors.As(err, &kinded) {
		t.Fatal("not a kinded error")
	}
}

func TestFileURIQuotesLikePathAsURI(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/local/lib/homelab-backup/releases/release.abc/GUIDE.html": "file:///usr/local/lib/homelab-backup/releases/release.abc/GUIDE.html",
		"/tmp/a b/c#d?e%f":                       "file:///tmp/a%20b/c%23d%3Fe%25f",
		"/tmp/café/~x_y-z.html":                  "file:///tmp/caf%C3%A9/~x_y-z.html",
		"/tmp/colon:at@plus+comma,semi;eq=amp&!": "file:///tmp/colon%3Aat%40plus%2Bcomma%2Csemi%3Beq%3Damp%26%21",
	} {
		if got := fileURI(in); got != want {
			t.Errorf("fileURI(%q) = %q, want %q", in, got, want)
		}
	}
}
