package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The rig of a move of a built app: p/web on this server, live with an image ServerDock
// built from a recorded commit, with the volume "data", and the enrolled server web2.
type builtRig struct {
	*buildRig
	old int64
}

func (m *builtRig) planned(plan, in string) string { return plannedOn(m.t, m.reg, plan, in) }

const builtCommit = "cccccccccccccccccccccccccccccccccccccccc"

func newBuiltRig(t *testing.T, set ...func(map[string]agent.Handler)) *builtRig {
	t.Helper()
	h := &DataHooks{}
	WireMoves(h)
	h.Copies = true
	h.MoveRoom = func(context.Context, int64, string, string) MoveRoom {
		return MoveRoom{Sizes: map[string]int64{"data": 100}, Free: 100 << 30, Total: 200 << 30}
	}
	h.MoveTransfer = func(context.Context, DataDeploy) (func(), error) { return func() {}, nil }
	b := newBuildRig(t, func(d *ServiceDeps) { d.Hooks, d.Gate = h, gateFunc(func() error { return nil }) })
	b.e.Servers = newSendTarget(t, t.TempDir(), set...)
	b.createGit("web", nil)
	m := &builtRig{buildRig: b}
	if err := b.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&m.old); err != nil {
		t.Fatal(err)
	}
	mustExec(t, b.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, instance_id, created_at, updated_at)
		VALUES ('web2', 'enrolled', '02', '02', 'x', 'x', 'bbbbbbbbbbbbbbbb', 'x', 'x')`)
	mustExec(t, b.st, `DELETE FROM jobs`)
	mustExec(t, b.st, `DELETE FROM builds`)
	mustExec(t, b.st, `INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, actor_kind, actor_id, created_at, image_tag, source_repo, source_dockerfile, source_dir)
		SELECT service_id, 1, 'succeeded', 'user', 'main', ?, 'user', '1', 'x', ?, repo_url, dockerfile, context_dir FROM git_sources WHERE service_id = ?`, builtCommit, build.ImageTag(m.old, 1), m.old)
	mustExec(t, b.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, m.old)
	m.redeployed(t)
	return m
}

// redeployed makes the live version the one built from builtCommit with the saved settings.
func (m *builtRig) redeployed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	r, err := d.loadID(ctx, m.old)
	if err != nil {
		t.Fatal(err)
	}
	f, err := loadFrozen(ctx, m.st.R, m.old)
	if err != nil {
		t.Fatal(err)
	}
	snap := d.snapshotOf(r, build.ImageTag(m.old, 1), f)
	snap.ImageID, snap.Commit = "sha256:"+strings.Repeat("a", 64), builtCommit
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, m.old)
	mustExec(t, m.st, `DELETE FROM deploys WHERE service_id = ?`, m.old)
	live := addDeployWithSnap(t, m.st, m.old, 1, "succeeded", nil, string(raw))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, live, m.old)
}

func (m *builtRig) plan(t *testing.T) MovePlanOut {
	t.Helper()
	return must[MovePlanOut](m.svcRig, "moves.plan", MoveIn{Service: "p/web", Server: "web2"})
}

// move is moves.move; it answers the move's build job.
func (m *builtRig) move(t *testing.T) (MoveOut, int64) {
	t.Helper()
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	return out, newID
}

func (m *builtRig) moveState(t *testing.T) (state, reason string) {
	t.Helper()
	if err := m.st.R.QueryRow(`SELECT state, ifnull(reason, '') FROM app_moves`).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	return state, reason
}

// The new app is built from the recorded commit while the old one runs, and the end of the
// build queues the move's deploy while the build still holds the new app's lock.
func TestMoveOfABuiltApp(t *testing.T) {
	m := newBuiltRig(t)
	ctx := context.Background()
	if p := m.plan(t); !p.Ready || !strings.Contains(p.Image, "new build of commit ccccccc") || !strings.HasPrefix(p.Outage, "First web2 gets a new build") {
		t.Fatalf("%+v", p)
	}
	out, newID := m.move(t)
	if out.Build != 1 || out.Deploy != 0 {
		t.Fatalf("%+v", out)
	}
	var kind, commit, payload string
	var filling int
	if err := m.st.R.QueryRow(`SELECT j.kind, b.commit_sha, j.payload_json, (SELECT count(*) FROM spare_volumes) FROM app_moves a
		JOIN jobs j ON j.id = a.job_id AND j.lock_key = 'service:' || a.to_service_id JOIN builds b ON b.job_id = j.id`).Scan(&kind, &commit, &payload, &filling); err != nil {
		t.Fatal(err)
	}
	// The new volume is recorded with the deploy, whose job will make it.
	if kind != jobs.KindBuild || commit != builtCommit || !strings.Contains(payload, `"next":{"kind":"app_move"`) || filling != 0 {
		t.Fatal(kind, commit, payload, filling)
	}
	if err := mayRunMove(ctx, m.st.R, newID, out.Job); err != nil {
		t.Fatal("the move's own build", err)
	}

	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	if err := m.runJob(out.Job); err != nil {
		t.Fatal(err)
	}
	var job int64
	var raw, status, confirm string
	var deploys, built int
	if err := m.st.R.QueryRow(`SELECT j.id, d.snapshot_json, j.confirm, (SELECT count(*) FROM deploys WHERE service_id = ?1),
			(SELECT count(*) FROM builds WHERE service_id = ?1 AND status = 'succeeded' AND deploy_id = d.id), (SELECT count(*) FROM spare_volumes WHERE job_id = j.id AND state = 'filling')
		FROM app_moves a JOIN jobs j ON j.id = a.job_id JOIN deploys d ON d.id = a.deploy_id AND d.job_id = j.id
		WHERE j.kind = 'data_deploy' AND j.state = 'queued' AND j.lock_key = 'service:' || ?1`, newID).Scan(&job, &raw, &confirm, &deploys, &built, &filling); err != nil {
		t.Fatal("the deploy of the build", err)
	}
	snap, err := ParseSnapshot(raw)
	if err != nil || snap.Move != out.Move || snap.ImageRef != build.ImageTag(newID, 1) || snap.ImageID == "" || snap.Commit != builtCommit || len(snap.Mounts) != 1 ||
		deploys != 1 || built != 1 || filling != 1 || confirm != "p/web" {
		t.Fatal(err, raw, deploys, built, filling, confirm)
	}
	// The end of the build's job fails nothing: the move goes on with the deploy.
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, out.Job)
	if err := SettleMoves(ctx, m.st, m.e.Jobs.(MoveDeleter), out.Job, m.e.now()); err != nil {
		t.Fatal(err)
	}
	if status, _ = m.moveState(t); status != "preparing" || mayRunMove(ctx, m.st.R, m.old, 0) != nil || mayRunMove(ctx, m.st.R, newID, job) != nil {
		t.Fatal(status)
	}
}

// A build that fails or is cancelled ends the move: the new app is deleted and the old one,
// which was never stopped, stays as it is.
func TestMoveOfABuiltAppThatIsNotBuilt(t *testing.T) {
	for name, c := range map[string]struct {
		end  func(t *testing.T, m *builtRig, out MoveOut)
		want string
	}{
		"failed": {func(t *testing.T, m *builtRig, out MoveOut) {
			m.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "not our ref"}
			_ = m.runJob(out.Job)
			mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
			if err := SettleMoves(context.Background(), m.st, m.e.Jobs.(MoveDeleter), out.Job, m.e.now()); err != nil {
				t.Fatal(err)
			}
		}, "recorded commit cccccccccccc"},
		"cancelled while queued": {func(t *testing.T, m *builtRig, _ MoveOut) {
			raw, err := json.Marshal(BuildRefIn{Service: "p-2/web", Number: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.reg.Invoke(context.Background(), adminActor(), "builds.cancel", raw, actions.Options{}); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := newBuiltRig(t)
			out, newID := m.move(t)
			c.end(t, m, out)
			var deletes, data int
			if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = 'service:' || ?), (SELECT count(*) FROM jobs WHERE kind = ?)`,
				jobs.KindServiceDelete, newID, jobs.KindDataDeploy).Scan(&deletes, &data); err != nil {
				t.Fatal(err)
			}
			if state, reason := m.moveState(t); state != "failed" || !strings.Contains(reason, c.want) || deletes != 1 || data != 0 {
				t.Fatal(state, reason, deletes, data)
			}
			if err := mayRunMove(context.Background(), m.st.R, m.old, 0); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// What cannot be built again for the target is said by the plan, before anything is made.
func TestMovePlanOfABuiltAppRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		sql  string
		ops  []func(map[string]agent.Handler)
		want string
	}{
		"uploaded or promoted": {sql: `UPDATE builds SET source = 'upload'`, want: "uploaded or promoted"},
		"no git source":        {sql: `DELETE FROM git_sources`, want: "no commit that can be built again"},
		"commit never built":   {sql: `DELETE FROM builds`, want: "no commit that can be built again"},
		"another processor": {want: "needs an riscv64 build", ops: []func(map[string]agent.Handler){func(ops map[string]agent.Handler) {
			info := ops[agent.OpServerInfo]
			ops[agent.OpServerInfo] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				v, err := info(ctx, raw, out)
				if r, ok := v.(agent.ServerInfoResult); ok {
					r.Arch = "riscv64"
					return r, err
				}
				return v, err
			}
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newBuiltRig(t, c.ops...)
			if c.sql != "" {
				mustExec(t, m.st, c.sql)
			}
			p := m.plan(t)
			if p.Ready || !strings.Contains(strings.Join(p.Blocks, "; "), c.want) {
				t.Fatalf("%q", p.Blocks)
			}
			if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"}); err == nil {
				t.Error("moved all the same")
			}
			var n int
			if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
				t.Error(n, err)
			}
		})
	}
}

