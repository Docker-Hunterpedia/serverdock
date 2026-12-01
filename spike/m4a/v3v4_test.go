//go:build m4aspike

package m4a

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// V4: TLS-ALPN-01 only (HTTP-01 disabled), through the https server with our
// connection policy (tls1.2 min, default_sni/fallback_sni = localhost, h1+h2).
func TestV4TLSALPN(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	name := "alpn.example.com"
	if _, err := s.load(cfgOpts{Names: []string{name}, Storage: filepath.Join(s.dir, "caddy"), HTTPOff: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "cert via TLS-ALPN-01", func() bool { return hasManagedCert(name) })
	t.Logf("V4: certificate obtained with HTTP-01 disabled; pebble HTTP-01 fetches=%d (must be 0)", s.log.count("w/ HTTP"))
	if s.log.count("w/ HTTP") != 0 {
		t.Fatal("HTTP-01 was used")
	}
	c, err := handshake(name, "h2", "http/1.1")
	if err != nil || c.Issuer.CommonName == "" {
		t.Fatalf("handshake: %v", err)
	}
}

// V3: HTTP-01 only, the challenge arrives over the https server: a tiny
// redirector sits on Pebble's http port and 308s to https://name:httpsPort/...,
// which Pebble follows; Caddy's https server (automatic_https disabled, our
// policy) must answer the challenge path before its handlers.
func TestV3HTTP01AnsweredOnHTTPSServer(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", httpPort))
	if err != nil {
		t.Fatal(err)
	}
	name := "redir.example.com"
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fmt.Sprintf("https://%s:%d%s", name, httpsPort, r.URL.Path), http.StatusPermanentRedirect)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	_, err = s.load(cfgOpts{Names: []string{name}, Storage: filepath.Join(s.dir, "caddy"), TLSALPNOff: true,
		ExtraHTTP: func(servers m) { delete(servers, "http") }})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "cert via HTTP-01 answered on the https server", func() bool { return hasManagedCert(name) })
	t.Logf("V3: HTTP-01 fetches by Pebble=%d, all arrived through a 308 to the https server (:%d); the cert was issued", s.log.count("w/ HTTP"), httpsPort)
}
