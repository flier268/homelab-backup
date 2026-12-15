package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

const testPassword = "archive test passphrase"

// testWorkFactor keeps key derivation at 1 MiB: with the real cost the
// tests that create and open archives need more memory than a small Docker
// VM has, and the kernel kills them.
const testWorkFactor = 10

// realWorkFactor is the value backupctl uses, read before TestMain lowers it.
var realWorkFactor = workFactor

func TestMain(m *testing.M) {
	workFactor = testWorkFactor
	os.Exit(m.Run())
}

// A lower cost would make the passphrase of every new archive easier to
// guess, and no other test would notice.
func TestWorkFactorIsNotLowered(t *testing.T) {
	if realWorkFactor < 18 {
		t.Fatalf("workFactor = %d, want at least 18 (age's default)", realWorkFactor)
	}
}

// Create must apply workFactor: age writes it in the header's scrypt line.
func TestCreateAppliesWorkFactor(t *testing.T) {
	dir := t.TempDir()
	input, output := filepath.Join(dir, "input"), filepath.Join(dir, "archive.age")
	must(t, os.WriteFile(input, []byte("x"), 0600))
	usePassphrases(t, testPassword, testPassword)
	must(t, Create([]string{input}, output))
	data, err := os.ReadFile(output)
	must(t, err)
	lines := strings.SplitN(string(data), "\n", 3)
	if fields := strings.Fields(lines[1]); len(fields) != 4 || fields[1] != "scrypt" || fields[3] != strconv.Itoa(testWorkFactor) {
		t.Fatalf("age header line %q, want work factor %d", lines[1], testWorkFactor)
	}
}