// moves.cancel while the build waits or runs ends the move, and a build that still ends well
// after a cancel queues no deploy.
func TestCancelOfAMoveThatBuilds(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "running"}[running], func(t *testing.T) {
			m := newBuiltRig(t)
			out, _ := m.move(t)
			if running {
				mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			}
			res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.cancel", []byte(`{"move":1}`), actions.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{false: "cancelled", true: "cancelling"}[running]; res.Out.(MoveCancelOut).Status != want {
				t.Fatalf("%+v", res.Out)
			}
			if running {
				// The builder did not notice in time.
				_ = m.runJob(out.Job)
				mustExec(t, m.st, `UPDATE jobs SET state = 'cancelled' WHERE id = ?`, out.Job)
				if err := SettleMoves(context.Background(), m.st, m.e.Jobs.(MoveDeleter), out.Job, m.e.now()); err != nil {
					t.Fatal(err)
				}
			}
			var data int
			if err := m.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = ?`, jobs.KindDataDeploy).Scan(&data); err != nil {
				t.Fatal(err)
			}
			if state, _ := m.moveState(t); state != "failed" || data != 0 {
				t.Fatal(state, data)
			}
		})
	}
}

// A server that is not the machine that was confirmed gets no build, no variables and no
// image: asked before the build starts, and again before its deploy is queued.
func TestMoveBuildAsksWhichMachines(t *testing.T) {
	const enrolledAgain = `UPDATE servers SET cert_serial = '03' WHERE name = 'web2'`
	for name, during := range map[string]bool{"before the build": false, "during the build": true} {
		t.Run(name, func(t *testing.T) {
			m := newBuiltRig(t)
			out, _ := m.move(t)
			m.fb.send = true
			builds := 0
			if during {
				m.fb.during = func() { mustExec(t, m.st, enrolledAgain) }
				builds = 1
			} else {
				mustExec(t, m.st, enrolledAgain)
			}
			mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			_ = m.runJob(out.Job)
			var data int
			var reason string
			if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM jobs WHERE kind = ?), ifnull(reason, '') FROM builds WHERE job_id = ?`, jobs.KindDataDeploy, out.Job).Scan(&data, &reason); err != nil {
				t.Fatal(err)
			}
			sent := m.e.Servers.(*sendTarget).d.named()
			if data != 0 || len(m.fb.reqs) != builds || !strings.Contains(reason, "not the machine") || len(sent) != 0 {
				t.Fatal(data, len(m.fb.reqs), reason, sent)
			}
		})
	}
}

