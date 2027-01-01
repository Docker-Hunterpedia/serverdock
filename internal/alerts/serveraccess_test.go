package alerts

import "testing"

// One alert per job, loud, however often the job is looked at.
func TestServerAccessAlertsOncePerJob(t *testing.T) {
	e, f, c, st := rig(t)
	e.ServerAccess(7, "An SSH key was added", "To the account deploy.")
	e.Wait()
	c.add(2 * DedupeWindow)
	e.ServerAccess(7, "An SSH key was added", "To the account deploy.")
	e.ServerAccess(8, "The terminal on the server was turned on", "For the account deploy.")
	e.ServerAccess(0, "nothing", "")
	e.Wait()
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM alerts WHERE kind = ?`, KindServerAccess).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if f.count() != 2 || f.sent[0].Quiet || f.sent[0].Kind != KindServerAccess {
		t.Errorf("%d %+v", f.count(), f.sent)
	}
	var none *Engine
	none.ServerAccess(1, "x", "y")
}
