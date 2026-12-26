package deploy

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A refused push is recorded where a restore or a move is why, with the commit it named.
func TestNoteRefusedPush(t *testing.T) {
	c := newCfgRig(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 26, 14, 2, 0, 0, time.UTC)
	other := addService(t, c.st, "other")
	note := func(commit string) *RefusedPushOut {
		t.Helper()
		mustExec(t, c.st, `UPDATE services SET refused_push_at = NULL, refused_push_commit = NULL`)
		if err := NoteRefusedPush(ctx, c.st, "p/web", commit, at); err != nil {
			t.Fatal(err)
		}
		out, err := c.invoke(adminActor(), "services.get", m{"service": "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ServiceOut).RefusedPush
	}
	sha := strings.Repeat("a1", 20)
	if got := note(sha); got != nil {
		t.Fatalf("an app that may run: %+v", got)
	}
	mustExec(t, c.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, c.svc)
	if got := note(sha); got == nil || got.Commit != sha || got.Reason != "held" || !strings.HasPrefix(got.At, "2026-12-26T14:02:00") {
		t.Fatalf("held: %+v", got)
	}
	for _, bad := range []string{"", "main", "<script>alert(1)</script>", strings.Repeat("a", 65)} {
		if got := note(bad); got == nil || got.Commit != "" {
			t.Fatalf("commit %q: %+v", bad, got)
		}
	}
	mustExec(t, c.st, `UPDATE services SET restore_hold = 0`)
	moveRow(t, c.st, c.svc, nil, "preparing")
	for state, want := range map[string]bool{"preparing": true, "running": true, "returning": true, "switched": true, "done": false, "failed": false} {
		mustExec(t, c.st, `UPDATE app_moves SET state = ?`, state)
		if got := note(sha); (got != nil) != want || want && got.Reason != "moved" {
			t.Errorf("the old app of a %s move: %+v", state, got)
		}
	}
	for state, want := range map[string]bool{"running": true, "switched": false} {
		mustExec(t, c.st, `UPDATE app_moves SET state = ?, from_service_id = ?, to_service_id = ?`, state, other, c.svc)
		if got := note(sha); (got != nil) != want {
			t.Errorf("the new app of a %s move: %+v", state, got)
		}
	}
}

// A version that goes live ends the hold and the note of a refused push: an administrator's
// deploy by hand is how a held app is taken back.
func TestADeployByHandEndsTheHold(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1, refused_push_at = 'x', refused_push_commit = 'abcdef0' WHERE id = ?`, g.svc)
	d, job := g.deploy(g.svc)
	g.wait(job)
	if r := g.row(d); r.code != "" {
		t.Fatalf("%+v", r)
	}
	if got := text(t, g.st, `SELECT restore_hold || '/' || ifnull(refused_push_at, '-') || '/' || ifnull(refused_push_commit, '-') FROM services WHERE id = ?`, g.svc); got != "0/-/-" {
		t.Fatal(got)
	}
}

// The variables and files of the version that going back deploys outlive any number of later
// ones: without them Go back fails for good.
func TestTheKeptVersionsVariablesAndFilesStay(t *testing.T) {
	c := newCfgRig(t)
	ctx := context.Background()
	const many = 60
	ids := func(table string) (first, second, newest int64) {
		for v := 1; v <= many; v++ {
			q := `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, ?, x'00', '[]', 'user', '1', 'x')`
			if table == "service_file_versions" {
				q = `INSERT INTO service_file_versions(service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at) VALUES (?, ?, x'00', '[]', 'user', '1', 'x')`
			}
			mustExec(t, c.st, q, c.svc, v)
		}
		id := func(v int) (n int64) {
			if err := c.st.R.QueryRow(`SELECT id FROM `+table+` WHERE service_id = ? AND version = ?`, c.svc, v).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		return id(1), id(2), id(many)
	}
	env, envGone, envNow := ids("service_env_versions")
	file, fileGone, fileNow := ids("service_file_versions")
	kept := addDeployWithSnap(t, c.st, c.svc, 1, "succeeded", "10.250.0.2",
		`{"env_version_id":`+strconv.FormatInt(env, 10)+`,"file_version_id":`+strconv.FormatInt(file, 10)+`}`)
	moveRow(t, c.st, c.svc, kept, "switched")
	if err := c.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := pruneEnvVersions(ctx, tx, c.svc, envNow); err != nil {
			return err
		}
		return pruneFileVersions(ctx, tx, c.svc, fileNow)
	}); err != nil {
		t.Fatal(err)
	}
	for table, pair := range map[string][2]int64{"service_env_versions": {env, envGone}, "service_file_versions": {file, fileGone}} {
		if got := text(t, c.st, `SELECT (SELECT count(*) FROM `+table+` WHERE id = ?) || '/' || (SELECT count(*) FROM `+table+` WHERE id = ?)`, pair[0], pair[1]); got != "1/0" {
			t.Errorf("%s: kept/other = %s", table, got)
		}
	}
}

// A moved app offers no Rollback, on either list, and its kept version says what it is kept
// for, also once it is outside the app's window.
func TestAMovedAppOffersNoRollback(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 3; i++ {
		g.deployFor(1, i, i, himg(i), true, "succeeded")
	}
	g.listImages(himg(1), himg(2), himg(3))
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 1`)
	before, err := g.versions("shop/api")
	if err != nil || stateOf(t, before, himg(1)).Rollback != RollbackReady {
		t.Fatal(before, err)
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = NULL WHERE id = 1`)
	moveRow(t, g.st, 1, 1, "switched")
	v, err := g.versions("shop/api")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if x := stateOf(t, v, himg(i)); x.Rollback != "" {
			t.Errorf("version %d: rollback %q", i, x.Rollback)
		}
	}
	if x := stateOf(t, v, himg(1)); x.State != VersionForGoingBack || x.WhyNot != "Kept for going back" || x.Deletable {
		t.Errorf("the kept version: %+v", x)
	}
	list, err := callAs[DeploysListOut](g.svcRig, readTok, "deploys.list", m{"service": "shop/api"})
	if err != nil || len(list.Deploys) != 3 {
		t.Fatal(list, err)
	}
	for _, d := range list.Deploys {
		if d.Rollback != "" {
			t.Errorf("deploy #%d: rollback %q", d.Number, d.Rollback)
		}
	}
}

// A push by a git host's webhook does not build a held app.
func TestAWebhookPushIsRefusedWhileHeld(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("web", nil)
	live := addDeploy(t, b.st, 1, 1, "succeeded", nil)
	mustExec(t, b.st, `UPDATE services SET active_deploy_id = ?, restore_hold = 1 WHERE id = 1`, live)
	before := text(t, b.st, `SELECT count(*) FROM jobs`)
	_, err := b.reg.Invoke(context.Background(), actions.WebhookActor("hook:x", "p/web"), "builds.start", []byte(`{"service":"p/web"}`), actions.Options{})
	if err == nil || !strings.Contains(err.Error(), RestoreHeldMessage) {
		t.Fatal(err)
	}
	if got := text(t, b.st, `SELECT count(*) FROM jobs`); got != before {
		t.Fatal("a build was queued: " + got)
	}
}

// Confirming looks at the app again at once: the hold is what kept it from starting.
func TestConfirmingARestoredAppResyncsIt(t *testing.T) {
	var asked []int64
	g := newSvcRig(t, func(d *ServiceDeps) { d.ResyncApp = func(_ string, id int64) { asked = append(asked, id) } })
	id := addService(t, g.st, "web")
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, id)
	ref := text(t, g.st, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id)
	if _, err := callAs[ConfirmRestoredOut](g, adminActor(), "services.confirm_restored", m{"services": []string{ref}}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != id {
		t.Fatalf("resynced: %v", asked)
	}
}

// A redeploy or a rollback ends the hold but puts no pushed version live: the note stays.
func TestARedeployKeepsTheNoteOfARefusedPush(t *testing.T) {
	for _, kind := range []string{"redeploy", deployKindRollback} {
		t.Run(kind, func(t *testing.T) {
			g := newRRig(t)
			g.start(false)
			first, job := g.deploy(g.svc)
			g.wait(job)
			mustExec(t, g.st, `UPDATE services SET restore_hold = 1, refused_push_at = 'x', refused_push_commit = 'abcdef0', refused_push_reason = 'held' WHERE id = ?`, g.svc)
			s := baseSnap()
			raw, err := s.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			out, err := g.sched.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: g.svc, Kind: kind, SourceDeployID: first, Snapshot: raw,
				Settings: s.Settings(), Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite))})
			if err != nil {
				t.Fatal(err)
			}
			g.wait(out.JobID)
			if got := text(t, g.st, `SELECT restore_hold || '/' || ifnull(refused_push_commit, '-') || '/' || ifnull((SELECT status FROM deploys WHERE job_id = ?), '-') FROM services WHERE id = ?`, out.JobID, g.svc); got != "0/abcdef0/succeeded" {
				t.Fatal(got)
			}
		})
	}
}
