package storage

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

var noConfig = types.GlobalConfig{}

func quiet(t *testing.T) {
	t.Cleanup(stdio.Swap(&bytes.Buffer{}, &bytes.Buffer{}))
}

func write(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(content), 0o644))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func syncPaths(t *testing.T, m types.ServiceManifest, stage string, opts SyncOptions) ([]PathEntry, error) {
	t.Helper()
	quiet(t)
	return SyncPaths(noConfig, m, stage, opts)
}

// Path source sync cases, on real trees with real rsync.

func TestPathSourceNeedsNoGlobalAllowlist(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "ntfs-media", "photos")
	write(t, filepath.Join(source, "photo.jpg"), "jpeg")
	m := withSources(t, root, []any{src("id", "photos", "path", source)}, nil)
	previous := containingMount
	containingMount = func(string) (security.MountRecord, error) {
		return security.MountRecord{FilesystemType: "ntfs3"}, nil
	}
	t.Cleanup(func() { containingMount = previous })
	must(t, ValidateRuntimeSources(noConfig, m, map[string]any{}, false))
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	if got := read(t, filepath.Join(root, "stage", "paths", "photos", "photo.jpg")); got != "jpeg" {
		t.Fatal(got)
	}
}

func TestPathSourceRejectsRootAndControlPathOverlap(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "/")}, nil)
	wantKind(t, ValidateRuntimeSources(noConfig, m, map[string]any{}, false), errs.Invalid)
	m = withSources(t, root, []any{src("id", "data", "path", root)}, nil)
	err := ValidateRuntimeSources(types.GlobalConfig{"staging_root": filepath.Join(root, "staging")}, m, map[string]any{}, false)
	wantKind(t, err, errs.Invalid)
	if !strings.Contains(err.Error(), "staging_root") {
		t.Fatal(err)
	}
}

func TestPathSourceRejectsEveryRuntimeAndLocalRepositoryOverlap(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "data")
	must(t, os.Mkdir(sourcePath, 0o755))
	source := src("id", "data", "path", sourcePath)
	m := withSources(t, root, []any{source}, nil)
	for _, key := range []string{"staging_root", "restore_root", "cache_root", "state_root",
		"password_file", "rclone_config", "repository_env_file", "lock_file"} {
		_, err := ValidatePathSourcePolicy(types.GlobalConfig{key: filepath.Join(sourcePath, "control")}, m, source)
		wantKind(t, err, errs.Invalid)
		if !strings.Contains(err.Error(), key) {
			t.Fatal(key, err)
		}
	}
	for _, repository := range []string{filepath.Join(sourcePath, "repository"), "local:" + filepath.Join(sourcePath, "repository")} {
		_, err := ValidatePathSourcePolicy(types.GlobalConfig{"repository": repository}, m, source)
		wantKind(t, err, errs.Invalid)
		if !strings.Contains(err.Error(), "repository") {
			t.Fatal(repository, err)
		}
	}
	// A remote repository and services_root are no conflict.
	for _, c := range []types.GlobalConfig{{"services_root": root}, {"repository": "rclone:remote:" + sourcePath}} {
		got, err := ValidatePathSourcePolicy(c, m, source)
		if err != nil || got != sourcePath {
			t.Fatal(got, err)
		}
	}
}

func TestPathSourceRejectsManifestAndBroadComposeControlOverlap(t *testing.T) {
	root := t.TempDir()
	m := testManifest(t, root, map[string]any{"compose": map[string]any{
		"files": []any{"config/compose.yaml"}, "env_file": "config/compose.env",
	}})
	for _, c := range [][2]string{{".", "manifest"}, {"backup.yaml", "manifest"}, {"config", "Compose control"}} {
		_, err := ValidatePathSourcePolicy(noConfig, m, src("id", "data", "path", c[0]))
		wantKind(t, err, errs.Invalid)
		if !strings.Contains(err.Error(), c[1]) {
			t.Fatal(c, err)
		}
	}
}