// A sign-out during the build does not stop the move: the deploy is queued for the same
// person without the session, after the person was checked again against the build's time.
// What makes the check refuse stops it.
func TestMoveBuildOutlivesASignOut(t *testing.T) {
	for name, refused := range map[string]error{"signed out": nil, "password changed": &actions.DeniedError{Reason: "the password changed"}} {
		t.Run(name, func(t *testing.T) {
			m := newBuiltRig(t)
			m.fb.send = true
			sess := seedSession(t, m.svcRig, "sess-m")
			res, err := m.reg.Invoke(context.Background(), sess, "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"})
			if err != nil {
				t.Fatal(err)
			}
			out := res.Out.(MoveOut)
			check := m.e.Refresh.(*fakeRefresh)
			m.fb.during = func() {
				mustExec(t, m.st, `DELETE FROM sessions WHERE public_id = 'sess-m'`)
				check.mu.Lock()
				defer check.mu.Unlock()
				check.err, check.errFrom = refused, len(check.calls)+1
			}
			mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			if err := m.runJob(out.Job); (err != nil) != (refused != nil) {
				t.Fatal(err)
			}
			var data, sessions int
			if err := m.st.R.QueryRow(`SELECT count(*), count(actor_session) FROM jobs WHERE kind = ?`, jobs.KindDataDeploy).Scan(&data, &sessions); err != nil {
				t.Fatal(err)
			}
			want := 1
			if refused != nil {
				want = 0
			}
			of, err := jobs.NewStore(m.st, nil).Get(context.Background(), out.Job)
			if err != nil {
				t.Fatal(err)
			}
			if data != want || sessions != 0 || len(check.calls) < 2 || !check.calls[len(check.calls)-1].Equal(of.EnqueuedAt) {
				t.Fatal(data, sessions, check.calls, of.EnqueuedAt)
			}
		})
	}
}

// The new build uses the source the app has now: where that is not the one the running
// version was built from, the plan names the difference and asks for a tick.
func TestMoveNamesAChangedSource(t *testing.T) {
	m := newBuiltRig(t)
	if p := m.plan(t); len(p.Ticks) != 0 {
		t.Fatalf("%+v", p.Ticks)
	}
	mustExec(t, m.st, `UPDATE git_sources SET dockerfile = 'Dockerfile.dev', repo_url = 'https://github.com/other/thing.git'`)
	p := m.plan(t)
	if len(p.Ticks) != 1 || p.Ticks[0].Key != tickSource || !strings.Contains(p.Ticks[0].Text, "other/thing") || !strings.Contains(p.Ticks[0].Text, "Dockerfile.dev") || strings.Contains(p.Ticks[0].Text, "folder") {
		t.Fatalf("%+v", p.Ticks)
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"}); err == nil || !strings.Contains(err.Error(), tickSource) {
		t.Fatal("moved without the tick", err)
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","accept":["source_changed"]}`)), actions.Options{Confirm: "p/web"}); err != nil {
		t.Fatal(err)
	}
}

