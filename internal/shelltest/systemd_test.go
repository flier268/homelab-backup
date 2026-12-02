package shelltest

// The systemd units, ported from tests/test_systemd_units.py (and the unit
// case of tests/test_files_mode.py). The Python case that compares the
// lock-holding units' TimeoutStartSec with maintenance's default
// alert.max_lock_age lives in internal/maintenance (units_test.go), next to
// the unexported default it reads.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const notifyUnit = "homelab-backup-notify@.service"

var alertingServices = []string{
	"homelab-backup.service",
	"homelab-backup-maintenance.service",
	"homelab-backup-check.service",
	"homelab-backup-status.service",
}

// unitFile is a parsed unit: section -> key -> value. It reads units the way
// the Python test did with configparser(strict=False): a repeated key keeps
// its last value.
type unitFile map[string]map[string]string

func parseUnit(t *testing.T, name string) unitFile {
	t.Helper()
	unit := unitFile{}
	var section map[string]string
	for _, raw := range strings.Split(readRepo(t, "systemd/"+name), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			key := line[1 : len(line)-1]
			if unit[key] == nil {
				unit[key] = map[string]string{}
			}
			section = unit[key]
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section == nil {
			t.Fatalf("%s: unparsable line %q", name, raw)
		}
		section[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return unit
}

// get fails the test when the section or key is missing (configparser's
// KeyError).
func (u unitFile) get(t *testing.T, section, key string) string {
	t.Helper()
	value, ok := u[section][key]
	if !ok {
		t.Fatalf("missing [%s] %s", section, key)
	}
	return value
}

// bashArray ports bash_array: the items of a NAME=( ... ) block.
func bashArray(t *testing.T, script, name string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `=\(\n(.*?)^\)`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("array %s not found", name)
	}
	var items []string
	for _, line := range strings.Split(m[1], "\n") {
		if line = strings.TrimSpace(line); line != "" {
			items = append(items, line)
		}
	}
	return items
}

func sortStrings(s []string) { sort.Strings(s) }

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

func TestBackupAndMaintenanceServicesAlertOnFailure(t *testing.T) {
	for _, name := range alertingServices {
		if got := parseUnit(t, name).get(t, "Unit", "OnFailure"); got != "homelab-backup-notify@%n.service" {
			t.Errorf("%s: OnFailure=%q", name, got)
		}
	}
}

func TestOneshotServicesTimeOut(t *testing.T) {
	for name, timeout := range map[string]string{
		"homelab-backup.service":             "12h",
		"homelab-backup-maintenance.service": "12h",
		"homelab-backup-check.service":       "12h",
		"homelab-backup-status.service":      "15min",
		notifyUnit:                           "5min",
	} {
		unit := parseUnit(t, name)
		if got := unit.get(t, "Service", "Type"); got != "oneshot" {
			t.Errorf("%s: Type=%q", name, got)
		}
		if got := unit.get(t, "Service", "TimeoutStartSec"); got != timeout {
			t.Errorf("%s: TimeoutStartSec=%q, want %q", name, got, timeout)
		}
	}
}

func TestCheckHasItsOwnServiceAndTimer(t *testing.T) {
	service := parseUnit(t, "homelab-backup-check.service")
	if got := service.get(t, "Service", "ExecStart"); got != "/usr/local/sbin/backupctl check" {
		t.Errorf("ExecStart=%q", got)
	}
	if got := service.get(t, "Service", "Type"); got != "oneshot" {
		t.Errorf("Type=%q", got)
	}
	timer := parseUnit(t, "homelab-backup-check.timer")
	if _, ok := timer["Timer"]["OnCalendar"]; !ok {
		t.Error("check timer has no OnCalendar")
	}
	if got := timer.get(t, "Install", "WantedBy"); got != "timers.target" {
		t.Errorf("WantedBy=%q", got)
	}
}

func TestMaintenanceNoLongerRunsCheck(t *testing.T) {
	text := readRepo(t, "systemd/homelab-backup-maintenance.service")
	assertNotContains(t, text, "ExecStopPost")
	assertNotContains(t, text, "backupctl check")
}

func TestStatusTimerRunsStaleAlert(t *testing.T) {
	// --notify so healthchecks receives success pings.
	if got := parseUnit(t, "homelab-backup-status.service").get(t, "Service", "ExecStart"); got != "/usr/local/sbin/backupctl status --notify" {
		t.Errorf("ExecStart=%q", got)
	}
	if _, ok := parseUnit(t, "homelab-backup-status.timer")["Timer"]["OnCalendar"]; !ok {
		t.Error("status timer has no OnCalendar")
	}
}

func TestCheckTimeoutDocumentsItsReasoning(t *testing.T) {
	text := readRepo(t, "systemd/homelab-backup-check.service")
	for _, phrase := range []string{"read_data_subset", "alert.max_lock_age", "raise both"} {
		assertContains(t, text, phrase)
	}
}

func TestNotifyTemplateDoesNotRecurse(t *testing.T) {
	notify := parseUnit(t, notifyUnit)
	if _, ok := notify["Unit"]["OnFailure"]; ok {
		t.Error("the notify template has OnFailure=")
	}
	if got := notify.get(t, "Service", "ExecStart"); got != "/usr/local/sbin/backupctl notify-failure %i" {
		t.Errorf("ExecStart=%q", got)
	}
}

func TestInstallerAndUninstallerShipEveryUnit(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot, "systemd"))
	if err != nil {
		t.Fatal(err)
	}
	var shipped, timers []string
	for _, entry := range entries {
		shipped = append(shipped, entry.Name())
		if strings.HasSuffix(entry.Name(), ".timer") {
			timers = append(timers, entry.Name())
		}
	}
	sort.Strings(shipped)
	sort.Strings(timers)
	install := readRepo(t, "install.sh")
	uninstall := readRepo(t, "uninstall.sh")
	equal := func(what string, got, want []string) {
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	equal("install.sh UNIT_NAMES", sorted(bashArray(t, install, "UNIT_NAMES")), shipped)
	equal("uninstall.sh UNIT_NAMES", sorted(bashArray(t, uninstall, "UNIT_NAMES")), shipped)
	equal("uninstall.sh TIMER_NAMES", sorted(bashArray(t, uninstall, "TIMER_NAMES")), timers)
	found := false
	for _, name := range bashArray(t, uninstall, "SERVICE_NAMES") {
		found = found || name == "homelab-backup-check.service"
	}
	if !found {
		t.Error("uninstall.sh SERVICE_NAMES lacks homelab-backup-check.service")
	}
}

