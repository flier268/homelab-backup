package schedule

import (
	"sort"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
)

// CronSimError is the kind of a rejected cron expression. Its message is
// surfaced to operators ("Bad day-of-month").
var CronSimError = errs.NewKind("CronSimError", errs.Exception)

const (
	lastDay     = -1000 // "L" in day-of-month, or the nth of "5L" in day-of-week
	lastWeekday = -1001 // "LW" in day-of-month
)

type fieldKind int

const (
	fSecond fieldKind = iota
	fMinute
	fHour
	fDay
	fMonth
	fDOW
)

var (
	fieldNames   = [...]string{"second", "minute", "hour", "day-of-month", "month", "day-of-week"}
	fieldLo      = [...]int{0, 0, 0, 1, 1, 0}
	fieldHi      = [...]int{59, 59, 23, 31, 12, 7} // inclusive
	symbolicDays = []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}
	symbolicMons = []string{"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}
	daysInMonth  = [...]int{-1, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
)

// item is a spec item: a plain int, or a (weekday, nth) tuple for "5#2"
// and "5L" (nth == lastDay).
type item struct {
	a, b int
	tup  bool
}

type itemSet map[item]struct{}

func (f fieldKind) err() error { return errs.New(CronSimError, "Bad "+fieldNames[f]) }

// atoi converts digits only. Huge values saturate; they are out of
// range everywhere except as a step, where any huge value behaves alike.
func (f fieldKind) atoi(s string) (int, error) {
	if s == "" {
		return 0, f.err()
	}
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, f.err()
		}
		if v < 1<<40 {
			v = v*10 + int(c-'0')
		}
	}
	return v, nil
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// intValue converts a number or, for months and weekdays, a symbolic name.
func (f fieldKind) intValue(s string) (int, error) {
	if f == fMonth {
		if i := indexOf(symbolicMons, s); i >= 0 {
			return i + 1, nil
		}
	}
	if f == fDOW {
		if i := indexOf(symbolicDays, s); i >= 0 {
			return i, nil
		}
	}
	v, err := f.atoi(s)
	if err != nil {
		return 0, err
	}
	if v < fieldLo[f] || v > fieldHi[f] {
		return 0, f.err()
	}
	return v, nil
}

func (f fieldKind) full() itemSet {
	set := itemSet{}
	for v := fieldLo[f]; v <= fieldHi[f]; v++ {
		set[item{a: v}] = struct{}{}
	}
	return set
}

func sortedInts(set itemSet) []int {
	out := make([]int, 0, len(set))
	for it := range set {
		out = append(out, it.a)
	}
	sort.Ints(out)
	return out
}

