package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

func TestVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	t.Cleanup(stdio.Swap(&out, &errOut))
	if code := Main([]string{"--version"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out.String() != "backupctl "+version.Version+"\n" || errOut.Len() != 0 {
		t.Fatalf("output %q %q", out.String(), errOut.String())
	}
}

func TestEverythingElseIsNotImplemented(t *testing.T) {
	for _, args := range [][]string{nil, {"backup"}, {"status", "--notify"}} {
		var out, errOut bytes.Buffer
		restore := stdio.Swap(&out, &errOut)
		code := Main(args)
		restore()
		if code == 0 || !strings.Contains(errOut.String(), "not implemented in the Go port yet") || out.Len() != 0 {
			t.Fatalf("%q: exit %d, output %q %q", args, code, out.String(), errOut.String())
		}
	}
}
