package security

import "github.com/flier268/homelab-backup/internal/runner"

// run executes commands (validateSourceTree, DockerMountUsers); tests
// replace it. See package runner.
var run runner.Func = runner.Run
