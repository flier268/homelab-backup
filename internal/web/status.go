package web

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/backup"
	"github.com/flier268/homelab-backup/internal/backupstate"
	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/shlex"
	"github.com/flier268/homelab-backup/internal/types"
	"github.com/flier268/homelab-backup/internal/units"
	"github.com/flier268/homelab-backup/internal/version"
)

// loadConfig reads and validates /etc/homelab-backup/config.yaml like
// config.Cfg, but without printing (warnings about retired fields are
// dropped: the CLI shows them).
func loadConfig() (types.GlobalConfig, error) {
	text, err := security.ReadControlText(config.CFG, security.ControlFileOptions{})
	if err != nil {
		return nil, err
	}
	c, _, err := config.Parse([]byte(text), config.CFG)
	return c, err
}

// Dashboard is GET /api/dashboard. It is assembled from the same pure
// functions "status" uses, without the side effects of that command (no
// output, no exit status, no notification).
type Dashboard struct {
	Now            time.Time         `json:"now"`
	Version        string            `json:"version"`
	HostID         *string           `json:"host_id"`
	Repository     *string           `json:"repository"`
	ConfigError    *string           `json:"config_error"`
	ConfigFix      *Remediation      `json:"config_fix,omitempty"`
	Lock           *LockInfo         `json:"lock"`
	LockError      *string           `json:"lock_error"`
	LockFix        *Remediation      `json:"lock_fix,omitempty"`
	Services       []ServiceStatus   `json:"services"`
	ManifestErrors []ManifestProblem `json:"manifest_errors"`
	Units          []UnitStatus      `json:"units"`
	UnitsError     *string           `json:"units_error"`
}

// LockInfo describes the holder of the global lock.
type LockInfo struct {
	PID     int    `json:"pid"`
	Started string `json:"started"`
}

// ManifestProblem is a backup.yaml that failed to load.
type ManifestProblem struct {
	Path  string `json:"path"`
	Error string `json:"error"`
	Remediation
}

// Remediation is how to fix a failed check (usually a permission or
// ownership check): a command to run on the host, or an action to take.
// Every API answer that reports such a failure carries it, so the web UI
// can show the fix instead of only the error (see DEVELOPMENT.md).
type Remediation struct {
	SuggestedCommand string `json:"suggested_command,omitempty"`
	SuggestedAction  string `json:"suggested_action,omitempty"`
}

func remediationOf(err error) Remediation {
	if r := errs.Remediation(err); r != nil {
		return Remediation{
			SuggestedCommand: shlex.Join(r.SuggestedCommand),
			SuggestedAction:  r.SuggestedAction,
		}
	}
	return Remediation{}
}

// fixOf is remediationOf for an optional field: nil when err has no fix.
func fixOf(err error) *Remediation {
	if r := remediationOf(err); r != (Remediation{}) {
		return &r
	}
	return nil
}

// ServiceStatus is one service's schedule and last result.
type ServiceStatus struct {
	Service             string  `json:"service"`
	Name                string  `json:"name"`
	Path                string  `json:"path"`
	Enabled             bool    `json:"enabled"`
	Cron                *string `json:"cron"`
	ScheduleEnabled     bool    `json:"schedule_enabled"`
	Due                 bool    `json:"due"`
	ScheduleStatus      string  `json:"schedule_status"`
	NextRunAt           *string `json:"next_run_at"`
	LastResult          any     `json:"last_result"`
	LastSuccessAt       any     `json:"last_success_at"`
	LastAttemptAt       any     `json:"last_attempt_at"`
	LastDurationSeconds any     `json:"last_duration_seconds"`
	LastError           any     `json:"last_error"`
	LastRetentionError  any     `json:"last_retention_error"`
	Stale               bool    `json:"stale"`
	LastSuccessAge      *int64  `json:"last_success_age_seconds"`
	MaxSuccessAge       *int64  `json:"max_success_age_seconds"`
	Error               *string `json:"error"`
}

func ptr[T any](v T) *T { return &v }

// dashboard builds the dashboard at now.
func (s *Server) dashboard(now time.Time) Dashboard {
	d := Dashboard{Now: now, Version: version.Version, Services: []ServiceStatus{}, ManifestErrors: []ManifestProblem{}, Units: []UnitStatus{}}
	d.Units, d.UnitsError = s.unitStatuses()
	if d.Units == nil {
		d.Units = []UnitStatus{}
	}
	c, err := s.loadConfig()
	if err != nil {
		d.ConfigError, d.ConfigFix = ptr(err.Error()), fixOf(err)
		return d
	}
	d.HostID = ptr(str(c["host_id"]))
	d.Repository = ptr(backup.RedactRepository(str(c["repository"])))
	if holder, err := s.lockHolder(str(c["lock_file"])); err != nil {
		d.LockError, d.LockFix = ptr(err.Error()), fixOf(err)
	} else if holder != nil {
		d.Lock = &LockInfo{PID: holder.PID, Started: holder.Started}
	}
	ms, err := s.manifests(c, true, func(path string, err error) {
		d.ManifestErrors = append(d.ManifestErrors, ManifestProblem{Path: path, Error: err.Error(), Remediation: remediationOf(err)})
	})
	if err != nil {
		d.ManifestErrors = append(d.ManifestErrors, ManifestProblem{Path: str(c["services_root"]), Error: err.Error(), Remediation: remediationOf(err)})
	}
	local := now.In(schedule.LocalTimezone())
	for _, m := range ms {
		d.Services = append(d.Services, s.serviceStatus(c, m, local))
	}
	sort.Slice(d.Services, func(i, j int) bool { return d.Services[i].Service < d.Services[j].Service })
	return d
}