func usePassphrases(t *testing.T, values ...string) {
	t.Helper()
	original := readPassphrase
	t.Cleanup(func() {
		readPassphrase = original
		if len(values) != 0 {
			t.Errorf("%d expected passphrase prompts did not occur", len(values))
		}
	})
	readPassphrase = func(prompt string) (string, error) {
		t.Helper()
		if len(values) == 0 {
			t.Fatalf("unexpected prompt %q", prompt)
		}
		value := values[0]
		values = values[1:]
		return value, nil
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	const source = "source"
	nested := filepath.Join(source, "nested")
	file := filepath.Join(nested, "contents")
	hard := filepath.Join(nested, "hard")
	link := "top-level-link"
	output := filepath.Join(source, "backup.tar.gz.age")
	mtime := time.Unix(1_700_000_000, 123456000)
	fileMode := os.FileMode(0750)
	dirMode := os.ModeSticky | 0551

	must(t, os.MkdirAll(nested, 0700))
	must(t, os.WriteFile(file, []byte("backed up contents"), 0600))
	must(t, os.Link(file, hard))
	must(t, os.Symlink("source/nested/contents", link))
	linkTime, err := unix.TimeToTimespec(mtime)
	must(t, err)
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, link, []unix.Timespec{linkTime, linkTime}, unix.AT_SYMLINK_NOFOLLOW))
	absoluteFile := filepath.Join(tmp, "notes")
	must(t, os.WriteFile(absoluteFile, []byte("absolute input"), 0600))
	absoluteMember := strings.TrimPrefix(absoluteFile, "/")
	must(t, os.Chtimes(file, mtime, mtime))
	must(t, os.Chtimes(nested, mtime, mtime))
	must(t, os.Chtimes(source, mtime, mtime))
	must(t, os.Chmod(file, fileMode))
	must(t, os.Chmod(nested, dirMode))
	t.Cleanup(func() {
		for _, name := range []string{nested, filepath.Join("restored", nested)} {
			if err := os.Chmod(filepath.Join(tmp, name), 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		}
	})
	original, err := os.Lstat(file)
	must(t, err)
	if original.Mode() != fileMode || !original.ModTime().Equal(mtime) {
		t.Fatalf("source mode and mtime = %v, %v, want %v, %v", original.Mode(), original.ModTime(), fileMode, mtime)
	}

	usePassphrases(t, testPassword, testPassword, testPassword, testPassword)
	must(t, Create([]string{"./source", link, absoluteFile}, output))
	var listing bytes.Buffer
	t.Cleanup(stdio.Swap(&listing, nil))
	must(t, List(output))
	for _, want := range []string{file, hard + " link to " + file, link + " -> " + file, " " + absoluteMember + "\n"} {
		if !strings.Contains(listing.String(), want) {
			t.Errorf("list missing %q in:\n%s", want, &listing)
		}
	}
	if strings.Contains(listing.String(), "backup.tar.gz.age") || strings.Contains(listing.String(), ".backupctl-archive-") {
		t.Fatalf("list contains the output or its temporary file:\n%s", &listing)
	}
	must(t, Extract(output, "restored"))

	contents, err := os.ReadFile(filepath.Join("restored", file))
	must(t, err)
	if string(contents) != "backed up contents" {
		t.Errorf("restored contents = %q", contents)
	}
	contents, err = os.ReadFile(filepath.Join("restored", absoluteMember))
	must(t, err)
	if string(contents) != "absolute input" {
		t.Errorf("restored absolute input = %q", contents)
	}
	for name, mode := range map[string]os.FileMode{file: fileMode, nested: os.ModeDir | dirMode, source: os.ModeDir | 0700} {
		info, err := os.Lstat(filepath.Join("restored", name))
		must(t, err)
		if info.Mode() != mode || !info.ModTime().Equal(mtime) {
			t.Errorf("%s: mode %v and mtime %v, want %v and %v", name, info.Mode(), info.ModTime(), mode, mtime)
		}
	}
	fileInfo, err := os.Lstat(filepath.Join("restored", file))
	must(t, err)
	hardInfo, err := os.Lstat(filepath.Join("restored", hard))
	must(t, err)
	if !os.SameFile(fileInfo, hardInfo) {
		t.Error("restored hard link has a different inode")
	}
	target, err := os.Readlink(filepath.Join("restored", link))
	must(t, err)
	if target != file {
		t.Errorf("restored symlink target = %q, want %q", target, file)
	}
	linkInfo, err := os.Lstat(filepath.Join("restored", link))
	must(t, err)
	if !linkInfo.ModTime().Equal(mtime) {
		t.Errorf("restored symlink mtime = %v, want %v", linkInfo.ModTime(), mtime)
	}
	if err := Extract(output, "restored"); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("extract into non-empty directory returned %v", err)
	}
	if err := Create([]string{source}, output); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("create over existing archive returned %v", err)
	}
}

func TestCreateInputErrorRemovesTemporary(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "contents")
	must(t, os.WriteFile(file, []byte("readable"), 0600))
	usePassphrases(t, testPassword, testPassword)
	output := filepath.Join(dir, "archive.age")
	err := Create([]string{file, filepath.Join(dir, "missing")}, output)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("create with unreadable input: %v", err)
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != "contents" {
		t.Fatalf("output or temporary file left after failure: %v", entries)
	}
}

func TestCreateRefusesBadPassphrases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"empty", []string{""}},
		{"mismatch", []string{testPassword, "other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usePassphrases(t, tc.values...)
			output := filepath.Join(t.TempDir(), "archive.age")
			if err := Create([]string{"."}, output); err == nil || !strings.Contains(err.Error(), "passphrase") {
				t.Fatalf("create returned %v", err)
			}
			if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stat output: %v", err)
			}
		})
	}
}

func TestCreateRequiresATerminal(t *testing.T) {
	stdin, err := os.Open(os.DevNull)
	must(t, err)
	original := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() {
		os.Stdin = original
		stdin.Close()
	})
	output := filepath.Join(t.TempDir(), "archive.age")
	if err := Create([]string{"."}, output); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("create with redirected stdin returned %v", err)
	}
}

