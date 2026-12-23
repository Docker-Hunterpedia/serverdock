package proxy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Applier logic over a fake load (plan 0006 D3): what loads and what only swaps.

func domainDesired(up string, hosts ...string) Desired {
	var ds []Domain
	for _, h := range hosts {
		ds = append(ds, Domain{Host: h, Upstream: up})
	}
	return Desired{TLS: TLSPart{Domains: ds}}
}

func (f *fakeLoad) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.loads) }

func started(t *testing.T, f *fakeLoad, base TLSPart) *Applier {
	t.Helper()
	ap := fakeApplier(f)
	ap.base.TLS = base
	ap.desired = Desired{TLS: base}
	if err := ap.Start(); err != nil {
		t.Fatal(err)
	}
	return ap
}

func hostAnswer(host string) string {
	t := hosts.Load()
	if t == nil {
		return "no table"
	}
	e, ok := t.apps[host]
	switch {
	case !ok:
		return "unknown"
	case e.upstream != "":
		return "up " + e.upstream
	}
	return string(e.body)
}

func TestDeploySwitchUpdatesPortAndDomainsWithoutALoad(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.200.0.2:80", "a.example.com", "b.example.com")
	d.Routes = []AppRoute{up(9000, "10.200.0.2:81")}
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	n := f.count()
	// A deploy switch: same ports, same domains, new upstreams and pages.
	d = domainDesired("10.200.0.9:80", "a.example.com", "b.example.com")
	d.TLS.Domains[1] = Domain{Host: "b.example.com", Static: Maintenance()}
	d.Routes = []AppRoute{up(9000, "10.200.0.9:81")}
	res, err := ap.ApplyDesired(ctx, d, false)
	if err != nil || res.Loads != 0 || f.count() != n {
		t.Fatalf("a deploy switch loaded: %v %+v %d", err, res, f.count()-n)
	}
	if hostAnswer("a.example.com") != "up 10.200.0.9:80" || hostAnswer("b.example.com") != BodyMaintenance || tableOf(9000) != "up 10.200.0.9:81" {
		t.Errorf("tables: %s %s %s", hostAnswer("a.example.com"), hostAnswer("b.example.com"), tableOf(9000))
	}
	// The keep-IP switch is a table swap too.
	d.KeepIP = true
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 0 || !hosts.Load().keepIP {
		t.Fatalf("keep-IP: %v %+v", err, res)
	}
}

func TestAddDomainIsOneLoad(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	n := f.count()
	res, err := ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com"), false)
	if err != nil || res.Loads != 1 || f.count() != n+1 || res.ConfigError != "" {
		t.Fatalf("%v %+v %d", err, res, f.count()-n)
	}
	res, err = ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com", "b.example.com"), false)
	if err != nil || res.Loads != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	// Removing one, pausing one, switching to test: one load each.
	d := domainDesired("10.0.0.2:80", "a.example.com", "b.example.com")
	d.TLS.Domains[1].Paused = true
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 1 {
		t.Fatalf("pause: %v %+v", err, res)
	}
	// The paused flag is applied, so the same state again loads nothing.
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 0 {
		t.Fatalf("again: %v %+v", err, res)
	}
}

func TestGeneratorRejectedDomainCostsNoLoad(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	n := f.count()
	for _, bad := range []string{"10.0.0.1", "{env.X}.example.com", "a b.example.com", "a.*.example.com", "*.com", "localhost", ""} {
		d := domainDesired("10.0.0.2:80", "ok.example.com", bad)
		if _, err := ap.ApplyDesired(ctx, d, false); !errors.Is(err, ErrBadDesired) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if f.count() != n {
		t.Errorf("%d loads for refused lists", f.count()-n)
	}
	// Too many domains and a panel domain that is also an app domain.
	var many []string
	for i := 0; i < MaxDomains+1; i++ {
		many = append(many, "d"+strings.Repeat("x", 3)+string(rune('a'+i%26))+string(rune('a'+i/26%26))+".example.com")
	}
	if _, err := ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", many...), false); !errors.Is(err, ErrBadDesired) {
		t.Errorf("%v", err)
	}
	d := domainDesired("10.0.0.2:80", "a.example.com")
	d.TLS.PanelDomain = "a.example.com"
	if _, err := ap.ApplyDesired(ctx, d, false); !errors.Is(err, ErrBadDesired) || f.count() != n {
		t.Errorf("%v", err)
	}
}

