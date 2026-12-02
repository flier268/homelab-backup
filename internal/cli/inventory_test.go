package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/types"
)

func TestInventoryRunsWithoutRootConfigOrBackupLock(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	patch(t, &lockFile, mustNotCall[string](t, "config_lock_file"))
	patch(t, &cfg, mustNotCall[types.GlobalConfig](t, "cfg"))
	refuseLock(t)
	var got []string
	patch(t, &listTree, func(root string) error { got = append(got, root); return nil })
	for _, argv := range [][]string{{"inventory"}, {"inventory", "/srv/app"}} {
		if code := Main(argv); code != 0 {
			t.Fatalf("%q: exit %d", argv, code)
		}
	}
	if !reflect.DeepEqual(got, []string{".", "/srv/app"}) {
		t.Fatal(got)
	}
}

func TestInventoryPrintsListingAndReportsErrors(t *testing.T) {
	patch(t, &geteuid, func() int { return 1000 })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := capture(t)
	if code := Main([]string{"inventory", dir}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := `{"format": "homelab-backup-inventory", "version": 1, "root": "."}` + "\n" +
		`{"path": "f", "type": "file"}` + "\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
	out, errOut := capture(t)
	if code := Main([]string{"inventory", filepath.Join(dir, "missing")}); code != 1 || out.Len() != 0 ||
		!strings.HasPrefix(errOut.String(), "ERROR: inventory: ") {
		t.Fatalf("exit %d, %q %q", code, out.String(), errOut.String())
	}
}
