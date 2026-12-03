package proxy

import (
	"context"
	"encoding/json"
	"testing"
)

func pausedIn(c Config, host string) (paused, present bool) {
	for _, d := range c.TLS.Domains {
		if d.Host == host {
			return d.Paused, true
		}
	}
	return false, false
}

// A name the restart budget paused in a failing attempt is not put back by D3's
// fallback load or by the restore load: both use the committed part with the desired
// part's pauses merged in (plan 0006 Revision 8, review fix 6).
func TestFallbackAndRestoreKeepTheNamesThePauseTookOut(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap, d := committedWith(t, f, "a.example.com", "b.example.com")
	// The next apply adds c (the load fails) and pauses a.
	bad := domainDesired("10.0.0.2:80", "a.example.com", "b.example.com", "c.example.com")
	bad.Routes = d.Routes
	bad.TLS.Domains[0].Paused = true
	f.failTLS = func(c Config) bool { _, ok := pausedIn(c, "c.example.com"); return ok }
	n := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.ConfigError == "" || res.Loads != 2 {
		t.Fatalf("%v %+v: want the failed load and the fallback", err, res)
	}
	for i, c := range f.loads[n+1:] { // the fallback
		if p, ok := pausedIn(c, "a.example.com"); !ok || !p {
			t.Errorf("load %d after the failure put the paused name back (paused=%v present=%v)", i, p, ok)
		}
		if p, _ := pausedIn(c, "b.example.com"); p {
			t.Errorf("load %d paused a name the budget did not pause", i)
		}
		if _, ok := pausedIn(c, "c.example.com"); ok {
			t.Errorf("load %d carries the part that failed", i)
		}
	}
	// What runs now is the committed part with the pause: a deploy loads nothing.
	if res, err := ap.ApplyDesired(ctx, bad, false); err != nil || res.Loads != 0 {
		t.Errorf("%v %+v", err, res)
	}

	// The restore load: the failed load and the fallback both fail, the restore works.
	f2 := &fakeLoad{}
	ap2, d2 := committedWith(t, f2, "a.example.com", "b.example.com")
	bad2 := domainDesired("10.0.0.2:80", "a.example.com", "b.example.com", "c.example.com")
	bad2.Routes = d2.Routes
	bad2.TLS.Domains[0].Paused = true
	fails := 0
	f2.failTLS = func(Config) bool { fails++; return fails <= 2 }
	n2 := f2.count()
	res, err = ap2.ApplyDesired(ctx, bad2, false)
	if err == nil || res.Loads != 3 { // every load failed, then the restore worked
		t.Fatalf("%v %+v: want the failed load, the fallback and the restore", err, res)
	}
	restore := f2.loads[n2+2]
	if p, ok := pausedIn(restore, "a.example.com"); !ok || !p {
		t.Errorf("the restore load put the paused name back: paused=%v present=%v", p, ok)
	}
}

// Once a part with names was committed, every later config keeps the catch-all policy
// and the deny permission, the last name's removal included; a process that never had
// a name keeps the no-domain shape (Revision 8, review fix 8).
func TestCatchAllStaysAfterTheLastNameIsRemoved(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	if f.loads[0].KeepAutomation {
		t.Fatal("a process with no name must keep the M2 shape")
	}
	d := domainDesired("10.0.0.2:80", "a.example.com")
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ap.ApplyDesired(ctx, Desired{}, false); err != nil {
		t.Fatal(err)
	}
	last := f.loads[f.count()-1]
	if len(last.TLS.Domains) != 0 || !last.KeepAutomation {
		t.Fatalf("the load that removed the last name: %+v keep=%v", last.TLS, last.KeepAutomation)
	}
	cfg := serverCfg(TLSPart{})
	cfg.KeepAutomation = true
	b, err := BuildConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = jsonUnmarshal(b, &m)
	auto := m["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)
	checkCatchAll(t, auto["policies"].([]any))
	if auto["on_demand"].(map[string]any)["permission"].(map[string]any)["module"] != "serverdock_deny" {
		t.Error("no deny permission")
	}
	// Never a name: no automation block (the no-domain golden is unchanged).
	plain, _ := BuildConfig(serverCfg(TLSPart{}))
	if string(plain) == string(b) {
		t.Error("KeepAutomation changed nothing")
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// A base part with names that fails to load falls back to the panel alone; that fallback
// config must already carry the catch-all and the deny permission, because the failed
// load may have started an issuance (Revision 8, review fix 8, second round).
func TestFallbackAfterAFailedFirstLoadCarriesTheCatchAll(t *testing.T) {
	f := &fakeLoad{}
	ap := fakeApplier(f)
	ap.base.TLS = TLSPart{Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}}}
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) > 0 }
	if err := ap.Start(); err != nil {
		t.Fatal(err)
	}
	if ap.BootError() == nil || f.count() != 2 {
		t.Fatalf("%v, %d loads: want a failed base load and the fallback", ap.BootError(), f.count())
	}
	fb := f.loads[1]
	if len(fb.TLS.Domains) != 0 || !fb.KeepAutomation {
		t.Fatalf("the fallback: %d domains, KeepAutomation=%v", len(fb.TLS.Domains), fb.KeepAutomation)
	}
	b, err := BuildConfig(fb)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	auto := m["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)
	checkCatchAll(t, auto["policies"].([]any))
}
