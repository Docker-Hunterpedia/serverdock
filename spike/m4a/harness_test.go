//go:build m4aspike

// Package m4a is the throwaway step 1 spike of plan 0006 (M4a): it checks the
// facts V1 to V20 about Caddy v2.11.9, certmagic v0.25.6 and Pebble v2.10.1.
// It builds no product feature and is excluded from normal builds by the
// m4aspike tag:
//
//	PEBBLE_BIN=... CHALLTESTSRV_BIN=... go test -tags m4aspike -race ./spike/m4a -run TestV2 -v
package m4a

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/caddyevents"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
	_ "github.com/caddyserver/caddy/v2/modules/caddypki"
	_ "github.com/caddyserver/caddy/v2/modules/caddytls"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"
)

// Ports (all loopback-test only).
const (
	pebbleAPI  = 24000
	pebbleMgmt = 24001
	dnsPort    = 28053
	chalMgmt   = 28055
	httpPort   = 28080 // Caddy's plain-HTTP server; Pebble's httpPort
	httpsPort  = 28443 // Caddy's HTTPS server; Pebble's tlsPort
)

type m = map[string]any

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
func (s *syncBuf) count(sub string) int        { return strings.Count(s.String(), sub) }

// stack is Pebble plus pebble-challtestsrv.
type stack struct {
	t      *testing.T
	dir    string
	log    *syncBuf
	root   string // pebble minica root
	panel  string // panel leaf file (cert+key)
	dirURL string
}

type pebbleOpts struct {
	validity   int // seconds; 0 = default 90 days
	httpPort   int
	tlsPort    int
	retryAfter int
}

func need(t *testing.T, env string) string {
	v := os.Getenv(env)
	if v == "" {
		t.Skipf("%s not set", env)
	}
	return v
}

func waitPort(t *testing.T, addr string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("port %s never opened", addr)
}

func startStack(t *testing.T, o pebbleOpts) *stack {
	t.Helper()
	pebbleBin := need(t, "PEBBLE_BIN")
	chalBin := need(t, "CHALLTESTSRV_BIN")
	certs := need(t, "PEBBLE_CERTS") // dir with cert.pem key.pem pebble.minica.pem
	dir := t.TempDir()
	if o.httpPort == 0 {
		o.httpPort = httpPort
	}
	if o.tlsPort == 0 {
		o.tlsPort = httpsPort
	}
	if o.retryAfter == 0 {
		o.retryAfter = 1
	}
	validity := 7776000
	if o.validity > 0 {
		validity = o.validity
	}
	cfg := m{"pebble": m{
		"listenAddress":                  fmt.Sprintf("127.0.0.1:%d", pebbleAPI),
		"managementListenAddress":        fmt.Sprintf("127.0.0.1:%d", pebbleMgmt),
		"certificate":                    filepath.Join(certs, "cert.pem"),
		"privateKey":                     filepath.Join(certs, "key.pem"),
		"httpPort":                       o.httpPort,
		"tlsPort":                        o.tlsPort,
		"ocspResponderURL":               "",
		"externalAccountBindingRequired": false,
		"retryAfter":                     m{"authz": o.retryAfter, "order": o.retryAfter},
		"keyAlgorithm":                   "ecdsa",
		"profiles":                       m{"default": m{"description": "d", "validityPeriod": validity}},
	}}
	b, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(dir, "pebble.json")
	os.WriteFile(cfgPath, b, 0o600)

	s := &stack{t: t, dir: dir, log: &syncBuf{}, root: filepath.Join(certs, "pebble.minica.pem"),
		dirURL: fmt.Sprintf("https://localhost:%d/dir", pebbleAPI)}

	chal := exec.Command(chalBin, "-http01", "", "-https01", "", "-tlsalpn01", "", "-doh", "",
		"-dnsserver", fmt.Sprintf("127.0.0.1:%d", dnsPort), "-management", fmt.Sprintf("127.0.0.1:%d", chalMgmt))
	chal.Stdout, chal.Stderr = io.Discard, io.Discard
	if err := chal.Start(); err != nil {
		t.Fatal(err)
	}
	peb := exec.Command(pebbleBin, "-config", cfgPath, "-dnsserver", fmt.Sprintf("127.0.0.1:%d", dnsPort))
	peb.Env = append(os.Environ(), "PEBBLE_VA_NOSLEEP=1", "PEBBLE_WFE_NONCEREJECT=0", "PEBBLE_AUTHZREUSE=0")
	peb.Stdout, peb.Stderr = s.log, s.log
	if err := peb.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		peb.Process.Kill()
		chal.Process.Kill()
		peb.Wait()
		chal.Wait()
	})
	waitPort(t, fmt.Sprintf("127.0.0.1:%d", pebbleAPI))
	waitPort(t, fmt.Sprintf("127.0.0.1:%d", chalMgmt))
	s.panel = writePanelLeaf(t, dir)
	return s
}

func (s *stack) mgmt(path string, body m) {
	s.t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/%s", chalMgmt, path), "application/json", bytes.NewReader(b))
	if err != nil {
		s.t.Fatal(err)
	}
	resp.Body.Close()
}

func (s *stack) servfail(host string)      { s.mgmt("set-servfail", m{"host": host}) }
func (s *stack) clearServfail(host string) { s.mgmt("clear-servfail", m{"host": host}) }

