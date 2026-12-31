package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The rig of a move: p/web on this server, deployed from a registry, with the volume "data",
// and the enrolled server web2.
type moveRig struct {
	*rrig
	old, live int64
}

const moveDigest = "nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	g := newRRig(t)
	g.start(true) // queued jobs stay queued
	h := &DataHooks{}
	WireMoves(h)
	WireMoveRunner(h, g.runner)
	g.runner.cfg.Hooks = h
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.st, Routes: g.routes, Jobs: g.sched, Hooks: h, Box: testBox(t, 1), Gate: gateFunc(func() error { return nil }),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	m := &moveRig{rrig: g, old: g.svc}
	g.ops.volSizes = []dockerapi.VolumeSize{{Name: volumeName(instance, m.old, "data", ""), Size: 100, SizeKnown: true}}
	g.ops.diskFree, g.ops.diskTotal = 100<<30, 200<<30
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, instance_id, created_at, updated_at)
		VALUES ('web2', 'enrolled', '02', '02', 'x', 'x', 'bbbbbbbbbbbbbbbb', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'data', '/data', 'x')`, m.old)
	snap := baseSnap()
	withData("")(&snap)
	snap.ImageRef = "nginx:1"
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	m.live = addDeploy(t, g.st, m.old, 1, "succeeded", nil)
	mustExec(t, g.st, `DELETE FROM deploys WHERE id = ?`, m.live)
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
		VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, m.old, string(raw), moveDigest, "sha256:"+strings.Repeat("d", 64))
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
	mustExec(t, g.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
		VALUES (?, 'nightly', '0 1 * * *', 'UTC', '["true"]', 60, 1, 5, 1, 1)`, m.old)
	m.deployed(t)
	return m
}

func (f *fakeOps) VolumeSizes(context.Context) (agentops.VolumeSizesResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return agentops.VolumeSizesResult{Volumes: f.volSizes}, nil
}

func (f *fakeOps) ServerInfo(context.Context) (agent.ServerInfoResult, json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return agent.ServerInfoResult{DockerRootFreeBytes: f.diskFree, DockerRootTotalBytes: f.diskTotal}, nil, nil
}

// deployed makes the old app's live version the one its saved settings give.
func (m *moveRig) deployed(t *testing.T) {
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
	snap := d.snapshotOf(r, r.imageRef, f)
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// A snapshot cannot be changed: the row is written again.
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, m.old)
	mustExec(t, m.st, `DELETE FROM deploys WHERE id = ?`, m.live)
	mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
		VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, m.old, string(raw), moveDigest, "sha256:"+strings.Repeat("d", 64))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
}

func (m *moveRig) plan(t *testing.T) MovePlanOut {
	t.Helper()
	out, err := m.invoke(adminActor(), "moves.plan", MoveIn{Service: "p/web", Server: "web2"})
	if err != nil {
		t.Fatal(err)
	}
	return out.(MovePlanOut)
}

// move is moves.move as an admin with a fresh code and the typed name.
// plannedOn, and planned, add to in the plan value that reading the plan now would give.
func (m *moveRig) planned(plan, in string) string { return plannedOn(m.t, m.reg, plan, in) }

