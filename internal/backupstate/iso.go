package backupstate

import (
	"strings"
	"time"
	"unicode/utf8"
)

// ParseISO parses the ISO 8601 timestamps that state files have held since
// the Python releases (the forms Python 3.12's datetime.fromisoformat
// accepts): a non-empty string that carries a UTC offset becomes that
// instant in UTC. Anything else, including a naive timestamp, yields
// ok=false.
//
// Accepted: YYYY-MM-DD, YYYYMMDD, YYYY-Www[-D] and YYYYWww[D] dates; any
// single character before the time; HH[:MM[:SS[.f]]] or compact
// HH[MM[SS[.f]]] times (a comma also starts the fraction, digits past the
// sixth are dropped); the offsets Z, +HH, +HHMM, +HH:MM and +HH:MM:SS[.f].
func ParseISO(value any) (time.Time, bool) {
	s, ok := value.(string)
	if !ok {
		return time.Time{}, false
	}
	date, rest, ok := parseDate(s)
	if !ok || rest == "" {
		return time.Time{}, false
	}
	_, size := utf8.DecodeRuneInString(rest)
	rest = rest[size:]
	i := strings.IndexAny(rest, "+-Z")
	if i < 0 {
		return time.Time{}, false
	}
	h, m, sec, micro, ok := parseClock(rest[:i])
	if !ok {
		return time.Time{}, false
	}
	var offset time.Duration
	if tz := rest[i:]; tz != "Z" {
		th, tm, ts, tmicro, ok := parseClock(tz[1:])
		if !ok {
			return time.Time{}, false
		}
		offset = time.Duration(th*3600+tm*60+ts)*time.Second + time.Duration(tmicro)*time.Microsecond
		if tz[0] == '-' {
			offset = -offset
		}
	}
	y, mo, d := date.Date()
	return time.Date(y, mo, d, h, m, sec, micro*1000, time.UTC).Add(-offset), true
}

// digits takes exactly n ASCII digits from the front of s.
func digits(s string, n int) (int, string, bool) {
	if len(s) < n {
		return 0, s, false
	}
	v := 0
	for _, c := range []byte(s[:n]) {
		if c < '0' || c > '9' {
			return 0, s, false
		}
		v = v*10 + int(c-'0')
	}
	return v, s[n:], true
}

func parseDate(s string) (time.Time, string, bool) {
	year, s, ok := digits(s, 4)
	if !ok || year == 0 {
		return time.Time{}, s, false
	}
	dashed := strings.HasPrefix(s, "-")
	if dashed {
		s = s[1:]
	}
	if strings.HasPrefix(s, "W") {
		week, rest, ok := digits(s[1:], 2)
		if !ok || week < 1 {
			return time.Time{}, s, false
		}
		day := 1
		if dashed && strings.HasPrefix(rest, "-") {
			if day, rest, ok = digits(rest[1:], 1); !ok {
				return time.Time{}, s, false
			}
		} else if d, r, isDay := digits(rest, 1); !dashed && isDay {
			day, rest = d, r
		}
		if day < 1 || day > 7 {
			return time.Time{}, s, false
		}
		// ISO week 1 contains 4 January; step back to its Monday.
		jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
		monday := jan4.AddDate(0, 0, -(int(jan4.Weekday())+6)%7)
		t := monday.AddDate(0, 0, (week-1)*7+day-1)
		if y, w := t.ISOWeek(); y != year || w != week {
			return time.Time{}, s, false
		}
		return t, rest, true
	}
	month, s, ok := digits(s, 2)
	if !ok {
		return time.Time{}, s, false
	}
	if dashed {
		if !strings.HasPrefix(s, "-") {
			return time.Time{}, s, false
		}
		s = s[1:]
	}
	day, s, ok := digits(s, 2)
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if !ok || t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return time.Time{}, s, false
	}
	return t, s, true
}

// parseClock parses HH[:MM[:SS[.f]]] or the compact form and consumes all
// of s. Hours are at most 23, minutes and seconds at most 59; the fraction
// is returned in microseconds.
func parseClock(s string) (h, m, sec, micro int, ok bool) {
	if h, s, ok = digits(s, 2); !ok || h > 23 {
		return 0, 0, 0, 0, false
	}
	colon := strings.HasPrefix(s, ":")
	for i, dst := range []*int{&m, &sec} {
		if s == "" {
			return h, m, sec, 0, true
		}
		if colon {
			if s[0] != ':' {
				return 0, 0, 0, 0, false
			}
			s = s[1:]
		}
		var v int
		if v, s, ok = digits(s, 2); !ok || v > 59 {
			return 0, 0, 0, 0, false
		}
		*dst = v
		if i == 1 && s != "" {
			if s[0] != '.' && s[0] != ',' {
				return 0, 0, 0, 0, false
			}
			frac := s[1:]
			n := 0
			for n < len(frac) && frac[n] >= '0' && frac[n] <= '9' {
				n++
			}
			if n == 0 || n != len(frac) {
				return 0, 0, 0, 0, false
			}
			micro, _, _ = digits((frac + "000000")[:6], 6)
			return h, m, sec, micro, true
		}
	}
	return h, m, sec, 0, s == ""
}

// FormatISO formats an aware time as ISO 8601: microseconds only when
// non-zero, offset as +HH:MM. This is the form earlier releases wrote;
// ParseISO accepts it.
func FormatISO(t time.Time) string {
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05-07:00")
	}
	return t.Format("2006-01-02T15:04:05.000000-07:00")
}
