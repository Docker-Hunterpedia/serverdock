//go:build integration

package deploy

// The release step against a real Postgres (plan 0043, B): the command runs psql in a
// container of the deploy and reaches the server through its socket, in a volume.

import (
	"context"
	"encoding/json"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const releaseImage = "postgres:17.6-alpine"

type releaseRig struct {
	*itRunner
	pg    string // the Postgres server's container
	image string
}

func newReleaseRig(t *testing.T, mod func(*switchRig, *RunnerConfig)) *releaseRig {
	t.Helper()
	g, _ := newSwitchRig(t)
	x := newITRunner(t, g, func(c *RunnerConfig) {
		if mod != nil {
			mod(g, c)
		}
	})
	img, err := x.cl.ImageInspect(g.ctx, releaseImage, false)
	if err != nil {
		t.Skipf("%s is not on this machine: %v", releaseImage, err)
	}
	vol := policy.VolumeDockerName(g.inst, x.svc, "pgsock")
	if _, err := x.cl.VolumeEnsure(g.ctx, vol, x.svc); err != nil {
		t.Fatal(err)
	}
	r := &releaseRig{itRunner: x, pg: "sd-43b-pg-" + g.inst[:8], image: img.ID}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", r.pg).Run() })
	if out, err := exec.Command("docker", "run", "-d", "--name", r.pg, "--network", "none", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
		"-v", vol+":/var/run/postgresql", releaseImage).CombinedOutput(); err != nil {
		t.Fatalf("postgres: %v %s", err, out)
	}
	for i := 0; ; i++ {
		// Over TCP: the server of the first start, which initialises and stops, has none.
		if exec.Command("docker", "exec", r.pg, "pg_isready", "-h", "127.0.0.1").Run() == nil {
			return r
		}
		if i > 300 {
			t.Fatal("postgres did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *releaseRig) sql(t *testing.T, q string) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", r.pg, "psql", "-h", "/var/run/postgresql", "-U", "postgres", "-tAc", q).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", q, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *releaseRig) columns(t *testing.T) string {
	return r.sql(t, `SELECT string_agg(column_name, ',' ORDER BY ordinal_position) FROM information_schema.columns WHERE table_name = 'users'`)
}

// snap is a worker of the Postgres image with psql statements as its release command.
func (r *releaseRig) snap(statements ...string) Snapshot {
	s := Snapshot{V: SnapshotVersion, ImageRef: releaseImage, ImageID: r.image, Command: []string{"sleep", "3600"},
		Health: SnapHealth{Kind: "running", TimeoutS: 30, Passes: 1}, Strategy: "blue_green", DrainS: 10, StopGraceS: 0,
		Mounts: []SnapMount{{Kind: policy.MountVolume, Source: "pgsock", Target: "/pgsock", ReadOnly: true}}}
	if len(statements) > 0 {
		argv := []string{"psql", "-h", "/pgsock", "-U", "postgres", "-v", "ON_ERROR_STOP=1"}
		for _, q := range statements {
			argv = append(argv, "-c", q)
		}
		s.Before = &DeployCommand{Command: argv, TimeoutS: 120}
	}
	return s
}

func (r *releaseRig) ran(t *testing.T, d int64) (ran bool) {
	t.Helper()
	if err := r.st.R.QueryRow(`SELECT release_ran FROM deploys WHERE id = ?`, d).Scan(&ran); err != nil {
		t.Fatal(err)
	}
	return ran
}

func (r *releaseRig) live(t *testing.T) (d int64) {
	t.Helper()
	if err := r.st.R.QueryRow(`SELECT ifnull(active_deploy_id, 0) FROM services WHERE id = ?`, r.svc).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestReleaseMigratesARealPostgres(t *testing.T) {
	r := newReleaseRig(t, nil)
	r.sql(t, `CREATE TABLE users (id int)`)
	first, err := r.deploy(t, r.snap())
	if err != nil {
		st, code, reason, _ := r.row(t, first)
		t.Fatalf("first: %s %s %s", st, code, reason)
	}

	// A migration that works.
	second, err := r.deploy(t, r.snap(`ALTER TABLE users ADD COLUMN IF NOT EXISTS name text`))
	if err != nil {
		st, code, reason, _ := r.row(t, second)
		t.Fatalf("second: %s %s %s", st, code, reason)
	}
	if got := r.columns(t); got != "id,name" || !r.ran(t, second) || r.live(t) != second {
		t.Errorf("columns %q, release_ran %v, live %d", got, r.ran(t, second), r.live(t))
	}

	// One that fails half way: its first statement stays, the old version serves on.
	third, err := r.deploy(t, r.snap(`ALTER TABLE users ADD COLUMN half int`, `SELECT 1/0`))
	st, code, reason, appSafe := r.row(t, third)
	if err == nil || st != StatusFailed || code != CodeCommandFailed || !strings.Contains(reason, "may have changed the database") || appSafe != AppSafeYes {
		t.Errorf("third: %v %s %s %q %s", err, st, code, reason, appSafe)
	}
	if got := r.columns(t); got != "id,name,half" {
		t.Errorf("columns %q", got)
	}
	if r.live(t) != second || r.containersOfDeploy(t, second) != 1 || r.containersOfDeploy(t, third) != 0 {
		t.Errorf("live %d, containers %d and %d", r.live(t), r.containersOfDeploy(t, second), r.containersOfDeploy(t, third))
	}
	if n, err := releasesAfter(context.Background(), r.st.R, r.svc, 1); err != nil || n != 2 {
		t.Errorf("releases after #1: %d %v", n, err)
	}
	if l, err := r.cl.TaskList(r.g.ctx); err != nil || len(l) != 0 {
		t.Errorf("command containers left: %+v %v", l, err)
	}
}

// afterRelease fails, once armed, the create with a lost project network and the repair
// with a registry's error: the one failure behind the command that is retried today.
type afterRelease struct {
	agentops.Caller
	armed bool
	lost  bool
}

func (a *afterRelease) Call(ctx context.Context, op string, args any, on func(agent.Line)) (json.RawMessage, error) {
	switch {
	case a.armed && op == agent.OpContainerCreate:
		a.lost = true
		return nil, &agent.OpError{Code: agent.CodeNotFound, Msg: agentops.MsgProjectNetworkMissing}
	case a.lost && op == agent.OpProjectNetworkEnsure:
		return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "registry: 503 service unavailable"}
	}
	return a.Caller.Call(ctx, op, args, on)
}

func TestNoRetryAfterARealRelease(t *testing.T) {
	fault := &afterRelease{}
	docker := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(docker.Close)
	r := newReleaseRig(t, func(g *switchRig, c *RunnerConfig) {
		fault.Caller = g.sess
		cl := agentops.NewClient(fault)
		c.Ops = cl
		c.Projects = NewProjectNets(ProjectNetsConfig{DB: c.DB, Instance: g.inst, Ops: cl, Docker: docker})
	})
	r.sql(t, `CREATE TABLE users (id int)`)
	fault.armed = true
	d, err := r.deploy(t, r.snap(`ALTER TABLE users ADD COLUMN n int`))
	if err == nil || jobs.IsRetryable(err) {
		t.Errorf("the deploy is to be retried, or did not fail: %v", err)
	}
	st, _, reason, _ := r.row(t, d)
	if st != StatusFailed || !r.ran(t, d) || r.columns(t) != "id,n" {
		t.Errorf("%s %q, release_ran %v, columns %q", st, reason, r.ran(t, d), r.columns(t))
	}
}

// A stop of ServerDock in the middle of the command, with a second deploy queued: what a
// kill leaves (a copy of the database taken while the command runs; the first runner never
// hears from it again) is what the next start works on.
func TestKilledReleaseIsEndedBeforeTheNextOne(t *testing.T) {
	r := newReleaseRig(t, nil)
	r.sql(t, `CREATE TABLE users (id int)`)
	if _, err := r.deploy(t, r.snap()); err != nil {
		t.Fatal(err)
	}
	enqueue := func(s Snapshot) jobs.Enqueued {
		raw, _ := s.Marshal()
		out, err := r.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: r.svc, Kind: "deploy", Snapshot: raw, Settings: s.Settings(),
			Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite))})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	one := enqueue(r.snap(`SELECT pg_sleep(20)`))
	j, ok, err := r.js.Pick(context.Background(), "old-boot")
	if err != nil || !ok || j.ID != one.JobID {
		t.Fatalf("pick: %v %v", ok, err)
	}
	old, kill := context.WithCancel(r.g.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = r.r.runDeploy(old, actions.Call{}, j.ID) }()
	t.Cleanup(func() { kill(); <-done })
	var cid string
	for i := 0; cid == ""; i++ {
		_ = r.st.R.QueryRow(`SELECT container_id FROM task_runs WHERE deploy_id = ? AND container_id IS NOT NULL`, one.DeployID).Scan(&cid)
		if i > 300 {
			t.Fatal("the command did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	two := enqueue(r.snap(`ALTER TABLE users ADD COLUMN later int`))

	dir := t.TempDir()
	if _, err := r.st.W.Exec(`VACUUM INTO ?`, filepath.Join(dir, "serverdock.db")); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// The next start. The old command still runs.
	ctx := context.Background()
	if _, err := ResolveInterrupted(ctx, st, "new-boot", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	cc := &countingCaller{c: r.g.sess}
	var overlapped, secondStarted bool
	cc.onOp = func(op string) {
		if op == agent.OpTaskStart {
			secondStarted = true
			overlapped = exec.Command("docker", "inspect", cid).Run() == nil
		}
	}
	cl := agentops.NewClient(cc)
	cfg := r.r.cfg
	cfg.DB, cfg.Jobs, cfg.Ops, cfg.Alloc = st, jobs.NewStore(st, nil), cl, NewAllocator(st, cl, fixedSubnet{netip.MustParsePrefix(r.g.subnet)})
	rt := NewRoutes(st, cl, cfg.Log)
	cfg.Tracker, cfg.Routes, cfg.Locks = rt, rt, &ServiceLocks{}
	runner := NewRunner(cfg)
	NewCron(CronConfig{Runner: runner}).adopt(ctx, nil)
	var ran bool
	var reason string
	if err := st.R.QueryRow(`SELECT release_ran, reason FROM deploys WHERE id = ?`, one.DeployID).Scan(&ran, &reason); err != nil || !ran || !strings.Contains(reason, "may have changed the database") {
		t.Errorf("the interrupted deploy: %v %v %q", err, ran, reason)
	}
	if exec.Command("docker", "inspect", cid).Run() != nil {
		t.Fatal("the test proves nothing: the old command is gone already")
	}
	j2, ok, err := cfg.Jobs.Pick(ctx, "new-boot")
	if err != nil || !ok || j2.ID != two.JobID {
		t.Fatalf("pick: %v %v", ok, err)
	}
	if _, err := runner.runDeploy(r.g.ctx, actions.Call{}, j2.ID); err != nil {
		t.Fatalf("second: %v", err)
	}
	if !secondStarted || overlapped {
		t.Errorf("second command started %v, beside the first %v", secondStarted, overlapped)
	}
	if got := r.columns(t); got != "id,later" {
		t.Errorf("columns %q", got)
	}
	// This shows that the containers never overlap. A statement the server already runs
	// is Postgres's to end: removing its client does not stop it.
}
