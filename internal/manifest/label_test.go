package manifest

import (
	"testing"

	"github.com/flier268/homelab-backup/internal/types"
)

func TestServiceLabelWithUnhashableService(t *testing.T) {
	// Unvalidated documents may carry lists; the label must not panic.
	if got := ServiceLabel(types.ServiceManifest{"service": []any{"a"}}); got == "" {
		t.Error("empty label")
	}
}
