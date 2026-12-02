package btrfs

import (
	"os"

	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/security"
)

// Test seams, one per Python mock.patch target. run is replaced by tests;
// see package runner. Every command here goes through common.run in Python
// (with the "+ cmd" line).
var (
	run             runner.Func = runner.Run
	containingMount             = security.ContainingMount
	geteuid                     = os.Geteuid
	getegid                     = os.Getegid
)

// allowedOwner is Python's allowed_owners/allowed_groups check: root, or
// the effective user and group when not running as root (tests).
func allowedOwner(uid, gid uint32) bool {
	euid := geteuid()
	ownerOK := uid == 0 || (euid != 0 && int(uid) == euid)
	groupOK := gid == 0 || (euid != 0 && int(gid) == getegid())
	return ownerOK && groupOK
}