// writePanelLeaf writes a self-signed cert+key (PEM, one file) valid for localhost.
func writePanelLeaf(t *testing.T, dir string) string {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	kb, _ := x509.MarshalECPrivateKey(k)
	var out []byte
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	out = append(out, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})...)
	p := filepath.Join(dir, "panel.pem")
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// cfgOpts shapes the spike's Caddy config.
type cfgOpts struct {
	Names      []string // automate list (production policy)
	Storage    string
	TLSALPNOff bool
	HTTPOff    bool
	ExtraTLS   func(tlsApp m)
	ExtraHTTP  func(servers m)
	Events     bool
	LogLevel   string
	NoAutomate bool
	Issuer     func(iss m)
	Deny       bool // global on_demand.permission = serverdock_deny
}

func (s *stack) config(o cfgOpts) []byte {
	iss := m{"module": "acme", "ca": s.dirURL, "trusted_roots_pem_files": []string{s.root},
		"challenges": m{
			"http":     m{"alternate_port": httpPort, "disabled": o.HTTPOff},
			"tls-alpn": m{"alternate_port": httpsPort, "disabled": o.TLSALPNOff},
		}}
	if o.Issuer != nil {
		o.Issuer(iss)
	}
	tlsApp := m{
		"certificates":          m{"load_files": []m{{"certificate": s.panel, "key": s.panel, "format": "pem"}}},
		"disable_ocsp_stapling": true,
		"disable_storage_clean": true,
	}
	if len(o.Names) > 0 && !o.NoAutomate {
		tlsApp["certificates"].(m)["automate"] = o.Names
		tlsApp["automation"] = m{"policies": []m{{"subjects": o.Names, "issuers": []m{iss}}}}
	}
	if o.Deny {
		a, _ := tlsApp["automation"].(m)
		if a == nil {
			a = m{}
			tlsApp["automation"] = a
		}
		a["on_demand"] = m{"permission": m{"module": "serverdock_deny"}}
	}
	if o.ExtraTLS != nil {
		o.ExtraTLS(tlsApp)
	}
	lvl := o.LogLevel
	if lvl == "" {
		lvl = "WARN"
	}
	servers := m{
		"http": m{"listen": []string{fmt.Sprintf(":%d", httpPort)}, "automatic_https": m{"disable": true},
			"routes": []m{{"handle": []m{{"handler": "static_response", "body": "http"}}}}},
		"https": m{"listen": []string{fmt.Sprintf(":%d", httpsPort)}, "automatic_https": m{"disable": true},
			"protocols":               []string{"h1", "h2"},
			"tls_connection_policies": []m{{"protocol_min": "tls1.2", "default_sni": "localhost", "fallback_sni": "localhost"}},
			"routes":                  []m{{"handle": []m{{"handler": "static_response", "body": "https"}}}}},
	}
	if o.ExtraHTTP != nil {
		o.ExtraHTTP(servers)
	}
	apps := m{"http": m{"grace_period": "2s", "servers": servers}, "tls": tlsApp}
	if o.Events {
		apps["events"] = m{"subscriptions": []m{{"events": []string{"cert_obtained", "cert_failed"}, "handlers": []m{{"handler": "serverdock_certs"}}}}}
	}
	cfg := m{
		"admin":   m{"disabled": true, "config": m{"persist": false}},
		"storage": m{"module": "file_system", "root": o.Storage},
		"logging": m{"logs": m{"default": m{"level": lvl}}},
		"apps":    apps,
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	return b
}

func (s *stack) load(o cfgOpts) (time.Duration, error) {
	start := time.Now()
	err := caddy.Load(s.config(o), true)
	return time.Since(start), err
}

// handshake does a TLS handshake against the HTTPS server with sni and returns the leaf.
func handshake(sni string, protos ...string) (*x509.Certificate, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", fmt.Sprintf("127.0.0.1:%d", httpsPort),
		&tls.Config{ServerName: sni, InsecureSkipVerify: true, NextProtos: protos})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0], nil
}

func waitFor(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func hasManagedCert(sni string) bool {
	c, err := handshake(sni)
	return err == nil && c.Issuer.CommonName != "localhost" && len(c.DNSNames) > 0 && c.DNSNames[0] == sni
}

func stopCaddy(t *testing.T) {
	t.Cleanup(func() { caddy.Stop(); time.Sleep(500 * time.Millisecond) })
}

// unreachable makes host resolve (AAAA first, as Pebble prefers) to an address
// nothing listens on, so every validation fails with a connection problem
// (a retryable one for acmez, so it switches challenge type).
func (s *stack) unreachable(host string) {
	s.mgmt("add-aaaa", m{"host": host, "addresses": []string{"::2"}})
	s.mgmt("add-a", m{"host": host, "addresses": []string{"127.0.0.2"}})
}

// validations is how many validations Pebble started for the name in the log
// from offset on; failed is how many authorizations ended INVALID.
func (s *stack) validations(name string, from int) int {
	return strings.Count(s.log.String()[from:], fmt.Sprintf("Value:%q", name))
}
func (s *stack) logLen() int          { return len(s.log.String()) }
func (s *stack) invalid(from int) int { return strings.Count(s.log.String()[from:], "set INVALID") }
func (s *stack) issued(from int) int {
	return strings.Count(s.log.String()[from:], "Issued certificate serial")
}
func (s *stack) orders(from int) int { return strings.Count(s.log.String()[from:], "Added order") }

// spliceApp adds (or replaces) a top-level app in a generated config.
func spliceApp(t *testing.T, cfg []byte, name string, app m) []byte {
	t.Helper()
	var c m
	if err := json.Unmarshal(cfg, &c); err != nil {
		t.Fatal(err)
	}
	c["apps"].(map[string]any)[name] = app
	b, _ := json.Marshal(c)
	return b
}
