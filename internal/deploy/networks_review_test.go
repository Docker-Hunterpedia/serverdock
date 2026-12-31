package deploy

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// What the agent is asked is what the settings say: no internet, the own network by the
// short name, a shared one only by the long name.
func TestTheAgentIsAskedForExactlyWhatIsSet(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x'), (2, 'mesh', NULL, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?1), (2, ?1), (2, ?2)`, web, db)
	mustExec(t, st, `UPDATE services SET no_internet = 1 WHERE id = ?`, web)
	ops := &isoOps{services: []int64{web}}
	if failed := isoNets(st, ops).Apply(context.Background(), "", []int64{web}); len(failed) != 0 {
		t.Fatalf("%v", failed)
	}
	if len(ops.applied) != 2 {
		t.Fatalf("%+v", ops.applied)
	}
	for _, a := range ops.applied {
		var got []string
		for _, j := range a.Networks {
			got = append(got, j.Name[strings.LastIndex(j.Name, "-")+1:]+"="+j.Alias)
		}
		slices.Sort(got)
		if !a.NoInternet || !slices.Equal(got, []string{"n1=web", "n2=web.p.internal"}) {
			t.Errorf("%s: no internet %v, networks %v", a.Phase, a.NoInternet, got)
		}
	}
}

// A resync keeps the networks that have a row, and brings back a container that is on one
// of them although its service has no settings any more.
func TestARepairKeepsWhatHasARowAndTakesStraysBack(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (7, 'back', 1, 'x')`)
	ops := &isoOps{services: []int64{web, db}, members: []agentops.NetworkMember{{Network: "serverdock-01234567-n3", Service: strconv.FormatInt(db, 10)}}}
	isoNets(st, ops).Repair(context.Background(), "")
	if len(ops.swept) != 1 || !slices.Equal(ops.swept[0], []int64{7}) {
		t.Errorf("kept %v", ops.swept)
	}
	if !slices.Contains(ops.calls, "disconnect c"+strconv.FormatInt(db, 10)) || slices.Contains(ops.calls, "disconnect c"+strconv.FormatInt(web, 10)) {
		t.Errorf("calls %v", ops.calls)
	}
}

// A sweep waits while networks are being made: it must not remove one whose row it did not
// read.
func TestASweepWaitsForNetworksBeingMade(t *testing.T) {
	st, _, _ := isoStore(t)
	ops := &isoOps{}
	n := isoNets(st, ops)
	unlock, err := n.ranges(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { n.Sweep(context.Background(), ""); close(done) }()
	select {
	case <-done:
		t.Fatal("swept while a network was being made")
	case <-time.After(100 * time.Millisecond):
	}
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (5, 'new', 1, 'x')`)
	unlock()
	<-done
	if len(ops.swept) != 1 || !slices.Equal(ops.swept[0], []int64{5}) {
		t.Errorf("kept %v", ops.swept)
	}
}

// A pooler is applied only when it has what its database has now.
func TestAPoolerIsPendingWhenItsDatabaseChanged(t *testing.T) {
	st, pooler, db := isoStore(t)
	mustExec(t, st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, db)
	mustExec(t, st, `INSERT INTO db_poolers(service_id, database_id, mode, pool_size, max_clients, created_at) VALUES (?, ?, 'transaction', 10, 100, 'x')`, pooler, db)
	mustExec(t, st, `UPDATE services SET network_rev = 2, network_applied_rev = 2 WHERE id = ?`, db)
	mustExec(t, st, `UPDATE services SET network_rev = 1, network_applied_rev = 1 WHERE id = ?`, pooler)
	m, err := loadNetModel(context.Background(), st.R, "")
	if err != nil {
		t.Fatal(err)
	}
	if !m.services[pooler].pending() {
		t.Error("shown as applied with the database's older settings")
	}
	n := isoNets(st, &isoOps{services: []int64{pooler}})
	n.Settle(context.Background(), "", pooler)
	var applied int
	if err := st.R.QueryRow(`SELECT network_applied_rev FROM services WHERE id = ?`, pooler).Scan(&applied); err != nil || applied != 2 {
		t.Errorf("applied %d %v", applied, err)
	}
}

