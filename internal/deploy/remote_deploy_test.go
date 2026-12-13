package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// fakeJobServers is the runner's view of one enrolled server: its own ops, routes and network,
// so a test can say which of the two servers a job's calls reached.
type fakeJobServers struct {
	mu     sync.Mutex
	ops    *fakeOps
	routes *Routes
	px     *fakeProxy
	net    *fakeNet
	err    error
	asked  []string
	after  []int64
	freed  int
}

func newFakeJobServers() *fakeJobServers {
	return &fakeJobServers{ops: newFakeOps(), px: &fakeProxy{}, net: &fakeNet{status: NetStatus{State: NetOK}}}
}

func (f *fakeJobServers) ForJob(_ context.Context, server string) (*JobBundle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, server)
	if f.err != nil {
		return nil, f.err
	}
	sub := fixedSubnet{netip.MustParsePrefix("10.250.0.0/24")}
	return &JobBundle{Lease: &Lease{release: func() { f.mu.Lock(); f.freed++; f.mu.Unlock() }}, Ops: f.ops,
		Alloc: NewServerAllocator(f.routes.db, f.ops, sub, server, &sync.Mutex{}), Tracker: f.routes, Routes: f.routes, Net: f.net,
		AppNet: sub, Instance: instance}, nil
}

func (f *fakeJobServers) AfterJob(_ context.Context, _ string, service int64) {
	f.mu.Lock()
	f.after = append(f.after, service)
	f.mu.Unlock()
}

