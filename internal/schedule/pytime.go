package schedule

import "time"

// pdt models a Python datetime as cronsim sees it: a wall clock (held in a
// time.Time located in UTC, used only for its fields), an optional zone
// (nil means naive) and the PEP 495 fold. Arithmetic on the wall clock is
// plain (Python "naive" arithmetic); instants come from utcoffset.
type pdt struct {
	wall time.Time
	loc  *time.Location
	fold int
}

func naiveWall(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, time.UTC)
}

// offsetFor is zoneinfo's utcoffset for a wall time and fold: in a gap fold 0
// uses the offset before the transition and fold 1 the one after; in an
// overlap fold 0 selects the first occurrence.
func offsetFor(loc *time.Location, wall time.Time, fold int) int {
	w := wall.Unix()
	zoneAt := func(inst int64) int {
		_, off := time.Unix(inst, 0).In(loc).Zone()
		return off
	}
	before := zoneAt(w - 86400)
	after := zoneAt(w + 86400)
	if before == after {
		return before
	}
	vb := zoneAt(w-int64(before)) == before
	va := zoneAt(w-int64(after)) == after
	switch {
	case vb && va:
		if fold == 0 {
			return before
		}
		return after
	case vb:
		return before
	case va:
		return after
	default:
		if fold == 0 {
			return before
		}
		return after
	}
}

// instant is the UTC instant (Unix seconds) of an aware pdt; naive values
// are returned as their wall clock, like schedule._absolute.
func (p pdt) instant() int64 {
	if p.loc == nil {
		return p.wall.Unix()
	}
	return p.wall.Unix() - int64(offsetFor(p.loc, p.wall, p.fold))
}

// fromInstant is datetime.fromtimestamp(inst, loc) / astimezone(loc).
func fromInstant(inst int64, loc *time.Location) pdt {
	_, off := time.Unix(inst, 0).In(loc).Zone()
	wall := time.Unix(inst+int64(off), 0).UTC()
	fold := 0
	if offsetFor(loc, wall, 0) != off {
		fold = 1
	}
	return pdt{wall: wall, loc: loc, fold: fold}
}

// fromTime converts an aware time.Time, which fixes the fold.
func fromTime(t time.Time) pdt {
	return fromInstant(t.Unix(), t.Location())
}

func (p pdt) toTime() time.Time {
	return time.Unix(p.instant(), 0).In(p.loc)
}

// isImaginary is cronsim.is_imaginary: the wall time does not exist in loc.
func isImaginary(wall time.Time, loc *time.Location) bool {
	p := pdt{wall: wall, loc: loc}
	return !fromInstant(p.instant(), loc).wall.Equal(wall)
}

// elapsedAdd is schedule._elapsed_add for aware values.
func elapsedAdd(p pdt, seconds int64) pdt {
	if p.loc == nil {
		p.wall = p.wall.Add(time.Duration(seconds) * time.Second)
		p.fold = 0
		return p
	}
	return fromInstant(p.instant()+seconds, p.loc)
}
