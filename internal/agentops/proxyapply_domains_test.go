package agentops

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
)

// fakeDesired is a RouteApplier that also takes the domain part.
type fakeDesired struct {
	fakeApplier
	mu2  sync.Mutex
	want []proxy.Desired
	res  proxy.Result
	err  error
	hook func() // runs inside ApplyDesired, without the lock (a test measures overlap)
}

func (f *fakeDesired) ApplyDesired(_ context.Context, d proxy.Desired, _ bool) (proxy.Result, error) {
	if f.hook != nil {
		f.hook()
	}
	f.mu2.Lock()
	defer f.mu2.Unlock()
	f.want = append(f.want, d)
	return f.res, f.err
}

func domainRig(t *testing.T, f *fakeDesired) *rig {
	return newRig(t, func(d *Deps) { d.Proxy = f })
}

func TestProxyApplyConvertsDomains(t *testing.T) {
	f := &fakeDesired{res: proxy.Result{ConfigError: "Caddy refused the configuration", Loads: 2}}
	rg := domainRig(t, f)
	res, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{
		Routes: []Route{{Port: 9000, Page: PageNotRunning}},
		Domains: []DomainSpec{
			{Host: "app.example.com", Upstream: "10.250.7.2:8080"},
			{Host: "try.example.com", Page: PageMaintenance, Test: true},
			{Host: "off.example.com", Paused: true},
		},
		Panel: &PanelSpec{Domain: "panel.example.com", KeepIP: true},
		ACME:  &ACMESpec{Email: "ops@example.com", Issuer: "internal"}, Uploaded: []string{"app.example.com"},
	})
	if err != nil || !res.Applied || res.ConfigError != "Caddy refused the configuration" || res.Loads != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	want := proxy.Desired{
		Routes: []proxy.AppRoute{{Port: 9000, Static: proxy.NotRunning()}},
		TLS: proxy.TLSPart{
			Domains: []proxy.Domain{
				{Host: "app.example.com", Upstream: "10.250.7.2:8080"},
				{Host: "try.example.com", Static: proxy.Maintenance(), Test: true},
				{Host: "off.example.com", Paused: true},
			},
			PanelDomain: "panel.example.com", ACME: proxy.ACME{Email: "ops@example.com", Issuer: "internal"},
			Uploaded: []string{"app.example.com"},
		},
		KeepIP: true,
	}
	if len(f.want) != 1 || !reflect.DeepEqual(f.want[0], want) {
		t.Fatalf("%+v", f.want)
	}
	// An apply with no domain part reaches the applier with none: it clears them.
	if _, err := rg.cl.ProxyApply(ctx5(t), nil, false); err != nil {
		t.Fatal(err)
	}
	if got := f.want[1]; len(got.TLS.Domains) != 0 || got.TLS.PanelDomain != "" || got.KeepIP {
		t.Fatalf("%+v", got)
	}
}

func TestProxyApplyRefusesBraces(t *testing.T) {
	f := &fakeDesired{}
	rg := domainRig(t, f)
	ok := DomainSpec{Host: "app.example.com", Upstream: "10.250.7.2:80"}
	for name, a := range map[string]ApplyArgs{
		"acme email":     {Domains: []DomainSpec{ok}, ACME: &ACMESpec{Email: "{file./etc/serverdock/key}@example.com"}},
		"acme directory": {Domains: []DomainSpec{ok}, ACME: &ACMESpec{Directory: "https://ca.example.net/{env.HOME}"}},
		"ca root file":   {Domains: []DomainSpec{ok}, ACME: &ACMESpec{CARootFile: "/{env.X}/ca.pem"}},
		"acme issuer":    {Domains: []DomainSpec{ok}, ACME: &ACMESpec{Issuer: "{env.X}"}},
		"domain host":    {Domains: []DomainSpec{{Host: "{env.X}.example.com", Upstream: "10.250.7.2:80"}}},
		"uploaded":       {Domains: []DomainSpec{ok}, Uploaded: []string{"{file.x}"}},
		"panel domain":   {Panel: &PanelSpec{Domain: "{env.X}.example.com"}},
	} {
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), a); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A host Caddy would treat as local (an IP literal, a wildcard, no dot, a space,
	// a reserved suffix) fails SubjectQualifiesForPublicCert and the name rules.
	for _, host := range []string{"10.0.0.1", "[2001:db8::1]", "a.*.example.com", "*.com", "nodot", "a b.example.com", "foo.local", "localhost", "", "UPPER.example.com", "a.example.com."} {
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: host, Page: PageNotRunning}}}); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("host %q: %v", host, err)
		}
		if host == "" {
			continue // an empty panel domain means none
		}
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Panel: &PanelSpec{Domain: host}}); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("panel domain %q: %v", host, err)
		}
	}
	if len(f.want) != 0 {
		t.Fatalf("%d refused lists reached the proxy", len(f.want))
	}
	// A private name is taken with its uploaded certificate (plan 0046 G), never to be automated.
	if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "nas.lan", Page: PageNotRunning}}, Uploaded: []string{"nas.lan"}}); err != nil {
		t.Errorf("a private name with a certificate: %v", err)
	}
}

