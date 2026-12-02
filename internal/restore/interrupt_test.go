package restore

import (
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

// cmd_restore's loop catches Exception: Ctrl-C ends the batch, without the
// next service and without a RESTORE FAILURES summary.
func TestInterruptStopsTheRestoreBatch(t *testing.T) {
	_, errOut := quiet(t)
	commandSeams(t, "one", "two")
	errs.Interrupt()
	calls := recordRestoreOne(t, "/restore", map[string]error{"one": errs.TakeInterrupt()})
	err := CmdRestore(types.GlobalConfig{"host_id": "host"}, RestoreArgs{All: true, Yes: true, KeepManifest: true, Snapshot: "latest"})
	if !errs.Is(err, errs.KeyboardInterrupt) || len(*calls) != 1 || strings.Contains(errOut.String(), "FAILURES") {
		t.Fatalf("err %v calls %v stderr %q", err, *calls, errOut)
	}
}
