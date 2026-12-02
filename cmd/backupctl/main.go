// Command backupctl is the Go port of the Python backupctl CLI. It stays a
// thin entry point; everything lives in internal/cli.
package main

import (
	"os"

	"github.com/flier268/homelab-backup/internal/cli"
)

func main() {
	cli.HandleInterrupt()
	os.Exit(cli.Main(os.Args[1:]))
}