func plannedOn(t *testing.T, reg *actions.Registry, plan, in string) string {
	var fields map[string]any
	if err := json.Unmarshal([]byte(in), &fields); err != nil {
		t.Fatal(err)
	}
	ask := map[string]any{"service": fields["service"]}
	if plan == "moves.plan" {
		ask = fields
	}
	raw, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	res, err := reg.Invoke(context.Background(), adminActor(), plan, raw, actions.Options{})
	if err != nil {
		return in // the action refuses it with its own words
	}
	switch out := res.Out.(type) {
	case MovePlanOut:
		fields["plan"] = out.Plan
	case GoBackPlanOut:
		fields["plan"] = out.Plan
	}
	if raw, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (m *moveRig) move() (any, error) {
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"})
	return res.Out, err
}

// Every reason against a move is said by the plan, and nothing is changed for it.
func TestMovePlanRefusals(t *testing.T) {
	if out := newMoveRig(t).plan(t); !out.Ready || out.Project != "p-2" || !slices.Equal(out.Volumes, []string{"data"}) || len(out.Ticks) != 0 || !strings.Contains(out.Outage, "don't know how long") {
		t.Fatalf("%+v", out)
	}
	for _, c := range []struct{ sql, want string }{
		{`INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at) VALUES (1, 'postgres', 'a', 'a', 7, 'x')`, "managed database"},
		{`UPDATE projects SET environment_of = 'other', environment = 'staging'`, "environment"},
		{`UPDATE services SET public_port = 9000`, "public port"},
		{`UPDATE services SET restore_hold = 1`, "restored"},
		{`UPDATE services SET needs_attention = 'x'`, "attention"},
		{`UPDATE services SET static_json = '{}'`, "static"},
		{`INSERT INTO service_volumes(service_id, kind, name, host_path, target, created_at) VALUES (1, 'bind', NULL, '/srv/a', '/a', 'x')`, "folder of the server"},
		{`INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('a.example.com', 'app', 1, 'upload', 'x')`, "a.example.com: its certificate's key"},
		{`INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('*.example.com', 'app', 1, 'upload', 'x')`, "wildcard"},
		{`INSERT INTO domains(name, kind, service_id, created_at, via) VALUES ('a.example.com', 'app', 1, 'x', 'tunnel')`, "tunnel"},
		{`UPDATE deploys SET repo_digest = NULL`, "no registry digest"},
		{`UPDATE deploys SET repo_digest = 'registry.example.net/other/thing@sha256:` + strings.Repeat("b", 64) + `'`, "is not of the app's image"},
		{`UPDATE services SET active_deploy_id = NULL`, "not deployed"},
		{`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', 'abc', 'found', 'found', '/data', 'x', 'x')`, "newer data"},
		{`UPDATE servers SET instance_id = NULL`, "not an enrolled server that has connected"},
		{`INSERT INTO projects(name, created_at) VALUES ('p-2', 'x'); INSERT INTO projects(name, created_at) VALUES ('p-3', 'x'); UPDATE services SET name = name`, ""},
	} {
		m := newMoveRig(t)
		mustExec(t, m.st, c.sql)
		out := m.plan(t)
		if c.want == "" {
			if !out.Ready || out.Project == "p-2" {
				t.Errorf("a taken name: %+v", out)
			}
			continue
		}
		if out.Ready || !strings.Contains(strings.Join(out.Blocks, "; "), c.want) {
			t.Errorf("%s: %q", c.sql, out.Blocks)
		}
		if _, err := m.move(); err == nil {
			t.Errorf("%s: moved all the same", c.sql)
		}
		var n int
		if err := m.st.R.QueryRow(`SELECT count(*) FROM app_moves`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows %v", c.sql, n, err)
		}
	}
}

// moveOpsFake is a server's volume ops over one fake daemon: a volume is a tar.
type moveOpsFake struct {
	*fakeOps
	vols map[string][]byte
	cut  bool // the stream out ends early
	// What a copy sees: how volumes were asked for, what changed while they were read, and
	// what happens meanwhile.
	asked   []agentops.VolumeOutArgs
	changed int64
	during  func()
}

func (f *moveOpsFake) VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	f.rec(ctx, "volume_out", a.Volume)
	b := f.vols[a.Volume]
	if f.cut {
		b = b[:700]
	}
	f.asked = append(f.asked, a)
	if f.during != nil {
		f.during()
	}
	return agentops.VolumeStreamResult{Changed: f.changed}, consume(bytes.NewReader(b))
}

func (f *moveOpsFake) VolumeIn(ctx context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error) {
	f.rec(ctx, "volume_in", a.Volume)
	var buf bytes.Buffer
	if err := produce(&buf); err != nil {
		return agentops.VolumeStreamResult{}, err
	}
	f.vols[a.Volume] = buf.Bytes()
	sum, err := agentops.SumTree(agentops.NewVolumeTar(&buf, agentops.TarOptions{}))
	return agentops.VolumeStreamResult{Entries: sum.Entries, Bytes: sum.Bytes, TreeSHA256: sum.SHA256}, err
}