func openSource(t *testing.T, path string) (int, unix.Stat_t) {
	t.Helper()
	fd, st, err := security.OpenDataPath(path)
	must(t, err)
	t.Cleanup(func() { unix.Close(fd) })
	return fd, st
}

func TestDirectoryCopyStaysOnOneFilesystemAndKeepsSpecialFiles(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	must(t, os.Mkdir(source, 0o755))
	fd, st := openSource(t, source)
	fake := runnertest.Install(t, &run)
	stage := filepath.Join(root, "stage")
	kind, err := copyOpenPathSource(source, stage, src("id", "source"), fd, st, "")
	must(t, err)
	want := []string{"rsync", "-aHAX", "--numeric-ids", "--delete", "--one-file-system",
		fmt.Sprintf("/proc/self/fd/%d/", fd), stage + "/"}
	if kind != "directory" || !reflect.DeepEqual(fake.Argvs(), [][]string{want}) ||
		!reflect.DeepEqual(fake.Calls[0].Opts.PassFDs, []int{fd}) || fake.Calls[0].ChildArgv[5] != "/proc/self/fd/3/" {
		t.Fatalf("%s %q %+v", kind, fake.Argvs(), fake.Calls[0])
	}
}

// Argv checked against parity/golden/backup-files-paths.txt.
func TestFileSourceIsCopiedThroughPinnedDescriptor(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "single.conf")
	write(t, file, "x")
	fd, st := openSource(t, file)
	fake := runnertest.Install(t, &run)
	stage := filepath.Join(root, "stage", "paths", "single")
	kind, err := copyOpenPathSource(file, stage, src("id", "single"), fd, st, "")
	must(t, err)
	want := []string{"rsync", "-aHAX", "--numeric-ids", "--copy-unsafe-links",
		fmt.Sprintf("/proc/self/fd/%d", fd), filepath.Join(stage, "single.conf")}
	if kind != "file" || !reflect.DeepEqual(fake.Argvs(), [][]string{want}) || fake.Calls[0].ChildArgv[4] != "/proc/self/fd/3" {
		t.Fatalf("%s %q", kind, fake.Argvs())
	}
	if info, err := os.Stat(filepath.Join(root, "stage", "paths")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatal(info, err)
	}
}

func TestPathFilterArgsAreOrderedWithExcludesFirst(t *testing.T) {
	source := src("include", []any{"world/**", "server.properties"}, "exclude", []any{"world/cache/**"})
	cases := []struct {
		source  map[string]any
		protect bool
		want    []string
	}{
		{source, false, []string{"--exclude", "world/cache/**", "--include", "*/", "--include", "world/**",
			"--include", "server.properties", "--exclude", "*", "--prune-empty-dirs"}},
		{source, true, []string{"--exclude", "world/cache/**", "--filter", "P */", "--include", "*/",
			"--include", "world/**", "--include", "server.properties", "--exclude", "*", "--prune-empty-dirs"}},
		{src("exclude", []any{"cache/**"}), false, []string{"--exclude", "cache/**"}},
		{src(), false, nil},
	}
	for _, c := range cases {
		if got := BuildPathFilterArgs(c.source, c.protect); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%q", got)
		}
	}
}

func TestIncludeCopiesOnlySelectedPathsAndPrunesEmptyDirectories(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "world", "region", "r.0.0.mca"), "region")
	write(t, filepath.Join(payload, "world", "cache", "drop.bin"), "drop")
	write(t, filepath.Join(payload, "junk", "nested", "drop.txt"), "drop")
	write(t, filepath.Join(payload, "server.properties"), "online-mode=true")
	m := withSources(t, root, []any{src("id", "data", "path", "data",
		"include", []any{"world/**", "server.properties"}, "exclude", []any{"world/cache/**"})}, nil)
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	archived := filepath.Join(root, "stage", "paths", "data")
	if !exists(filepath.Join(archived, "world", "region", "r.0.0.mca")) || !exists(filepath.Join(archived, "server.properties")) ||
		exists(filepath.Join(archived, "world", "cache")) || exists(filepath.Join(archived, "junk")) {
		t.Fatal("filters not applied")
	}
}