// D3 fallback: a domain-part load that fails is retried once with the last
// committed part, the failure is shown, and a deploy never retries it.
func TestFailedConfigLoadDoesNotBlockDeploySwitch(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	good := domainDesired("10.0.0.2:80", "good.example.com")
	good.Routes = []AppRoute{up(9000, "10.0.0.2:81")}
	if _, err := ap.ApplyDesired(ctx, good, false); err != nil {
		t.Fatal(err)
	}
	// An admin change whose load fails.
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 2 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.Routes = good.Routes
	n := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.ConfigError == "" || res.Loads != 2 || f.count() != n+2 {
		t.Fatalf("%v %+v", err, res)
	}
	if !strings.Contains(res.ConfigError, "Caddy refused") || strings.Contains(res.ConfigError, "boom") {
		t.Errorf("config error %q is not a fixed sentence", res.ConfigError)
	}
	// A deploy switch with the failed part still desired: no load, the table swaps,
	// the error stays.
	n = f.count()
	deploy := domainDesired("10.0.0.7:80", "good.example.com", "new.example.com")
	deploy.Routes = []AppRoute{up(9000, "10.0.0.7:81")}
	res, err = ap.ApplyDesired(ctx, deploy, false)
	if err != nil || res.Loads != 0 || f.count() != n || res.ConfigError == "" {
		t.Fatalf("deploy: %v %+v %d", err, res, f.count()-n)
	}
	if hostAnswer("good.example.com") != "up 10.0.0.7:80" || tableOf(9000) != "up 10.0.0.7:81" {
		t.Errorf("the deploy switch did not land: %s %s", hostAnswer("good.example.com"), tableOf(9000))
	}
}

func TestFailedConfigHashIsNotRetriedOnDeploy(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) > 0 }
	d := domainDesired("10.0.0.2:80", "a.example.com")
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	n := f.count()
	for i := 0; i < 5; i++ { // five deploys
		d = domainDesired("10.0.0."+string(rune('3'+i))+":80", "a.example.com")
		if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 0 {
			t.Fatalf("deploy %d: %v %+v", i, err, res)
		}
	}
	if f.count() != n {
		t.Fatalf("%d loads on deploys", f.count()-n)
	}
	// The retry path tries it again (the admin pressed "Try again").
	if res, err := ap.ApplyDesired(ctx, d, true); err != nil || res.Loads == 0 || res.ConfigError == "" {
		t.Fatalf("retry: %v %+v", err, res)
	}
	// A changed part is a new hash: it is tried and, now fixed, it loads.
	f.failTLS = nil
	d = domainDesired("10.0.0.2:80", "a.example.com", "b.example.com")
	if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.ConfigError != "" || res.Loads != 1 {
		t.Fatalf("fixed: %v %+v", err, res)
	}
}

func TestPortChangeAfterFailedDomainLoadStillApplies(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	good := domainDesired("10.0.0.2:80", "good.example.com")
	_, _ = ap.ApplyDesired(ctx, good, false)
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 2 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "bad.example.com")
	if res, err := ap.ApplyDesired(ctx, bad, false); err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	// A new public port while the domain change keeps failing: the port loads, with
	// the last committed domain part, and costs one load (the failed hash is skipped).
	bad.Routes = []AppRoute{up(9100, "10.0.0.5:80")}
	n := f.count()
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.Loads != 1 || f.count() != n+1 || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	last := f.loads[len(f.loads)-1]
	if len(last.TLS.Domains) != 1 || last.TLS.Domains[0].Host != "good.example.com" || len(last.Apps) != 1 {
		t.Errorf("the port load carried %+v", last.TLS)
	}
	if !reflect.DeepEqual(ap.Applied(), []int{9100}) {
		t.Errorf("applied %v", ap.Applied())
	}
}

