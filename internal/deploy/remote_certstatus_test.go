package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

// certRig is web1 with a domain on its app, known before the server connects.
func certRig(t *testing.T) *syncRig {
	t.Helper()
	g := newSyncRig(t)
	g.ss.cfg.Domains = domainstore.New(g.DB, nil)
	g.ss.cfg.PanelHosts = func() []string { return nil }
	svc := g.service(t, "web1", "shop", "api")
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('app.example.org', 'app', ?, 'x')`, svc)
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}}
	return g
}

// restarted is one restart of ServerDock as the server's routes see it: nothing remembered,
// and the sync of a new session.
func (g *syncRig) restarted(t *testing.T, a *hubtest.Agent, ops map[string]agent.Handler) *hubtest.Agent {
	t.Helper()
	old := g.WaitSession(t, "web1", 0)
	a.Stop()
	<-old.Closed()
	g.ss.mu.Lock()
	delete(g.ss.bundles, "web1")
	g.ss.mu.Unlock()
	a = g.Reconnect(t, "web1", ops)
	select {
	case <-g.WaitSession(t, "web1", old.Seq).Synced():
	case <-time.After(20 * time.Second):
		t.Fatal("the new session did not sync")
	}
	return a
}

func (g *syncRig) restarts(t *testing.T) (recorded int, paused bool) {
	t.Helper()
	rs, err := g.ss.cfg.Domains.Restarts(context.Background(), "app.example.org")
	if err != nil {
		t.Fatal(err)
	}
	d, err := g.ss.cfg.Domains.Get(context.Background(), "app.example.org")
	if err != nil {
		t.Fatal(err)
	}
	return len(rs), d.AcmePaused
}

// A sync asks cert_status over its own session, so it does not wait for itself; restarts of
// ServerDock with the certificate present count and pause nothing.
func TestSyncAsksTheCertificatesOverItsOwnSession(t *testing.T) {
	g := certRig(t)
	g.box.trusted = true
	start := time.Now()
	a := g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	select {
	case <-g.WaitSession(t, "web1", 0).Synced():
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not sync")
	}
	if took := time.Since(start); took >= g.res.cfg.SyncWait {
		t.Errorf("the sync took %s: it waited for itself", took)
	}
	for range 3 {
		a = g.restarted(t, a, g.box.handlers())
	}
	if g.box.indexOf("cert_status") < 0 {
		t.Error("the server was never asked")
	}
	if n, paused := g.restarts(t); n != 0 || paused {
		t.Errorf("%d restarts recorded, paused %v", n, paused)
	}
}

// A restart of ServerDock is no restart of an enrolled server's proxy: it may run exactly this
// list with an order under way, and a pause would make the load that cancels it. So a name
// without a certificate is not paused by the first send, and only a load the server reports is
// counted.
func TestRestartsOfServerDockDoNotPauseAnEnrolledServersName(t *testing.T) {
	for _, c := range []struct {
		loads int
		deaf  bool // the server cannot be asked again once it has the list
	}{{0, false}, {1, false}, {1, true}} {
		t.Run(fmt.Sprintf("loads-%d-deaf-%v", c.loads, c.deaf), func(t *testing.T) {
			g := certRig(t) // the certificate is not there yet
			var sent atomic.Bool
			status := g.box.handlers()[agent.OpCertStatus]
			apply := g.box.handlers()[agent.OpProxyApply]
			g.box.extra = map[string]agent.Handler{agent.OpCertStatus: func(ctx context.Context, raw json.RawMessage, o *agent.Out) (any, error) {
				if c.deaf && sent.Load() {
					return nil, errors.New("no")
				}
				return status(ctx, raw, o)
			}, agent.OpProxyApply: func(ctx context.Context, raw json.RawMessage, o *agent.Out) (any, error) {
				sent.Store(true)
				out, err := apply(ctx, raw, o)
				if err != nil {
					return nil, err
				}
				res := out.(agentops.ApplyResult)
				res.Loads = c.loads
				return res, nil
			}}
			a := g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
			select {
			case <-g.WaitSession(t, "web1", 0).Synced():
			case <-time.After(20 * time.Second):
				t.Fatal("the session did not sync")
			}
			for range 3 {
				sent.Store(false)
				a = g.restarted(t, a, g.box.handlers())
			}
			n, paused := g.restarts(t)
			if paused {
				t.Error("the name was paused")
			}
			if want := 4 * c.loads; n != want {
				t.Errorf("%d restarts recorded, want %d", n, want)
			}
			g.box.mu.Lock()
			defer g.box.mu.Unlock()
			if len(g.box.applies) == 0 || len(g.box.applies[len(g.box.applies)-1].Domains) != 1 || g.box.applies[len(g.box.applies)-1].Domains[0].Paused {
				t.Errorf("the list the server holds: %+v", g.box.applies)
			}
		})
	}
}

// A server that cannot say which certificates it has: nothing is sent, nothing is counted,
// and the sync says why.
func TestServerThatCannotBeAskedCountsNoRestart(t *testing.T) {
	g := certRig(t)
	ops := g.box.handlers()
	ops[agent.OpCertStatus] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return nil, errors.New("no")
	}
	a := g.EnrolledAgent(t, "web1", ops, nil)
	select {
	case <-g.WaitSession(t, "web1", 0).Synced():
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not sync")
	}
	for range 2 {
		a = g.restarted(t, a, ops)
	}
	if n, paused := g.restarts(t); n != 0 || paused {
		t.Errorf("%d restarts recorded, paused %v", n, paused)
	}
	if i := g.box.indexOf("proxy_apply"); i >= 0 {
		t.Errorf("routes were sent: %v", g.box.ops())
	}
	g.ss.Routes("web1").ForgetApplied(context.Background())
	lease, err := g.res.ForRead(context.Background(), RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	err = g.ss.Routes("web1").RefreshNoRetry(WithLease(context.Background(), lease))
	if err == nil || !strings.Contains(err.Error(), "asking for the certificates of the names") {
		t.Errorf("the send: %v", err)
	}
}

// An agent without dns01/1 refuses a question that names a wildcard. The wildcard is not
// asked about, so it does not hold up the routes of that server.
func TestWildcardDoesNotBlockAnOlderAgent(t *testing.T) {
	g := certRig(t)
	var svc int64
	if err := g.DB.R.QueryRow(`SELECT service_id FROM domains`).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.DB, `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.org', 'z', 'a', 'refused', 'x', 'x')`)
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, challenge, zone_id, created_at) VALUES ('*.example.org', 'app', ?, 'dns', 1, 'x')`, svc)
	ops := g.box.handlers()
	answer := ops[agent.OpCertStatus]
	ops[agent.OpCertStatus] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		if strings.Contains(string(raw), "*.") {
			return nil, errors.New("not a host name")
		}
		return answer(ctx, raw, out)
	}
	g.box.trusted = true
	g.EnrolledAgent(t, "web1", ops, nil)
	select {
	case <-g.WaitSession(t, "web1", 0).Synced():
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not sync")
	}
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	if len(g.box.applies) == 0 || len(g.box.applies[len(g.box.applies)-1].Domains) != 1 {
		t.Fatalf("routes sent: %+v", g.box.applies)
	}
}

// The question goes under the send's own lease or not at all: waiting for a sync here would
// hold the route lock that the sync needs.
func TestCertStatusOfAServerNeedsALease(t *testing.T) {
	g := certRig(t)
	_, err := g.ss.Routes("web1").dom.cfg.Status(context.Background(), []string{"app.example.org"})
	if !errors.Is(err, ErrNoLease) {
		t.Errorf("without a lease: %v", err)
	}
}

// pausedOnWeb1 is a domain of web1 that is paused, in the database and in the list the server
// holds, its certificate present. deaf makes the server unable to take a new list.
func pausedOnWeb1(t *testing.T) (g *remoteDomRig, deaf *atomic.Bool) {
	t.Helper()
	g = newRemoteDomRig(t)
	deaf = &atomic.Bool{}
	ops := g.box.handlers()
	answer := ops[agent.OpCertStatus]
	ops[agent.OpCertStatus] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		if deaf.Load() {
			return nil, errors.New("no")
		}
		return answer(ctx, raw, out)
	}
	g.box.trusted = true
	g.EnrolledAgent(t, "web1", ops, nil)
	<-g.WaitSession(t, "web1", 0).Synced()
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.DB, `UPDATE domains SET acme_paused = 1, paused_until = '2000-01-01T00:00:00Z'`)
	mustExec(t, g.DB, `DELETE FROM acme_restart_log`)
	lease, err := g.res.For(context.Background(), RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := g.ss.Routes("web1").RefreshNoRetry(WithLease(context.Background(), lease)); err != nil {
		t.Fatal(err)
	}
	if !g.sentPaused(t) {
		t.Fatal("the server does not hold the pause")
	}
	return g, deaf
}

// sentPaused is whether the last list web1 took has the domain paused.
func (g *remoteDomRig) sentPaused(t *testing.T) bool {
	t.Helper()
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	a := g.box.applies[len(g.box.applies)-1]
	if len(a.Domains) != 1 {
		t.Fatalf("domains sent: %+v", a.Domains)
	}
	return a.Domains[0].Paused
}

// The end of a pause reaches the server of the name, by the job and by "Try again now".
func TestResumeReachesAnEnrolledServer(t *testing.T) {
	g, _ := pausedOnWeb1(t)
	res, err := g.reg.SystemInvoker().Invoke(context.Background(), "domains.resume_acme", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Out.(jobRunOut); o.NotApplied || len(o.Names) != 1 {
		t.Errorf("%+v", o)
	}
	if g.sentPaused(t) {
		t.Error("the server still has the name paused")
	}
}

func TestRetryReachesAnEnrolledServer(t *testing.T) {
	g, _ := pausedOnWeb1(t)
	out, err := g.call("domains.retry", m{"name": "app.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(DomainChangeOut); !o.Applied || o.Domain.State != domains.StateSecure {
		t.Errorf("%+v", o)
	}
	if g.sentPaused(t) {
		t.Error("the server still has the name paused")
	}
}

// A server that did not get the list: "Try again now" says so.
func TestRetryIsHonestWhenTheServerDidNotGetIt(t *testing.T) {
	g, deaf := pausedOnWeb1(t)
	deaf.Store(true)
	// The list cannot be sent (the question a load needs fails), while the state can be read.
	g.box.mu.Lock()
	before := len(g.box.applies)
	g.box.mu.Unlock()
	out, err := g.call("domains.retry", m{"name": "app.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	o := out.(DomainChangeOut)
	if o.Applied || o.Domain.State == domains.StateSecure || !strings.Contains(o.Notice, "web1") {
		t.Errorf("%+v", o)
	}
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	if len(g.box.applies) != before {
		t.Error("a list was sent")
	}
}

// The pause job asks this server's proxy, which knows nothing of an enrolled server's names.
func TestPauseJobLeavesEnrolledServersNames(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	// This server's proxy answers, and knows nothing of another server's certificates.
	g.routes.dom.cfg.Status = func(_ context.Context, names []string) ([]agentops.HostCertStatus, error) {
		out := make([]agentops.HostCertStatus, len(names))
		for i, n := range names {
			out[i] = agentops.HostCertStatus{Host: n, Source: "none"}
		}
		return out, nil
	}
	mustExec(t, g.DB, `DELETE FROM acme_restart_log`)
	if err := g.ds.RecordRestarts(context.Background(), []string{"app.example.org"}, domainstore.RestartLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := g.reg.SystemInvoker().Invoke(context.Background(), "domains.pause_acme", json.RawMessage(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	d, err := g.ds.Get(context.Background(), "app.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if d.AcmePaused {
		t.Error("the name was paused")
	}
}

// With the certificate present the fake says "not present" for a paused name, as the proxy does.
func TestFakeHasNoCertificateForAPausedName(t *testing.T) {
	g, _ := pausedOnWeb1(t)
	lease, err := g.res.ForRead(context.Background(), RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	sts, err := lease.Ops.CertStatus(context.Background(), []string{"app.example.org"})
	if err != nil || len(sts) != 1 || sts[0].Present {
		t.Errorf("%+v %v", sts, err)
	}
}

// "Try again now" a second time, after the server did not get the list: it is sent again.
// A standing error of this server's own proxy does not come in between.
func TestSecondRetrySendsAgain(t *testing.T) {
	g, deaf := pausedOnWeb1(t)
	deaf.Store(true)
	if _, err := g.call("domains.retry", m{"name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	deaf.Store(false)
	own := g.routes.dom
	own.mu.Lock()
	own.configErr = "bad"
	own.mu.Unlock()
	// A minute later: a fresh set of actions has a fresh limit.
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Routes: g.routes, DomainStore: g.ds, Servers: g.ss, Gate: g.res, Log: log})
	out, err := g.call("domains.retry", m{"name": "app.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(DomainChangeOut); !o.Applied {
		t.Errorf("%+v", o)
	}
	if g.sentPaused(t) {
		t.Error("the server still has the name paused")
	}
}

// The text of the state read before does not stay under "the server did not get it".
func TestRetryBehindDropsTheOldText(t *testing.T) {
	o := (&svcDeps{}).retryOutOn("web1", true, DomainOut{State: domains.StateSettingUp, Message: &domains.Message{Heading: "old"}})
	if o.Domain.Code != domains.CodeStatusMissing || o.Domain.Message != nil {
		t.Errorf("%+v", o.Domain)
	}
}

// A name with a DNS check is never sent to an agent without dns01/1: not asked for, not counted.
func TestDNSNameIsNotCountedOnAnOlderAgent(t *testing.T) {
	g := certRig(t)
	mustExec(t, g.DB, `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.org', 'z', 'a', 'refused', 'x', 'x')`)
	mustExec(t, g.DB, `UPDATE domains SET challenge = 'dns', zone_id = 1`)
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	select {
	case <-g.WaitSession(t, "web1", 0).Synced():
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not sync")
	}
	if g.box.indexOf("cert_status") >= 0 {
		t.Error("asked about a name that is not sent")
	}
	if n, _ := g.restarts(t); n != 0 {
		t.Errorf("%d restarts recorded", n)
	}
}
