package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

func hostsOf(a agentops.ApplyArgs) []string {
	var out []string
	for _, d := range a.Domains {
		out = append(out, d.Host)
	}
	return out
}

func lastArgs(t *testing.T, g *domRig) agentops.ApplyArgs {
	t.Helper()
	c := g.px.calls()
	if len(c) == 0 {
		t.Fatal("no proxy_apply was made")
	}
	return c[len(c)-1]
}

func TestAddDomainNeedsAdmin(t *testing.T) {
	g := newDomRig(t)
	for _, a := range []actions.Actor{domWrite, domReadTok, domMCP} {
		if _, err := g.invoke(a, "domains.add", DomainAddIn{Service: "p/web", Name: "app.example.com"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%v: %v", a.Kind(), err)
		}
	}
	if n := len(g.px.calls()); n != 1 {
		t.Errorf("a denied add made %d proxy_apply calls", n-1)
	}
	out := g.add("app.example.com")
	if !out.Applied || out.Domain.Name != "app.example.com" || out.Domain.State != "setting_up" {
		t.Errorf("%+v", out)
	}
	// Reading is for every credential.
	for _, a := range []actions.Actor{domReadTok, domMCP} {
		if _, err := g.invoke(a, "domains.list", DomainListIn{}); err != nil {
			t.Errorf("%v: %v", a.Kind(), err)
		}
	}
}

func TestDomainNeedsAContainerPort(t *testing.T) {
	g := newDomRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL WHERE id = ?`, g.svc)
	_, err := g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: "app.example.com"})
	if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "container port") {
		t.Fatalf("%v", err)
	}
	if _, e := g.ds.Get(context.Background(), "app.example.com"); !errors.Is(e, domainstore.ErrNotFound) {
		t.Error("the domain was saved")
	}
}

func TestDomainUniqueAcrossServicesAndPanel(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	_, err := g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/api", Name: "APP.example.com."})
	if !errors.Is(err, actions.ErrConflict) {
		t.Errorf("same name on another service: %v", err)
	}
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	_, err = g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: "panel.example.com"})
	if !errors.Is(err, actions.ErrConflict) {
		t.Errorf("the panel's name: %v", err)
	}
}

func TestOneInvalidDomainDoesNotBlockTheOthers(t *testing.T) {
	g := newDomRig(t)
	g.add("good.example.com")
	g.add("bad.example.com")
	g.routes.dom.cfg.PanelHosts = func() []string { return []string{"bad.example.com"} } // a --panel-host added at a restart
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := lastArgs(t, g)
	if got := hostsOf(a); len(got) != 1 || got[0] != "good.example.com" {
		t.Errorf("sent %v", got)
	}
	if re := g.domain("bad.example.com").RouteError; re == "" {
		t.Error("no route_error on the name that was left out")
	}
	if re := g.domain("good.example.com").RouteError; re != "" {
		t.Errorf("route_error %q on a good name", re)
	}
}

func TestPanelHostChangeAtRestartLeavesTheCollidingDomainOut(t *testing.T) {
	g := newDomRig(t)
	g.add("one.example.com")
	g.add("two.example.com")
	g.routes.dom.cfg.PanelHosts = func() []string { return []string{"Two.Example.Com"} }
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(part.Domains) != 1 || part.Domains[0].Host != "one.example.com" {
		t.Errorf("%+v", part.Domains)
	}
}

func TestBootWithAFailingDomainServesTheRest(t *testing.T) {
	g := newDomRig(t)
	g.add("fine.example.com")
	// A row a restart can leave behind: a name that no longer passes the rules.
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('printer.local', 'app', ?, 'x')`, g.svc)
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(part.Domains) != 1 || part.Domains[0].Host != "fine.example.com" {
		t.Errorf("%+v", part.Domains)
	}
	var re string
	if err := g.st.R.QueryRow(`SELECT COALESCE(route_error, '') FROM domains WHERE name = 'printer.local'`).Scan(&re); err != nil || re == "" {
		t.Errorf("route_error %q %v", re, err)
	}
}

