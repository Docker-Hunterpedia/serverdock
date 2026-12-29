//go:build integration

package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0053: that separated apps cannot reach each other is a security claim. These tests ask
// from inside the running containers, by name and at every address of the target.

type isoRig struct {
	t      *testing.T
	x      *itRunner
	nets   *Nets
	ops    StartOps
	admin  actions.Actor
	svc    map[string]int64 // "project/service"
	deploy map[string]int64
}

// newIsoRig deploys web, api and db in project p and worker in project other, with the
// networks wired as cmd/serverdock does it.
func newIsoRig(t *testing.T) *isoRig {
	t.Helper()
	g, ref := newSwitchRigWith(t, func(d *agentops.Deps) { d.ProbeBinary = os.Getenv("SD_TEST_BINARY") })
	pool := isoPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if os.Getenv("SD_TEST_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	n := &isoRig{t: t, svc: map[string]int64{}, deploy: map[string]int64{},
		admin: actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, time.Now())}
	projects := itProjectNets(t, g, pool)
	n.x = newITRunner(t, g, func(c *RunnerConfig) {
		projects(c)
		al, err := audit.New(c.DB, log)
		if err != nil {
			t.Fatal(err)
		}
		cl := c.Ops.(*agentops.Client)
		p := c.Projects
		n.nets = NewNets(NetsConfig{DB: c.DB, Audit: al, Log: log, Host: func(context.Context, string) (NetHost, error) {
			return NetHost{Ops: cl, Instance: g.inst, Projects: p}, nil
		}})
		n.ops = n.nets.Ops(cl, p, g.inst, "")
		c.Ops, c.Nets = n.ops, n.nets
	})
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	RegisterNetworkActions(n.x.reg, NetworkDeps{Nets: n.nets, Box: box, Log: log})
	other := addProject(t, n.x.st, "other")
	n.svc["p/web"] = n.x.svc
	n.svc["p/api"] = addServiceTo(t, n.x.st, 1, "api")
	n.svc["p/db"] = addServiceTo(t, n.x.st, 1, "db")
	n.svc["other/worker"] = addServiceTo(t, n.x.st, other, "worker")
	mustExec(t, n.x.st, `UPDATE services SET container_port = 8080`)
	for _, name := range []string{"p/db", "p/api", "p/web", "other/worker"} {
		d, err := n.x.deployService(t, n.svc[name], itPeerSnapshot(ref, "/cgi-bin/id", 30))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		n.deploy[name] = d
	}
	return n
}

// isoPool is wide enough for the /25 kept free for new projects (64) and the networks of the
// test, in a part of the private space the other integration tests do not use.
func isoPool(t *testing.T) netip.Prefix {
	t.Helper()
	used := itDocker(t, "network", "ls", "-q")
	if strings.Contains(subnetsOfNetworks(strings.Fields(used)), "10.189.") {
		t.Skip("10.189.0.0/16 is in use")
	}
	return netip.MustParsePrefix("10.189.0.0/18")
}

// call runs an action and, when it asks for a confirmation, sends back what it listed.
func (n *isoRig) call(name string, in map[string]any) []string {
	n.t.Helper()
	var confirmed []string
	for range 2 {
		raw, _ := json.Marshal(in)
		out, err := n.x.reg.Invoke(context.Background(), n.admin, name, raw, actions.Options{})
		var ue *actions.UserError
		if errors.As(err, &ue) && ue.Code == codeConfirmReach && confirmed == nil {
			confirmed, in["confirm"] = ue.Names, ue.Names
			continue
		}
		if err != nil {
			n.t.Fatalf("%s %s: %v", name, raw, err)
		}
		// Saved is not applied: nothing may be left over here.
		if b, _ := json.Marshal(out.Out); !strings.Contains(string(b), `"pending":[]`) {
			n.t.Fatalf("%s: not applied: %s", name, b)
		}
		return confirmed
	}
	return confirmed
}

func (n *isoRig) network(name string) int64 {
	n.t.Helper()
	var id int64
	if err := n.x.st.R.QueryRow(`SELECT id FROM networks WHERE name = ?`, name).Scan(&id); err != nil {
		n.t.Fatalf("network %s: %v", name, err)
	}
	return id
}

