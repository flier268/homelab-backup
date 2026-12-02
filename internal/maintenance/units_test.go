package maintenance

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/flier268/homelab-backup/internal/schedule"
)

// Ports tests/test_systemd_units.py test_backup_timeout_stays_below_default_max_lock_age:
// every unit that holds the global lock must time out before the default
// alert.max_lock_age reports the lock as stalled.
func TestBackupTimeoutStaysBelowDefaultMaxLockAge(t *testing.T) {
	maxLockAge, err := schedule.ParseDuration(defaultMaxLockAge, "alert.max_lock_age")
	if err != nil {
		t.Fatal(err)
	}
	timeoutRE := regexp.MustCompile(`(?m)^TimeoutStartSec=(.*)$`)
	for _, name := range []string{
		"homelab-backup.service",
		"homelab-backup-maintenance.service",
		"homelab-backup-check.service",
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", "systemd", name))
		if err != nil {
			t.Fatal(err)
		}
		m := timeoutRE.FindAllStringSubmatch(string(data), -1)
		if m == nil {
			t.Fatalf("%s: no TimeoutStartSec", name)
		}
		timeout, err := schedule.ParseDuration(m[len(m)-1][1], "TimeoutStartSec")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if timeout >= maxLockAge {
			t.Errorf("%s: TimeoutStartSec %ds is not below max_lock_age %ds", name, timeout, maxLockAge)
		}
	}
}
