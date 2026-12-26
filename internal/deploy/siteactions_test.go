package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

func newSiteRig(t *testing.T) *domRig {
	g := newDomRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = 80, public_port = 18080 WHERE id = ?`, g.svc)
	g.add("app.example.org")
	g.add("www.example.org")
	return g
}

func (g *domRig) lastArgs() agentops.ApplyArgs {
	g.t.Helper()
	c := g.px.calls()
	return c[len(c)-1]
}

// rulesOf is the rules the last request gives a domain, and its spec.
func (g *domRig) rulesOf(host string) (proxyspec.SiteRules, agentops.DomainSpec) {
	g.t.Helper()
	a := g.lastArgs()
	for _, d := range a.Domains {
		if d.Host == host {
			if d.Rules == 0 {
				return proxyspec.SiteRules{}, d
			}
			return a.Rules[d.Rules-1], d
		}
	}
	g.t.Fatalf("no %s in the last request", host)
	return proxyspec.SiteRules{}, agentops.DomainSpec{}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var ce *actions.UserError
	if !errors.As(err, &ce) || ce.Code != code {
		t.Errorf("error %v, want code %s", err, code)
	}
}

func TestMaintenanceIsServedWithoutAReload(t *testing.T) {
	g := newSiteRig(t)
	loads := g.px.lastTLS
	out := g.must(writeTok, "services.set_maintenance", m{"service": "p/web", "on": true, "message": "Back at 5"}).(SiteChangeOut)
	if !out.Applied || !out.Site.Maintenance || out.Site.Message != "Back at 5" {
		t.Fatalf("%+v", out)
	}
	r, _ := g.rulesOf("app.example.org")
	if !r.Maintenance || r.Message != "Back at 5" {
		t.Errorf("%+v", r)
	}
	if a := g.lastArgs(); len(a.Routes) != 1 || a.Routes[0].Rules != 1 || g.px.lastTLS != loads {
		t.Errorf("the public port has no rules, or the change needs a load: %+v", a.Routes)
	}
	// Off: the words stay for the next time, and the request is again what it was before.
	out = g.must(writeTok, "services.set_maintenance", m{"service": "p/web", "on": false}).(SiteChangeOut)
	if out.Site.Maintenance || out.Site.Message != "Back at 5" || len(g.lastArgs().Rules) != 0 {
		t.Errorf("%+v", out)
	}
	if _, err := g.invoke(readTok, "services.set_maintenance", m{"service": "p/web", "on": true}); err == nil {
		t.Error("a read token turned it on")
	}
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, public_port = NULL WHERE id = ?`, g.svc2)
	if _, err := g.invoke(adminTok, "services.set_maintenance", m{"service": "p/api", "on": true}); err == nil {
		t.Error("a service with no port has no site")
	}
}

func TestLoginsNeverShowAPassword(t *testing.T) {
	g := newSiteRig(t)
	const pw = "correct-horse-9"
	for _, u := range []string{"ana", "ben"} {
		out := g.must(adminTok, "services.set_login", m{"service": "p/web", "username": u, "password": pw}).(SiteChangeOut)
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), pw) || strings.Contains(string(raw), "hash") || !out.Site.PlainHTTP {
			t.Errorf("%s", raw)
		}
	}
	r, _ := g.rulesOf("app.example.org")
	if len(r.Logins) != 2 || r.Logins[0].User != "ana" || r.Logins[0].Hash == "" || r.Logins[0].Hash == r.Logins[1].Hash || strings.Contains(r.Logins[0].Hash, pw) {
		t.Fatalf("%d logins", len(r.Logins))
	}
	rows, err := g.st.R.Query(`SELECT * FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	cols, _ := rows.Columns()
	for rows.Next() {
		v, p := make([]any, len(cols)), make([]any, len(cols))
		for i := range v {
			p[i] = &v[i]
		}
		if err := rows.Scan(p...); err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprintf("%s", v); strings.Contains(s, pw) || strings.Contains(s, r.Logins[0].Hash) {
			t.Error("a password or a hash is in the audit log")
		}
	}
	rows.Close()
	so := g.must(readTok, "services.get", m{"service": "p/web"}).(ServiceOut)
	if !so.Protected {
		t.Error("the service does not say that it is protected")
	}

	// The last one is only removed by someone who says that the app may be open.
	g.must(adminTok, "services.remove_login", m{"service": "p/web", "username": "ana"})
	n := g.applyCount()
	_, err = g.invoke(adminTok, "services.remove_login", m{"service": "p/web", "username": "ben"})
	wantCode(t, err, "last_login")
	if g.applyCount() != n {
		t.Error("a refused change was applied")
	}
	if s := g.must(readTok, "services.site", m{"service": "p/web"}).(SiteOut); len(s.Logins) != 1 {
		t.Errorf("%+v", s)
	}
	g.must(adminTok, "services.remove_login", m{"service": "p/web", "username": "ben", "open_site": true})
	if r, _ := g.rulesOf("app.example.org"); len(r.Logins) != 0 {
		t.Error("still protected")
	}
	for _, bad := range []m{{"username": "a:b", "password": pw}, {"username": "", "password": pw}, {"username": "x", "password": "short"}} {
		bad["service"] = "p/web"
		_, err := g.invoke(adminTok, "services.set_login", bad)
		if err == nil || strings.Contains(err.Error(), pw) {
			t.Errorf("%v: %v", bad["username"], err)
		}
	}
	if _, err := g.invoke(writeTok, "services.set_login", m{"service": "p/web", "username": "x", "password": pw}); err == nil {
		t.Error("a write token added a login")
	}
}

func TestAtMostSoManyLogins(t *testing.T) {
	g := newSiteRig(t)
	for i := range proxyspec.MaxLogins {
		mustExec(t, g.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, ?, 'x', 1, 1)`, g.svc, fmt.Sprintf("u%d", i))
	}
	if _, err := g.invoke(adminTok, "services.set_login", m{"service": "p/web", "username": "more", "password": "12345678"}); err == nil {
		t.Error("too many logins")
	}
}

