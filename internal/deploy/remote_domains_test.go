package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

type remoteDomRig struct {
	*syncRig
	reg   *actions.Registry
	ds    *domainstore.Store
	local *fakeDomProxy
	svc   int64 // on web1
	lsvc  int64 // on this server

	routes *Routes
	al     actions.Sink
}

func newRemoteDomRig(t *testing.T) *remoteDomRig {
	t.Helper()
	g := &remoteDomRig{syncRig: newSyncRig(t)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g.ds = domainstore.New(g.DB, nil)
	g.ss.cfg.Domains = g.ds // before the first sync builds the server's routes
	g.ss.cfg.PanelHosts = func() []string { return nil }
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	g.local = &fakeDomProxy{certs: newFakeCerts(), st: g.DB}
	routes := NewRoutes(g.DB, g.local, log)
	if err := routes.SetDomains(DomainConfig{Store: g.ds, PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := routes.ApplyRoutes(context.Background(), func() error { routes.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	g.routes, g.al = routes, al
	box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Box: box, Routes: routes, DomainStore: g.ds, Servers: g.ss, Gate: g.res, Log: log})
	g.svc = g.service(t, "web1", "shop", "api")
	mustExec(t, g.DB, `INSERT INTO projects(name, created_at) VALUES ('p', 'x')`)
	var pid int64
	if err := g.DB.R.QueryRow(`SELECT id FROM projects WHERE name = 'p'`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	g.lsvc = addServiceTo(t, g.DB, pid, "web")
	mustExec(t, g.DB, `UPDATE services SET container_port = 80 WHERE id = ?`, g.lsvc)
	return g
}

// confirmOf is what a person types for a destructive action: the input's name.
func confirmOf(in any) string {
	f, _ := in.(m)
	s, _ := f["name"].(string)
	return s
}

func (g *remoteDomRig) call(name string, in any) (any, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), name, raw, actions.Options{Confirm: confirmOf(in)})
	return res.Out, err
}

func (g *remoteDomRig) lastApply() (int, []string) {
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	if len(g.box.applies) == 0 {
		return 0, nil
	}
	a := g.box.applies[len(g.box.applies)-1]
	var hosts []string
	for _, d := range a.Domains {
		hosts = append(hosts, d.Host)
	}
	return len(g.box.applies), hosts
}

func TestRemoteDomainGoesToItsServerOnly(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1")
	before, _ := g.lastApply()
	localBefore := len(g.local.args)
	out, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.(DomainChangeOut).Applied {
		t.Fatalf("%+v", out)
	}
	n, hosts := g.lastApply()
	if n <= before || len(hosts) != 1 || hosts[0] != "app.example.org" {
		t.Fatalf("the server's apply: %d (was %d) %v", n, before, hosts)
	}
	if len(g.local.args) != localBefore {
		t.Fatalf("this server's proxy was sent %d applies", len(g.local.args)-localBefore)
	}
	// A domain of a service on this server goes to this server's proxy and never to web1's.
	if _, err := g.call("domains.add", m{"service": "p/web", "name": "home.example.org"}); err != nil {
		t.Fatal(err)
	}
	_, hosts = g.lastApply()
	if len(hosts) != 1 || hosts[0] != "app.example.org" || len(g.local.args) == 0 {
		t.Fatalf("hosts on web1 %v, local applies %d", hosts, len(g.local.args))
	}
	for _, a := range g.local.args {
		for _, d := range a.Domains {
			if d.Host == "app.example.org" {
				t.Fatal("web1's domain reached this server's proxy")
			}
		}
	}
}

// The panel domain is this server's: an enrolled server's route list never carries it.
func TestPanelDomainNeverOnRemote(t *testing.T) {
	g := newRemoteDomRig(t)
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('panel.example.org', 'panel', NULL, 'acme', 'x')`)
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	for _, a := range g.box.applies {
		if a.Panel != nil || len(a.Uploaded) != 0 {
			t.Fatalf("an apply to web1 carried the panel or an upload: %+v", a)
		}
		for _, d := range a.Domains {
			if d.Host == "panel.example.org" {
				t.Fatal("the panel domain was sent to web1")
			}
		}
	}
}

func TestUploadRefusedForRemoteDomain(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1")
	_, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org", "source": "upload"})
	wantKindErr(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "private key") {
		t.Errorf("%v", err)
	}
	// Moving one to a remote service, and a stored certificate for one, are refused as well.
	if _, err := g.call("domains.add", m{"service": "p/web", "name": "home.example.org"}); err != nil {
		t.Fatal(err)
	}
	_, err = g.call("domains.move", m{"name": "home.example.org", "service": "shop/api"})
	wantKindErr(t, err, actions.ErrConflict)
}

func wantKindErr(t *testing.T, err error, kind error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "") {
		t.Fatalf("no error")
	}
	var ue *actions.UserError
	if !asUserErr(err, &ue) || ue.Kind != kind {
		t.Fatalf("%v", err)
	}
}

// An offline server's domain is "unknown", never "secure"; adding one is refused with the reason.
func TestRemoteCertStatusUnknownWhenOffline(t *testing.T) {
	g := newRemoteDomRig(t)
	a := g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	s := g.WaitSession(t, "web1", 0)
	<-s.Synced()
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := g.Hub.Get("web1"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	out, err := g.call("domains.list", m{"service": "shop/api"})
	if err != nil {
		t.Fatal(err)
	}
	ds := out.(DomainsOut).Domains
	if len(ds) != 1 || ds[0].State != "unknown" {
		t.Fatalf("%+v", ds)
	}
	_, err = g.call("domains.add", m{"service": "shop/api", "name": "two.example.org"})
	wantKindErr(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "web1") {
		t.Errorf("%v", err)
	}
}

// The restart budget is counted in the hub before each apply that loads, per name.
func TestRestartBudgetCountsRemoteApplies(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	rs, err := g.ds.Restarts(context.Background(), "app.example.org")
	if err != nil || len(rs) < 1 {
		t.Fatalf("restarts %v %v", rs, err)
	}
}

// Without proxy/1 (an agent without --proxy) adding a domain is refused with the fix.
func TestRemoteDomainRefusedWithoutProxyCap(t *testing.T) {
	g := newRemoteDomRig(t)
	g.box.caps = []string{"deploy/1"}
	g.start(t, "web1")
	_, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"})
	wantKindErr(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "--proxy") {
		t.Errorf("%v", err)
	}
	if countRows(t, g.DB, "domains") != 0 {
		t.Error("a domain row was created")
	}
}

func asUserErr(err error, target **actions.UserError) bool { return errorsAs(err, target) }

func errorsAs(err error, target **actions.UserError) bool { return errors.As(err, target) }

// Test certificates work for a domain on an enrolled server (plan 0031 D9): the trust check is
// that server's cert_status, the change goes into that server's route list only, and a trusted
// certificate there refuses turning them on.
func TestSetTestCertsWorksForARemoteDomain(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	// Trusted on that server: turning them on is refused (the production certificate would be replaced).
	g.box.mu.Lock()
	g.box.trusted = true
	g.box.mu.Unlock()
	_, err := g.call("domains.set_test_certs", m{"name": "app.example.org", "on": true})
	wantKindErr(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "trusted certificate") {
		t.Errorf("%v", err)
	}
	g.box.mu.Lock()
	g.box.trusted = false
	g.box.mu.Unlock()
	before, _ := g.lastApply()
	localBefore := len(g.local.args)
	out, err := g.call("domains.set_test_certs", m{"name": "app.example.org", "on": true})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(DomainChangeOut); !o.Applied || !o.Domain.Test {
		t.Fatalf("%+v", o)
	}
	n, hosts := g.lastApply()
	if n <= before || len(hosts) != 1 || hosts[0] != "app.example.org" {
		t.Fatalf("the server's apply: %d (was %d) %v", n, before, hosts)
	}
	if len(g.local.args) != localBefore {
		t.Fatalf("this server's proxy was sent %d applies", len(g.local.args)-localBefore)
	}
	// Off again: applied on that server, test flag cleared.
	out, err = g.call("domains.set_test_certs", m{"name": "app.example.org", "on": false})
	if err != nil || !out.(DomainChangeOut).Applied || out.(DomainChangeOut).Domain.Test {
		t.Fatalf("%+v %v", out, err)
	}
	if len(g.local.args) != localBefore {
		t.Fatal("turning them off reached this server's proxy")
	}
}
