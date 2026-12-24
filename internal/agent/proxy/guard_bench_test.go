package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guard"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// The CPU gates of plan 0040: the guard's step of one request of a visitor who passes.
// make guard-bench runs them with a fixed count, below what the limits allow.

func benchPolicy(cidrs, rules int) *edgepolicy.Policy {
	on := &edgepolicy.Phase{Mode: edgepolicy.ModeOn}
	p := &edgepolicy.Policy{Version: 1, VisitorPerMin: 100_000, VisitorBurst: 100_000, AppPerMin: 10_000_000, Probes: on, Bans: on,
		Sensitive: &edgepolicy.Sensitive{Paths: []string{"/login", "/admin"}, Tor: true, Hosting: true, Tools: true}}
	for i := range rules {
		r := edgepolicy.Rule{ID: int64(i + 1), Name: fmt.Sprint(i), Action: edgepolicy.ActionBlock,
			Match: edgepolicy.Match{Paths: []string{fmt.Sprintf("/blocked/%d", i)}}}
		if cidrs > 0 {
			r.Match = edgepolicy.Match{}
			for j := range cidrs / rules {
				r.Match.CIDRs = append(r.Match.CIDRs, fmt.Sprintf("10.%d.%d.0/24", i, j*2))
			}
		}
		p.Rules = append(p.Rules, r)
	}
	return p
}