func writeFixture(t *testing.T, headers ...tar.Header) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "fixture.tar.gz.age")
	f, err := os.Create(filename)
	must(t, err)
	t.Cleanup(func() { f.Close() })
	recipient, err := age.NewScryptRecipient(testPassword)
	must(t, err)
	recipient.SetWorkFactor(testWorkFactor)
	encrypted, err := age.Encrypt(f, recipient)
	must(t, err)
	gz := gzip.NewWriter(encrypted)
	tw := tar.NewWriter(gz)
	for _, h := range headers {
		must(t, tw.WriteHeader(&h))
	}
	must(t, tw.Close())
	must(t, gz.Close())
	must(t, encrypted.Close())
	must(t, f.Close())
	return filename
}

func TestExtractRejectsEscape(t *testing.T) {
	for _, name := range []string{"../x", "/etc/x", "a/../x"} {
		t.Run(name, func(t *testing.T) {
			usePassphrases(t, testPassword)
			filename := writeFixture(t, tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600})
			if err := Extract(filename, filepath.Join(t.TempDir(), "restored")); err == nil ||
				(!strings.Contains(err.Error(), "unsafe archive path") && !errors.Is(err, tar.ErrInsecurePath)) {
				t.Fatalf("extract %q returned %v", name, err)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		usePassphrases(t, testPassword)
		outside := t.TempDir()
		filename := writeFixture(t,
			tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: outside},
			tar.Header{Name: "a/evil", Typeflag: tar.TypeReg, Mode: 0600},
		)
		if err := Extract(filename, filepath.Join(t.TempDir(), "restored")); err == nil || !strings.Contains(err.Error(), "extract member \"a/evil\"") {
			t.Fatalf("extract through symlink returned %v", err)
		}
		if _, err := os.Lstat(filepath.Join(outside, "evil")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("outside path was written: %v", err)
		}
	})
	t.Run("hard link", func(t *testing.T) {
		usePassphrases(t, testPassword)
		filename := writeFixture(t, tar.Header{Name: "a", Typeflag: tar.TypeLink, Linkname: "../x"})
		if err := Extract(filename, filepath.Join(t.TempDir(), "restored")); err == nil || !strings.Contains(err.Error(), "unsafe archive path") {
			t.Fatalf("extract hard link returned %v", err)
		}
	})
}

func TestWrongPassphraseAndCorruption(t *testing.T) {
	usePassphrases(t, "wrong", testPassword, testPassword)
	filename := writeFixture(t, tar.Header{Name: "file", Typeflag: tar.TypeReg, Mode: 0600})
	destination := filepath.Join(t.TempDir(), "restored")
	if err := Extract(filename, destination); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Fatalf("wrong passphrase returned %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed extract created %s: %v", destination, err)
	}
	entries, err := os.ReadDir(filepath.Dir(destination))
	must(t, err)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".backupctl-extract-") {
			t.Fatalf("temporary extract stage left behind: %s", entry.Name())
		}
	}

	data, err := os.ReadFile(filename)
	must(t, err)
	data[len(data)-1] ^= 1
	must(t, os.WriteFile(filename, data, 0600))
	if err := Extract(filename, destination); err == nil {
		t.Fatal("extract of corrupt archive succeeded")
	}
	if err := List(filename); err == nil {
		t.Fatal("list of corrupt archive succeeded")
	}
}

func TestCreateNamesParentRelativeInputByAbsolutePath(t *testing.T) {
	tmp := t.TempDir()
	must(t, os.Mkdir(filepath.Join(tmp, "work"), 0700))
	must(t, os.WriteFile(filepath.Join(tmp, "photo"), []byte("x"), 0600))
	t.Chdir(filepath.Join(tmp, "work"))
	usePassphrases(t, testPassword, testPassword, testPassword)
	must(t, Create([]string{"../photo"}, "archive.tar.gz.age"))
	must(t, Extract("archive.tar.gz.age", "out"))
	resolved, err := filepath.EvalSymlinks(tmp)
	must(t, err)
	// t.TempDir may sit behind a symlink (macOS /var); Abs keeps the
	// unresolved form, so accept either spelling.
	for _, dir := range []string{tmp, resolved} {
		if data, err := os.ReadFile(filepath.Join("out", strings.TrimPrefix(dir, "/"), "photo")); err == nil {
			if string(data) != "x" {
				t.Fatalf("restored %q", data)
			}
			return
		}
	}
	t.Fatal("parent-relative input was not restored under its absolute path")
}

