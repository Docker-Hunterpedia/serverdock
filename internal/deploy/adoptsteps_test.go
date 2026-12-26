package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const adoptedDigest = "nginx@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func (g *rrig) queueStep(t *testing.T) int64 {
	t.Helper()
	holdService(t, g.st, g.svc, "starting")
	mustExec(t, g.st, `UPDATE services SET image_ref = ? WHERE id = ?`, adoptedDigest, g.svc)
	var adoption int64
	if err := g.st.R.QueryRow(`SELECT id FROM adoptions`).Scan(&adoption); err != nil {
		t.Fatal(err)
	}
	job, err := QueueAdopted(context.Background(), AdoptDeploys{DB: g.st, Queue: g.sched}, AdoptStep{Adoption: adoption, Service: "p/web",
		ImageID: testImageID, RepoDigest: adoptedDigest, Actor: actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite)})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// D4-2, D4-3: the step deploy passes the hold, runs the old image without a pull and has one
// attempt.
func TestAdoptedStepDeployUsesTheOldImage(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	job := g.queueStep(t)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, g.row(1))
	}
	if n := g.ops.count("pull"); n != 0 || g.row(1).imageID != testImageID {
		t.Errorf("%d pulls, image %s", n, g.row(1).imageID)
	}
	var attempts int
	if err := g.st.R.QueryRow(`SELECT max_attempts FROM jobs WHERE id = ?`, job).Scan(&attempts); err != nil || attempts != 1 {
		t.Errorf("attempts %d %v", attempts, err)
	}
}

func TestAdoptedStepDeployNeverPulls(t *testing.T) {
	g := newRRig(t)
	g.ops.imagesGone.Store(true)
	g.start(false)
	job := g.queueStep(t)
	if s := g.wait(job); s != jobs.StateFailed || g.row(1).code != "image_gone" || g.ops.count("pull") != 0 {
		t.Errorf("job %s, %+v, %d pulls", s, g.row(1), g.ops.count("pull"))
	}
}

// M3, D4-7: going back removes the service's containers and closes its public port; one that
// cannot be stopped is an error, one that is stopped and cannot be removed is named.
func TestClearAdopted(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET public_port = 8081 WHERE id = ?`, g.svc)
	ctx := context.Background()
	var rows []string
	done := func(action, _ string, err error) { rows = append(rows, fmt.Sprintf("%s %t", action, err == nil)) }

	// A container that had started is recorded before it is touched; if it cannot be, it stays.
	asked := 0
	no := func() error { asked++; return errors.New("disk full") }
	if _, err := g.runner.ClearAdopted(ctx, []int64{g.svc}, done, no); err == nil || asked != 1 || len(rows) != 0 || g.noContainers() {
		t.Fatalf("%v, asked %d, %q", err, asked, rows)
	}

	g.ops.stopErrFn = func(string) error { return errors.New("no") }
	if _, err := g.runner.ClearAdopted(ctx, []int64{g.svc}, done, nil); err == nil || !strings.Contains(err.Error(), "could not be stopped") {
		t.Fatalf("err = %v", err)
	}
	g.ops.stopErrFn = nil
	g.ops.removeFn = func(string) error { return errors.New("no") }
	left, err := g.runner.ClearAdopted(ctx, []int64{g.svc}, done, nil)
	if err != nil || len(left) != 1 {
		t.Fatalf("%q %v", left, err)
	}
	g.ops.removeFn = nil
	if left, err := g.runner.ClearAdopted(ctx, []int64{g.svc}, done, nil); err != nil || len(left) != 0 || !g.noContainers() {
		t.Fatalf("%q %v", left, err)
	}
	var ports int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM services WHERE public_port IS NOT NULL`).Scan(&ports); err != nil || ports != 0 {
		t.Errorf("%d public ports %v", ports, err)
	}
	// One row for each stop and each removal, with what became of it.
	want := "adopt.stop_new false,adopt.stop_new true,adopt.remove_new false,adopt.stop_new true,adopt.remove_new true"
	if got := strings.Join(rows, ","); got != want {
		t.Errorf("rows %s", got)
	}
}

// SHOULD 2: a deploy that was picked before the adoption took the service changes nothing.
func TestAdoptHeldServiceStopsAPickedDeploy(t *testing.T) {
	g := newRRig(t)
	d, _ := g.deploy(g.svc)
	j, ok, err := g.js.Pick(context.Background(), "boot")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	holdService(t, g.st, g.svc, "returning")
	_ = g.runner.Run(context.Background(), j)
	if r := g.row(d); r.status != "failed" || !g.noContainers() || g.ops.count("pull") != 0 {
		t.Errorf("%+v", r)
	}
}

