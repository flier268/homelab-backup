package restore

// Tests of restorePathSource on real temporary trees with real rsync.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/stdio"
)

// quiet swaps stdout/stderr for the test and returns the buffers.
func quiet(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	return &out, &errOut
}

// pathInventory returns an inventory holding entries.
func pathInventory(entries ...inventory.InventoryPathModel) *Inventory {
	return &Inventory{Version: 1, Service: "demo", Paths: entries}
}

func dirEntry(id, path string) inventory.InventoryPathModel {
	return inventory.InventoryPathModel{ID: id, Path: path, Type: "directory", Present: true}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// realRun records the calls and runs them for real.
func realRun(t *testing.T) *runnertest.Fake {
	fake := runnertest.Install(t, &run)
	fake.Handler = runner.Run
	return fake
}

func manifestFor(dir string) map[string]any { return map[string]any{"_dir": dir} }

func TestExistingDirectoryTargetRejectsNestedMountBeforeRsync(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	target := filepath.Join(base, "live")
	mkdirs(t, filepath.Join(restored, "paths", "saved"), target)
	previous := validateDataMountBoundary
	validateDataMountBoundary = func(string) error {
		return errs.Invalidf("nested mount is not supported: %s", filepath.Join(target, "cache"))
	}
	t.Cleanup(func() { validateDataMountBoundary = previous })
	fake := runnertest.Install(t, &run)
	source := map[string]any{"id": "saved", "path": target}
	err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{})
	if !errs.Is(err, errs.Invalid) {
		t.Fatalf("err = %v, want ValueError", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("rsync ran: %v", fake.Argvs())
	}
}

func TestExistingDirectoryRestoreStaysOnOneFilesystem(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	target := filepath.Join(base, "live")
	mkdirs(t, filepath.Join(restored, "paths", "saved"), target)
	fake := runnertest.Install(t, &run)
	source := map[string]any{"id": "saved", "path": target}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fake.Calls[len(fake.Calls)-1].Argv, "--one-file-system") {
		t.Fatalf("argv %v lacks --one-file-system", fake.Calls[0].Argv)
	}
}

func TestExistingNestedTargetMayBeInsideContainerOwnedDataTree(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "saved")
	dataRoot := filepath.Join(base, "palworld")
	target := filepath.Join(dataRoot, "Pal", "Saved")
	mkdirs(t, staged, target)
	writeFile(t, filepath.Join(staged, "world.sav"), "snapshot")
	writeFile(t, filepath.Join(target, "world.sav"), "old")
	for _, dir := range []string{dataRoot, filepath.Join(dataRoot, "Pal")} {
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	source := map[string]any{"id": "saved", "path": target}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(target, "world.sav")); got != "snapshot" {
		t.Fatalf("world.sav = %q", got)
	}
}

func TestRestoreKeepsWritingToPinnedTargetAfterParentSwap(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "saved")
	parent := filepath.Join(base, "palworld", "Pal")
	target := filepath.Join(parent, "Saved")
	victim := filepath.Join(base, "victim")
	mkdirs(t, staged, target, filepath.Join(victim, "Saved"))
	writeFile(t, filepath.Join(staged, "world.sav"), "snapshot")
	writeFile(t, filepath.Join(victim, "Saved", "world.sav"), "victim")
	fake := runnertest.Install(t, &run)
	swapped := false
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		if !swapped {
			swapped = true
			if err := os.Rename(parent, filepath.Join(base, "palworld", "Pal-moved")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, parent); err != nil {
				t.Fatal(err)
			}
		}
		return runner.Run(argv, opts)
	}
	source := map[string]any{"id": "saved", "path": target}
	err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(base, "palworld", "Pal-moved", "Saved", "world.sav")); got != "snapshot" {
		t.Fatalf("pinned target = %q", got)
	}
	if got := readText(t, filepath.Join(victim, "Saved", "world.sav")); got != "victim" {
		t.Fatalf("victim = %q", got)
	}
}

