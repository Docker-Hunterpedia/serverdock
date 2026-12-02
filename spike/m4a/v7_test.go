//go:build m4aspike

package m4a

import (
	"crypto/x509"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
)

// V7: caddytls.AllMatchingCertificates per request: cost, and concurrent reads
// while Load runs (run with -race). Reads also verify the first match against the
// system pool the way D6's trusted() does.
func TestV7AllMatchingCertificatesRace(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	names := []string{"r1.example.com", "r2.example.com", "r3.example.com"}
	storage := filepath.Join(s.dir, "caddy")
	if _, err := s.load(cfgOpts{Names: names, Storage: storage}); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		n := n
		waitFor(t, 20*time.Second, n, func() bool { return hasManagedCert(n) })
	}
	var stop atomic.Bool
	var reads, matches atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			pool, _ := x509.SystemCertPool()
			for !stop.Load() {
				for _, n := range append(names, "nothing.example.com") {
					cs := caddytls.AllMatchingCertificates(n)
					reads.Add(1)
					for _, c := range cs {
						if c.Leaf != nil {
							matches.Add(1)
							// trusted()-style check (will fail: Pebble root is not a system root; cost only)
							_, _ = c.Leaf.Verify(x509.VerifyOptions{DNSName: n, Roots: pool, CurrentTime: time.Now()})
							_ = c.Hash()
						}
					}
				}
			}
		}(g)
	}
	loads := 0
	for i := 0; i < 40; i++ {
		ns := names
		if i%2 == 1 {
			ns = names[:2]
		}
		c := cfgOpts{Names: ns, Storage: storage}
		if i%3 == 0 {
			c.Issuer = func(iss m) { iss["email"] = "a@example.com" }
		}
		if _, err := s.load(c); err != nil {
			t.Fatal(err)
		}
		loads++
		time.Sleep(30 * time.Millisecond)
	}
	stop.Store(true)
	wg.Wait()
	t.Logf("V7: %d concurrent AllMatchingCertificates reads (%d matches) across %d Loads, 8 readers: no race reported", reads.Load(), matches.Load(), loads)

	// cost
	n := names[0]
	r := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = caddytls.AllMatchingCertificates(n)
		}
	})
	t.Logf("V7 cost, cache with panel + 3 managed: %d ns/op, %d B/op, %d allocs/op", r.NsPerOp(), r.AllocedBytesPerOp(), r.AllocsPerOp())
	rm := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = caddytls.AllMatchingCertificates("nothing.example.com")
		}
	})
	t.Logf("V7 cost, no match: %d ns/op, %d B/op, %d allocs/op", rm.NsPerOp(), rm.AllocedBytesPerOp(), rm.AllocsPerOp())
	cs := caddytls.AllMatchingCertificates(n)
	if len(cs) == 0 {
		t.Fatal("no cert")
	}
	pool, _ := x509.SystemCertPool()
	rv := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = cs[0].Leaf.Verify(x509.VerifyOptions{DNSName: n, Roots: pool, CurrentTime: time.Now()})
		}
	})
	t.Logf("V7 cost of one x509 Verify (uncached; D6 caches by SHA-256+name): %d ns/op", rv.NsPerOp())
	_ = caddy.Version
}