func volumeTar() []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = w.WriteHeader(&tar.Header{Name: "./f", Typeflag: tar.TypeReg, Mode: 0o600, Size: 5})
	_, _ = w.Write([]byte("hello"))
	_ = w.Close()
	return b.Bytes()
}

// A move from the queue to the switch: the new app and its job in one transaction, who may
// run at each step, the old app stopped only for the copy, its volume only read, and the
// commit that hands over.
func TestMoveToTheSwitch(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID, job int64
	var state, raw string
	if err := m.st.R.QueryRow(`SELECT to_service_id, job_id, state FROM app_moves WHERE id = ? AND to_ref = 'p-2/web' AND to_server = 'web2' AND from_deploy_id = ?`, out.Move, m.live).Scan(&newID, &job, &state); err != nil || state != "preparing" || job != out.Job {
		t.Fatal(err, state, job)
	}
	if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE job_id = ? AND service_id = ?`, job, newID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	snap, err := ParseSnapshot(raw)
	if err != nil || snap.Move != out.Move || snap.ImageRef != moveDigest || len(snap.Mounts) != 1 {
		t.Fatal(err, raw)
	}
	// From the start until its job ends, the move's lock pauses the image clean-up of every
	// server (busySQL): the image is pulled and not yet referenced on the target.
	if n, err := busyJobs(ctx, m.st.R); err != nil || n != 1 {
		t.Fatal("the clean-up does not wait for a move", n, err)
	}
	var filling, jobsOff int
	if err := m.st.R.QueryRow(`SELECT (SELECT count(*) FROM spare_volumes WHERE service_id = ?1 AND state = 'filling'), (SELECT count(*) FROM cron_jobs WHERE service_id = ?1 AND enabled = 0)`, newID).Scan(&filling, &jobsOff); err != nil || filling != 1 || jobsOff != 1 {
		t.Fatal(err, filling, jobsOff)
	}
	may := func(service, job int64) bool { return mayRunMove(ctx, m.st.R, service, job) == nil }
	// Preparing: the old app goes on; the new one only for the move.
	if !may(m.old, 0) || may(newID, 0) || !may(newID, job) || may(newID, job+100) {
		t.Fatal("preparing")
	}
	// Nothing that changes what moves; nothing at all on the new app.
	for _, c := range []struct{ name, service string }{{"services.redeploy", "p/web"}, {"services.restart", "p-2/web"}, {"services.delete", "p/web"}} {
		if _, err := m.reg.Invoke(ctx, adminActor(), c.name, []byte(`{"service":"`+c.service+`"}`), actions.Options{Confirm: c.service}); err == nil || !strings.Contains(err.Error(), "moved") {
			t.Errorf("%s %s: %v", c.name, c.service, err)
		}
	}
	// The project's delete takes every service with it, so the move refuses it too (plan 0051).
	for _, project := range []string{"p", "p-2"} {
		if _, err := m.reg.Invoke(ctx, adminActor(), "projects.delete", []byte(`{"project":"`+project+`","services":["web"],"delete_volumes":true,"volumes":["web/data"]}`), actions.Options{Confirm: project}); err == nil || !strings.Contains(err.Error(), "moved") {
			t.Errorf("projects.delete %s: %v", project, err)
		}
	}
	if _, err := m.move(); err == nil {
		t.Error("moved twice")
	}

	// The transfer.
	c := &fcont{id: strings.Repeat("c", 64), name: "old", running: true, labels: map[string]string{agentops.LabelService: "1", agentops.LabelDeploy: "1"}}
	m.ops.cs[c.id] = c
	src := &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{}}
	from := volumeName(instance, m.old, "data", "")
	src.vols[from] = volumeTar()
	m.runner.cfg.Ops = src
	dst := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}
	other := &Runner{cfg: m.runner.cfg}
	other.cfg.Ops, other.cfg.Instance = dst, "bbbbbbbbbbbbbbbb"
	d := DataDeploy{Job: job, Service: newID, Snapshot: snap, on: other}

	// A stream that ends early ends the transfer, and the old volume is as it was.
	src.cut = true
	release, err := m.runner.moveTransfer(ctx, d, nil)
	release()
	if err == nil {
		t.Fatal("a cut copy arrived")
	}
	var stopped sql.NullString
	if err := m.st.R.QueryRow(`SELECT stopped_at FROM app_moves WHERE id = ?`, out.Move).Scan(&stopped); err != nil || !stopped.Valid {
		t.Fatal("the stop is recorded before it is done", err)
	}
	if may(m.old, 0) || c.running {
		t.Fatal("the old app runs beside the copy")
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'preparing', stopped_at = NULL`)
	src.cut = false
	release, err = m.runner.moveTransfer(ctx, d, nil)
	if err != nil {
		t.Fatal(err)
	}
	to := volumeName("bbbbbbbbbbbbbbbb", newID, "data", "")
	if len(dst.vols[to]) == 0 || !bytes.Equal(src.vols[from], volumeTar()) {
		t.Fatal("copied", len(dst.vols[to]))
	}
	if i := indexOf(m.ops.names(), "stop:"+c.id[:8]); i < 0 || i > indexOf(m.ops.names(), "volume_out:"+from) {
		t.Fatal(m.ops.names())
	}

	// The commit hands over.
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return m.runner.moveCommit(ctx, tx, d) }); err != nil {
		t.Fatal(err)
	}
	release()
	var active sql.NullInt64
	var on, off int
	if err := m.st.R.QueryRow(`SELECT (SELECT active_deploy_id FROM services WHERE id = ?1), (SELECT enabled FROM cron_jobs WHERE service_id = ?1), (SELECT enabled FROM cron_jobs WHERE service_id = ?2)`, m.old, newID).
		Scan(&active, &off, &on); err != nil || active.Valid || off != 0 || on != 1 {
		t.Fatal(err, active, off, on)
	}
	if err := m.st.R.QueryRow(`SELECT state FROM app_moves WHERE id = ?`, out.Move).Scan(&state); err != nil || state != "switched" {
		t.Fatal(state, err)
	}
	if may(m.old, 0) || !may(newID, 0) {
		t.Fatal("switched")
	}
}

