package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0074, D2: the rows of the table, each through its own way in. The reason of these locks
// is a marker: only a read of the service may hold it.
const marker = "MARKER-7c1d-no-deploys"

// lockByHand locks the service named as services.lock_deploys would.
func lockByHand(t *testing.T, st *store.Store, name string) {
	t.Helper()
	mustExec(t, st, `UPDATE services SET locked_at = '2026-12-23T10:00:00Z', lock_reason = ?, locked_by = '1', locked_by_admin = 0 WHERE name = ?`, marker, name)
}

// wantLockRefusal is a refusal by the lock that says nothing of why or who.
func wantLockRefusal(t *testing.T, err error) {
	t.Helper()
	var le *jobs.LockedError
	var ue *actions.UserError
	if !errors.As(err, &le) || !errors.As(err, &ue) {
		t.Fatalf("not refused by the lock: %v", err)
	}
	if strings.Contains(err.Error()+ue.Msg, marker) {
		t.Errorf("the reason is in the error: %q", err.Error())
	}
}

// noMarker fails when any column of any row of the tables holds the reason.
func noMarker(t *testing.T, st *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		rows, err := st.R.Query(`SELECT * FROM ` + table)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			values, into := make([]any, len(cols)), make([]any, len(cols))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			for i, v := range values {
				text := fmt.Sprintf("%s", v)
				if strings.Contains(text, marker) {
					t.Errorf("%s.%s holds the reason: %s", table, cols[i], text)
				}
			}
		}
		rows.Close()
	}
}

func TestALockedServiceRunsButGetsNoNewVersion(t *testing.T) {
	g := newRRig(t)
	g.routes.px = rulesProxy{g.px}
	g.start(false)
	g.services()
	first := g.liveVia()
	g.liveVia()
	mustExec(t, g.st, `INSERT OR IGNORE INTO users(id, username, created_at) VALUES (1, 'anna', 1), (2, 'omar', 1)`)
	lockByHand(t, g.st, "web")

	// Deploy and redeploy, by a person, a token and an administrator's token.
	for _, a := range []actions.Actor{stopAdmin, stopMember, rigWrite, adminTok} {
		for _, action := range []string{"services.deploy", "services.redeploy"} {
			_, err := g.invoke(a, action, m{"service": "p/web"})
			wantLockRefusal(t, err)
		}
	}
	// Restart, Stop and Start work, and the lock stays.
	out, err := g.invoke(stopMember, "services.restart", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	g.wait(out.(RestartOut).Job)
	for _, action := range []string{"services.stop", "services.start"} {
		if _, err := g.power(stopMember, action); err != nil {
			t.Fatal(action, err)
		}
	}
	if g.stateOf() != ServiceRunning {
		t.Error("state", g.stateOf())
	}
	// A rollback is an administrator's: a signed-in one, or a token with admin scope.
	var number int
	if err := g.st.R.QueryRow(`SELECT number FROM deploys WHERE id = ?`, first).Scan(&number); err != nil {
		t.Fatal(err)
	}
	for _, a := range []actions.Actor{stopMember, rigWrite} {
		_, err := g.invoke(a, "services.rollback", m{"service": "p/web", "to": number})
		var le *jobs.LockedError
		if !errors.As(err, &le) || !le.Rollback || err.Error() != jobs.LockedRollbackMessage {
			t.Errorf("a rollback went in: %v", err)
		}
	}
	back := g.deployOut(g.invoke(stopAdmin, "services.rollback", m{"service": "p/web", "to": number}))
	if s := g.wait(back.Job); s != jobs.StateSucceeded {
		t.Fatal("the rollback is", s)
	}
	if err := g.st.R.QueryRow(`SELECT locked_at IS NOT NULL FROM services WHERE id = ?`, g.svc).Scan(new(bool)); err != nil {
		t.Fatal(err)
	}
	if g.lockOf() == nil {
		t.Error("the rollback lifted the lock")
	}
	noMarker(t, g.st, "jobs", "deploys", "builds")

	// Its containers are gone: Start would have to deploy.
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	var gone []string
	g.ops.mu.Lock()
	for id := range g.ops.cs {
		gone = append(gone, id)
	}
	clear(g.ops.cs)
	g.ops.mu.Unlock()
	for _, id := range gone {
		g.routes.Untrack(id)
	}
	_, err = g.invoke(stopAdmin, "services.start", m{"service": "p/web"})
	wantRefused(t, err, startNeedsUnlock)
}

// D7 and D8: the newest refused push is noted as a lock's, unless the app is held or stopped.
func TestAPushToALockedServiceIsNoted(t *testing.T) {
	g := lockRig(t)
	commit := strings.Repeat("a", 40)
	note := func() *RefusedPushOut {
		t.Helper()
		if err := NoteRefusedPush(context.Background(), g.st, "p/web", commit, time.Now()); err != nil {
			t.Fatal(err)
		}
		out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ServiceOut).RefusedPush
	}
	lockByHand(t, g.st, "web")
	if p := note(); p == nil || p.Reason != RefusedLocked || p.Commit != commit {
		t.Fatalf("%+v", p)
	}
	// Lifting queues nothing, and the note stays until a new version is live.
	jobsBefore := 0
	_ = g.st.R.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&jobsBefore)
	if err := g.unlock(stopAdmin); err != nil {
		t.Fatal(err)
	}
	var after, noted int
	if err := g.st.R.QueryRow(`SELECT (SELECT COUNT(*) FROM jobs), (SELECT COUNT(*) FROM services WHERE refused_push_locked = 1)`).Scan(&after, &noted); err != nil || after != jobsBefore || noted != 1 {
		t.Error(jobsBefore, after, noted, err)
	}
	lockByHand(t, g.st, "web")
	mustExec(t, g.st, `UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE id = ?`, g.svc)
	if p := note(); p.Reason != RefusedStopped {
		t.Errorf("stopped and locked: %+v", p)
	}
	mustExec(t, g.st, `UPDATE services SET restore_hold = 1 WHERE id = ?`, g.svc)
	if p := note(); p.Reason != "held" {
		t.Errorf("held: %+v", p)
	}
}

