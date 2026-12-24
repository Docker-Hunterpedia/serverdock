package deploy

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fakeForwarder keeps the lists it was sent; a target means open.
type fakeForwarder struct {
	mu    sync.Mutex
	lists [][]agentops.PortForward
	fail  error
	state string // of an open port; "" is open
	each  func([]agentops.PortForward)

	sendFails, hang, refuse bool
	calls                   int
	raw                     []int64 // containers with raw sockets keep a database port closed
}

func (f *fakeForwarder) PortsApply(ctx context.Context, list []agentops.PortForward, _ bool) ([]agentops.PortStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.fail != nil || f.sendFails {
		return nil, errors.Join(errors.New("not taken"), f.fail)
	}
	if f.each != nil {
		f.each(list)
	}
	f.lists = append(f.lists, slices.Clone(list))
	out := []agentops.PortStatus{}
	for _, x := range list {
		s := agentops.PortStatus{Proto: x.Proto, Port: x.Port, State: cmp.Or(f.state, agentops.PortOpen)}
		if f.raw != nil && x.Mode != "" && x.Target != "" {
			s.State, s.RawServices = agentops.PortRefused, f.raw
		}
		if f.refuse {
			s.State, s.Error = agentops.PortRefused, "the address is not a running container of the app"
		}
		out = append(out, s)
	}
	return out, nil
}

func (f *fakeForwarder) PortsRead(context.Context) ([]agentops.PortTrace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []agentops.PortTrace{}
	if len(f.lists) == 0 {
		return out, f.fail
	}
	for _, x := range f.lists[len(f.lists)-1] {
		s := agentops.PortStatus{Proto: x.Proto, Port: x.Port, State: agentops.PortWaiting}
		if x.Target != "" {
			s.State = agentops.PortOpen
			if f.state != "" {
				s.State, s.Error = f.state, "address already in use"
			}
		}
		out = append(out, agentops.PortTrace{Proto: s.Proto, Port: s.Port, State: s.State, Error: s.Error, Service: x.Service, Public: x.Public, Allow: x.Allow, Active: 2, Counts: map[string]uint64{"accepted": 3}})
	}
	return out, f.fail
}

// targets is the port's target in each list sent, "-" where the list did not name it.
func (f *fakeForwarder) targets(port int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, l := range f.lists {
		to := "-"
		for _, x := range l {
			if x.Port == port {
				to = x.Target
			}
		}
		out = append(out, to)
	}
	return out
}

func addForward(t *testing.T, g *rrig, svc int64, proto string, port, container int) {
	t.Helper()
	mustExec(t, g.st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'plain', '["192.0.2.0/24"]', 1, 1)`, svc, proto, port, container)
}

// A forward follows the version that is live: it moves while the old container still
// runs, and is closed before a deleted service's container is stopped.
func TestAForwardFollowsTheLiveVersionAndTheDelete(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{}
	g.routes.enablePorts(fw)
	old := g.live(g.svc, 1, "10.250.0.2")
	oldID := g.containerOf(old).id
	addForward(t, g, g.svc, "udp", 5000, 9000)
	if err := g.routes.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); !slices.Equal(got, []string{"10.250.0.2:9000"}) {
		t.Fatal(got)
	}
	var mu sync.Mutex
	movedEarly := map[string]bool{} // whether the old container ran when each target was sent
	fw.each = func(l []agentops.PortForward) {
		mu.Lock()
		defer mu.Unlock()
		c := g.ops.find(oldID)
		to := "-"
		if len(l) == 1 {
			to = l[0].Target
		}
		if _, seen := movedEarly[to]; !seen {
			movedEarly[to] = c != nil && c.running
		}
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	next := g.row(d).ip + ":9000"
	got := fw.targets(5000)
	if slices.Contains(got, "") || slices.Contains(got, "-") {
		t.Fatal("the port was closed during a deploy:", got)
	}
	if got[len(got)-1] != next || !movedEarly[next] {
		t.Fatal("not moved to the new version while the old one ran:", got, movedEarly)
	}

	newID := g.containerOf(d).id
	var closedWhileRunning bool
	fw.each = func(l []agentops.PortForward) {
		if len(l) == 0 || l[0].Target == "" {
			c := g.ops.find(newID)
			closedWhileRunning = closedWhileRunning || c != nil && c.running
		}
	}
	g.services()
	a := g.adminSession("sess-ports", time.Now().Add(time.Minute))
	out, err := g.deleteAs(a, "p/web", "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatal(s, g.jobError(out.Job))
	}
	got = fw.targets(5000)
	if !closedWhileRunning || got[len(got)-1] != "-" {
		t.Fatal("the port was not closed before the container was stopped:", got)
	}
}

// A rollback or a saved change can make a forward point at the web port: it is withheld.
func TestAForwardToTheLiveWebPortIsWithheld(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{}
	g.routes.enablePorts(fw)
	g.start(false)
	d := g.liveVia(func(s *Snapshot) { s.ContainerPort = 9000 }) // the live version listens on 9000
	want := g.row(d).ip + ":9000"
	addForward(t, g, g.svc, "tcp", 5000, 9000)
	if err := g.routes.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE services SET public_port = 6000, container_port = 8080 WHERE id = ?`, g.svc)
	if err := g.routes.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[0] != want || got[len(got)-1] != "" {
		t.Fatal(got)
	}
}

