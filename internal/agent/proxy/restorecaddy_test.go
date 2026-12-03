package proxy

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// Caddy v2.11.9 leaves certmagic's shared cache options bound to the discarded tls app
// after a failed load (tls.go:218-224, caddy.go:435,505-513, Cleanup tls.go:531), so
// certificate events are dropped until the next good load. Measured with the internal
// issuer; behaviour with an ACME issuer is not measured, and that renewals run under the
// discarded app's configuration is a reading of the source, not a measurement. The restore
// load after a failed one (plan 0006 Revision 7, review fix 2) ends it: with a real Caddy,
// an internal issuer with 10 s certificates and renew_interval 500 ms (test only), renewal
// events keep arriving after an apply whose load failed.
// Reference: the systems review's probe TestZZRenewalAfterFailedLoad.
func TestCertEventsResumeAfterAFailedLoad(t *testing.T) {
	resetSink(t)
	s := newSite(t, TLSPart{}, nil)
	var mu sync.Mutex
	var renewals []time.Time
	SetEventWriter(func(_ context.Context, e CertEvent) error {
		if e.Kind == EventObtained && e.Renewal && e.Identifier == "a.example.com" {
			mu.Lock()
			renewals = append(renewals, time.Now())
			mu.Unlock()
		}
		return nil
	})
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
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
		for _, d := range c.TLS.Domains {
			if d.Host == "fail.example.com" { // the failing load: a server that cannot bind
				m["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)["zz"] = map[string]any{
					"listen": []string{held.Addr().String()}, "automatic_https": map[string]any{"disable": true}}
			}
		}
		b, _ = json.Marshal(m)
		return caddy.Load(b, true)
	}
	// certmagic's cache keeps the options of the first load that created it (here the
	// default 10-minute check), so the test starts from a stopped Caddy, as the spike did.
	_ = caddy.Stop()
	time.Sleep(500 * time.Millisecond)
	good := TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: []Domain{{Host: "a.example.com", Upstream: hostPort(s.app)}}}
	s.apply(t, Desired{TLS: good})
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(renewals) }
	waitUntil(t, 40*time.Second, "a first renewal", func() bool { return count() >= 1 })

	bad := good
	bad.Domains = append(append([]Domain{}, good.Domains...), Domain{Host: "fail.example.com", Upstream: hostPort(s.app)})
	res, err := s.ap.ApplyDesired(context.Background(), Desired{TLS: bad}, false)
	if err != nil || res.ConfigError == "" || res.Loads != 2 {
		t.Fatalf("%v %+v: want one failed load and one restore", err, res)
	}
	before := count()
	waitUntil(t, 40*time.Second, "a renewal after the failed load", func() bool { return count() > before })
}
