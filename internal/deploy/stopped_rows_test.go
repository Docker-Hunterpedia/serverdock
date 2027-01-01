package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// One test for the rows of plan 0052's table (D7) that have no test of their own.

// markStopped writes what an administrator's Stop writes, without queueing anything.
func markStopped(t *testing.T, st *store.Store, service int64) {
	t.Helper()
	mustExec(t, st, `UPDATE services SET stopped_at = 'x', stop_job_id = 999999, stopped_by_kind = 'user', stopped_by_id = '1', stopped_by_admin = 1 WHERE id = ?`, service)
}

func wantRefused(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), want) {
		t.Errorf("want a refusal that says %q, got %v", want, err)
	}
}

func TestAutoUpdateNeverStartsAStoppedService(t *testing.T) {
	r := newAURun(t)
	markStopped(t, r.st, 1)
	var before, after int
	const count = `SELECT (SELECT COUNT(*) FROM deploys) + (SELECT COUNT(*) FROM jobs WHERE kind = 'deploy')`
	if err := r.st.R.QueryRow(count).Scan(&before); err != nil {
		t.Fatal(err)
	}
	out := r.run()
	if err := r.st.R.QueryRow(count).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before || len(out.Services) != 1 || !strings.Contains(out.Services[0].Detail, stoppedUnattended) || len(r.loudNotices()) != 0 {
		t.Fatalf("%d to %d, %+v, %+v", before, after, out.Services, r.notices)
	}
	if p := r.last(); p.Running() {
		t.Errorf("the policy must not be left running: %+v", p)
	}
}

func TestAStoppedAppIsNotMoved(t *testing.T) {
	g := newMoveRig(t)
	read := g.planned("moves.plan", `{"service":"p/web","server":"web2"}`)
	markStopped(t, g.st, g.old)
	plan := g.plan(t)
	if plan.Ready || !strings.Contains(strings.Join(plan.Blocks, "\n"), stoppedMessage) {
		t.Errorf("%+v", plan.Blocks)
	}
	if _, err := g.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(read), actions.Options{Confirm: "p/web"}); err == nil {
		t.Error("a stopped app was moved")
	}
}

func TestAStoppedMovedAppDoesNotGoBack(t *testing.T) {
	g := newMoveRig(t)
	newID := g.switched(t)
	mustExec(t, g.st, `UPDATE servers SET cert_serial = '09'`)
	markStopped(t, g.st, newID)
	_, err := g.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	wantRefused(t, err, stoppedMessage)
}

func TestCronAndCommandsDoNotRunForAStoppedService(t *testing.T) {
	r := newCronRig(t)
	r.run()
	r.add("a")
	markStopped(t, r.st, r.svc)
	_, err := r.invoke(adminTok, "cron.run", m{"service": "p/web", "name": "a"})
	wantRefused(t, err, stoppedMessage)
	_, err = r.invoke(adminTok, "services.run_command", m{"service": "p/web", "command": []string{"x"}})
	wantRefused(t, err, stoppedMessage)
	r.due(cronLate / 2)
	r.untilStates(TaskSkipped)
	if len(r.ops.started) != 0 {
		t.Errorf("a command ran: %+v", r.ops.started)
	}
}

func TestStopRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		actor   actions.Actor
		prepare func(g *rrig)
		want    string
	}{
		"versions kept": {stopAdmin, func(g *rrig) {
			mustExec(g.t, g.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionVersionsKept, g.svc)
		}, "two versions"},
		"a running scheduled job": {stopAdmin, func(g *rrig) {
			mustExec(g.t, g.st, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, next_at, created_at, updated_at) VALUES (7, ?, 'a', '0 3 * * *', 'UTC', '["x"]', 60, 1, 1, 1)`, g.svc)
			mustExec(g.t, g.st, `INSERT INTO task_runs(service_id, cron_id, kind, state, started_at, command_json) VALUES (?, 7, 'cron', 'running', 1, NULL)`, g.svc)
		}, "wait for it, or stop it"},
		"a running command": {stopAdmin, func(g *rrig) {
			mustExec(g.t, g.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (?, 'run', 'running', 1, '["x"]')`, g.svc)
		}, "wait for it, or stop it"},
		"a member at a database": {stopMember, func(g *rrig) {
			mustExec(g.t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'redis', '', '', 'x')`, g.svc)
		}, memberNoDatabase},
		"never deployed": {stopAdmin, func(g *rrig) {
			mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, g.svc)
		}, "never deployed"},
		"an adoption holds it": {stopAdmin, func(g *rrig) { holdService(g.t, g.st, g.svc, "returning") }, "shop"},
		"a preview": {stopAdmin, func(g *rrig) {
			mustExec(g.t, g.st, `INSERT INTO previews(project_id, base_project, number, state, fork, head_ref, head_sha, event_at, created_at, updated_at, provider, status_host, status_repo, expires_at)
				VALUES ((SELECT project_id FROM services WHERE id = ?), 'other', 1, 'active', 0, 'b', printf('%040d', 1), 'x', 'x', 'x', 'github', 'github.com', 'a/b', 'x')`, g.svc)
			RegisterPreviewGuard(g.reg, g.st) // as the server does
		}, "preview"},
	} {
		t.Run(name, func(t *testing.T) {
			g, d1 := powerRig(t)
			c.prepare(g)
			_, err := g.invoke(c.actor, "services.stop", m{"service": "p/web"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("want a refusal that says %q, got %v", c.want, err)
			}
			if g.wantedStop() || !g.running(d1) || g.rows(`SELECT COUNT(*) FROM jobs WHERE kind = ?`, jobs.KindServiceStop) != 0 {
				t.Error("something was done all the same")
			}
		})
	}
}

// A restore hold, maintenance and the note that the previous version is down.
func TestStopBesideHoldMaintenanceAndAttention(t *testing.T) {
	g, d1 := powerRig(t)
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1, maintenance = 1, maintenance_message = 'back soon', needs_attention = 'previous_version_down' WHERE id = ?`, g.svc)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if g.running(d1) || g.rows(`SELECT COUNT(*) FROM services WHERE id = ? AND restore_hold = 1 AND needs_attention IS NULL`, g.svc) != 1 {
		t.Fatal("Stop keeps the hold and clears previous_version_down")
	}
	// Releasing the hold does not start it.
	if err := endRestoreHold(context.Background(), g.st.W, g.svc); err != nil {
		t.Fatal(err)
	}
	if !g.wantedStop() || g.running(d1) {
		t.Fatal("the end of the hold started a stopped service")
	}
	if _, err := g.power(stopAdmin, "services.start"); err != nil {
		t.Fatal(err)
	}
	rules, err := loadRules(context.Background(), g.st.R, "")
	if err != nil {
		t.Fatal(err)
	}
	if i := rules.at[g.svc]; i == 0 || !rules.list[i-1].Maintenance || rules.list[i-1].Message != "back soon" {
		t.Errorf("maintenance must be shown again: %+v", rules.list)
	}
}

func TestAStoppedServiceCanBeDeleted(t *testing.T) {
	g, d1 := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), stopAdmin, "services.delete", []byte(`{"service":"p/web"}`), actions.Options{Confirm: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	_ = res
	g.until("the service to be gone", func() bool { return g.rows(`SELECT COUNT(*) FROM services WHERE id = ?`, g.svc) == 0 })
	if g.containerOf(d1) != nil {
		t.Error("the container was left")
	}
}
