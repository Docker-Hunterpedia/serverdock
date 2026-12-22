// Package cron parses the five-field schedules that backups and scheduled jobs run on.
package cron

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed 5-field cron expression (minute hour day-of-month month
// day-of-week) in an explicit timezone (plan 0002: "cron with explicit timezone").
// Day-of-month and day-of-week follow cron: when both are restricted, a day matches
// either. Names (JAN, MON) and the @daily-style shortcuts are accepted.
type Schedule struct {
	min, hour, dom, month, dow uint64
	domStar, dowStar           bool
	loc                        *time.Location
	expr                       string
}

var shortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var monthNames = map[string]int{"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6, "JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12}
var dayNames = map[string]int{"SUN": 0, "MON": 1, "TUE": 2, "WED": 3, "THU": 4, "FRI": 5, "SAT": 6}

// Parse parses expr in the IANA timezone tz ("" is UTC).
func Parse(expr, tz string) (*Schedule, error) {
	if tz == "" {
		tz = "UTC"
	}
	if len(tz) > 64 || strings.ContainsAny(tz, "\x00\\") || strings.Contains(tz, "..") {
		return nil, errors.New("the timezone is not an IANA name")
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("the timezone %q is not known on this server", tz)
	}
	e := strings.TrimSpace(expr)
	if s, ok := shortcuts[strings.ToLower(e)]; ok {
		e = s
	}
	f := strings.Fields(e)
	if len(f) != 5 {
		return nil, errors.New("a schedule has 5 fields: minute hour day-of-month month day-of-week")
	}
	s := &Schedule{loc: loc, expr: strings.Join(f, " ")}
	type field struct {
		dst      *uint64
		lo, hi   int
		names    map[string]int
		star     *bool
		name     string
		sundayIs bool
	}
	fields := []field{
		{&s.min, 0, 59, nil, nil, "minute", false},
		{&s.hour, 0, 23, nil, nil, "hour", false},
		{&s.dom, 1, 31, nil, &s.domStar, "day of month", false},
		{&s.month, 1, 12, monthNames, nil, "month", false},
		{&s.dow, 0, 7, dayNames, &s.dowStar, "day of week", true},
	}
	for i, fd := range fields {
		bits, star, err := parseField(f[i], fd.lo, fd.hi, fd.names)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", fd.name, err)
		}
		if fd.sundayIs && bits&(1<<7) != 0 {
			bits = bits&^(1<<7) | 1 // 7 is Sunday too
		}
		*fd.dst = bits
		if fd.star != nil {
			*fd.star = star
		}
	}
	if _, ok := s.Next(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)); !ok {
		return nil, errors.New("this schedule never runs")
	}
	return s, nil
}

func parseField(s string, lo, hi int, names map[string]int) (uint64, bool, error) {
	var bits uint64
	star := s == "*" || strings.HasPrefix(s, "*/")
	for _, part := range strings.Split(s, ",") {
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepS)
			if err != nil || n < 1 || n > hi {
				return 0, false, fmt.Errorf("bad step %q", stepS)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			x, y, isRange := strings.Cut(rng, "-")
			var err error
			if a, err = value(x, names); err != nil {
				return 0, false, err
			}
			b = a
			if isRange {
				if b, err = value(y, names); err != nil {
					return 0, false, err
				}
			} else if hasStep {
				b = hi
			}
		}
		if a < lo || b > hi || a > b {
			return 0, false, fmt.Errorf("%q is out of range %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, star, nil
}

func value(s string, names map[string]int) (int, error) {
	if v, ok := names[strings.ToUpper(s)]; ok {
		return v, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return n, nil
}

// String is the normalised expression.
func (s *Schedule) String() string { return s.expr }

// Location is the schedule's timezone.
func (s *Schedule) Location() *time.Location { return s.loc }

func (s *Schedule) dayMatches(t time.Time) bool {
	d := s.dom&(1<<uint(t.Day())) != 0
	w := s.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case s.domStar && s.dowStar:
		return true
	case s.domStar:
		return w
	case s.dowStar:
		return d
	}
	return d || w
}

// Next returns the first time strictly after t (to the minute) that matches, in the
// schedule's timezone. Wall times that a DST change skips do not run that day;
// wall times that happen twice run once (Go picks which of the two). It searches at most five
// years ahead; ok is false when nothing matches in that span.
func (s *Schedule) Next(t time.Time) (time.Time, bool) {
	t = t.In(s.loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.loc)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.loc)
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			next := time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, s.loc)
			if !next.After(t) { // a DST fold: move on in absolute time
				next = t.Add(time.Hour).Truncate(time.Hour)
			}
			t = next
			continue
		}
		if s.min&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}