func TestIncludeIsRejectedForFileAndSymlinkSources(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "demo", "file"), "payload")
	must(t, os.Symlink("file", filepath.Join(root, "demo", "link")))
	for _, name := range []string{"file", "link"} {
		m := withSources(t, root, []any{src("id", name, "path", name, "include", []any{"payload/**"})}, nil)
		_, err := syncPaths(t, m, filepath.Join(root, "stage-"+name), SyncOptions{})
		wantKind(t, err, errs.Invalid)
	}
}

func filteredTree(t *testing.T, root string, filter string, pattern any) (types.ServiceManifest, map[string]any) {
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "keep", "small.txt"), "small")
	write(t, filepath.Join(payload, "drop", "large.bin"), strings.Repeat("x", 1024*1024))
	source := src("id", "data", "path", "data", filter, pattern)
	return withSources(t, root, []any{source}, nil), source
}

// Argv checked against parity/golden/backup-files-include-filter.txt.
func TestFilteredSizeEstimateUsesSelectedRsyncFileList(t *testing.T) {
	m, source := filteredTree(t, t.TempDir(), "include", []any{"keep/**"})
	var calls []runnertest.Call
	previous := run
	run = func(argv []string, opts runner.Options) (runner.Result, error) {
		calls = append(calls, runnertest.Call{Argv: argv, Opts: opts})
		return runner.Run(argv, opts)
	}
	t.Cleanup(func() { run = previous })
	quiet(t)
	estimate, err := EstimatePathSource(noConfig, m, source, "", 4096)
	must(t, err)
	if estimate != 5+2*4096 {
		t.Fatal(estimate)
	}
	argv := calls[0].Argv
	if len(calls) != 1 || !reflect.DeepEqual(argv[:6], []string{"rsync", "-aHAX", "--numeric-ids", "--dry-run", "--stats", "--one-file-system"}) ||
		!reflect.DeepEqual(argv[6:12], []string{"--include", "*/", "--include", "keep/**", "--exclude", "*"}) ||
		!strings.HasPrefix(argv[13], "/proc/self/fd/") || !strings.Contains(argv[14], "homelab-backup-estimate-") ||
		calls[0].Opts.Env["LC_ALL"] != "C" || !calls[0].Opts.Capture || len(calls[0].Opts.PassFDs) != 1 {
		t.Fatalf("%q %+v", argv, calls[0].Opts)
	}
	if exists(strings.TrimSuffix(argv[14], "/")) {
		t.Fatal("estimate destination left behind")
	}
}

func TestExcludedContentIsNotCountedInSizeEstimate(t *testing.T) {
	m, source := filteredTree(t, t.TempDir(), "exclude", []any{"drop/**"})
	quiet(t)
	estimate, err := EstimatePathSource(noConfig, m, source, "", 4096)
	must(t, err)
	if estimate >= 1024*1024 {
		t.Fatal(estimate)
	}
}

func TestBackupEstimateUsesStagingFilesystemAllocationUnit(t *testing.T) {
	root := t.TempDir()
	m, _ := filteredTree(t, root, "include", []any{"keep/**"})
	var asked []string
	previous := statfsFrsize
	statfsFrsize = func(path string) (int64, error) { asked = append(asked, path); return 8192, nil }
	t.Cleanup(func() { statfsFrsize = previous })
	quiet(t)
	staging := filepath.Join(root, "staging")
	stage := filepath.Join(staging, "demo")
	total, err := EstimateBackupSize(types.GlobalConfig{"staging_root": staging}, m, nil, nil, stage)
	must(t, err)
	if total != 5+2*8192 || !reflect.DeepEqual(asked, []string{stage}) {
		t.Fatal(total, asked)
	}
	asked = nil
	_, err = EstimateBackupSize(types.GlobalConfig{"staging_root": staging}, m, nil, nil, "")
	must(t, err)
	if !reflect.DeepEqual(asked, []string{staging}) {
		t.Fatal(asked)
	}
}

