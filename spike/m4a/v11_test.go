//go:build m4aspike

package m4a

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func selfSigned(t *testing.T, name string, serial int64) *tls.Certificate {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "upload-" + name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), DNSNames: []string{name},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	leaf, _ := x509.ParseCertificate(der)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k, Leaf: leaf}
}

func managerPolicy(s *stack, subjects []string) func(tlsApp m) {
	return func(tlsApp m) {
		a, _ := tlsApp["automation"].(m)
		if a == nil {
			a = m{}
			tlsApp["automation"] = a
		}
		pols, _ := a["policies"].([]m)
		pols = append(pols, m{"subjects": subjects, "get_certificate": []m{{"via": "serverdock"}},
			"issuers": []m{{"module": "acme", "ca": s.dirURL, "trusted_roots_pem_files": []string{s.root}}}})
		a["policies"] = pols
		a["on_demand"] = m{"permission": m{"module": "serverdock_deny"}}
	}
}

func serialOf(c *x509.Certificate, err error) string {
	if err != nil {
		return "ERR " + err.Error()
	}
	return c.Subject.CommonName + "/" + c.SerialNumber.String()
}

// V11: the manager with the global deny, default_sni/fallback_sni, exact names,
// and that a replaced map entry reaches new handshakes without a Load (D12).
func TestV11ManagerWithDeny(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	panel, err := tls.LoadX509KeyPair(s.panel, s.panel)
	if err != nil {
		t.Fatal(err)
	}
	panel.Leaf, _ = x509.ParseCertificate(panel.Certificate[0])
	panelLeaf.Store(&panel)
	up1 := selfSigned(t, "up.example.com", 1001)
	up2 := selfSigned(t, "up.example.com", 1002)
	mp := map[string]*tls.Certificate{"up.example.com": up1}
	certMap.Store(&mp)
	orders0 := s.orders(0)

	loadsBefore := 0
	_ = loadsBefore
	if _, err := s.load(cfgOpts{Storage: filepath.Join(s.dir, "caddy"), Deny: true, ExtraTLS: managerPolicy(s, []string{"up.example.com", "waiting.example.com"})}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)

	check := func(label, sni, want string) {
		got := serialOf(handshake(sni))
		ok := "OK  "
		match := got == want || (want == "ERR" && strings.HasPrefix(got, "ERR"))
		if !match {
			ok = "FAIL"
		}
		t.Logf("%s %-34s sni=%-24q got=%s want=%s", ok, label, sni, got, want)
		if !match {
			t.Errorf("%s: got %s want %s", label, got, want)
		}
	}
	check("uploaded name -> upload", "up.example.com", "upload-up.example.com/1001")
	check("listed name, no upload -> panel leaf", "waiting.example.com", "localhost/1")
	check("unlisted name -> fallback_sni leaf", "other.example.com", "localhost/1")
	check("exact only: subdomain of upload", "sub.up.example.com", "localhost/1")
	check("no SNI -> default_sni leaf", "", "localhost/1")
	check("SNI localhost", "localhost", "localhost/1")
	t.Logf("manager calls=%d, deny (on-demand permission) calls=%d, new Pebble orders=%d", mgrCalls.Load(), denyCalls.Load(), s.orders(0)-orders0)

	// replacement: one pointer swap, no Load
	mp2 := map[string]*tls.Certificate{"up.example.com": up2}
	certMap.Store(&mp2)
	check("after map swap (no load)", "up.example.com", "upload-up.example.com/1002")
	// removal from the map: the listed name falls back to the panel leaf at once
	mp3 := map[string]*tls.Certificate{}
	certMap.Store(&mp3)
	check("after map entry removed (no load)", "up.example.com", "localhost/1")
	// what the plan says is the reason for returning the panel leaf: a nil answer plus the deny fails the handshake
	mgrNil.Store(true)
	check("manager answers nil for a listed name", "waiting.example.com", "ERR")
	mgrNil.Store(false)
	t.Logf("with a nil manager answer: deny calls=%d", denyCalls.Load())
	if s.orders(0)-orders0 != 0 {
		t.Errorf("an ACME order was made for a manager/deny name: %d", s.orders(0)-orders0)
	}
	t.Logf("V11 total Pebble orders for these names: %d (must be 0); deny calls=%d", s.orders(0)-orders0, denyCalls.Load())
}

// V12: both directions of a source switch for one name.
func TestV12SourceSwitch(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	resetEvents()
	panel, _ := tls.LoadX509KeyPair(s.panel, s.panel)
	panel.Leaf, _ = x509.ParseCertificate(panel.Certificate[0])
	panelLeaf.Store(&panel)
	name := "sw.example.com"
	up := selfSigned(t, name, 2001)
	empty := map[string]*tls.Certificate{}
	certMap.Store(&empty)
	storage := filepath.Join(s.dir, "caddy")

	// 1. automatic
	if _, err := s.load(cfgOpts{Names: []string{name}, Storage: storage, Deny: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "managed cert", func() bool { return hasManagedCert(name) })
	t.Logf("1 automatic: %s", serialOf(handshake(name)))

	// 2. automatic -> uploaded (name leaves automate, joins the manager policy; map has the upload)
	mp := map[string]*tls.Certificate{name: up}
	certMap.Store(&mp)
	if _, err := s.load(cfgOpts{Storage: storage, Deny: true, ExtraTLS: managerPolicy(s, []string{name})}); err != nil {
		t.Fatal(err)
	}
	for i, d := range []time.Duration{0, 200 * time.Millisecond, 1 * time.Second, 3 * time.Second} {
		time.Sleep(d)
		t.Logf("2 auto->upload, t+%v (step %d): %s", d, i, serialOf(handshake(name)))
	}
	got := serialOf(handshake(name))
	if got != "upload-sw.example.com/2001" {
		t.Errorf("auto->upload: served %s", got)
	}

	// 3. uploaded -> automatic, map entry dropped first (D12: drop then load)
	certMap.Store(&empty)
	if _, err := s.load(cfgOpts{Names: []string{name}, Storage: storage, Deny: true}); err != nil {
		t.Fatal(err)
	}
	t.Logf("3 upload->auto, right after the load (stored cert from step 1 exists): %s", serialOf(handshake(name)))
	waitFor(t, 15*time.Second, "managed cert again", func() bool { return hasManagedCert(name) })
	t.Logf("3 upload->auto, settled: %s; new Pebble orders since start=%d (storage reuse means 1)", serialOf(handshake(name)), s.orders(0))

	// 4. a name that never had a managed cert: uploaded -> automatic serves the fallback leaf until issued
	name2 := "sw2.example.com"
	up2 := selfSigned(t, name2, 3001)
	mp2 := map[string]*tls.Certificate{name2: up2}
	certMap.Store(&mp2)
	if _, err := s.load(cfgOpts{Storage: storage, Deny: true, ExtraTLS: managerPolicy(s, []string{name2})}); err != nil {
		t.Fatal(err)
	}
	t.Logf("4 uploaded only: %s", serialOf(handshake(name2)))
	// make the issuance slow: DNS servfail, so we can observe the in-between state
	s.servfail(name2)
	certMap.Store(&empty)
	if _, err := s.load(cfgOpts{Names: []string{name2}, Storage: storage, Deny: true}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	t.Logf("4 upload->auto while issuance fails: %s (fallback leaf expected)", serialOf(handshake(name2)))
	s.clearServfail(name2)
}
