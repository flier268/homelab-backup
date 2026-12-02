package backupstate

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/types"
)

// DefaultSuccessGraceSeconds is the grace added to two schedule periods.
const DefaultSuccessGraceSeconds = 3600

// StateLoader loads one service's state; LoadState is the default.
type StateLoader func(c types.GlobalConfig, service string) (types.BackupState, error)

// Due is the result of DueStatus. At is the retry time, the due or missed
// occurrence, or the next occurrence; the zero time means none.
type Due struct {
	Due    bool
	Reason string
	At     time.Time
}

// Staleness is the SuccessStaleness result; nil pointers mean unknown.
// The JSON tags are the keys maintenance status prints.
type Staleness struct {
	Stale          bool   `json:"stale"`
	LastSuccessAge *int64 `json:"last_success_age_seconds"`
	MaxSuccessAge  *int64 `json:"max_success_age_seconds"`
}

// lookup returns m[key] for a decoded mapping; ok is false for a missing key
// or a value that is not a mapping.
func lookup(m any, key string) (v any, ok bool) {
	switch x := m.(type) {
	case map[string]any:
		v, ok = x[key]
	case types.ServiceManifest:
		v, ok = x[key]
	case types.GlobalConfig:
		v, ok = x[key]
	case types.BackupState:
		v, ok = x[key]
	}
	return v, ok
}

func get(m any, key string) any {
	v, _ := lookup(m, key)
	return v
}

// truthy reports whether a decoded value counts as set: false for nil,
// false, zero, "" and empty collections.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// scheduleOf returns m's schedule, or an empty mapping when it is unset.
func scheduleOf(m types.ServiceManifest) any {
	if s := m["schedule"]; truthy(s) {
		return s
	}
	return map[string]any{}
}

// disabled reports whether the schedule has "enabled" set to false.
func disabled(schedule any) bool {
	enabled, ok := get(schedule, "enabled").(bool)
	return ok && !enabled
}

func addSeconds(t time.Time, seconds int64) time.Time {
	return t.Add(time.Duration(min(seconds, 1<<32)) * time.Second)
}

func minutes(t time.Time) string { return t.Format("2006-01-02T15:04-07:00") }

func nextText(next time.Time, ok bool) string {
	if !ok {
		return "unknown"
	}
	return minutes(next)
}

// DueStatus decides whether a service is due for a scheduled backup. A zero
// now means LocalNow and a nil loader means LoadState. The reasons are for
// people; nothing parses them.
func DueStatus(c types.GlobalConfig, m types.ServiceManifest, now time.Time, loader StateLoader) (Due, error) {
	if now.IsZero() {
		now = schedule.LocalNow()
	}
	if loader == nil {
		loader = LoadState
	}
	sched := m["schedule"]
	if disabled(sched) {
		return Due{Reason: "schedule disabled"}, nil
	}
	spec, err := schedule.ParseCron(get(sched, "cron"), "schedule.cron")
	if err != nil {
		return Due{}, err
	}
	service, _ := m["service"].(string)
	loaded, err := loader(c, service)
	if err != nil {
		return Due{}, err
	}
	state, err := ValidateState(loaded, service, "backup state")
	if err != nil {
		return Due{}, err
	}
	lastSuccess, hasSuccess := ParseISO(state["last_success_at"])
	lastAttempt, hasAttempt := ParseISO(state["last_attempt_at"])
	retry, ok := lookup(sched, "retry_after")
	if !ok {
		retry = "30m"
	}
	retryAfter, err := schedule.ParseDuration(retry, "schedule.retry_after")
	if err != nil {
		return Due{}, err
	}
	result := state["last_result"]
	if result == "failed" && hasAttempt {
		if retryAt := addSeconds(lastAttempt, retryAfter); now.Before(retryAt) {
			return Due{Reason: "retry at " + minutes(retryAt), At: retryAt}, nil
		}
	}
	occurrence, found, err := schedule.CronPrevious(spec, now)
	if err != nil {
		return Due{}, err
	}
	if !found {
		return Due{Reason: "no cron occurrence found in search window"}, nil
	}
	if result == "running" && hasAttempt && !lastAttempt.Before(occurrence) {
		// A process may have committed its snapshot and then failed to
		// persist the final success state. Treat an indeterminate attempt
		// as consuming only its own cron occurrence; a later occurrence
		// remains eligible.
		next, ok, err := schedule.CronNext(spec, now)
		if err != nil {
			return Due{}, err
		}
		return Due{Reason: "attempted at " + minutes(lastAttempt) + "; next at " + nextText(next, ok), At: next}, nil
	}
	if !hasSuccess || lastSuccess.Before(occurrence) {
		if lateness := get(sched, "max_lateness"); lateness != nil {
			seconds, err := schedule.ParseDuration(lateness, "schedule.max_lateness")
			if err != nil {
				return Due{}, err
			}
			if now.After(addSeconds(occurrence, seconds)) {
				next, ok, err := schedule.CronNext(spec, now)
				if err != nil {
					return Due{}, err
				}
				return Due{Reason: "missed " + minutes(occurrence) + "; next at " + nextText(next, ok), At: next}, nil
			}
		}
		return Due{Due: true, Reason: "due since " + minutes(occurrence), At: occurrence}, nil
	}
	next, ok, err := schedule.CronNext(spec, now)
	if err != nil {
		return Due{}, err
	}
	return Due{Reason: "next at " + nextText(next, ok), At: next}, nil
}

