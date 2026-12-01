package cli

import (
	"fmt"

	"github.com/flier268/homelab-backup/internal/stdio"
	"github.com/flier268/homelab-backup/internal/version"
)

// Main runs backupctl with args (without the program name) and returns the
// process exit status.
func Main(args []string) int {
	if len(args) == 1 && args[0] == "--version" {
		// argparse's version action prints to stdout and exits 0.
		fmt.Fprintf(stdio.Out, "backupctl %s\n", version.Version)
		return 0
	}
	fmt.Fprintln(stdio.Err, "ERROR: this command is not implemented in the Go port yet; use the Python backupctl")
	return 1
}