func TestRebuildRecreatesMissingDataAncestorsWithSnapshotMode(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "saved")
	mkdirs(t, staged)
	writeFile(t, filepath.Join(staged, "world.sav"), "snapshot")
	target := filepath.Join(base, "palworld", "Pal", "Saved")
	uid, gid := int64(os.Geteuid()), int64(os.Getegid())
	entry := dirEntry("saved", target)
	entry.Ancestors = []inventory.InventoryAncestorModel{
		{Path: "palworld", UID: uid, GID: gid, Mode: 0o750},
		{Path: "palworld/Pal", UID: uid, GID: gid, Mode: 0o770},
	}
	source := map[string]any{"id": "saved", "path": target}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(entry), pathRestoreOptions{Rebuild: true}); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{
		filepath.Join(base, "palworld"): 0o750, filepath.Join(base, "palworld", "Pal"): 0o770,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Fatalf("%s mode %o, want %o", path, info.Mode().Perm(), mode)
		}
	}
	if got := readText(t, filepath.Join(target, "world.sav")); got != "snapshot" {
		t.Fatalf("world.sav = %q", got)
	}
}

func TestRebuildOldSnapshotRefusesToGuessMissingAncestorOwner(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	mkdirs(t, filepath.Join(restored, "paths", "saved"))
	target := filepath.Join(base, "palworld", "Pal", "Saved")
	source := map[string]any{"id": "saved", "path": target}
	err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{Rebuild: true})
	if !errs.Is(err, errs.Failed) {
		t.Fatalf("err = %v, want RuntimeError", err)
	}
	if lexists(filepath.Join(base, "palworld")) {
		t.Fatal("ancestor was created")
	}
}

func TestRebuildDirectoryIsNotPublishedUntilRsyncSucceeds(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "saved")
	target := filepath.Join(base, "palworld", "Saved")
	mkdirs(t, staged, target)
	writeFile(t, filepath.Join(staged, "world.sav"), "snapshot")
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, opts runner.Options) (runner.Result, error) {
		writeFile(t, fmt.Sprintf("/proc/self/fd/%d/partial", opts.PassFDs[0]), "partial")
		return runner.Result{}, errs.Failedf("rsync failed")
	}
	source := map[string]any{"id": "saved", "path": target}
	err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{Rebuild: true})
	if !errs.Is(err, errs.Failed) {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("target has %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Dir(target)); len(entries) != 1 {
		t.Fatalf("temporary left behind: %v", entries)
	}
}

func TestMissingPresentPathIsRejected(t *testing.T) {
	quiet(t)
	for _, req := range []any{nil, false} {
		dir := t.TempDir()
		root := filepath.Join(dir, "restore")
		mkdirs(t, root)
		target := filepath.Join(dir, "target")
		source := map[string]any{"id": "data", "path": target}
		if req != nil {
			source["required"] = req
		}
		err := restorePathSource(manifestFor(dir), root, source, pathInventory(dirEntry("data", target)), pathRestoreOptions{Direct: true})
		if !errs.Is(err, errs.Failed) {
			t.Fatalf("required=%v: err = %v", req, err)
		}
	}
}

func TestInventoryMarksAbsentOptionalPathWithoutGuessingItsType(t *testing.T) {
	quiet(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "restore")
	mkdirs(t, root)
	target := filepath.Join(dir, "target")
	source := map[string]any{"id": "data", "path": target, "required": false}
	fake := runnertest.Install(t, &run)
	inv := pathInventory(inventory.InventoryPathModel{ID: "data", Path: target, Type: "file"})
	if err := restorePathSource(manifestFor(dir), root, source, inv, pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("ran %v", fake.Argvs())
	}
}

