package version

import (
	"os"
	"regexp"
	"testing"
)

func TestMatchesPython(t *testing.T) {
	data, err := os.ReadFile("../../homelab_backup/__init__.py")
	if err != nil {
		t.Fatalf("cannot read the Python version: %v", err)
	}
	m := regexp.MustCompile(`(?m)^VERSION = '([^']+)'$`).FindSubmatch(data)
	if m == nil {
		t.Fatal("VERSION not found in homelab_backup/__init__.py")
	}
	if string(m[1]) != Version {
		t.Fatalf("version.Version = %q, homelab_backup.VERSION = %q; bump both together", Version, m[1])
	}
}
