package alerts

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0067 D13 and D17b: a failed deploy is not a repeat of another one, one app's failures
// have a limit of their own, and a stop of ServerDock is told once, also when told twice.

func failDeploy(e *Engine, service int64, number int) {
	e.DeployFinished(service, number, "failed", "health", "health_failed", true)
	e.Wait()
}

// seedApps makes n apps beside shop/api, with the ids 2 to n+1.
func seedApps(t *testing.T, st *store.Store, n int) {
	t.Helper()
	seedService(t, st)
	for i := 2; i <= n+1; i++ {
		exec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at, memory_mb)
			VALUES (?, 1, ?, 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x', 100)`, i, "app"+strconv.Itoa(i))
	}
}

func TestEveryFailedDeployIsSentOnce(t *testing.T) {
	e, f, c, st := rig(t)
	seedService(t, st)
	failDeploy(e, 1, 3)
	c.add(10 * time.Minute)
	failDeploy(e, 1, 4)
	if f.count() != 2 {
		t.Fatalf("two failures 10 minutes apart: sent %d", f.count())
	}
	e.DeployFinished(1, 5, "succeeded", "", "", true)
	c.add(time.Minute)
	failDeploy(e, 1, 6)
	if f.count() != 3 {
		t.Fatalf("after a success in between: sent %d", f.count())
	}
	failDeploy(e, 1, 6) // told again, as after a restart
	c.add(2 * time.Hour)
	failDeploy(e, 1, 6)
	if f.count() != 3 {
		t.Fatalf("the same deploy twice: sent %d", f.count())
	}
}

func TestOneAppsFailuresHaveALimit(t *testing.T) {
	e, f, p, c, st := phoneRig(t, true)
	seedApps(t, st, 1)
	c.add(20 * time.Minute) // 12:20
	for n := 2; n < 42; n++ {
		failDeploy(e, 1, n)
		c.add(time.Second)
	}
	if f.count() != AppFailureCap || p.count() != AppFailureCap {
		t.Fatalf("40 failures: %d messages, %d pushes", f.count(), p.count())
	}
	for i, m := range f.sent {
		if said := strings.Contains(m.Text, "Until 13:20 UTC, further failures of this app are shown only in the panel."); said != (i == 4) {
			t.Errorf("message %d: %q", i+1, m.Text)
		}
	}
	var detail, state string
	if err := st.R.QueryRow(`SELECT detail, send_state FROM alerts WHERE key = 'deploy_failed:1'`).Scan(&detail, &state); err != nil {
		t.Fatal(err)
	}
	if state != SendCapped || strings.Contains(detail, "Until") || !strings.HasPrefix(detail, "Deploy #41 of shop/api failed") {
		t.Fatalf("the row: %q %q", state, detail)
	}
	if !e.takeSlot(c.Now(), false) {
		t.Error("no place is left for the digest")
	}
	failDeploy(e, 2, 1)
	raise(e, LoginReset(1, "admin", 1))
	if f.count() != AppFailureCap+2 || p.count() != AppFailureCap+2 {
		t.Fatalf("another app and a login reset: %d messages, %d pushes", f.count(), p.count())
	}
	c.add(time.Hour)
	failDeploy(e, 1, 50)
	if f.count() != AppFailureCap+3 {
		t.Fatal("the next hour is not told")
	}
}

func TestManyAppsFailingLeaveTheKeptPlaces(t *testing.T) {
	e, f, p, _, st := phoneRig(t, true)
	seedApps(t, st, 8)
	for n := 1; n <= AppFailureCap; n++ {
		for app := int64(1); app <= 8; app++ {
			failDeploy(e, app, n)
		}
	}
	want := HourlyCap - LoudReserve
	if f.count() != want || p.count() != PushHourlyCap-LoudReserve {
		t.Fatalf("40 failures of 8 apps: %d messages, %d pushes", f.count(), p.count())
	}
	for i := 0; i < LoudReserve; i++ {
		raise(e, LoginReset(int64(i+2), "admin", 1))
	}
	if f.count() != HourlyCap || p.count() != PushHourlyCap {
		t.Fatalf("the kept places: %d messages, %d pushes", f.count(), p.count())
	}
}

func TestAStopOfServerDockIsToldOnce(t *testing.T) {
	e, f, c, st := rig(t)
	seedService(t, st)
	stopped := func(n int) {
		e.DeployFinished(1, n, "failed", "health", "shutdown", true)
		e.Wait()
	}
	stopped(1)
	c.add(2 * time.Hour)
	stopped(1) // the next start
	if f.count() != 1 {
		t.Fatalf("sent %d, want 1", f.count())
	}
	// One that was held back for a limit, or that no channel was there for, counts as told.
	exec(t, st, `UPDATE alerts SET send_state = 'capped' WHERE key = 'deploy_failed:1'`)
	stopped(1)
	if f.count() != 1 {
		t.Fatalf("a held back one told again: sent %d", f.count())
	}
	// "#10" is another deploy than "#1".
	stopped(10)
	if f.count() != 2 {
		t.Fatalf("sent %d, want 2", f.count())
	}
	// A send that failed, or one that never ran, is tried by the next start.
	f.fail = true
	stopped(11)
	f.fail = false
	stopped(11)
	exec(t, st, `UPDATE alerts SET send_state = NULL, detail = 'Deploy #12 of shop/api failed.' WHERE key = 'deploy_failed:1'`)
	stopped(12)
	if got := []bool{strings.HasPrefix(f.sent[2].Text, "Deploy #11 "), strings.HasPrefix(f.sent[len(f.sent)-1].Text, "Deploy #12 ")}; f.count() != 4 || slices.Contains(got, false) {
		t.Fatalf("sent %+v", f.sent)
	}
}
