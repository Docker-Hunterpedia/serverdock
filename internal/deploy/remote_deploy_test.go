package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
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
	// R-4: the digest is pulled even though the image is there, so the agent records the id.
	if opNames(fs.ops, quietOps...) != "pull,create,start,stop,remove" || !slices.Contains(fs.ops.names(), "pull:nginx@sha256:"+strings.Repeat("a", 64)) {
		t.Errorf("the server's calls: %v", fs.ops.names())
	}
	if n := len(g.ops.names()); n != 0 {
		t.Errorf("this server's agent was asked: %v", g.ops.names())
	}
}

// R-4: an agent that creates only from images it pulled itself refuses a rollback whose image is
// present but not in its pulled set (evicted from its bounded record). The remote deploy pulls
// by digest first, so it succeeds; with no digest known the present image is used as before.
func TestRemoteRollbackPullsByDigestWhenTheAgentForgotTheImage(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	var pulled atomic.Bool
	fs.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		pulled.Store(true)
		return agentops.PullResult{ImageID: testImageID, RepoDigest: "nginx@sha256:" + strings.Repeat("a", 64)}, nil
	}
	fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
		if !pulled.Load() {
			return agentops.CreateResult{}, opErr("refused", "the image was not pulled by this agent"), true
		}
		return agentops.CreateResult{}, nil, false
	}
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.ImageID = testImageID; s.RepoDigest = "nginx@sha256:" + strings.Repeat("a", 64) })
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	if !pulled.Load() {
		t.Fatal("no pull")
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
	// R-12: the kept deploy logs of the forgotten service go with it; another service's stay.
	root := t.TempDir()
	var shop, home int64
	g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop'`).Scan(&shop)
	g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'home'`).Scan(&home)
	for _, id := range []int64{shop, home} {
		dir := filepath.Join(root, strconv.FormatInt(id, 10))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "1.log"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g2 := newSvcRig2(g, func() error { return serr("web1", ErrServerRevoked) }, func(d *ServiceDeps) { d.LogRoot = root })
	out, err := del(g2, "shop/api")
	if err != nil || !strings.Contains(out.Status, "not touched") {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, strconv.FormatInt(shop, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the forgotten service's deploy logs are still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, strconv.FormatInt(home, 10), "1.log")); err != nil {
		t.Errorf("another service's logs were removed: %v", err)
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

func newSvcRig2(g *svcRig, gate func() error, mods ...func(*ServiceDeps)) *svcRig {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, _ := audit.New(g.st, log)
	g2 := *g
	g2.reg = actions.New(al, log)
	deps := ServiceDeps{DB: g.st, Routes: g.r, ReservedPorts: []int{7443, 8443, 8080}, Exposure: g.ports, Now: g.clk.Now, Log: log,
		Jobs: g.jobs(), Gate: gateFunc(gate)}
	for _, m := range mods {
		m(&deps)
	}
	RegisterServiceActions(g2.reg, deps)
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
	_, _, err := gate.ForPull(context.Background(), "ghcr.io/acme/app:1")
	re, ok := err.(*RegistryError)
	if !ok || re.Transient || !strings.Contains(re.Msg, "ghcr.io") || !strings.Contains(re.Msg, "web1") || strings.Contains(re.Msg, secret) {
		t.Fatalf("%v", err)
	}
	// Allowed: the gate lets it through to the resolver (which here has no master key, and says so).
	if _, err := (&servers.Registry{DB: st}).SetRegistryServers(context.Background(), "ghcr.io", []string{"web1"}); err != nil {
		t.Fatal(err)
	}
	_, _, err = gate.ForPull(context.Background(), "ghcr.io/acme/app:1")
	if err == nil || strings.Contains(err.Error(), "not allowed on web1") || strings.Contains(err.Error(), secret) {
		t.Fatalf("%v", err)
	}
	// An image of a registry with no credential is never gated.
	if _, _, err := gate.ForPull(context.Background(), "quay.io/acme/app:1"); err != nil {
		t.Errorf("an anonymous registry: %v", err)
	}
}

// R-6: text an agent returns on a remote server (create, pull, health) may carry a secret of the
// service. Whatever the failure, nothing the hub writes (deploy reason, job error, audit rows, any
// table) and nothing it logs holds the sentinel; the resolver's own refusals name only the server.
func TestRemoteSecretsNeverLeak(t *testing.T) {
	const secret = "sentinel-env-value-7731"
	for _, c := range []struct {
		name  string
		setup func(fs *fakeJobServers)
	}{
		{"create", func(fs *fakeJobServers) {
			fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
				return agentops.CreateResult{}, opErr("docker", "create failed: env DB_PASSWORD="+secret), true
			}
		}},
		{"pull", func(fs *fakeJobServers) {
			fs.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
				return agentops.PullResult{}, opErr("docker", "pull failed: unauthorized: auth="+secret)
			}
		}},
		{"health", func(fs *fakeJobServers) {
			fs.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
				return agentops.HealthResult{}, opErr("docker", "probe: Authorization: Bearer "+secret)
			}
		}},
		{"disconnect", func(fs *fakeJobServers) {
			fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
				return agentops.CreateResult{}, serr("web1", ErrServerDisconnected), true
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs bytes.Buffer
			fs := newFakeJobServers()
			g := newRRig(t, func(rc *RunnerConfig) {
				fs.routes = NewServerRoutes(rc.DB, fs.px, slog.New(slog.NewTextHandler(io.Discard, nil)), "web1")
				rc.Servers = fs
				rc.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				rc.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(secret), nil }
			})
			mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
			mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
			mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
			if err := fs.routes.ApplyRoutes(context.Background(), func() error { fs.routes.state.replace(nil); return nil }); err != nil {
				t.Fatal(err)
			}
			fs.liveOn(g, g.svc, 1, "10.250.0.2")
			c.setup(fs)
			g.start(false)
			d, job := g.deploy(g.svc)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatalf("the job ended %s (%+v)", s, g.row(d))
			}
			if r := g.row(d); r.status != "failed" || r.reason == "" {
				t.Fatalf("%+v", r)
			}
			g.stop()
			if strings.Contains(logs.String(), secret) {
				t.Errorf("the log holds the secret:\n%s", logs.String())
			}
			// Every text column of every table (the deploy's reason, the job's error, the audit rows).
			tables, err := g.st.R.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for tables.Next() {
				var n string
				tables.Scan(&n)
				names = append(names, n)
			}
			tables.Close()
			for _, tb := range names {
				rows, err := g.st.R.Query(`SELECT * FROM "` + tb + `"`)
				if err != nil {
					t.Fatal(err)
				}
				cols, _ := rows.Columns()
				for rows.Next() {
					vals := make([]any, len(cols))
					ptrs := make([]any, len(cols))
					for i := range vals {
						ptrs[i] = &vals[i]
					}
					rows.Scan(ptrs...)
					for i, v := range vals {
						if strings.Contains(fmt.Sprint(v), secret) {
							t.Errorf("table %s column %s holds the secret", tb, cols[i])
						}
					}
				}
				rows.Close()
			}
		})
	}
}

// R-3: only a missing row means this server; a read error is an error, never "local".
func TestServerOfFallsBackToLocalOnlyWithoutARow(t *testing.T) {
	g, _ := remoteRig(t)
	r := g.runner
	ctx := context.Background()
	if srv, err := r.serverOfService(ctx, g.svc); err != nil || srv.Name != "web1" {
		t.Fatalf("%+v %v", srv, err)
	}
	if srv, err := r.serverOfService(ctx, 9999); err != nil || !srv.Local {
		t.Fatalf("a missing service: %+v %v", srv, err)
	}
	if srv, svc, err := r.serverOfJobDeploy(ctx, 9999); err != nil || !srv.Local || svc != 0 {
		t.Fatalf("a job with no deploy: %+v %d %v", srv, svc, err)
	}
	dead, cancel := context.WithCancel(ctx)
	cancel()
	if srv, err := r.serverOfService(dead, g.svc); err == nil || srv.Local {
		t.Fatalf("a read error answered %+v %v", srv, err)
	}
	if srv, _, err := r.serverOfJobDeploy(dead, 1); err == nil || srv.Local {
		t.Fatalf("a read error answered %+v %v", srv, err)
	}
	if srv, err := r.ServiceServer(dead, g.svc); err == nil || srv.Local {
		t.Fatalf("ServiceServer: %+v %v", srv, err)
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

// fakeViewServers answers only View: the state map of a server and whether it is synced.
type fakeViewServers struct {
	DomainServers
	v ServerView
}

func (f *fakeViewServers) View(context.Context, string) ServerView { return f.v }

// R-1: a remote service's state comes from ITS server's state map, and only while that server's
// current session is synced; otherwise it is "unknown" with the last state and its age. This
// server's own map (which says "running" here) is never used for it.
func TestRemoteServiceStateComesFromItsServer(t *testing.T) {
	routes := NewRoutes(nil, &fakeProxy{}, nil)
	fv := &fakeViewServers{v: ServerView{Routes: routes}}
	g := newSvcRig(t, func(d *ServiceDeps) { d.Servers = fv; d.Gate = gateFunc(func() error { return nil }) })
	enrolledServerRow(t, g, "web1", "enrolled")
	g.create("shop", "api", m{"server": "web1"})
	var svc int64
	if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop'`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	dep := addDeploy(t, g.st, svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	// This server's map holds a running container of the same ids: it must not be read.
	g.r.state.replace([]Container{{ID: strings.Repeat("a", 64), Service: svc, Deploy: dep, State: StateRunning, IP: "10.250.0.2"}})
	get := func() ServiceOut {
		t.Helper()
		o, err := callAs[ServiceOut](g, adminActor(), "services.get", m{"service": "shop/api"})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	// Not synced, never synced since the start: unknown, nothing known.
	if o := get(); o.State != ServiceUnknown || o.LastKnownState != "" || o.StateAgeS != nil {
		t.Fatalf("never synced: %+v", o)
	}
	// Not synced now, but a map and an earlier sync: unknown with the last state and its age.
	routes.state.replace([]Container{{ID: strings.Repeat("b", 64), Service: svc, Deploy: dep, State: "exited", IP: "10.250.0.2"}})
	fv.v.AsOf = g.clk.Now().Add(-90 * time.Second)
	o := get()
	if o.State != ServiceUnknown || o.LastKnownState != ServiceExited || o.StateAgeS == nil || *o.StateAgeS != 90 {
		t.Fatalf("not synced: %+v", o)
	}
	// Synced: the server's own state.
	fv.v.Synced = true
	if o := get(); o.State != ServiceExited || o.LastKnownState != "" || o.StateAgeS != nil {
		t.Fatalf("synced: %+v", o)
	}
	routes.state.replace([]Container{{ID: strings.Repeat("b", 64), Service: svc, Deploy: dep, State: StateRunning, IP: "10.250.0.2"}})
	list, err := callAs[ServicesOut](g, adminActor(), "services.list", m{})
	if err != nil || len(list.Services) != 1 || list.Services[0].State != ServiceRunning {
		t.Fatalf("list: %+v %v", list, err)
	}
}

// ---- the D10 rows (R-7) ----

// Disconnect during pull: nothing changed, the old version serves; failed server_disconnected, app safe.
func TestRemoteDisconnectDuringPull(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	fs.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{}, serr("web1", ErrServerDisconnected)
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	r := g.row(d)
	if r.code != CodeServerDisconnected || r.appSafe != AppSafeYes || r.stage != StagePull {
		t.Errorf("%+v", r)
	}
	if fs.ops.count("create") != 0 {
		t.Error("a container was created after the pull failed")
	}
}

// Disconnect during the switch: no commit, the candidate is kept for the sync to remove, and the
// app's state is unknown (the server's table may already point at the candidate). The switch only
// sends something when the service has a domain: a remote service has no port route.
func TestRemoteDisconnectDuringSwitch(t *testing.T) {
	fs := newFakeJobServers()
	dpx := &fakeDomProxy{certs: newFakeCerts()}
	g := newRRig(t, func(c *RunnerConfig) {
		dpx.st = c.DB
		fs.routes = NewServerRoutes(c.DB, dpx, slog.New(slog.NewTextHandler(io.Discard, nil)), "web1")
		c.Servers = fs
	})
	if err := fs.routes.SetDomains(DomainConfig{Store: domainstore.New(g.st, nil), PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('app.example.com', 'app', ?, 'x')`, g.svc)
	if err := fs.routes.ApplyRoutes(context.Background(), func() error { fs.routes.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	old := fs.liveOn(g, g.svc, 1, "10.250.0.2")
	dpx.failWith = serr("web1", ErrServerDisconnected)
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	r := g.row(d)
	if r.code != CodeServerDisconnected || r.appSafe != AppSafeUnknown || r.status != "failed" {
		t.Errorf("%+v", r)
	}
	var active int64
	g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, g.svc).Scan(&active)
	if active != old {
		t.Errorf("a failed switch committed: active %d, old %d", active, old)
	}
	if fs.ops.count("remove") != 0 {
		t.Errorf("the candidate was removed by a job that could not reach the server: %v", fs.ops.names())
	}
}

// Disconnect after the commit: the deploy SUCCEEDED; the previous version's removal is left to the
// sync and the stage says so.
func TestRemoteDisconnectAfterCommitSucceeds(t *testing.T) {
	g, fs := remoteRig(t)
	old := fs.liveOn(g, g.svc, 1, "10.250.0.2")
	oldCtr := ""
	fs.ops.mu.Lock()
	for id, c := range fs.ops.cs {
		if c.running {
			oldCtr = id
		}
	}
	fs.ops.mu.Unlock()
	fs.ops.stopErrFn = func(id string) error {
		if id == oldCtr {
			return serr("web1", ErrServerDisconnected)
		}
		return nil
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	if r := g.row(d); r.status != "succeeded" {
		t.Errorf("%+v", r)
	}
	var detail string
	g.st.R.QueryRow(`SELECT detail FROM deploy_stages WHERE deploy_id = ? AND stage = ?`, d, StageStopOld).Scan(&detail)
	if !strings.Contains(detail, "could not be stopped") || !strings.Contains(detail, "next resync removes it") {
		t.Errorf("stop_old detail %q", detail)
	}
	var active int64
	g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, g.svc).Scan(&active)
	if active != d || active == old {
		t.Errorf("active %d, new %d", active, d)
	}
}

// Disconnect in a stop-first gap: the old version is stopped and the new one never started; the
// deploy fails with the app NOT safe (it needs attention until the sync starts the old version).
func TestRemoteDisconnectInStopFirstGap(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	var down atomic.Bool // the server stays gone: the old version cannot be started again either
	fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
		down.Store(true)
		return agentops.CreateResult{}, serr("web1", ErrServerDisconnected), true
	}
	fs.ops.startErrFn = func(string) error {
		if down.Load() {
			return serr("web1", ErrServerDisconnected)
		}
		return nil
	}
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.Strategy = "stop_first" })
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	r := g.row(d)
	if r.code != CodeServerDisconnected || r.appSafe != AppSafeNo {
		t.Errorf("%+v", r)
	}
}

// Revoke during a deploy: the next op answers ErrServerRevoked; the deploy fails server_revoked and
// nothing more is sent to that server.
func TestRemoteRevokeDuringDeploy(t *testing.T) {
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	fs.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, serr("web1", ErrServerRevoked), true
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	r := g.row(d)
	if r.code != CodeServerRevoked || !strings.Contains(r.reason, "web1") {
		t.Errorf("%+v", r)
	}
	if fs.ops.count("start") != 0 {
		t.Errorf("an op was sent after the revoke: %v", fs.ops.names())
	}
}

type credGate struct{ asked atomic.Int32 }

func (c *credGate) ForPull(context.Context, string) (string, bool, error) {
	c.asked.Add(1)
	return "Basic local-credential", false, nil
}

// R-10: a remote bundle without its own credential gate never inherits this server's resolver
// (which would send a stored credential to any server): the job fails before it pulls.
func TestRemoteJobWithoutItsCredentialGateFailsClosed(t *testing.T) {
	local := &credGate{}
	fs := newFakeJobServers()
	g := newRRig(t, func(c *RunnerConfig) {
		fs.routes = NewServerRoutes(c.DB, fs.px, slog.New(slog.NewTextHandler(io.Discard, nil)), "web1")
		c.Servers = fs
		c.Registries = local
	})
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	if err := fs.routes.ApplyRoutes(context.Background(), func() error { fs.routes.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("job %s (%+v)", s, g.row(d))
	}
	if local.asked.Load() != 0 || fs.ops.count("pull") != 0 {
		t.Errorf("the local gate was asked %d times, %d pulls", local.asked.Load(), fs.ops.count("pull"))
	}
	if r := g.row(d); !strings.Contains(r.reason, "credential gate") || r.code != CodePolicy {
		t.Errorf("%+v", r)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.freed != 1 {
		t.Errorf("the lease was released %d times", fs.freed)
	}
}
