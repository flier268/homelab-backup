package restic

import (
	"fmt"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/types"
)

// run is replaced by tests; see package runner.
var run runner.Func = runner.Run

func str(v any) string {
	s, _ := v.(string)
	return s
}

// Env ports restic_env: the parent environment plus RESTIC_REPOSITORY,
// RESTIC_PASSWORD_FILE, RESTIC_CACHE_DIR, RCLONE_CONFIG and, when
// rclone.bwlimit is non-empty, RCLONE_BWLIMIT. The password file and the
// rclone config must be protected regular files.
func Env(c types.GlobalConfig) (map[string]string, error) {
	password, err := security.ValidateControlFile(str(c["password_file"]))
	if err != nil {
		return nil, err
	}
	rclone, err := security.ValidateControlFile(str(c["rclone_config"]))
	if err != nil {
		return nil, err
	}
	env := runner.Environ()
	env["RESTIC_REPOSITORY"] = str(c["repository"])
	env["RESTIC_PASSWORD_FILE"] = password
	env["RESTIC_CACHE_DIR"] = str(c["cache_root"])
	env["RCLONE_CONFIG"] = rclone
	rc, _ := c["rclone"].(map[string]any)
	if bw := str(rc["bwlimit"]); bw != "" {
		env["RCLONE_BWLIMIT"] = bw
	}
	return env, nil
}

// ClearStaleLocks ports clear_stale_restic_locks: plain "restic unlock"
// (never --remove-all), best effort. A failure is a WARNING and false.
func ClearStaleLocks(c types.GlobalConfig) bool {
	env, err := Env(c)
	if err == nil {
		_, err = run([]string{"restic", "unlock"}, runner.Options{Env: env})
	}
	if errs.KeepPending(err) {
		return false
	}
	if err != nil {
		fmt.Fprintf(stdio.Err, "WARNING: could not clear stale restic locks: %v\n", err)
		return false
	}
	return true
}