func TestPathRedirects(t *testing.T) {
	g := newSiteRig(t)
	set := func(list ...m) (any, error) {
		if list == nil {
			list = []m{}
		}
		return g.invoke(adminTok, "services.set_redirects", m{"service": "p/web", "redirects": list})
	}
	if _, err := set(m{"from": "/old/", "to": "/new"}, m{"from": "/docs", "to": "https://docs.example.org/x", "permanent": true}); err != nil {
		t.Fatal(err)
	}
	r, _ := g.rulesOf("app.example.org")
	if len(r.Redirects) != 2 || r.Redirects[0].To != "/new" || !r.Redirects[1].Permanent {
		t.Fatalf("%+v", r.Redirects)
	}
	for _, bad := range [][]m{
		{{"from": "old", "to": "/new"}}, {{"from": "/a", "to": "javascript:alert(1)"}}, {{"from": "/a", "to": "//evil.example"}},
		{{"from": "/a", "to": "/b"}, {"from": "/a/", "to": "/c"}}, {{"from": "/a", "to": "/x\r\nSet-Cookie: a"}},
	} {
		if _, err := set(bad...); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if _, err := set(); err != nil {
		t.Fatal(err)
	}
	if len(g.lastArgs().Rules) != 0 {
		t.Error("the redirects are still there")
	}
}

func TestRulesOfAServerHaveASizeLimit(t *testing.T) {
	g := newSiteRig(t)
	long := func(n int) []m {
		var l []m
		for i := range n {
			l = append(l, m{"from": fmt.Sprintf("/%d%s", i, strings.Repeat("a", 200)), "to": "/" + strings.Repeat("b", 300)})
		}
		return l
	}
	if _, err := g.invoke(adminTok, "services.set_redirects", m{"service": "p/web", "redirects": long(proxyspec.MaxRulesBytes/520 + 2)}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("%v", err)
	}
	if s := g.must(readTok, "services.site", m{"service": "p/web"}).(SiteOut); len(s.Redirects) != 0 {
		t.Error("a refused list was saved")
	}
}

func TestDomainRedirect(t *testing.T) {
	g := newSiteRig(t)
	tls := g.px.lastTLS
	out := g.must(adminTok, "domains.set_redirect", m{"name": "www.example.org", "to": "app.example.org", "permanent": true}).(DomainChangeOut)
	if !out.Applied || out.Domain.RedirectTo != "app.example.org" || !out.Domain.RedirectPermanent {
		t.Fatalf("%+v", out)
	}
	if _, d := g.rulesOf("www.example.org"); d.Redirect == nil || d.Redirect.Host != "app.example.org" || !d.Redirect.Permanent || g.px.lastTLS != tls {
		t.Errorf("%+v", d)
	}
	for _, bad := range []m{
		{"name": "app.example.org", "to": "www.example.org"}, // its target is itself redirected
		{"name": "www.example.org", "to": "www.example.org"},
		{"name": "www.example.org", "to": "other.example.org"},
	} {
		if _, err := g.invoke(adminTok, "domains.set_redirect", bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	// The target goes: the domain serves the app again.
	g.must(g.user(true), "domains.remove", m{"name": "app.example.org"})
	if _, d := g.rulesOf("www.example.org"); d.Redirect != nil {
		t.Errorf("redirected to a domain that is gone: %+v", d)
	}
}

func TestMovedDomainForgetsItsRedirects(t *testing.T) {
	g := newSiteRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = 80 WHERE id = ?`, g.svc2)
	g.must(adminTok, "domains.set_redirect", m{"name": "www.example.org", "to": "app.example.org"})
	g.must(g.user(true), "domains.move", m{"name": "app.example.org", "service": "p/api"})
	if _, d := g.rulesOf("www.example.org"); d.Redirect != nil {
		t.Error("a domain redirects to another app's domain")
	}
}

// An agent that does not know site rules must not serve a protected app open.
func TestOldAgentFailsClosed(t *testing.T) {
	a := agentops.ApplyArgs{
		Rules: []proxyspec.SiteRules{{Logins: []proxyspec.Login{{User: "a", Hash: "h"}}, Maintenance: true}, {Maintenance: true}, {Redirects: []proxyspec.Redirect{{From: "/a", To: "/b"}}}},
		Domains: []agentops.DomainSpec{{Host: "a", Upstream: "u", Rules: 1}, {Host: "b", Upstream: "u", Rules: 2}, {Host: "c", Upstream: "u", Rules: 3},
			{Host: "d", Upstream: "u", Redirect: &proxyspec.HostRedirect{Host: "a"}}},
		Routes: []agentops.Route{{Port: 1, Upstream: "u", Rules: 1}, {Port: 2, Upstream: "u"}},
	}
	got := withoutRules(a)
	want := []string{agentops.PageNotRunning, agentops.PageMaintenance, "", ""}
	for i, d := range got.Domains {
		if d.Page != want[i] || (d.Page == "") != (d.Upstream == "u") || d.Rules != 0 || d.Redirect != nil {
			t.Errorf("%+v", d)
		}
	}
	if got.Rules != nil || got.Routes[0].Upstream != "" || got.Routes[0].Page != agentops.PageNotRunning || got.Routes[1].Upstream != "u" {
		t.Errorf("%+v", got.Routes)
	}
	if a.Domains[0].Rules != 1 || a.Routes[0].Upstream != "u" {
		t.Error("the caller's request was changed")
	}
}
