package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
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
	guardMemory.Store(nil)
	b.Cleanup(func() { guardMemory.Store(nil) })
	p := &appPolicy{service: 3, own: own, all: all, ownState: compileGuard(3, own)}
	if all != nil {
		p.allState = compileGuard(0, all)
	}
	guardNow().SetData(netdata.Fake{netdata.Search: {}, netdata.Country: {}, netdata.Tor: {}, netdata.Hosting: {}})
	if before != nil {
		before(guardNow())
	}
	r := httptest.NewRequest("GET", "https://a.example.com/a/page", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131 Safari/537.36")
	r.Header.Set("Accept", "text/html,*/*")
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	v := Visit{Addr: netip.MustParseAddr("93.184.216.34"), Peer: netip.MustParseAddr("93.184.216.34"), Via: ViaDirect}
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		if p.guard(w, r, v) {
			b.Fatal(w.Code)
		}
	}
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
	benchGuard(b, benchPolicy(750, 30), rulesOnly(benchPolicy(750, 30)), nil)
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
