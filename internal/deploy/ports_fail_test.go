package deploy

// What the public ports do when the agent, Docker or a container does not answer (plan
// 0043, D; the reviews of D2).

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

type fakeAlerts struct {
	mu       sync.Mutex
	raised   []alerts.Alert
	resolved []string
}

func (f *fakeAlerts) Raise(a alerts.Alert) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.raised = append(f.raised, a)
}

func (f *fakeAlerts) Resolve(k string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, k)
}

// liveRig is portsRig with web live and its public port open to everyone.
func liveRig(t *testing.T) (*svcRig, *fakeForwarder, *fakeAlerts, int64) {
	g, fw := portsRig(t)
	al := &fakeAlerts{}
	g.r.PortAlerts = al
	t.Cleanup(g.r.StopPorts)
	web := g.num(`SELECT id FROM services WHERE name = 'web'`)
	d := addDeploy(t, g.st, web, 1, "succeeded", "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, web)
	g.r.Track(Container{ID: cid(1), Service: web, Deploy: d, State: StateRunning, IP: "10.250.0.2"})
	out := must[PortChangeOut](g, "ports.set", m{"service": "p/web", "proto": "tcp", "public_port": 5000, "container_port": 9000, "public": true})
	if out.Port.State != "open" {
		t.Fatalf("%+v", out)
	}
	return g, fw, al, web
}

func (f *fakeForwarder) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

var errGone = errors.New("agent gone")

// A narrowing or a removal that the agent did not confirm is shown as what is still in
// force, and is a loud alert until it is confirmed.
func TestAnUnconfirmedChangeIsShownAsItIs(t *testing.T) {
	g, fw, al, _ := liveRig(t)
	fw.sendFails = true // the agent answers reads and takes no list
	out := must[PortChangeOut](g, "ports.set", set("p/web", 5000, 9000))
	if out.Applied || out.Port.State != "open" || !strings.Contains(out.Port.Reason, "still open to everyone") {
		t.Fatalf("%+v", out)
	}
	if len(al.raised) != 1 || al.raised[0].Kind != alerts.KindPortUnconfirmed || al.raised[0].Quiet || al.raised[0].Handled {
		t.Fatalf("%+v", al.raised)
	}
	if p := g.r.PortProblems(); len(p) != 1 || p[0].Port != 0 {
		t.Fatalf("%+v", p)
	}
	closed := must[PortChangeOut](g, "ports.close", m{"service": "p/web", "proto": "tcp", "public_port": 5000})
	l := must[PortsOut](g, "ports.list", m{}).Ports
	if closed.Port.State != "open" || len(l) != 1 || l[0].State != "open" || l[0].Service != "p/web" || !l[0].Removed || !strings.Contains(l[0].Reason, "being closed") {
		t.Fatalf("%+v %+v", closed, l)
	}
	fw.sendFails = false
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if l := must[PortsOut](g, "ports.list", m{}).Ports; len(l) != 0 || !slices.Equal(al.resolved, []string{openedByTokenKey("tcp", 5000), PortUnconfirmedKey}) || len(g.r.PortProblems()) != 0 {
		t.Fatal(l, al.resolved, g.r.PortProblems())
	}
}

// What has no answer is sent again, later each time, with no change of any app; nothing
// waits once it is confirmed.
func TestAnUnconfirmedChangeIsRetried(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	g.r.ports.first = 10 * time.Millisecond
	fw.failWith(errGone)
	must[PortChangeOut](g, "ports.close", m{"service": "p/web", "proto": "tcp", "public_port": 5000})
	sent := len(fw.targets(5000))
	time.Sleep(100 * time.Millisecond)
	fw.failWith(nil)
	armed := func() bool {
		g.r.lock <- struct{}{}
		defer g.r.release()
		return g.r.ports.timer != nil || g.r.ports.unknown
	}
	for end := time.Now().Add(10 * time.Second); armed(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never confirmed")
		}
	}
	if got := fw.targets(5000); len(got) <= sent || got[len(got)-1] != "-" {
		t.Fatal(got)
	}
}

// A ports_apply that hangs takes its own bound out of an apply of the routes, not the
// whole time of the deploy that runs it.
func TestAHangingPortSendHasItsOwnBound(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	g.r.ports.bound, g.r.ports.first = 50*time.Millisecond, time.Hour
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	fw.hang = true
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	began := time.Now()
	if err := g.r.ApplyRoutes(ctx, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatal("the apply took", took)
	}
	fw.hang = false
}

// An answer that was lost may have opened a port nobody has on record: the next apply
// closes it before the proxy, with nothing confirmed before.
func TestALostAnswerIsClosedBeforeTheProxy(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{fail: errGone}
	g.routes.enablePorts(fw)
	g.routes.ports.first = time.Hour
	t.Cleanup(g.routes.StopPorts)
	g.live(g.svc, 1, "10.250.0.2")
	addForward(t, g, g.svc, "tcp", 5000, 9000)
	_ = g.routes.SyncPorts(t.Context(), false)
	fw.failWith(nil)
	mustExec(t, g.st, `DELETE FROM port_forwards`)
	g.routes.lock <- struct{}{}
	defer g.routes.release()
	if err := g.routes.portsBefore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(fw.lists) != 1 || len(fw.lists[0]) != 0 {
		t.Fatalf("%+v", fw.lists)
	}
}

