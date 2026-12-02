package btrfs

import (
	"os"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
)

// Test seams. run executes every command here (echoed with the "+ cmd"
// line); tests replace it. See package runner.
var (
	run             runner.Func = runner.Run
	containingMount             = security.ContainingMount
	geteuid                     = os.Geteuid
	getegid                     = os.Getegid
)

// allowedOwner reports whether uid and gid are root, or
// the effective user and group when not running as root (tests).
func allowedOwner(uid, gid uint32) bool {
	euid := geteuid()
	ownerOK := uid == 0 || (euid != 0 && int(uid) == euid)
	groupOK := gid == 0 || (euid != 0 && int(gid) == getegid())
	return ownerOK && groupOK
}
