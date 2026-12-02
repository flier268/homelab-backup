package capture

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/flier268/homelab-backup/internal/btrfs"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/storage"
	"github.com/flier268/homelab-backup/internal/types"
)

// snapshotTransaction is the part of btrfs.SnapshotTransaction capture uses.
type snapshotTransaction interface {
	Create() (map[string]string, error)
	Cleanup() error
}

// Test seams, one per Python mock.patch target. Tests that replace them
// must not call t.Parallel().
var (
	run                     runner.Func = runner.Run
	composeRun                          = manifest.ComposeRun
	hooks                               = storage.Hooks
	runningServices                     = storage.RunningServices
	syncPaths                           = storage.SyncPaths
	syncVolumes                         = storage.SyncVolumes
	estimateBackupSize                  = storage.EstimateBackupSize
	validateNoDockerWriters             = storage.ValidateNoDockerWriters
	validatePathPayloads                = storage.ValidatePathPayloads
	dockerWriterMaps                    = storage.DockerWriterMaps
	dockerMountConflicts                = storage.DockerMountConflicts
	checkSpace                          = CheckBackupSpace
	diskFree                            = freeBytes
	newSnapshotTransaction              = func(c types.GlobalConfig, m types.ServiceManifest, conflicts btrfs.ConflictChecker) snapshotTransaction {
		return btrfs.NewSnapshotTransaction(c, m, conflicts)
	}
)

// modeHandlers ports _MODE_HANDLERS.
var modeHandlers = map[string]func(StageContext) (Result, error){
	"files":    captureFiles,
	"hooks":    captureHooks,
	"stop":     captureStop,
	"external": captureExternal,
	"live":     captureLive,
	"snapshot": captureSnapshot,
}

// freeBytes is shutil.disk_usage(path).free: f_bavail * f_frsize.
func freeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, errs.FromOS(&os.PathError{Op: "statvfs", Path: path, Err: err})
	}
	unit := st.Frsize
	if unit == 0 {
		unit = st.Bsize
	}
	return int64(st.Bavail) * unit, nil
}
