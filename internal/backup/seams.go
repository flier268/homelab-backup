package backup

import (
	"os/exec"
	"time"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/capture"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/staging"
	"github.com/flier268/homelab-backup/internal/storage"
)

// Test seams: the fields of Python's BackupDependencies and the other
// mock.patch targets of backup.py. Tests that replace them must not call
// t.Parallel().
var (
	// BackupDependencies.
	now                           = time.Now
	loadState                     = backupstate.LoadState
	saveState                     = backupstate.SaveState
	stageService                  = staging.StageService
	checkSpace                    = capture.CheckBackupSpace
	run               runner.Func = runner.Run
	resticEnv                     = restic.Env
	runSuccessActions             = actions.RunSuccessActions
	runFailureActions             = actions.RunFailureActions
	removeStage                   = security.ClearControlLeaf

	// cmd_backup.
	loadManifest          = manifest.Manifest
	loadManifests         = manifest.Manifests
	backupOne             = BackupOne
	clearStaleResticLocks = restic.ClearStaleLocks

	// cmd_validate.
	validateControlRoot       = security.ValidateControlRoot
	validateControlFile       = security.ValidateControlFile
	which                     = func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	validateDockerEnvironment = storage.ValidateDockerEnvironment
	volumeHelperImagePresent  = storage.VolumeHelperImagePresent
	volumeHelperDockerfile    = storage.VolumeHelperDockerfile
	composeModel              = manifest.ComposeModel
	validateRuntimeSources    = storage.ValidateRuntimeSources
)