func TestUnitsPassSystemdAnalyzeVerify(t *testing.T) {
	requireCommand(t, "systemd-analyze")
	tmp := t.TempDir()
	entries, err := os.ReadDir(filepath.Join(repoRoot, "systemd"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		text := strings.ReplaceAll(readRepo(t, "systemd/"+entry.Name()), "/usr/local/sbin/backupctl", "/bin/true")
		writeFile(t, filepath.Join(tmp, entry.Name()), text)
	}
	writeFile(t, filepath.Join(tmp, "homelab-backup-notify@x.service"), readFile(t, filepath.Join(tmp, notifyUnit)))
	var files []string
	for _, path := range glob(t, filepath.Join(tmp, "*")) {
		if !strings.HasSuffix(path, "@.service") {
			files = append(files, path)
		}
	}
	cmd := exec.Command("systemd-analyze", append([]string{"verify", "--man=no"}, files...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("systemd-analyze verify: %v\n%s", err, out)
	}
}

// Ported from tests/test_files_mode.py.
func TestSystemdOrdersAfterDockerWithoutRequiringIt(t *testing.T) {
	unit := readRepo(t, "systemd/homelab-backup.service")
	assertContains(t, unit, "After=docker.service network-online.target")
	assertNotContains(t, unit, "Requires=docker.service")
}
