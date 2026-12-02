package upgrade

import (
	"testing"

	"github.com/flier268/homelab-backup/internal/errs"
)

// upgrade() wraps only OSError and TarError; Ctrl-C passes through
// unchanged, so cli.main exits 130 and not 1.
func TestInterruptIsNotAnUpgradeError(t *testing.T) {
	errs.Interrupt()
	ki := errs.TakeInterrupt()
	result := runUpgrade(t, map[string]any{"SHA256SUMS": ki}, 0)
	if result.err != ki {
		t.Fatalf("got %v (%s)", result.err, errs.KindOf(result.err).Name())
	}
}