// A port that was never confirmed closed is sent again, and nothing of a service without a
// forward waits for the forwarder.
func TestAPortSendThatFailedIsRepeated(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{fail: errors.New("agent gone")}
	g.routes.enablePorts(fw)
	g.live(g.svc, 1, "10.250.0.2")
	if err := g.routes.portsConfirm(t.Context(), g.svc); err != nil {
		t.Fatal("a service without a forward:", err)
	}
	addForward(t, g, g.svc, "tcp", 5000, 9000)
	other := g.service("api")
	if err := g.routes.SyncPorts(t.Context(), false); err == nil {
		t.Fatal("sent without the agent")
	}
	if err := g.routes.portsConfirm(t.Context(), other); err != nil {
		t.Fatal("another app's failed port holds up a service without a forward:", err)
	}
	if err := g.routes.portsConfirm(t.Context(), g.svc); err == nil {
		t.Fatal("confirmed without the agent")
	}
	fw.fail = nil
	if err := g.routes.portsConfirm(t.Context(), g.svc); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[len(got)-1] != "10.250.0.2:9000" {
		t.Fatal(got)
	}
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	fw.fail = errors.New("agent gone")
	if err := g.routes.portsConfirm(t.Context(), g.svc); err == nil {
		t.Fatal("the removed port was confirmed closed without the agent")
	}
}

