package proxy

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests of the review fixes of plan 0006 Revision 7: restore load, the failed full
// key, the host table from the committed part, k+2 loads, KeepIP at Start, stale
// uploads, panel host names.

func committedWith(t *testing.T, f *fakeLoad, hostsList ...string) (*Applier, Desired) {
	t.Helper()
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.0.0.2:80", hostsList...)
	d.Routes = []AppRoute{up(9000, "10.0.0.2:81")}
	if _, err := ap.ApplyDesired(context.Background(), d, false); err != nil {
		t.Fatal(err)
	}
	return ap, d
}

// Caddy leaves certmagic bound to the discarded config after a failed load: one
// restore load of the committed config follows, and Loads counts it.
func TestRestoreLoadAfterAFailedLoad(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap, d := committedWith(t, f, "good.example.com")
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 2 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = d.Routes
	n := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.Loads != 2 || res.ConfigError != "Caddy refused the configuration" {
		t.Fatalf("%v %+v", err, res)
	}
	if last := f.loads[f.count()-1]; len(last.TLS.Domains) != 1 || len(last.Apps) != 1 || f.count() != n+2 {
		t.Errorf("the last load was not the committed config: %+v", last.TLS)
	}
	// A deploy after it loads nothing.
	if res, err := ap.ApplyDesired(ctx, bad, false); err != nil || res.Loads != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	// A config with no managed name has nothing to restore (M3a's counts stay).
	f2 := &fakeLoad{}
	ap2 := started(t, f2, TLSPart{})
	f2.failAll = errors.New("boom")
	_, _ = ap2.Apply(ctx, routes(9000), false)
	if f2.count() != 3 { // the boot load, the failed one and M3a's probe of the one new port: no restore
		t.Errorf("%d loads for a failed ports-only load", f2.count())
	}
}

// If the restore fails too, ConfigError says the configuration could not be restored,
// and it is not tried again on every deploy.
func TestRestoreFailureSaysTheConfigCouldNotBeRestored(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap, d := committedWith(t, f, "good.example.com")
	f.failAll = errors.New("boom")
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = d.Routes
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.ConfigError != msgRenewalStopped || res.Loads != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	n := f.count()
	for i := 0; i < 3; i++ {
		if res, err := ap.ApplyDesired(ctx, bad, false); err != nil || res.Loads != 0 || res.ConfigError != msgRenewalStopped {
			t.Fatalf("deploy %d: %v %+v", i, err, res)
		}
	}
	if f.count() != n {
		t.Errorf("%d loads on deploys", f.count()-n)
	}
	// The retry path tries again, and a good load ends it.
	f.failAll = nil
	if res, err := ap.ApplyDesired(ctx, bad, true); err != nil || res.ConfigError != "" {
		t.Fatalf("%v %+v", err, res)
	}
}

// The fallback fails too (a new domain and a taken new port): the tables still follow
// the running config and three deploys with the same key load nothing.
func TestFallbackAlsoFailingLoadsNothingOnDeploys(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap, d := committedWith(t, f, "good.example.com")
	// Every load with a domain fails, the committed part's too (the fallback).
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) >= 1 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = []AppRoute{up(9000, "10.0.0.2:81"), up(9001, "10.0.0.3:81")}
	_, err := ap.ApplyDesired(ctx, bad, false)
	if err == nil {
		t.Fatal("the first apply must say that nothing loaded")
	}
	n := f.count()
	for i := 0; i < 3; i++ {
		x := domainDesired("10.0.0."+string(rune('4'+i))+":80", "good.example.com", "new.example.com")
		x.Routes = []AppRoute{up(9000, "10.0.0."+string(rune('4'+i))+":81"), up(9001, "10.0.0.3:81")}
		res, err := ap.ApplyDesired(ctx, x, false)
		if err != nil || res.Loads != 0 || res.ConfigError == "" || !reflect.DeepEqual(res.Failed, []int{9001}) {
			t.Fatalf("deploy %d: %v %+v", i, err, res)
		}
		if tableOf(9000) != "up 10.0.0."+string(rune('4'+i))+":81" || hostAnswer("good.example.com") != "up 10.0.0."+string(rune('4'+i))+":80" {
			t.Errorf("deploy %d: the tables did not swap: %s %s", i, tableOf(9000), hostAnswer("good.example.com"))
		}
	}
	if f.count() != n {
		t.Fatalf("%d loads on three deploys after a double failure", f.count()-n)
	}
	_ = d
	// The explicit retry path loads again; a changed key does too.
	if res, _ := ap.ApplyDesired(ctx, bad, true); res.Loads == 0 {
		t.Error("the retry path did not load")
	}
}

