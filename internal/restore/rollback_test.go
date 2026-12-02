package restore

// Ports the rebuild rollback tests of tests/test_restore_apply.py: real
// claims on temporary trees, fakes for Docker.

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/inventory"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/runner/runnertest"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// patch replaces *target with value for the test.
func patch[T any](t *testing.T, target *T, value T) {
	t.Helper()
	previous := *target
	*target = value
	t.Cleanup(func() { *target = previous })
}

// usePlan makes ApplyOne use plan and skips the dynamic preflight.
func usePlan(t *testing.T, plan *RestorePlan) {
	patch(t, &prepareRestorePlanFn, func(types.GlobalConfig, types.ServiceManifest, string) (*RestorePlan, error) {
		return plan, nil
	})
	patch(t, &dynamicPreflightFn, func(types.GlobalConfig, *RestorePlan) error { return nil })
}

func failingRestorePath(t *testing.T, before func(opts pathRestoreOptions)) {
	patch(t, &restorePathSourceFn, func(_ types.ServiceManifest, _ string, _ map[string]any, _ *Inventory, opts pathRestoreOptions) error {
		if before != nil {
			before(opts)
		}
		return errs.Runtime("restore failed")
	})
}

func publishTarget(t *testing.T, opts pathRestoreOptions, target string) {
	t.Helper()
	fd, stat, err := security.OpenDataPath(target)
	if err != nil {
		t.Fatal(err)
	}
	closeFD(fd)
	if err := opts.OnPublish(identityOf(stat), nil); err != nil {
		t.Fatal(err)
	}
}

func rebuildManifest(serviceDir string, paths, volumes []any) map[string]any {
	return map[string]any{
		"_dir": serviceDir, "_path": filepath.Join(serviceDir, "backup.yaml"), "service": "demo",
		"sources": map[string]any{"paths": paths, "volumes": volumes},
	}
}

func TestFailedRebuildRollsBackCreatedPathAndVolume(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	serviceDir := filepath.Join(root, "trusted", "demo")
	mkdirs(t, serviceDir)
	target := filepath.Join(serviceDir, "data")
	source := map[string]any{"id": "data", "path": "data"}
	volume := map[string]any{"id": "db", "name": "demo_db"}
	m := rebuildManifest(serviceDir, []any{source}, []any{volume})
	plan := &RestorePlan{Root: root, Inventory: pathInventory(dirEntry("data", "data")), Manifest: m, Mode: "rebuild",
		Volumes: []storage.ResolvedVolume{{Source: volume, Name: "demo_db"}}, AllVolumeNames: []string{"demo_db"}, ProjectName: "demo"}
	usePlan(t, plan)
	patch(t, &createRestoreVolume, func(name, _ string, _ map[string]any, opts storage.RestoreVolumeOptions) error {
		opts.OnCreated(name)
		return nil
	})
	failingRestorePath(t, nil)
	patch(t, &volumeOwnedByOperation, func(string, string) (bool, error) { return true, nil })
	fake := runnertest.Install(t, &run)
	err := ApplyOne(types.GlobalConfig{}, m, root, false)
	if !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if lexists(target) {
		t.Fatal("rebuild target survived the rollback")
	}
	if !slices.ContainsFunc(fake.Argvs(), func(argv []string) bool {
		return reflect.DeepEqual(argv, []string{"docker", "volume", "rm", "demo_db"})
	}) {
		t.Fatalf("volume not removed: %v", fake.Argvs())
	}
}