// A change of a pooler's own networks is refused with the reason: it follows its database.
func TestAPoolersNetworksCannotBeSet(t *testing.T) {
	st, pooler, db := isoStore(t)
	mustExec(t, st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')`, db)
	mustExec(t, st, `INSERT INTO db_poolers(service_id, database_id, mode, pool_size, max_clients, created_at) VALUES (?, ?, 'transaction', 10, 100, 'x')`, pooler, db)
	m, err := loadNetModel(context.Background(), st.R, "")
	if err != nil {
		t.Fatal(err)
	}
	s := m.services[pooler]
	if _, err := (&draft{m: m}).service(s.ProjectName, s.Name); err == nil || !strings.Contains(err.Error(), "database's networks") {
		t.Errorf("%v", err)
	}
}

// After a deploy that went live, "not applied yet" ends.
func TestADeploySettlesPendingNetworks(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET no_internet = 1, network_rev = 1 WHERE id = ?`, g.svc)
	ops := &isoOps{services: []int64{g.svc}}
	g.runner.cfg.Nets = isoNets(g.st, ops)
	t.Cleanup(g.runner.cfg.Nets.Close)
	g.start(false)
	_, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s", s)
	}
	if pendingNow(t, g.st, g.svc) {
		t.Errorf("still pending, asked %v", ops.calls)
	}
}

// A repair asked for by an event handler or a sync does not block it, runs one at a time,
// and ends at shutdown.
func TestRepairSoonDoesNotBlock(t *testing.T) {
	st, _, _ := isoStore(t)
	release := make(chan struct{})
	runs := make(chan struct{}, 16)
	n := NewNets(NetsConfig{DB: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Host: func(ctx context.Context, _ string) (NetHost, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("no bound")
		}
		runs <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return NetHost{}, context.Canceled
	}})
	for range 5 {
		n.RepairSoon("web1")
	}
	<-runs
	close(release)
	n.Wait()
	if got := len(runs); got != 1 {
		t.Errorf("%d more runs, want one for what was asked meanwhile", got)
	}
	n.Close()
	n.RepairSoon("web1")
	n.Wait()
	if len(runs) != 1 {
		t.Error("ran after Close")
	}
}

// An agent too old for networks: a task of a service that is to be separated is not even
// created.
func TestAnOldAgentStartsNoTaskOfASeparatedService(t *testing.T) {
	st, web, _ := isoStore(t)
	mustExec(t, st, `UPDATE services SET no_internet = 1 WHERE id = ?`, web)
	o := isoNets(st, &isoOps{}).Ops(nil, nil, "0123456789abcdef0123456789abcdef", "web1")
	var a agentops.TaskStartArgs
	a.Spec.Labels = map[string]string{agentops.LabelService: strconv.FormatInt(web, 10)}
	a.Spec.Image = "x"
	_, err := o.TaskStart(context.Background(), a) // the nil client would panic if it were asked
	if err == nil || !strings.Contains(err.Error(), "too old for networks") {
		t.Fatal(err)
	}
}

type poolDocker struct{ used []dockerapi.NetworkSubnet }

func (d poolDocker) NetworkSubnets(context.Context) ([]dockerapi.NetworkSubnet, error) {
	return d.used, nil
}

// D3: a --project-pool with no room is refused before anything is stored.
func TestATooSmallProjectPoolIsRefusedBeforeSaving(t *testing.T) {
	st, web, _ := isoStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	ops := &isoOps{services: []int64{web}}
	var pool netip.Prefix
	n := NewNets(NetsConfig{DB: st, Log: log, Host: func(context.Context, string) (NetHost, error) {
		return NetHost{Ops: ops, Instance: "0123456789abcdef0123456789abcdef",
			Projects: NewProjectNets(ProjectNetsConfig{DB: st, Instance: "0123456789abcdef0123456789abcdef", Ops: ops, Docker: poolDocker{}, Pool: pool, Log: log, Host: func(string) ([]Used, error) { return nil, nil }})}, nil
	}})
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: n, Log: log})
	admin := actions.UserActor("a", actions.RoleAdmin, actions.ScopeAdmin, time.Now())
	create := func(name string) error {
		_, err := reg.Invoke(context.Background(), admin, "networks.save", []byte(`{"project":"p","create":[{"name":"`+name+`"}]}`), actions.Options{})
		return err
	}
	pool = netip.MustParsePrefix("10.10.0.0/26") // no /25 at all
	if err := create("back"); err == nil || !strings.Contains(err.Error(), "--project-pool") {
		t.Fatalf("saved: %v", err)
	}
	var rows int
	if err := st.R.QueryRow(`SELECT count(*) FROM networks`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d rows %v", rows, err)
	}
	pool = netip.MustParsePrefix("10.10.0.0/23") // four /25: one is kept for a new project
	if got := ownReserve(pool); got != 1 {
		t.Errorf("reserve %d", got)
	}
	if err := create("back"); err != nil {
		t.Errorf("a small pool with room: %v", err)
	}
}

// A server that does not answer is not asked once for every container.
func TestASilentServerIsAskedOnce(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `UPDATE services SET network_rev = 1 WHERE id IN (?, ?)`, web, db)
	ops := &isoOps{services: []int64{web, db}, silent: true}
	failed := isoNets(st, ops).Apply(context.Background(), "", []int64{web, db})
	if len(ops.calls) != 1 || failed[web] == nil || failed[db] == nil {
		t.Errorf("calls %v, failed %v", ops.calls, failed)
	}
}
