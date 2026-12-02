package schedule

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/types"
)

// DefaultSearchMinutes is the search_minutes default of cron_previous and
// cron_next: five years of 366 days.
const DefaultSearchMinutes = 366 * 24 * 60 * 5

var durationRE = regexp.MustCompile(`^(\p{Nd}+)(m|h|d|w)$`)

// localtimePath is schedule.LOCALTIME_PATH; tests replace it.
var localtimePath = "/etc/localtime"

var (
	localMu  sync.Mutex
	localLoc *time.Location
)

// resetLocalTimezone is local_timezone.cache_clear().
func resetLocalTimezone() {
	localMu.Lock()
	localLoc = nil
	localMu.Unlock()
}

// LocalTimezone ports schedule.local_timezone. Like Python it reads
// /etc/localtime directly (ZoneInfo.from_file) and never looks up zone names,
// so the binary needs no embedded tzdata. When the file cannot be read or is
// not TZif data it falls back to a fixed offset taken from the current local
// time (datetime.now().astimezone().tzinfo). The result is cached.
func LocalTimezone() *time.Location {
	localMu.Lock()
	defer localMu.Unlock()
	if localLoc != nil {
		return localLoc
	}
	if data, err := os.ReadFile(localtimePath); err == nil {
		if loc, err := time.LoadLocationFromTZData("", data); err == nil {
			localLoc = loc
			return loc
		}
	}
	name, offset := time.Now().Zone()
	localLoc = time.FixedZone(name, offset)
	return localLoc
}

// LocalNow ports schedule.local_now.
func LocalNow() time.Time {
	return time.Now().In(LocalTimezone())
}

// pyStr is str(value) for the few value types a manifest path can have.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	}
	return fmt.Sprint(v)
}

// digitValue is int() of one Unicode decimal digit.
func digitValue(r rune) int {
	start := r
	for unicode.Is(unicode.Nd, start-1) {
		start--
	}
	return int(r-start) % 10
}

// ParseDuration ports schedule.parse_duration and returns seconds. value is
// the raw manifest value; anything that is not a string is rejected.
//
// Deviation: Python integers are unbounded, so an absurdly long number only
// fails later (timedelta overflow). Here a value that does not fit in int64
// seconds is rejected with "<field> is too large".
func ParseDuration(value any, field string) (int64, error) {
	s, ok := value.(string)
	if !ok {
		return 0, errs.Value("%s must be a duration string such as 30m, 6h, or 1d", field)
	}
	match := durationRE.FindStringSubmatch(strings.ToLower(strings.TrimFunc(s, isPySpace)))
	if match == nil {
		return 0, errs.Value("%s must match <number><m|h|d|w>, for example 30m, 6h, 1d", field)
	}
	unit := map[string]int64{"m": 60, "h": 3600, "d": 86400, "w": 604800}[match[2]]
	var number int64
	tooLarge := false
	for _, r := range match[1] {
		d := int64(digitValue(r))
		if number > (math.MaxInt64-d)/10 {
			tooLarge = true
			break
		}
		number = number*10 + d
	}
	if !tooLarge && number > 0 && number > math.MaxInt64/unit {
		tooLarge = true
	}
	if tooLarge {
		return 0, errs.Value("%s is too large", field)
	}
	if number <= 0 {
		return 0, errs.Value("%s must be greater than zero", field)
	}
	return number * unit, nil
}

// sundayRangeEnd is re.sub(r'(?i)-sun(?=($|[,/]))', '-7', ...).
var sundayRangeEnd = regexp.MustCompile(`(?i)-sun([,/]|$)`)

// ParseCron ports schedule.parse_cron. expression is the raw manifest value.
// The returned string is the normalised expression (single spaces, a trailing
// "-sun" in the weekday field rewritten to "-7").
func ParseCron(expression any, field string) (string, error) {
	text, ok := expression.(string)
	if !ok {
		return "", errs.Value("%s must be a standard 5-field cron string", field)
	}
	parts := pySplit(text)
	if len(parts) != 5 {
		return "", errs.Value("%s must contain exactly 5 fields: minute hour day-of-month month day-of-week", field)
	}
	parts[4] = sundayRangeEnd.ReplaceAllString(parts[4], "-7$1")
	spec := strings.Join(parts, " ")
	if _, err := newCronSim(spec, pdt{wall: naiveWall(2000, 1, 1, 0, 0, 0)}, false); err != nil {
		return "", errs.Value("%s is invalid or never matches a real calendar date: %s", field, err.Error())
	}
	return spec, nil
}

// CronHasOccurrence ports schedule.cron_has_occurrence.
func CronHasOccurrence(spec string) bool {
	c, err := newCronSim(spec, pdt{wall: naiveWall(2000, 1, 1, 0, 0, 0)}, false)
	if err != nil {
		return false
	}
	_, ok := c.next()
	return ok
}

// minuteFloor is now.replace(second=0, microsecond=0): the wall clock changes,
// zone and fold stay.
func minuteFloor(p pdt) pdt {
	w := p.wall
	p.wall = time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), 0, 0, time.UTC)
	return p
}

// CronPrevious ports schedule.cron_previous with the default search bound.
func CronPrevious(spec string, now time.Time) (time.Time, bool, error) {
	return CronPreviousWithin(spec, now, DefaultSearchMinutes)
}

