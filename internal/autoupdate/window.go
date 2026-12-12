package autoupdate

import (
	"time"
)

// Window is when an update may start (plan 0021 D8): minutes after midnight on the
// wall clock of an IANA zone. End before Start crosses midnight (22:00 to 02:00).
type Window struct {
	Start, End int
	TZ         string
}

// MaxTZLen bounds a zone name.
const MaxTZLen = 64

// Validate checks the minutes and the zone.
func (w Window) Validate() error {
	if w.Start < 0 || w.Start > 1439 || w.End < 0 || w.End > 1439 {
		return refusal("The window times must be between 00:00 and 23:59.")
	}
	if w.Start == w.End {
		return refusal("The window must not start and end at the same time.")
	}
	if w.TZ == "" || len(w.TZ) > MaxTZLen {
		return refusal("The time zone must be an IANA name such as Europe/Berlin.")
	}
	if _, err := time.LoadLocation(w.TZ); err != nil {
		return refusal("The time zone " + w.TZ + " is not known.")
	}
	return nil
}

// Length is how long the window stays open each day.
func (w Window) Length() time.Duration {
	n := w.End - w.Start
	if n <= 0 {
		n += 1440
	}
	return time.Duration(n) * time.Minute
}

// wall is the minute of the day on t's local clock.
func wall(t time.Time) int { return t.Hour()*60 + t.Minute() }

// at is the instant of local wall-clock minute m on the date (y, mo, d) of loc.
//
//   - A minute the clock skips (spring forward) moves to the first valid minute after
//     the gap.
//   - A minute the clock repeats (fall back) is the first occurrence.
func at(loc *time.Location, y int, mo time.Month, d, m int) time.Time {
	t := time.Date(y, mo, d, m/60, m%60, 0, 0, loc)
	if wall(t) == m && t.Day() == d {
		// A repeated minute: the earlier of the two occurrences.
		for _, back := range []time.Duration{time.Hour, 30 * time.Minute} {
			if e := t.Add(-back); wall(e) == m && e.Day() == d {
				return e
			}
		}
		return t
	}
	// The minute does not exist today: the first instant on this date whose clock reads
	// at least m.
	base := time.Date(y, mo, d, 0, 0, 0, 0, loc)
	for i := 0; i <= 26*60; i++ {
		c := base.Add(time.Duration(i) * time.Minute)
		if c.Day() == d && wall(c) >= m {
			return c
		}
	}
	return t
}

// span is one opening: the instant it starts and the instant it ends.
func (w Window) span(loc *time.Location, day time.Time) (start, end time.Time) {
	y, mo, d := day.Date()
	start = at(loc, y, mo, d, w.Start)
	ey, emo, ed := y, mo, d
	if w.End <= w.Start {
		ey, emo, ed = day.AddDate(0, 0, 1).Date()
	}
	return start, at(loc, ey, emo, ed, w.End)
}

// Open reports whether an update may start at now.
func (w Window) Open(now time.Time) bool {
	loc, err := time.LoadLocation(w.TZ)
	if err != nil {
		return false
	}
	local := now.In(loc)
	for off := -1; off <= 0; off++ {
		s, e := w.span(loc, local.AddDate(0, 0, off))
		if !now.Before(s) && now.Before(e) {
			return true
		}
	}
	return false
}

// NextOpen is the first instant at or after now at which an update may start: now when
// the window is open. ok is false when the zone is unknown.
func (w Window) NextOpen(now time.Time) (time.Time, bool) {
	loc, err := time.LoadLocation(w.TZ)
	if err != nil {
		return time.Time{}, false
	}
	if w.Open(now) {
		return now, true
	}
	local := now.In(loc)
	for off := 0; off <= 2; off++ {
		s, _ := w.span(loc, local.AddDate(0, 0, off))
		if s.After(now) {
			return s, true
		}
	}
	return time.Time{}, false
}