func (g *svcRig) num(q string) (n int64) {
	g.t.Helper()
	if err := g.st.R.QueryRow(q).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

func portsRig(t *testing.T) (*svcRig, *fakeForwarder) {
	g := newSvcRig(t)
	fw := &fakeForwarder{}
	g.r.enablePorts(fw)
	open(t, g.r)
	g.create("p", "web", m{"container_port": 8080})
	g.create("p", "db", m{"container_port": 5432})
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at)
		SELECT id, 'postgres', 'a', 'a', 'x' FROM services WHERE name = 'db'`)
	return g, fw
}

func set(service string, port, container int) m {
	return m{"service": service, "proto": "tcp", "public_port": port, "container_port": container, "allow": []string{"192.0.2.7"}}
}

// A managed database gets no public port as a port of an app (that is step D4).
func TestAManagedDatabaseGetsNoPublicPort(t *testing.T) {
	g, fw := portsRig(t)
	_, err := callAs[PortChangeOut](g, adminActor(), "ports.set", set("p/db", 5432, 5432))
	wantKind(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "database") || len(fw.lists) != 0 {
		t.Fatal(err, fw.lists)
	}
	if list, err := forwardsToOpen(t.Context(), g.st.R); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}

func TestPortsSetIsValidatedAtTheBoundary(t *testing.T) {
	g, fw := portsRig(t)
	g.create("p", "site", m{"container_port": 3000, "public_port": 6000})
	with := func(k string, v any) m { in := set("p/web", 5000, 9000); in[k] = v; return in }
	for name, c := range map[string]struct {
		in   m
		kind error
	}{
		"a port below 1024":             {with("public_port", 443), actions.ErrInvalidInput},
		"ServerDock's own port":         {with("public_port", 7443), actions.ErrInvalidInput},
		"a service's public port":       {with("public_port", 6000), actions.ErrConflict},
		"neither allow nor public":      {with("allow", []string{}), actions.ErrInvalidInput},
		"both allow and public":         {with("public", true), actions.ErrInvalidInput},
		"everyone as a range":           {with("allow", []string{"0.0.0.0/0"}), actions.ErrInvalidInput},
		"everyone as a v6 range":        {with("allow", []string{"::/0"}), actions.ErrInvalidInput},
		"not an address":                {with("allow", []string{"example.com"}), actions.ErrInvalidInput},
		"an unknown protocol":           {with("proto", "sctp"), actions.ErrInvalidInput},
		"the web port of an app":        {set("p/site", 5000, 3000), actions.ErrConflict},
		"a service that does not exist": {set("p/no", 5000, 9000), actions.ErrNotFound},
	} {
		if _, err := callAs[PortChangeOut](g, adminActor(), "ports.set", c.in); !errors.Is(err, c.kind) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, a := range []actions.Actor{readTok, writeTok} {
		if _, err := callAs[PortChangeOut](g, a, "ports.set", set("p/web", 5000, 9000)); !errors.Is(err, actions.ErrDenied) {
			t.Error("a token without the admin scope:", err)
		}
	}
	// A restore's held port is opened again by a signed-in admin only.
	if _, err := callAs[PortChangeOut](g, adminTok, "ports.confirm", m{"service": "p/web", "proto": "tcp", "public_port": 5000}); !errors.Is(err, actions.ErrDenied) {
		t.Error("a token confirmed a held port:", err)
	}
	if g.num(`SELECT count(*) FROM port_forwards`) != 0 || len(fw.lists) != 0 {
		t.Error("a refused input left something behind")
	}
}

// ports.list says open only on the agent's word; close removes the port from the list sent.
func TestPortsStateIsTheAgents(t *testing.T) {
	g, fw := portsRig(t)
	ref := m{"service": "p/web", "proto": "tcp", "public_port": 5000}
	out := must[PortChangeOut](g, "ports.set", set("p/web", 5000, 9000))
	if !out.Applied || out.Port.State != "closed" || out.Port.Reason == "" || !slices.Equal(out.Port.Allow, []string{"192.0.2.7/32"}) {
		t.Fatalf("no deploy yet: %+v", out)
	}
	d := addDeploy(t, g.st, g.num(`SELECT id FROM services WHERE name = 'web'`), 1, "succeeded", "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE name = 'web'`, d)
	g.r.Track(Container{ID: cid(1), Service: g.num(`SELECT id FROM services WHERE name = 'web'`), Deploy: d, State: StateRunning, IP: "10.250.0.2"})
	state := func() PortOut {
		t.Helper()
		l := must[PortsOut](g, "ports.list", m{}).Ports
		if len(l) != 1 {
			t.Fatalf("%+v", l)
		}
		return l[0]
	}
	if s := state(); s.State != "closed" {
		t.Fatalf("not sent yet, but %+v", s)
	}
	out = must[PortChangeOut](g, "ports.set", set("p/web", 5000, 9000))
	if out.Port.State != "open" {
		t.Fatalf("%+v", out)
	}
	// The container goes: the next apply closes the port, without anyone asking.
	if err := g.r.RemoveContainer(t.Context(), cid(1)); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[len(got)-1] != "" || state().State != "closed" {
		t.Fatal(got, state())
	}
	g.r.Track(Container{ID: cid(1), Service: g.num(`SELECT id FROM services WHERE name = 'web'`), Deploy: d, State: StateRunning, IP: "10.250.0.2"})
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	fw.state = agentops.PortFailed
	if s := state(); s.State != "closed" || !strings.Contains(s.Reason, "in use") {
		t.Fatalf("%+v", s)
	}
	fw.state = ""
	act := must[PortActivityOut](g, "ports.activity", ref)
	if act.Active != 2 || act.Counts["accepted"] != 3 {
		t.Fatalf("%+v", act)
	}
	fw.fail = errors.New("agent gone")
	if s := state(); s.State != "unknown" {
		t.Fatalf("%+v", s)
	}
	closed := must[PortChangeOut](g, "ports.close", ref)
	if closed.Applied || closed.Port.State != "unknown" || closed.Notice == "" {
		t.Fatalf("not confirmed, but %+v", closed)
	}
	fw.fail = nil
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[len(got)-1] != "-" {
		t.Fatal(got)
	}

	// Held since a restore: closed, and ports.confirm opens it.
	must[PortChangeOut](g, "ports.set", set("p/web", 5000, 9000))
	mustExec(t, g.st, `UPDATE port_forwards SET held = 1`)
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[len(got)-1] != "-" || state().State != "held" {
		t.Fatal(got, state())
	}
	must[PortChangeOut](g, "ports.confirm", ref)
	if state().State != "open" {
		t.Fatal(state())
	}
}