// What the way back must have closed before the old app may start: the forwards, the public
// port as the proxy confirms it, and the scheduled jobs.
func TestClearAdoptedClosesWhatRunsBesideTheOldApp(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{}
	g.routes.enablePorts(fw)
	g.live(g.svc, 1, "10.250.0.2")
	addForward(t, g, g.svc, "udp", 5000, 9000)
	mustExec(t, g.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
		VALUES (?, 'nightly', '0 3 * * *', 'UTC', '["true"]', 60, 1, 1, 1, 1)`, g.svc)
	if err := g.routes.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	count := func(q string) (n int) {
		if err := g.st.R.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fw.mu.Lock()
	fw.fail = errors.New("the proxy does not answer")
	fw.mu.Unlock()
	if _, err := g.runner.ClearAdopted(t.Context(), []int64{g.svc}, nil, nil); err == nil || !strings.Contains(err.Error(), "public port") || !strings.HasPrefix(err.Error(), "web: ") {
		t.Fatalf("a port that was not confirmed closed: %v", err)
	}
	if g.noContainers() {
		t.Error("its containers went before the port was closed")
	}
	fw.mu.Lock()
	fw.fail = nil
	fw.mu.Unlock()
	if _, err := g.runner.ClearAdopted(t.Context(), []int64{g.svc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM port_forwards`); n != 0 {
		t.Errorf("%d forwards", n)
	}
	if n := count(`SELECT count(*) FROM cron_jobs WHERE enabled = 1 OR next_at IS NOT NULL`); n != 0 {
		t.Errorf("%d scheduled jobs on", n)
	}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if last := fw.lists[len(fw.lists)-1]; len(last) != 0 {
		t.Errorf("the proxy still has %+v", last)
	}
}

// "adopted" says that every container runs: one that stopped, or none at all, is not that.
func TestAdoptedRunsNeedsEveryContainerRunning(t *testing.T) {
	g := newRRig(t)
	runs := func() bool {
		ok, err := g.runner.AdoptedRuns(t.Context(), g.svc)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if runs() {
		t.Error("no container, and it runs")
	}
	a := g.live(g.svc, 1, "10.250.0.2")
	b := g.live(g.svc, 2, "10.250.0.3")
	if !runs() {
		t.Error("both run")
	}
	for _, d := range []int64{a, b} {
		c := g.containerOf(d)
		g.ops.mu.Lock()
		c.running = false
		g.ops.mu.Unlock()
		if runs() {
			t.Error("one of two is stopped, and it runs")
		}
		g.ops.mu.Lock()
		c.running = true
		g.ops.mu.Unlock()
	}
}

// D4-4: a step deploy is judged by the policy like every deploy: a mount of a folder of the
// system, put into the rows by hand, never reaches a container.
func TestAdoptedStepDeployKeepsThePolicy(t *testing.T) {
	g := newRRig(t)
	g.runner.cfg.Binds = &fakeBinds{links: map[string]string{}} // bind mounts are on, under its root
	g.start(false)
	holdService(t, g.st, g.svc, "starting")
	mustExec(t, g.st, `UPDATE services SET image_ref = ? WHERE id = ?`, adoptedDigest, g.svc)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (?, 'bind', '/etc', '/host', 0, 'x')`, g.svc)
	var adoption int64
	if err := g.st.R.QueryRow(`SELECT id FROM adoptions`).Scan(&adoption); err != nil {
		t.Fatal(err)
	}
	job, err := QueueAdopted(context.Background(), AdoptDeploys{DB: g.st, Queue: g.sched}, AdoptStep{Adoption: adoption, Service: "p/web",
		ImageID: testImageID, RepoDigest: adoptedDigest, Actor: actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite)})
	if err == nil {
		if s := g.wait(job); s != jobs.StateFailed {
			t.Fatalf("job %s: %+v", s, g.row(1))
		}
		if r := g.row(1); r.code != CodePolicy || !strings.Contains(r.reason, "/etc") {
			t.Errorf("%+v", r)
		}
	}
	if !g.noContainers() {
		t.Error("a container was made")
	}
}

// A full disk must not keep the old app down: with nothing to switch off nothing is written.
// With a public port to close it still stops.
func TestClearAdoptedOnADatabaseThatRefusesWrites(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	mustExec(t, g.st, `PRAGMA query_only = 1`)
	if _, err := g.runner.ClearAdopted(t.Context(), []int64{g.svc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `PRAGMA query_only = 0`)
	mustExec(t, g.st, `UPDATE services SET public_port = 8081 WHERE id = ?`, g.svc)
	mustExec(t, g.st, `PRAGMA query_only = 1`)
	if _, err := g.runner.ClearAdopted(t.Context(), []int64{g.svc}, nil, nil); err == nil || !strings.Contains(err.Error(), "could not be switched off") {
		t.Fatalf("%v", err)
	}
}

// A scheduled job alone is something to switch off.
func TestClearAdoptedSwitchesOffAScheduledJobAlone(t *testing.T) {
	g := newRRig(t)
	mustExec(t, g.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
		VALUES (?, 'nightly', '0 3 * * *', 'UTC', '["true"]', 60, 1, 1, 1, 1)`, g.svc)
	if _, err := g.runner.ClearAdopted(t.Context(), []int64{g.svc}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var on int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM cron_jobs WHERE enabled = 1 OR next_at IS NOT NULL`).Scan(&on); err != nil || on != 0 {
		t.Errorf("%d still on, %v", on, err)
	}
}
