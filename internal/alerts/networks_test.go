package alerts

import "testing"

// Plan 0053: a server whose networks could not be applied raises one alert, and it resolves.
func TestNetworksAlertRaisesAndResolves(t *testing.T) {
	e, _, _, st := rig(t)
	open := func() (n int) {
		t.Helper()
		if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE key = 'networks_not_applied:local' AND resolved_at IS NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	e.Networks("", "they still reach what they reached before")
	e.Networks("", "they still reach what they reached before")
	e.Wait()
	if open() != 1 {
		t.Errorf("open: %d", open())
	}
	e.Networks("", "")
	e.Wait()
	if open() != 0 {
		t.Errorf("after it was well again: %d", open())
	}
}
