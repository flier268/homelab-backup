package security

// Real Btrfs, as root. Ported from BtrfsIntegrationTests.test_nested_subvolume_is_rejected
// in tests/test_integration.py, gated by the same variables:
//
//	sudo HOMELAB_BACKUP_INTEGRATION=1 HOMELAB_BACKUP_BTRFS_ROOT=/path/on/btrfs go test ./internal/security

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/errs"
)

func TestIntegrationNestedSubvolumeIsRejected(t *testing.T) {
	root := os.Getenv("HOMELAB_BACKUP_BTRFS_ROOT")
	_, lookErr := exec.LookPath("btrfs")
	if os.Getenv("HOMELAB_BACKUP_INTEGRATION") != "1" || os.Geteuid() != 0 || lookErr != nil || root == "" {
		t.Skip("set HOMELAB_BACKUP_INTEGRATION=1 and HOMELAB_BACKUP_BTRFS_ROOT on Btrfs, as root with btrfs-progs")
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(root, "homelab-backup-test-"+hex.EncodeToString(b))
	nested := filepath.Join(payload, "snapshot")
	if out, err := exec.Command("btrfs", "subvolume", "create", payload).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	defer exec.Command("btrfs", "subvolume", "delete", payload).Run()
	if out, err := exec.Command("btrfs", "subvolume", "create", nested).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	defer exec.Command("btrfs", "subvolume", "delete", nested).Run()

	fd, err := unix.Open(payload, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	err = ValidateSourceTree(fd, payload, "btrfs")
	if !errs.Is(err, errs.ValueError) || !strings.Contains(err.Error(), "nested Btrfs") {
		t.Fatalf("got %v, want a ValueError about a nested Btrfs subvolume", err)
	}
}