// A machine that was enrolled again since it was confirmed gets nothing.
func TestMoveRefusesAnotherMachine(t *testing.T) {
	m := newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '03'`)
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}, on: m.runner}
	release, err := m.runner.moveTransfer(context.Background(), d, nil)
	release()
	if err == nil || !strings.Contains(err.Error(), "not the machine") || indexOf(m.ops.names(), "list:") >= 0 {
		t.Fatal(err)
	}
}

// A move that nothing works on any more has failed: the new app is deleted, the old one is
// untouched and may run.
func TestSettleMovesEndsACutMove(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	job := res.(MoveOut).Job
	state := func() (s string) {
		if err := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	// While its job waits, nothing is settled.
	if err := SettleMoves(ctx, m.st, m.sched, 0, time.Now()); err != nil || state() != "preparing" {
		t.Fatal(err, state())
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, job)
	if err := SettleMoves(ctx, m.st, m.sched, job, time.Now()); err != nil || state() != "failed" {
		t.Fatal(err, state())
	}
	var deletes int
	if err := m.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = ? AND state = 'queued' AND lock_key <> 'service:1'`, jobs.KindServiceDelete).Scan(&deletes); err != nil || deletes != 1 {
		t.Fatal(err, deletes)
	}
	var active int64
	if err := m.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, m.old).Scan(&active); err != nil || active != m.live || mayRunMove(ctx, m.st.R, m.old, 0) != nil {
		t.Fatal(err, active)
	}
}

