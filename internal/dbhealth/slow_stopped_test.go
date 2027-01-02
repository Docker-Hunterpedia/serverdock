package dbhealth

import (
	"strings"
	"testing"
)

func (r *rig) stop() {
	r.sql(`UPDATE services SET stopped_at = 'x', stopped_by_admin = 1 WHERE id = 1`)
}

// A redeploy starts a stopped service (plan 0052): a stopped database is never deployed for
// its slow queries, and nothing that would do it is offered.
func TestAStoppedDatabaseIsNotStarted(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newRig(t)
		if !on {
			turnedOn(r)
		}
		r.stop()
		_, err := r.set(on)
		wantErr(t, err, "stopped: start it first")
		if len(r.redeploys) != 0 || len(r.agent.slow) != 0 {
			t.Error(on, r.redeploys, r.agent.slow)
		}
	}
	r := newRig(t)
	turnedOn(r)
	r.stop()
	out, err := r.h.read(ctx, "shop/pg", false)
	if err != nil || out.Slow != (Slow{}) || !strings.Contains(out.Unread, "stopped") || len(r.agent.health) != 0 {
		t.Error(err, out.Slow, out.Unread)
	}
}

// Somebody stops it while the try is checked: taking the setting back would start it again.
func TestAStopDuringTheTryIsNotUndone(t *testing.T) {
	r := newRig(t)
	r.agent.setupFails = 1 << 30
	r.agent.during = r.stop
	_, err := r.set(true)
	wantErr(t, err, "stopped meanwhile")
	if len(r.redeploys) != 1 {
		t.Errorf("deploys: %q", r.redeploys)
	}
}

// Stopped while the database was asked what it loads: nothing is deployed.
func TestAStopWhileTheDatabaseIsAskedIsNotUndone(t *testing.T) {
	r := newRig(t)
	r.agent.asked = r.stop
	_, err := r.set(true)
	wantErr(t, err, "stopped: start it first")
	if len(r.redeploys) != 0 {
		t.Errorf("deploys: %q", r.redeploys)
	}
}