func (n *isoRig) container(service string) string { return n.x.containerOf(n.t, n.deploy[service]) }

func (n *isoRig) addresses(container string) []string {
	n.t.Helper()
	return strings.Fields(itDocker(n.t, "inspect", "-f", `{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`, container))
}

// fetch asks for http://host:8080 from inside the container.
func isoFetch(container, host string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "wget", "-q", "-T", "2", "-O-", "http://"+host+":8080/cgi-bin/id").Output()
	return strings.TrimSpace(string(out)), err == nil
}

// matrix asks from inside every service for every other one. pairs holds "from>to" of those
// that must reach each other by the name in names[pair] (default: the service's own name);
// every other pair must reach it neither by a name nor at any address it has.
func (n *isoRig) matrix(phase string, names map[string]string) {
	n.t.Helper()
	all := []string{"p/web", "p/api", "p/db", "other/worker"}
	for _, from := range all {
		src := n.container(from)
		for _, to := range all {
			if from == to {
				continue
			}
			dst := n.container(to)
			short := to[strings.Index(to, "/")+1:]
			project := to[:strings.Index(to, "/")]
			want := "app-" + dst[:12]
			if name, ok := names[from+">"+to]; ok {
				if body, ok := isoFetch(src, name); !ok || body != want {
					n.t.Errorf("%s: %s must reach %s as %q: ok=%v %q", phase, from, to, name, ok, body)
				}
				continue
			}
			for _, host := range append(n.addresses(dst), short, short+"."+project+".internal") {
				if body, ok := isoFetch(src, host); ok && body == want {
					n.t.Errorf("%s: %s must NOT reach %s, but did at %s", phase, from, to, host)
				}
			}
		}
	}
}

// open is the matrix of a project nobody has changed.
func openPairs(extra map[string]string) map[string]string {
	m := map[string]string{}
	for _, a := range []string{"web", "api", "db"} {
		for _, b := range []string{"web", "api", "db"} {
			if a != b {
				m["p/"+a+">p/"+b] = b
			}
		}
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func startedAt(t *testing.T, container string) string {
	t.Helper()
	return itDocker(t, "inspect", "-f", "{{.State.StartedAt}}", container)
}

func TestSeparatedAppsCannotReachEachOther(t *testing.T) {
	n := newIsoRig(t)
	n.matrix("as deployed", openPairs(nil))
	webStarted := startedAt(t, n.container("p/web"))

	// web and api on one network, api and db on another: web and db are apart.
	lines := n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{
		{"name": "front", "services": []string{"web", "api"}}, {"name": "back", "services": []string{"api", "db"}}}})
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "can no longer reach") {
		t.Errorf("the separation was not confirmed first: %v", lines)
	}
	separated := map[string]string{"p/web>p/api": "api", "p/api>p/web": "web", "p/api>p/db": "db", "p/db>p/api": "api"}
	n.matrix("separated", separated)
	if got := startedAt(t, n.container("p/web")); got != webStarted {
		t.Errorf("web was restarted: %s then %s", webStarted, got)
	}

	// A shared network joins web and the other project's worker, by the long names only.
	n.call("networks.shared_create", map[string]any{"server": "", "name": "bridge", "members": []map[string]any{
		{"project": "p", "service": "web"}, {"project": "other", "service": "worker"}}})
	separated["p/web>other/worker"] = "worker.other.internal"
	separated["other/worker>p/web"] = "web.p.internal"
	n.matrix("shared", separated)
	if body, ok := isoFetch(n.container("p/web"), "worker"); ok {
		t.Errorf("a shared network gave the short name: %q", body)
	}

	// A restart and a redeploy keep all of it.
	if err := n.ops.ContainerRestart(context.Background(), n.container("p/web"), 1); err != nil {
		t.Fatalf("restart: %v", err)
	}
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	for _, name := range []string{"p/db", "other/worker"} {
		d, err := n.x.deployService(t, n.svc[name], itPeerSnapshot(ref, "/cgi-bin/id", 30))
		if err != nil {
			t.Fatalf("redeploy %s: %v", name, err)
		}
		n.deploy[name] = d
	}
	time.Sleep(time.Second)
	n.matrix("after restart and redeploy", separated)

	// Leaving the shared network and opening the project undoes it.
	n.call("networks.shared_delete", map[string]any{"server": "", "network": n.network("bridge")})
	n.call("networks.preset", map[string]any{"project": "p", "preset": "open"})
	n.matrix("opened again", openPairs(nil))
}

