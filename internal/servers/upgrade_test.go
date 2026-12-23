package servers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

func upgradeEnv(t *testing.T, up func(context.Context, string) (UpgradeOut, error), upg func(string) (time.Time, bool)) *actEnv {
	t.Helper()
	f := newFixture(t)
	al, err := audit.New(f.st, nil, audit.WithClock(f.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e := &actEnv{fixture: f, reg: actions.New(al, nil, actions.WithClock(f.clk.Now))}
	Register(e.reg, Deps{Registry: f.reg, Upgrade: up, Upgrading: upg})
	return e
}

func TestUpgradeAgentIsSessionOnlyAndAdmin(t *testing.T) {
	var calls []string
	e := upgradeEnv(t, func(_ context.Context, n string) (UpgradeOut, error) {
		calls = append(calls, n)
		return UpgradeOut{Name: n, From: "0.1.0", To: "0.2.0"}, nil
	}, nil)
	if _, err := e.fixture.reg.Add(ctx, "web-1", 0, false); err != nil {
		t.Fatal(err)
	}
	low := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeWrite, e.clk.Now().Add(time.Minute))
	for name, a := range map[string]actions.Actor{"write scope": low, "admin token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"mcp": actions.MCPActor("m", actions.RoleAdmin), "webhook": actions.WebhookActor("h", "web-1")} {
		if _, err := e.run(a, "servers.upgrade_agent", `{"name":"web-1"}`); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(calls) != 0 {
		t.Fatal("a refused caller reached the upgrade")
	}
	out, err := e.run(e.fresh(), "servers.upgrade_agent", `{"name":"WEB-1"}`)
	if err != nil || out.(UpgradeOut).To != "0.2.0" || len(calls) != 1 || calls[0] != "web-1" {
		t.Fatalf("%v %v %v", out, err, calls)
	}
	// The input is a name and nothing else (no version, no address).
	if _, err := e.run(e.fresh(), "servers.upgrade_agent", `{"name":"web-1","version":"9.9.9"}`); err == nil {
		t.Error("an extra field was accepted")
	}
	if _, err := e.run(e.fresh(), "servers.upgrade_agent", `{"name":"nope"}`); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}

func TestUpgradeAgentRefusalIsAConflict(t *testing.T) {
	e := upgradeEnv(t, func(context.Context, string) (UpgradeOut, error) {
		return UpgradeOut{}, &UpgradeRefusal{Msg: "a deploy is running on web-1"}
	}, nil)
	e.fixture.reg.Add(ctx, "web-1", 0, false)
	_, err := e.run(e.fresh(), "servers.upgrade_agent", `{"name":"web-1"}`)
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "a deploy is running") {
		t.Errorf("%v", err)
	}
	// Remote servers off: unavailable.
	off := upgradeEnv(t, nil, nil)
	off.fixture.reg.Add(ctx, "web-1", 0, false)
	if _, err := off.run(off.fresh(), "servers.upgrade_agent", `{"name":"web-1"}`); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("off: %v", err)
	}
}