// SuccessAgeThreshold returns the seconds
// after which a missing successful backup must alert. Two schedule periods
// plus one hour of grace; alert.max_success_age can only raise that floor.
// ok is false when there is no usable schedule and no global value. A zero
// now means LocalNow.
func SuccessAgeThreshold(c types.GlobalConfig, m types.ServiceManifest, now time.Time) (seconds int64, ok bool, err error) {
	var configured int64
	hasConfigured := false
	if v := get(get(c, "alert"), "max_success_age"); truthy(v) {
		if configured, err = schedule.ParseDuration(v, "alert.max_success_age"); err != nil {
			return 0, false, err
		}
		hasConfigured = true
	}
	if now.IsZero() {
		now = schedule.LocalNow()
	}
	cron := get(scheduleOf(m), "cron")
	if cron == nil {
		return configured, hasConfigured, nil
	}
	spec, err := schedule.ParseCron(cron, "schedule.cron")
	if err != nil {
		return 0, false, err
	}
	previous, found, err := schedule.CronPrevious(spec, now)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return configured, hasConfigured, nil
	}
	following, found, err := schedule.CronNext(spec, previous)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return configured, hasConfigured, nil
	}
	derived := int64(2*following.Sub(previous).Seconds() + DefaultSuccessGraceSeconds)
	return max(configured, derived), true, nil
}

// SuccessStaleness reports whether a service
// has gone too long without a success. maxAgeSeconds overrides the derived
// threshold unless it is 0. A zero now means LocalNow.
func SuccessStaleness(c types.GlobalConfig, m types.ServiceManifest, state types.BackupState, now time.Time, maxAgeSeconds int64) (Staleness, error) {
	var result Staleness
	if now.IsZero() {
		now = schedule.LocalNow()
	}
	if disabled(scheduleOf(m)) {
		return result, nil
	}
	threshold, ok := maxAgeSeconds, maxAgeSeconds != 0
	if !ok {
		var err error
		if threshold, ok, err = SuccessAgeThreshold(c, m, now); err != nil {
			return result, err
		}
	}
	if !ok {
		return result, nil
	}
	result.MaxSuccessAge = &threshold
	reference, hasSuccess := ParseISO(state["last_success_at"])
	if !hasSuccess {
		// Never succeeded: measure from when the service was first seen so
		// a brand-new service is not reported before it had a chance to run.
		firstSeen, ok := ParseISO(state["first_seen_at"])
		if !ok {
			return result, nil
		}
		result.Stale = seconds(now.Sub(firstSeen)) > float64(threshold)
		return result, nil
	}
	age := seconds(now.Sub(reference))
	rounded := int64(math.RoundToEven(age))
	result.LastSuccessAge = &rounded
	result.Stale = age > float64(threshold)
	return result, nil
}

// seconds returns d as a float number of seconds, to whole microseconds.
func seconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1e6 }

// DurationNumber is d in seconds rounded to three decimals, written the way
// earlier releases wrote the float ("12.0", "0.333"), for
// last_duration_seconds. A plain float64 would be written as "12" and read
// back as an integer.
func DurationNumber(d time.Duration) json.Number {
	s := strconv.FormatFloat(math.Round(d.Seconds()*1000)/1000, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return json.Number(s)
}
