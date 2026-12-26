package deploy

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// wildcardRow stores a wildcard as no action can yet (plan 0041: from step 41-C2 on).
func wildcardRow(t *testing.T, g *domRig, name string) {
	t.Helper()
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'upload', 'x')`, name, g.svc)
}

// built is the hub's domain part as "host" or "host!" for a block row, sorted.
func built(t *testing.T, g *domRig) ([]string, domainPart) {
	t.Helper()
	p, err := g.routes.dom.build(context.Background(), g.routes, false)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range p.specs {
		if s.Block {
			if s.Upstream != "" || s.Page != "" || s.Rules != 0 || s.Redirect != nil {
				t.Errorf("a block row with an answer: %+v", s)
			}
			out = append(out, s.Host+"!")
		} else {
			out = append(out, s.Host)
		}
	}
	slices.Sort(out)
	return out, p
}

// Plan 0041: while a server has a wildcard, every name the hub leaves out is sent as a block
// row. Without one, nothing changes.
func TestNamesTheHubSkipsAreBlockRowsBesideAWildcard(t *testing.T) {
	g := newDomRigCfg(t, func(c *DomainConfig) { c.PanelHosts = func() []string { return nil } })
	for _, n := range []string{"ok.example.com", "hidden.example.com", "lan.example.com"} {
		g.add(n)
	}
	g.add("noport.example.com", func(in *DomainAddIn) { in.Service = "p/api" })
	mustExec(t, g.st, `UPDATE services SET container_port = NULL WHERE id = ?`, g.svc2)
	g.routes.dom.cfg.PanelHosts = func() []string { return []string{"lan.example.com", "panel.example.com", "192.0.2.1"} }
	g.routes.dom.hide = map[string]bool{"hidden.example.com": true}
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('admin.example.com', 'panel', 'x')`)

	before, _ := built(t, g)
	if !slices.Equal(before, []string{"ok.example.com"}) {
		t.Fatalf("without a wildcard: %v", before)
	}

	wildcardRow(t, g, "*.example.com")
	got, p := built(t, g)
	// The panel host and the panel domain are answered before any app on this server, and the
	// agent would refuse a list that names one.
	if want := []string{"*.example.com", "hidden.example.com!", "noport.example.com!", "ok.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("this server: %v, want %v", got, want)
	}
	if slices.Contains(p.autoNames(), "hidden.example.com") {
		t.Error("a block row is in the certificate budget")
	}
	// A block row is sent (the send hash) and is no configuration (the TLS key).
	without := p
	without.specs = slices.DeleteFunc(slices.Clone(p.specs), func(s agentops.DomainSpec) bool { return s.Block })
	if p.tlsKey() != without.tlsKey() || p.hash() == without.hash() {
		t.Error("the keys of a block row")
	}
	g.routes.dom.setApplied(p)
	if g.routes.DomainStatus().Applied["hidden.example.com"] {
		t.Error("a block row counts as served")
	}
	// The boot part keeps the mark: without it the name would be served and ordered.
	boot, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(boot.Domains, func(d proxy.Domain) bool { return d.Host == "hidden.example.com" && d.Block }) {
		t.Errorf("boot: %+v", boot.Domains)
	}

	// On another server there is no panel to answer first: its names are block rows too, and so
	// is a name with a stored certificate, which is never sent there.
	mustExec(t, g.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	far := addServiceTo(t, g.st, 9, "app")
	mustExec(t, g.st, `UPDATE services SET container_port = NULL WHERE id = ?`, addServiceTo(t, g.st, 9, "noport"))
	mustExec(t, g.st, `UPDATE domains SET service_id = CASE name WHEN 'noport.example.com' THEN (SELECT id FROM services WHERE name = 'noport') ELSE ? END WHERE kind = 'app'`, far)
	mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('up.example.com', 'app', ?, 'upload', 'x')`, far)
	g.routes.server = "web1"
	got, _ = built(t, g)
	if want := []string{"*.example.com!", "admin.example.com!", "hidden.example.com!", "lan.example.com!", "noport.example.com!",
		"ok.example.com", "panel.example.com!", "up.example.com!"}; !slices.Equal(got, want) {
		t.Fatalf("another server: %v, want %v", got, want)
	}
}

// realProxy runs the hub's list through an embedded Caddy, its wildcard proxying to an app that
// records what it gets. get is a visitor's request with a cookie; seen is what reached the app.
func realProxy(t *testing.T, args agentops.ApplyArgs) (get func(string) int, seen func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Host+" "+r.Header.Get("Cookie"))
		mu.Unlock()
	}))
	t.Cleanup(app.Close)
	part := proxy.TLSPart{ACME: proxy.ACME{Issuer: proxy.IssuerInternal}}
	for _, spec := range args.Domains {
		d, ok := agentops.DomainFromSpec(spec, nil)
		if !ok {
			t.Fatal(spec)
		}
		if d.Host == "*.example.com" {
			d.Static, d.Upstream = nil, app.Listener.Addr().String()
		}
		part.Domains = append(part.Domains, d)
	}
	addr := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	dir, err := os.MkdirTemp("", "wildcard") // certmagic may still write while the test ends
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	tlsAddr := addr()
	httpAddr := addr()
	for httpAddr == tlsAddr {
		httpAddr = addr()
	}
	ap := proxy.NewApplier(proxy.Config{DataDir: dir, Listen: httpAddr, Edge: &proxy.Edge{HTTPSListen: tlsAddr}})
	if err := ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ap.Stop()
		// certmagic's lock refresher ends at its next tick after an order; the package's leak
		// check must not see it.
		buf := make([]byte, 1<<20)
		for range 100 {
			if !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "keepLockfileFresh") {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	if res, err := ap.ApplyDesired(context.Background(), proxy.Desired{TLS: part}, false); err != nil || res.ConfigError != "" {
		t.Fatalf("%v %+v", err, res)
	}
	get = func(host string) int {
		t.Helper()
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", tlsAddr)
			},
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: host},
		}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequest("GET", "https://"+host+"/", nil)
		req.Header.Set("Cookie", "session=secret")
		var last error
		for range 50 {
			resp, err := (&http.Client{Transport: tr}).Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				return resp.StatusCode
			}
			last = err
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: %v", host, last)
		return 0
	}
	return get, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// What the hub sends, through a real proxy: the block rows of a name it skips and of a tunnel
// name the agent cannot serve keep their visitors, cookies included, from the wildcard's app.
func TestSkippedNamesNeverReachTheWildcardsApp(t *testing.T) {
	g := newDomRig(t)
	g.add("hidden.example.com")
	g.add("noport.example.com", func(in *DomainAddIn) { in.Service = "p/api" })
	mustExec(t, g.st, `UPDATE services SET container_port = NULL WHERE id = ?`, g.svc2)
	g.routes.dom.hide = map[string]bool{"hidden.example.com": true}
	wildcardRow(t, g, "*.example.com")
	_, p := built(t, g)
	args := agentops.ApplyArgs{Domains: append(p.specs, agentops.DomainSpec{Host: "tun.example.com", Via: "tunnel", Page: agentops.PageNotRunning})}
	args = withoutNewNames(args, func(c string) bool { return c == agent.CapDNS01 }) // no tunnel/1

	get, seen := realProxy(t, args)
	for _, host := range []string{"hidden.example.com", "noport.example.com", "tun.example.com"} {
		if code := get(host); code != 503 {
			t.Errorf("%s: %d", host, code)
		}
	}
	if code := get("foo.example.com"); code != 200 {
		t.Errorf("the wildcard itself: %d", code)
	}
	if got := seen(); !slices.Equal(got, []string{"foo.example.com session=secret"}) {
		t.Errorf("the wildcard's app saw %v", got)
	}
}

// A stored wildcard is never the primary domain (SD_FQDN must be a real address), and a
// redirect to a name that only the wildcard serves is refused: it would loop.
func TestWildcardIsNeverPrimaryNorARedirectTarget(t *testing.T) {
	g := newDomRig(t)
	wildcardRow(t, g, "*.example.com")
	if n, err := g.ds.Primary(context.Background(), g.svc); err != nil || n != "" {
		t.Errorf("primary %q %v", n, err)
	}
	g.add("www.example.org")
	if n, err := g.ds.Primary(context.Background(), g.svc); err != nil || n != "www.example.org" {
		t.Errorf("primary %q %v", n, err)
	}
	for _, d := range g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut).Domains {
		if d.Primary != (d.Name == "www.example.org") {
			t.Errorf("%s primary %v", d.Name, d.Primary)
		}
	}
	for _, to := range []string{"foo.example.com", "*.example.com"} {
		if _, err := g.invoke(domAdmin, "domains.set_redirect", map[string]any{"name": "www.example.org", "to": to}); err == nil {
			t.Errorf("a redirect to %s was taken", to)
		}
	}
}

// Plan 0041: the boot part carries both marks. Without Proxied the proxy would judge
// Cloudflare's addresses as visitors until the first sync; without Block a name that was left
// out would be answered by the wildcard.
func TestBootPartKeepsProxiedAndBlock(t *testing.T) {
	g := newDomRigCfg(t, func(c *DomainConfig) { c.PanelHosts = func() []string { return nil } })
	g.add("ok.example.com")
	g.add("hidden.example.com")
	mustExec(t, g.st, `UPDATE domains SET proxied = 1 WHERE name = 'ok.example.com'`)
	wildcardRow(t, g, "*.example.com")
	mustExec(t, g.st, `UPDATE domains SET proxied = 1 WHERE name = '*.example.com'`)
	g.routes.dom.hide = map[string]bool{"hidden.example.com": true}
	boot, _, err := g.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]proxy.Domain{}
	for _, d := range boot.Domains {
		got[d.Host] = d
	}
	if !got["ok.example.com"].Proxied || !got["*.example.com"].Proxied || !got["hidden.example.com"].Block {
		t.Errorf("boot: %+v", boot.Domains)
	}
}

// Plan 0040: a changed guard is sent. Without it in the send hash a table-only change of the
// protection would never reach the proxy.
func TestGuardIsInTheSendHash(t *testing.T) {
	part := func(s agentops.DomainSpec) domainPart {
		s.Host = "a.example.com"
		return domainPart{specs: []agentops.DomainSpec{s}}
	}
	seen := map[string]bool{}
	for _, s := range []agentops.DomainSpec{{}, {Guard: 1}, {Guard: 2}, {Guard: 1, Closed: true}} {
		seen[part(s).hash()] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d different hashes of 4 guards", len(seen))
	}
}

// Plan 0041 41-F: domains.list says how an automatic certificate is proved, for the pages.
func TestDomainsListSaysHowACertificateIsProved(t *testing.T) {
	g := newDomRig(t)
	g.add("shop.example.org")
	wildcardRow(t, g, "*.example.com") // uploaded: nothing is proved
	list := func() map[string]string {
		got := map[string]string{}
		for _, d := range g.must(domAdmin, "domains.list", DomainListIn{}).(DomainsOut).Domains {
			got[d.Name] = d.Challenge
		}
		return got
	}
	if got := list(); got["shop.example.org"] != "http" || got["*.example.com"] != "" {
		t.Errorf("%v", got)
	}
	mustExec(t, g.st, `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES ('example.com', 'z', 'a', 'refused', 'x', 'x')`)
	mustExec(t, g.st, `UPDATE domains SET cert_source = 'acme', challenge = 'dns', zone_id = (SELECT id FROM dns_zones) WHERE name = '*.example.com'`)
	if got := list(); got["*.example.com"] != "dns" {
		t.Errorf("%v", got)
	}
}
