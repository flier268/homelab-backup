package security

// Ports of tests/test_security.py, in the same order, plus the
// security-level cases of tests/test_config.py and tests/test_restore_apply.py.

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
)

func record(mountPoint, filesystem string, mountID int) MountRecord {
	return MountRecord{
		MountID: mountID, ParentID: 0, Device: "8:1", FilesystemRoot: "/",
		MountPoint: parsePath(mountPoint).String(), FilesystemType: filesystem,
		Source: "/dev/test",
	}
}

// MountPolicyTests

func TestNoFilesystemTypeIsBlocked(t *testing.T) {
	for _, filesystem := range []string{"ext4", "btrfs", "xfs", "zfs", "nfs", "fuse", "ntfs3"} {
		anchor, err := ValidateMountBoundary("/srv/data", []MountRecord{record("/", filesystem, 1)})
		if err != nil {
			t.Fatalf("%s: %v", filesystem, err)
		}
		if anchor.FilesystemType != filesystem {
			t.Errorf("%s: anchor %+v", filesystem, anchor)
		}
	}
}

func TestSameDeviceBindMountBelowPayloadIsRejected(t *testing.T) {
	records := []MountRecord{record("/", "ext4", 1), record("/srv/data/app/cache", "ext4", 2)}
	wantError(t, ValidateDataMountBoundary("/srv/data", records), errs.ValueError, "nested mount")
}

func TestDataPathMayItselfBeAMountPoint(t *testing.T) {
	records := []MountRecord{record("/", "ext4", 1), record("/mnt/media", "ntfs3", 2)}
	if err := ValidateDataMountBoundary("/mnt/media", records); err != nil {
		t.Fatal(err)
	}
}

func TestControlRootAcceptsAnyFilesystemAndRejectsNestedMount(t *testing.T) {
	root := tempDir(t)
	if _, err := ValidateControlRoot(root, ControlRootOptions{Records: []MountRecord{record("/", "nfs", 1)}}); err != nil {
		t.Fatal(err)
	}
	nested := []MountRecord{record("/", "ext4", 1), record(filepath.Join(root, "nested"), "ext4", 2)}
	_, err := ValidateControlRoot(root, ControlRootOptions{Records: nested})
	wantError(t, err, errs.ValueError, "nested mount")
}

// ControlPathPermissionTests

func patchComponents(t *testing.T, paths ...string) {
	t.Helper()
	previous := components
	components = func(string) ([]string, error) { return paths, nil }
	t.Cleanup(func() { components = previous })
}

func patchLstat(t *testing.T, st unix.Stat_t) {
	t.Helper()
	previous := lstat
	lstat = func(string) (unix.Stat_t, error) { return st, nil }
	t.Cleanup(func() { lstat = previous })
}

func patchGeteuid(t *testing.T, uid int) {
	t.Helper()
	previous := geteuid
	geteuid = func() int { return uid }
	t.Cleanup(func() { geteuid = previous })
}

func TestWritableSharedAncestorDoesNotSuggestChmod(t *testing.T) {
	shared := "/tmp"
	target := shared + "/homelab-backup"
	patchComponents(t, shared, target)
	patchLstat(t, unix.Stat_t{Mode: unix.S_IFDIR | 0o1777, Uid: 0})
	patchGeteuid(t, 0)
	_, err := ValidateControlDirectory(target, ControlDirectoryOptions{})
	wantError(t, err, errs.ValueError, "")
	r := remediable(t, err)
	if r.SuggestedCommand != nil {
		t.Errorf("suggested command %q", r.SuggestedCommand)
	}
	if !strings.Contains(r.SuggestedAction, shared) {
		t.Errorf("suggested action %q", r.SuggestedAction)
	}
}