// D4: a base config that fails falls back to the panel alone; the first route apply
// then loads the public ports without the domain part while it keeps failing.
func TestBaseConfigFailureFallsBackToPanelOnly(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{failTLS: func(c Config) bool { return len(c.TLS.Domains) > 0 }}
	ap := fakeApplier(f)
	ap.base.TLS = domainDesired("", "a.example.com").TLS
	ap.desired = Desired{TLS: ap.base.TLS}
	if err := ap.Start(); err != nil {
		t.Fatalf("a failing domain part must not stop the panel: %v", err)
	}
	if f.count() != 2 || len(f.loads[1].TLS.Domains) != 0 || ap.BootError() == nil {
		t.Fatalf("%d loads, boot error %v", f.count(), ap.BootError())
	}
	// The host table follows the committed (panel-only) part: no route B exists, so no
	// domain is answered by the table until a part with domains loads.
	if hostAnswer("a.example.com") != "no table" {
		t.Errorf("a.example.com answers %q", hostAnswer("a.example.com"))
	}
	d := domainDesired("10.0.0.2:80", "a.example.com")
	d.Routes = []AppRoute{up(9000, "10.0.0.2:81")}
	res, err := ap.ApplyDesired(ctx, d, false)
	if err != nil || res.ConfigError == "" || !reflect.DeepEqual(ap.Applied(), []int{9000}) {
		t.Fatalf("%v %+v %v", err, res, ap.Applied())
	}
	// The base itself still failing is not tried again: one load for the ports.
	if res.Loads != 1 {
		t.Errorf("%d loads for the first route apply", res.Loads)
	}
	if hostAnswer("a.example.com") != "no table" {
		t.Errorf("the host table names a domain the running config does not serve: %s", hostAnswer("a.example.com"))
	}
}

// The control plane keeps sending the part with the CA root file that is missing (the
// file never comes back): public ports still load, the part is not tried on every
// deploy, and the failure is shown.
func TestBadACMESettingsAtBootStillServePublicPorts(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{failTLS: func(c Config) bool { return c.TLS.ACME.CARootFile != "" }}
	ap := fakeApplier(f)
	ap.base.TLS = TLSPart{ACME: ACME{CARootFile: "/gone/ca.pem"}}
	ap.desired = Desired{TLS: ap.base.TLS}
	if err := ap.Start(); err != nil || ap.BootError() == nil {
		t.Fatalf("%v %v", err, ap.BootError())
	}
	d := Desired{TLS: ap.base.TLS, Routes: routes(9000, 9001)}
	res, err := ap.ApplyDesired(ctx, d, false)
	if err != nil || !reflect.DeepEqual(ap.Applied(), []int{9000, 9001}) || res.ConfigError == "" || res.Loads != 1 {
		t.Fatalf("%v %+v %v", err, res, ap.Applied())
	}
	// Deploys and a changed upstream with the same root still missing: no load.
	n := f.count()
	for i := 0; i < 3; i++ {
		d.Routes = []AppRoute{up(9000, "10.0.0.2:8"+string(rune('0'+i))), up(9001, "10.0.0.3:80")}
		if res, err := ap.ApplyDesired(ctx, d, false); err != nil || res.Loads != 0 || res.ConfigError == "" {
			t.Fatalf("deploy %d: %v %+v", i, err, res)
		}
	}
	if f.count() != n {
		t.Errorf("%d loads for deploys", f.count()-n)
	}
}

// A CA root file that disappears after the part loaded must not touch deploys: the
// table-only path never reads the file system (review fix 1).
func TestDeploySwitchLandsWithTheCARootFileMissing(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "ca.pem")
	_ = os.WriteFile(root, []byte("x"), 0o600)
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.0.0.2:80", "good.example.com")
	d.TLS.ACME.CARootFile = root
	d.Routes = []AppRoute{up(9000, "10.0.0.2:81")}
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(root)
	n := f.count()
	d2 := domainDesired("10.0.0.9:80", "good.example.com")
	d2.TLS.ACME.CARootFile = root
	d2.Routes = []AppRoute{up(9000, "10.0.0.9:81")}
	res, err := ap.ApplyDesired(ctx, d2, false)
	if err != nil || res.Loads != 0 || res.ConfigError != "" || f.count() != n {
		t.Fatalf("%v %+v %d loads", err, res, f.count()-n)
	}
	if tableOf(9000) != "up 10.0.0.9:81" || hostAnswer("good.example.com") != "up 10.0.0.9:80" {
		t.Errorf("the deploy did not land: %s %s", tableOf(9000), hostAnswer("good.example.com"))
	}
	// A real change with the file missing is a failed attempt with no Caddy call: the
	// committed part keeps serving, the sentence says why, and the next deploy is quiet.
	d3 := domainDesired("10.0.0.9:80", "good.example.com", "more.example.com")
	d3.TLS.ACME.CARootFile = root
	d3.Routes = d2.Routes
	res, err = ap.ApplyDesired(ctx, d3, false)
	if err != nil || res.ConfigError != "the CA root file could not be read" || res.Loads != 0 || f.count() != n {
		t.Fatalf("%v %+v %d loads", err, res, f.count()-n)
	}
	if res, err := ap.ApplyDesired(ctx, d3, false); err != nil || res.Loads != 0 || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
}