func TestHardlinksAreRebuiltOnlyInsideDestinationPayload(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "data")
	target := filepath.Join(base, "live")
	mkdirs(t, staged, target)
	writeFile(t, filepath.Join(staged, "first"), "snapshot")
	if err := os.Link(filepath.Join(staged, "first"), filepath.Join(staged, "second")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "sentinel")
	writeFile(t, outside, "outside")
	if err := os.Link(outside, filepath.Join(target, "first")); err != nil {
		t.Fatal(err)
	}
	source := map[string]any{"id": "data", "path": target}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("data", target)), pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, outside); got != "outside" {
		t.Fatalf("outside = %q", got)
	}
	first, _ := os.Stat(filepath.Join(target, "first"))
	second, _ := os.Stat(filepath.Join(target, "second"))
	sentinel, _ := os.Stat(outside)
	if !os.SameFile(first, second) || os.SameFile(first, sentinel) {
		t.Fatal("hardlinks not rebuilt inside the payload")
	}
}

func TestExistingDirectoryRestoreReplacesSameSizeSameMtimeAndLeavesExternalHardlinkUntouched(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "data")
	target := filepath.Join(base, "live")
	mkdirs(t, staged, target)

	mtime := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	stagedFirst := filepath.Join(staged, "first")
	stagedSecond := filepath.Join(staged, "second")
	stagedSolo := filepath.Join(staged, "solo")
	writeFile(t, stagedFirst, "snapshot")
	if err := os.Link(stagedFirst, stagedSecond); err != nil {
		t.Fatal(err)
	}
	writeFile(t, stagedSolo, "snapshot")
	hasXattr := true
	for _, p := range []string{stagedFirst, stagedSolo} {
		if err := os.Chmod(p, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := unix.Lsetxattr(p, "user.snap", []byte("trusted"), 0); err == unix.ENOTSUP || err == unix.EOPNOTSUPP {
			hasXattr = false
		} else if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	outside := filepath.Join(base, "sentinel")
	writeFile(t, outside, "untruste")
	if err := os.Chmod(outside, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(outside, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(target, "first")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(target, "second")); err != nil {
		t.Fatal(err)
	}
	soloPath := filepath.Join(target, "solo")
	writeFile(t, soloPath, "untruste")
	if err := os.Chmod(soloPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(soloPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	oldSoloInfo, err := os.Lstat(soloPath)
	if err != nil {
		t.Fatal(err)
	}

	source := map[string]any{"id": "data", "path": target}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("data", target)), pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"first", "second", "solo"} {
		p := filepath.Join(target, name)
		if got := readText(t, p); got != "snapshot" {
			t.Fatalf("%s content = %q, want snapshot", name, got)
		}
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o750 {
			t.Fatalf("%s mode = %o, want 750", name, info.Mode().Perm())
		}
		if hasXattr {
			if got := xattrsOf(t, p)["user.snap"]; got != "trusted" {
				t.Fatalf("%s xattr user.snap = %q, want trusted", name, got)
			}
		}
	}
	firstInfo, _ := os.Lstat(filepath.Join(target, "first"))
	secondInfo, _ := os.Lstat(filepath.Join(target, "second"))
	soloInfo, _ := os.Lstat(soloPath)
	outsideInfo, _ := os.Lstat(outside)
	if !os.SameFile(firstInfo, secondInfo) || os.SameFile(firstInfo, outsideInfo) {
		t.Fatal("restored hardlinks should share a new inode separate from outside")
	}
	if os.SameFile(soloInfo, oldSoloInfo) {
		t.Fatal("solo kept the pre-restore inode despite --ignore-times")
	}
	if got := readText(t, outside); got != "untruste" {
		t.Fatalf("outside content = %q, want untruste", got)
	}
	if outsideInfo.Mode().Perm() != 0o600 {
		t.Fatalf("outside mode = %o, want 600", outsideInfo.Mode().Perm())
	}
	if hasXattr {
		if _, ok := xattrsOf(t, outside)["user.snap"]; ok {
			t.Fatal("outside received snapshot xattr")
		}
	}
	for _, dir := range []string{base, target} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".backupctl-restore-") {
				t.Fatalf("temporary left behind in %s: %s", dir, entry.Name())
			}
		}
	}
}