func TestUnfilteredEstimateWalksThePinnedTree(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "sub", "file"), strings.Repeat("y", 10000))
	must(t, os.Symlink("sub/file", filepath.Join(payload, "link")))
	source := src("id", "data", "path", "data")
	m := withSources(t, root, []any{source}, nil)
	fake := runnertest.Install(t, &run)
	estimate, err := EstimatePathSource(noConfig, m, source, "", 4096)
	must(t, err)
	// Two directories at 4096 at least, the file at 10000 at least, the link.
	if estimate < 2*4096+10000+8 || len(fake.Calls) != 0 {
		t.Fatal(estimate, fake.Argvs())
	}
	missing := src("id", "gone", "path", "gone", "required", false)
	if size, err := EstimatePathSource(noConfig, m, missing, "", 4096); size != 0 || err != nil {
		t.Fatal(size, err)
	}
	_, err = EstimatePathSource(noConfig, m, src("id", "gone", "path", "gone"), "", 4096)
	wantKind(t, err, errs.Invalid)
}

func TestFilteredSizeEstimateRejectsInvalidRsyncStats(t *testing.T) {
	fd, _ := openSource(t, t.TempDir())
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{Stdout: "invalid\n"}, nil)
	_, err := estimateFilteredDirectory(fd, src("id", "data", "include", []any{"keep/**"}), 4096)
	wantKind(t, err, errs.Failed)
}

func TestParseFilteredSizeStats(t *testing.T) {
	output := "Number of files: 3 (reg: 1, dir: 2)\nNumber of created files: 1,234 (reg: 1)\n" +
		"Total file size: 5,000,000 bytes\n"
	count, size, err := parseFilteredSizeStats(output, src("id", "x"))
	if err != nil || count != 1234 || size != 5000000 {
		t.Fatal(count, size, err)
	}
	if _, _, err := parseFilteredSizeStats("Number of created files: 1\n", src("id", "x")); err == nil {
		t.Fatal("missing total accepted")
	}
}

func ancestorMode(t *testing.T, entry PathEntry, suffix string) int64 {
	t.Helper()
	for _, a := range entry.Ancestors {
		if strings.HasSuffix(a.Path, suffix) {
			return a.Mode
		}
	}
	t.Fatalf("no ancestor %s in %+v", suffix, entry.Ancestors)
	return 0
}

func TestAncestorMetadataComesFromThePinnedSourceWalk(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "parent/data")}, nil)
	parent := filepath.Join(root, "demo", "parent")
	write(t, filepath.Join(parent, "data", "value"), "snapshot")
	must(t, os.Chmod(parent, 0o750))
	entries, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	if mode := ancestorMode(t, entries[0], "/demo/parent"); mode != 0o750 {
		t.Fatalf("%o", mode)
	}
	if strings.HasPrefix(entries[0].Ancestors[0].Path, "/") {
		t.Fatal("ancestor paths are relative to /")
	}
}

func TestAncestorRenameAfterCopyFailsTheBackup(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "parent/data")}, nil)
	parent := filepath.Join(root, "demo", "parent")
	write(t, filepath.Join(parent, "data", "value"), "snapshot")
	previous := copyPathSource
	copyPathSource = func(s, dst string, source map[string]any, fd int, st unix.Stat_t, method string) (string, error) {
		kind, err := previous(s, dst, source, fd, st, method)
		must(t, os.Rename(parent, parent+"-original"))
		must(t, os.Mkdir(parent, 0o755))
		return kind, err
	}
	t.Cleanup(func() { copyPathSource = previous })
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	wantKind(t, err, errs.Failed)
}

