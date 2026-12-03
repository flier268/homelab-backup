package configops

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/stdio"
)

func writeZip(t *testing.T, path string, members map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range members {
		m, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		m.Write([]byte(content))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func validMembers() map[string]string {
	return map[string]string{
		"configs/restic-password": "pw",
		"configs/rclone.conf":     "[r]\ntype = local\n",
		"configs/config.yaml":     "version: 1\n",
	}
}

// mainErr runs one archive step by its former config-ops command name
// (the steps that are now function calls of the config commands, or Main
// for the hidden commands that remain) and returns its stdout and error.
func mainErr(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	restore := stdio.Swap(&out, &errOut)
	defer restore()
	var err error
	switch args[0] {
	case "create-archive":
		err = CreateArchive(args[1], args[2])
	case "validate-archive":
		err = ValidateArchive(args[1])
	case "extract-archive":
		err = ExtractArchive(args[1], args[2])
	case "copy-untrusted":
		limit, perr := byteLimit(args[3])
		if perr != nil {
			return "", perr
		}
		err = CopyUntrusted(args[1], args[2], limit)
	default:
		err = Main(args)
	}
	return out.String(), err
}

func wantError(t *testing.T, err error, fragment string) {
	t.Helper()
	e, ok := err.(*errs.ExitError)
	if !ok || e.Code != 1 || !strings.Contains(e.Message, fragment) || !strings.HasPrefix(e.Message, "ERROR: ") {
		t.Fatalf("err = %#v, want exit 1 with %q", err, fragment)
	}
}

func TestCreateValidateExtractRoundTrip(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "plain")
	os.MkdirAll(filepath.Join(source, "configs"), 0o700)
	for name, content := range map[string]string{"restic-password": "pw", "rclone.conf": "rc", "config.yaml": "cfg"} {
		os.WriteFile(filepath.Join(source, "configs", name), []byte(content), 0o600)
	}
	archive := filepath.Join(dir, "configs.zip")
	if _, err := mainErr(t, "create-archive", source, archive); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
		if f.Method != zip.Deflate {
			t.Fatalf("%s is not deflated", f.Name)
		}
	}
	r.Close()
	if strings.Join(names, ",") != "configs/restic-password,configs/rclone.conf,configs/config.yaml" {
		t.Fatal(names)
	}
	if _, err := mainErr(t, "validate-archive", archive); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "extracted")
	if _, err := mainErr(t, "extract-archive", archive, dest); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dest, "configs", "rclone.conf"))
	info, _ := os.Stat(filepath.Join(dest, "configs", "config.yaml"))
	if string(got) != "rc" || info.Mode().Perm() != 0o600 {
		t.Fatalf("extracted %q mode %v", got, info.Mode())
	}
	// Extraction never replaces an existing file.
	if _, err := mainErr(t, "extract-archive", archive, dest); err == nil {
		t.Fatal("extraction over existing files succeeded")
	}
}

func TestArchiveMemberWhitelist(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]map[string]string{
		"unexpected": {"configs/unexpected": "secret"},
		"missing":    {"configs/restic-password": "a", "configs/rclone.conf": "b"},
		"extra":      {"configs/restic-password": "a", "configs/rclone.conf": "b", "configs/config.yaml": "c", "../evil": "d"},
	}
	for name, members := range cases {
		t.Run(name, func(t *testing.T) {
			archive := filepath.Join(dir, name+".zip")
			writeZip(t, archive, members)
			dest := filepath.Join(dir, name+"-out")
			_, err := mainErr(t, "extract-archive", archive, dest)
			wantError(t, err, "unexpected or missing")
			if _, statErr := os.Lstat(dest); !os.IsNotExist(statErr) {
				t.Fatal("destination created for a rejected archive")
			}
			_, err = mainErr(t, "validate-archive", archive)
			wantError(t, err, "unexpected or missing")
		})
	}
}

func TestArchiveDuplicateMemberIsRejected(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "dup.zip")
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"configs/restic-password", "configs/rclone.conf", "configs/config.yaml", "configs/config.yaml"} {
		m, _ := w.Create(name)
		m.Write([]byte("x"))
	}
	w.Close()
	os.WriteFile(archive, buf.Bytes(), 0o600)
	_, err := mainErr(t, "validate-archive", archive)
	wantError(t, err, "unexpected or missing")
}

func TestArchiveMemberSizeLimit(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "big.zip")
	members := validMembers()
	members["configs/config.yaml"] = strings.Repeat("a", memberLimit+1)
	writeZip(t, archive, members)
	_, err := mainErr(t, "validate-archive", archive)
	wantError(t, err, "exceeds the 16 MiB config limit")
}

func TestArchiveDamagedMember(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "bad.zip")
	members := validMembers()
	members["configs/restic-password"] = "AAAAAAAAAAAAAAAA"
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"configs/restic-password", "configs/rclone.conf", "configs/config.yaml"} {
		header := &zip.FileHeader{Name: name, Method: zip.Store}
		m, _ := w.CreateHeader(header)
		m.Write([]byte(members[name]))
	}
	w.Close()
	data := bytes.Replace(buf.Bytes(), []byte("AAAAAAAAAAAAAAAA"), []byte("AAAAAAAABAAAAAAA"), 1)
	os.WriteFile(archive, data, 0o600)
	_, err := mainErr(t, "validate-archive", archive)
	wantError(t, err, "archive member is damaged: configs/restic-password")
}