// The base config comes from the database alone: every domain is "not running" (no
// upstream, no page), the panel domain and the app domains are in it, no Docker state
// is read, and the generator touches no file.
func TestPanelDomainServedWithDockerDown(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	g.routes.state = StateMap{} // no container state at all
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if part.PanelDomain != "panel.example.com" {
		t.Errorf("panel domain %q", part.PanelDomain)
	}
	if len(part.Domains) != 1 || part.Domains[0].Upstream != "" || part.Domains[0].Static != nil {
		t.Errorf("%+v", part.Domains)
	}
}

func TestAppCertificatesManagedWithDockerDown(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com", func(in *DomainAddIn) { in.Test = true })
	g.routes.state = StateMap{}
	part, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(part.Domains) != 2 || part.Domains[1].Test != true || part.Domains[0].Paused {
		t.Errorf("%+v", part.Domains)
	}
}

func TestBootNeverReadsAConfigFile(t *testing.T) {
	src, err := os.ReadFile("domainroutes.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"os"`, "os.ReadFile", "ioutil", "filepath", `"io/fs"`} {
		if strings.Contains(string(src), bad) {
			t.Errorf("domainroutes.go mentions %s: the generator must never read the file system", bad)
		}
	}
}

func TestMoveDomainIsATableSwap(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	before := g.restarts("app.example.com")
	n := len(g.px.calls())
	g.must(domAdmin, "domains.move", DomainMoveIn{Name: "app.example.com", Service: "p/api"})
	calls := g.px.calls()
	if len(calls) != n+1 {
		t.Fatalf("%d apply calls", len(calls)-n)
	}
	// The agent's own rule: the same part loads nothing; and the budget was not run.
	if g.restarts("app.example.com") != before {
		t.Error("a move recorded a restart")
	}
	if d := g.domain("app.example.com"); d.ServiceID != g.svc2 {
		t.Errorf("service %d", d.ServiceID)
	}
	// api has no deploy: the entry now answers "not running".
	if a := calls[len(calls)-1]; a.Domains[0].Page != agentops.PageNotRunning {
		t.Errorf("%+v", a.Domains)
	}
}

func TestCreateWithDomainIsOneTransactionAndOneLoad(t *testing.T) {
	g := newDomRig(t)
	n := len(g.px.calls())
	out := g.must(domAdmin, "services.create", ServiceCreateIn{Project: "p", Name: "shop", ImageRef: "nginx:1", ContainerPort: intp(8080), Domain: "shop.example.com"}).(ServiceChangeOut)
	if !out.Applied {
		t.Errorf("%+v", out)
	}
	if got := len(g.px.calls()) - n; got != 1 {
		t.Errorf("%d proxy_apply calls", got)
	}
	if hosts := hostsOf(lastArgs(t, g)); len(hosts) != 1 || hosts[0] != "shop.example.com" {
		t.Errorf("%v", hosts)
	}
	if len(out.Service.Domains) != 1 {
		t.Errorf("services.create shows %d domains", len(out.Service.Domains))
	}
	// A refused domain leaves no service behind.
	_, err := g.invoke(domAdmin, "services.create", ServiceCreateIn{Project: "p", Name: "shop2", ImageRef: "nginx:1", ContainerPort: intp(8080), Domain: "shop.example.com"})
	if !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("%v", err)
	}
	var cnt int
	if e := g.st.R.QueryRow(`SELECT COUNT(*) FROM services WHERE name = 'shop2'`).Scan(&cnt); e != nil || cnt != 0 {
		t.Errorf("the service was left behind: %d %v", cnt, e)
	}
}

func intp(n int) *int { return &n }

func TestStagingDomainTurnOnRefusedWhileTrusted(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	g.setStatus("app.example.com", agentops.HostCertStatus{Source: "managed", Present: true, Trusted: true})
	_, err := g.invoke(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "app.example.com", On: true})
	if !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("%v", err)
	}
	g.setStatus("app.example.com", agentops.HostCertStatus{Source: "none"})
	g.must(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "app.example.com", On: true})
	if !g.domain("app.example.com").TestCerts {
		t.Error("not turned on")
	}
}

