package restore

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

func xattrsOf(t *testing.T, path string) map[string]string {
	t.Helper()
	size, err := unix.Llistxattr(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, size)
	n, err := unix.Llistxattr(path, buf)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	start := 0
	for i, b := range buf[:n] {
		if b != 0 {
			continue
		}
		name := string(buf[start:i])
		start = i + 1
		value := make([]byte, 4096)
		m, err := unix.Lgetxattr(path, name, value)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = string(value[:m])
	}
	return out
}

func lstatT(t *testing.T, path string) unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// A staged single-file source restores with its xattrs and ACL: the
// restore side rsyncs the restored file by its real path, so rsync reads
// them from the file itself.
func TestFileRestoreKeepsXattrsACLModeAndMtime(t *testing.T) {
	quiet(t)
	base := t.TempDir()
	restored := filepath.Join(base, "restore")
	staged := filepath.Join(restored, "paths", "single", "single.conf")
	target := filepath.Join(base, "live", "single.conf")
	writeFile(t, staged, "snapshot\n")
	writeFile(t, target, "live\n")
	if err := unix.Lsetxattr(staged, "user.single", []byte("one"), 0); err == unix.ENOTSUP || err == unix.EOPNOTSUPP {
		t.Skip("no user xattrs on the test filesystem (covered by the VM e2e crossrestore files-svc/single check)")
	} else if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("setfacl", "-m", "u:1500:r--", staged).CombinedOutput(); err != nil {
		t.Skipf("no ACL support (covered by the VM e2e crossrestore files-svc/single check): %s %v", out, err)
	}
	if err := os.Chmod(staged, 0o640); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(staged, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	source := map[string]any{"id": "single", "path": target}
	entry := inventory.InventoryPathModel{ID: "single", Path: target, Type: "file", Present: true}
	if err := restorePathSource(manifestFor(base), restored, source, pathInventory(entry), pathRestoreOptions{Direct: true}); err != nil {
		t.Fatal(err)
	}
	got, want := xattrsOf(t, target), xattrsOf(t, staged)
	if !reflect.DeepEqual(got, want) || got["user.single"] != "one" || got["system.posix_acl_access"] == "" {
		t.Fatalf("restored xattrs %q, staged %q", got, want)
	}
	st := lstatT(t, target)
	if st.Mode&0o7777 != 0o640 || st.Mtim.Nano() != mtime.UnixNano() || readText(t, target) != "snapshot\n" {
		t.Fatalf("restored mode %o mtime %v", st.Mode&0o7777, st.Mtim)
	}
}

// publishFixture is an existing or rebuild plan whose Compose file in the
// restore has mode 0o2664 and a fixed mtime, plus a snapshot manifest.
func publishFixture(t *testing.T, mode string) (*RestorePlan, types.ServiceManifest, string, time.Time) {
	t.Helper()
	base := t.TempDir()
	m, restored := rebuildFixture(t, base)
	compose := filepath.Join(restored, "paths", "compose", "compose.yaml")
	if err := os.Chmod(compose, 0o2664); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 600, time.UTC)
	if err := os.Chtimes(compose, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	snapshotManifest := filepath.Join(restored, "_meta", "backup.yaml")
	writeFile(t, snapshotManifest, "version: 1\nservice: demo\n")
	if err := os.Chtimes(snapshotManifest, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	m["_snapshot_manifest"] = snapshotManifest
	m["_restore_manifest_requested"] = true
	mkdirs(t, str(m["_dir"]))
	if mode == "existing" {
		writeFile(t, filepath.Join(str(m["_dir"]), "compose.yaml"), "old\n")
		writeFile(t, str(m["_path"]), "old manifest\n")
	}
	inv, err := LoadRestoreInventory(restored, "demo")
	if err != nil {
		t.Fatal(err)
	}
	return &RestorePlan{Root: restored, Inventory: inv, Manifest: m, Mode: mode, DeferredSources: []string{"compose"}}, m, restored, mtime
}

// Compose and env files keep the snapshot's mode, masked to no group/other
// write and no special bits, and its mtime; the manifest stays 0600 with
// the publication time. Both deployment modes publish the same way.
func TestPublishedComposeFilesKeepMaskedModeAndMtime(t *testing.T) {
	for _, mode := range []string{"existing", "rebuild"} {
		t.Run(mode, func(t *testing.T) {
			quiet(t)
			plan, m, _, mtime := publishFixture(t, mode)
			before := time.Now().Add(-time.Minute)
			changes := &restoreChanges{}
			if err := publishControls(types.GlobalConfig{}, m, plan, changes); err != nil {
				t.Fatal(err)
			}
			compose := lstatT(t, filepath.Join(str(m["_dir"]), "compose.yaml"))
			if compose.Mode&0o7777 != 0o644 || compose.Mtim.Nano() != mtime.UnixNano() ||
				int(compose.Uid) != os.Geteuid() || readText(t, filepath.Join(str(m["_dir"]), "compose.yaml")) != "services: {}\n" {
				t.Fatalf("compose mode %o mtime %v uid %d", compose.Mode&0o7777, compose.Mtim, compose.Uid)
			}
			manifest := lstatT(t, str(m["_path"]))
			if manifest.Mode&0o7777 != 0o600 || time.Unix(0, manifest.Mtim.Nano()).Before(before) {
				t.Fatalf("manifest mode %o mtime %v", manifest.Mode&0o7777, manifest.Mtim)
			}
			if _, err := security.ValidateControlFile(filepath.Join(str(m["_dir"]), "compose.yaml")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The rebuild rollback still removes exactly the control files this
// restore published: the metadata is set before the rename, so the claimed
// identity is the published file's.
func TestRebuildRollbackRemovesPublishedControlsWithKeptMetadata(t *testing.T) {
	quiet(t)
	plan, m, _, _ := publishFixture(t, "rebuild")
	changes := &restoreChanges{}
	if err := publishControls(types.GlobalConfig{}, m, plan, changes); err != nil {
		t.Fatal(err)
	}
	var primary error
	changes.ledger.rollback(&primary)
	if primary != nil {
		t.Fatal(primary)
	}
	for _, path := range []string{filepath.Join(str(m["_dir"]), "compose.yaml"), str(m["_path"])} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s left after rollback: %v", path, err)
		}
	}
}