func TestUserOwnedSharedAncestorDoesNotSuggestChown(t *testing.T) {
	shared := "/home/alice"
	target := shared + "/homelab-backup"
	patchComponents(t, shared, target)
	patchLstat(t, unix.Stat_t{Mode: unix.S_IFDIR | 0o755, Uid: 1000})
	patchGeteuid(t, 0)
	_, err := ValidateControlDirectory(target, ControlDirectoryOptions{})
	wantError(t, err, errs.ValueError, "")
	r := remediable(t, err)
	if r.SuggestedCommand != nil {
		t.Errorf("suggested command %q", r.SuggestedCommand)
	}
	if !strings.Contains(r.SuggestedAction, shared) {
		t.Errorf("suggested action %q", r.SuggestedAction)
	}
}

func TestWritableControlFileProvidesASafeChmodCommand(t *testing.T) {
	// Python patches validate_control_directory; the private temporary
	// directory passes it as is when not root.
	skipIfRoot(t)
	path := filepath.Join(tempDir(t), "secret with spaces")
	writeFile(t, path, "secret", 0o666)
	_, err := ValidateControlFile(path, ValidateControlFileOptions{})
	wantError(t, err, errs.ValueError, "")
	r := remediable(t, err)
	if want := []string{"sudo", "chmod", "go-w", "--", path}; !reflect.DeepEqual(r.SuggestedCommand, want) {
		t.Errorf("suggested command %q, want %q", r.SuggestedCommand, want)
	}
}

func TestWritableControlDirectoryRequiresManualReview(t *testing.T) {
	path := filepath.Join(tempDir(t), "writable")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatal(err)
	}
	patchComponents(t, path)
	_, err := ValidateControlDirectory(path, ControlDirectoryOptions{})
	wantError(t, err, errs.ValueError, "")
	r := remediable(t, err)
	if r.SuggestedCommand != nil {
		t.Errorf("suggested command %q", r.SuggestedCommand)
	}
	if !strings.Contains(r.SuggestedAction, path) {
		t.Errorf("suggested action %q", r.SuggestedAction)
	}
}

// SourceTreePolicyTests