func TestTestToProductionIsTwoLoadsAndEvictsTheStagingCert(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com", func(in *DomainAddIn) { in.Test = true })
	n := len(g.px.calls())
	g.must(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "app.example.com", On: false})
	calls := g.px.calls()[n:]
	if len(calls) != 2 {
		t.Fatalf("%d proxy_apply calls, want two loads", len(calls))
	}
	if len(calls[0].Domains) != 0 {
		t.Errorf("the first load still lists the name (the staging certificate would stay): %v", hostsOf(calls[0]))
	}
	if len(calls[1].Domains) != 1 || calls[1].Domains[0].Test {
		t.Errorf("the second load: %+v", calls[1].Domains)
	}
	// Each is a load for the agent's rule (a new part).
	if g.restarts("app.example.com") < 1 {
		t.Error("no restart recorded")
	}
}

func TestServiceDeleteRemovesItsDomainsInOneLoad(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	n := len(g.px.calls())
	err := g.routes.DeleteRoutes(context.Background(), g.svc, func() error {
		_, e := g.st.W.Exec(`DELETE FROM services WHERE id = ?`, g.svc)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := g.px.calls()[n:]
	if len(calls) != 1 || len(calls[0].Domains) != 0 {
		t.Errorf("%d calls: %+v", len(calls), calls)
	}
	if _, e := g.ds.Get(context.Background(), "app.example.com"); !errors.Is(e, domainstore.ErrNotFound) {
		t.Error("the domain survived its service")
	}
}

func TestCertEventWritesTheRowAndIsSystemOnly(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	raw, _ := json.Marshal(CertEventIn{Kind: "failed", Identifier: "app.example.com", At: g.clock().Format(time.RFC3339Nano),
		ProblemType: "urn:ietf:params:acme:error:connection", Detail: "Timeout during connect"})
	for _, a := range []actions.Actor{domAdmin, g.user(true), domMCP} {
		if _, err := g.reg.Invoke(context.Background(), a, "domains.record_cert_event", raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%v: %v", a.Kind(), err)
		}
	}
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", raw, actions.Options{}); err != nil {
		t.Fatal(err)
	}
	d := g.domain("app.example.com")
	if d.CertErrorCode != "acme_connection" || d.CertErrorDetail != "Timeout during connect" || d.CertErrorAt == "" {
		t.Errorf("%+v", d)
	}
	obtained, _ := json.Marshal(CertEventIn{Kind: "obtained", Identifier: "app.example.com", At: g.clock().Add(time.Minute).Format(time.RFC3339Nano)})
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", obtained, actions.Options{}); err != nil {
		t.Fatal(err)
	}
	d = g.domain("app.example.com")
	if d.CertErrorCode != "" || d.CertObtainedAt == "" || d.CertFailTimes != "[]" {
		t.Errorf("%+v", d)
	}
	// An event for a name nobody added is ignored, never an error.
	unk, _ := json.Marshal(CertEventIn{Kind: "failed", Identifier: "nobody.example.com"})
	if _, err := g.inv.Invoke(context.Background(), "domains.record_cert_event", unk, actions.Options{}); err != nil {
		t.Error(err)
	}
	if got := g.routes.DomainStatus().IgnoredEvents; got != 1 {
		t.Errorf("%d ignored events counted, want 1", got)
	}
	if n := g.rowsOf(`SELECT COUNT(*) FROM domains WHERE name = 'nobody.example.com'`); n != 0 {
		t.Error("an event created a row")
	}
}