func TestFailedRebuildRollsBackDirectlyCreatedComposeVolume(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	source := map[string]any{"id": "db", "compose_volume": "db"}
	m := rebuildManifest(filepath.Join(root, "demo"), nil, []any{source})
	plan := &RestorePlan{Root: root, Manifest: m, Mode: "rebuild",
		Volumes: []storage.ResolvedVolume{{Source: source, Name: "demo_db"}}, AllVolumeNames: []string{"demo_db"}, ProjectName: "demo"}
	usePlan(t, plan)
	model := map[string]any{"name": "demo", "services": map[string]any{}, "volumes": map[string]any{"db": map[string]any{"name": "demo_db"}}}
	var events []string
	patch(t, &publishControlsFn, func(types.GlobalConfig, types.ServiceManifest, *RestorePlan, *restoreChanges) error { return nil })
	patch(t, &composeModel, func(types.ServiceManifest) (map[string]any, error) { return model, nil })
	patch(t, &dockerVolumeExists, func(string) (bool, error) { return false, nil })
	patch(t, &createRestoreVolume, func(name, _ string, _ map[string]any, opts storage.RestoreVolumeOptions) error {
		opts.OnCreated(name)
		events = append(events, "create-volume")
		return nil
	})
	patch(t, &volumeOwnedByOperation, func(string, string) (bool, error) { return true, nil })
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume) error {
		return errs.Runtime("restore failed")
	})
	fake := runnertest.Install(t, &run)
	fake.Handler = func(argv []string, _ runner.Options) (runner.Result, error) {
		if reflect.DeepEqual(argv, []string{"docker", "volume", "rm", "demo_db"}) {
			events = append(events, "remove-volume")
		}
		return runner.Result{}, nil
	}
	if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if !reflect.DeepEqual(events, []string{"create-volume", "remove-volume"}) {
		t.Fatalf("events = %v", events)
	}
}

func TestRebuildRollbackPreservesVolumeWhoseOwnershipChanged(t *testing.T) {
	_, errOut := quiet(t)
	root := t.TempDir()
	volume := map[string]any{"id": "db", "name": "demo_db"}
	m := rebuildManifest(filepath.Join(root, "demo"), nil, []any{volume})
	plan := &RestorePlan{Root: root, Manifest: m, Mode: "rebuild",
		Volumes: []storage.ResolvedVolume{{Source: volume, Name: "demo_db"}}, ProjectName: "demo"}
	usePlan(t, plan)
	patch(t, &createRestoreVolume, func(name, _ string, _ map[string]any, opts storage.RestoreVolumeOptions) error {
		opts.OnCreated(name)
		return nil
	})
	patch(t, &volumeOwnedByOperation, func(string, string) (bool, error) { return false, nil })
	patch(t, &syncVolumes, func(types.GlobalConfig, string, []storage.ResolvedVolume) error {
		return errs.Runtime("restore failed")
	})
	fake := runnertest.Install(t, &run)
	if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("removed a volume it no longer owns: %v", fake.Argvs())
	}
	if !contains(errOut.String(), "WARNING: preserving rebuild volume whose ownership changed: demo_db") {
		t.Fatalf("stderr = %q", errOut)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestRebuildRollbackPreservesConcurrentTargetContent(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	serviceDir := filepath.Join(root, "trusted", "demo")
	mkdirs(t, serviceDir)
	target := filepath.Join(serviceDir, "data")
	source := map[string]any{"id": "data", "path": "data"}
	m := rebuildManifest(serviceDir, []any{source}, nil)
	m["consistency"] = map[string]any{"mode": "files"}
	plan := &RestorePlan{Root: root, Inventory: pathInventory(dirEntry("data", "data")), Manifest: m, Mode: "rebuild", ProjectName: "demo"}
	usePlan(t, plan)
	failingRestorePath(t, func(opts pathRestoreOptions) {
		writeFile(t, filepath.Join(target, "restored"), "snapshot")
		publishTarget(t, opts, target)
		writeFile(t, filepath.Join(target, "foreign"), "keep")
	})
	if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if got := readText(t, filepath.Join(target, "foreign")); got != "keep" {
		t.Fatalf("foreign = %q", got)
	}
}

func TestRebuildRollbackRemovesPublishedUnmodifiedTarget(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	serviceDir := filepath.Join(root, "trusted", "demo")
	mkdirs(t, serviceDir)
	target := filepath.Join(serviceDir, "data")
	source := map[string]any{"id": "data", "path": "data"}
	m := rebuildManifest(serviceDir, []any{source}, nil)
	m["consistency"] = map[string]any{"mode": "files"}
	plan := &RestorePlan{Root: root, Inventory: pathInventory(dirEntry("data", "data")), Manifest: m, Mode: "rebuild"}
	usePlan(t, plan)
	failingRestorePath(t, func(opts pathRestoreOptions) {
		writeFile(t, filepath.Join(target, "restored"), "snapshot")
		publishTarget(t, opts, target)
	})
	if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if lexists(target) {
		t.Fatal("published, unmodified rebuild target survived the rollback")
	}
}

func TestRebuildRollbackRemovesCreatedAncestorsOnlyWhenEmpty(t *testing.T) {
	for _, foreign := range []bool{true, false} {
		quiet(t)
		root := t.TempDir()
		trusted := filepath.Join(root, "trusted")
		mkdirs(t, trusted)
		serviceDir := filepath.Join(trusted, "demo")
		source := map[string]any{"id": "data", "path": "data"}
		m := rebuildManifest(serviceDir, []any{source}, nil)
		m["consistency"] = map[string]any{"mode": "files"}
		entry := dirEntry("data", "data")
		entry.Ancestors = []inventory.InventoryAncestorModel{{Path: "demo", UID: int64(os.Geteuid()), GID: int64(os.Getegid()), Mode: 0o777}}
		inv := pathInventory(entry)
		plan := &RestorePlan{Root: root, Inventory: inv, Manifest: m, Mode: "rebuild"}
		usePlan(t, plan)
		failingRestorePath(t, func(pathRestoreOptions) {
			if foreign {
				writeFile(t, filepath.Join(serviceDir, "foreign"), "keep")
			}
		})
		if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
			t.Fatalf("foreign=%v: err = %v", foreign, err)
		}
		if foreign {
			if got := readText(t, filepath.Join(serviceDir, "foreign")); got != "keep" {
				t.Fatalf("foreign = %q", got)
			}
		} else if lexists(serviceDir) {
			t.Fatal("empty created ancestor survived the rollback")
		}
	}
}