func TestBtrfsNestedSubvolumeIsRejected(t *testing.T) {
	payload := filepath.Join(tempDir(t), "payload")
	if err := os.Mkdir(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(payload, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	patchGeteuid(t, 0)
	// Python also patches validate_data_mount_boundary; the temporary
	// directory has no nested mounts, so the real check passes.
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{ReturnCode: 0, Stdout: "ID 257 path child\n"}, nil)
	err = ValidateSourceTree(fd, payload, "btrfs", nil)
	wantError(t, err, errs.ValueError, "nested Btrfs")
	call := fake.Calls[0]
	wantArgv := []string{"btrfs", "subvolume", "list", "-o", "/proc/self/fd/" + strconv.Itoa(fd)}
	if !reflect.DeepEqual(call.Argv, wantArgv) {
		t.Errorf("argv %q, want %q", call.Argv, wantArgv)
	}
	if !call.Opts.Quiet || !call.Opts.Capture || !call.Opts.NoCheck || !reflect.DeepEqual(call.Opts.PassFDs, []int{fd}) {
		t.Errorf("options %+v", call.Opts)
	}
	if call.ChildArgv[4] != "/proc/self/fd/3" {
		t.Errorf("child argv %q", call.ChildArgv)
	}
}

func TestSymlinkedPathComponentIsRejected(t *testing.T) {
	root := tempDir(t)
	if err := os.MkdirAll(filepath.Join(root, "real", "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	fd, metadata, err := OpenDataPath(filepath.Join(root, "real", "data"))
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
	if !isMode(metadata.Mode, unix.S_IFDIR) {
		t.Errorf("mode %o", metadata.Mode)
	}
	_, _, err = OpenDataPath(filepath.Join(root, "link", "data"))
	wantError(t, err, errs.ValueError, "not a real directory")
	err = ValidateDataParent(filepath.Join(root, "link", "data", "leaf"), false)
	wantError(t, err, errs.ValueError, "not a real directory")
	_, _, err = OpenDataParent(filepath.Join(root, "link", "data", "leaf"), OpenDataParentOptions{})
	wantError(t, err, errs.ValueError, "not a real directory")
}

// RuntimeCredentialTests.test_restic_environment_requires_protected_regular_credentials
// exercises common.restic_env (a later package); its security part is the
// protected regular-file check below.

func TestResticCredentialsRequireProtectedRegularFiles(t *testing.T) {
	skipIfRoot(t)
	root := tempDir(t)
	password := filepath.Join(root, "password")
	rclone := filepath.Join(root, "rclone.conf")
	for _, path := range []string{password, rclone} {
		writeFile(t, path, "secret", 0o600)
	}
	if got, err := ValidateControlFile(password, ValidateControlFileOptions{}); err != nil || got != password {
		t.Fatalf("%q, %v", got, err)
	}
	if err := os.Chmod(password, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := ValidateControlFile(password, ValidateControlFileOptions{})
	wantError(t, err, errs.ValueError, "group/world writable")
	if err := os.Remove(password); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rclone, password); err != nil {
		t.Fatal(err)
	}
	_, err = ValidateControlFile(password, ValidateControlFileOptions{})
	wantError(t, err, errs.ValueError, "regular file")
}

// DataPathTests

func TestContainerOwnedAncestorsAreAllowed(t *testing.T) {
	trusted := filepath.Join(tempDir(t), "data")
	saved := filepath.Join(trusted, "palworld", "Pal", "Saved")
	if err := os.MkdirAll(saved, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(saved, "world.sav"), "world", 0o644)
	for _, dir := range []string{filepath.Join(trusted, "palworld"), filepath.Join(trusted, "palworld", "Pal")} {
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	fd, metadata, err := OpenDataPath(saved)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if !isMode(metadata.Mode, unix.S_IFDIR) {
		t.Errorf("mode %o", metadata.Mode)
	}
}

func TestIntermediateSymlinkIsRejected(t *testing.T) {
	root := tempDir(t)
	trusted := filepath.Join(root, "data")
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(trusted, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(outside, "Saved"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(trusted, "palworld")); err != nil {
		t.Fatal(err)
	}
	_, _, err := OpenDataPath(filepath.Join(trusted, "palworld", "Saved"))
	wantError(t, err, errs.ValueError, "real directory")
}

func TestFilesystemRootIsNotADataPath(t *testing.T) {
	_, _, err := OpenDataPath("/")
	wantError(t, err, errs.ValueError, "filesystem root")
}

// AtomicPublicationTests

func TestPublishCallbackRunsBeforeParentFsyncFailure(t *testing.T) {
	root := tempDir(t)
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	writeFile(t, source, "snapshot", 0o644)
	var events []FileIdentity
	calls := 0
	previous := fsync
	fsync = func(fd int) error {
		calls++
		if calls == 2 {
			return errs.New(errs.OSError, "late fsync failure")
		}
		return previous(fd)
	}
	t.Cleanup(func() { fsync = previous })
	_, err := AtomicCopyFile(source, target, AtomicCopyOptions{
		RequireAbsent: true,
		OnPublish: func(identity FileIdentity) error {
			events = append(events, identity)
			return nil
		},
	})
	wantError(t, err, errs.OSError, "late fsync")
	st := stat(t, target)
	if len(events) != 1 || events[0] != (FileIdentity{Dev: uint64(st.Dev), Ino: st.Ino}) {
		t.Fatalf("events %+v, target %d:%d", events, st.Dev, st.Ino)
	}
}

func TestRequireAbsentPublishDoesNotOverwriteRacingTarget(t *testing.T) {
	root := tempDir(t)
	source := filepath.Join(root, "source")
	target := filepath.Join(root, "target")
	writeFile(t, source, "snapshot", 0o644)
	previous := linkat
	linkat = func(olddirfd int, oldpath string, newdirfd int, newpath string, flags int) error {
		writeFile(t, target, "concurrent", 0o644)
		return previous(olddirfd, oldpath, newdirfd, newpath, flags)
	}
	t.Cleanup(func() { linkat = previous })
	_, err := AtomicCopyFile(source, target, AtomicCopyOptions{RequireAbsent: true})
	wantError(t, err, errs.FileExistsError, "File exists")
	if content, _ := os.ReadFile(target); string(content) != "concurrent" {
		t.Fatalf("target %q", content)
	}
}

func TestJSONFsyncsFileBeforeReplaceAndParentAfter(t *testing.T) {
	target := filepath.Join(tempDir(t), "state.json")
	var events []string
	previousFsync, previousRename := fsync, renameat
	fsync = func(fd int) error {
		events = append(events, "fsync")
		return previousFsync(fd)
	}
	renameat = func(olddirfd int, oldpath string, newdirfd int, newpath string) error {
		events = append(events, "replace")
		return previousRename(olddirfd, oldpath, newdirfd, newpath)
	}
	t.Cleanup(func() { fsync, renameat = previousFsync, previousRename })
	if err := AtomicWriteJSON(target, NewJSONObject("ok", true)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"fsync", "replace", "fsync"}; !slices.Equal(events, want) {
		t.Fatalf("events %q, want %q", events, want)
	}
}

func TestReplaceFailurePreservesOldJSON(t *testing.T) {
	dir := tempDir(t)
	target := filepath.Join(dir, "state.json")
	writeFile(t, target, "{\"old\": true}\n", 0o600)
	previous := renameat
	renameat = func(int, string, int, string) error { return errs.New(errs.OSError, "injected failure") }
	t.Cleanup(func() { renameat = previous })
	err := AtomicWriteJSON(target, NewJSONObject("old", false))
	wantError(t, err, errs.OSError, "injected")
	if content, _ := os.ReadFile(target); string(content) != "{\"old\": true}\n" {
		t.Fatalf("target %q", content)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %q", leftovers)
	}
}

// DockerWriterTests

func dockerUsers(t *testing.T, targets, volumes []string, inspect string) []string {
	t.Helper()
	fake := runnertest.Install(t, &run)
	fake.Push(runner.Result{ReturnCode: 0, Stdout: "container\n"}, nil)
	fake.Push(runner.Result{ReturnCode: 0, Stdout: inspect}, nil)
	users, err := DockerMountUsers(targets, volumes, DockerMountUsersOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"docker", "ps", "-q"}, {"docker", "inspect", "container"}}
	if !reflect.DeepEqual(fake.Argvs(), want) {
		t.Errorf("argv %q", fake.Argvs())
	}
	for _, call := range fake.Calls {
		if !call.Opts.Quiet || !call.Opts.Capture || !call.Opts.NoCheck {
			t.Errorf("options %+v", call.Opts)
		}
	}
	return users
}

func TestWritableParentBindIsAWriterForNestedTarget(t *testing.T) {
	users := dockerUsers(t, []string{"/srv/stacks/Palworld/palworld/Pal/Saved"}, nil, `[{
	  "Id": "container",
	  "Mounts": [
	    {"Type": "bind", "Source": "/srv/stacks/Palworld/palworld", "RW": true}
	  ]
	}]`)
	if !reflect.DeepEqual(users, []string{"container"}) {
		t.Fatalf("users %q", users)
	}
}

func TestWritableChildBindIsAWriterForParentTarget(t *testing.T) {
	users := dockerUsers(t, []string{"/srv/data/app"}, nil, `[{
	  "Id": "container",
	  "Mounts": [
	    {"Type": "bind", "Source": "/srv/data/app/cache", "RW": true}
	  ]
	}]`)
	if !reflect.DeepEqual(users, []string{"container"}) {
		t.Fatalf("users %q", users)
	}
}

func TestReadonlyBindAndVolumeMountsAreNotWriters(t *testing.T) {
	users := dockerUsers(t, []string{"/srv/data/app"}, []string{"demo_data"}, `[{
	  "Id": "container",
	  "Mounts": [
	    {"Type": "bind", "Source": "/srv/data/app", "RW": false},
	    {"Type": "volume", "Name": "demo_data", "RW": false}
	  ]
	}]`)
	if len(users) != 0 {
		t.Fatalf("users %q", users)
	}
}

// tests/test_config.py: test_global_config_symlink_is_rejected and
// test_group_writable_global_config_is_rejected go through config.cfg ->
// load_yaml -> read_control_text; this is the read_control_text part
// (config turns these errors into SystemExit).

func TestGlobalConfigSymlinkIsRejected(t *testing.T) {
	skipIfRoot(t)
	root := tempDir(t)
	target := filepath.Join(root, "target.yaml")
	writeFile(t, target, "version: 1\n", 0o600)
	configPath := filepath.Join(root, "config.yaml")
	if err := os.Symlink(target, configPath); err != nil {
		t.Fatal(err)
	}
	_, err := ReadControlText(configPath, ControlFileOptions{})
	wantExactError(t, err, errs.ValueError, "control file must be a regular file: "+configPath)
}

func TestGroupWritableGlobalConfigIsRejected(t *testing.T) {
	skipIfRoot(t)
	configPath := filepath.Join(tempDir(t), "config.yaml")
	writeFile(t, configPath, "version: 1\n", 0o660)
	_, err := ReadControlText(configPath, ControlFileOptions{})
	wantExactError(t, err, errs.RemediableValidationErrorKind, "control file is group/world writable: "+configPath)
}

// tests/test_restore_apply.py: the open_data_parent part of
// test_rebuild_recreates_missing_data_ancestors_with_snapshot_mode and
// test_rebuild_old_snapshot_refuses_to_guess_missing_ancestor_owner.

func TestRebuildRecreatesMissingDataAncestorsWithSnapshotMode(t *testing.T) {
	base := tempDir(t)
	target := filepath.Join(base, "palworld", "Pal", "Saved")
	uid, gid := os.Geteuid(), os.Getegid()
	var created []string
	fd, name, err := OpenDataParent(target, OpenDataParentOptions{
		CreateMetadata: []AncestorMetadata{
			{Path: "palworld", Mode: 0o750, UID: uid, GID: gid},
			{Path: "palworld/Pal", Mode: 0o770, UID: uid, GID: gid},
		},
		OnCreate: func(path string, identity FileIdentity) error {
			st := stat(t, path)
			if identity != (FileIdentity{Dev: uint64(st.Dev), Ino: st.Ino}) {
				t.Errorf("identity of %s", path)
			}
			created = append(created, path)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if name != "Saved" {
		t.Errorf("name %q", name)
	}
	if mode := stat(t, filepath.Join(base, "palworld")).Mode & 0o7777; mode != 0o750 {
		t.Errorf("palworld mode %o", mode)
	}
	if mode := stat(t, filepath.Join(base, "palworld", "Pal")).Mode & 0o7777; mode != 0o770 {
		t.Errorf("Pal mode %o", mode)
	}
	want := []string{filepath.Join(base, "palworld"), filepath.Join(base, "palworld", "Pal")}
	if !slices.Equal(created, want) {
		t.Errorf("created %q, want %q", created, want)
	}
	if st, pinned := stat(t, filepath.Join(base, "palworld", "Pal")), fstatT(t, fd); st.Ino != pinned.Ino {
		t.Errorf("returned descriptor is not the recreated parent")
	}
}

func TestRebuildOldSnapshotRefusesToGuessMissingAncestorOwner(t *testing.T) {
	base := tempDir(t)
	target := filepath.Join(base, "palworld", "Pal", "Saved")
	_, _, err := OpenDataParent(target, OpenDataParentOptions{})
	wantExactError(t, err, errs.RuntimeError,
		"snapshot lacks metadata for missing data ancestor: "+filepath.Join(base, "palworld"))
}

func fstatT(t *testing.T, fd int) unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	return st
}
