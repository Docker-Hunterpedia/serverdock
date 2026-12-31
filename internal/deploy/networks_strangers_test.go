package deploy

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const isoInstance = "0123456789abcdef0123456789abcdef"

// A service that the server lists on a network the settings do not put it in (joined by
// hand) is never part of a "No": the services it may reach that way are in doubt.
func TestAContainerJoinedByHandIsNotPromisedApart(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (2, 'mon', 'x')`)
	proxy := addServiceTo(t, st, 2, "proxy")
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?)`, db)
	mustExec(t, st, `UPDATE services SET network_rev = 1, network_applied_rev = 1 WHERE id = ?`, db)
	member := func(s int64) agentops.NetworkMember {
		return agentops.NetworkMember{Network: policy.OwnNetworkName(isoInstance, 1), Container: "c", Service: strconv.FormatInt(s, 10)}
	}
	ops := &isoOps{services: []int64{web, db}}
	a := &netActions{NetworkDeps: NetworkDeps{Nets: isoNets(st, ops), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	view := func() (ProjectNetworksOut, map[string]NetworkServiceView) {
		out, err := a.read(context.Background(), true, ProjectNetworksIn{Project: "p"})
		if err != nil {
			t.Fatal(err)
		}
		by := map[string]NetworkServiceView{}
		for _, s := range out.Services {
			by[s.Name] = s
		}
		return out, by
	}
	ops.members = []agentops.NetworkMember{member(db)}
	if out, by := view(); out.Doubt != "" || by["web"].Doubt != "" || by["db"].Doubt != "" || len(by["web"].Warnings) != 0 {
		t.Fatalf("as the settings say: %+v", out)
	}
	// web, of the same project, has no network setting at all.
	ops.members = []agentops.NetworkMember{member(db), member(web)}
	if _, by := view(); !strings.Contains(by["web"].Doubt, "back") || !slices.ContainsFunc(by["web"].Warnings, func(w string) bool { return strings.Contains(w, "back") }) {
		t.Errorf("web joined by hand: %+v", by["web"])
	}
	// A service of another project: the members here are the ones it reaches.
	ops.members = []agentops.NetworkMember{member(db), member(proxy)}
	if _, by := view(); !strings.Contains(by["db"].Doubt, "mon/proxy") || by["web"].Doubt != "" ||
		!slices.ContainsFunc(by["db"].Warnings, func(w string) bool { return strings.Contains(w, "mon/proxy") }) {
		t.Errorf("another project's service: %+v", by)
	}
	// The agent's list is cut off at its cap: what is not in it is not known.
	ops.members = slices.Repeat([]agentops.NetworkMember{member(db)}, agentops.MaxSweepMembers)
	if out, _ := view(); out.Doubt == "" {
		t.Error("a full list was taken as all there is")
	}
}

// An adoption or a move holds an app: a change that names it from another project, or that
// removes a shared network it is in, names it to the guards.
func TestNetworkChangesNameEveryAppTheyTouch(t *testing.T) {
	st, _, _ := isoStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (2, 'mon', 'x')`)
	proxy := addServiceTo(t, st, 2, "proxy")
	mustExec(t, st, `INSERT INTO networks(id, name, created_at) VALUES (5, 'shared', 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (5, ?)`, proxy)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: st}}
	for name, in := range map[string]struct {
		action string
		in     any
	}{
		"join":   {"networks.save", map[string]any{"project": "p", "join": []any{map[string]any{"network": 5, "project": "mon", "service": "proxy"}}}},
		"leave":  {"networks.save", map[string]any{"project": "p", "leave": []any{map[string]any{"network": 5, "project": "mon", "service": "proxy"}}}},
		"delete": {"networks.shared_delete", map[string]any{"network": 5}},
	} {
		got, err := d.actionServices(context.Background(), in.action, in.in)
		if err != nil || !slices.Contains(got, proxy) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// goneTask is a task that ended between the list and the first call for it.
type goneTask struct {
	*isoOps
	listed int
}

func (o *goneTask) TaskList(context.Context) ([]agentops.ListedTask, error) {
	o.listed++
	if o.listed > 1 {
		return nil, nil
	}
	return []agentops.ListedTask{{ID: "task1", Service: strconv.FormatInt(o.services[0], 10)}}, nil
}

func (o *goneTask) NetworkApply(ctx context.Context, a agentops.NetworkApplyArgs) (agentops.NetworkApplyResult, error) {
	if a.Container == "task1" {
		return agentops.NetworkApplyResult{}, &agent.OpError{Code: agent.CodeNotFound}
	}
	return o.isoOps.NetworkApply(ctx, a)
}

func TestATaskThatEndedDoesNotHoldUpASeparation(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `UPDATE services SET no_internet = 1, network_rev = 1 WHERE id = ?`, db)
	ops := &goneTask{isoOps: &isoOps{services: []int64{db, web}}}
	n := NewNets(NetsConfig{DB: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Host: func(context.Context, string) (NetHost, error) {
		return NetHost{Ops: ops, Instance: isoInstance, Remote: true,
			Projects: NewProjectNets(ProjectNetsConfig{DB: st, Instance: isoInstance, Ops: ops, Docker: poolDocker{}, Remote: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})}, nil
	}})
	t.Cleanup(n.Close)
	n.Settle(context.Background(), "", db)
	if pendingNow(t, st, db) {
		t.Error("held up by a task that is not there any more")
	}
}

// A stop-first deploy whose networks cannot be made ends before anything is stopped, and
// says why in ServerDock's words.
func TestNetworksThatCannotBeMadeLeaveTheOldVersionRunning(t *testing.T) {
	for name, c := range map[string]struct {
		ops  *isoOps
		old  string // why the server cannot
		want string
	}{
		"no range":  {ops: &isoOps{offErr: &agent.OpError{Code: agent.CodeConflict, Msg: "no free range for the network without internet"}}, want: "no free range"},
		"old agent": {ops: &isoOps{}, old: "update the agent on that server", want: "update the agent"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			old := g.live(g.svc, 1, "10.250.0.2")
			oldID := g.containerOf(old).id
			mustExec(t, g.st, `UPDATE services SET no_internet = 1, network_rev = 1 WHERE id = ?`, g.svc)
			n := isoNets(g.st, c.ops)
			if c.old != "" {
				host := n.cfg.Host
				n.cfg.Host = func(ctx context.Context, server string) (NetHost, error) {
					h, err := host(ctx, server)
					h.Unsupported = c.old
					return h, err
				}
			}
			g.runner.cfg.Nets = n
			t.Cleanup(n.Close)
			g.start(false)
			d, job := g.deploy(g.svc, stopFirstMod)
			g.wait(job)
			if !g.ops.find(oldID).running {
				t.Error("the old version was stopped")
			}
			if row := fmt.Sprintf("%+v", g.row(d)); !strings.Contains(row, c.want) || strings.Contains(row, "Docker did not answer") {
				t.Errorf("the reason: %s", row)
			}
		})
	}
}

func TestOurOwnRefusalIsNotCalledDockersSilence(t *testing.T) {
	err := &refusedStart{msg: "update the agent on that server"}
	if got := (&run{}).opText(fmt.Errorf("start: %w", err), "Docker did not answer"); got != err.msg {
		t.Errorf("%q", got)
	}
}

// Without room nothing is saved, on a connected server too.
func TestNoRoomIsRefusedBeforeSaving(t *testing.T) {
	st, _, _ := isoStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := &isoOps{full: true}
	a := &netActions{NetworkDeps: NetworkDeps{Nets: isoNets(st, ops), Log: log}}
	h, _, err := a.host(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*draft){
		"a network": func(d *draft) { d.created = append(d.created, netRow{ID: -1, Project: 1, Name: "back"}) },
		"no internet": func(d *draft) {
			for id := range d.m.services {
				d.offline[id] = true
			}
		},
	} {
		m, err := loadNetModel(context.Background(), st.R, "")
		if err != nil {
			t.Fatal(err)
		}
		d := newDraft(m)
		change(d)
		if _, err := a.commit(context.Background(), h, "", d, d.changes()); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	var n int
	if err := st.R.QueryRow(`SELECT (SELECT count(*) FROM networks) + (SELECT count(*) FROM services WHERE no_internet = 1)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("saved all the same: %d %v", n, err)
	}
}