func TestProxyApplyDomainRules(t *testing.T) {
	f := &fakeDesired{}
	rg := domainRig(t, f)
	many := make([]DomainSpec, MaxDomains+1)
	for i := range many {
		many[i] = DomainSpec{Host: "d" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".example.com", Page: PageNotRunning}
	}
	for name, a := range map[string]ApplyArgs{
		"too many":              {Domains: many},
		"duplicate":             {Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}, {Host: "a.example.com", Page: PageNotRunning}}},
		"upstream and page":     {Domains: []DomainSpec{{Host: "a.example.com", Upstream: "10.250.7.2:80", Page: PageNotRunning}}},
		"unknown page":          {Domains: []DomainSpec{{Host: "a.example.com", Page: "custom"}}},
		"a host name upstream":  {Domains: []DomainSpec{{Host: "a.example.com", Upstream: "app.internal:80"}}},
		"panel is an app":       {Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}}, Panel: &PanelSpec{Domain: "a.example.com"}},
		"uploaded not a domain": {Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}}, Uploaded: []string{"b.example.com"}},
		"http directory":        {ACME: &ACMESpec{Directory: "http://ca.example.net/dir"}},
		"relative ca root":      {ACME: &ACMESpec{CARootFile: "ca.pem"}},
		"unknown issuer":        {ACME: &ACMESpec{Issuer: "zerossl"}},
	} {
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), a); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A domain's upstream is held to the app network's static range like a route's.
	for _, up := range []string{"10.250.7.1:80", "10.250.7.200:80", "127.0.0.1:80", "8.8.8.8:80"} {
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Upstream: up}}}); !IsCode(err, agent.CodePolicy) {
			t.Errorf("%s: %v", up, err)
		}
	}
	if len(f.want) != 0 {
		t.Fatalf("%d refused lists reached the proxy", len(f.want))
	}
	// A private name is taken with its uploaded certificate (plan 0046 G), never to be automated.
	if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "nas.lan", Page: PageNotRunning}}, Uploaded: []string{"nas.lan"}}); err != nil {
		t.Errorf("a private name with a certificate: %v", err)
	}
	// The agent's error text never leaves: a refusal from the applier is a fixed sentence.
	f.err = errors.Join(proxy.ErrBadDesired, errors.New("/secret/path"))
	_, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}}})
	if !IsCode(err, agent.CodeInvalid) || strings.Contains(err.Error(), "/secret") {
		t.Fatalf("%v", err)
	}
}

// An applier that cannot take domains (the old interface) refuses them rather than
// dropping them.
func TestProxyApplyWithAnOldApplierRefusesDomains(t *testing.T) {
	f := &fakeApplier{}
	rg := proxyRig(t, f)
	_, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}}})
	if !IsCode(err, agent.CodeConflict) || len(f.got) != 0 {
		t.Fatalf("%v", err)
	}
}

// The strict decoder refuses unknown keys, so a misspelt domain field is not ignored.
func TestProxyApplyDomainFieldsAreStrict(t *testing.T) {
	f := &fakeDesired{}
	rg := domainRig(t, f)
	_, err := rg.rawCall(agent.OpProxyApply, map[string]any{"domains": []map[string]any{{"host": "a.example.com", "page": "not_running", "tset": true}}})
	if !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("%v", err)
	}
}

func FuzzProxyApplyDomains(f *testing.F) {
	for _, s := range []string{"app.example.com", "{env.X}", "10.0.0.1", "a b", "*.x.com", "xn--ls8h.example.com", "", "é.example.com"} {
		f.Add(s, s, s)
	}
	h := &handlers{}
	f.Fuzz(func(t *testing.T, host, email, dir string) {
		p, _, err := h.domainPart(ApplyArgs{Domains: []DomainSpec{{Host: host, Page: PageNotRunning}}, ACME: &ACMESpec{Email: email, Directory: dir}})
		if err != nil {
			return
		}
		// Whatever is accepted holds no brace and a name that qualifies.
		for _, s := range []string{host, email, dir} {
			if strings.ContainsAny(s, "{}") {
				t.Fatalf("accepted a brace in %q", s)
			}
		}
		if err := proxy.ValidName(p.Domains[0].Host); err != nil {
			t.Fatalf("accepted %q: %v", host, err)
		}
	})
}

// When every load failed but the tables landed, the apply is a result with the fixed
// sentence, not a plain failure (plan 0006 Revision 8, orchestrator note).
func TestProxyApplyTotalFailureWithTablesLandedIsAResult(t *testing.T) {
	f := &fakeDesired{res: proxy.Result{ConfigError: "Caddy refused the configuration", Failed: []int{9000}, Loads: 3}, err: errors.New("every load failed")}
	rg := domainRig(t, f)
	res, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Routes: []Route{{Port: 9000, Page: PageNotRunning}}, Domains: []DomainSpec{{Host: "app.example.com"}}})
	if err != nil || !res.Applied || res.ConfigError == "" || res.Loads != 3 || len(res.FailedPorts) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	// A failure with no result (nothing landed) stays an error.
	f.res, f.err = proxy.Result{}, errors.New("boom")
	if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Routes: []Route{{Port: 9000, Page: PageNotRunning}}}); err == nil {
		t.Error("a failure that landed nothing must stay an error")
	}
}
