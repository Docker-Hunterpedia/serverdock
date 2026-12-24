package deploy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func TestAServiceOfSeveralContainersRunsOnlyWhenAllDo(t *testing.T) {
	g := newRRig(t)
	ids := g.deployedFour()
	get := func() ServiceOut {
		out, err := g.invoke(rigWrite, "services.get", m{"service": "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ServiceOut)
	}
	states := func(s ServiceOut) (out []string) {
		for _, i := range s.Instances {
			out = append(out, i.Name+" "+i.State)
		}
		return out
	}
	s := get()
	if s.State != ServiceRunning || s.ContainersWanted != 4 || s.ContainersRunning == nil || *s.ContainersRunning != 4 {
		t.Fatalf("%s %d %v %v", s.State, s.ContainersWanted, s.ContainersRunning, states(s))
	}
	track := func(id, state string) {
		for _, c := range g.routes.State().snapshot() {
			if c.ID == id {
				c.State = state
				g.routes.Track(c)
			}
		}
	}
	track(ids[0], "exited")
	s = get()
	if s.State != ServiceExited || *s.ContainersRunning != 3 || len(slices.DeleteFunc(states(s), func(v string) bool { return !strings.HasSuffix(v, " exited") })) != 1 {
		t.Fatalf("%s %v", s.State, states(s))
	}
	if err := g.routes.RemoveContainer(context.Background(), ids[0]); err != nil {
		t.Log(err)
	}
	s = get()
	if s.State != ServiceMissing || *s.ContainersRunning != 3 || len(s.Instances) != 4 {
		t.Fatalf("%s %v", s.State, states(s))
	}
	want := []string{"web.1", "web.2", "web.3", "worker.1"}
	var names []string
	for _, i := range s.Instances {
		names = append(names, i.Name)
	}
	if !slices.Equal(names, want) {
		t.Fatal(names)
	}
}

func TestARestartWithAMissingContainerSaysSo(t *testing.T) {
	g := newRRig(t)
	ids := g.deployedFour()
	g.ops.mu.Lock()
	delete(g.ops.cs, ids[2])
	g.ops.mu.Unlock()
	mustExec(t, g.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionPreviousDown, g.svc)
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateFailed || !strings.Contains(g.jobError(job), "missing, use Redeploy") {
		t.Fatal(s, g.jobError(job))
	}
	if g.attentionOf().String != AttentionPreviousDown {
		t.Error("the flag was cleared while a container is missing")
	}
}

func TestResyncKeepsTheFlagUntilEveryContainerRuns(t *testing.T) {
	g := newShapeRig(t)
	_, ids := g.liveFour(g.svc)
	mustExec(t, g.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionPreviousDown, g.svc)
	g.ops.mu.Lock()
	missing := g.ops.cs[ids[2]]
	delete(g.ops.cs, ids[2])
	g.ops.mu.Unlock()
	g.resync(true)
	if g.attention(g.svc) != AttentionPreviousDown {
		t.Fatal("cleared with 3 of 4 containers")
	}
	g.ops.mu.Lock()
	g.ops.cs[ids[2]] = missing
	g.ops.mu.Unlock()
	g.resync(false)
	if a := g.attention(g.svc); a != "" {
		t.Error("still flagged with all four running:", a)
	}
}

// A worker that runs is not the app serving: with every web copy down the flag stays and a
// failed deploy's app_safe is not raised. The process comes from the recorded address, not
// from the container's label, which an older agent does not set.
func TestAWorkerAloneIsNotTheAppServing(t *testing.T) {
	g := newShapeRig(t)
	_, ids := g.liveFour(g.svc)
	mustExec(t, g.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionPreviousDown, g.svc)
	d, _ := g.deploy(g.svc, web3)
	mustExec(t, g.st, `UPDATE deploys SET status = 'failed', app_safe = 'unknown', reason_code = 'interrupted', finished_at = ? WHERE id = ?`, jobs.FormatTime(time.Now()), d)
	g.stopContainers(ids[:3]...)
	g.ops.startErrFn = func(id string) error {
		if id != ids[3] {
			return &agent.OpError{Code: agent.CodeDocker, Msg: "no"}
		}
		return nil
	}
	g.resync(true)
	if a := g.attention(g.svc); a != AttentionPreviousDown {
		t.Errorf("flag: %q", a)
	}
	if row := g.row(d); row.appSafe == AppSafeYes {
		t.Error("app_safe says yes with only the worker running")
	}
	rn := &run{r: g.runner, jobCtx: context.Background(), svc: svcInfo{id: g.svc, hasActive: true, activeDeploy: g.activeOf(g.svc)}}
	if rn.activeServing() {
		t.Error("only the worker runs, and the old version is said to serve")
	}
}

func (r *recRig) activeOf(svc int64) (d int64) {
	if err := r.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&d); err != nil {
		r.t.Fatal(err)
	}
	return d
}

// A restart says which containers it could not restart; with no web copy it fails untouched.
func TestARestartNamesTheMissingCopies(t *testing.T) {
	g := newRRig(t)
	ids := g.deployedFour()
	webs := map[string]string{}
	for _, c := range g.containersOfLive(g.svc) {
		webs[c.name] = c.id
	}
	restarted := 0
	g.ops.restartFn = func(*fcont, int) error { restarted++; return nil }
	g.ops.mu.Lock()
	for name, id := range webs {
		if strings.HasSuffix(name, "-i2") {
			delete(g.ops.cs, id)
		}
	}
	g.ops.mu.Unlock()
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateFailed || !strings.Contains(g.jobError(job), "restarted 3 of 4 containers; web.2 is missing, use Redeploy") {
		t.Fatal(s, g.jobError(job))
	}
	// Only the worker is left.
	g.ops.mu.Lock()
	for name, id := range webs {
		if !strings.HasSuffix(name, "-i4") {
			delete(g.ops.cs, id)
		}
	}
	g.ops.mu.Unlock()
	restarted = 0
	job = g.restartJob()
	if s := g.wait(job); s != jobs.StateFailed || restarted != 0 || !strings.Contains(g.jobError(job), "container is missing") {
		t.Fatal(s, restarted, g.jobError(job), len(ids))
	}
}

func (g *rrig) containersOfLive(svc int64) map[string]*fcont {
	g.t.Helper()
	var d int64
	if err := g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&d); err != nil {
		g.t.Fatal(err)
	}
	return g.containersOf(d)
}