func TestNoInternetCutsTheWayOut(t *testing.T) {
	n := newIsoRig(t)
	// "Outside": a listener of the test on this machine's own address, beyond every bridge of
	// a container that has no way out.
	outside := hostAddress(t)
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.0 200 OK\r\n\r\noutside\n")
			c.(*net.TCPConn).CloseWrite()
			time.AfterFunc(time.Second, func() { c.Close() })
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	out := func() bool {
		b, err := exec.Command("docker", "exec", n.container("p/db"), "wget", "-q", "-T", "2", "-O-", "http://"+outside+":"+port+"/").Output()
		return err == nil && strings.TrimSpace(string(b)) == "outside"
	}
	if !out() {
		t.Skip("a container cannot reach this machine's address, so there is no way out to cut")
	}
	db := n.container("p/db")
	since := startedAt(t, db)
	n.call("networks.save", map[string]any{"project": "p", "internet": []map[string]any{{"service": "db", "on": false}}})
	if out() {
		t.Error("an app without internet still reaches outside")
	}
	// Inside the project it is as before, and others are no nearer.
	n.matrix("db without internet", openPairs(nil))
	if startedAt(t, db) != since {
		t.Error("db was restarted")
	}
	// A new version is offline from its first start.
	ref := os.Getenv("SD_TEST_APP_IMAGE")
	d, err := n.x.deployService(t, n.svc["p/db"], itPeerSnapshot(ref, "/cgi-bin/id", 30))
	if err != nil {
		t.Fatalf("deploy of an offline app: %v", err)
	}
	n.deploy["p/db"] = d
	if out() {
		t.Error("a new version of an app without internet reaches outside")
	}
	n.matrix("db deployed again without internet", openPairs(nil))
	n.call("networks.save", map[string]any{"project": "p", "internet": []map[string]any{{"service": "db", "on": true}}})
	if !out() {
		t.Error("internet allowed again, but there is no way out")
	}
}

// The connection test, from inside the source's network with nothing of the source's image.
func TestConnectionTestSaysWhatItFinds(t *testing.T) {
	if os.Getenv("SD_TEST_BINARY") == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("SD_TEST_BINARY is not set: CI must run the connection test, not skip it")
		}
		t.Skip("SD_TEST_BINARY (a static serverdock program) is not set")
	}
	n := newIsoRig(t)
	try := func() NetworkTestOut {
		out, err := n.x.reg.Invoke(context.Background(), n.admin, "networks.test",
			[]byte(`{"from":{"project":"p","service":"web"},"to":{"project":"p","service":"db"}}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return out.Out.(NetworkTestOut)
	}
	if got := try(); got.Result != "reached" || got.Port != 8080 {
		t.Errorf("in one project: %+v", got)
	}
	mustExec(t, n.x.st, `UPDATE services SET container_port = 9999 WHERE id = ?`, n.svc["p/db"])
	if got := try(); got.Result != "refused" {
		t.Errorf("a port nothing listens on: %+v", got)
	}
	mustExec(t, n.x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, n.svc["p/db"])
	n.call("networks.save", map[string]any{"project": "p", "create": []map[string]any{{"name": "back", "services": []string{"db"}}}})
	if got := try(); got.Result != "not_found" && got.Result != "timeout" {
		t.Errorf("separated: %+v", got)
	}
	if left := itDocker(t, "ps", "-aq", "--filter", "label="+policy.LabelProbe+"=1"); left != "" {
		t.Errorf("a helper was left behind: %s", left)
	}
}

func hostAddress(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		t.Skip("this machine has no route out")
	}
	defer c.Close()
	a := c.LocalAddr().(*net.UDPAddr).IP
	if a.IsLoopback() {
		t.Skip("this machine has only loopback")
	}
	return a.String()
}
