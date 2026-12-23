package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

func testApplier(t *testing.T, ds ...Domain) *Applier {
	t.Helper()
	oldHosts, oldPorts := hosts.Load(), table.Load()
	t.Cleanup(func() { hosts.Store(oldHosts); table.Store(oldPorts) })
	hosts.Store(nil)
	table.Store(nil)
	a := NewApplier(Config{DataDir: t.TempDir()})
	a.storeHosts(newHostTable(ds, "", false))
	a.storePorts(newTable([]AppRoute{{Port: 9000, Upstream: "100.64.0.2:80", Guard: 3}}))
	return a
}

func entry(t *testing.T, host string) hostEntry {
	t.Helper()
	e, ok := hosts.Load().lookup(host)
	if !ok {
		t.Fatalf("no entry for %s", host)
	}
	return e
}

// A policy is in force as soon as it is set, on every entry of its service and on the port,
// and the one of all apps reaches an app that names none. Nothing is loaded (plan 0040).
func TestSetPolicyBindsTheTables(t *testing.T) {
	a := testApplier(t, Domain{Host: "a.example.com", Guard: 3}, Domain{Host: "plain.example.com"})
	if entry(t, "a.example.com").app != nil || entry(t, "plain.example.com").app != nil || (*table.Load())[9000].app != nil {
		t.Fatal("an app has a guard before any policy")
	}
	seen := entry(t, "a.example.com").seen
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 2, RequestID: edgepolicy.RequestIDSeparate}); err != nil {
		t.Fatal(err)
	}
	e := entry(t, "a.example.com")
	if e.app == nil || e.app.own.Version != 2 || e.app.refuse || e.seen != seen || (*table.Load())[9000].app == nil || entry(t, "plain.example.com").app != nil {
		t.Fatalf("%+v", e.app)
	}
	rules := []edgepolicy.Rule{{ID: 1, Name: "b", Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Paths: []string{"/x"}}}}
	if err := a.SetPolicy(0, &edgepolicy.Policy{Version: 1, LogMB: 200}); err != nil {
		t.Fatal(err)
	}
	if entry(t, "plain.example.com").app != nil {
		t.Error("the log size alone switched something on")
	}
	// The recorder of an app with a policy of its own sees the log size, rules or not.
	if p := entry(t, "a.example.com").app; p.all == nil || p.all.LogMB != 200 {
		t.Errorf("no log size: %+v", p.all)
	}
	_ = a.SetPolicy(0, &edgepolicy.Policy{Version: 2, LogMB: 200, Rules: rules})
	if p := entry(t, "plain.example.com").app; p == nil || p.all == nil || p.own != nil || p.service != 0 {
		t.Fatalf("rules for all apps: %+v", p)
	}
	if got := a.Policies(); len(got) != 2 || got[0] != (edgepolicy.Held{Service: 0, Version: 2}) || got[1] != (edgepolicy.Held{Service: 3, Version: 2}) {
		t.Errorf("%v", got)
	}
	_ = a.SetPolicy(3, nil)
	_ = a.SetPolicy(0, nil)
	if entry(t, "a.example.com").app != nil || entry(t, "plain.example.com").app != nil || (*table.Load())[9000].app != nil {
		t.Error("a removed policy stayed bound")
	}
	for i := range edgepolicy.MaxHeld {
		_ = a.SetPolicy(int64(i), &edgepolicy.Policy{Version: 1})
	}
	if a.SetPolicy(edgepolicy.MaxHeld+1, &edgepolicy.Policy{Version: 1}) == nil {
		t.Error("policies are not bounded")
	}
}

// Closed stays closed with no policy, with one that does not restrict (an older version) and,
// until the rules are enforced, with one that does.
func TestARestrictedAppStaysClosed(t *testing.T) {
	only := &edgepolicy.Policy{Version: 2, CloudflareOnly: true}
	open := &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}
	for name, c := range map[string]struct {
		s      policySet
		closed bool
	}{
		"closed, none":           {nil, true},
		"closed, older version":  {policySet{3: {policy: open}}, true},
		"closed, restricting":    {policySet{3: {policy: only}}, true},
		"restricting, not named": {policySet{3: {policy: only}}, false},
	} {
		p := c.s.bind(3, c.closed)
		if p == nil || p.refuse == restrictionsEnforced && name != "closed, none" && name != "closed, older version" {
			t.Errorf("%s: %+v", name, p)
		}
		if !restrictionsEnforced && !p.refuse {
			t.Errorf("%s: served", name)
		}
	}
	if (policySet{3: {policy: open}}).bind(3, false).refuse {
		t.Error("an open app is refused")
	}
}