func TestCopyReusesSourceFdFromAncestorMetadataWalk(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "parent/data")}, nil)
	payload := filepath.Join(root, "demo", "parent", "data")
	write(t, filepath.Join(payload, "value"), "original")
	var reopened []string
	previous := openDataPath
	openDataPath = func(path string) (int, unix.Stat_t, error) {
		reopened = append(reopened, path)
		return previous(path)
	}
	t.Cleanup(func() { openDataPath = previous })
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	// The logical path is reopened only for the copy-level and the
	// transaction-level postchecks, never to select what rsync reads.
	if !reflect.DeepEqual(reopened, []string{payload, payload}) {
		t.Fatal(reopened)
	}
	if got := read(t, filepath.Join(root, "stage", "paths", "data", "value")); got != "original" {
		t.Fatal(got)
	}
}

func TestSourceOverrideKeepsLogicalAncestorMetadata(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "parent/data")}, nil)
	parent := filepath.Join(root, "demo", "parent")
	write(t, filepath.Join(parent, "data", "value"), "live")
	must(t, os.Chmod(parent, 0o750))
	snapshot := filepath.Join(root, "snapshot")
	write(t, filepath.Join(snapshot, "value"), "snapshot")
	entries, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{
		SourceOverrides: map[string]string{"data": snapshot},
		CaptureMethods:  map[string]string{"data": "btrfs-snapshot"},
	})
	must(t, err)
	if got := read(t, filepath.Join(root, "stage", "paths", "data", "value")); got != "snapshot" {
		t.Fatal(got)
	}
	if mode := ancestorMode(t, entries[0], "/demo/parent"); mode != 0o750 || entries[0].CaptureMethod != "btrfs-snapshot" {
		t.Fatalf("%o %+v", mode, entries[0])
	}
}

func TestNestedSourceMayBeSelectedInsideContainerOwnedDataTree(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "saved", "path", "palworld/Pal/Saved")}, nil)
	dataRoot := filepath.Join(root, "demo", "palworld")
	write(t, filepath.Join(dataRoot, "Pal", "Saved", "world.sav"), "world")
	must(t, os.Chmod(dataRoot, 0o777))
	must(t, os.Chmod(filepath.Join(dataRoot, "Pal"), 0o777))
	must(t, ValidateRuntimeSources(noConfig, m, map[string]any{}, false))
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	must(t, os.Chmod(filepath.Join(dataRoot, "Pal"), 0o755))
	must(t, os.Chmod(dataRoot, 0o755))
	if got := read(t, filepath.Join(root, "stage", "paths", "saved", "world.sav")); got != "world" {
		t.Fatal(got)
	}
	entries, err := syncPaths(t, m, filepath.Join(root, "stage-2"), SyncOptions{})
	must(t, err)
	ancestors := entries[0].Ancestors
	var last []string
	for _, a := range ancestors[len(ancestors)-3:] {
		last = append(last, filepath.Base(a.Path))
	}
	if !reflect.DeepEqual(last, []string{"demo", "palworld", "Pal"}) || ancestors[len(ancestors)-1].Mode != 0o755 {
		t.Fatalf("%+v", ancestors)
	}
}

func TestNestedSourceRejectsSymlinkedIntermediateComponent(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "saved", "path", "palworld/Pal/Saved")}, nil)
	outside := filepath.Join(root, "outside")
	must(t, os.MkdirAll(filepath.Join(outside, "Saved"), 0o755))
	must(t, os.Mkdir(filepath.Join(root, "demo", "palworld"), 0o755))
	must(t, os.Symlink(outside, filepath.Join(root, "demo", "palworld", "Pal")))
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	wantKind(t, err, errs.Invalid)
}