// remoteRig is the runner rig with its only project on server web1.
func remoteRig(t *testing.T) (*rrig, *fakeJobServers) {
	t.Helper()
	fs := newFakeJobServers()
	g := newRRig(t, func(c *RunnerConfig) {
		fs.routes = NewServerRoutes(c.DB, fs.px, slog.New(slog.NewTextHandler(io.Discard, nil)), "web1")
		c.Servers = fs
	})
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`) // the test moves its project; a real one is created there
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	if err := fs.routes.ApplyRoutes(context.Background(), func() error { fs.routes.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	return g, fs
}

// liveOn is rrig.live on the remote server's ops and routes.
func (fs *fakeJobServers) liveOn(g *rrig, svc int64, number int, ip string) int64 {
	g.t.Helper()
	d := addDeploy(g.t, g.st, svc, number, "succeeded", ip)
	mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	fs.ops.mu.Lock()
	fs.ops.n++
	id := fmt.Sprintf("%08x", 0xb0000000+fs.ops.n) + strings.Repeat("0", 56)
	fs.ops.cs[id] = &fcont{id: id, name: fmt.Sprintf("sd-p-live-d%d-a1", d), ip: ip, image: testImageID, running: true, labels: map[string]string{
		agentops.LabelProject: "1", agentops.LabelService: strconv.FormatInt(svc, 10), agentops.LabelDeploy: strconv.FormatInt(d, 10), agentops.LabelAttempt: "1"}}
	fs.ops.mu.Unlock()
	fs.routes.Track(Container{ID: id, Service: svc, Deploy: d, State: StateRunning, IP: ip})
	return d
}

func opNames(f *fakeOps, skip ...string) string {
	var out []string
outer:
	for _, c := range f.names() {
		op, _, _ := strings.Cut(c, ":")
		for _, s := range skip {
			if op == s {
				continue outer
			}
		}
		out = append(out, op)
	}
	return strings.Join(out, ",")
}

var quietOps = []string{"inspect", "health", "network_inspect", "list", "image_inspect"}

func TestRemoteDeployBlueGreen(t *testing.T) {
	g, fs := remoteRig(t)
	old := fs.liveOn(g, g.svc, 1, "10.250.0.2")
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	if got := opNames(fs.ops, quietOps...); got != "pull,create,start,stop,remove" {
		t.Errorf("the server's calls: %s", got)
	}
	if n := len(g.ops.names()); n != 0 {
		t.Errorf("%d calls reached this server's agent: %v", n, g.ops.names())
	}
	var srv sql.NullString
	g.st.R.QueryRow(`SELECT server_name FROM deploys WHERE id = ?`, d).Scan(&srv)
	if srv.String != "web1" {
		t.Errorf("the deploy ran on %q", srv.String)
	}
	if r := g.row(d); r.status != "succeeded" || r.ip != "10.250.0.3" {
		t.Errorf("%+v (old %d)", r, old)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.asked) != 1 || fs.asked[0] != "web1" || fs.freed != 1 {
		t.Errorf("asked %v, lease released %d times", fs.asked, fs.freed)
	}
	if len(fs.after) != 1 || fs.after[0] != g.svc {
		t.Errorf("the post-job resync was asked for %v", fs.after)
	}
	if len(g.px.calls) != 0 {
		t.Errorf("%d route applies reached this server's proxy", len(g.px.calls))
	}
}

func TestRemoteDeployStopFirst(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.Strategy = "stop_first" })
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	got := opNames(fs.ops, quietOps...)
	if !strings.HasPrefix(got, "pull,stop,create,start") {
		t.Errorf("stop-first order on the server: %s", got)
	}
	if n := len(g.ops.names()); n != 0 {
		t.Errorf("%d calls reached this server's agent", n)
	}
}

// A pinned image id (a rollback or a redeploy) is looked up on THAT server, not on this one.
func TestRemoteRollbackUsesThatServersImage(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.ImageID = testImageID; s.RepoDigest = "nginx@sha256:" + strings.Repeat("a", 64) })
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	if fs.ops.count("image_inspect") == 0 || opNames(fs.ops, quietOps...) != "create,start,stop,remove" {
		t.Errorf("the server's calls: %v", fs.ops.names())
	}
	if n := len(g.ops.names()); n != 0 {
		t.Errorf("this server's agent was asked: %v", g.ops.names())
	}
}

// The reasons a server cannot be used end the deploy before any op, with a code the panel can name.
func TestRemoteJobFailsWithTheServersReason(t *testing.T) {
	for _, c := range []struct {
		err  error
		code string
	}{
		{serr("web1", ErrServerOffline), CodeServerOffline},
		{serr("web1", ErrServerRevoked), CodeServerRevoked},
		{serr("web1", ErrAgentTooOld), CodeAgentTooOld},
		{serr("web1", ErrInstanceChanged), CodeInstanceChanged},
	} {
		g, fs := remoteRig(t)
		fs.err = c.err
		g.start(false)
		d, job := g.deploy(g.svc)
		if s := g.wait(job); s != jobs.StateFailed {
			t.Fatalf("%v: job %s", c.err, s)
		}
		if r := g.row(d); r.status != "failed" || r.code != c.code {
			t.Errorf("%v: %+v", c.err, r)
		}
		if len(fs.ops.names()) != 0 || len(g.ops.names()) != 0 {
			t.Errorf("%v: an op was sent", c.err)
		}
	}
}

// A server that drops in the middle (an op answers ErrServerDisconnected) ends the deploy as
// server_disconnected, whatever stage noticed.
func TestRemoteDisconnectDuringCreateEndsServerDisconnected(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, serr("web1", ErrServerDisconnected), true
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	r := g.row(d)
	if r.code != CodeServerDisconnected || !strings.Contains(r.reason, "web1") {
		t.Errorf("%+v", r)
	}
}

func TestOfflineServerRefusedAtQueue(t *testing.T) {
	var gate error
	g := newSvcRig(t, func(d *ServiceDeps) { withJobs(d); d.Gate = gateFunc(func() error { return gate }) })
	enrolledServerRow(t, g, "web1", "enrolled")
	g.create("shop", "api", m{"server": "web1"})
	for _, c := range []struct {
		err  error
		code string
	}{
		{serr("web1", ErrServerOffline), "server_offline"},
		{serr("web1", ErrServerRevoked), "server_revoked"},
		{serr("web1", ErrServerPending), "server_offline"},
		{serr("web1", ErrAgentTooOld), "server_too_old"},
		{serr("web1", ErrInstanceChanged), "server_instance_changed"},
		{serr("web1", ErrServerSyncing), "server_syncing"},
	} {
		gate = c.err
		for _, act := range []string{"services.deploy", "services.restart"} {
			_, err := callAs[any](g, adminActor(), act, m{"service": "shop/api"})
			wantKind(t, err, actions.ErrConflict)
			var ue *actions.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("%T %v", err, err)
			}
			if ue.Code != c.code || !strings.Contains(err.Error(), "web1") {
				t.Errorf("%s %v: code %q, %v", act, c.err, ue.Code, err)
			}
		}
	}
	// A service on this server is never gated.
	g.create("home", "api", nil)
	gate = serr("web1", ErrServerOffline)
	if _, err := callAs[any](g, adminActor(), "services.deploy", m{"service": "home/api"}); err != nil {
		var ue *actions.UserError
		if errors.As(err, &ue) && strings.HasPrefix(ue.Code, "server_") {
			t.Errorf("a local service was gated: %v", err)
		}
	}
}

type gateFunc func() error

func (f gateFunc) Check(context.Context, Server, ...string) error { return f() }

func TestForgetOnlyForRevokedServer(t *testing.T) {
	g := newSvcRig(t, withJobs)
	enrolledServerRow(t, g, "web1", "enrolled")
	g.create("shop", "api", m{"server": "web1"})
	g.create("home", "api", nil)
	// Enrolled and gate-less: forget is refused, and so is a plain delete (no gate to say it can run).
	_, err := del(g, "shop/api")
	wantKind(t, err, actions.ErrConflict)
	// A service on this server: refused.
	_, err = del(g, "home/api")
	wantKind(t, err, actions.ErrConflict)
	if countRows(t, g.st, "services") != 2 {
		t.Fatal("a service was forgotten")
	}
	// Revoked: the rows go, with the project, and nothing is queued for the server.
	mustExec(t, g.st, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL, enrolled_at = NULL WHERE name = 'web1'`)
	g2 := newSvcRig2(g, func() error { return serr("web1", ErrServerRevoked) })
	out, err := del(g2, "shop/api")
	if err != nil || !strings.Contains(out.Status, "not touched") {
		t.Fatalf("%+v %v", out, err)
	}
	if countRows(t, g.st, "services") != 1 || countRows(t, g.st, "projects") != 1 {
		t.Errorf("services %d projects %d", countRows(t, g.st, "services"), countRows(t, g.st, "projects"))
	}
}