// While a restart runs the service says which container it is at and which copy rests, and the
// job's recorded budget covers every container and the drain of each web copy.
func TestARestartShowsWhereItIs(t *testing.T) {
	g := newRRig(t)
	g.deployedFour()
	var seen []string
	g.ops.restartFn = func(*fcont, int) error {
		out, err := g.invoke(rigWrite, "services.get", m{"service": "p/web"})
		if err != nil {
			return err
		}
		s := out.(ServiceOut)
		if s.Restart == nil {
			seen = append(seen, "none")
			return nil
		}
		line := fmt.Sprintf("%d/%d", s.Restart.Container, s.Restart.Of)
		for _, i := range s.Instances {
			if i.Visitors == VisitorsResting {
				line += " " + i.Name
			}
		}
		seen = append(seen, line)
		return nil
	}
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.jobError(job))
	}
	if len(seen) != 4 || !strings.HasPrefix(seen[0], "1/4 web.") || seen[3] != "4/4" {
		t.Error(seen)
	}
	var timeout, grace, health, drain int
	if err := g.st.R.QueryRow(`SELECT j.timeout_s, s.stop_grace_s, s.health_timeout_s, s.drain_s FROM jobs j, services s WHERE j.id = ? AND s.id = ?`, job, g.svc).Scan(&timeout, &grace, &health, &drain); err != nil {
		t.Fatal(err)
	}
	if want := 4*jobs.RestartTimeoutSeconds(grace, health) + 3*drain; timeout != want {
		t.Errorf("budget %d, want %d", timeout, want)
	}
	out, err := g.invoke(rigWrite, "services.get", m{"service": "p/web"})
	if err != nil || out.(ServiceOut).Restart != nil {
		t.Error("the restart is still shown", err)
	}
}
