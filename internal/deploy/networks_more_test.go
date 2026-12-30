package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// A move swaps the names of two projects, and a name in a shared network has the project's
// name in it: those members are to be connected again.
func TestANameSwapConnectsSharedNetworksAgain(t *testing.T) {
	m := newMoveRig(t)
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), confirmed("p/web"))
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `INSERT INTO networks(id, server_name, name, created_at) VALUES (40, 'web2', 'mesh', 'x')`)
	mustExec(t, m.st, `INSERT INTO network_members(network_id, service_id) VALUES (40, ?)`, newID)
	mustExec(t, m.st, `UPDATE services SET network_applied_rev = network_rev`)
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}
	if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return m.runner.moveCommit(context.Background(), tx, d) }); err != nil {
		t.Fatal(err)
	}
	if !pendingNow(t, m.st, newID) {
		t.Error("the moved app keeps the name of the old project in the shared network")
	}
}

// What a move says about networks: the ones it joins need a tick, shared ones are left and
// need one, and one of the same name over there is named and not joined.
func TestAMoveSaysWhatItDoesToNetworks(t *testing.T) {
	st, web, db := isoStore(t)
	other := addProject(t, st, "other")
	api := addServiceTo(t, st, other, "api")
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x'), (2, 'back', ?, 'x')`, other)
	mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	mustExec(t, st, `INSERT INTO networks(id, server_name, name, created_at) VALUES (3, NULL, 'mesh', 'x'), (4, 'web2', 'mesh', 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?1), (2, ?2), (3, ?1), (3, ?3)`, web, api, db)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: st}}
	var out MovePlanOut
	if err := d.judgeNetworks(context.Background(), st.R, &out, moveSubject{app: web, projectID: 1, newProject: other, to: "web2", mode: "move"}); err != nil {
		t.Fatal(err)
	}
	ticks := map[string]string{}
	for _, tick := range out.Ticks {
		ticks[tick.Key] = tick.Text
	}
	if !strings.Contains(ticks[tickJoins], "back (with api)") || !strings.Contains(ticks[tickShared], "mesh (with p/db)") {
		t.Errorf("ticks %v", ticks)
	}
	if !strings.Contains(strings.Join(out.Stays, " "), "has one called mesh too, which the app does not join") {
		t.Errorf("stays %q", out.Stays)
	}
}

// The new server is asked while the move is planned, before anything stops.
func TestAMoveAsksTheNewServerWhatItCanKeepApart(t *testing.T) {
	st, web, _ := isoStore(t)
	mustExec(t, st, `UPDATE services SET no_internet = 1 WHERE id = ?`, web)
	for name, c := range map[string]struct {
		f    agentops.Filtering
		want string
	}{
		"an old Docker": {agentops.Filtering{Engine: "25.0.4"}, agentops.MsgDockerTooOld},
		"filtering off": {agentops.Filtering{Engine: "29.0.0", FilterOff: "iptables is off"}, "do not separate anything"},
		"all well":      {agentops.Filtering{Engine: "29.0.0"}, ""},
	} {
		d := &svcDeps{ServiceDeps: ServiceDeps{DB: st, NetLook: func(context.Context, string) (agentops.NetworkSweepResult, error) {
			return agentops.NetworkSweepResult{Filtering: c.f}, nil
		}}}
		var out MovePlanOut
		d.judgeTarget(context.Background(), &out, moveSubject{app: web, to: "web2"})
		if got := strings.Join(out.Blocks, " "); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A separated service that is still on the project network is not called apart.
func TestAContainerOnMoreThanItsSettingsIsNamed(t *testing.T) {
	const inst = "0123456789abcdef0123456789abcdef"
	back := netRow{ID: 1, Name: "back", Project: 1}
	m := &netModel{services: map[int64]*netService{}, networks: []netRow{back, {ID: 2, Name: "front", Project: 1}}}
	s := &netService{ID: 1, Project: 1, Own: []netRow{back}}
	on := func(name string) string { return beyond(inst, s, m, []agentops.NetworkOn{{Name: name, Ours: true}}) }
	if got := on(policy.ProjectNetworkName(inst, 1)); got != "the project network" {
		t.Errorf("%q", got)
	}
	if got := on(policy.OwnNetworkName(inst, 2)); got != "the network front" {
		t.Errorf("%q", got)
	}
	if got := on(policy.OwnNetworkName(inst, 1)); got != "" {
		t.Errorf("as saved: %q", got)
	}
}

// A change saved while a task is being made reaches the task before its first instruction:
// the networks are read between its create and its start.
func TestAChangeSavedWhileATaskIsMadeReachesIt(t *testing.T) {
	g := newSyncRig(t)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapNetworks}
	svc := g.service(t, "web1", "shop", "api")
	task := ctrID(7)
	var asked []string
	g.box.extra = map[string]agent.Handler{
		agent.OpTaskCreate: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			mustExec(t, g.DB, `UPDATE services SET no_internet = 1, network_rev = 1 WHERE id = ?`, svc)
			asked = append(asked, "create")
			return agentops.TaskStartResult{ID: task}, nil
		},
		agent.OpTaskBegin: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			asked = append(asked, "start")
			return agentops.Empty{}, nil
		},
		agent.OpContainerList: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return agentops.ListResult{Containers: []agentops.ListedContainer{}}, nil
		},
		agent.OpTaskList: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return map[string]any{"tasks": []agentops.ListedTask{{ID: task, Task: "1", Service: "1"}}}, nil
		},
		agent.OpProjectNetworkEnsure: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return agentops.ProjectNetworkResult{ID: "p1", Subnet: "10.78.1.0/25"}, nil
		},
		agent.OpNetworkApply: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.NetworkApplyArgs
			_ = json.Unmarshal(raw, &a)
			asked = append(asked, a.Phase+map[bool]string{true: " offline"}[a.NoInternet])
			return agentops.NetworkApplyResult{On: []agentops.NetworkOn{}}, nil
		},
	}
	nets := isoNets(g.DB, &isoOps{})
	sess := g.start(t, "web1")
	ops := nets.Ops(agentops.NewClient(sess), NewProjectNets(ProjectNetsConfig{DB: g.DB, Instance: "0123456789abcdef0123456789abcdef",
		Ops: agentops.NewClient(sess), Remote: true}), "0123456789abcdef0123456789abcdef", "web1")
	ops.Capable = true
	var a agentops.TaskStartArgs
	a.Name, a.ImageID = "sd-shop-api-t1", "sha256:"+strings.Repeat("e", 64)
	a.Spec.Labels = map[string]string{agentops.LabelService: "1", agentops.LabelTask: "1"}
	if _, err := ops.TaskStart(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"create", "connect offline", "disconnect offline", "start"}) {
		t.Errorf("%v", asked)
	}
}
