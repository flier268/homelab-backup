package btrfs

// Real Btrfs, as root. Ported from BtrfsIntegrationTests in
// tests/test_integration.py and gated by the same variables:
//
//	sudo HOMELAB_BACKUP_INTEGRATION=1 HOMELAB_BACKUP_BTRFS_ROOT=/path/on/btrfs go test ./internal/btrfs
//
// Each test creates and removes its own uniquely named subvolumes and
// directories below HOMELAB_BACKUP_BTRFS_ROOT.

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/flier268/homelab-backup/internal/types"
)

// btrfsIntegrationRoot skips unless the Python skipUnless condition holds.
func btrfsIntegrationRoot(t *testing.T) string {
	t.Helper()
	root := os.Getenv("HOMELAB_BACKUP_BTRFS_ROOT")
	_, err := exec.LookPath("btrfs")
	if os.Getenv("HOMELAB_BACKUP_INTEGRATION") != "1" || os.Geteuid() != 0 || err != nil || root == "" {
		t.Skip("set HOMELAB_BACKUP_INTEGRATION=1 and HOMELAB_BACKUP_BTRFS_ROOT on Btrfs, as root with btrfs-progs")
	}
	return root
}

func token(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func noConflicts(string) ([]string, error) { return nil, nil }

func isEmptyDir(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries) == 0
}

func btrfsCmd(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("btrfs", args...).CombinedOutput(); err != nil {
		t.Fatalf("btrfs %v: %v %s", args, err, out)
	}
}

func TestIntegrationPlainDirectoryIsNotASnapshotSource(t *testing.T) {
	root := btrfsIntegrationRoot(t)
	tok := token(t)
	payload := filepath.Join(root, "homelab-backup-plain-source-"+tok)
	stateRoot := filepath.Join(root, ".homelab-backup-plain-state-"+tok)
	if err := os.Mkdir(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(payload)
	if err := os.Mkdir(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(stateRoot)
	m := types.ServiceManifest{
		"service": "test-" + tok,
		"sources": map[string]any{"paths": []any{map[string]any{"id": "data", "path": payload}}},
	}
	transaction := NewSnapshotTransaction(types.GlobalConfig{"state_root": stateRoot}, m, noConflicts)
	snapshots, err := transaction.Create()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 0 {
		t.Errorf("plain directory was snapshotted: %v", snapshots)
	}
	if !isEmptyDir(t, stateRoot) {
		t.Error("state root is not empty")
	}
}

func TestIntegrationReadonlySnapshotExcludesLaterWritesAndCleansState(t *testing.T) {
	root := btrfsIntegrationRoot(t)
	tok := token(t)
	payload := filepath.Join(root, "homelab-backup-source-"+tok)
	stateRoot := filepath.Join(root, ".homelab-backup-state-"+tok)
	btrfsCmd(t, "subvolume", "create", payload)
	defer exec.Command("btrfs", "subvolume", "delete", payload).Run()
	if err := os.Mkdir(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(stateRoot)
	m := types.ServiceManifest{
		"service": "test-" + tok,
		"sources": map[string]any{"paths": []any{map[string]any{"id": "data", "path": payload}}},
	}
	if err := os.WriteFile(filepath.Join(payload, "world.sav"), []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	transaction := NewSnapshotTransaction(types.GlobalConfig{"state_root": stateRoot}, m, noConflicts)
	cleaned := false
	defer func() {
		if !cleaned {
			transaction.Cleanup()
		}
	}()
	snapshots, err := transaction.Create()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, ok := snapshots["data"]
	if !ok {
		t.Fatalf("no snapshot for data: %v", snapshots)
	}
	if err := os.WriteFile(filepath.Join(payload, "world.sav"), []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(snapshot, "world.sav"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "before" {
		t.Errorf("snapshot sees %q, want before", got)
	}
	err = transaction.Cleanup()
	cleaned = true
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(snapshot); !os.IsNotExist(err) {
		t.Errorf("snapshot still exists: %v", err)
	}
	if !isEmptyDir(t, stateRoot) {
		t.Error("state root is not empty")
	}
}
