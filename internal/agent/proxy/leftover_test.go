package proxy

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
)

// A name that left the config (removed, or switched to an upload) and is still managed
// by certmagic because an issuance finished just after the load that dropped it must
// not be renewed or sent to any CA (plan 0006 D11, rule 12): it matches no listed
// subject, so without the catch-all policy it would fall to Caddy's default public
// automation policy (not on-demand, Let's Encrypt and ZeroSSL, no e-mail). With a real
// Caddy, the internal issuer, 10 s certificates and renew_interval 500 ms, the test
// puts such a leftover under management through the tls app's own Manage (what the
// late issuance does) after (a) a switch to an upload and (b) a removal, and watches
// twelve renew intervals: no certificate event may name either.
func TestALeftoverManagedNameIsNeverRenewedOrSentToACA(t *testing.T) {
	resetSink(t)
	resetUploads(t)
	s := newSite(t, TLSPart{}, nil)
	var mu sync.Mutex
	events := map[string]int{}
	SetEventWriter(func(_ context.Context, e CertEvent) error {
		mu.Lock()
		events[e.Identifier]++
		mu.Unlock()
		return nil
	})
	count := func(n string) int { mu.Lock(); defer mu.Unlock(); return events[n] }
	s.ap.load = func(c Config) error {
		b, err := BuildConfig(c)
		if err != nil {
			return err
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		auto := m["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)
		auto["renew_interval"] = "500ms"
		for _, p := range auto["policies"].([]any) {
			for _, is := range p.(map[string]any)["issuers"].([]any) {
				if im := is.(map[string]any); im["module"] == "internal" {
					im["lifetime"] = "10s"
				}
			}
		}
		b, _ = json.Marshal(m)
		return caddy.Load(b, true)
	}
	_ = caddy.Stop()
	time.Sleep(500 * time.Millisecond)
	both := TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: []Domain{
		{Host: "gone.example.com", Upstream: hostPort(s.app)}, {Host: "sw.example.com", Upstream: hostPort(s.app)},
		{Host: "last.example.com", Upstream: hostPort(s.app)}}}
	s.apply(t, Desired{TLS: both})
	waitUntil(t, 40*time.Second, "both first certificates", func() bool {
		return count("gone.example.com") >= 1 && count("sw.example.com") >= 1 && count("last.example.com") >= 1
	})

	// The load that removes gone and switches sw to an upload.
	u := newUpload(t, time.Hour, "sw.example.com")
	mustPut(t, "sw.example.com", u)
	after := TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: []Domain{{Host: "sw.example.com", Upstream: hostPort(s.app)}}, Uploaded: []string{"sw.example.com"}}
	s.apply(t, Desired{TLS: after})
	time.Sleep(time.Second) // let anything started by the old config settle
	base := map[string]int{"gone.example.com": count("gone.example.com"), "sw.example.com": count("sw.example.com")}

	// The late issuance: certmagic is asked to manage both names under the NEW config.
	app, err := caddy.ActiveContext().App("tls")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.(*caddytls.TLS).Manage(map[string]struct{}{"gone.example.com": {}, "sw.example.com": {}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second) // twelve renew intervals; a 10 s certificate would be renewed
	for n, b := range base {
		if got := count(n); got != b {
			t.Errorf("%s: %d certificate events after the leftover was managed (a CA was asked)", n, got-b)
		}
	}
	if got := serialServed(s, "sw.example.com"); got != u.serial {
		t.Errorf("the upload is not what sw.example.com serves: %d, want %d", got, u.serial)
	}

	// Remove every name: the config now has none, and the catch-all must stay (Revision 8,
	// review fix 8), so a leftover for the last name still meets it and no CA.
	s.apply(t, Desired{TLS: TLSPart{ACME: ACME{Issuer: IssuerInternal}}})
	time.Sleep(time.Second)
	base["last.example.com"] = count("last.example.com")
	app, err = caddy.ActiveContext().App("tls") // each load has its own tls app instance
	if err != nil {
		t.Fatal(err)
	}
	if err := app.(*caddytls.TLS).Manage(map[string]struct{}{"last.example.com": {}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second)
	if got := count("last.example.com"); got != base["last.example.com"] {
		t.Errorf("last.example.com: %d certificate events after every name was removed (the default policy took it)", got-base["last.example.com"])
	}
}
