package deploy

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func TestSetRunOptions(t *testing.T) {
	c := newCfgRig(t)
	set := func(a actions.Actor, run m) (ServiceChangeOut, error) {
		out, err := c.invoke(a, "services.set_run_options", m{"service": "p/web", "run": run})
		if err != nil {
			return ServiceChangeOut{}, err
		}
		return out.(ServiceChangeOut), nil
	}
	run := m{"user": "1000", "working_dir": "/srv", "init": true, "shm_mb": 64, "healthcheck": m{"command": []string{"true"}}}
	out, err := set(adminTok, run)
	if err != nil || out.Service.Run == nil || out.Service.Run.User != "1000" {
		t.Fatalf("%+v %v", out.Service.Run, err)
	}
	// It is frozen into the next deploy, and shown as not deployed until then.
	job := c.deployVia(rigWrite)
	snap, _, _ := c.snapOf(c.deployID(job.Job))
	if snap.Run == nil || snap.Run.ShmMB != 64 || snap.Run.Healthcheck == nil {
		t.Fatalf("%+v", snap.Run)
	}
	for name, bad := range map[string]m{
		"a user with a space": {"user": "a b"},
		"a short interval":    {"healthcheck": m{"command": []string{"true"}, "interval_s": 1}},
		"two kinds of check":  {"healthcheck": m{"command": []string{"true"}, "shell": "true"}},
		"privileged":          {"privileged": true},
	} {
		if _, err := set(adminTok, bad); err == nil {
			t.Error(name, "was accepted")
		}
	}
	if _, err := set(rigWrite, m{"user": "0"}); !errors.Is(err, actions.ErrDenied) {
		t.Error("write scope:", err)
	}
	if _, err := set(actions.MCPActor("1", actions.RoleAdmin), m{"user": "0"}); !errors.Is(err, actions.ErrDenied) {
		t.Error("an AI client:", err)
	}
	if got := c.getService().Run; got == nil || got.User != "1000" {
		t.Errorf("a refusal saved something: %+v", got)
	}
	// Empty goes back to the image's own.
	if out, err := set(adminTok, m{}); err != nil || out.Service.Run != nil {
		t.Fatalf("%+v %v", out.Service.Run, err)
	}
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
	if _, err := set(adminActor(), m{"user": "0"}); err == nil || !strings.Contains(err.Error(), "database") {
		t.Error("a database:", err)
	}
}

// Beside a bind mount, what runs is for a person with a fresh code (the bind rule).
func TestSetRunOptionsBesideABindMount(t *testing.T) {
	g := newVolRig(t)
	open(t, g.r)
	g.create("shop", "api", nil)
	if _, err := g.set("shop/api", bind("/srv/bind/a", "/a", true)); err != nil {
		t.Fatal(err)
	}
	set := func(a actions.Actor, user string) error {
		_, err := callAs[ServiceChangeOut](g.svcRig, a, "services.set_run_options", m{"service": "shop/api", "run": m{"user": user}})
		return err
	}
	if err := set(adminActor(), "app"); err != nil {
		t.Fatal(err)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now().Add(-time.Minute))
	for who, a := range map[string]actions.Actor{"admin token": adminTok, "mcp": actions.MCPActor("1", actions.RoleAdmin), "stale session": stale} {
		var de *actions.DeniedError
		if err := set(a, "root"); !errors.As(err, &de) || (de.Code == "mfa_required") != (who == "stale session") {
			t.Errorf("%s: %v", who, err)
		}
	}
	if got := g.get("shop/api"); got.Run == nil || got.Run.User != "app" {
		t.Errorf("a refused call changed it: %+v", got.Run)
	}
}

// A health check that no gate could pass is refused when it is saved, from both sides.
func TestAHealthCheckNoGateCouldPassIsRefused(t *testing.T) {
	c := newCfgRig(t)
	run := func(interval int) error {
		_, err := c.invoke(adminTok, "services.set_run_options", m{"service": "p/web", "run": m{"healthcheck": m{"shell": "true", "interval_s": interval}}})
		return err
	}
	kind := func(k string) error {
		_, err := c.invoke(adminTok, "services.update", m{"service": "p/web", "health": m{"kind": k}})
		return err
	}
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "600") {
			t.Error(what, err)
		}
	}
	// Under another kind nothing waits for the check, so any interval may be saved.
	if err := run(3600); err != nil {
		t.Fatal(err)
	}
	refused("changing the kind", kind(HealthContainer))
	if err := run(60); err != nil {
		t.Fatal(err)
	}
	if err := kind(HealthContainer); err != nil {
		t.Fatal(err)
	}
	refused("saving the check", run(600))
	if got := c.getService().Run; got == nil || got.Healthcheck.IntervalS != 60 {
		t.Errorf("a refusal saved something: %+v", got)
	}
	// Every 60 s and 3 retries, for a gate that was 60.
	job := c.deployVia(rigWrite)
	snap, _, _ := c.snapOf(c.deployID(job.Job))
	if got := snap.Settings().HealthTimeoutS; got != 240 {
		t.Error(got)
	}
}