// No command before or after a deploy runs in a built move either, also not one that the
// repository's serverdock.toml sets.
func TestBuiltMoveRunsNoCommands(t *testing.T) {
	m := newBuiltRig(t)
	mustExec(t, m.st, `UPDATE services SET before_deploy_json = '{"command":["migrate"],"timeout_s":60}' WHERE id = ?`, m.old)
	out, _ := m.move(t)
	m.fb.file = []byte("version = 1\n[app]\ncommand = [\"serve-the-file\"]\n[deploy]\nbefore = { command = [\"seed\"] }\nafter = { command = [\"ping\"] }\n")
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	if err := m.runJob(out.Job); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := m.st.R.QueryRow(`SELECT d.snapshot_json FROM app_moves a JOIN deploys d ON d.id = a.deploy_id`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	snap, err := ParseSnapshot(raw)
	// The rest of the file is applied.
	if err == nil && (len(snap.Command) != 1 || snap.Command[0] != "serve-the-file") {
		t.Fatal(snap.Command)
	}
	if err != nil || snap.Before != nil || snap.After != nil {
		t.Fatal(err, snap.Before, snap.After)
	}
}

// Cancelling a move is an administrator's, also through the new app's build; a refusal at the
// build's end says why; and moves.get names the move's build, not the app's newest.
func TestBuiltMoveCancelAndReasons(t *testing.T) {
	ctx := context.Background()
	m := newBuiltRig(t)
	out, newID := m.move(t)
	for _, who := range []actions.Actor{
		actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		actions.TokenActor("3", actions.RoleAdmin, actions.ScopeWrite),
	} {
		if _, err := m.reg.Invoke(ctx, who, "builds.cancel", []byte(`{"service":"p-2/web","number":1}`), actions.Options{}); err == nil || !strings.Contains(err.Error(), "administrator") {
			t.Fatal("cancelled by", who.Kind(), err)
		}
	}
	mustExec(t, m.st, `INSERT INTO builds(service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) VALUES (`+strconv.FormatInt(newID, 10)+`, 7, 'failed', 'user', 'main', 'user', '1', 'x')`)
	seen, err := m.reg.Invoke(ctx, adminActor(), "moves.get", []byte(`{"move":1}`), actions.Options{})
	if err != nil || int64(seen.Out.(MoveGetOut).Build) != int64(out.Build) {
		t.Fatal(err, seen.Out)
	}
	m.fb.during = func() { mustExec(t, m.st, `UPDATE servers SET cert_serial = '03' WHERE name = 'web2'`) }
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	_ = m.runJob(out.Job)
	var reason string
	if err := m.st.R.QueryRow(`SELECT ifnull(reason, '') FROM builds WHERE job_id = ?`, out.Job).Scan(&reason); err != nil || !strings.Contains(reason, "not the machine") {
		t.Fatal(err, reason)
	}
}

// A built move whose build fails or is cancelled made no volume, so its clean-up removes none:
// one under the new app's name is somebody's data.
func TestFailedBuiltMoveDeletesNoVolume(t *testing.T) {
	m := newBuiltRig(t)
	_, newID := m.move(t)
	made, left, err := madeByMove(context.Background(), m.st.R, newID)
	if err != nil || left || made != nil {
		t.Fatal("an open move", made, left, err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
	if made, left, err = madeByMove(context.Background(), m.st.R, newID); err != nil || !left || len(made) != 0 {
		t.Fatal(made, left, err)
	}
}

// The job of a built move asks the refusals again without what only making the new app
// needed: it is not refused for want of a builder.
func TestBuiltMoveIsNotRefusedWhenItRuns(t *testing.T) {
	m := newBuiltRig(t)
	out, _ := m.move(t)
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	if err := m.runJob(out.Job); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, out.Job)
	r := &Runner{cfg: RunnerConfig{DB: m.st}}
	if err := r.moveRuns(context.Background(), openMove{id: out.Move}); err != nil {
		t.Fatal(err)
	}
}

// demotes refreshes as the other does, until from calls on: then the person is a member.
type demotes struct {
	*fakeRefresh
	on *bool
}

func (d demotes) RefreshJobActor(ctx context.Context, a actions.Actor, enq time.Time) (actions.Actor, error) {
	a, err := d.fakeRefresh.RefreshJobActor(ctx, a, enq)
	if err != nil || !*d.on {
		return a, err
	}
	return actions.UserSessionActor(a.ID(), a.SessionID(), actions.RoleMember, a.Scope(), a.TwoFactorUntil()), nil
}

// Someone who is not an administrator any more when the build ends queues no deploy, and the
// build says why.
func TestMoveBuildStopsForADemotedPerson(t *testing.T) {
	m := newBuiltRig(t)
	out, _ := m.move(t)
	on := false
	m.e.Refresh = demotes{m.e.Refresh.(*fakeRefresh), &on}
	m.fb.during = func() { on = true }
	mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
	_ = m.runJob(out.Job)
	var data int
	var reason string
	if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM jobs WHERE kind = ?), ifnull(reason, '') FROM builds WHERE job_id = ?`, jobs.KindDataDeploy, out.Job).Scan(&data, &reason); err != nil {
		t.Fatal(err)
	}
	if data != 0 || !strings.Contains(reason, "not an administrator") {
		t.Fatal(data, reason)
	}
}

// A copy of an app whose serverdock.toml sets the port, the health check and the replicas
// runs with what the file says, not with the saved settings: from its new build, and, when
// the image goes as it is, from a copy of the live version's file.
func TestCopyOfAnAppWithAConfigFile(t *testing.T) {
	const file = "version = 1\n[app]\nport = 9999\nreplicas = 2\n[health]\npath = \"/up\"\n"
	in := CopyIn{Service: "p/web", Server: "web2", Accept: []string{tickTwice}}
	check := func(t *testing.T, st *store.Store, move int64) {
		t.Helper()
		var raw string
		var own bool
		if err := st.R.QueryRow(`SELECT d.snapshot_json, EXISTS (SELECT 1 FROM service_config_files c WHERE c.service_id = a.to_service_id
				AND c.id = json_extract(d.snapshot_json, '$.config_file_id'))
			FROM app_moves a JOIN deploys d ON d.id = a.deploy_id WHERE a.id = ?`, move).Scan(&raw, &own); err != nil {
			t.Fatal(err)
		}
		snap, err := ParseSnapshot(raw)
		if err != nil || snap.ContainerPort != 9999 || snap.Replicas != 2 || snap.Health.Path != "/up" || !own {
			t.Fatal(err, own, raw)
		}
	}
	t.Run("built", func(t *testing.T) {
		m := newBuiltRig(t)
		mustExec(t, m.st, `DELETE FROM service_volumes`)
		// The file only lowers a count: the saved one is the ceiling.
		mustExec(t, m.st, `UPDATE services SET replicas = 3`)
		m.redeployed(t)
		m.fb.file = []byte(file)
		read := must[MovePlanOut](m.svcRig, "moves.plan", in.move())
		copied := in
		copied.Plan = read.Plan
		res := must[MoveOut](m.svcRig, "moves.copy", copied)
		mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, res.Job)
		if err := m.runJob(res.Job); err != nil {
			t.Fatal(err)
		}
		check(t, m.st, res.Move)
	})
	t.Run("image", func(t *testing.T) {
		ctx := context.Background()
		m := newMoveRig(t)
		mustExec(t, m.st, `DELETE FROM service_volumes`)
		// The file only lowers a count: the saved one is the ceiling.
		mustExec(t, m.st, `UPDATE services SET replicas = 3`)
		m.deployed(t)
		d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: m.runner.cfg.Box}}
		if d.Box == nil {
			d.Box = testBox(t, 1)
		}
		r, err := d.loadID(ctx, m.old)
		if err != nil {
			t.Fatal(err)
		}
		f, err := loadFrozen(ctx, m.st.R, m.old)
		if err != nil {
			t.Fatal(err)
		}
		snap := d.snapshotOf(r, r.imageRef, f)
		snap.ImageID = "sha256:" + strings.Repeat("d", 64)
		if err := m.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
			snap.ConfigFileID, err = storeConfig(ctx, tx, d.Box, m.old, []byte(file), "x")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.again(ctx, r, &snap, f, false); err != nil {
			t.Fatal(err)
		}
		raw, err := snap.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, m.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, m.old)
		mustExec(t, m.st, `DELETE FROM deploys WHERE id = ?`, m.live)
		mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
			VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, m.old, string(raw), moveDigest, snap.ImageID)
		mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
		out, err := m.copyIt(adminActor(), in)
		if err != nil {
			t.Fatal(err)
		}
		check(t, m.st, out.Move)
	})
}

// The file of a copy's new build can be another one than the plan looked at: with names only
// it is searched for a database's password too, and the build of such a copy queues nothing.
func TestBuiltCopySearchesTheFileOfTheNewBuild(t *testing.T) {
	const pw = "s3cretPassw0rdOfTheDatabase"
	const holding = "version = 1\n[env]\nDB_DSN = \"host=db user=app password=" + pw + "\"\n"
	for name, c := range map[string]struct {
		secrets, file string
		refused       bool
	}{
		"names, the file holds the password":   {CloneSecretNames, holding, true},
		"names, the file holds none":           {CloneSecretNames, "version = 1\n[env]\nMODE = \"prod\"\n", false},
		"with the values, the file goes as is": {CloneCopySecrets, holding, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := newBuiltRig(t)
			mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
				SELECT 50, project_id, 'db', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = ?`, m.old)
			mustExec(t, m.st, `INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (50, 'postgres', 'app', 'app', 7, 'x')`)
			g := &cfgRig{rrig: &rrig{t: t, st: m.st}, box: m.e.Box}
			g.svc = 50
			g.pointAt(g.envVersion(1, envDocVar{Name: "POSTGRES_PASSWORD", Value: pw, Secret: true}))
			// The repository's file is read from the next build on: the live version had none.
			mustExec(t, m.st, `UPDATE git_sources SET config_path = '' WHERE service_id = ?`, m.old)
			m.redeployed(t)
			in := CopyIn{Service: "p/web", Server: "web2", Secrets: c.secrets, Accept: []string{tickTwice}}
			plan := must[MovePlanOut](m.svcRig, "moves.plan", MoveIn{Service: in.Service, Server: in.Server, Mode: modeCopy, Secrets: in.Secrets})
			if !plan.Ready || !strings.Contains(strings.Join(plan.Goes, "; "), "serverdock.toml of the new build") {
				t.Fatal(plan.Blocks, plan.Goes)
			}
			for _, tick := range plan.Ticks {
				if !slices.Contains(in.Accept, tick.Key) {
					in.Accept = append(in.Accept, tick.Key)
				}
			}
			in.Plan = plan.Plan
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.copy", raw, actions.Options{Confirm: "p/web"})
			if err != nil {
				t.Fatal(err)
			}
			out := res.Out.(MoveOut)
			m.fb.file = []byte(c.file)
			mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			_ = m.runJob(out.Job)
			var why string
			var queued int
			if err := m.st.R.QueryRow(`SELECT ifnull(reason, '') FROM builds WHERE job_id = ?`, out.Job).Scan(&why); err != nil {
				t.Fatal(err)
			}
			if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves a JOIN deploys d ON d.id = a.deploy_id`).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			said := strings.Contains(why, "serverdock.toml sets DB_DSN with a database password")
			if said != c.refused || (queued == 0) != c.refused || strings.Contains(why, pw) {
				t.Fatal(queued, why)
			}
		})
	}
}
