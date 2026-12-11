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

// Test seams for the collaborators of the maintenance commands. Tests that
// replace them must not call t.Parallel().
var (
	run                   runner.Func = runner.Run
	now                               = schedule.LocalNow
	loadManifests                     = manifest.Manifests
	loadManifest                      = manifest.Manifest
	localServices                     = manifest.LocalServices
	validateManifest                  = manifest.ValidateManifest
	loadState                         = backupstate.LoadState
	saveState                         = backupstate.SaveState
	backupOne                         = backup.BackupOne
	notify                            = alerting.Notify
	emit                              = alerting.Emit
	backupResult                      = alerting.BackupResult
	commandResult                     = alerting.CommandResult
	sendTest                          = alerting.SendTest
	resticEnv                         = restic.Env
	clearStaleLocks                   = restic.ClearStaleLocks
	snapshotStateServices             = btrfs.SnapshotStateServices
	cleanupSnapshotState              = btrfs.CleanupSnapshotState
	acquire                           = lock.Acquire
	failedUnits                       = systemdFailedUnits
	dueStatus                         = func(c types.GlobalConfig, m types.ServiceManifest, at time.Time) (backupstate.Due, error) {
		return backupstate.DueStatus(c, m, at, nil)
	}
)
