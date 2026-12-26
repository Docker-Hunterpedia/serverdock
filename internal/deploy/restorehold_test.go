package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// moveRow records a move of the service to nowhere in particular, in state.
func moveRow(t *testing.T, st *store.Store, from int64, deploy any, state string) {
	t.Helper()
	mustExec(t, st, `INSERT INTO app_moves(mode, from_service_id, from_ref, from_deploy_id, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
		VALUES ('move', ?, 'p/web', ?, 'p-2/web', 'web2', 'i', 's', ?, '{}', 'user', '1', 'x')`, from, deploy, state)
}

func text(t *testing.T, st *store.Store, q string, args ...any) string {
	t.Helper()
	var s string
	if err := st.R.QueryRow(q, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return s
}

// The start after a state restore holds every live app and ends the open moves, once.
func TestHoldRestored(t *testing.T) {
	st := openStore(t)
	live, moving, returning, never := addService(t, st, "a"), addService(t, st, "b"), addService(t, st, "c"), addService(t, st, "d")
	for _, s := range []int64{live, moving} {
		d := addDeploy(t, st, s, 1, "succeeded", "10.250.0.2")
		mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, s)
	}
	moveRow(t, st, moving, nil, "running")
	moveRow(t, st, returning, addDeploy(t, st, returning, 1, "succeeded", "10.250.0.3"), "returning")

	// Without the mark nothing changes.
	if n, err := HoldRestored(context.Background(), st, time.Now()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if got := text(t, st, `SELECT sum(restore_hold) || '/' || (SELECT group_concat(state) FROM (SELECT state FROM app_moves ORDER BY id)) FROM services`); got != "0/running,returning" {
		t.Fatal(got)
	}
	static := addService(t, st, "e")
	mustExec(t, st, `UPDATE services SET static_json = '{}', active_deploy_id = ? WHERE id = ?`, addDeploy(t, st, static, 1, "succeeded", "10.250.0.4"), static)
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if n, err := HoldRestored(context.Background(), st, time.Now()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	for s, want := range map[int64]string{live: "1", moving: "1", returning: "0", never: "0", static: "0"} {
		if got := text(t, st, `SELECT restore_hold FROM services WHERE id = ?`, s); got != want {
			t.Errorf("service %d: %s", s, got)
		}
	}
	if got := text(t, st, `SELECT group_concat(state || ':' || ifnull(reason_code, '')) FROM (SELECT * FROM app_moves ORDER BY id)`); got != "failed:restored,switched:restored" {
		t.Error(got)
	}
	if got := text(t, st, `SELECT reason FROM app_moves WHERE state = 'switched'`); !strings.Contains(got, "was going back to this server") {
		t.Error(got)
	}
	if got := text(t, st, `SELECT count(*) FROM meta WHERE key = ?`, statebackup.RestoredAtKey); got != "0" {
		t.Error("the mark is still there")
	}
}

// A held app that is stopped stays stopped; one that runs is not held any more.
func TestResyncAndARestoreHold(t *testing.T) {
	g := newRecRig(t, nil)
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1`)
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("a held app was started or removed: %+v", c)
	}
	if got := text(t, g.st, `SELECT restore_hold FROM services WHERE id = ?`, g.svc); got != "1" {
		t.Fatal("the hold ended for a stopped app")
	}
	g.ops.find(id).running = true
	g.resync(true)
	if got := text(t, g.st, `SELECT restore_hold FROM services WHERE id = ?`, g.svc); got != "0" {
		t.Fatal("the hold of a running app did not end")
	}
}

// The rule of a move is asked before a stopped app is started.
func TestResyncAsksMayRun(t *testing.T) {
	refuse := true
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) {
		c.Hooks = &DataHooks{MayRun: func(context.Context, jobs.RowQuerier, int64, int64) error {
			if refuse {
				return actions.Conflict("the app is being moved")
			}
			return nil
		}}
	})
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("%+v", c)
	}
	refuse = false
	g.resync(true)
	if c := g.ops.find(id); c == nil || !c.running {
		t.Fatal("not started")
	}
}

// A held app's scheduled job waits; a command a person runs does not.
func TestAScheduledJobOfARestoredApp(t *testing.T) {
	r := newCronRig(t)
	mustExec(t, r.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, r.svc)
	_, _, skip, err := r.c.spec(context.Background(), cronJob{service: r.svc, id: 1})
	if err != nil || skip != RestoreHeldMessage {
		t.Fatalf("%q %v", skip, err)
	}
	if _, _, skip, _ = r.c.spec(context.Background(), cronJob{service: r.svc, id: -1, byHand: true}); skip == RestoreHeldMessage {
		t.Fatal("a command run by hand was held")
	}
}

// What starts by itself is refused while held; what a person asks for is not. Confirming ends it.
func TestConfirmRestored(t *testing.T) {
	c := newCfgRig(t)
	mustExec(t, c.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, c.svc)
	var ue *actions.UserError
	if err := mayRunUnattended(context.Background(), c.st.R, nil, c.svc, 0); !errors.As(err, &ue) || ue.Msg != RestoreHeldMessage {
		t.Fatal(err)
	}
	if err := mayRun(context.Background(), c.st.R, nil, c.svc, 0, nil); err != nil {
		t.Fatal(err)
	}
	out, err := c.invoke(adminActor(), "services.get", m{"service": "p/web"})
	if err != nil || !out.(ServiceOut).RestoreHeld {
		t.Fatal(out, err)
	}
	if _, err := c.invoke(adminTok, "services.confirm_restored", m{"services": []string{"p/web"}}); err == nil {
		t.Fatal("a token confirmed")
	}
	if _, err := c.invoke(adminActor(), "services.confirm_restored", m{"services": []string{}}); err == nil {
		t.Fatal("an empty list was accepted")
	}
	out, err = c.invoke(adminActor(), "services.confirm_restored", m{"services": []string{"p/web", "p/web"}})
	if err != nil || strings.Join(out.(ConfirmRestoredOut).Confirmed, ",") != "p/web" {
		t.Fatal(out, err)
	}
	if got := text(t, c.st, `SELECT restore_hold FROM services WHERE id = ?`, c.svc); got != "0" {
		t.Fatal(got)
	}
}

// While an app is moved and kept, the version it ran is live for every clean-up, and the app is
// shown as moved.
func TestAMovedAppKeepsItsVersion(t *testing.T) {
	c := newCfgRig(t)
	ctx := context.Background()
	d := addDeploy(t, c.st, c.svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, c.st, `UPDATE deploys SET image_id = ?, committed_at = 'x' WHERE id = ?`, testImageID, d)
	// Many later deploys that came later: more than are kept by count.
	for n := 2; n < 2+2*KeepDeploys; n++ {
		addDeploy(t, c.st, c.svc, n, "failed", "")
	}
	mustExec(t, c.st, `UPDATE services SET keep_versions = 1, active_deploy_id = NULL WHERE id = ?`, c.svc)
	mustExec(t, c.st, `UPDATE deploys SET committed_at = 'x', status = 'succeeded' WHERE service_id = ? AND id <> ?`, c.svc, d)
	moveRow(t, c.st, c.svc, d, "switched")
	if _, err := PruneDeploys(ctx, c.st, c.svc); err != nil {
		t.Fatal(err)
	}
	if got := text(t, c.st, `SELECT count(*) FROM deploys WHERE id = ?`, d); got != "1" {
		t.Fatal("the version of the way back was pruned")
	}
	ks, err := keepSet(ctx, c.st.R)
	if err != nil || ks[testImageID] == nil || !ks[testImageID].Live {
		t.Fatal(ks[testImageID], err)
	}
	out, err := c.invoke(adminActor(), "services.get", m{"service": "p/web"})
	if err != nil || out.(ServiceOut).State != "moved" {
		t.Fatal(out, err)
	}
	// After the way back has ended it is an ordinary old version again.
	if err := c.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE app_moves SET state = 'done'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ks, err = keepSet(ctx, c.st.R); err != nil || ks[testImageID] != nil && ks[testImageID].Live {
		t.Fatal(ks[testImageID], err)
	}
}

// A move's job ends for both apps, each on its own server.
func TestMoveAppsOfJob(t *testing.T) {
	st := openStore(t)
	a, b := addService(t, st, "a"), addService(t, st, "b")
	moveRow(t, st, a, nil, "running")
	mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, payload_json, actor_kind, actor_id, actor_blob, enqueued_at, run_after, timeout_s, created_at)
		VALUES (7, 'data_deploy', 'service:1', 'queued', '{}', 'user', '1', '{}', 'x', 'x', 1, 'x')`)
	mustExec(t, st, `UPDATE app_moves SET to_service_id = ?, job_id = 7`, b)
	got, err := MoveAppsOfJob(context.Background(), st, 7)
	if err != nil || len(got) != 2 || got[0].Service != a || got[1].Service != b {
		t.Fatal(got, err)
	}
	if got, err = MoveAppsOfJob(context.Background(), st, 8); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

// A deploy of a move is refused while nothing can move, and a copy of its snapshot moves nothing.
func TestAMoveSnapshot(t *testing.T) {
	s := Snapshot{V: SnapshotVersion, Move: 3, Switch: &DataSwitch{}}
	if err := s.validateV2(); err == nil {
		t.Error("a move that also switches data was accepted")
	}
	if !(Snapshot{Move: 3}).hasV2Fields() {
		t.Error("a move is not a version 1 snapshot")
	}
}

// The same archive restored twice, one that was itself made after an earlier restore: the two
// do not give out the same ids, which name volumes on the servers.
func TestTheSameArchiveRestoredTwiceGivesOtherIDs(t *testing.T) {
	now := time.Now()
	const archived = 1 << 32 // far above the clock, as after an earlier restore
	next := func() int64 {
		st := openStore(t)
		addService(t, st, "a")
		mustExec(t, st, `UPDATE sqlite_sequence SET seq = ? WHERE name = 'services'`, int64(archived))
		mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
		if _, err := HoldRestored(context.Background(), st, now); err != nil {
			t.Fatal(err)
		}
		return addService(t, st, "b")
	}
	first, second := next(), next()
	if first == second || min(first, second) <= archived+1_000_000 || max(first, second) >= 1<<53 {
		t.Fatalf("%d and %d", first, second)
	}
}
