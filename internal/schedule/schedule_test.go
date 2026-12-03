package schedule

import (
	"os"
	"testing"
	"time"
)

// utc builds a naive-looking time that behaves like UTC (no fixup, no
// offsets).
func utc(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.UTC)
}

func mustNY(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustNext(t *testing.T, spec string, now time.Time) time.Time {
	t.Helper()
	got, ok, err := CronNext(spec, now)
	if err != nil || !ok {
		t.Fatalf("CronNext(%q, %v) = %v, %v, %v", spec, now, got, ok, err)
	}
	return got
}

func mustPrevious(t *testing.T, spec string, now time.Time) time.Time {
	t.Helper()
	got, ok, err := CronPrevious(spec, now)
	if err != nil || !ok {
		t.Fatalf("CronPrevious(%q, %v) = %v, %v, %v", spec, now, got, ok, err)
	}
	return got
}

func mustParse(t *testing.T, expr string) string {
	t.Helper()
	spec, err := ParseCron(expr, "schedule.cron")
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestPreviousAndNextOccurrences(t *testing.T) {
	cases := []struct {
		expr                 string
		now, previous, after time.Time
	}{
		{"*/15 * * * *", utc(2026, 7, 13, 12, 7), utc(2026, 7, 13, 12, 0), utc(2026, 7, 13, 12, 15)},
		{"0 2,8,14,20 * * *", utc(2026, 7, 13, 12, 7), utc(2026, 7, 13, 8, 0), utc(2026, 7, 13, 14, 0)},
		{"0 0 * * mon", utc(2026, 7, 15, 12, 7), utc(2026, 7, 13, 0, 0), utc(2026, 7, 20, 0, 0)},
		{"0 0 29 2 *", utc(2024, 3, 1, 12, 7), utc(2024, 2, 29, 0, 0), utc(2028, 2, 29, 0, 0)},
	}
	for _, c := range cases {
		t.Run(c.expr, func(t *testing.T) {
			spec := mustParse(t, c.expr)
			if got := mustPrevious(t, spec, c.now); !got.Equal(c.previous) {
				t.Errorf("previous = %v, want %v", got, c.previous)
			}
			if got := mustNext(t, spec, c.now); !got.Equal(c.after) {
				t.Errorf("next = %v, want %v", got, c.after)
			}
		})
	}
}

func TestSundayRangesAcceptSevenAndNames(t *testing.T) {
	now := utc(2026, 7, 13, 12, 0)
	want := utc(2026, 7, 17, 0, 0)
	for _, expr := range []string{"0 0 * * 5-7", "0 0 * * fri-sun"} {
		t.Run(expr, func(t *testing.T) {
			if got := mustNext(t, mustParse(t, expr), now); !got.Equal(want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}

func TestStepFromSingleValueContinuesToFieldMaximum(t *testing.T) {
	got := mustNext(t, mustParse(t, "5/10 * * * *"), utc(2026, 7, 14, 12, 6))
	if want := utc(2026, 7, 14, 12, 15); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestStarStepKeepsDayFieldWildcardSemantics(t *testing.T) {
	got := mustNext(t, mustParse(t, "0 0 */1 * mon"), utc(2026, 7, 14, 0, 0))
	if want := utc(2026, 7, 20, 0, 0); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSpringForwardFixedJobRunsAfterSkippedInterval(t *testing.T) {
	ny := mustNY(t)
	spec := mustParse(t, "30 2 * * *")
	before := time.Date(2026, 3, 8, 1, 55, 0, 0, ny)
	after := time.Date(2026, 3, 8, 3, 5, 0, 0, ny)
	want := time.Date(2026, 3, 8, 3, 0, 0, 0, ny)
	if got := mustNext(t, spec, before); !got.Equal(want) {
		t.Errorf("next = %v, want %v", got, want)
	}
	if got := mustPrevious(t, spec, after); !got.Equal(want) {
		t.Errorf("previous = %v, want %v", got, want)
	}
}

// 2026-11-01 01:45 in New York with fold=1 is the second pass: 06:45 UTC.
func secondHour(ny *time.Location) time.Time {
	return time.Date(2026, 11, 1, 6, 45, 0, 0, time.UTC).In(ny)
}

func TestFallBackFixedJobIsNotRepeated(t *testing.T) {
	ny := mustNY(t)
	spec := mustParse(t, "30 1 * * *")
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC).In(ny) // 01:30 EDT, fold 0
	got := mustPrevious(t, spec, secondHour(ny))
	if !got.Equal(first) {
		t.Errorf("got %v, want %v", got, first)
	}
}

func TestFallBackFrequentJobKeepsSecondFold(t *testing.T) {
	ny := mustNY(t)
	spec := mustParse(t, "*/5 * * * *")
	now := secondHour(ny)
	previous := mustPrevious(t, spec, now)
	following := mustNext(t, spec, now)
	if !previous.Equal(now) {
		t.Errorf("previous = %v, want %v", previous, now)
	}
	if _, off := previous.Zone(); off != -5*3600 {
		t.Errorf("previous offset %d, want EST (second fold)", off)
	}
	want := time.Date(2026, 11, 1, 6, 50, 0, 0, time.UTC)
	if !following.Equal(want) {
		t.Errorf("next = %v, want %v", following, want)
	}
	if _, off := following.Zone(); off != -5*3600 {
		t.Errorf("next offset %d, want EST (second fold)", off)
	}
}

func TestLocalTimezoneKeepsTransitionRules(t *testing.T) {
	const zonefile = "/usr/share/zoneinfo/America/New_York"
	if _, err := os.Stat(zonefile); err != nil {
		t.Skip("system zoneinfo database is unavailable")
	}
	old := localtimePath
	t.Cleanup(func() { localtimePath = old; resetLocalTimezone() })
	localtimePath = zonefile
	resetLocalTimezone()
	loc := LocalTimezone()
	_, winter := time.Date(2026, 1, 1, 0, 0, 0, 0, loc).Zone()
	_, summer := time.Date(2026, 7, 1, 0, 0, 0, 0, loc).Zone()
	if winter == summer {
		t.Errorf("offsets equal (%d): transition rules lost", winter)
	}
}

func TestLocalTimezoneFallsBackToFixedOffset(t *testing.T) {
	old := localtimePath
	t.Cleanup(func() { localtimePath = old; resetLocalTimezone() })
	localtimePath = "/nonexistent/localtime"
	resetLocalTimezone()
	loc := LocalTimezone()
	_, want := time.Now().Zone()
	_, got := time.Now().In(loc).Zone()
	if got != want {
		t.Errorf("fallback offset %d, want %d", got, want)
	}
	if LocalTimezone() != loc {
		t.Error("local timezone is not cached")
	}
}

// The external name is the BACKUPCTL_FAILURE_TYPE contract (see package errs).
func TestCronInvalidExternalName(t *testing.T) {
	if got := CronInvalid.Name(); got != "CronSimError" {
		t.Fatalf("external name %q, want CronSimError", got)
	}
}

func TestLocalTimezoneName(t *testing.T) {
	dir := t.TempDir()
	old := localtimePath
	t.Cleanup(func() { localtimePath = old })
	link := dir + "/localtime"
	if err := os.Symlink("/usr/share/zoneinfo/Asia/Taipei", link); err != nil {
		t.Fatal(err)
	}
	localtimePath = link
	if got := LocalTimezoneName(); got != "Asia/Taipei" {
		t.Errorf("symlink: got %q", got)
	}
	plain := dir + "/plain"
	if err := os.WriteFile(plain, []byte("TZif"), 0o644); err != nil {
		t.Fatal(err)
	}
	localtimePath = plain
	if got := LocalTimezoneName(); got != "" {
		t.Errorf("regular file: got %q", got)
	}
}
