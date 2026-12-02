// Command backupctl is the Go port of the Python backupctl CLI. It stays a
// thin entry point; everything lives in internal/cli.
package main

import (
	"fmt"
	"os"

	"github.com/flier268/homelab-backup/internal/cli"
	"github.com/flier268/homelab-backup/internal/launcher"
	"github.com/flier268/homelab-backup/internal/stdio"
)

func main() {
	// install and uninstall manage the releases themselves: a shared lease
	// on the release this binary runs from would make uninstall refuse
	// every time and keep install from replacing a broken release.
	if !cli.ManagesReleases(os.Args[1:]) {
		// Before the SIGINT handler: Ctrl-C while waiting for the release
		// lease simply ends the process, as it did with the Python
		// launcher.
		if err := launcher.Prepare(); err != nil {
			fmt.Fprintf(stdio.Err, "ERROR: %v\n", err)
			os.Exit(1)
		}
	}
	cli.HandleInterrupt()
	os.Exit(cli.Main(os.Args[1:]))
}
