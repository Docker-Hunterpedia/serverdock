package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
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
