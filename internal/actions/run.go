package actions

import "github.com/flier268/homelab-backup/internal/runner"

// run is replaced by tests; see package runner. It runs the docker
// inspect queries of skip_if_not_running (common.run in Python).
var run runner.Func = runner.Run