// A deploy that already ran when the service was locked goes live and leaves the note of a
// push that the lock refused meanwhile. With the lock lifted before it goes live, the note goes.
func TestARunningDeployKeepsTheNoteOfAPushTheLockRefused(t *testing.T) {
	for name, c := range map[string]struct {
		lift bool
		want string
	}{
		"still locked": {false, "abcdef0/1"},
		"lock lifted":  {true, "-/0"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			g.start(false)
			g.liveVia()
			g.runner.trace = func(ev string) {
				if ev != "commit:begin" {
					return
				}
				lockByHand(t, g.st, "web")
				if err := NoteRefusedPush(context.Background(), g.st, "p/web", "abcdef0", time.Now()); err != nil {
					t.Error(err)
				}
				if c.lift {
					mustExec(t, g.st, `UPDATE services SET locked_at = NULL, lock_reason = NULL, locked_by = NULL, locked_by_admin = 0 WHERE id = ?`, g.svc)
				}
			}
			d := g.liveVia()
			got := text(t, g.st, `SELECT ifnull(refused_push_commit, '-') || '/' || refused_push_locked FROM services WHERE id = ? AND active_deploy_id = ?`, g.svc, d)
			if got != c.want {
				t.Errorf("the note is %q, want %q", got, c.want)
			}
		})
	}
}

// A push whose build ran when the service was locked is noted too: not an older one, and not
// over the note of a push that came after it.
func TestABuildThatALockStoppedIsNoted(t *testing.T) {
	old, mine, newer := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	for name, c := range map[string]struct {
		hook, later bool
		want        string
	}{
		"a push":                    {hook: true, want: mine},
		"with a newer push refused": {hook: true, later: true, want: newer},
		"a person":                  {want: old},
	} {
		t.Run(name, func(t *testing.T) {
			g := newBuildRig(t)
			g.createGit("web", m{"git": m{"repo_url": statusRepo, "branch": "main"}})
			var actor actions.Actor = seedSession(t, g.svcRig, "sess-note")
			if c.hook {
				actor = webhookActorOf("web")
			}
			q, err := callAs[BuildStartOut](g.svcRig, actor, "builds.start", m{"service": "p/web", "commit": mine})
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, g.st, `UPDATE services SET refused_push_at = '2020-01-01T00:00:00Z', refused_push_commit = ?, refused_push_locked = 1 WHERE name = 'web'`, old)
			mustExec(t, g.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, q.Job)
			g.fb.during = func() {
				lockByHand(t, g.st, "web")
				if c.later {
					if err := NoteRefusedPush(context.Background(), g.st, "p/web", newer, time.Now().Add(time.Second)); err != nil {
						t.Error(err)
					}
				}
			}
			_ = g.runJob(q.Job)
			if got := text(t, g.st, `SELECT refused_push_commit || '/' || refused_push_locked FROM services WHERE name = 'web'`); got != c.want+"/1" {
				t.Errorf("the note is %q, want %q", got, c.want)
			}
		})
	}
}