func TestPortsAuditHasNoAddresses(t *testing.T) {
	g, _ := portsRig(t)
	must[PortChangeOut](g, "ports.set", set("p/web", 5000, 9000))
	var target string
	if err := g.st.R.QueryRow(`SELECT target FROM audit_log WHERE action = 'ports.set' ORDER BY id DESC LIMIT 1`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != "p/web tcp/5000 to=9000 ranges=1 public=false" {
		t.Error(target)
	}
}

// The plan's table: who may see and change the public ports.
func TestPortActionRiskAndScopeTable(t *testing.T) {
	g := newSvcRig(t)
	for name, w := range map[string]struct {
		risk    actions.Risk
		session bool
	}{
		"ports.list": {risk: actions.RiskRead}, "ports.activity": {risk: actions.RiskRead},
		"ports.set": {risk: actions.RiskMutate}, "ports.close": {risk: actions.RiskMutate},
		"ports.confirm": {risk: actions.RiskMutate, session: true},
	} {
		info, ok := g.reg.Lookup(name)
		if !ok || info.Risk != w.risk || info.Scope != actions.ScopeAdmin || info.SessionOnly != w.session || info.Sensitive || info.System != "" {
			t.Errorf("%s: %+v", name, info)
		}
	}
}

func TestSSHPortsOfTheConfiguration(t *testing.T) {
	root := fstest.MapFS{
		"etc/ssh/sshd_config": {Data: []byte("# Port 1\nPort 2222\n  port=2022\nPort \"2023\"\nListenAddress 0.0.0.0:2200\nListenAddress [::]:2201\n" +
			"ListenAddress ::1\nInclude more/*.conf /srv/ssh.conf\n")},
		"etc/ssh/more/x.conf":            {Data: []byte("Port 2024\nInclude /etc/ssh/sshd_config\n")},
		"srv/ssh.conf":                   {Data: []byte("Port 2025\n")},
		"etc/ssh/sshd_config.d/a.conf":   {Data: []byte("Port 22022\n")},
		"etc/ssh/sshd_config.d/b.backup": {Data: []byte("Port 9\n")},
	}
	if got, want := sshPorts(root), []int{2222, 2022, 2023, 2200, 2201, 2024, 2025, 22022}; !slices.Equal(got, want) {
		t.Error(got)
	}
	if got := sshPorts(fstest.MapFS{}); !slices.Equal(got, []int{22}) {
		t.Error(got)
	}
}