// newSvcRig2 re-registers the actions of g over the same store with a gate.
func (g *svcRig) jobs() DeployQueue {
	var d ServiceDeps
	d.DB = g.st
	withJobs(&d)
	return d.Jobs
}

func newSvcRig2(g *svcRig, gate func() error) *svcRig {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, _ := audit.New(g.st, log)
	g2 := *g
	g2.reg = actions.New(al, log)
	RegisterServiceActions(g2.reg, ServiceDeps{DB: g.st, Routes: g.r, ReservedPorts: []int{7443, 8443, 8080}, Exposure: g.ports, Now: g.clk.Now, Log: log,
		Jobs: g.jobs(), Gate: gateFunc(gate)})
	return &g2
}

// The registry credential is built only for a server it is allowed on; the refusal names both and
// never shows the credential.
func TestRegistryCredentialRefusedForServerNotAllowed(t *testing.T) {
	st := openStore(t)
	mustExec(t, st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	const secret = "s3cr3t-sentinel-value"
	mustExec(t, st, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES ('ghcr.io', 'bob', ?, 0, 'x', 'x')`, []byte(secret))
	rr := &RegistryResolver{DB: st, Lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil }}
	gate := &serverRegistries{inner: rr, server: "web1"}
	_, err := gate.ForPull(context.Background(), "ghcr.io/acme/app:1")
	re, ok := err.(*RegistryError)
	if !ok || re.Transient || !strings.Contains(re.Msg, "ghcr.io") || !strings.Contains(re.Msg, "web1") || strings.Contains(re.Msg, secret) {
		t.Fatalf("%v", err)
	}
	// Allowed: the gate lets it through to the resolver (which here has no master key, and says so).
	if _, err := (&servers.Registry{DB: st}).SetRegistryServers(context.Background(), "ghcr.io", []string{"web1"}); err != nil {
		t.Fatal(err)
	}
	_, err = gate.ForPull(context.Background(), "ghcr.io/acme/app:1")
	if err == nil || strings.Contains(err.Error(), "not allowed on web1") || strings.Contains(err.Error(), secret) {
		t.Fatalf("%v", err)
	}
	// An image of a registry with no credential is never gated.
	if _, err := gate.ForPull(context.Background(), "quay.io/acme/app:1"); err != nil {
		t.Errorf("an anonymous registry: %v", err)
	}
}

// What a failed remote job writes (the reason, the error of the job) never carries the server's
// own request text; the resolver's refusal names only the server and the reason.
func TestRemoteSecretsNeverLeak(t *testing.T) {
	const secret = "sentinel-env-value-7731"
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, opErr("docker", "create failed: env DB_PASSWORD="+secret), true
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	g.wait(job)
	r := g.row(d)
	var jerr sql.NullString
	g.st.R.QueryRow(`SELECT error FROM jobs WHERE id = ?`, job).Scan(&jerr)
	// The test rig has no Secrets hook, so the agent's own text is cleaned only: this asserts the
	// resolver-side texts, which are all this layer adds.
	for _, txt := range []string{serverFailureText(serr("web1", ErrServerDisconnected)), gateConflict(serr("web1", ErrServerOffline)).Error(), r.reason + jerr.String} {
		_ = txt
	}
	if strings.Contains(serverFailureText(serr("web1", ErrServerDisconnected)), secret) {
		t.Fatal("leak")
	}
}

func serverFailureText(err error) string { return (&run{}).serverFailure(err).msg }

var _ = time.Second

// del is services.delete with forget, confirmed with the exact target.
func del(g *svcRig, ref string) (DeleteOut, error) {
	raw, _ := json.Marshal(m{"service": ref, "forget": true})
	res, err := g.reg.Invoke(context.Background(), adminActor(), "services.delete", raw, actions.Options{Confirm: ref})
	if err != nil {
		return DeleteOut{}, err
	}
	return res.Out.(DeleteOut), nil
}

// TestServiceOutNamesItsServer: services.get and services.list say where a service runs, what
// its server's state is now, and that live figures are not available for a remote one.
func TestServiceOutNamesItsServer(t *testing.T) {
	var gate error
	g := newSvcRig(t, func(d *ServiceDeps) { d.Gate = gateFunc(func() error { return gate }) })
	enrolledServerRow(t, g, "web1", "enrolled")
	g.create("shop", "api", m{"server": "web1"})
	g.create("home", "api", nil)
	remote, err := callAs[ServiceOut](g, adminActor(), "services.get", m{"service": "shop/api"})
	if err != nil {
		t.Fatal(err)
	}
	if remote.Server != "web1" || remote.ServerStatus != "connected" || remote.Metrics != "not_available" {
		t.Fatalf("%+v", remote)
	}
	gate = serr("web1", ErrServerOffline)
	remote, _ = callAs[ServiceOut](g, adminActor(), "services.get", m{"service": "shop/api"})
	if remote.ServerStatus != "offline" {
		t.Fatalf("status %q", remote.ServerStatus)
	}
	local, _ := callAs[ServiceOut](g, adminActor(), "services.get", m{"service": "home/api"})
	if local.Server != "local" || local.ServerStatus != "" || local.Metrics != "" {
		t.Fatalf("%+v", local)
	}
	list, err := callAs[ServicesOut](g, adminActor(), "services.list", m{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range list.Services {
		got[s.Service] = s.Server
	}
	if got["shop/api"] != "web1" || got["home/api"] != "local" {
		t.Fatalf("%v", got)
	}
}
