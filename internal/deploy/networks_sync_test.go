package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0053 D4: the reconciler of a connected server applies a service's networks before it
// starts its stopped container, and an agent that cannot do that starts nothing that is to
// be separated.
func TestAConnectedServersResyncAppliesBeforeItStarts(t *testing.T) {
	for _, capable := range []bool{true, false} {
		t.Run(map[bool]string{true: "capable agent", false: "old agent"}[capable], func(t *testing.T) {
			g := newSyncRig(t)
			svc := g.service(t, "web1", "shop", "api")
			mustExec(t, g.DB, `UPDATE services SET no_internet = 1, network_rev = 1 WHERE id = ?`, svc)
			said := make(chan string, 8)
			nets := NewNets(NetsConfig{DB: g.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Host:  NetHosts{DB: g.DB, Resolver: g.res, Servers: g.Reg, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}.Host,
				Alert: func(_, why string) { said <- why }})
			t.Cleanup(nets.Close)
			g.ss.cfg.Nets = nets
			g.box.caps = []string{agent.CapDeploy, agent.CapProxy}
			if capable {
				g.box.caps = append(g.box.caps, agent.CapNetworks)
			}
			g.box.extra = map[string]agent.Handler{
				agent.OpProjectNetworkEnsure: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
					return agentops.ProjectNetworkResult{ID: "p1", Subnet: "10.78.1.0/25"}, nil
				},
				agent.OpNetworkApply: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
					var a agentops.NetworkApplyArgs
					_ = json.Unmarshal(raw, &a)
					g.box.note("apply:" + a.Phase + map[bool]string{true: ":offline"}[a.NoInternet])
					return agentops.NetworkApplyResult{On: []agentops.NetworkOn{}}, nil
				},
				agent.OpNetworkSweep: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
					return agentops.NetworkSweepResult{Members: []agentops.NetworkMember{}}, nil
				},
				agent.OpTaskList: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
					return map[string]any{"tasks": []any{}}, nil
				},
			}
			// A stop-first gap: the old version is stopped, the failed new one runs.
			d2 := g.deploy2(t, svc, "failed", false)
			g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "exited"}, {id: ctrID(2), svc: svc, dep: d2, att: 1, state: "running"}}
			g.start(t, "web1")
			nets.Wait()
			ops := g.box.ops()
			start := g.box.indexOf("start:" + ctrID(1)[:4])
			if capable {
				connect, off := g.box.indexOf("apply:connect:offline"), g.box.indexOf("apply:disconnect:offline")
				if start < 0 || connect < 0 || off < connect || start < off {
					t.Fatalf("the networks are not applied before the start: %v", ops)
				}
				return
			}
			if start >= 0 || slices.ContainsFunc(ops, func(s string) bool { return strings.HasPrefix(s, "apply:") }) {
				t.Fatalf("an old agent started it: %v", ops)
			}
			select {
			case why := <-said:
				if !strings.Contains(why, "too old for networks") {
					t.Errorf("said %q", why)
				}
			default:
				t.Error("nothing was said")
			}
		})
	}
}
