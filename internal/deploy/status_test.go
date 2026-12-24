package deploy

import (
	"context"
	"slices"
	"strings"
	"testing"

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
	if s := g.wait(job); s != jobs.StateFailed || !strings.Contains(g.jobError(job), "others are missing") {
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
