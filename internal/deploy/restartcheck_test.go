package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type checkRig struct {
	*watchRig
	mu      sync.Mutex
	clock   time.Time
	sleeps  int
	up      bool
	reports []RestartCheckReport
}

func newCheckRig(t *testing.T) *checkRig {
	t.Helper()
	w := newWatchRig(t)
	c := &checkRig{watchRig: w, clock: time.Date(2026, 12, 11, 10, 6, 14, 0, time.UTC), up: true}
	w.rw = NewRestartWatch(RestartWatchDeps{FS: w.fs, DB: w.st, Act: w.runner.cfg.Inv, Routes: w.routes, Ops: w.ops,
		Now:   func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.clock },
		Up:    func() bool { return c.up },
		Sleep: func(context.Context, time.Duration) error { c.sleeps++; c.advance(5 * time.Second); return nil },
		Report: func(r RestartCheckReport) {
			c.reports = append(c.reports, r)
		}})
	// The registry already holds the actions of newWatchRig's watch; they only need a watch
	// to write through, and the check action ignores it.
	return c
}

func (c *checkRig) advance(d time.Duration) { c.mu.Lock(); c.clock = c.clock.Add(d); c.mu.Unlock() }

const httpSnap = `{"v":2,"image_ref":"nginx:1","container_port":8080,"health":{"kind":"http","path":"/","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10}`

// svc adds a live service with a running container and the given health kind.
func (c *checkRig) svc(name, kind string) (id int64, container string) {
	c.t.Helper()
	id = c.service(name)
	ip := fmt.Sprintf("10.250.%d.%d", id/200, 10+id%200)
	snap := strings.Replace(httpSnap, `"kind":"http"`, `"kind":"`+kind+`"`, 1)
	if kind == HealthContainer {
		snap = strings.Replace(snap, `"path":"/",`, "", 1) // a path belongs to http
	}
	d := addDeployWithSnap(c.t, c.st, id, 1, "succeeded", ip, snap)
	mustExec(c.t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, id)
	container = c.put(id, d, 1, ip, true)
	c.routes.Track(Container{ID: container, Service: id, Deploy: d, State: StateRunning, IP: ip})
	return id, container
}

func (c *checkRig) job(first, latest jobs.RestartPoint, events int) jobs.Job {
	raw, _ := json.Marshal(jobs.RestartCheckPayload{First: first, Latest: latest, Events: events})
	return jobs.Job{ID: 7, Attempt: 1, Payload: raw}
}

func pt(what string, at time.Time) jobs.RestartPoint {
	return jobs.RestartPoint{What: what, At: at.UTC().Format(time.RFC3339)}
}

func (c *checkRig) run() RestartCheckReport {
	c.t.Helper()
	at := c.clock.Add(-2*time.Minute - 14*time.Second)
	p := pt("docker", at)
	c.reports = nil
	if err := c.rw.RunJob(context.Background(), c.job(p, p, 1)); err != nil {
		c.t.Fatal(err)
	}
	if len(c.reports) != 1 {
		c.t.Fatalf("%d reports", len(c.reports))
	}
	return c.reports[0]
}

func (c *checkRig) auditCheck() (target, result string) {
	_ = c.st.R.QueryRow(`SELECT target, result FROM audit_log WHERE action = ? AND phase = 'outcome' ORDER BY id DESC LIMIT 1`, ActionRestartCheck).Scan(&target, &result)
	return
}

func TestRestartCheckAllHealthy(t *testing.T) {
	c := newCheckRig(t)
	c.svc("a", "http")
	c.svc("b", "tcp")
	c.svc("c", "running")
	r := c.run()
	if r.Checked != 3 || r.Healthy != 3 || len(r.Bad) != 0 || len(r.NotChecked) != 0 || r.DockerDown {
		t.Fatalf("%+v", r)
	}
	if tg, res := c.auditCheck(); tg != "docker 0" || res != "ok" {
		t.Fatalf("%q %q", tg, res)
	}
	// A running-kind check needs no op: two probes for the two other services only.
	health := 0
	for _, n := range c.ops.names() {
		if strings.HasPrefix(n, "health") {
			health++
		}
	}
	if health != 2 {
		t.Fatalf("%d health calls: %v", health, c.ops.names())
	}
}

func TestRestartCheckExitedAndMissing(t *testing.T) {
	c := newCheckRig(t)
	id, cid := c.svc("a", "running")
	c.svc("b", "running")
	d, _ := c.activeDeploy2(id)
	c.routes.Track(Container{ID: cid, Service: id, Deploy: d, State: "exited", IP: fmt.Sprintf("10.250.0.%d", 10+id)})
	missing, mc := c.svc("m", "running")
	c.routes.RemoveContainer(context.Background(), mc)
	_ = missing
	r := c.run()
	if r.Checked != 3 || r.Healthy != 1 || len(r.Bad) != 2 {
		t.Fatalf("%+v", r)
	}
	if r.Bad[0].Why != "exited" || r.Bad[1].Why != "missing" || r.Bad[0].Service != "p/a" {
		t.Fatalf("%+v", r.Bad)
	}
	if tg, res := c.auditCheck(); tg != "docker 2" || res != "error" {
		t.Fatalf("%q %q", tg, res)
	}
}

