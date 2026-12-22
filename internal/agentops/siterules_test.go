package agentops

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

func protectedArgs(t *testing.T) ApplyArgs {
	t.Helper()
	return ApplyArgs{
		Rules:   []proxyspec.SiteRules{{Logins: []proxyspec.Login{{User: "sam", Hash: proxyspec.DummyHash}}}},
		Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning, Rules: 1}, {Host: "b.example.com", Page: PageNotRunning}},
	}
}

func TestSiteRulesReachTheRightSites(t *testing.T) {
	f := &fakeDesired{}
	r := domainRig(t, f)
	a := protectedArgs(t)
	a.Routes = []Route{{Port: 9000, Page: PageNotRunning, Rules: 1}}
	a.Domains[1].Redirect = &proxyspec.HostRedirect{Host: "a.example.com", Permanent: true}
	if _, err := r.rawCall("proxy_apply", a); err != nil {
		t.Fatal(err)
	}
	d := f.want[len(f.want)-1]
	if d.Routes[0].Rules == nil || d.TLS.Domains[0].Rules == nil || d.TLS.Domains[0].Rules.Logins[0].User != "sam" || d.TLS.Domains[1].Rules != nil || d.TLS.Domains[1].Redirect.Host != "a.example.com" {
		t.Fatalf("converted: %+v", d)
	}
	for name, change := range map[string]func(a *ApplyArgs){
		"rules that are not sent": func(a *ApplyArgs) { a.Domains[0].Rules = 2 },
		"a negative place":        func(a *ApplyArgs) { a.Domains[0].Rules = -1 },
		"a bad hash":              func(a *ApplyArgs) { a.Rules[0].Logins[0].Hash = "s3cret-plain" },
		"a loop to itself":        func(a *ApplyArgs) { a.Domains[0].Redirect = &proxyspec.HostRedirect{Host: "a.example.com"} },
		"a bad redirect name":     func(a *ApplyArgs) { a.Domains[0].Redirect = &proxyspec.HostRedirect{Host: "a.example.com/x"} },
	} {
		a := protectedArgs(t)
		change(&a)
		if _, err := r.rawCall("proxy_apply", a); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A binary from before the site rules must not serve a protected site from the saved file.
func TestProtectedStateIsRefusedByAnOlderBinary(t *testing.T) {
	r := newStateRig(t, "")
	version := func(a ApplyArgs) float64 {
		if _, err := r.call(t, a); err != nil {
			t.Fatal(err)
		}
		var env map[string]any
		b, _ := os.ReadFile(r.file())
		_ = json.Unmarshal(b, &env)
		return env["v"].(float64)
	}
	if v := version(protectedArgs(t)); v != ProxyStateVersion {
		t.Fatalf("a protected state has version %v", v)
	}
	r2 := newStateRig(t, r.dir)
	if !r2.restore() || r2.ap.want[0].TLS.Domains[0].Rules == nil {
		t.Fatalf("the protected state was not restored with its login: %s", r2.logs)
	}
	if v := version(ApplyArgs{Domains: []DomainSpec{{Host: "b.example.com", Page: PageNotRunning}}}); v != 1 {
		t.Fatalf("a plain state has version %v", v)
	}
}
