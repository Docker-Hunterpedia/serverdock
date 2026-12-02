//go:build m4aspike

package m4a

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

func dump() (int, string) {
	var b bytes.Buffer
	pprof.Lookup("goroutine").WriteTo(&b, 1)
	return runtime.NumGoroutine(), b.String()
}

// TestV10Goroutines: goroutines with 0/1/2 managed and 0/1/2 failing names, and
// with the internal issuer (pki). Dumps go to testdata/ (grouped, debug=1).
func TestV10Goroutines(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	os.MkdirAll("testdata", 0o755)
	managed := []string{"m1.example.com", "m2.example.com"}
	failing := []string{"f1.example.com", "f2.example.com"}
	for _, f := range failing {
		s.unreachable(f)
	}
	type sc struct{ m, f int }
	var base int
	for i, c := range []sc{{0, 0}, {1, 0}, {2, 0}, {0, 1}, {0, 2}, {1, 1}, {2, 2}} {
		caddy.Stop()
		time.Sleep(1500 * time.Millisecond)
		names := append(append([]string{}, managed[:c.m]...), failing[:c.f]...)
		if _, err := s.load(cfgOpts{Names: names, Storage: filepath.Join(s.dir, fmt.Sprintf("caddy%d", i)), Events: true}); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < c.m; j++ {
			n := managed[j]
			waitFor(t, 20*time.Second, "cert "+n, func() bool { return hasManagedCert(n) })
		}
		time.Sleep(6 * time.Second) // failing names: first attempt done, waiting 60 s for the retry
		n, d := dump()
		file := filepath.Join("testdata", fmt.Sprintf("goroutines-%dmanaged-%dfailing.txt", c.m, c.f))
		os.WriteFile(file, []byte(d), 0o644)
		cm := 0
		for _, g := range strings.Split(d, "\n\n") {
			if strings.Contains(g, "certmagic") || strings.Contains(g, "caddytls") || strings.Contains(g, "acmez") || strings.Contains(g, "caddypki") {
				cm++
			}
		}
		if i == 0 {
			base = n
		}
		t.Logf("managed=%d failing=%d: goroutines=%d (delta vs 0/0 = %+d); stack groups mentioning certmagic/caddytls/acmez/pki=%d", c.m, c.f, n, n-base, cm)
	}
	// internal issuer: pki app and its timer
	caddy.Stop()
	time.Sleep(1500 * time.Millisecond)
	// install_trust:false is required: by default the pki app tries to install its root
	// into the host trust store with sudo.
	internalCfg := spliceApp(t, s.config(cfgOpts{Names: []string{"int.example.com"}, Storage: filepath.Join(s.dir, "caddy-int"), Issuer: func(iss m) {
		for k := range iss {
			delete(iss, k)
		}
		iss["module"] = "internal"
	}}), "pki", m{"certificate_authorities": m{"local": m{"install_trust": false}}})
	err := caddy.Load(internalCfg, true)
	if err != nil {
		t.Logf("internal issuer load error (recorded): %v", err)
	} else {
		time.Sleep(4 * time.Second)
		n, d := dump()
		os.WriteFile(filepath.Join("testdata", "goroutines-internal-issuer.txt"), []byte(d), 0o644)
		t.Logf("internal issuer (1 name): goroutines=%d (delta vs 0/0 = %+d); pki mentions=%d", n, n-base, strings.Count(d, "caddypki"))
	}
	caddy.Stop()
	time.Sleep(2 * time.Second)
	n, _ := dump()
	t.Logf("after caddy.Stop: goroutines=%d (delta vs first 0/0 load = %+d)", n, n-base)
}