// CronPreviousWithin ports schedule.cron_previous. The result is inclusive of
// now's minute. ok is false where Python returns None (no occurrence, or none
// within searchMinutes). A spec that cronsim rejects is a CronSimError, as in
// Python.
func CronPreviousWithin(spec string, now time.Time, searchMinutes int64) (time.Time, bool, error) {
	current := minuteFloor(fromTime(now))
	// CronSim reverse iteration is inclusive via a one-second offset. Use
	// elapsed-time arithmetic so the second DST fall-back fold stays selected.
	start := elapsedAdd(current, 1)
	c, err := newCronSim(spec, start, true)
	if err != nil {
		return time.Time{}, false, err
	}
	candidate, ok := c.next()
	if !ok {
		return time.Time{}, false, nil
	}
	boundary := current.instant() - searchMinutes*60
	if candidate.instant() >= boundary {
		return candidate.toTime(), true, nil
	}
	return time.Time{}, false, nil
}

// CronNext ports schedule.cron_next with the default search bound.
func CronNext(spec string, now time.Time) (time.Time, bool, error) {
	return CronNextWithin(spec, now, DefaultSearchMinutes)
}

// CronNextWithin ports schedule.cron_next; see CronPreviousWithin.
func CronNextWithin(spec string, now time.Time, searchMinutes int64) (time.Time, bool, error) {
	current := minuteFloor(fromTime(now))
	c, err := newCronSim(spec, current, false)
	if err != nil {
		return time.Time{}, false, err
	}
	candidate, ok := c.next()
	if !ok {
		return time.Time{}, false, nil
	}
	boundary := current.instant() + searchMinutes*60
	if candidate.instant() <= boundary {
		return candidate.toTime(), true, nil
	}
	return time.Time{}, false, nil
}

// getKey is dict.get for the mapping types a decoded YAML mapping can have.
func getKey(m any, key string) (any, bool) {
	switch x := m.(type) {
	case map[string]any:
		v, ok := x[key]
		return v, ok
	case types.ServiceManifest:
		v, ok := x[key]
		return v, ok
	case map[any]any:
		v, ok := x[key]
		return v, ok
	}
	return nil, false
}

// mappingKeys returns the keys of a decoded mapping, or ok=false when m is
// not a mapping.
func mappingKeys(m any) (keys []any, ok bool) {
	switch x := m.(type) {
	case map[string]any:
		for k := range x {
			keys = append(keys, k)
		}
	case types.ServiceManifest:
		for k := range x {
			keys = append(keys, k)
		}
	case map[any]any:
		for k := range x {
			keys = append(keys, k)
		}
	default:
		return nil, false
	}
	return keys, true
}

// pyRepr is repr() for a mapping key.
func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return errs.PyRepr(s)
	}
	return pyStr(v)
}

// truthy is Python's bool(value) for decoded YAML values.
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
	case map[any]any:
		return len(x) > 0
	}
	return true
}

// ValidateSchedule ports schedule.validate_schedule.
func ValidateSchedule(m types.ServiceManifest) error {
	path := "<manifest>"
	if v, ok := m["_path"]; ok {
		path = pyStr(v)
	}
	schedule := m["schedule"]
	keys, isMap := mappingKeys(schedule)
	if !isMap {
		return errs.Value("%s: schedule must be a mapping", path)
	}
	allowed := map[string]bool{"cron": true, "retry_after": true, "max_lateness": true, "enabled": true}
	var unknown []any
	for _, k := range keys {
		if s, ok := k.(string); ok && allowed[s] {
			continue
		}
		unknown = append(unknown, k)
	}
	if len(unknown) > 0 {
		return errs.Value("%s: unsupported schedule fields: %s; use cron only", path, sortedRepr(unknown))
	}
	enabled, present := getKey(schedule, "enabled")
	if !present {
		enabled = true
	}
	flag, isBool := enabled.(bool)
	if !isBool {
		return errs.Value("%s: schedule.enabled must be boolean", path)
	}
	if !flag {
		return nil
	}
	cron, _ := getKey(schedule, "cron")
	if !truthy(cron) {
		return errs.Value("%s: schedule.cron is required", path)
	}
	spec, err := ParseCron(cron, path+": schedule.cron")
	if err != nil {
		return err
	}
	if !CronHasOccurrence(spec) {
		return errs.Value("%s: schedule.cron never matches a real calendar date", path)
	}
	retry, present := getKey(schedule, "retry_after")
	if !present {
		retry = "30m"
	}
	if _, err := ParseDuration(retry, path+": schedule.retry_after"); err != nil {
		return err
	}
	if lateness, _ := getKey(schedule, "max_lateness"); lateness != nil {
		if _, err := ParseDuration(lateness, path+": schedule.max_lateness"); err != nil {
			return err
		}
	}
	return nil
}

// sortedRepr is repr(sorted(keys)). Strings sort by code point (UTF-8 byte
// order is the same). Python raises TypeError for keys of mixed types; that
// case falls back to repr order.
func sortedRepr(keys []any) string {
	reprs := make([]string, len(keys))
	allStrings := true
	for _, k := range keys {
		if _, ok := k.(string); !ok {
			allStrings = false
		}
	}
	if allStrings {
		sort.Slice(keys, func(i, j int) bool { return keys[i].(string) < keys[j].(string) })
	}
	for i, k := range keys {
		reprs[i] = pyRepr(k)
	}
	if !allStrings {
		sort.Strings(reprs)
	}
	return "[" + strings.Join(reprs, ", ") + "]"
}