// A move whose queued deploy is cancelled has failed at once: its job never runs, so no job's
// end would settle it.
func TestCancelOfAQueuedMoveDeployEndsTheMove(t *testing.T) {
	m := newMoveRig(t)
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.reg.Invoke(context.Background(), adminActor(), "deploys.cancel", []byte(`{"service":"p-2/web","number":1}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); err != nil || state != "failed" {
		t.Fatal(state, err)
	}
}

// The size of the volumes and the room on the target are asked while nothing is stopped: by
// the plan, by the move and once more by the job. What cannot be read is said and blocks.
func TestMoveRoom(t *testing.T) {
	ok := newMoveRig(t).plan(t)
	if !ok.Ready || ok.Sizes["data"] != 100 || ok.Free == nil || *ok.Free != 100<<30 {
		t.Fatalf("%+v", ok)
	}
	for name, c := range map[string]struct {
		set  func(m *moveRig)
		want string
	}{
		"no size":            {func(m *moveRig) { m.ops.volSizes = nil }, "size of volume data on local could not be read"},
		"size unknown":       {func(m *moveRig) { m.ops.volSizes[0].SizeKnown = false }, "size of volume data on local could not be read"},
		"no free space":      {func(m *moveRig) { m.ops.diskFree = agent.FreeUnknown }, "free space on web2 could not be read"},
		"too big":            {func(m *moveRig) { m.ops.volSizes[0].Size = 100 << 30 }, "do not fit"},
		"into the margin":    {func(m *moveRig) { m.ops.diskFree = 5<<30 + 99 }, "keeps 5.0 GB"},
		"unknown disk size":  {func(m *moveRig) { m.ops.diskFree, m.ops.diskTotal = 4<<30, 0 }, "keeps 5.0 GB"},
		"a small disk":       {func(m *moveRig) { m.ops.diskFree, m.ops.diskTotal = 1<<30+99, 8<<30 }, "keeps 1.0 GB"},
		"a hostile huge one": {func(m *moveRig) { m.ops.volSizes[0].Size = 1<<63 - 1 }, "do not fit"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			c.set(m)
			if p := m.plan(t); p.Ready || !strings.Contains(strings.Join(p.Blocks, "; "), c.want) {
				t.Fatalf("%q", p.Blocks)
			}
			if _, err := m.move(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatal(err)
			}
		})
	}
	// Just enough.
	m := newMoveRig(t)
	m.ops.diskFree = 5<<30 + 100
	if p := m.plan(t); !p.Ready {
		t.Fatalf("%q", p.Blocks)
	}
	// The disk filled up after the move was queued: the job stops nothing.
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	m.ops.diskFree = 1 << 30
	release, err := m.runner.cfg.Hooks.MoveTransfer(context.Background(), DataDeploy{Job: res.(MoveOut).Job, Service: newID, Snapshot: Snapshot{Move: res.(MoveOut).Move}, on: m.runner})
	release()
	var state string
	var stopped sql.NullString
	if err == nil || !strings.Contains(err.Error(), "do not fit") {
		t.Fatal(err)
	}
	if err := m.st.R.QueryRow(`SELECT state, stopped_at FROM app_moves`).Scan(&state, &stopped); err != nil || state != "preparing" || stopped.Valid {
		t.Fatal(state, stopped, err)
	}
	for _, n := range m.ops.names() {
		if strings.HasPrefix(n, "stop:") {
			t.Fatal(m.ops.names())
		}
	}
}

// moves.cancel ends a move, and a way back, before the commit; the app that ran before goes
// on. moves.get says where to follow it.
func TestMoveGetAndCancel(t *testing.T) {
	ctx := context.Background()
	m := newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	id := res.(MoveOut).Move
	if id != 1 {
		t.Fatal(id)
	}
	seen, err := m.reg.Invoke(ctx, adminActor(), "moves.get", []byte(`{"move":1}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := seen.Out.(MoveGetOut)
	if got.State != "preparing" || got.From != "p/web" || got.To != "p-2/web" || got.ToServer != "web2" || got.Deploy != 1 || got.Build != 0 || got.MaxDownMin != 30 {
		t.Fatalf("%+v", got)
	}
	cancel := func(who actions.Actor) (any, error) {
		res, err := m.reg.Invoke(ctx, who, "moves.cancel", []byte(`{"move":1}`), actions.Options{})
		return res.Out, err
	}
	for name, who := range map[string]actions.Actor{
		"a member":      actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		"a write token": actions.TokenActor("3", actions.RoleAdmin, actions.ScopeWrite),
	} {
		if _, err := cancel(who); err == nil {
			t.Error(name, "cancelled")
		}
	}
	if _, err := m.reg.Invoke(ctx, adminActor(), "moves.cancel", []byte(`{"move":9}`), actions.Options{}); err == nil {
		t.Error("no such move")
	}
	out, err := cancel(actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin))
	if err != nil || out.(MoveCancelOut).Status != "cancelled" {
		t.Fatal(out, err)
	}
	var state string
	var deletes int
	if err := m.st.R.QueryRow(`SELECT state, (SELECT count(*) FROM jobs WHERE kind = ?) FROM app_moves`, jobs.KindServiceDelete).Scan(&state, &deletes); err != nil || state != "failed" || deletes != 1 {
		t.Fatal(state, deletes, err)
	}
	if err := mayRunMove(ctx, m.st.R, m.old, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := cancel(adminActor()); err == nil || !strings.Contains(err.Error(), "nothing to cancel") {
		t.Fatal(err)
	}

	// After the switch there is Go back, and that can be cancelled until its own commit.
	b := newMoveRig(t)
	newID := b.switched(t)
	if _, err := b.reg.Invoke(ctx, adminActor(), "moves.cancel", []byte(`{"move":1}`), actions.Options{}); err == nil || !strings.Contains(err.Error(), "Go back") {
		t.Fatal(err)
	}
	mustExec(t, b.st, `UPDATE servers SET cert_serial = '09'`)
	if _, err := b.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := b.reg.Invoke(ctx, adminActor(), "moves.cancel", []byte(`{"move":1}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if err := b.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); err != nil || state != "switched" {
		t.Fatal(state, err)
	}
	if mayRunMove(ctx, b.st.R, newID, 0) != nil || mayRunMove(ctx, b.st.R, b.old, 0) == nil {
		t.Fatal("the new app is the live one")
	}
}

// ended is what the scheduler's done hook does in the server, which this rig has none of.
func (m *moveRig) ended(t *testing.T) {
	t.Helper()
	var job int64
	if err := m.st.R.QueryRow(`SELECT job_id FROM app_moves`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if err := SettleMoves(context.Background(), m.st, m.sched, job, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// A queued move whose person's jobs are cancelled (the session ended, the account was
// removed) has failed at once, not only at the next start: its job never runs.
func TestQueuedMoveEndsWithItsPersonsJobs(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	var after func()
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		after, err = m.sched.CancelPersonJobsTx(ctx, tx, 1, false, "removed")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after()
	m.ended(t)
	var state string
	if err := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); err != nil || state != "failed" {
		t.Fatal(state, err)
	}
	if err := mayRunMove(ctx, m.st.R, m.old, 0); err != nil {
		t.Fatal(err)
	}
}

// A sign-out everywhere, or a revoke of one session, ends a queued move as well.
func TestQueuedMoveEndsWithItsRevokedSession(t *testing.T) {
	for name, revoke := range map[string]func(m *moveRig) error{
		"in the revoke's transaction": func(m *moveRig) error {
			var after func()
			err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
				after, err = m.sched.CancelSessionJobsTx(context.Background(), tx, []string{"sess-m"}, "revoked")
				return err
			})
			if err == nil {
				after()
			}
			return err
		},
		"on its own": func(m *moveRig) error {
			_, err := m.sched.CancelSessionJobs(context.Background(), []string{"sess-m"}, "revoked")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			mustExec(t, m.st, `INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`)
			mustExec(t, m.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
				VALUES (x'01', 'sess-m', 1, 1, 1, 9, 9, 9, 'ip', 'ua')`)
			sess := actions.UserSessionActor("1", "sess-m", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
			if _, err := m.reg.Invoke(context.Background(), sess, "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)), actions.Options{Confirm: "p/web"}); err != nil {
				t.Fatal(err)
			}
			if err := revoke(m); err != nil {
				t.Fatal(err)
			}
			m.ended(t)
			var state string
			if err := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); err != nil || state != "failed" {
				t.Fatal(state, err)
			}
		})
	}
}

