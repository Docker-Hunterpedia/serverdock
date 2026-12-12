package autoupdate

import (
	"testing"
	"time"
)

func utc(y int, mo time.Month, d, h, m int) time.Time {
	return time.Date(y, mo, d, h, m, 0, 0, time.UTC)
}

func TestWindowValidate(t *testing.T) {
	for _, w := range []Window{{180, 300, "UTC"}, {1320, 120, "Europe/Berlin"}, {0, 1439, "America/New_York"}} {
		if err := w.Validate(); err != nil {
			t.Errorf("%+v: %v", w, err)
		}
	}
	for _, w := range []Window{{60, 60, "UTC"}, {-1, 60, "UTC"}, {0, 1440, "UTC"}, {60, 120, ""}, {60, 120, "Mars/Base"}, {60, 120, string(make([]byte, 65))}} {
		if w.Validate() == nil {
			t.Errorf("%+v accepted", w)
		}
	}
}

func TestWindowOpenAndNext(t *testing.T) {
	w := Window{Start: 180, End: 300, TZ: "UTC"} // 03:00 to 05:00
	if !w.Open(utc(2026, 12, 11, 3, 0)) || !w.Open(utc(2026, 12, 11, 4, 59)) || w.Open(utc(2026, 12, 11, 5, 0)) || w.Open(utc(2026, 12, 11, 2, 59)) {
		t.Fatal("inside and outside")
	}
	now := utc(2026, 12, 11, 6, 0)
	if n, ok := w.NextOpen(now); !ok || !n.Equal(utc(2026, 12, 12, 3, 0)) {
		t.Fatalf("next opening %v %v", n, ok)
	}
	if n, _ := w.NextOpen(utc(2026, 12, 11, 4, 0)); !n.Equal(utc(2026, 12, 11, 4, 0)) {
		t.Fatalf("open now returns now: %v", n)
	}
	if n, _ := w.NextOpen(utc(2026, 12, 11, 1, 0)); !n.Equal(utc(2026, 12, 11, 3, 0)) {
		t.Fatalf("before today's opening: %v", n)
	}
	// Across midnight: 22:00 to 02:00.
	x := Window{Start: 1320, End: 120, TZ: "UTC"}
	for _, c := range []struct {
		at   time.Time
		open bool
	}{{utc(2026, 12, 11, 23, 0), true}, {utc(2026, 12, 12, 1, 59), true}, {utc(2026, 12, 12, 2, 0), false}, {utc(2026, 12, 11, 21, 59), false}, {utc(2026, 12, 11, 1, 0), true}} {
		if x.Open(c.at) != c.open {
			t.Errorf("%v open = %v, want %v", c.at, !c.open, c.open)
		}
	}
	if n, _ := x.NextOpen(utc(2026, 12, 12, 2, 0)); !n.Equal(utc(2026, 12, 12, 22, 0)) {
		t.Fatalf("next after a crossing window: %v", n)
	}
	if (Window{Start: 1, End: 2, TZ: "Nope"}).Open(now) {
		t.Fatal("an unknown zone is open")
	}
}

func TestWindowDST(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	ny, _ := time.LoadLocation("America/New_York")
	// Spring forward in Berlin: 2027-03-28, 02:00 becomes 03:00. A window that starts at
	// 02:30 starts at 03:00, the first valid minute after the gap.
	w := Window{Start: 150, End: 240, TZ: "Europe/Berlin"}
	n, ok := w.NextOpen(time.Date(2027, 3, 28, 0, 30, 0, 0, berlin))
	if !ok || !n.Equal(time.Date(2027, 3, 28, 3, 0, 0, 0, berlin)) {
		t.Fatalf("spring forward: next opening %v", n.In(berlin))
	}
	if !w.Open(time.Date(2027, 3, 28, 3, 30, 0, 0, berlin)) || w.Open(time.Date(2027, 3, 28, 4, 0, 0, 0, berlin)) {
		t.Fatal("spring-forward day's window")
	}
	// Fall back in New York: 2026-11-01, 01:00-02:00 happens twice. 01:30 is the first.
	f := Window{Start: 90, End: 150, TZ: "America/New_York"}
	first := time.Date(2026, 11, 1, 0, 0, 0, 0, ny).Add(90 * time.Minute) // 01:30 EDT
	n, ok = f.NextOpen(time.Date(2026, 11, 1, 0, 10, 0, 0, ny))
	if !ok || !n.Equal(first) {
		t.Fatalf("fall back: next opening %v, want the first 01:30 (%v)", n, first)
	}
	// A normal day around the changes is unharmed.
	if n, _ := w.NextOpen(time.Date(2027, 3, 29, 1, 0, 0, 0, berlin)); !n.Equal(time.Date(2027, 3, 29, 2, 30, 0, 0, berlin)) {
		t.Fatalf("the day after: %v", n.In(berlin))
	}
}