// The callback never takes the route lock: it completes while a proxy_apply holds it.
func TestEventDuringLoadUnderRouteLockDoesNotDeadlock(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	inLoad, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.px.enterHook = func(agentops.ApplyArgs) { once.Do(func() { close(inLoad); <-release }) }
	done := make(chan error, 1)
	go func() {
		_, err := g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: "two.example.com"})
		done <- err
	}()
	select {
	case <-inLoad:
	case <-time.After(5 * time.Second):
		t.Fatal("the load never started")
	}
	raw, _ := json.Marshal(CertEventIn{Kind: "failed", Identifier: "app.example.com", ProblemType: "urn:ietf:params:acme:error:dns", Detail: "x"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := g.inv.Invoke(ctx, "domains.record_cert_event", raw, actions.Options{}); err != nil {
		t.Fatalf("the event write waited for the load: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// No route-lock path holds a write transaction across proxy_apply (D7): the fake
// proxy tries a write inside every call, and the single writer must be free.
func TestNoRouteLockPathHoldsAWriteTxAcrossProxyApply(t *testing.T) {
	g := newDomRig(t)
	g.px.probeWrite = true
	g.add("a.example.com")
	g.add("b.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	g.must(g.user(true), "domains.set_certificate", func() DomainCertIn {
		c, k := g.selfSigned("b.example.com", 90*24*time.Hour)
		return DomainCertIn{Name: "b.example.com", ChainPEM: c, KeyPEM: k}
	}())
	g.must(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "a.example.com", On: true})
	g.must(domAdmin, "domains.set_test_certs", DomainTestIn{Name: "a.example.com", On: false})
	g.must(domAdmin, "domains.move", DomainMoveIn{Name: "a.example.com", Service: "p/api"})
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "b.example.com"})
	g.must(g.user(true), "domains.remove", DomainRefIn{Name: "b.example.com"})
	g.deploySwitch()
	if _, err := g.sys("domains.pause_acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.sys("domains.resume_acme"); err != nil {
		t.Fatal(err)
	}
	g.px.mu2.Lock()
	err := g.px.probeErr
	g.px.mu2.Unlock()
	if err != nil {
		t.Fatalf("a write transaction was held across proxy_apply: %v", err)
	}
}

func TestDomainsListNeverResolvesOrProbes(t *testing.T) {
	// The list reads the database and asks the agent's cert_status: nothing in
	// domainactions.go dials, resolves or probes (step 9 adds domains.check).
	src, err := os.ReadFile("domainactions.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"net"`, "net.Lookup", "net/http", "Dialer"} {
		if strings.Contains(string(src), bad) {
			t.Errorf("domainactions.go uses %s", bad)
		}
	}
}

// SD_FQDN is the service's oldest app domain, read at the check stage; with none it
// stays empty.
func TestSDFQDNIsThePrimaryDomainAtTheCheckStage(t *testing.T) {
	run := func(c *cfgRig) string {
		d, job := c.deploy(c.svc)
		c.sched.OpenGate()
		if s := c.wait(job); s != "succeeded" {
			t.Fatalf("job %s: %+v", s, c.row(d))
		}
		c.ops.mu.Lock()
		defer c.ops.mu.Unlock()
		for _, e := range c.ops.specs[len(c.ops.specs)-1].Env {
			if v, ok := strings.CutPrefix(e, "SD_FQDN="); ok {
				return v
			}
		}
		t.Fatal("no SD_FQDN in the container's environment")
		return ""
	}
	c := newCfgRig(t)
	if got := run(c); got != "" {
		t.Errorf("without a domain SD_FQDN=%q", got)
	}
	mustExec(t, c.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('second.example.com', 'app', ?, 'x')`, c.svc)
	mustExec(t, c.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('third.example.com', 'app', ?, 'y')`, c.svc)
	mustExec(t, c.st, `DELETE FROM domains WHERE name = 'second.example.com'`)
	mustExec(t, c.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('first.example.com', 'app', ?, 'z')`, c.svc)
	// The oldest row (third, inserted before first): by id.
	if got := run(c); got != "third.example.com" {
		t.Errorf("SD_FQDN=%q", got)
	}
}

func (g *domRig) rowsOf(q string) int {
	g.t.Helper()
	var n int
	if err := g.st.R.QueryRow(q).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}