// A new part whose load fails with the committed part's root also unreadable: the
// error is honest, the tables follow, and the same key never loads again.
func TestPortChangeWithTheCommittedRootMissingIsNotRetriedOnEveryDeploy(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "ca.pem")
	_ = os.WriteFile(root, []byte("x"), 0o600)
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	d := domainDesired("10.0.0.2:80", "good.example.com")
	d.TLS.ACME.CARootFile = root
	if _, err := ap.ApplyDesired(ctx, d, false); err != nil {
		t.Fatal(err)
	}
	// Make the load of the committed part refuse (what BuildConfig does with a missing
	// root), then ask for a new port.
	ap.load = func(c Config) error {
		f.mu.Lock()
		f.loads = append(f.loads, c)
		f.mu.Unlock()
		return &notLoadedError{errCARoot}
	}
	d.Routes = []AppRoute{up(9100, "10.0.0.2:81")}
	n := f.count()
	if _, err := ap.ApplyDesired(ctx, d, false); err == nil {
		t.Fatal("a port change that cannot load must say so")
	}
	after := f.count()
	for i := 0; i < 3; i++ {
		d.Routes = []AppRoute{up(9100, "10.0.0.7:8"+string(rune('0'+i)))}
		res, err := ap.ApplyDesired(ctx, d, false)
		if err != nil || res.Loads != 0 || res.ConfigError == "" {
			t.Fatalf("deploy %d: %v %+v", i, err, res)
		}
	}
	if f.count() != after {
		t.Errorf("%d loads on deploys after the failure (%d before it)", f.count()-after, after-n)
	}
}

func TestFailedDomainChangeKeepsWorkingDomainsServingInTheLogic(t *testing.T) {
	// The real-Caddy version (a CA-root file removed after the precheck) is in
	// realcaddy_test.go; this checks the fallback loads the committed part.
	ctx := context.Background()
	dir := t.TempDir()
	root := filepath.Join(dir, "ca.pem")
	_ = os.WriteFile(root, []byte("x"), 0o600)
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	good := domainDesired("10.0.0.2:80", "good.example.com")
	good.TLS.ACME.CARootFile = root
	if _, err := ap.ApplyDesired(ctx, good, false); err != nil {
		t.Fatal(err)
	}
	f.failTLS = func(c Config) bool { return len(c.TLS.Domains) == 2 }
	bad := domainDesired("10.0.0.2:80", "good.example.com", "new.example.com")
	bad.TLS.ACME.CARootFile = root
	res, err := ap.ApplyDesired(ctx, bad, false)
	if err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	// The failed load and the restore load (Caddy leaves certmagic bound to the failed
	// config): the running config already is the committed part, so the fallback itself
	// has nothing to load.
	if res.Loads != 2 || len(ap.committed.Domains) != 1 || ap.committed.ACME.CARootFile != root {
		t.Errorf("%+v committed %+v", res, ap.committed)
	}
}

func TestApplyWithoutDomainsKeepsTheDesiredDomainPart(t *testing.T) {
	ctx := context.Background()
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	_, _ = ap.ApplyDesired(ctx, domainDesired("10.0.0.2:80", "a.example.com"), false)
	n := f.count()
	if _, err := ap.Apply(ctx, routes(9000), false); err != nil {
		t.Fatal(err)
	}
	if f.count() != n+1 || len(f.loads[n].TLS.Domains) != 1 {
		t.Errorf("Apply dropped the domain part: %+v", f.loads[n].TLS)
	}
}