func TestExistingDirectoryRestoreCleansTempDirOnFailure(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	target := filepath.Join(base, "live")
	mkdirs(t, filepath.Join(restored, "paths", "saved"), target)
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{}, errs.Failedf("rsync failed"))

	source := map[string]any{"id": "saved", "path": target}
	err := restorePathSource(manifestFor(base), restored, source, pathInventory(dirEntry("saved", target)), pathRestoreOptions{})
	if !errs.Is(err, errs.Failed) {
		t.Fatalf("err = %v", err)
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(fake.Calls))
	}
	call := fake.Calls[0]
	if len(call.Opts.PassFDs) != 2 {
		t.Fatalf("PassFDs = %v, want 2 descriptors", call.Opts.PassFDs)
	}
	if !slices.Contains(call.Argv, "--ignore-times") {
		t.Fatalf("argv %v lacks --ignore-times", call.Argv)
	}
	if !slices.ContainsFunc(call.Argv, func(a string) bool { return strings.HasPrefix(a, "--temp-dir=/proc/self/fd/") }) {
		t.Fatalf("argv %v lacks --temp-dir=/proc/self/fd/...", call.Argv)
	}
	for _, dir := range []string{base, target} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".backupctl-restore-") {
				t.Fatalf("temporary left behind in %s: %s", dir, entry.Name())
			}
		}
	}
}

func TestPathRestoreFiltersArePassedAndPreserveOtherData(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	root := filepath.Join(base, "restore")
	staged := filepath.Join(root, "paths", "data")
	target := filepath.Join(base, "target")
	mkdirs(t, filepath.Join(staged, "world"), filepath.Join(target, "world", "cache", "empty-dir"),
		filepath.Join(target, "junk"), filepath.Join(target, "junk-empty"))
	writeFile(t, filepath.Join(staged, "world", "current.dat"), "snapshot")
	writeFile(t, filepath.Join(target, "world", "stale.dat"), "stale")
	writeFile(t, filepath.Join(target, "world", "cache", "keep.bin"), "cache")
	writeFile(t, filepath.Join(target, "junk", "keep.txt"), "local")
	source := map[string]any{"id": "data", "path": target,
		"include": []any{"world/**"}, "exclude": []any{"world/cache/**"}}
	fake := realRun(t)
	if err := restorePathSource(manifestFor(base), root, source, pathInventory(dirEntry("data", target)), pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}
	argv := fake.Calls[len(fake.Calls)-1].Argv
	if !slices.Contains(argv, "--exclude") || !slices.Contains(argv, "world/cache/**") {
		t.Fatalf("argv %v lacks the exclude filter", argv)
	}
	if got := readText(t, filepath.Join(target, "world", "current.dat")); got != "snapshot" {
		t.Fatalf("current.dat = %q", got)
	}
	if lexists(filepath.Join(target, "world", "stale.dat")) {
		t.Fatal("stale.dat survived")
	}
	if readText(t, filepath.Join(target, "world", "cache", "keep.bin")) != "cache" ||
		readText(t, filepath.Join(target, "junk", "keep.txt")) != "local" ||
		!isRealDir(filepath.Join(target, "junk-empty")) || !isRealDir(filepath.Join(target, "world", "cache", "empty-dir")) {
		t.Fatal("unmanaged data was not preserved")
	}
}

func TestRebuildDoesNotReapplyPathFilters(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	root := filepath.Join(base, "restore")
	staged := filepath.Join(root, "paths", "data")
	mkdirs(t, staged)
	writeFile(t, filepath.Join(staged, "selected.txt"), "snapshot")
	target := filepath.Join(base, "target")
	source := map[string]any{"id": "data", "path": target,
		"include": []any{"selected.txt"}, "exclude": []any{"cache/**"}}
	fake := realRun(t)
	if err := restorePathSource(manifestFor(base), root, source, pathInventory(dirEntry("data", target)), pathRestoreOptions{Rebuild: true}); err != nil {
		t.Fatal(err)
	}
	argv := fake.Calls[len(fake.Calls)-1].Argv
	if slices.Contains(argv, "--include") || slices.Contains(argv, "--exclude") {
		t.Fatalf("rebuild applied filters: %v", argv)
	}
	if got := readText(t, filepath.Join(target, "selected.txt")); got != "snapshot" {
		t.Fatalf("selected.txt = %q", got)
	}
}

