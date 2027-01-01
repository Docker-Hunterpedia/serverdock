package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// isoOps records what is asked of the agent; failOn names a container whose connect fails.
type isoOps struct {
	NetOps
	services []int64
	calls    []string
	failOn   string
	during   func()
	// unfiltered and on are what the server answers when it is read.
	filter agentops.Filtering
	on     []agentops.NetworkOn
	onBy   map[string][]agentops.NetworkOn // by container, over on
	// applied is every apply's arguments, swept every sweep's keep list; members is what a
	// sweep reports.
	applied []agentops.NetworkApplyArgs
	swept   [][]int64
	members []agentops.NetworkMember
	silent  bool // the server does not answer
	// full: no range is left; offErr: the bridge without internet cannot be made.
	full   bool
	offErr error
	// deploy labels the containers with a deploy and says they run (the restore tests).
	deploy map[int64]int64
}

func (o *isoOps) ContainerList(context.Context) (agentops.ListResult, error) {
	var out agentops.ListResult
	for _, id := range o.services {
		c := agentops.ListedContainer{ID: "c" + strconv.FormatInt(id, 10)}
		c.Labels.Service = strconv.FormatInt(id, 10)
		if d := o.deploy[id]; d > 0 {
			c.Labels.Deploy = strconv.FormatInt(d, 10)
		}
		out.Containers = append(out.Containers, c)
	}
	return out, nil
}
func (o *isoOps) ContainerInspect(_ context.Context, id string) (agentops.ContainerState, error) {
	return agentops.ContainerState{Owned: o.deploy != nil, Running: o.deploy != nil}, nil
}
func (o *isoOps) TaskList(context.Context) ([]agentops.ListedTask, error) { return nil, nil }
func (o *isoOps) OwnNetworkEnsure(_ context.Context, a agentops.OwnNetworkArgs) (agentops.ProjectNetworkResult, error) {
	return agentops.ProjectNetworkResult{Subnet: "10.9." + a.Name[len(a.Name)-1:] + ".0/25"}, nil // one range each
}
func (o *isoOps) NetworkApply(_ context.Context, a agentops.NetworkApplyArgs) (agentops.NetworkApplyResult, error) {
	o.calls = append(o.calls, a.Phase+" "+a.Container)
	o.applied = append(o.applied, a)
	if o.during != nil {
		o.during()
		o.during = nil
	}
	if o.silent {
		return agentops.NetworkApplyResult{}, context.DeadlineExceeded
	}
	if a.Phase == agentops.PhaseConnect && a.Container == o.failOn {
		return agentops.NetworkApplyResult{}, errors.New("docker said no")
	}
	if on, ok := o.onBy[a.Container]; ok {
		return agentops.NetworkApplyResult{On: on}, nil
	}
	// Without an answer of the test's own, a read says what was last applied.
	if a.Phase == agentops.PhaseRead && o.on == nil {
		var on []agentops.NetworkOn
		for i := len(o.applied) - 1; i >= 0; i-- {
			if last := o.applied[i]; last.Container == a.Container && last.Phase != agentops.PhaseRead {
				for _, j := range last.Networks {
					on = append(on, agentops.NetworkOn{Name: j.Name, Ours: true, Internal: true})
				}
				break
			}
		}
		return agentops.NetworkApplyResult{On: on}, nil
	}
	return agentops.NetworkApplyResult{On: o.on}, nil
}

func (o *isoOps) NetworkSweep(_ context.Context, a agentops.NetworkSweepArgs) (agentops.NetworkSweepResult, error) {
	if !a.Look {
		o.swept = append(o.swept, a.Keep)
	}
	if a.MakeOff && o.offErr != nil {
		return agentops.NetworkSweepResult{}, o.offErr
	}
	res := agentops.NetworkSweepResult{Filtering: o.filter, Members: o.members}
	if a.Room && !o.full {
		res.Room, res.OffRoom = 1000, true
	}
	return res, nil
}

func (o *isoOps) ProjectNetworkEnsure(_ context.Context, name, _ string, _ int64) (agentops.ProjectNetworkResult, error) {
	return agentops.ProjectNetworkResult{ID: "p", Subnet: "10.8." + name[len(name)-1:] + ".0/25"}, nil // one range each
}

func (o *isoOps) NetworkRemove(context.Context, string) error { return nil }

