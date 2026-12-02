package maintenance

import (
	"time"

	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/backup"
	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/btrfs"
	"github.com/flier268/homelab-backup/internal/lock"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/types"
)

// Test seams: one variable per mock.patch target of maintenance.py. Tests
// that replace them must not call t.Parallel().
var (
	run                   runner.Func = runner.Run
	now                               = schedule.LocalNow
	loadManifests                     = manifest.Manifests
	loadManifest                      = manifest.Manifest
	validateManifest                  = manifest.ValidateManifest
	loadState                         = backupstate.LoadState
	saveState                         = backupstate.SaveState
	successStaleness                  = backupstate.SuccessStaleness
	backupOne                         = backup.BackupOne
	notify                            = alerting.Notify
	resticEnv                         = restic.Env
	clearStaleLocks                   = restic.ClearStaleLocks
	snapshotStateServices             = btrfs.SnapshotStateServices
	cleanupSnapshotState              = btrfs.CleanupSnapshotState
	lockHolder                        = lock.Holder
	acquire                           = lock.Acquire
	failedUnits                       = systemdFailedUnits
	dueStatus                         = func(c types.GlobalConfig, m types.ServiceManifest, at time.Time) (backupstate.Due, error) {
		return backupstate.DueStatus(c, m, at, nil)
	}
)