func (s *Server) serviceStatus(c types.GlobalConfig, m types.ServiceManifest, now time.Time) ServiceStatus {
	st := ServiceStatus{
		Service: str(m["service"]), Path: str(m["_path"]), Enabled: m["enabled"] != false, ScheduleEnabled: true,
	}
	st.Name = str(m["name"])
	if st.Name == "" {
		st.Name = st.Service
	}
	fail := func(err error) ServiceStatus {
		st.Error = ptr(err.Error())
		return st
	}
	sched, _ := m["schedule"].(map[string]any)
	if enabled, ok := sched["enabled"].(bool); ok && !enabled {
		st.ScheduleEnabled = false
	}
	if cron, ok := sched["cron"]; ok {
		st.Cron = ptr(fmt.Sprint(cron))
		if spec, err := schedule.ParseCron(cron, "schedule.cron"); err == nil {
			if next, ok, err := schedule.CronNext(spec, now); err == nil && ok {
				st.NextRunAt = ptr(next.Format(time.RFC3339))
			}
		}
	}
	state, err := s.loadState(c, st.Service)
	if err != nil {
		return fail(err)
	}
	st.LastResult = state["last_result"]
	st.LastSuccessAt = state["last_success_at"]
	st.LastAttemptAt = state["last_attempt_at"]
	st.LastDurationSeconds = state["last_duration_seconds"]
	st.LastError = state["last_error"]
	st.LastRetentionError = state["last_retention_error"]
	if !st.Enabled {
		st.ScheduleStatus = "service disabled"
		return st
	}
	due, err := backupstate.DueStatus(c, m, now, func(types.GlobalConfig, string) (types.BackupState, error) { return state, nil })
	if err != nil {
		return fail(err)
	}
	st.Due, st.ScheduleStatus = due.Due, due.Reason
	staleness, err := backupstate.SuccessStaleness(c, m, state, now, 0)
	if err != nil {
		return fail(err)
	}
	st.Stale, st.LastSuccessAge, st.MaxSuccessAge = staleness.Stale, staleness.LastSuccessAge, staleness.MaxSuccessAge
	return st
}

// UnitStatus is what systemctl reports about one of the shipped units.
type UnitStatus struct {
	Unit          string `json:"unit"`
	ActiveState   string `json:"active_state"`
	SubState      string `json:"sub_state"`
	UnitFileState string `json:"unit_file_state"`
	Result        string `json:"result"`
	NextRun       string `json:"next_run"`
	LastRun       string `json:"last_run"`
}

// statusUnits are the units the dashboard shows: the timers and the
// services they start.
var statusUnits = append(append([]string{}, units.TimerNames...), units.ServiceNames...)

var unitProperties = []string{"Id", "ActiveState", "SubState", "UnitFileState", "Result", "NextElapseUSecRealtime", "LastTriggerUSec", "ExecMainExitTimestamp"}

// unitStatuses runs one "systemctl show" for all units. Without systemd
// (a container) the error is reported instead.
func (s *Server) unitStatuses() ([]UnitStatus, *string) {
	argv := append([]string{"systemctl", "show", "--property=" + strings.Join(unitProperties, ",")}, statusUnits...)
	res, err := s.run(argv, runner.Options{Capture: true, NoCheck: true, Quiet: true, Timeout: 10 * time.Second})
	if err != nil {
		return nil, ptr("systemd is not available on this host, so timers cannot be shown or switched (" + err.Error() + ")")
	}
	if res.ReturnCode != 0 {
		return nil, ptr(fmt.Sprintf("systemctl show failed (exit %d): %s", res.ReturnCode, firstLine(res.Stderr)))
	}
	var out []UnitStatus
	for _, block := range strings.Split(strings.TrimSpace(res.Stdout), "\n\n") {
		p := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				p[k] = v
			}
		}
		if p["Id"] == "" {
			continue
		}
		u := UnitStatus{
			Unit: p["Id"], ActiveState: p["ActiveState"], SubState: p["SubState"],
			UnitFileState: p["UnitFileState"], Result: p["Result"],
		}
		if units.IsTimer(u.Unit) {
			u.NextRun, u.LastRun = p["NextElapseUSecRealtime"], p["LastTriggerUSec"]
		} else {
			u.LastRun = p["ExecMainExitTimestamp"]
		}
		out = append(out, u)
	}
	return out, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