// parse parses one whole field into its set of items.
func (f fieldKind) parse(s string) (itemSet, error) {
	if s == "*" {
		return f.full(), nil
	}
	if strings.Contains(s, ",") {
		result := itemSet{}
		for _, term := range strings.Split(s, ",") {
			part, err := f.parse(term)
			if err != nil {
				return nil, err
			}
			for it := range part {
				result[it] = struct{}{}
			}
		}
		return result, nil
	}
	if f == fDOW && strings.Contains(s, "L") {
		value := s[:len(s)-1]
		if !isASCIIDigits(value) {
			return nil, f.err()
		}
		dow, err := f.intValue(value)
		if err != nil {
			return nil, err
		}
		return itemSet{{a: dow, b: lastDay, tup: true}: {}}, nil
	}
	if f == fDOW && strings.Contains(s, "#") {
		term, nthStr, _ := strings.Cut(s, "#")
		nth, err := f.atoi(nthStr)
		if err != nil {
			return nil, err
		}
		if nth < 1 || nth > 5 {
			return nil, f.err()
		}
		dow, err := f.intValue(term)
		if err != nil {
			return nil, err
		}
		return itemSet{{a: dow, b: nth, tup: true}: {}}, nil
	}
	if strings.Contains(s, "/") {
		term, stepStr, _ := strings.Cut(s, "/")
		step, err := f.atoi(stepStr)
		if err != nil {
			return nil, err
		}
		if step == 0 {
			return nil, f.err()
		}
		items, err := f.parse(term)
		if err != nil {
			return nil, err
		}
		if len(items) == 1 {
			for it := range items {
				if !it.tup && (it.a == lastDay || it.a == lastWeekday) {
					return items, nil
				}
			}
		}
		out := itemSet{}
		if len(items) == 1 {
			var start int
			for it := range items {
				start = it.a
			}
			for v := start; v <= fieldHi[f]; v += step {
				out[item{a: v}] = struct{}{}
			}
			return out, nil
		}
		ints := sortedInts(items)
		for i := 0; i < len(ints); i += step {
			out[item{a: ints[i]}] = struct{}{}
		}
		return out, nil
	}
	if strings.Contains(s, "-") {
		startStr, endStr, _ := strings.Cut(s, "-")
		start, err := f.intValue(startStr)
		if err != nil {
			return nil, err
		}
		end, err := f.intValue(endStr)
		if err != nil {
			return nil, err
		}
		if end < start {
			return nil, f.err()
		}
		out := itemSet{}
		for v := start; v <= end; v++ {
			out[item{a: v}] = struct{}{}
		}
		return out, nil
	}
	if f == fDay && s == "LW" {
		return itemSet{{a: lastWeekday}: {}}, nil
	}
	if f == fDay && s == "L" {
		return itemSet{{a: lastDay}: {}}, nil
	}
	v, err := f.intValue(s)
	if err != nil {
		return nil, err
	}
	return itemSet{{a: v}: {}}, nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// cronSim iterates the times matching a cron expression, forward or in
// reverse, from a starting time.
type cronSim struct {
	dt      wallClock
	dir     int64
	seconds itemSet
	minutes itemSet
	hours   itemSet
	days    itemSet
	months  itemSet
	weekday itemSet
	dayAnd  bool
	fixup   *time.Location
}

func has(set itemSet, v int) bool {
	_, ok := set[item{a: v}]
	return ok
}

func (c *cronSim) hasTuple(a, b int) bool {
	_, ok := c.weekday[item{a: a, b: b, tup: true}]
	return ok
}

func newCronSim(expr string, dt wallClock, reverse bool) (*cronSim, error) {
	c := &cronSim{dt: dt, dir: 1}
	if reverse {
		c.dir = -1
	}
	parts := splitFields(strings.ToUpper(expr))
	if len(parts) == 5 {
		parts = append([]string{"0"}, parts...)
	}
	if len(parts) != 6 {
		return nil, errs.New(CronSimError, "Wrong number of fields")
	}
	c.dayAnd = strings.HasPrefix(parts[3], "*") || strings.HasPrefix(parts[5], "*")
	var err error
	for i, dst := range []*itemSet{&c.seconds, &c.minutes, &c.hours, &c.days, &c.months, &c.weekday} {
		if *dst, err = fieldKind(i).parse(parts[i]); err != nil {
			return nil, err
		}
	}
	if len(c.days) > 0 {
		minDay := 1 << 30
		for it := range c.days {
			if it.a < minDay {
				minDay = it.a
			}
		}
		if minDay > 29 {
			maxDays := -1
			for it := range c.months {
				if daysInMonth[it.a] > maxDays {
					maxDays = daysInMonth[it.a]
				}
			}
			if minDay > maxDays {
				return nil, fDay.err()
			}
		}
	}
	if c.dt.loc != nil && c.dt.loc != time.UTC {
		if !strings.HasPrefix(parts[1], "*") && !strings.HasPrefix(parts[2], "*") && len(splitFields(expr)) == 5 {
			// Debian-cron quirk: iterate on the naive wall clock.
			c.fixup = c.dt.loc
			c.dt = wallClock{wall: c.dt.wall}
		}
	}
	return c, nil
}

func (c *cronSim) tick(seconds int64) {
	d := seconds * c.dir
	if c.dt.loc != nil && c.dt.loc != time.UTC {
		c.dt = fromInstant(c.dt.instant()+d, c.dt.loc)
		return
	}
	c.dt.wall = c.dt.wall.Add(time.Duration(d) * time.Second)
	c.dt.fold = 0
}

func mod(a, n int) int { return ((a % n) + n) % n }

func (c *cronSim) replaceTime(h, mi, s int) {
	w := c.dt.wall
	c.dt.wall = time.Date(w.Year(), w.Month(), w.Day(), h, mi, s, 0, time.UTC)
}

func (c *cronSim) advanceSecond() bool {
	if has(c.seconds, c.dt.wall.Second()) {
		return false
	}
	if len(c.seconds) == 1 {
		for it := range c.seconds {
			c.tick(int64(mod(it.a-c.dt.wall.Second(), 60)))
		}
	}
	for !has(c.seconds, c.dt.wall.Second()) {
		c.tick(1)
		if c.dt.wall.Second() == 0 {
			break
		}
	}
	return true
}

func (c *cronSim) reverseSecond() bool {
	if has(c.seconds, c.dt.wall.Second()) {
		return false
	}
	if len(c.seconds) == 1 {
		for it := range c.seconds {
			c.tick(int64(mod(c.dt.wall.Second()-it.a, 60)))
		}
	}
	for !has(c.seconds, c.dt.wall.Second()) {
		c.tick(1)
		if c.dt.wall.Second() == 59 {
			break
		}
	}
	return true
}

func (c *cronSim) advanceMinute() bool {
	if has(c.minutes, c.dt.wall.Minute()) {
		return false
	}
	c.replaceTime(c.dt.wall.Hour(), c.dt.wall.Minute(), 0)
	if len(c.minutes) == 1 {
		for it := range c.minutes {
			c.tick(int64(mod(it.a-c.dt.wall.Minute(), 60)) * 60)
		}
	}
	for !has(c.minutes, c.dt.wall.Minute()) {
		c.tick(60)
		if c.dt.wall.Minute() == 0 {
			break
		}
	}
	return true
}

func (c *cronSim) reverseMinute() bool {
	if has(c.minutes, c.dt.wall.Minute()) {
		return false
	}
	c.replaceTime(c.dt.wall.Hour(), c.dt.wall.Minute(), 59)
	if len(c.minutes) == 1 {
		for it := range c.minutes {
			c.tick(int64(mod(c.dt.wall.Minute()-it.a, 60)) * 60)
		}
	}
	for !has(c.minutes, c.dt.wall.Minute()) {
		c.tick(60)
		if c.dt.wall.Minute() == 59 {
			break
		}
	}
	return true
}

func (c *cronSim) advanceHour() bool {
	if has(c.hours, c.dt.wall.Hour()) {
		return false
	}
	c.replaceTime(c.dt.wall.Hour(), 0, 0)
	for !has(c.hours, c.dt.wall.Hour()) {
		c.tick(3600)
		if c.dt.wall.Hour() == 0 {
			break
		}
	}
	return true
}

func (c *cronSim) reverseHour() bool {
	if has(c.hours, c.dt.wall.Hour()) {
		return false
	}
	c.replaceTime(c.dt.wall.Hour(), 59, 59)
	for !has(c.hours, c.dt.wall.Hour()) {
		c.tick(3600)
		if c.dt.wall.Hour() == 23 {
			break
		}
	}
	return true
}

func lastDayOfMonth(y int, m time.Month) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// lastWeekdayOf is the last Monday-to-Friday day of the month.
func lastWeekdayOf(y int, m time.Month) int {
	last := lastDayOfMonth(y, m)
	switch time.Date(y, m, last, 0, 0, 0, 0, time.UTC).Weekday() {
	case time.Sunday:
		return last - 2
	case time.Saturday:
		return last - 1
	}
	return last
}

func (c *cronSim) matchDom(d time.Time) bool {
	if has(c.days, d.Day()) {
		return true
	}
	if has(c.days, lastWeekday) && d.Day() >= 26 && d.Day() == lastWeekdayOf(d.Year(), d.Month()) {
		return true
	}
	if has(c.days, lastDay) && d.Day() >= 28 && d.Day() == lastDayOfMonth(d.Year(), d.Month()) {
		return true
	}
	return false
}

func (c *cronSim) matchDow(d time.Time) bool {
	dow := (int(d.Weekday())+6)%7 + 1 // Monday=1 .. Sunday=7
	if has(c.weekday, dow) || has(c.weekday, dow%7) {
		return true
	}
	if c.hasTuple(dow, lastDay) || c.hasTuple(dow%7, lastDay) {
		if d.Day()+7 > lastDayOfMonth(d.Year(), d.Month()) {
			return true
		}
	}
	idx := (d.Day() + 6) / 7
	return c.hasTuple(dow, idx) || c.hasTuple(dow%7, idx)
}

func (c *cronSim) matchDay(d time.Time) bool {
	if c.dayAnd {
		return c.matchDom(d) && c.matchDow(d)
	}
	return c.matchDom(d) || c.matchDow(d)
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

const endOfDay = 23*time.Hour + 59*time.Minute + 59*time.Second

func (c *cronSim) advanceDay() bool {
	needle := dateOnly(c.dt.wall)
	if c.matchDay(needle) {
		return false
	}
	for !c.matchDay(needle) {
		needle = needle.AddDate(0, 0, 1)
		if needle.Day() == 1 {
			break
		}
	}
	c.dt = wallClock{wall: needle, loc: c.dt.loc}
	return true
}

func (c *cronSim) reverseDay() bool {
	needle := dateOnly(c.dt.wall)
	if c.matchDay(needle) {
		return false
	}
	month := needle.Month()
	for !c.matchDay(needle) {
		needle = needle.AddDate(0, 0, -1)
		if needle.Month() != month {
			break
		}
	}
	c.dt = wallClock{wall: needle.Add(endOfDay), loc: c.dt.loc}
	return true
}

func (c *cronSim) advanceMonth() {
	if has(c.months, int(c.dt.wall.Month())) {
		return
	}
	needle := dateOnly(c.dt.wall)
	for !has(c.months, int(needle.Month())) {
		needle = time.Date(needle.Year(), needle.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	c.dt = wallClock{wall: needle, loc: c.dt.loc}
}

func (c *cronSim) reverseMonth() {
	if has(c.months, int(c.dt.wall.Month())) {
		return
	}
	needle := dateOnly(c.dt.wall)
	for !has(c.months, int(needle.Month())) {
		needle = time.Date(needle.Year(), needle.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	}
	c.dt = wallClock{wall: needle.Add(endOfDay), loc: c.dt.loc}
}

// advance rolls forward until all constraints hold; false means "give up"
// (nothing matched within 50 years).
func (c *cronSim) advance() bool {
	startYear := c.dt.wall.Year()
	for {
		c.advanceMonth()
		if c.dt.wall.Year() > startYear+50 {
			return false
		}
		if c.advanceDay() || c.advanceHour() || c.advanceMinute() || c.advanceSecond() {
			continue
		}
		return true
	}
}

func (c *cronSim) reverse() bool {
	if c.fixup != nil {
		for isImaginary(c.dt.wall, c.fixup) {
			c.dt.wall = c.dt.wall.Add(-time.Minute)
		}
	}
	startYear := c.dt.wall.Year()
	for {
		c.reverseMonth()
		if c.dt.wall.Year() < startYear-50 {
			return false
		}
		if c.reverseDay() || c.reverseHour() || c.reverseMinute() || c.reverseSecond() {
			continue
		}
		return true
	}
}

// next returns the next matching time; ok is false when advance gave up.
func (c *cronSim) next() (wallClock, bool) {
	c.tick(1)
	if c.dir == 1 {
		if !c.advance() {
			return wallClock{}, false
		}
	} else if !c.reverse() {
		return wallClock{}, false
	}
	if c.fixup != nil {
		for isImaginary(c.dt.wall, c.fixup) {
			c.dt.wall = c.dt.wall.Add(time.Minute)
		}
		return wallClock{wall: c.dt.wall, loc: c.fixup}, true
	}
	return c.dt, true
}

// splitFields splits s on runs of Unicode whitespace as isSpace defines it.
func splitFields(s string) []string {
	return strings.FieldsFunc(s, isSpace)
}

// isSpace reports whitespace for cron fields and durations: ASCII and
// Unicode spaces plus the \x1c-\x1f separators.
func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