func TestRebuildRollbackRemovesPartialFileCreatedByThisRestore(t *testing.T) {
	quiet(t)
	root := t.TempDir()
	serviceDir := filepath.Join(root, "trusted", "demo")
	mkdirs(t, serviceDir)
	target := filepath.Join(serviceDir, "data")
	source := map[string]any{"id": "data", "path": "data"}
	m := rebuildManifest(serviceDir, []any{source}, nil)
	m["consistency"] = map[string]any{"mode": "files"}
	plan := &RestorePlan{Root: root, Manifest: m, Mode: "rebuild",
		Inventory: pathInventory(inventory.InventoryPathModel{ID: "data", Path: "data", Type: "file", Present: true})}
	usePlan(t, plan)
	failingRestorePath(t, func(opts pathRestoreOptions) {
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		writeFile(t, target, "partial restore output")
		publishTarget(t, opts, target)
	})
	if err := ApplyOne(types.GlobalConfig{}, m, root, false); !errs.Is(err, errs.RuntimeError) {
		t.Fatalf("err = %v", err)
	}
	if lexists(target) {
		t.Fatal("partial file survived the rollback")
	}
}

func TestRollbackLedgerReportsCleanupFailuresAndContinues(t *testing.T) {
	_, errOut := quiet(t)
	var order []string
	ledger := rollbackLedger{}
	ledger.add(&testClaim{"first", nil, &order})
	ledger.add(&testClaim{"second", errs.Runtime("boom"), &order})
	ledger.add(&testClaim{"third", nil, &order})
	primary := errs.Runtime("restore failed")
	ledger.rollback(&primary)
	if !reflect.DeepEqual(order, []string{"third", "second", "first"}) {
		t.Fatalf("order = %v", order)
	}
	if !errs.Is(primary, errs.RuntimeError) || primary.Error() != "restore failed" {
		t.Fatalf("primary replaced: %v", primary)
	}
	if !contains(errOut.String(), "remove rebuild target second cleanup also failed") {
		t.Fatalf("stderr = %q", errOut)
	}

	order = nil
	var none error
	ledger.rollback(&none)
	if !reflect.DeepEqual(order, []string{"third", "second"}) || none == nil {
		t.Fatalf("without an error in flight the first failure ends the rollback: %v, %v", order, none)
	}
}

type testClaim struct {
	name  string
	err   error
	order *[]string
}

func (c *testClaim) label() string { return c.name }
func (c *testClaim) rollback() error {
	*c.order = append(*c.order, c.name)
	return c.err
}