func isoStore(t *testing.T) (*store.Store, int64, int64) {
	t.Helper()
	st := openStore(t)
	web := addService(t, st, "web")
	db := addServiceTo(t, st, 1, "db")
	return st, web, db
}

func isoNets(st *store.Store, ops *isoOps) *Nets {
	return NewNets(NetsConfig{DB: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Host: func(context.Context, string) (NetHost, error) {
		const instance = "0123456789abcdef0123456789abcdef"
		return NetHost{Ops: ops, Instance: instance, Remote: true,
			Projects: NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: ops, Docker: poolDocker{}, Remote: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})}, nil
	}})
}

func pendingNow(t *testing.T, st *store.Store, id int64) bool {
	t.Helper()
	var p bool
	if err := st.R.QueryRow(`SELECT network_rev <> network_applied_rev FROM services WHERE id = ?`, id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Plan 0053 D4: every connect before any disconnect, and after a failed connect nothing is
// taken away.
func TestApplyConnectsAllBeforeItDisconnects(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?), (1, ?)`, web, db)
	ops := &isoOps{services: []int64{web, db}}
	n := isoNets(st, ops)
	if failed := n.Apply(context.Background(), "", []int64{web, db}); len(failed) != 0 {
		t.Fatalf("%v", failed)
	}
	if len(ops.calls) != 4 || !strings.HasPrefix(ops.calls[0], "connect") || !strings.HasPrefix(ops.calls[1], "connect") ||
		!strings.HasPrefix(ops.calls[2], "disconnect") || !strings.HasPrefix(ops.calls[3], "disconnect") {
		t.Errorf("order: %v", ops.calls)
	}
	if pendingNow(t, st, web) || pendingNow(t, st, db) {
		t.Error("applied and still pending")
	}

	mustExec(t, st, `DELETE FROM network_members WHERE service_id = ?`, db)
	ops.calls, ops.failOn = nil, "c"+strconv.FormatInt(web, 10)
	failed := n.Apply(context.Background(), "", []int64{web, db})
	if failed[web] == nil || failed[db] == nil {
		t.Errorf("both stay pending: %v", failed)
	}
	if slices.ContainsFunc(ops.calls, func(c string) bool { return strings.HasPrefix(c, "disconnect") }) {
		t.Errorf("disconnected after a failed connect: %v", ops.calls)
	}
	if !pendingNow(t, st, db) {
		t.Error("db was marked applied")
	}
}

func TestAChangeSavedDuringAnApplyStaysPending(t *testing.T) {
	st, web, _ := isoStore(t)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?)`, web)
	ops := &isoOps{services: []int64{web}}
	ops.during = func() { mustExec(t, st, `UPDATE services SET no_internet = 1 WHERE id = ?`, web) }
	if failed := isoNets(st, ops).Apply(context.Background(), "", []int64{web}); len(failed) != 0 {
		t.Fatalf("%v", failed)
	}
	if !pendingNow(t, st, web) {
		t.Error("the later change counts as applied")
	}
}

// Nobody has asked for anything: an upgraded server is not touched.
func TestNothingIsAppliedUntilSomethingIsChosen(t *testing.T) {
	st, web, _ := isoStore(t)
	ops := &isoOps{services: []int64{web}}
	n := isoNets(st, ops)
	n.Repair(context.Background(), "")
	if err := n.applyContainer(context.Background(), ops, nil, "0123456789abcdef0123456789abcdef", "", web, "c1", "", false); err != nil {
		t.Fatal(err)
	}
	if len(ops.calls) != 0 {
		t.Errorf("asked of the agent: %v", ops.calls)
	}
}