// An error that names no port under a new part goes straight to the fallback: no
// probing of the ports under the part that is known not to load.
func TestNoPortErrorUnderANewPartGoesStraightToTheFallback(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap, _ := committedWith(t, f, "good.example.com")
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 2 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = []AppRoute{up(9000, "10.0.0.2:81"), up(9100, "10.0.0.3:81"), up(9101, "10.0.0.4:81"), up(9102, "10.0.0.5:81")}
	n := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.Loads != 2 || f.count() != n+2 { // the new part once, then the fallback
		t.Fatalf("%v %+v, %d loads", err, res, f.count()-n)
	}
	if len(f.loads[n+1].TLS.Domains) != 1 || len(f.loads[n+1].Apps) != 4 {
		t.Errorf("the fallback carried %+v with %d ports", f.loads[n+1].TLS, len(f.loads[n+1].Apps))
	}
}

// With managed names, the probing of an error that names no port stops after one
// successful load.
func TestProbingStopsAfterOneSuccessfulLoadWithManagedNames(t *testing.T) {
	ctx := context.Background()
	for _, managed := range []bool{true, false} {
		f := &fakeLoad{}
		ap := started(t, f, TLSPart{})
		if managed {
			_, _ = ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "good.example.com"), false)
		}
		f.failPorts = map[int]bool{9001: true, 9002: true} // each alone fails; so do both
		d := Desired{TLS: ap.committed, Routes: routes(9001, 9002)}
		n := f.count()
		_, err := ap.ApplyDesired(ctx, d, false)
		loads := f.count() - n
		if managed && (err == nil || loads > 4) { // three failed probes and the restore, never a good one
			t.Errorf("managed: %v, %d loads", err, loads)
		}
		if !managed && (err != nil || loads < 4) {
			t.Errorf("ports only: %v, %d loads (M3a probes one by one)", err, loads)
		}
	}
}

// A failed domain change keeps the old names: the host table comes from the committed
// part, the answers from the desired state.
func TestHostTableFollowsTheCommittedPart(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	good := Desired{TLS: TLSPart{PanelDomain: "panel.example.com", Domains: []Domain{{Host: "app.example.com", Upstream: "10.0.0.2:80"}}}}
	if _, err := ap.ApplyDesired(ctx, good, false); err != nil {
		t.Fatal(err)
	}
	f.failTLS = func(c Config) bool { return c.TLS.PanelDomain == "newpanel.example.com" || len(c.TLS.Domains) == 2 }
	bad := Desired{TLS: TLSPart{PanelDomain: "newpanel.example.com", Domains: []Domain{
		{Host: "app.example.com", Upstream: "10.0.0.9:80"}, {Host: "new.example.com", Upstream: "10.0.0.8:80"}}}, KeepIP: true}
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	tb := hosts.Load()
	if tb == nil || tb.panelDomain != "panel.example.com" {
		t.Fatalf("the panel domain in the table is %+v: the old one is still what is served", tb)
	}
	if hostAnswer("app.example.com") != "up 10.0.0.9:80" || hostAnswer("new.example.com") != "unknown" || !tb.keepIP {
		t.Errorf("app %s, new %s, keepIP %v", hostAnswer("app.example.com"), hostAnswer("new.example.com"), tb.keepIP)
	}
}

// The failed panel-domain change, against a real Caddy: the old name keeps its HSTS and
// the new one gets 421 and no HSTS.
func TestFailedPanelDomainChangeKeepsTheOldNameServed(t *testing.T) {
	s := newSite(t, TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}, nil)
	real := s.ap.load
	s.ap.load = func(c Config) error {
		if c.TLS.PanelDomain == "newpanel.example.com" {
			return errors.New("boom")
		}
		return real(c)
	}
	res, err := s.ap.ApplyDesired(context.Background(), Desired{TLS: TLSPart{PanelDomain: "newpanel.example.com", ACME: ACME{Issuer: IssuerInternal}}}, false)
	if err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	if resp, _ := s.tlsDo(t, "localhost", "panel.example.com", "/", nil); resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") == "" {
		t.Errorf("the old panel domain: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ := s.tlsDo(t, "localhost", "newpanel.example.com", "/", nil)
	if resp.StatusCode != 421 || resp.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("the new name whose certificate never loaded: %d %v", resp.StatusCode, resp.Header)
	}
}