// A target the agent refused at a bad moment is sent again at the next apply.
func TestARefusedPortIsSentAgain(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	fw.refuse = true
	mustExec(t, g.st, `UPDATE port_forwards SET container_port = 9001`)
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if p := g.r.PortProblems(); len(p) != 1 || p[0].Port != 5000 {
		t.Fatalf("%+v", p)
	}
	n := len(fw.targets(5000))
	fw.refuse = false
	for range 2 {
		// An apply that asks for no retry of anything: a container event.
		if err := g.r.RemoveContainer(t.Context(), cid(99)); err != nil {
			t.Fatal(err)
		}
	}
	if len(fw.targets(5000)) != n+1 || len(g.r.PortProblems()) != 0 {
		t.Fatal(fw.targets(5000), g.r.PortProblems())
	}
}

// A port stays on the copy it goes to while that copy runs.
func TestAPortStaysOnItsCopy(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{}
	g.routes.enablePorts(fw)
	d := g.live(g.svc, 1, "10.250.0.2")
	ips := []string{"10.250.0.2", "10.250.0.3", "10.250.0.4"}
	containers := func(resting ...string) []Container {
		var cs []Container
		for i, ip := range ips {
			c := Container{ID: cid(i + 1), Service: g.svc, Deploy: d, State: StateRunning, IP: ip}
			if slices.Contains(resting, ip) {
				c.State = "restarting"
			}
			cs = append(cs, c)
		}
		return cs
	}
	g.routes.replicas = map[int64][]string{d: ips}
	pick := func(current string, resting ...string) string {
		return g.routes.firstRunning(containers(resting...), g.svc, d, ips[0], current)
	}
	for _, c := range []struct {
		current, want string
		resting       []string
	}{
		{"", ips[0], nil},
		{ips[1], ips[1], []string{ips[0]}},
		{ips[1], ips[1], nil}, // copy 1 is back: no second cut
		{ips[1], ips[0], []string{ips[1]}},
		{"10.250.0.9", ips[1], []string{ips[0]}}, // an address of a version that is gone
	} {
		if got := pick(c.current, c.resting...); got != c.want {
			t.Errorf("at %q with %v resting: %q, want %q", c.current, c.resting, got, c.want)
		}
	}
}

// ports.list answers while the routes are being applied.
func TestPortsListDoesNotWaitForAnApply(t *testing.T) {
	g, _, _, _ := liveRig(t)
	g.r.lock <- struct{}{}
	defer g.r.release()
	began := time.Now()
	l := must[PortsOut](g, "ports.list", m{}).Ports
	if took := time.Since(began); took > 10*time.Second || len(l) != 1 || l[0].State != "unknown" || !strings.Contains(l[0].Reason, "being changed") {
		t.Fatal(time.Since(began), l)
	}
}

// With nothing ever sent, a server whose containers were never listed for its routes (the
// proxy is off) holds no port: a saved forward must not stop a delete for ever.
func TestAServerWithoutTheProxyConfirmsItsForwards(t *testing.T) {
	g := newRRig(t)
	routes := NewRoutes(g.st, g.px, nil)
	routes.enablePorts(&fakeForwarder{})
	addForward(t, g, g.svc, "tcp", 5000, 9000)
	if err := routes.portsConfirm(t.Context(), g.svc); err != nil {
		t.Fatal(err)
	}
}

// A held port is held for everybody, and a token that opens a port to everyone says so.
func TestAHeldPortAndATokenThatOpens(t *testing.T) {
	g, _, al, _ := liveRig(t)
	mustExec(t, g.st, `UPDATE port_forwards SET held = 1`)
	for _, who := range []actions.Actor{adminTok, adminActor()} {
		_, err := callAs[PortChangeOut](g, who, "ports.set", set("p/web", 5000, 9000))
		wantKind(t, err, actions.ErrConflict)
		if !strings.Contains(err.Error(), "confirm it first") {
			t.Error(err)
		}
	}
	if g.num(`SELECT held FROM port_forwards`) != 1 {
		t.Error("the hold was lifted")
	}
	if len(al.raised) != 0 {
		t.Fatalf("a signed-in admin was reported: %+v", al.raised)
	}
	if _, err := callAs[PortChangeOut](g, adminTok, "ports.set", m{"service": "p/web", "proto": "udp", "public_port": 5001, "container_port": 9001, "public": true}); err != nil {
		t.Fatal(err)
	}
	if len(al.raised) != 1 || al.raised[0].Kind != alerts.KindPortOpenedByToken || al.raised[0].ServiceRef != "p/web" {
		t.Fatalf("%+v", al.raised)
	}
}

// A project network that was made has the list sent again, though nothing in it changed.
func TestAMadeNetworkSendsThePortsAgain(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	n := len(fw.targets(5000))
	g.r.ResendPorts(t.Context())
	if len(fw.targets(5000)) != n+1 {
		t.Fatal(fw.targets(5000))
	}
}

// A port that could not be opened is tried again by an explicit apply, as the first
// resync after a start is, and by nothing that only follows a container.
func TestAFailedPortIsTriedAtAResync(t *testing.T) {
	g, fw, _, _ := liveRig(t)
	fw.state = agentops.PortFailed
	mustExec(t, g.st, `UPDATE port_forwards SET container_port = 9001`)
	if err := g.r.SyncPorts(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	n := len(fw.targets(5000))
	if err := g.r.RemoveContainer(t.Context(), cid(99)); err != nil {
		t.Fatal(err)
	}
	if got := len(fw.targets(5000)); got != n || len(g.r.PortProblems()) != 1 {
		t.Fatal(got, n, g.r.PortProblems())
	}
	fw.state = ""
	if err := g.r.ApplyRoutes(t.Context(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := len(fw.targets(5000)); got != n+1 || len(g.r.PortProblems()) != 0 {
		t.Fatal(got, n, g.r.PortProblems())
	}
}
