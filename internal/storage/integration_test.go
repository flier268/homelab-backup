package storage

// Rootful Docker with the helper image. Ported from DockerIntegrationTests
// in tests/test_integration.py, gated by the same variables:
//
//	sudo HOMELAB_BACKUP_INTEGRATION=1 HOMELAB_BACKUP_VOLUME_HELPER_IMAGE=homelab/volume-rsync:TAG go test ./internal/storage
//
// Each test creates and removes its own uniquely named Docker volume.

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/types"
)

// dockerIntegration skips unless the Python skipUnless condition holds and
// returns the helper image.
func dockerIntegration(t *testing.T) string {
	t.Helper()
	_, err := exec.LookPath("docker")
	if os.Getenv("HOMELAB_BACKUP_INTEGRATION") != "1" || os.Geteuid() != 0 || err != nil {
		t.Skip("set HOMELAB_BACKUP_INTEGRATION=1 and run as root with Docker")
	}
	image := os.Getenv("HOMELAB_BACKUP_VOLUME_HELPER_IMAGE")
	if image == "" {
		image = "homelab/volume-rsync:1"
	}
	return image
}

func testVolume(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	volume := "homelab-backup-test-" + hex.EncodeToString(b)
	if out, err := exec.Command("docker", "volume", "create", volume).CombinedOutput(); err != nil {
		t.Fatalf("docker volume create: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("docker", "volume", "rm", "-f", volume).Run() })
	return volume
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("docker %v: %v %s", args, err, exit.Stderr)
		}
		t.Fatalf("docker %v: %v", args, err)
	}
	return string(out)
}

func TestIntegrationVolumeEstimateUsesApparentSizeForSparseFiles(t *testing.T) {
	image := dockerIntegration(t)
	volume := testVolume(t)
	docker(t, "run", "--rm", "--network", "none",
		"--mount", "type=volume,src="+volume+",dst=/data",
		image, "truncate", "-s", "16M", "/data/sparse")
	size, err := EstimateVolumeSource(types.GlobalConfig{"volume_helper_image": image},
		map[string]any{"id": "data", "required": true}, volume)
	if err != nil {
		t.Fatal(err)
	}
	if size < 16*1024*1024 {
		t.Errorf("estimate %d is below the 16 MiB apparent size", size)
	}
}

func TestIntegrationLocalBindAndNamedVolumeRoundTrip(t *testing.T) {
	image := dockerIntegration(t)
	volume := testVolume(t)
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "token"), []byte("round-trip"), 0o644); err != nil {
		t.Fatal(err)
	}
	docker(t, "run", "--rm", "--network", "none",
		"--mount", "type=bind,src="+source+",dst=/src,readonly",
		"--mount", "type=volume,src="+volume+",dst=/dst",
		image, "cp", "/src/token", "/dst/token")
	out := docker(t, "run", "--rm", "--network", "none",
		"--mount", "type=volume,src="+volume+",dst=/src,readonly",
		image, "cat", "/src/token")
	if strings.TrimSpace(out) != "round-trip" {
		t.Errorf("read back %q", out)
	}
}
