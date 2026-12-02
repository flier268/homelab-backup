package stdio

import (
	"bytes"
	"fmt"
	"os"
	"testing"
)

func TestSwapAndRestore(t *testing.T) {
	var out, errOut bytes.Buffer
	restore := Swap(&out, &errOut)
	fmt.Fprint(Out, "o")
	fmt.Fprint(Err, "e")
	restore()
	if out.String() != "o" || errOut.String() != "e" {
		t.Fatalf("captured %q %q", out.String(), errOut.String())
	}
	if Out != os.Stdout || Err != os.Stderr {
		t.Fatal("restore did not reinstate the previous writers")
	}
}

func TestSwapNilKeepsWriter(t *testing.T) {
	var errOut bytes.Buffer
	defer Swap(nil, &errOut)()
	if Out != os.Stdout {
		t.Fatal("nil out replaced Out")
	}
}