// The admin's own proxy reaches Visitor, for a name that is neither proxied nor in a tunnel
// (nor on the way there), and the app is told the visitor's address.
func TestOwnProxyReachesVisitor(t *testing.T) {
	a := testApplier(t, Domain{Host: "a.example.com", Guard: 3}, Domain{Host: "p.example.com", Guard: 3, Proxied: true},
		Domain{Host: "t.example.com", Guard: 3, Via: "tunnel"}, Domain{Host: "m.example.com", Guard: 3, Via: "moving"})
	err := a.SetPolicy(3, &edgepolicy.Policy{Version: 1, Proxy: &edgepolicy.OwnProxy{Header: edgepolicy.HeaderRealIP, CIDRs: []string{"203.0.113.0/24"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://a.example.com/", nil)
	r.RemoteAddr = "203.0.113.9:4000"
	r.Header.Set("X-Real-IP", "198.51.100.7")
	for host, via := range map[string]Via{"a.example.com": ViaProxy, "p.example.com": ViaDirect, "t.example.com": ViaDirect, "m.example.com": ViaDirect} {
		e := entry(t, host)
		if v := Visitor(r, e.edge(false)); v.Via != via || via == ViaProxy && v.Addr.String() != "198.51.100.7" {
			t.Errorf("%s: %+v", host, v)
		}
	}
	e := entry(t, "a.example.com")
	v := Visitor(r, e.edge(false))
	StripForged(r, v)
	if r.RemoteAddr != "198.51.100.7:0" {
		t.Errorf("the app is told %s", r.RemoteAddr)
	}
}

func TestNoCountryIsNoted(t *testing.T) {
	a := testApplier(t, Domain{Host: "plain.example.com"}, Domain{Host: "other.example.com"})
	before := time.Now().Add(-time.Minute)
	for host, peer := range map[string]string{"plain.example.com": "10.0.0.5:1", "other.example.com": "8.8.8.8:1"} {
		r := httptest.NewRequest("GET", "https://"+host+"/", nil)
		r.RemoteAddr = peer
		_ = serveHost(discardResponse{h: http.Header{}}, r, nil, false)
	}
	got := a.NoCountrySince(before)
	if len(got) != 1 || got[0].Host != "plain.example.com" || got[0].Service != 0 {
		t.Errorf("%+v", got)
	}
	a.storeHosts(newHostTable([]Domain{{Host: "plain.example.com"}}, "", false))
	if len(a.NoCountrySince(before)) != 1 {
		t.Error("a new table forgot it")
	}
}

// The policies of a server are bounded in bytes too, and a replaced one gives its bytes back.
func TestPolicyBytesAreBounded(t *testing.T) {
	a := testApplier(t)
	big := &edgepolicy.Policy{Version: 1, Excluded: []string{"/" + strings.Repeat("x", edgepolicy.MaxBytes-100)}}
	n := 0
	for ; n < edgepolicy.MaxHeld && a.SetPolicy(int64(n+1), big) == nil; n++ {
	}
	if n >= edgepolicy.MaxHeld || a.policyInUse > edgepolicy.MaxHeldBytes {
		t.Fatalf("%d policies, %d bytes", n, a.policyInUse)
	}
	if err := a.SetPolicy(1, big); err != nil {
		t.Errorf("replacing one: %v", err)
	}
	_ = a.SetPolicy(1, nil)
	if err := a.SetPolicy(int64(n+1), big); err != nil {
		t.Errorf("after a removal: %v", err)
	}
}

// A domain change that fails to load keeps the protection on every domain and port: swapHosts
// copies the fields one by one.
func TestAFailedDomainLoadKeepsTheGuard(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.0.0.2:80", "a.example.com", "b.example.com")
	for i := range d.TLS.Domains {
		d.TLS.Domains[i].Guard, d.TLS.Domains[i].Closed = 3, true
	}
	d.Routes = []AppRoute{{Port: 9000, Upstream: "10.0.0.2:81", Guard: 3, Closed: true}}
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 3 }
	more := domainDesired("10.0.0.3:80", "a.example.com", "b.example.com", "c.example.com")
	for i := range more.TLS.Domains {
		more.TLS.Domains[i].Guard, more.TLS.Domains[i].Closed = 3, true
	}
	more.Routes = d.Routes
	res, err := ap.ApplyDesired(ctx, more, false)
	if err != nil || res.ConfigError == "" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if e := entry(t, h); e.guard != 3 || !e.closed || e.app == nil || e.upstream != "10.0.0.3:80" {
			t.Errorf("%s: %+v", h, e.guardRef)
		}
	}
	if e := (*table.Load())[9000]; e.app == nil || e.guard != 3 {
		t.Errorf("port: %+v", e.guardRef)
	}
}

// A start reads the policies before the saved routes: the tables are built with them. A hub
// from before this plan names no guard, so nothing of a saved policy reaches its apps.
func TestPoliciesBeforeRoutesAndAnOlderHub(t *testing.T) {
	a := testApplier(t)
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}); err != nil {
		t.Fatal(err)
	}
	a.storeHosts(newHostTable([]Domain{{Host: "a.example.com", Guard: 3}, {Host: "b.example.com", Guard: 4, Closed: true}}, "", false))
	if entry(t, "a.example.com").app == nil || !entry(t, "b.example.com").app.refuse {
		t.Error("the policy is not in the new table, or a closed app without one is open")
	}
	a.storeHosts(newHostTable([]Domain{{Host: "a.example.com"}, {Host: "b.example.com"}}, "", false))
	if entry(t, "a.example.com").app != nil || entry(t, "b.example.com").app != nil {
		t.Error("an app the hub does not name has a guard")
	}
}