// The token of commit statuses goes with the app at the switch, and back on the way back.
func TestMoveTakesTheStatusToken(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	newID := m.switched(t)
	mustExec(t, m.st, `INSERT INTO git_credentials(id, name, host, username, created_at, updated_at) VALUES (7, 'status', 'gitlab.example.com', 'ci', 'x', 'x')`)
	for _, id := range []int64{m.old, newID} {
		mustExec(t, m.st, `INSERT OR IGNORE INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', 'https://gitlab.example.com/a/b.git', 'main', 'Dockerfile', '.', 'x', 'x')`, id)
	}
	mustExec(t, m.st, `UPDATE git_sources SET status_provider = 'gitlab', status_credential_id = 7 WHERE service_id = ?`, m.old)
	at := func(id int64) string {
		var s string
		if err := m.st.R.QueryRow(`SELECT ifnull(status_provider, '') || ':' || ifnull(status_credential_id, '') FROM git_sources WHERE service_id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, c := range []struct{ from, to int64 }{{m.old, newID}, {newID, m.old}} {
		if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return handOver(ctx, tx, c.from, c.to) }); err != nil {
			t.Fatal(err)
		}
		if at(c.to) != "gitlab:7" || at(c.from) != ":" {
			t.Fatal(at(c.from), at(c.to))
		}
		if c.from != m.old {
			continue
		}
		// The token that went over is no change on the new app.
		d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: m.runner.cfg.Box}}
		changes, err := d.backChanges(ctx, m.st.R, backMove{from: m.old, to: newID})
		if err != nil || slices.Contains(changes, "the source") {
			t.Fatal(changes, err)
		}
	}
}

// A server may not put another repository's image into the records: the deploy that reports one
// fails, and nothing of it is kept.
func TestPullResultOfAnotherRepository(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{ImageID: testImageID, RepoDigest: "registry.example.net/other/thing@sha256:" + strings.Repeat("b", 64)}, nil
	}
	_, job := g.deploy(g.svc)
	if state := g.wait(job); state != jobs.StateFailed {
		t.Fatal(state)
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE repo_digest IS NOT NULL OR image_id IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// A digest too long to be a reference is not recorded, and the deploy goes on.
func TestPullResultTooLongToBeAReference(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	name := "nginx/" + strings.Repeat("a", 184)
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{ImageID: testImageID, RepoDigest: name + "@sha256:" + strings.Repeat("b", 64)}, nil
	}
	_, job := g.deploy(g.svc, func(s *Snapshot) { s.ImageRef = name + ":1" })
	if state := g.wait(job); state != jobs.StateSucceeded {
		t.Fatal(state)
	}
	var digests, images int
	if err := g.st.R.QueryRow(`SELECT count(repo_digest), count(image_id) FROM deploys`).Scan(&digests, &images); err != nil || digests != 0 || images != 1 {
		t.Fatal(digests, images, err)
	}
}

// An app that names a digest is moved by that digest, whatever a server reported.
func TestMovePlanByThePinnedDigest(t *testing.T) {
	m := newMoveRig(t)
	pin := "nginx@sha256:" + strings.Repeat("c", 64)
	mustExec(t, m.st, `UPDATE services SET image_ref = ? WHERE id = ?`, pin, m.old)
	m.deployed(t)
	out := m.plan(t)
	if !out.Ready || len(out.Ticks) != 0 || !strings.Contains(out.Image, strings.Repeat("c", 64)) {
		t.Fatalf("%+v", out)
	}
}

// Docker goes on past a file it cannot read: less than half of the measured size stops the
// move before the new app starts, unless the person accepted that on a new try.
func TestMoveStopsWhenLessThanHalfArrives(t *testing.T) {
	for name, c := range map[string]struct {
		size    int64
		accept  string
		refused bool
	}{
		"all of it":        {8, ``, false},
		"a part":           {64 << 20, ``, true},
		"too small to say": {1 << 20, ``, false},
		"accepted":         {64 << 20, `,"accept":["less_arrived"]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			m.ops.volSizes[0].Size = c.size
			res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2"`+c.accept+`}`)), actions.Options{Confirm: "p/web"})
			if err != nil {
				t.Fatal(err)
			}
			out := res.Out.(MoveOut)
			var newID int64
			if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
				t.Fatal(err)
			}
			mustExec(t, m.st, `UPDATE jobs SET state = 'running' WHERE id = ?`, out.Job)
			src := &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{volumeName(instance, m.old, "data", ""): volumeTar()}}
			m.runner.cfg.Ops = src
			dst := &moveOpsFake{fakeOps: newFakeOps(), vols: map[string][]byte{}}
			dst.diskFree, dst.diskTotal = 100<<30, 200<<30
			other := &Runner{cfg: m.runner.cfg}
			other.cfg.Ops, other.cfg.Instance = dst, "bbbbbbbbbbbbbbbb"
			release, err := m.runner.cfg.Hooks.MoveTransfer(context.Background(), DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}, ImageID: testImageID, on: other})
			release()
			if (err != nil) != c.refused || c.refused && !strings.Contains(err.Error(), "only 5 bytes arrived of the 67108864") {
				t.Fatal(err)
			}
			// A small volume of which little arrived is not refused, but noted with both numbers.
			var note string
			if err := m.st.R.QueryRow(`SELECT ifnull(reason, '') FROM app_moves WHERE id = ?`, out.Move).Scan(&note); err != nil {
				t.Fatal(err)
			}
			if said := strings.Contains(note, "5 bytes arrived of the 1048576"); said != (c.size == 1<<20) {
				t.Fatal("note", note)
			}
			// Only after such an end does the next plan offer to take what arrives.
			mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
			mustExec(t, m.st, `UPDATE jobs SET state = 'failed'`)
			offered := slices.ContainsFunc(m.plan(t).Ticks, func(k MoveTick) bool { return k.Key == tickLess })
			if offered != c.refused {
				t.Fatal("offered", offered)
			}
		})
	}
}

