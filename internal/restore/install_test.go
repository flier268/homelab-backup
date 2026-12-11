package restore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/types"
)

// installFixture is a downloaded advent-plus restore on a host without
// services_root. It returns the configuration and the restore directory.
func installFixture(t *testing.T) (types.GlobalConfig, string) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "restores", "advent-plus", "20260717-120000-000000001")
	writeFile(t, filepath.Join(workspace, "_meta", "backup.yaml"), advantManifest)
	writeInventory(t, workspace, "advent-plus", "Minecraft/Advent Plus", nil)
	restoreTree(t, root, "advent-plus/20260717-120000-000000001")
	commandSeams(t)
	return types.GlobalConfig{"restore_root": filepath.Join(root, "restores"), "services_root": filepath.Join(root, "services")}, workspace
}

func TestInstallManifestInstallsTheReviewedSnapshotManifest(t *testing.T) {
	out, errOut := quiet(t)
	c, workspace := installFixture(t)
	target := filepath.Join(str(c["services_root"]), "Minecraft", "Advent Plus", "backup.yaml")
	review, err := ReviewRestoredManifest(c, "advent-plus", workspace)
	if err != nil {
		t.Fatal(err)
	}
	if review.Content != advantManifest || review.SHA256 != digest(advantManifest) || review.Target != target ||
		review.Installed || review.TargetExists || review.Problem != "" {
		t.Fatalf("review = %+v", review)
	}
	if lexists(str(c["services_root"])) {
		t.Fatal("the review created services_root")
	}

	args := InstallManifestArgs{Service: "advent-plus", RestoreDir: workspace, SHA256: strings.Repeat("0", 64), Yes: true}
	if err := CmdInstallManifest(c, args); !isExit(err) || !strings.Contains(errOut.String(), "changed since it was reviewed") {
		t.Fatalf("err = %v, stderr %q", err, errOut)
	}
	if lexists(target) {
		t.Fatal("a manifest that does not match the review was installed")
	}

	args.SHA256 = review.SHA256
	if err := CmdInstallManifest(c, args); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("installed %v, %v", info, err)
	}
	if got, _ := os.ReadFile(target); string(got) != advantManifest {
		t.Fatalf("installed %q", got)
	}
	if !strings.Contains(out.String(), "Installed manifest for") || !strings.Contains(out.String(), "backupctl restore apply advent-plus "+workspace) {
		t.Fatalf("stdout %q", out)
	}

	review, err = ReviewRestoredManifest(c, "advent-plus", workspace)
	if err != nil || !review.Installed || review.Target != target || review.Problem == "" {
		t.Fatalf("review after install = %+v, %v", review, err)
	}
	errOut.Reset()
	if err := CmdInstallManifest(c, args); !isExit(err) || !strings.Contains(errOut.String(), "already has a local manifest") {
		t.Fatalf("second install: %v, stderr %q", err, errOut)
	}
}

func TestInstallManifestNeverReplacesAFile(t *testing.T) {
	_, errOut := quiet(t)
	c, workspace := installFixture(t)
	dir := filepath.Join(str(c["services_root"]), "Minecraft", "Advent Plus")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(advantManifest, "service: advent-plus", "service: other", 1)
	if err := os.WriteFile(filepath.Join(dir, "backup.yaml"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	review, err := ReviewRestoredManifest(c, "advent-plus", workspace)
	if err != nil || review.Installed || !review.TargetExists || review.Problem == "" {
		t.Fatalf("review = %+v, %v", review, err)
	}
	err = CmdInstallManifest(c, InstallManifestArgs{Service: "advent-plus", RestoreDir: workspace, Yes: true})
	if !isExit(err) || !strings.Contains(errOut.String(), "is not replaced") {
		t.Fatalf("err = %v, stderr %q", err, errOut)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "backup.yaml")); string(got) != other {
		t.Fatalf("file replaced: %q", got)
	}
}

func TestInstallManifestRequiresYesAndADigest(t *testing.T) {
	quiet(t)
	c, workspace := installFixture(t)
	if err := CmdInstallManifest(c, InstallManifestArgs{Service: "advent-plus", RestoreDir: workspace}); !isExit(err) {
		t.Fatalf("without --yes: %v", err)
	}
	if err := CmdInstallManifest(c, InstallManifestArgs{Service: "advent-plus", RestoreDir: workspace, SHA256: "abc", Yes: true}); !isExit(err) {
		t.Fatalf("bad --sha256: %v", err)
	}
	if lexists(str(c["services_root"])) {
		t.Fatal("services_root was created")
	}
}
