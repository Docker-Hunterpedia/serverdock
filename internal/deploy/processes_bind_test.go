package deploy

import (
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A worker's command reads the bind mounts as the start command does: a new or changed one
// asks who is there (plan 0005, QM3b-11).
func TestSetProcessesGoesThroughTheBindGate(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	proc := func(name string, argv ...string) m {
		return m{"name": name, "command": argv, "replicas": 1, "health": m{"kind": "running", "timeout_s": 30, "passes": 1}}
	}
	set := func(a actions.Actor, in m) error {
		in["service"] = "shop/api"
		_, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_processes", in)
		return err
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now().Add(-time.Minute))
	// Without a bind mount a token sets what it likes. The person who then adds one is asked
	// for the code, and a token cannot add one.
	if err := set(adminTok, m{"processes": []m{proc("worker", "work")}}); err != nil {
		t.Fatal(err)
	}
	for who, a := range map[string]actions.Actor{"admin token": adminTok, "stale session": stale} {
		_, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_volumes", m{"service": "shop/api", "volumes": []any{bind("/srv/bind/a", "/a", true)}})
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("set_volumes as %s: %v", who, err)
		}
	}
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true)); err != nil {
		t.Fatal(err)
	}
	other := m{"name": "worker", "command": []string{"work"}, "replicas": 1, "health": m{"kind": "running", "timeout_s": 60, "passes": 2}}
	for what, in := range map[string]m{
		"another command": {"processes": []m{proc("worker", "cat", "/a/key")}},
		"a second worker": {"processes": []m{proc("worker", "work"), proc("spy", "work")}},
		"a renamed one":   {"processes": []m{proc("spy", "work")}},
	} {
		for who, a := range map[string]actions.Actor{"admin token": adminTok, "stale session": stale} {
			err := set(a, clone(in))
			var de *actions.DeniedError
			if !errors.As(err, &de) || (de.Code == "mfa_required") != (who == "stale session") {
				t.Errorf("%s as %s: %v", what, who, err)
			}
		}
	}
	if got := g.get("shop/api").Processes; len(got) != 1 || got[0].Name != "worker" || got[0].Command[0] != "work" {
		t.Fatalf("a refused call changed the processes to %+v", got)
	}
	// What runs nothing new stays as it was: copies, the same command again, the timings of
	// the check, a removal.
	for what, in := range map[string]m{
		"the web copies":   {"replicas": 1},
		"the same command": {"processes": []m{proc("worker", "work")}},
		"other timings":    {"processes": []m{other}},
	} {
		if err := set(adminTok, in); err != nil {
			t.Errorf("%s by a token: %v", what, err)
		}
	}
	// Last: after it the worker is new for the others.
	if err := set(adminTok, m{"processes": []m{}}); err != nil {
		t.Errorf("a removal by a token: %v", err)
	}
	// A removed process that comes back is new.
	if err := set(adminTok, m{"processes": []m{proc("worker", "work")}}); err == nil {
		t.Error("a token added a removed process again")
	}
	if err := set(adminActor(), m{"processes": []m{proc("worker", "cat", "/a/key")}}); err != nil {
		t.Fatalf("with fresh two-factor: %v", err)
	}
	// A token may still deploy what a person saved.
	if _, err := callAs[DeployOut](g.svcRig, adminTok, "services.deploy", m{"service": "shop/api"}); err != nil {
		t.Errorf("deploy by a token: %v", err)
	}
}

func clone(in m) m {
	out := m{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
