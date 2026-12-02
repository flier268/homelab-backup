package security

import "github.com/flier268/homelab-backup/internal/runner"

// run is replaced by tests; see package runner. Python falls back to
// subprocess.run here (validate_source_tree, docker_mount_users).
var run runner.Func = runner.Run
