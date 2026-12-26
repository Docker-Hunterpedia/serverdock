package agentops

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func tableDeps() Deps {
	return Deps{Docker: dockerapi.New("/x"), Instance: testInstance, CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler),
		AdoptFolder: func(p string) (string, error) { return p, nil }}
}

func opNames(t *testing.T, d Deps) []string {
	t.Helper()
	h, err := Handlers(d)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(h))
}

// Deps.PanelOps holds only ops no enrolled server can ask for, so the slim agent, which
// does not pass it, loses nothing; and a remote agent ignores it.
func TestPanelOpsAreTheLocalOnlyOnes(t *testing.T) {
	without := opNames(t, tableDeps())
	d := tableDeps()
	d.PanelOps = PanelOps
	with := opNames(t, d)

	added := 0
	for _, op := range with {
		if slices.Contains(without, op) {
			continue
		}
		added++
		if s, ok := agent.SpecFor(op); !ok || s.RemoteOK || s.EnrolledOK {
			t.Errorf("%s comes with PanelOps but is not local-only", op)
		}
	}
	for _, op := range []string{agent.OpBackupRun, agent.OpBackupVerify, agent.OpBackupRestore,
		agent.OpRestoreTestStart, agent.OpRestoreTestLoad, agent.OpRestoreTestCheck, agent.OpRestoreTestEnd} {
		if !slices.Contains(with, op) || slices.Contains(without, op) {
			t.Errorf("%s must come with PanelOps and only with it", op)
		}
	}
	if added == 0 || len(with) != len(without)+added {
		t.Errorf("PanelOps took an op away: %v, without it %v", with, without)
	}
	// Nothing is left in the table without it that an enrolled server could not ask for.
	for _, op := range without {
		if s, ok := agent.SpecFor(op); !ok || !s.EnrolledOK {
			t.Errorf("%s is served without PanelOps and no enrolled server can ask for it", op)
		}
	}

	d.Remote, d.AdoptFolder = true, nil
	remote := opNames(t, d)
	d.PanelOps = nil
	if got := opNames(t, d); !slices.Equal(remote, got) {
		t.Errorf("a remote agent's table changed with PanelOps: %v, without %v", remote, got)
	}
}

type (
	allProxy struct {
		RouteApplier
		DNS01Source
	}
	allTunnel   struct{ TunnelRunner }
	allBuilder  struct{ BuildKit }
	allUpgrade  struct{ Upgrader }
	allIdentity struct{ IdentityRenewer }
)

// An enrolled server with everything wired serves every op the protocol gives it, with no
// PanelOps.
func TestEnrolledTableIsComplete(t *testing.T) {
	guard := fakeGuard{own: map[string]agent.Handler{}}
	for _, op := range guardOps {
		guard.own[op] = func(context.Context, json.RawMessage, *agent.Out) (any, error) { return nil, nil }
	}
	d := tableDeps()
	d.Remote, d.AdoptFolder, d.DockerPage = true, nil, DockerPageClean
	d.Proxy, d.ProxyFacts, d.Tunnel, d.Guard = allProxy{}, ProxyFacts{On: true}, allTunnel{}, guard
	d.Builder, d.Upgrade, d.Identity, d.SiteCerts = allBuilder{}, allUpgrade{}, allIdentity{}, fakeSiteCerts{}
	served := opNames(t, d)
	for _, s := range agent.Specs() {
		if s.EnrolledOK && !slices.Contains(served, s.Name) {
			t.Errorf("an enrolled agent has no handler for %s", s.Name)
		}
	}
}
