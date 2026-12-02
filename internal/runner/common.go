package runner

import "fmt"

// Leaf constants and helpers that have no better home yet.

// RsyncArchive is the rsync archive flag set. Archive mode keeps sockets, FIFOs
// and device nodes (-D) so that a restore with --delete does not remove
// them from a live tree.
const RsyncArchive = "-aHAX"

// MinFreeBytes is the free space (1 GiB) a backup must leave on disk.
const MinFreeBytes int64 = 1 << 30

// FormatBytes formats a size in "12.00 KiB" style, PiB at most.
func FormatBytes(value float64) string {
	amount := value
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	for _, unit := range units {
		if amount < 1024 || unit == "PiB" {
			return fmt.Sprintf("%.2f %s", amount, unit)
		}
		amount /= 1024
	}
	panic("unreachable")
}