func TestArchiveNotAZip(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "plain.txt")
	os.WriteFile(archive, []byte("not a zip"), 0o600)
	_, err := mainErr(t, "validate-archive", archive)
	wantError(t, err, "not a valid ZIP archive")
}

func TestCopyArchiveToStdout(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "a.age")
	os.WriteFile(source, []byte("ciphertext"), 0o600)
	out, err := mainErr(t, "copy-archive", source, "100")
	if err != nil || out != "ciphertext" {
		t.Fatalf("out %q err %v", out, err)
	}
	_, err = mainErr(t, "copy-archive", source, "5")
	wantError(t, err, "input file exceeds the 0 MiB limit")

	big := filepath.Join(dir, "big.age")
	f, _ := os.Create(big)
	f.Truncate(128*mib + 1)
	f.Close()
	_, err = mainErr(t, "copy-archive", big, "134217728")
	wantError(t, err, "input file exceeds the 128 MiB limit")

	link := filepath.Join(dir, "link.age")
	os.Symlink(source, link)
	if _, err := mainErr(t, "copy-archive", link, "100"); err == nil {
		t.Fatal("followed a symlink")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = mainErr(t, "copy-archive", fifo, "100")
	wantError(t, err, "encrypted archive is not a regular file: "+fifo)
}

func TestCopyUntrusted(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "in")
	os.WriteFile(source, []byte("data"), 0o644)
	output := filepath.Join(dir, "out")
	if _, err := mainErr(t, "copy-untrusted", source, output, "10"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(output)
	info, _ := os.Stat(output)
	if string(got) != "data" || info.Mode().Perm() != 0o600 {
		t.Fatalf("%q %v", got, info.Mode())
	}
	if _, err := mainErr(t, "copy-untrusted", source, output, "10"); err == nil {
		t.Fatal("replaced an existing output")
	}
	_, err := mainErr(t, "copy-untrusted", source, filepath.Join(dir, "out2"), "3")
	wantError(t, err, "input exceeds its size limit")
	if _, statErr := os.Lstat(filepath.Join(dir, "out2")); !os.IsNotExist(statErr) {
		t.Fatal("output created for an oversized input")
	}
	_, err = mainErr(t, "copy-untrusted", dir, filepath.Join(dir, "out3"), "3")
	wantError(t, err, "input is not a regular file: "+dir)
	if _, err := mainErr(t, "copy-untrusted", source, output, "x"); err == nil {
		t.Fatal("accepted a non-numeric limit")
	}
}

func TestRemoveArchive(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "a.age")
	if _, err := mainErr(t, "remove-archive", archive); err != nil {
		t.Fatalf("missing archive: %v", err)
	}
	os.WriteFile(archive, []byte("x"), 0o600)
	if _, err := mainErr(t, "remove-archive", archive); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(archive); !os.IsNotExist(err) {
		t.Fatal("archive not removed")
	}
	os.Symlink("elsewhere", archive)
	_, err := mainErr(t, "remove-archive", archive)
	wantError(t, err, "encrypted archive is not an owned regular file: "+archive)
	if _, err := os.Lstat(archive); err != nil {
		t.Fatal("symlink removed")
	}

	saved := geteuid
	geteuid = func() int { return os.Geteuid() + 1 }
	defer func() { geteuid = saved }()
	other := filepath.Join(dir, "b.age")
	os.WriteFile(other, []byte("x"), 0o600)
	_, err = mainErr(t, "remove-archive", other)
	wantError(t, err, "not an owned regular file")
}

func TestArchiveOptionalMembers(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "plain")
	os.MkdirAll(filepath.Join(source, "configs"), 0o700)
	for name, content := range map[string]string{"restic-password": "pw", "config.yaml": "cfg", "repository.env": "K=v\n"} {
		os.WriteFile(filepath.Join(source, "configs", name), []byte(content), 0o600)
	}
	archive := filepath.Join(dir, "configs.zip")
	if _, err := mainErr(t, "create-archive", source, archive); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
	}
	r.Close()
	if strings.Join(names, ",") != "configs/restic-password,configs/config.yaml,configs/repository.env" {
		t.Fatal(names)
	}
	dest := filepath.Join(dir, "extracted")
	if _, err := mainErr(t, "extract-archive", archive, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "configs", "rclone.conf")); !os.IsNotExist(err) {
		t.Fatalf("rclone.conf extracted: %v", err)
	}

	// A required member is still required.
	os.Remove(filepath.Join(source, "configs", "config.yaml"))
	if _, err := mainErr(t, "create-archive", source, filepath.Join(dir, "incomplete.zip")); err == nil {
		t.Fatal("archive without config.yaml created")
	}
}