func TestSourceReplacementUsesPinnedFdAndFailsSnapshot(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "safe"), "safe")
	outside := filepath.Join(root, "outside")
	write(t, filepath.Join(outside, "secret"), "secret")
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	fake := runnertest.Install(t, &run)
	fake.Handler = func([]string, runner.Options) (runner.Result, error) {
		must(t, os.Rename(payload, filepath.Join(root, "demo", "original")))
		must(t, os.Symlink(outside, payload))
		return runner.Result{}, nil
	}
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	wantKind(t, err, errs.Failed)
	call := fake.Calls[0]
	if !slices.ContainsFunc(call.Argv, func(s string) bool { return strings.HasPrefix(s, "/proc/self/fd/") }) ||
		contains(call.Argv, payload) || len(call.Opts.PassFDs) == 0 {
		t.Fatalf("%+v", call)
	}
}

func TestRequiredSourceDisappearingDuringSyncIsARegularFailure(t *testing.T) {
	root := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(root, "demo", "data"), 0o755))
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	previous := copyPathSource
	copyPathSource = func(string, string, map[string]any, int, unix.Stat_t, string) (string, error) {
		return "", &os.PathError{Op: "open", Path: "x", Err: unix.ENOENT}
	}
	t.Cleanup(func() { copyPathSource = previous })
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	wantKind(t, err, errs.Invalid)
}

func TestFifoAndSocketDoNotFailTheBackupAndAreStaged(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "nested", "kept"), "data")
	must(t, unix.Mkfifo(filepath.Join(payload, "nested", "pipe"), 0o600))
	listener, err := net.Listen("unix", filepath.Join(payload, "sock"))
	if err != nil {
		t.Skipf("cannot create a Unix socket here: %v", err)
	}
	defer listener.Close()
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	quiet(t)
	_, err = EstimatePathSource(noConfig, m, sources(m, "paths")[0], "", 4096)
	must(t, err)
	_, err = syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	staged := filepath.Join(root, "stage", "paths", "data")
	if read(t, filepath.Join(staged, "nested", "kept")) != "data" {
		t.Fatal("content")
	}
	pipe, err1 := os.Lstat(filepath.Join(staged, "nested", "pipe"))
	sock, err2 := os.Lstat(filepath.Join(staged, "sock"))
	if err1 != nil || err2 != nil || pipe.Mode()&os.ModeNamedPipe == 0 || sock.Mode()&os.ModeSocket == 0 {
		t.Fatal(pipe, sock, err1, err2)
	}
}

func TestMountAppearingDuringCopyFailsTheBackup(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	must(t, os.Mkdir(source, 0o755))
	fd, st := openSource(t, source)
	calls := 0
	previous := validateDataMountBoundary
	validateDataMountBoundary = func(string) error {
		calls++
		if calls == 2 {
			return errs.Invalidf("nested mount is not supported")
		}
		return nil
	}
	t.Cleanup(func() { validateDataMountBoundary = previous })
	runnertest.Install(t, &run)
	_, err := copyOpenPathSource(source, filepath.Join(root, "stage"), src("id", "source"), fd, st, "")
	wantKind(t, err, errs.Invalid)
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestPayloadHardlinksArePreservedInsideSnapshot(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(payload, "first"), "shared")
	must(t, os.Link(filepath.Join(payload, "first"), filepath.Join(payload, "second")))
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	var a, b unix.Stat_t
	must(t, unix.Stat(filepath.Join(root, "stage", "paths", "data", "first"), &a))
	must(t, unix.Stat(filepath.Join(root, "stage", "paths", "data", "second"), &b))
	if a.Ino != b.Ino {
		t.Fatal("hard link not preserved")
	}
}