func (c *checkRig) activeDeploy2(svc int64) (int64, string) {
	var d int64
	_ = c.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&d)
	return d, ""
}

func TestRestartCheckHTTPRetries(t *testing.T) {
	c := newCheckRig(t)
	c.svc("site", "http")
	calls := 0
	c.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		calls++
		return agentops.HealthResult{Status: 502}, nil
	}
	r := c.run()
	if calls != 3 || c.sleeps != 2 || len(r.Bad) != 1 || r.Bad[0].Why != "health check failed (HTTP 502)" {
		t.Fatalf("%d calls %d sleeps %+v", calls, c.sleeps, r)
	}
	// Fails once, then passes: healthy.
	c2 := newCheckRig(t)
	c2.svc("site", "http")
	n := 0
	c2.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		n++
		if n == 1 {
			return agentops.HealthResult{}, errors.New("connection refused")
		}
		return agentops.HealthResult{OK: true, Status: 200}, nil
	}
	if r := c2.run(); r.Healthy != 1 || len(r.Bad) != 0 || n != 2 {
		t.Fatalf("%d %+v", n, r)
	}
	// No answer at all.
	c3 := newCheckRig(t)
	c3.svc("site", "tcp")
	c3.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{}, errors.New("x")
	}
	if r := c3.run(); len(r.Bad) != 1 || r.Bad[0].Why != "health check failed (no answer)" {
		t.Fatalf("%+v", r)
	}
}

func TestRestartCheckBusyServiceIsNotBad(t *testing.T) {
	c := newCheckRig(t)
	id, _ := c.svc("a", "running")
	c.svc("b", "running")
	c.deploy(id) // queues a deploy job: the service's lock key is held
	r := c.run()
	if r.Checked != 1 || r.Healthy != 1 || len(r.Bad) != 0 || len(r.NotChecked) != 1 || r.NotChecked[0].Why != "a deploy, restart or delete was running" || r.NotChecked[0].Service != "p/a" {
		t.Fatalf("%+v", r)
	}
	if tg, res := c.auditCheck(); tg != "docker 0" || res != "ok" {
		t.Fatalf("%q %q", tg, res)
	}
}

func TestRestartCheckDockerNotAnswering(t *testing.T) {
	c := newCheckRig(t)
	c.svc("a", "running")
	c.up = false
	r := c.run()
	if !r.DockerDown || r.Checked != 0 {
		t.Fatalf("%+v", r)
	}
	if tg, res := c.auditCheck(); tg != "docker docker_down" || res != "error" {
		t.Fatalf("%q %q", tg, res)
	}
}

func TestRestartCheckDeadlineListsTheRest(t *testing.T) {
	c := newCheckRig(t)
	for _, n := range []string{"a", "b", "c"} {
		c.svc(n, "http")
	}
	first := true
	c.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		if first {
			first = false
			c.advance(130 * time.Second) // the first answer takes the whole budget
		}
		return agentops.HealthResult{Status: 503}, nil
	}
	r := c.run()
	if len(r.NotChecked) != 3 || len(r.Bad) != 0 || r.Healthy != 0 {
		t.Fatalf("%+v", r)
	}
	for _, n := range r.NotChecked {
		if n.Why != "time ran out" {
			t.Fatalf("%+v", r.NotChecked)
		}
	}
}

func TestRestartCheckStopsAt200Services(t *testing.T) {
	c := newCheckRig(t)
	for i := range 203 {
		c.svc(fmt.Sprintf("s%03d", i), "running")
	}
	r := c.run()
	if r.Checked != 200 || r.Healthy != 200 || len(r.NotChecked) != 3 || r.NotChecked[0].Why != "more than 200 services" {
		t.Fatalf("%d %d %+v", r.Checked, r.Healthy, r.NotChecked)
	}
}

func TestRestartCheckJobPayloadAndAlertKey(t *testing.T) {
	c := newCheckRig(t)
	c.svc("a", "running")
	t1 := c.clock.Add(-10 * time.Minute)
	t2 := c.clock.Add(-2*time.Minute - 14*time.Second)
	if err := c.rw.RunJob(context.Background(), c.job(pt("docker", t1), pt("server", t2), 3)); err != nil {
		t.Fatal(err)
	}
	r := c.reports[0]
	if r.First.What != "docker" || !r.First.At.Equal(t1.Truncate(time.Second)) || r.Latest.What != "server" || r.Events != 3 || !r.StartedAt.Equal(c.clock) {
		t.Fatalf("%+v", r)
	}
	if tg, _ := c.auditCheck(); tg != "server 0" {
		t.Fatal(tg)
	}
	for _, bad := range []jobs.Job{{Payload: []byte(`{`)}, {Payload: []byte(`{"first":{"what":"x","at":"2026-12-11T10:00:00Z"},"latest":{"what":"docker","at":"2026-12-11T10:00:00Z"}}`)}} {
		if err := c.rw.RunJob(context.Background(), bad); err == nil {
			t.Error("a bad payload was accepted")
		}
	}
}

