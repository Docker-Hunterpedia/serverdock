//go:build integration

package deploy

// Public ports against a real Docker (plan 0043, D): a TCP and a UDP port of an app follow
// its deploys, a rollback and a restart of ServerDock, and close with the app.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// itForwarder is the real forwarder with one change: the client's address may connect.
// The client is a container on Docker's default bridge, the nearest thing to another host,
// and the forwarder otherwise refuses every Docker network.
type itForwarder struct {
	client netip.Addr
	mu     sync.Mutex
	s      *ports.Server
}

func (f *itForwarder) server() *ports.Server {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s
}

func (f *itForwarder) Apply(list []agentops.PortForward, refuse, targets []netip.Prefix, retry bool) ([]agentops.PortStatus, error) {
	refuse = slices.DeleteFunc(slices.Clone(refuse), func(p netip.Prefix) bool { return p.Contains(f.client) })
	return f.server().Apply(list, refuse, targets, retry)
}

func (f *itForwarder) Read() []agentops.PortTrace { return f.server().Read() }

// restart is what the end of the process does to the ports, and a new one's empty start.
func (f *itForwarder) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s.Close()
	f.s = ports.New(ports.Options{})
}

// itClient is a container that connects to the server's ports from outside.
type itClient struct{ id, server string }

// answers is what the port says, "" for nothing.
func (c itClient) answers(proto string, port int) string {
	udp := ""
	if proto == "udp" {
		udp = "-u "
	}
	out, _ := exec.Command("docker", "exec", c.id, "sh", "-c", "echo x | timeout 3 nc "+udp+"-w 1 "+c.server+" "+strconv.Itoa(port)+" 2>/dev/null").Output()
	return strings.TrimSpace(string(out))
}

func TestPublicPortsFollowARealApp(t *testing.T) {
	fw := &itForwarder{s: ports.New(ports.Options{})}
	t.Cleanup(func() { fw.server().Close() })
	g, ref := newSwitchRigWith(t, func(d *agentops.Deps) { d.Forwarder = fw })
	cli := itClient{id: itDocker(t, "run", "-d", "--network", "bridge", "--entrypoint", "sleep", ref, "600")}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", cli.id).Run() })
	at := strings.Fields(itDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.Gateway}}{{end}}", cli.id))
	if len(at) != 2 {
		t.Fatal("the client has no address:", at)
	}
	fw.client, cli.server = netip.MustParseAddr(at[0]), at[1]
	x := newITRunner(t, g, nil)
	ctx := g.ctx
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	RegisterServiceActions(x.reg, ServiceDeps{DB: x.st, Routes: x.rt, Now: time.Now, Log: log})
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	if err := x.rt.Sync(ctx, x.cl); err != nil {
		t.Fatal(err)
	}
	tcp, udp := itFreePort(t), itFreePort(t)
	act := func(name string, in any) PortChangeOut {
		t.Helper()
		raw, _ := json.Marshal(in)
		res, err := x.reg.Invoke(context.Background(), actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), name, raw, actions.Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Out.(PortChangeOut)
	}
	set := func(proto string, public, container int) PortChangeOut {
		t.Helper()
		return act("ports.set", map[string]any{"service": "p/web", "proto": proto, "public_port": public, "container_port": container, "allow": []string{fw.client.String()}})
	}
	// Set before the first deploy: saved, and closed, with no one to send to.
	if out := set("tcp", tcp, 9001); out.Port.State != "closed" || out.Port.Reason == "" || cli.answers("tcp", tcp) != "" {
		t.Fatalf("before the first deploy: %+v", out)
	}
	set("udp", udp, 9002)

	version := func(v string) Snapshot {
		s := itStopFirstSnapshot(ref)
		s.Strategy = "blue_green"
		s.Command = []string{"sh", "-c", "nc -lk -p 9001 -e echo " + v + " & (while true; do nc -u -l -p 9002 -e echo " + v + "; done) & exec httpd -f -p 8080 -h /www"}
		return s
	}
	serves := func(when, v string) {
		t.Helper()
		for i, p := range []struct {
			proto string
			port  int
		}{{"tcp", tcp}, {"udp", udp}} {
			got := ""
			for try := 0; try < 20 && got != v; try++ {
				if got = cli.answers(p.proto, p.port); got != v {
					time.Sleep(200 * time.Millisecond)
				}
			}
			if got != v {
				t.Fatalf("%s: %s answers %q, want %q (port %d) %+v", when, p.proto, got, v, i, fw.Read())
			}
		}
	}
	deploy := func(s Snapshot) {
		t.Helper()
		if d, err := x.deploy(t, s); err != nil {
			_, code, reason, _ := x.row(t, d)
			t.Fatalf("deploy: %v %s %s", err, code, reason)
		}
	}
	deploy(version("v1"))
	serves("first deploy", "v1")
	deploy(version("v2"))
	serves("second deploy", "v2")
	deploy(version("v1"))
	serves("rollback", "v1")

	// A restart of ServerDock: the ports are closed until the containers have been listed.
	fw.restart()
	if cli.answers("tcp", tcp) != "" || cli.answers("udp", udp) != "" {
		t.Fatal("a port is open before the first container list")
	}
	again := NewRoutes(x.st, x.cl, log)
	if err := again.SyncPorts(ctx, false); err == nil || cli.answers("tcp", tcp) != "" {
		t.Fatal("sent before the containers were listed:", err)
	}
	if err := again.Sync(ctx, x.cl); err != nil {
		t.Fatal(err)
	}
	serves("after the restart", "v1")
	x.rt.ForgetApplied(ctx) // the runner's routes, from before the restart, send again

	out, err := x.js.EnqueueDelete(ctx, jobs.NewDelete{ServiceID: x.svc, Target: "p/web", Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite)), StopGraceS: 1})
	if err != nil {
		t.Fatal(err)
	}
	j, ok, err := x.js.Pick(ctx, "it-boot")
	if err != nil || !ok || j.ID != out.JobID {
		t.Fatalf("pick: %v %v", ok, err)
	}
	if _, err := x.r.runDelete(ctx, actions.Call{}, j.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Closed means free: another listener can take both.
	l, err := net.Listen("tcp", ":"+strconv.Itoa(tcp))
	if err != nil {
		t.Fatal("the tcp port is still held:", err)
	}
	l.Close()
	u, err := net.ListenUDP("udp", &net.UDPAddr{Port: udp})
	if err != nil {
		t.Fatal("the udp port is still held:", err)
	}
	u.Close()
}