func TestSymlinkSourcesAreArchivedAsLinksWithoutFollowingTargets(t *testing.T) {
	root := t.TempDir()
	stack := filepath.Join(root, "demo")
	write(t, filepath.Join(root, "referent-file"), "secret")
	write(t, filepath.Join(root, "referent-dir", "secret"), "secret")
	must(t, os.MkdirAll(stack, 0o755))
	must(t, os.Symlink(filepath.Join(root, "referent-file"), filepath.Join(stack, "file-link")))
	must(t, os.Symlink(filepath.Join(root, "referent-dir"), filepath.Join(stack, "dir-link")))
	must(t, os.Symlink(filepath.Join(root, "missing"), filepath.Join(stack, "dangling-link")))
	names := []string{"file-link", "dir-link", "dangling-link"}
	var paths []any
	for _, name := range names {
		paths = append(paths, src("id", name, "path", name))
	}
	m := withSources(t, root, paths, nil)
	fake := runnertest.Install(t, &run)
	entries, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	if len(fake.Calls) != 0 {
		t.Fatal("symlinks must not go through rsync", fake.Argvs())
	}
	for i, name := range names {
		archived := filepath.Join(root, "stage", "paths", name, name)
		got, err1 := os.Readlink(archived)
		want, err2 := os.Readlink(filepath.Join(stack, name))
		if entries[i].Type != "symlink" || err1 != nil || err2 != nil || got != want {
			t.Fatal(entries[i], got, want, err1, err2)
		}
	}
}

func TestTopLevelSymlinkTimestampIsPreserved(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "link", "path", "link")}, nil)
	link := filepath.Join(root, "demo", "link")
	must(t, os.Symlink("missing", link))
	ts := unix.NsecToTimespec(1_700_000_000_123_456_789)
	must(t, unix.UtimesNanoAt(unix.AT_FDCWD, link, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW))
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	var a, b unix.Stat_t
	must(t, unix.Lstat(filepath.Join(root, "stage", "paths", "link", "link"), &a))
	must(t, unix.Lstat(link, &b))
	if a.Mtim != b.Mtim {
		t.Fatal(a.Mtim, b.Mtim)
	}
}

func TestOptionalMissingPathIsRecordedAsMissing(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "optional", "path", "missing", "required", false)}, nil)
	entries, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{
		WriterMap: map[string][]string{"optional": {"w1"}},
	})
	must(t, err)
	want := []PathEntry{{ID: "optional", Path: "missing", Present: false, CaptureMethod: "quiesced-copy", Writers: []string{"w1"}}}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("%+v", entries)
	}
}

func TestInventoryTypeIsCapturedByTheSyncOperation(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "demo", "file.txt"), "file")
	must(t, os.Mkdir(filepath.Join(root, "demo", "directory"), 0o755))
	m := withSources(t, root, []any{src("id", "file", "path", "file.txt"), src("id", "directory", "path", "directory")}, nil)
	runnertest.Install(t, &run)
	entries, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{})
	must(t, err)
	for i := range entries {
		if len(entries[i].Ancestors) == 0 {
			t.Fatal("ancestors missing")
		}
		entries[i].Ancestors = nil
	}
	want := []PathEntry{
		{ID: "file", Path: "file.txt", Type: "file", Present: true, CaptureMethod: "quiesced-copy"},
		{ID: "directory", Path: "directory", Type: "directory", Present: true, CaptureMethod: "quiesced-copy"},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("%+v", entries)
	}
}

func TestFinalSyncRemovesSlotWhenOptionalSourceDisappears(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "demo", "data")
	write(t, source, "pre-sync secret")
	stage := filepath.Join(root, "stage")
	m := withSources(t, root, []any{src("id", "data", "path", "data", "required", false)}, nil)
	_, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	must(t, os.Remove(source))
	entries, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	if entries[0].Present || exists(filepath.Join(stage, "paths", "data")) {
		t.Fatalf("%+v", entries)
	}
}

func slotNames(t *testing.T, slot string) []string {
	items, err := os.ReadDir(slot)
	must(t, err)
	var names []string
	for _, item := range items {
		names = append(names, item.Name())
	}
	return names
}

func TestFinalFileSyncReplacesDirectorySlotWithoutStaleFiles(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "demo", "data")
	write(t, filepath.Join(source, "stale-secret.txt"), "secret")
	stage := filepath.Join(root, "stage")
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	_, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	must(t, os.RemoveAll(source))
	write(t, source, "final-file")
	entries, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	slot := filepath.Join(stage, "paths", "data")
	if entries[0].Type != "file" || !reflect.DeepEqual(slotNames(t, slot), []string{"data"}) ||
		read(t, filepath.Join(slot, "data")) != "final-file" {
		t.Fatal(entries, slotNames(t, slot))
	}
}

