//go:build m4aspike

package m4a

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// V6 + V19 (+ part of V7): one good name that is issued, one failing name whose
// every validation fails with a connection problem. Reload N times with
// unrelated additions. Count Pebble validations per load, and watch that the
// good name's certificate is never dropped or re-issued, with concurrent
// handshakes during the loads (-race).
func TestV6V19ReloadsWithAFailingName(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	good, bad := "good.example.com", "bad.example.com"
	s.unreachable(bad)
	storage := filepath.Join(s.dir, "caddy")
	base := cfgOpts{Names: []string{good, bad}, Storage: storage, Events: true}

	type m1 struct {
		step             string
		badVal, invalidN int
		goodVal, issuedN int
		orders           int
	}
	var rows []m1
	measure := func(step string, cfg cfgOpts) {
		from := s.logLen()
		d, err := s.load(cfg)
		if err != nil {
			t.Fatalf("%s: load: %v", step, err)
		}
		time.Sleep(5 * time.Second) // let the first attempt(s) finish; certmagic's retry is 60 s away
		rows = append(rows, m1{step, s.validations(bad, from), s.invalid(from), s.validations(good, from), s.issued(from), s.orders(from)})
		t.Logf("%-34s load=%-8v bad validations=%d  INVALID=%d  orders=%d  good validations=%d  issued=%d", step, d.Round(time.Millisecond),
			rows[len(rows)-1].badVal, rows[len(rows)-1].invalidN, rows[len(rows)-1].orders, rows[len(rows)-1].goodVal, rows[len(rows)-1].issuedN)
	}

	measure("boot load 1 (base)", base)
	waitFor(t, 20*time.Second, "good cert", func() bool { return hasManagedCert(good) })
	// concurrent handshakes against the good name after the first certificate exists
	var stop atomic.Bool
	var wg sync.WaitGroup
	var okN, failN, wrongN atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			c, err := handshake(good)
			switch {
			case err != nil:
				failN.Add(1)
			case c.Subject.CommonName == "localhost":
				wrongN.Add(1) // panel leaf instead of the managed cert
			default:
				okN.Add(1)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	measure("boot load 2 (same config + a route)", base)
	// unrelated additions: another good-looking name, a changed email, a new route
	c3 := base
	c3.Names = []string{good, bad, "extra1.example.com"}
	measure("add unrelated name extra1", c3)
	c4 := c3
	c4.Names = []string{good, bad, "extra1.example.com", "extra2.example.com"}
	measure("add unrelated name extra2", c4)
	c5 := c4
	c5.Issuer = func(iss m) { iss["email"] = "ops@example.com" }
	measure("change ACME email", c5)
	c6 := c5
	c6.Names = []string{good, bad}
	measure("remove extra1+extra2", c6)

	stop.Store(true)
	wg.Wait()
	t.Logf("concurrent handshakes for the good name: ok=%d failed=%d panel-leaf-instead=%d", okN.Load(), failN.Load(), wrongN.Load())
	total := 0
	for _, r := range rows {
		total += r.badVal
	}
	t.Logf("total Pebble validations for the failing name over %d loads: %d", len(rows), total)
	t.Logf("good name total validations=%d, certificates issued overall=%d (extras included)", s.validations(good, 0), s.issued(0))
	evs := 0
	for _, e := range events() {
		if e.Name == "cert_failed" {
			evs++
		}
	}
	t.Logf("cert_failed events=%d over %d loads", evs, len(rows))
}
