package units

import (
	"strings"
	"testing"
)

func TestTimersAndServicesAreShippedUnits(t *testing.T) {
	shipped := map[string]bool{}
	for _, u := range UnitNames {
		shipped[u] = true
	}
	for _, list := range [][]string{TimerNames, ServiceNames} {
		for _, u := range list {
			if !shipped[u] {
				t.Errorf("%s is not in UnitNames", u)
			}
		}
	}
	for _, timer := range TimerNames {
		if !strings.HasSuffix(timer, ".timer") || !IsTimer(timer) {
			t.Errorf("bad timer %s", timer)
		}
	}
	for _, name := range []string{"homelab-backup.service", "ssh.timer", "", "homelab-backup.timer.d"} {
		if IsTimer(name) {
			t.Errorf("IsTimer(%q)", name)
		}
	}
}
