package security

import "github.com/flier268/homelab-backup/internal/runner"

// run is replaced by tests; see package runner. It is used where Python
// falls back to subprocess.run (validate_source_tree, docker_mount_users
// without run=).
var run runner.Func = runner.Run
