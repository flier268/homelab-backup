// Package units names the systemd units backupctl ships: install writes
// them, uninstall removes them, and the web UI reads and toggles the
// timers. Keeping the lists in a leaf package lets those packages share
// them without importing each other.
//
// Allowed internal imports: none.
package units