func TestAPolicyIsCompiledOnceAndReleased(t *testing.T) {
	old := compileGuard
	t.Cleanup(func() { compileGuard = old })
	var calls []string
	compileGuard = func(service int64, p *edgepolicy.Policy) any {
		calls = append(calls, fmt.Sprint(service, p != nil))
		return service + 100
	}
	a := testApplier(t, Domain{Host: "a.example.com", Guard: 3}, Domain{Host: "b.example.com", Guard: 3})
	p := &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}
	for _, id := range []int64{3, 0} {
		if err := a.SetPolicy(id, p); err != nil {
			t.Fatal(err)
		}
	}
	a.storeHosts(newHostTable([]Domain{{Host: "a.example.com", Guard: 3}, {Host: "b.example.com", Guard: 3}}, "", false))
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if app := entry(t, h).app; app.ownState != int64(103) || app.allState != int64(100) {
			t.Errorf("%s: %v %v", h, app.ownState, app.allState)
		}
	}
	for _, id := range []int64{3, 9} {
		if err := a.SetPolicy(id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"3 true", "0 true", "3 false"}; !slices.Equal(calls, want) {
		t.Errorf("calls %v, want %v", calls, want)
	}
}

// Taking a table away waits for tableMu like storing one does: a policy being bound to the old
// table would otherwise put it back.
func TestATableIsDroppedUnderItsLock(t *testing.T) {
	a := testApplier(t)
	a.stop = func() error { return nil }
	for name, drop := range map[string]struct {
		do   func()
		gone func() bool
	}{
		"swap":   {func() { a.swapHosts(Desired{}) }, func() bool { return hosts.Load() == nil }},
		"stop":   {func() { _ = a.Stop() }, func() bool { return hosts.Load() == nil }},
		"commit": {func() { a.commit(nil, nil) }, func() bool { return table.Load() == nil }},
	} {
		hosts.Store(&hostTable{})
		table.Store(&appTable{})
		tableMu.Lock()
		done := make(chan struct{})
		go func() { defer close(done); drop.do() }()
		time.Sleep(50 * time.Millisecond)
		if drop.gone() {
			t.Error(name, "did not wait")
		}
		tableMu.Unlock()
		<-done
		if !drop.gone() {
			t.Error(name, "kept the table")
		}
	}
}