// A webhook's build and a CI job's deploy are refused with the fixed words.
func TestAHookGetsTheFixedWordsOnly(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	lockByHand(t, g.st, "web")
	_, err := callAs[BuildStartOut](g.svcRig, actions.WebhookActor("hook:1", "p/web"), "builds.start", m{"service": "p/web"})
	wantLockRefusal(t, err)
	noMarker(t, g.st, "jobs", "builds", "audit_log")
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM builds`).Scan(&n); err != nil || n != 0 {
		t.Error("a build was queued", n, err)
	}
}

// A build that runs while the lock is set goes on; its deploy is refused, and neither the
// build, the job nor the commit status says why or who.
func TestABuildThatRunsIsNotDeployedAfterALock(t *testing.T) {
	g, statuses := statusRig(t)
	if _, err := setSource(g, m{"status_provider": "gitea", "status_credential": "write"}); err != nil {
		t.Fatal(err)
	}
	sess := seedSession(t, g.svcRig, "sess-lock")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": strings.Repeat("c", 40)})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, q.Job)
	g.fb.during = func() { lockByHand(t, g.st, "web") }
	runErr := g.runJob(q.Job)
	var deploys int
	var reason string
	if err := g.st.R.QueryRow(`SELECT (SELECT COUNT(*) FROM deploys), COALESCE(reason, '') FROM builds`).Scan(&deploys, &reason); err != nil {
		t.Fatal(err)
	}
	if deploys != 0 || reason != "the image was built but its deploy could not be queued: the service is locked" {
		t.Fatalf("%d deploys, %q", deploys, reason)
	}
	if runErr == nil || strings.Contains(runErr.Error(), marker) {
		t.Errorf("job error: %v", runErr)
	}
	sent := statuses.waitEnd(t)
	if last := sent[len(sent)-1]; !strings.Contains(last.Description, jobs.LockedMessage) {
		t.Errorf("the last status: %q", last.Description)
	}
	for _, s := range sent {
		if strings.Contains(s.Description, marker) || strings.Contains(s.Description, "anna") {
			t.Errorf("commit status: %+v", s)
		}
	}
	noMarker(t, g.st, "jobs", "builds")
}

// An upload is refused before the folder is received, and again when it is queued.
func TestAnUploadToALockedServiceIsRefused(t *testing.T) {
	u := newUploadRig(t)
	id, sum := u.send(adminTok, "p/web")
	lockByHand(t, u.st, "web")
	_, err := callAs[UploadBeginOut](u.svcRig, adminTok, "builds.upload_begin", m{"service": "p/web", "bytes": 10, "unpacked_bytes": 10})
	wantLockRefusal(t, err)
	_, err = callAs[BuildStartOut](u.svcRig, adminTok, "builds.start_upload", m{"service": "p/web", "upload": id, "sha256": sum})
	wantLockRefusal(t, err)
	if u.builds() != 0 {
		t.Error("a build was queued")
	}
}

// An automatic update is skipped before its backup, the policy stays on and nothing is counted
// as a failure.
func TestAutoUpdateSkipsALockedService(t *testing.T) {
	r := newAURun(t)
	mustExec(t, r.st, `UPDATE services SET locked_at = '2026-12-23T10:00:00Z', lock_reason = ? WHERE id = 1`, marker)
	out := r.run()
	if len(out.Services) != 1 || !strings.Contains(out.Services[0].Detail, jobs.LockedMessage) || len(r.loudNotices()) != 0 || len(r.backups.services) != 0 {
		t.Fatalf("%+v, notices %+v, backups %v", out.Services, r.notices, r.backups.services)
	}
	if p := r.last(); p == nil || !p.Enabled || p.Paused() || p.Running() {
		t.Errorf("policy: %+v", p)
	}
	noMarker(t, r.st, "jobs", "deploys", "auto_update_policies", "alerts")
	for _, n := range r.notices {
		if strings.Contains(n.Detail, marker) {
			t.Errorf("notice: %+v", n)
		}
	}
	// Locked between that look and the queueing: the transaction skips too.
	var ref string
	if err := r.st.R.QueryRow(`SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = 1`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	if _, err := r.hk.queueAutoUpdateDeploy(context.Background(), r.last(), auService{id: 1, ref: ref}); !errors.Is(err, errAutoUpdateSkip) || !strings.Contains(err.Error(), jobs.LockedMessage) {
		t.Errorf("%v", err)
	}
}

// Promote to a locked service is refused; from one it only reads.
func TestPromoteAndALock(t *testing.T) {
	c := newCfgRig(t)
	c.second("nginx:2")
	mustExec(t, c.st, `UPDATE services SET image_ref = 'nginx:1' WHERE id = ?`, c.svc)
	lockByHand(t, c.st, "web")
	_, err := c.promote(rigWrite, nil)
	wantLockRefusal(t, err)
	mustExec(t, c.st, `UPDATE services SET locked_at = NULL`)
	mustExec(t, c.st, `UPDATE services SET locked_at = 'x', lock_reason = 'r' WHERE name = 'staging'`)
	if _, err := c.promote(rigWrite, nil); err != nil {
		t.Error("from a locked service:", err)
	}
}

// A move and a Go back after one deploy, so both are refused; each asks the other app.
func TestALockedAppIsNotMoved(t *testing.T) {
	g := newMoveRig(t)
	read := g.planned("moves.plan", `{"service":"p/web","server":"web2"}`)
	lockByHand(t, g.st, "web")
	_, err := g.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(read), actions.Options{Confirm: "p/web"})
	wantLockRefusal(t, err)
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
		t.Error("a move was recorded", n, err)
	}
}

func TestAMovedAppThatIsLockedDoesNotGoBack(t *testing.T) {
	g := newMoveRig(t)
	newID := g.switched(t)
	mustExec(t, g.st, `UPDATE servers SET cert_serial = '09'`)
	mustExec(t, g.st, `UPDATE services SET locked_at = 'x', lock_reason = ? WHERE id = ?`, marker, newID)
	_, err := g.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	wantLockRefusal(t, err)
}