func TestDirectoryResyncRemovesStaleSlotContent(t *testing.T) {
	root := t.TempDir()
	payload := filepath.Join(root, "demo", "data", "payload.txt")
	write(t, payload, "first")
	stage := filepath.Join(root, "stage")
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	_, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	slot := filepath.Join(stage, "paths", "data")
	write(t, filepath.Join(slot, "stale.txt"), "stale")
	write(t, payload, "second")
	_, err = syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	if exists(filepath.Join(slot, "stale.txt")) || read(t, filepath.Join(slot, "payload.txt")) != "second" {
		t.Fatal(slotNames(t, slot))
	}
}

func TestFinalDirectorySyncDeletesPriorFilePayload(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "demo", "data")
	write(t, source, "pre-sync file")
	stage := filepath.Join(root, "stage")
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	_, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	must(t, os.Remove(source))
	write(t, filepath.Join(source, "final.txt"), "final")
	entries, err := syncPaths(t, m, stage, SyncOptions{})
	must(t, err)
	slot := filepath.Join(stage, "paths", "data")
	if entries[0].Type != "directory" || !reflect.DeepEqual(slotNames(t, slot), []string{"final.txt"}) {
		t.Fatal(entries, slotNames(t, slot))
	}
}

func TestBeforeCopyRunsPerSourceAndItsErrorStopsTheSync(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "demo", "a"), "a")
	m := withSources(t, root, []any{src("id", "a", "path", "a"), src("id", "b", "path", "a")}, nil)
	runnertest.Install(t, &run)
	var seen []string
	_, err := syncPaths(t, m, filepath.Join(root, "stage"), SyncOptions{BeforeCopy: func(source map[string]any) error {
		seen = append(seen, str(source["id"]))
		if len(seen) == 2 {
			return errs.Failedf("insufficient backup staging space")
		}
		return nil
	}})
	wantKind(t, err, errs.Failed)
	if !reflect.DeepEqual(seen, []string{"a", "b"}) {
		t.Fatal(seen)
	}
}

func TestValidatePathPayloads(t *testing.T) {
	root := t.TempDir()
	m := withSources(t, root, []any{src("id", "data", "path", "missing")}, nil)
	wantKind(t, ValidatePathPayloads(noConfig, m, false), errs.Invalid)
	must(t, ValidatePathPayloads(noConfig, m, true))
	must(t, os.Mkdir(filepath.Join(root, "demo", "missing"), 0o755))
	must(t, ValidatePathPayloads(noConfig, m, false))
}

func TestOnlyBestEffortCopiesAcceptVanishedFiles(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	write(t, filepath.Join(root, "demo", "data", "file"), "x")
	m := withSources(t, root, []any{src("id", "data", "path", "data")}, nil)
	for method, ok := range map[string]bool{"best-effort": true, "quiesced-copy": false} {
		fake := runnertest.Install(t, &run)
		fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"rsync"}, ReturnCode: 24})
		_, err := SyncPaths(noConfig, m, filepath.Join(root, method), SyncOptions{CaptureMethods: map[string]string{"data": method}})
		if (err == nil) != ok {
			t.Errorf("%s: %v", method, err)
		}
	}
	for stderr, ok := range map[string]bool{
		"du: cannot access '/src/a': No such file or directory\n": true, "du: cannot read '/src/a': I/O error\n": false, "": false,
	} {
		fake := runnertest.Install(t, &run)
		fake.Push(runner.Result{}, &runner.CommandError{Cmd: []string{"du"}, ReturnCode: 1, Stdout: "4096\t/src\n", Stderr: stderr})
		if result, err := runDu([]string{"du"}); (err == nil) != ok || ok && result.Stdout != "4096\t/src\n" {
			t.Errorf("%q: %v", stderr, err)
		}
	}
}
