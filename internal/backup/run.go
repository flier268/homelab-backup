package backup

import (
	"os/exec"
	"time"

	"github.com/flier268/homelab-backup/internal/actions"
	"github.com/flier268/homelab-backup/internal/alerting"
	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/capture"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/restic"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/staging"
	"github.com/flier268/homelab-backup/internal/storage"
)

// Test seams for the collaborators of BackupOne and the commands. Tests that
// replace them must not call t.Parallel().
var (
	// BackupOne.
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

	// CmdBackup.
	loadManifest          = manifest.Manifest
	loadManifests         = manifest.Manifests
	backupOne             = BackupOne
	clearStaleResticLocks = restic.ClearStaleLocks
	backupResult          = alerting.BackupResult

	// CmdValidate.
	validateControlRoot       = security.ValidateControlRoot
	validateControlFile       = security.ValidateControlFile
	which                     = func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	validateDockerEnvironment = storage.ValidateDockerEnvironment
	volumeHelperImagePresent  = storage.VolumeHelperImagePresent
	volumeHelperDockerfile    = storage.VolumeHelperDockerfile
	composeModel              = manifest.ComposeModel
	validateRuntimeSources    = storage.ValidateRuntimeSources
)
