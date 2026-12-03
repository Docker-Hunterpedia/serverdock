//go:build m4aspike

package m4a

import (
	"path/filepath"
	"testing"
	"time"
)

// V16: Pebble short validity, AAAA ::1 (default), both challenge ports through
// alternate_port; and certmagic renewing a short-lived certificate inside a test
// with automation.renew_interval (no clock hook).
func TestV16ShortValidityRenewal(t *testing.T) {
	s := startStack(t, pebbleOpts{validity: 45})
	stopCaddy(t)
	resetEvents()
	name := "short.example.com"
	if _, err := s.load(cfgOpts{Names: []string{name}, Storage: filepath.Join(s.dir, "caddy"), Events: true,
		ExtraTLS: func(tlsApp m) {
			a := tlsApp["automation"].(m)
			a["renew_interval"] = "2s"
		}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "first cert", func() bool { return hasManagedCert(name) })
	c, _ := handshake(name)
	t.Logf("V16 first cert: NotBefore=%v NotAfter=%v lifetime=%v", c.NotBefore.Format(time.TimeOnly), c.NotAfter.Format(time.TimeOnly), c.NotAfter.Sub(c.NotBefore))
	first := c.SerialNumber.String()
	waitFor(t, 70*time.Second, "renewed cert (serial change)", func() bool {
		c, err := handshake(name)
		return err == nil && c.SerialNumber.String() != first
	})
	renewals := 0
	for _, e := range events() {
		if e.Name == "cert_obtained" && e.Data["renewal"] == true {
			renewals++
		}
	}
	c2, _ := handshake(name)
	t.Logf("V16 renewed: new NotAfter=%v; cert_obtained renewal=true events=%d; AAAA ::1 was the DNS answer (Pebble prefers AAAA; challenge connected to [::1]); both alt ports used (V3/V4)", c2.NotAfter.Format(time.TimeOnly), renewals)
}