// --panel-keep-ip holds from Start, before the first route apply.
func TestKeepIPHoldsAtStart(t *testing.T) {
	for _, keep := range []bool{true, false} {
		f := &fakeLoad{}
		ap := fakeApplier(f)
		ap.base.TLS = TLSPart{PanelDomain: "panel.example.com"}
		ap.base.KeepIP = keep
		if err := ap.Start(); err != nil {
			t.Fatal(err)
		}
		if tb := hosts.Load(); tb == nil || tb.keepIP != keep {
			t.Errorf("keep-IP %v: table %+v", keep, tb)
		}
		_ = ap.Stop()
	}
}

// The base part comes from the database: it is validated like proxy_apply's, and a bad
// one is a boot error with the panel alone, not a config.
func TestStartValidatesTheBasePart(t *testing.T) {
	f := &fakeLoad{}
	ap := fakeApplier(f)
	ap.base.TLS = TLSPart{PanelDomain: "app.example.com", Domains: []Domain{{Host: "app.example.com"}, {Host: "localhost"}}}
	if err := ap.Start(); err != nil || ap.BootError() == nil {
		t.Fatalf("%v %v", err, ap.BootError())
	}
	if f.count() != 1 || len(f.loads[0].TLS.Domains) != 0 {
		t.Errorf("a bad base part reached a load: %d loads %+v", f.count(), f.loads[0].TLS)
	}
}

// A domain, an uploaded name or the panel domain equal to a --panel-host name is
// refused, and the generator leaves it out.
func TestAppDomainEqualToAPanelHostIsRefused(t *testing.T) {
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{}) // fakeApplier's panel has no hosts: give it some
	ap.base.Panel.Hosts = []string{"admin.example.net"}
	n := f.count()
	for name, d := range map[string]Desired{
		"domain":   domainDesired("10.0.0.2:80", "ADMIN.example.net.", "x.example.com"),
		"uploaded": {TLS: TLSPart{Domains: []Domain{{Host: "admin.example.net"}}, Uploaded: []string{"admin.example.net"}}},
		"panel":    {TLS: TLSPart{PanelDomain: "admin.example.net"}},
	} {
		if _, err := ap.ApplyDesired(context.Background(), d, false); !errors.Is(err, ErrBadDesired) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.count() != n {
		t.Error("a refused state loaded")
	}
	c := serverCfg(TLSPart{Domains: []Domain{{Host: "admin.example.net"}, {Host: "ok.example.com"}}, Uploaded: []string{"admin.example.net"}})
	c.Panel.Hosts = []string{"admin.example.net"}
	b, err := BuildConfig(c)
	if err != nil || strings.Contains(string(b), `"admin.example.net"]`) && strings.Contains(string(b), `"subjects":["admin.example.net"`) {
		t.Errorf("%v: the generator kept a panel host as a subject", err)
	}
}

// An upload removed from the config without a drop is not served, not present and
// not resurrected when the name becomes an upload domain again with no put.
func TestStaleUploadIsNotResurrected(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	s := uploadedSite(t, "up.example.com")
	// A connection accepted in the few milliseconds after a load can still reach the
	// retiring server (Revision 9, accepted), hence a short wait for the first answer.
	waitUntil(t, 5*time.Second, "the upload", func() bool { return serialServed(s, "up.example.com") == u.serial })
	if !present("up.example.com") {
		t.Fatal("not present")
	}
	s.apply(t, Desired{TLS: TLSPart{Domains: []Domain{{Host: "up.example.com", Upstream: hostPort(s.app)}}, ACME: ACME{Issuer: IssuerInternal}}})
	if st := CertStatus([]string{"up.example.com"})[0]; st.Source == SourceUpload || uploadedPresent("up.example.com") {
		t.Errorf("a switched-away upload is still counted: %+v", st)
	}
	s.apply(t, Desired{TLS: TLSPart{Domains: []Domain{{Host: "up.example.com", Upstream: hostPort(s.app)}}, Uploaded: []string{"up.example.com"}}})
	// Neither the old upload nor the straggler managed certificate (an issuance that
	// finished after the switch) may be served: the connection policy for uploaded
	// names never reads certmagic's cache, so the answer is the panel leaf. The first
	// answer after a load may come from the retiring server (a few milliseconds).
	waitUntil(t, 5*time.Second, "the panel leaf for a waiting upload name", func() bool { return serialServed(s, "up.example.com") == 0 })
	time.Sleep(500 * time.Millisecond) // a straggler lands 20 to 80 ms after the load
	if got := serialServed(s, "up.example.com"); got != 0 {
		t.Fatalf("a waiting upload name served %d", got)
	}
	if uploadedPresent("up.example.com") || present("up.example.com") || trusted("up.example.com") {
		t.Error("present with no put")
	}
	if st := CertStatus([]string{"up.example.com"})[0]; st.Source != SourceNone || st.Present {
		t.Errorf("a straggler managed certificate is reported for an upload name: %+v", st)
	}
	if resp, _ := s.plainDo(t, "GET", "up.example.com", "/"); resp.StatusCode != 503 {
		t.Errorf(":80 for a waiting upload name: %d (a straggler must not make it redirect)", resp.StatusCode)
	}
	// A new put brings it back (the old managed certificate, if still cached, may win
	// for a moment).
	u2 := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u2)
	if got := serialServed(s, "up.example.com"); got != u2.serial {
		t.Errorf("after a new put: %d", got) // a put is one pointer swap: no waiting
	}
}

