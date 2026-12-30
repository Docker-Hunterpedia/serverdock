package alerts

import (
	"strings"
	"testing"
)

// Plan 0052: a service stopped on purpose raises no "stopped" alert; stopping it sends one
// notice, and a Stop that failed is an alert of its own.
func TestAStoppedServiceAlertsNobodyButSaysWhoStoppedIt(t *testing.T) {
	e, f, _, st := rig(t)
	seedService(t, st)
	exec(t, st, `UPDATE services SET stopped_at = 'x' WHERE id = 1`)
	e.ContainerChanged(1, 1, "exited")
	e.Wait()
	if f.count() != 0 {
		t.Fatalf("%d messages for a stopped service", f.count())
	}
	e.StopEnded(1, true, "token", "1")
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("%d messages after a Stop", f.count())
	}
	var title, detail string
	if err := st.R.QueryRow(`SELECT title, detail FROM alerts WHERE key LIKE '%:stopped' AND resolved_at IS NOT NULL`).Scan(&title, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(title, "shop/api") || !strings.Contains(detail, "An API token stopped shop/api") {
		t.Errorf("%q %q", title, detail)
	}
	e.StopEnded(1, false, "user", "1")
	e.Wait()
	var open int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key LIKE '%:stop' AND resolved_at IS NULL`).Scan(&open); err != nil || open != 1 {
		t.Fatalf("open alerts of a failed Stop: %d %v", open, err)
	}
}

// R5 of the systems review: the resync stopped what a failed Stop left running.
func TestAFailedStopIsResolvedWhenTheAppIsSeenDown(t *testing.T) {
	e, _, _, st := rig(t)
	seedService(t, st)
	exec(t, st, `UPDATE services SET stopped_at = 'x' WHERE id = 1`)
	e.StopEnded(1, false, "user", "1")
	e.Stopped(1)
	e.Wait()
	var open int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key LIKE '%:stop' AND resolved_at IS NULL`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("open alerts: %d %v", open, err)
	}
}
