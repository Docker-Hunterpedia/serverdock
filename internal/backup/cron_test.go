package backup

import (
	"testing"
	"time"
)

func TestScheduleNext(t *testing.T) {
	at := func(s string, loc *time.Location) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	utc := time.UTC
	cases := []struct{ expr, tz, from, want string }{
		{"30 3 * * *", "UTC", "2026-12-10 03:29", "2026-12-10 03:30"},
		{"30 3 * * *", "UTC", "2026-12-10 03:30", "2026-12-11 03:30"},
		{"@daily", "UTC", "2026-12-31 23:59", "2027-01-01 00:00"},
		{"*/15 * * * *", "UTC", "2026-12-10 10:07", "2026-12-10 10:15"},
		{"0 9 * * MON-FRI", "UTC", "2026-12-11 10:00", "2026-12-14 09:00"}, // Fri -> Mon
		{"0 0 29 2 *", "UTC", "2026-03-01 00:00", "2028-02-29 00:00"},
		{"0 12 1 * 0", "UTC", "2026-12-02 00:00", "2026-12-06 12:00"}, // dom OR dow: Sunday the 6th
		{"0 0 * * 7", "UTC", "2026-12-10 00:00", "2026-12-13 00:00"},  // 7 is Sunday
	}
	for _, c := range cases {
		s, err := ParseSchedule(c.expr, c.tz)
		if err != nil {
			t.Fatalf("%s: %v", c.expr, err)
		}
		got, ok := s.Next(at(c.from, utc))
		if !ok || !got.Equal(at(c.want, utc)) {
			t.Errorf("%s from %s: %v, want %s", c.expr, c.from, got, c.want)
		}
	}
}

func TestScheduleTimezoneAndDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no zoneinfo on this machine")
	}
	s, err := ParseSchedule("30 2 * * *", "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 2027-03-28 02:30 does not exist in Berlin (clocks jump 02:00 -> 03:00): that day
	// is skipped, the next run is the 29th.
	got, _ := s.Next(time.Date(2027, 3, 28, 0, 0, 0, 0, loc))
	if got.Day() != 29 || got.Hour() != 2 || got.Minute() != 30 {
		t.Errorf("spring forward: %v", got)
	}
	// 2027-10-31 02:30 happens twice; it runs once.
	first, _ := s.Next(time.Date(2027, 10, 31, 0, 0, 0, 0, loc))
	second, _ := s.Next(first)
	if first.Day() != 31 || second.Day() != 1 {
		t.Errorf("fall back: %v then %v", first, second)
	}
	// A daily 03:00 in Berlin is 02:00 UTC in winter.
	s, _ = ParseSchedule("0 3 * * *", "Europe/Berlin")
	got, _ = s.Next(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if got.UTC().Hour() != 2 {
		t.Errorf("winter offset: %v", got.UTC())
	}
}

func TestScheduleRefusals(t *testing.T) {
	for _, c := range []struct{ expr, tz string }{
		{"* * * *", "UTC"}, {"60 * * * *", "UTC"}, {"* 24 * * *", "UTC"}, {"0 0 31 2 *", "UTC"}, {"0 0 30 2 *", "UTC"},
		{"*/0 * * * *", "UTC"}, {"5-1 * * * *", "UTC"}, {"0 0 * * *", "Mars/Olympus"}, {"0 0 * * *", "../../etc/passwd"}, {"x * * * *", "UTC"},
	} {
		if _, err := ParseSchedule(c.expr, c.tz); err == nil {
			t.Errorf("%q %q accepted", c.expr, c.tz)
		}
	}
}