// Events: the boot buffer is drained before the writer is published, in order, under
// one shared deadline; the rest is counted as dropped.
func TestBootBufferDrainsBeforePublishingAndSharesOneDeadline(t *testing.T) {
	resetSink(t)
	for i := 0; i < 10; i++ {
		deliver(CertEvent{Kind: EventObtained, Identifier: "a.example.com", Renewal: i == 0})
	}
	var order []bool
	var ids []string
	published := false
	SetEventWriter(func(ctx context.Context, e CertEvent) error {
		order = append(order, e.Renewal)
		ids = append(ids, e.Identifier)
		if len(order) == 3 {
			deliver(CertEvent{Kind: EventObtained, Identifier: "late.example.com"}) // arrives mid-drain
		}
		_ = published
		return nil
	})
	if len(order) != 11 || !order[0] {
		t.Fatalf("%d events written: the late one must queue behind the old ones", len(order))
	}
	if ids[len(ids)-1] != "late.example.com" {
		t.Errorf("the late event was written at %v, it must be written last", ids)
	}
	// A slow writer: the whole drain shares EventDeadline, the rest is dropped.
	resetSink(t)
	for i := 0; i < 5; i++ {
		deliver(CertEvent{Kind: EventFailed, Identifier: "a.example.com"})
	}
	start := time.Now()
	SetEventWriter(func(ctx context.Context, e CertEvent) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if el := time.Since(start); el > EventDeadline+500*time.Millisecond {
		t.Errorf("the drain took %v for 5 events: not one shared deadline", el)
	}
	if DroppedEvents() != 5 {
		t.Errorf("dropped %d, want 5", DroppedEvents())
	}
}

// A failed load whose context ends is still restored in the same call (the load calls
// take no context, so skipping the restore saved nothing), and the next apply makes no
// extra Caddy load: a route-table apply never loads (plan 0006 Revision 12, Y2).
func TestRestoreHappensInTheSameCallEvenWithACancelledContext(t *testing.T) {
	f := &fakeLoad{}
	ap, d := committedWith(t, f, "good.example.com")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.failTLS = func(c Config) bool {
		for _, dm := range c.TLS.Domains {
			if dm.Host == "new.example.com" {
				cancel() // the caller gives up while Caddy is loading
				return true
			}
		}
		return false
	}
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = d.Routes
	before := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err == nil {
		t.Fatalf("expected the cancelled call to fail: %+v", res)
	}
	if got := f.count() - before; got != 2 {
		t.Fatalf("%d loads in the cancelled call, want the failed one and the restore", got)
	}
	last := f.loads[len(f.loads)-1]
	for _, dm := range last.TLS.Domains {
		if dm.Host == "new.example.com" {
			t.Fatal("the restore load carries the rejected part")
		}
	}
	n := f.count()
	// The same rejected state again (the control plane resends it on its next deploy):
	// no load, and the failure is still shown.
	res, err = ap.ApplyDesired(context.Background(), bad, false)
	if err != nil || res.Loads != 0 || res.ConfigError == "" || f.count() != n {
		t.Fatalf("the same bad state: %v %+v, %d loads", err, res, f.count()-n)
	}
	for i := 0; i < 2; i++ {
		if _, err := ap.ApplyDesired(context.Background(), d, false); err != nil {
			t.Fatal(err)
		}
	}
	if f.count() != n {
		t.Errorf("%d extra loads on the next applies", f.count()-n)
	}
}