func TestFileSourceUsesSnapshotInventoryName(t *testing.T) {
	quiet(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "restore")
	staged := filepath.Join(root, "paths", "env")
	mkdirs(t, staged)
	oldFile := filepath.Join(staged, "old.env")
	writeFile(t, oldFile, "secret")
	target := filepath.Join(dir, "new.env")
	source := map[string]any{"id": "env", "path": target}
	fake := realRun(t)
	inv := pathInventory(inventory.InventoryPathModel{ID: "env", Path: "old.env", Type: "file", Present: true})
	if err := restorePathSource(manifestFor(dir), root, source, inv, pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}
	argv := fake.Calls[len(fake.Calls)-1].Argv
	if argv[len(argv)-2] != oldFile {
		t.Fatalf("rsync source %q, want %q", argv[len(argv)-2], oldFile)
	}
	if got := readText(t, target); got != "secret" {
		t.Fatalf("target = %q", got)
	}
}

func TestTypeChangesReplaceTargetWithoutFollowingSymlinks(t *testing.T) {
	quiet(t)
	cases := []struct {
		name, kind, artifact string
		setup                func(t *testing.T, target, victim string)
	}{
		{"file-over-directory", "file", "payload.txt", func(t *testing.T, target, _ string) {
			mkdirs(t, target)
			writeFile(t, filepath.Join(target, "stale.txt"), "stale")
		}},
		{"directory-over-file", "directory", "data", func(t *testing.T, target, _ string) {
			writeFile(t, target, "stale")
		}},
		{"file-over-symlink", "file", "payload.txt", func(t *testing.T, target, victim string) {
			if err := os.Symlink(victim, target); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink-over-symlink", "symlink", "old-link", func(t *testing.T, target, victim string) {
			if err := os.Symlink(victim, target); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "restore")
			staged := filepath.Join(root, "paths", "data")
			mkdirs(t, staged)
			if tc.kind == "symlink" {
				if err := os.Symlink("../missing-target", filepath.Join(staged, "old-link")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFile(t, filepath.Join(staged, "payload.txt"), "snapshot")
			}
			victim := filepath.Join(dir, "victim")
			mkdirs(t, victim)
			writeFile(t, filepath.Join(victim, "keep-me"), "important")
			target := filepath.Join(dir, "live-target")
			tc.setup(t, target, victim)
			source := map[string]any{"id": "data", "path": target}
			inv := pathInventory(inventory.InventoryPathModel{ID: "data", Path: tc.artifact, Type: tc.kind, Present: true})
			if err := restorePathSource(manifestFor(dir), root, source, inv, pathRestoreOptions{Direct: true}); err != nil {
				t.Fatal(err)
			}
			switch tc.kind {
			case "file":
				if !isRegular(target) || readText(t, target) != "snapshot" {
					t.Fatal("target is not the restored file")
				}
			case "directory":
				if !isRealDir(target) || readText(t, filepath.Join(target, "payload.txt")) != "snapshot" {
					t.Fatal("target is not the restored directory")
				}
			case "symlink":
				if link, err := os.Readlink(target); err != nil || link != "../missing-target" {
					t.Fatalf("link = %q, %v", link, err)
				}
			}
			if readText(t, filepath.Join(victim, "keep-me")) != "important" {
				t.Fatal("followed the live symlink")
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 3 {
				t.Fatalf("leftovers in %s: %v", dir, entries)
			}
		})
	}
}
