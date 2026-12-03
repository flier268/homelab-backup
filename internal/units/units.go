package units

// UnitNames are the systemd units install ships and uninstall removes:
// every file of systemd/ in the repository.
var UnitNames = []string{
	"homelab-backup.service",
	"homelab-backup.timer",
	"homelab-backup-maintenance.service",
	"homelab-backup-maintenance.timer",
	"homelab-backup-check.service",
	"homelab-backup-check.timer",
	"homelab-backup-status.service",
	"homelab-backup-status.timer",
	"homelab-backup-notify@.service",
	WebService,
}

// WebService runs the web UI. It is not enabled by install; uninstall
// disables and stops it with the timers, and install restarts it only if
// it was running.
const WebService = "homelab-backup-web.service"

// TimerNames are the timers: uninstall disables them first, and they are
// the only units the web UI may enable or disable.
var TimerNames = []string{
	"homelab-backup.timer",
	"homelab-backup-maintenance.timer",
	"homelab-backup-check.timer",
	"homelab-backup-status.timer",
}

// ServiceNames are the services uninstall stops after the timers.
var ServiceNames = []string{
	"homelab-backup.service",
	"homelab-backup-maintenance.service",
	"homelab-backup-check.service",
	"homelab-backup-status.service",
}

// IsTimer reports whether name is one of TimerNames.
func IsTimer(name string) bool {
	for _, t := range TimerNames {
		if t == name {
			return true
		}
	}
	return false
}