// A health check that answers with a token-like sentinel never reaches the report, the
// audit rows or Recent activity.
func TestRestartCheckSentinelNeverLeaves(t *testing.T) {
	const sentinel = "sk-live-SENTINEL-0123456789abcdef"
	c := newCheckRig(t)
	c.svc("site", "http")
	c.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{Err: sentinel, Status: 0}, errors.New(sentinel)
	}
	r := c.run()
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), sentinel) {
		t.Fatalf("the report holds the sentinel: %s", b)
	}
	rows, err := c.st.R.Query(`SELECT COALESCE(target,'') || COALESCE(args_json,'') || COALESCE(error,'') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		if strings.Contains(s, sentinel) {
			t.Fatalf("audit row: %s", s)
		}
	}
}

func TestRestartCheckActionIsSystemOnlyAndValidated(t *testing.T) {
	c := newCheckRig(t)
	for _, a := range c.reg.List() {
		if a.Name == ActionRestartCheck && (!a.ConsoleOnly || a.System == "") {
			t.Fatalf("%+v", a)
		}
	}
	at := time.Now().UTC().Format(time.RFC3339)
	for name, in := range map[string]RestartCheckIn{
		"bad what":  {What: "reboot", At: at},
		"bad at":    {What: "docker", At: "x"},
		"negative":  {What: "docker", At: at, Bad: -1},
		"too large": {What: "docker", At: at, Checked: 10000},
	} {
		if in.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if (RestartCheckIn{What: "docker_connection", At: at, Checked: 3, Healthy: 3}).Validate() != nil {
		t.Error("a good input was refused")
	}
}

// A service whose state is not known yet was not looked at: it is not Bad.
func TestRestartCheckUnknownStateIsNotChecked(t *testing.T) {
	c := newCheckRig(t)
	id, _ := c.svc("a", "running")
	c.svc("b", "running")
	c.routes.State().MarkUnknown(id)
	r := c.run()
	if r.Checked != 1 || r.Healthy != 1 || len(r.Bad) != 0 || len(r.NotChecked) != 1 || r.NotChecked[0].Why != whyUnknown {
		t.Fatalf("%+v", r)
	}
}

func TestRestartCheckDockerDownHasItsOwnFlag(t *testing.T) {
	c := newCheckRig(t)
	c.svc("a", "running")
	c.up = false
	r := c.run()
	if !r.DockerDown || len(r.Bad) != 0 {
		t.Fatalf("%+v", r)
	}
	var in string
	_ = c.st.R.QueryRow(`SELECT target FROM audit_log WHERE action = ? AND phase = 'outcome' ORDER BY id DESC LIMIT 1`, ActionRestartCheck).Scan(&in)
	if in != "docker docker_down" {
		t.Fatalf("%q", in)
	}
}

func TestRestartCheckCountCap(t *testing.T) {
	at := time.Now().UTC().Format(time.RFC3339)
	if (RestartCheckIn{What: "docker", At: at, Bad: 9999}).Validate() != nil || (RestartCheckIn{What: "docker", At: at, Bad: 10000}).Validate() == nil {
		t.Error("the cap is 9999")
	}
}

// An app whose health is Docker's own check is asked, not presumed (plan 0044).
func TestRestartCheckAsksDockersOwnCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		res                    agentops.HealthResult
		err                    error
		healthy, bad, unlooked int
		why                    string
	}{
		"healthy":   {res: agentops.HealthResult{OK: true}, healthy: 1},
		"unhealthy": {res: agentops.HealthResult{Err: "Docker's health check says unhealthy; it runs every 5 s"}, bad: 1, why: "health check failed (its own check says unhealthy)"},
		"starting":  {res: agentops.HealthResult{Err: agentops.HealthStarting + "; it runs every 600 s"}, unlooked: 1, why: "its health check has not finished yet"},
		"none":      {res: agentops.HealthResult{Err: agentops.NoHealthCheck}, bad: 1, why: "health check failed (it has no health check)"},
		"no answer": {err: errors.New("docker is away"), unlooked: 1, why: "its health check could not be read"},
	} {
		c := newCheckRig(t)
		_, container := c.svc("a", HealthContainer)
		var asked []agentops.HealthArgs
		c.ops.healthFn = func(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
			asked = append(asked, a)
			return tc.res, tc.err
		}
		r := c.run()
		if len(asked) != 1 || asked[0].Kind != agentops.KindContainer || asked[0].Target != container {
			t.Errorf("%s: asked %+v", name, asked)
		}
		if r.Healthy != tc.healthy || len(r.Bad) != tc.bad || len(r.NotChecked) != tc.unlooked || r.Checked != tc.healthy+tc.bad {
			t.Errorf("%s: %+v", name, r)
		}
		for _, s := range append(r.Bad, r.NotChecked...) {
			if s.Why != tc.why {
				t.Errorf("%s: %q", name, s.Why)
			}
		}
	}
}