func TestExtractExistingDestinationChecks(t *testing.T) {
	t.Run("accepts private and 0755 empty directories owned by caller", func(t *testing.T) {
		for _, mode := range []os.FileMode{0700, 0755} {
			t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
				usePassphrases(t, testPassword)
				filename := writeFixture(t, tar.Header{Name: "file.txt", Typeflag: tar.TypeReg, Mode: 0600})
				dest := filepath.Join(t.TempDir(), "out")
				must(t, os.Mkdir(dest, mode))
				must(t, Extract(filename, dest))
				if _, err := os.Lstat(filepath.Join(dest, "file.txt")); err != nil {
					t.Fatalf("extracted file missing: %v", err)
				}
			})
		}
	})

	t.Run("rejects group or world writable existing directory with remediable command", func(t *testing.T) {
		for _, mode := range []os.FileMode{0775, 0777} {
			t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
				dest := filepath.Join(t.TempDir(), "out")
				must(t, os.Mkdir(dest, mode))
				must(t, os.Chmod(dest, mode))
				filename := writeFixture(t, tar.Header{Name: "file.txt", Typeflag: tar.TypeReg, Mode: 0600})
				err := Extract(filename, dest)
				if err == nil {
					t.Fatalf("extract into %04o directory succeeded", mode)
				}
				rem := errs.Remediation(err)
				if rem == nil || !slices.Contains(rem.SuggestedCommand, "chmod") ||
					!slices.Contains(rem.SuggestedCommand, "go-w") || !slices.Contains(rem.SuggestedCommand, dest) {
					t.Fatalf("unexpected error or remediation: err=%v rem=%+v", err, rem)
				}
			})
		}
	})

	t.Run("rejects existing directory owned by another uid with remediable action", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("requires unprivileged test user")
		}
		saved := geteuid
		geteuid = func() int { return 0 }
		t.Cleanup(func() { geteuid = saved })

		dest := filepath.Join(t.TempDir(), "out")
		must(t, os.Mkdir(dest, 0700))
		filename := writeFixture(t, tar.Header{Name: "file.txt", Typeflag: tar.TypeReg, Mode: 0600})
		err := Extract(filename, dest)
		if err == nil {
			t.Fatal("extract into differently-owned directory succeeded")
		}
		rem := errs.Remediation(err)
		if rem == nil || rem.SuggestedAction == "" {
			t.Fatalf("missing SuggestedAction remediation: err=%v rem=%+v", err, rem)
		}
	})

	t.Run("rejects symlink destination without writing into target", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "real")
		must(t, os.Mkdir(target, 0700))
		link := filepath.Join(base, "link")
		must(t, os.Symlink(target, link))
		filename := writeFixture(t, tar.Header{Name: "file.txt", Typeflag: tar.TypeReg, Mode: 0600})
		err := Extract(filename, link)
		if err == nil || !strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("extract into symlink returned %v", err)
		}
		entries, err := os.ReadDir(target)
		must(t, err)
		if len(entries) != 0 {
			t.Fatalf("wrote into symlink target: %v", entries)
		}
	})

	t.Run("cleans staging directory with read-only subdir on failure", func(t *testing.T) {
		usePassphrases(t, testPassword)
		base := t.TempDir()
		filename := writeFixture(t,
			tar.Header{Name: "ro", Typeflag: tar.TypeDir, Mode: 0555},
			tar.Header{Name: "ro/file.txt", Typeflag: tar.TypeReg, Mode: 0600},
			tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0600},
		)
		dest := filepath.Join(base, "out")
		err := Extract(filename, dest)
		if err == nil {
			t.Fatal("expected extract failure")
		}
		if _, statErr := os.Lstat(dest); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("destination exists after failed extract: %v", statErr)
		}
		entries, readErr := os.ReadDir(base)
		must(t, readErr)
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".backupctl-extract-") {
				t.Fatalf("temporary stage left behind: %s", entry.Name())
			}
		}
	})
}