func benchGuard(b *testing.B, own, all *edgepolicy.Policy, before func(*guard.State)) {
	b.Cleanup(func() { guardMemory.Store(nil) })
	p := &appPolicy{service: 3, own: own, all: all}
	fresh := func() {
		setupGuard(p)
		if before != nil {
			before(guardNow())
		}
	}
	fresh()
	r := httptest.NewRequest("GET", "https://a.example.com/a/page", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131 Safari/537.36")
	r.Header.Set("Accept", "text/html,*/*")
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	v := Visit{Addr: netip.MustParseAddr("93.184.216.34"), Peer: netip.MustParseAddr("93.184.216.34"), Via: ViaDirect}
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for i := 1; b.Loop(); i++ {
		if i%50_000 == 0 { // before a limit runs out
			b.StopTimer()
			fresh()
			b.StartTimer()
		}
		if p.guard(w, r, v) {
			b.Fatal(w.Code)
		}
	}
}

// setupGuard gives p a guard that has counted nothing.
func setupGuard(p *appPolicy) {
	guardMemory.Store(nil)
	p.ownState = compileGuard(3, p.own)
	if p.all != nil {
		p.allState = compileGuard(0, p.all)
	}
	guardNow().SetData(netdata.Fake{netdata.Search: {}, netdata.Country: {}, netdata.Tor: {}, netdata.Hosting: {}})
}

func rulesOnly(p *edgepolicy.Policy) *edgepolicy.Policy {
	return &edgepolicy.Policy{Version: 1, Rules: p.Rules}
}

var benchNow = time.Now()

// fillBans fills the ban table through strikes, half of it for each of two apps.
func fillBans(s *guard.State) {
	on := &edgepolicy.Phase{Mode: edgepolicy.ModeOn}
	for _, service := range []int64{3, 4} {
		set := guard.Compile(&edgepolicy.Policy{Version: 1, Probes: on, Bans: on})
		s.Changed(service, set)
		for i := range 2048 {
			for _, path := range guard.ProbePaths()[:10] {
				s.Before(nil, set, &guard.Request{Service: service, Domain: "a.example.com", Method: "GET", Path: path, RawPath: path,
					Class: guard.Proven, Addr: netip.AddrFrom4([4]byte{94, byte(service), byte(i >> 8), byte(i)}), Now: benchNow})
			}
		}
	}
}

func BenchmarkGuardOn(b *testing.B) { benchGuard(b, benchPolicy(0, 0), nil, nil) }

func BenchmarkGuardTenRules(b *testing.B) { benchGuard(b, benchPolicy(0, 10), nil, nil) }

func BenchmarkGuardFull(b *testing.B) {
	benchGuard(b, benchPolicy(750, 32), rulesOnly(benchPolicy(750, 32)), nil)
}

func BenchmarkGuardFullBanTable(b *testing.B) {
	benchGuard(b, benchPolicy(0, 0), nil, fillBans)
}

// The heap the guard holds after 100,000 different addresses and after their end.
func BenchmarkGuardHeap(b *testing.B) {
	for b.Loop() {
		guardMemory.Store(nil)
		p := benchPolicy(0, 10)
		p.VisitorPerMin, p.VisitorBurst = 600, 100
		s, set := guardNow(), guard.Compile(p)
		s.SetData(netdata.Fake{netdata.Search: {}})
		s.Changed(3, set)
		before := heap()
		for i := range 100_000 {
			q := guard.Request{Service: 3, Domain: "a.example.com", Method: "GET", Path: "/.env", RawPath: "/.env", Class: guard.Proven,
				Addr: netip.AddrFrom4([4]byte{93, byte(i >> 16), byte(i >> 8), byte(i)}), Now: benchNow}
			s.Before(nil, set, &q)
		}
		fillBans(s)
		b.ReportMetric(float64(heap()-before)/1024, "KiB-held")
		s.Changed(3, nil)
		s.Changed(4, nil)
		b.ReportMetric(float64(int64(heap())-int64(before))/1024, "KiB-after-off")
		runtime.KeepAlive(s)
	}
	guardMemory.Store(nil)
}

func heap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// CI runs no benchmark: the allocations of the gates are a test.
func TestTheGuardsAllocations(t *testing.T) {
	t.Cleanup(func() { guardMemory.Store(nil) })
	for name, c := range map[string]struct {
		own, all *edgepolicy.Policy
		most     float64
	}{
		"core": {benchPolicy(0, 0), nil, 1},
		"full": {benchPolicy(750, 32), rulesOnly(benchPolicy(750, 32)), 2},
	} {
		p := &appPolicy{service: 3, own: c.own, all: c.all}
		setupGuard(p)
		r := httptest.NewRequest("GET", "https://a.example.com/a/page", nil)
		r.TLS = &tls.ConnectionState{}
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
		v := Visit{Addr: netip.MustParseAddr("93.184.216.34"), Peer: netip.MustParseAddr("93.184.216.34"), Via: ViaDirect}
		w := httptest.NewRecorder()
		if n := testing.AllocsPerRun(100, func() {
			if p.guard(w, r, v) {
				t.Fatal(name, w.Code)
			}
		}); n > c.most {
			t.Errorf("%s: %v allocations, at most %v", name, n, c.most)
		}
	}
}

// A request ID costs at most 2 allocations over the same request without one.
func TestRequestIDAllocations(t *testing.T) {
	old := hosts.Load()
	t.Cleanup(func() { hosts.Store(old) })
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error { w.WriteHeader(200); return nil })
	allocs := func(guard int64) float64 {
		hosts.Store(newHostTable([]Domain{{Host: "app.example.com", Guard: guard, Upstream: "100.64.0.2:80"}}, "", false))
		if guard != 0 {
			a := NewApplier(Config{DataDir: t.TempDir()})
			if err := a.SetPolicy(guard, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}); err != nil {
				t.Fatal(err)
			}
		}
		r := visit("GET", "https://app.example.com/some/path")
		w := discardResponse{h: http.Header{}}
		return testing.AllocsPerRun(200, func() { _ = serveHost(w, r, next, false) })
	}
	most := 2.0
	if raceDetector {
		most++ // sync.Pool then drops records on purpose, and a new one is allocated
	}
	if base, with := allocs(0), allocs(3); with-base > most {
		t.Errorf("%v allocations over the base path's %v, at most %v", with-base, base, most)
	}
}
