package version

import (
	"regexp"
	"testing"
)

// The release workflow and backupctl upgrade compare versions as three
// decimal numbers (vX.Y.Z tags, homelab-backup-X.Y.Z archives).
func TestVersionIsXYZ(t *testing.T) {
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(Version) {
		t.Fatalf("Version = %q, want X.Y.Z", Version)
	}
}