// endsFirst is a queue whose job ends between being read and being cancelled.
type endsFirst struct {
	DeployQueue
	end func()
}

func (q endsFirst) CancelDeploy(context.Context, int64, string, []string) (string, error) {
	q.end()
	return "", jobs.ErrNotCancellable
}

// moves.cancel never says "cancelled" of a move that switched, or went back, meanwhile.
func TestCancelOfAMoveThatEndedMeanwhile(t *testing.T) {
	for _, c := range []struct{ was, became, want string }{
		{"running", "switched", "use Go back"},
		{"returning", "returned", "gone back already"},
		{"returning", "switched", ""}, // the way back ended without going back
	} {
		m := newMoveRig(t)
		if _, err := m.move(); err != nil {
			t.Fatal(err)
		}
		mustExec(t, m.st, `UPDATE app_moves SET state = '`+c.was+`'`)
		d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Jobs: endsFirst{m.sched, func() {
			mustExec(t, m.st, `UPDATE app_moves SET state = '`+c.became+`'`)
		}}}}
		out, err := d.cancelMove(context.Background(), actions.Call{}, MoveRefIn{Move: 1})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Error(c.was, c.became, out, err)
		}
	}
}

// The other apps of a project follow one that moved also after its old app was deleted,
// which is the usual next step.
func TestMoveTargetAfterTheOldAppWasDeleted(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	mustExec(t, m.st, `INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at)
		SELECT 61, project_id, 'api', image_ref, container_port, health_kind, health_timeout_s, health_passes, drain_s, stop_grace_s, strategy, created_at, updated_at FROM services WHERE id = ?`, m.old)
	mustExec(t, m.st, `DELETE FROM services WHERE id = ?`, m.old)
	got, err := m.invoke(adminActor(), "moves.plan", MoveIn{Service: "p/api", Server: "web2"})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.(MovePlanOut); p.Project != "p-2" || slices.ContainsFunc(p.Blocks, func(b string) bool { return strings.Contains(b, "already exists") }) {
		t.Fatal(p.Project, p.Blocks)
	}
}

// The plan of a move says that commit statuses go on, and not that the token goes anywhere.
func TestMovePlanSaysTheStatusTokenStaysInThePanel(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `INSERT INTO git_credentials(id, name, host, username, created_at, updated_at) VALUES (7, 'status', 'gitlab.example.com', 'ci', 'x', 'x')`)
	mustExec(t, m.st, `INSERT OR IGNORE INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', 'https://gitlab.example.com/a/b.git', 'main', 'Dockerfile', '.', 'x', 'x')`, m.old)
	mustExec(t, m.st, `UPDATE git_sources SET status_provider = 'gitlab', status_credential_id = 7 WHERE service_id = ?`, m.old)
	out := m.plan(t)
	if len(out.Goes) != 0 || !strings.Contains(strings.Join(out.Stays, "; "), "stays in the panel: commit statuses go on") {
		t.Fatal(out.Goes, out.Stays)
	}
}