// The triggers hold for every writer, not only the network actions.
func TestNoInternetAndAWayInExclude(t *testing.T) {
	st, web, db := isoStore(t)
	mustExec(t, st, `UPDATE services SET no_internet = 1 WHERE id = ?`, web)
	for _, q := range []string{
		`INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('a.example.com', 'app', ?1, 'acme', 'x')`,
		`UPDATE services SET public_port = 8080 WHERE id = ?1`,
		`UPDATE services SET database_open = 1 WHERE id = ?1`,
	} {
		if _, err := st.W.Exec(q, web); err == nil || !strings.Contains(err.Error(), "without internet") && !strings.Contains(err.Error(), "no internet") {
			t.Errorf("%s: %v", q, err)
		}
	}
	mustExec(t, st, `UPDATE services SET public_port = 8081 WHERE id = ?`, db)
	if _, err := st.W.Exec(`UPDATE services SET no_internet = 1 WHERE id = ?`, db); err == nil {
		t.Error("a service with a public port lost the internet")
	}
	// A membership of another project is refused.
	other := addProject(t, st, "other")
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (9, 'theirs', ?, 'x')`, other)
	if _, err := st.W.Exec(`INSERT INTO network_members(network_id, service_id) VALUES (9, ?)`, web); err == nil {
		t.Error("a service joined another project's own network")
	}
}

// Plan 0053 D8: changes are an administrator's signed-in session's, and what opens access is
// named and sent back before it is stored.
func TestNetworkActionsRolesAndConfirm(t *testing.T) {
	st, web, db := isoStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: isoNets(st, &isoOps{services: []int64{web, db}}), Log: log})
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'apart', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?)`, db)
	save := func(a actions.Actor, in string) error {
		_, err := reg.Invoke(context.Background(), a, "networks.preset", []byte(in), actions.Options{})
		return err
	}
	for who, a := range map[string]actions.Actor{
		"a member":        actions.UserActor("m", actions.RoleMember, actions.ScopeAdmin, time.Now()),
		"an admin token":  actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"an AI assistant": actions.MCPActor("a", actions.RoleAdmin),
	} {
		var d *actions.DeniedError
		if err := save(a, `{"project":"p","preset":"open"}`); !errors.As(err, &d) {
			t.Errorf("%s: %v", who, err)
		}
	}
	admin := actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now())
	var ue *actions.UserError
	if err := save(admin, `{"project":"p","preset":"open"}`); !errors.As(err, &ue) || ue.Code != codeConfirmReach || len(ue.Names) == 0 {
		t.Fatalf("no confirmation asked: %v", err)
	}
	if err := save(admin, `{"project":"p","preset":"open","confirm":["something else"]}`); !errors.As(err, &ue) || ue.Code != codeConfirmReach {
		t.Fatalf("a wrong confirmation: %v", err)
	}
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM network_members`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("stored before it was confirmed: %d %v", n, err)
	}
	confirm, _ := json.Marshal(ue.Names)
	if err := save(admin, `{"project":"p","preset":"open","confirm":`+string(confirm)+`}`); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	if err := st.R.QueryRow(`SELECT count(*) FROM networks`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the network stayed: %d %v", n, err)
	}
}

// A "No" is promised only when nothing is known that breaks it, and a network a person
// named "database" is not the preset.
func TestTheViewSaysWhatItCannotPromise(t *testing.T) {
	st, web, db := isoStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'database', 1, 'x')`)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?)`, web)
	mustExec(t, st, `UPDATE services SET network_rev = 1 WHERE id IN (?, ?)`, web, db)
	ops := &isoOps{services: []int64{web, db}}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: isoNets(st, ops), Log: log})
	read := func(action, in string, out any) {
		res, err := reg.Invoke(context.Background(), actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now()), action, []byte(in), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res.Out)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	var out ProjectNetworksOut
	read("projects.networks", `{"project":"p"}`, &out)
	if out.Doubt != "" || out.Preset != "" || out.Services[0].Doubt != "" {
		t.Errorf("nothing is wrong: %+v", out)
	}
	ops.on = []agentops.NetworkOn{{Name: "theirs", Internal: true}}
	read("projects.networks", `{"project":"p"}`, &out)
	if !strings.Contains(out.Services[0].Doubt, "theirs") {
		t.Errorf("a network ServerDock did not make: %+v", out.Services[0])
	}
	ops.on, ops.filter = nil, agentops.Filtering{FilterOff: "iptables is off"}
	read("projects.networks", `{"project":"p"}`, &out)
	if !strings.HasPrefix(out.Doubt, "Networks do not separate") {
		t.Errorf("rules off: %q", out.Doubt)
	}
	var docker DockerNetworksOut
	read("docker.networks", `{}`, &docker)
	if !strings.HasPrefix(docker.Doubt, "Networks do not separate") || !slices.ContainsFunc(docker.Networks, func(n DockerNetworkView) bool { return len(n.Pending) > 0 }) {
		t.Errorf("the Docker page: %+v", docker)
	}
}

// A managed database has no port of its own in services; the connection test and the page
// need the one of its engine.
func TestADatabaseHasThePortOfItsEngine(t *testing.T) {
	st, web, db := isoStore(t)
	pooler := addServiceTo(t, st, 1, "db-pooler")
	mustExec(t, st, `UPDATE services SET container_port = 3000 WHERE id = ?`, web)
	mustExec(t, st, `UPDATE services SET container_port = NULL WHERE id IN (?, ?)`, db, pooler)
	mustExec(t, st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, db)
	mustExec(t, st, `INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (?, ?, 'transaction', 100, 10, 'x')`, pooler, db)
	for engine, port := range map[string]int{"postgres": 5432, "mysql": 3306, "redis": 6379, "mongodb": 27017, "clickhouse": 9000} {
		mustExec(t, st, `UPDATE databases SET engine = ? WHERE service_id = ?`, engine, db)
		m, err := loadNetModel(context.Background(), st.R, "")
		if err != nil {
			t.Fatal(err)
		}
		if s := m.services[db]; !s.IsDatabase || s.Port != port {
			t.Errorf("%s: database %v, port %d, want %d", engine, s.IsDatabase, s.Port, port)
		}
		if s := m.services[web]; s.IsDatabase || s.Port != 3000 {
			t.Errorf("the app: %+v", s)
		}
		if s := m.services[pooler]; s.IsDatabase || s.Port != 5432 {
			t.Errorf("the pooler: %+v", s)
		}
	}
}

// Where Docker does not filter, a new separation is refused; where that cannot be checked
// it is made, and the page says so.
func TestASeparationIsRefusedWhereDockerDoesNotFilter(t *testing.T) {
	st, web, db := isoStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	ops := &isoOps{services: []int64{web, db}, filter: agentops.Filtering{FilterOff: "iptables is off"}}
	reg := actions.New(al, log)
	RegisterNetworkActions(reg, NetworkDeps{Nets: isoNets(st, ops), Log: log})
	save := func(in string) error {
		_, err := reg.Invoke(context.Background(), actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now()), "networks.save", []byte(in), actions.Options{})
		return err
	}
	const change = `{"project":"p","create":[{"name":"back","services":["db"]}]`
	// Refused at once: nobody is asked to confirm what will not happen.
	var ue *actions.UserError
	if err := save(change + `}`); err == nil || !strings.Contains(err.Error(), "do not separate") || errors.As(err, &ue) && ue.Code == codeConfirmReach {
		t.Fatalf("a separation with the filter off: %v", err)
	}
	ops.filter = agentops.Filtering{FilterUnknown: "no unit"}
	if err := save(change + `}`); !errors.As(err, &ue) || ue.Code != codeConfirmReach {
		t.Fatalf("%v", err)
	}
	confirm, _ := json.Marshal(ue.Names)
	if err := save(change + `,"confirm":` + string(confirm) + `}`); err != nil {
		t.Fatalf("not judged is no refusal: %v", err)
	}
}

// One service that cannot be joined does not hold up a project that shares nothing with it,
// and a repair that fails leaves it pending and says so.
func TestAFailedServiceStopsOnlyItsOwnGroup(t *testing.T) {
	st, web, _ := isoStore(t)
	other := addProject(t, st, "other")
	api := addServiceTo(t, st, other, "api")
	mustExec(t, st, `UPDATE services SET network_rev = 1, network_applied_rev = 1 WHERE id IN (?, ?)`, web, api)
	mustExec(t, st, `INSERT INTO networks(id, name, project_id, created_at) VALUES (1, 'back', 1, 'x'), (2, 'back', ?, 'x')`, other)
	mustExec(t, st, `INSERT INTO network_members(network_id, service_id) VALUES (1, ?), (2, ?)`, web, api)
	ops := &isoOps{services: []int64{web, api}, failOn: "c" + strconv.FormatInt(web, 10)}
	var told []string
	n := isoNets(st, ops)
	n.cfg.Alert = func(_, why string) { told = append(told, why) }
	n.Repair(context.Background(), "")
	if !slices.Contains(ops.calls, "disconnect c"+strconv.FormatInt(api, 10)) || pendingNow(t, st, api) {
		t.Errorf("the other project waited: %v", ops.calls)
	}
	if !pendingNow(t, st, web) || len(told) != 1 || told[0] == "" {
		t.Errorf("the failure is not shown: %v %q", pendingNow(t, st, web), told)
	}
	ops.failOn = ""
	n.Repair(context.Background(), "")
	if pendingNow(t, st, web) || told[len(told)-1] != "" {
		t.Errorf("well again: %q", told)
	}
}
