package pki

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

func signedAgent(t *testing.T, m *Manager, name string) (*ecdsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, _, csr, err := NewAgentKey(name)
	if err != nil {
		t.Fatal(err)
	}
	ac, err := m.SignAgent(csr, name)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(ac.DER)
	if err != nil {
		t.Fatal(err)
	}
	if SerialOf(c) != ac.Serial || Fingerprint(ac.DER) != ac.SHA256 {
		t.Fatal("serial or fingerprint does not describe the certificate")
	}
	return key, c
}

func TestAgentCertIsClientAuthOnly(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	_, c := signedAgent(t, m, "web-1")
	if len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("EKU = %v, want clientAuth only", c.ExtKeyUsage)
	}
	if c.IsCA || c.KeyUsage != x509.KeyUsageDigitalSignature || len(c.DNSNames)+len(c.IPAddresses) != 0 {
		t.Fatalf("unexpected shape: ca=%v ku=%v dns=%v ip=%v", c.IsCA, c.KeyUsage, c.DNSNames, c.IPAddresses)
	}
	if name, ok := AgentName(c); !ok || name != "web-1" {
		t.Fatalf("AgentName = %q, %v", name, ok)
	}
	if got := c.NotAfter.Sub(newClock().Now()); got != AgentLifetime {
		t.Fatalf("lifetime %v", got)
	}
	pool := x509.NewCertPool()
	pool.AddCert(m.ca)
	if _, err := c.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: newClock().Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal(err)
	}
}

func TestSignAgentIgnoresCSRSubjectAndRefusesBadNames(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	_, _, csr, _ := NewAgentKey("something-else")
	ac, err := m.SignAgent(csr, "db-2")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(ac.DER)
	if c.Subject.CommonName != "db-2" {
		t.Fatalf("CN %q", c.Subject.CommonName)
	}
	for _, bad := range []string{"", "local", "LOCAL", "-x", "a b", "x/y", string(make([]byte, 65))} {
		if _, err := m.SignAgent(csr, bad); err == nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
}

func TestSignAgentRefusesNonP256AndBadSignature(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	k384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	csr384, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "x"}}, k384)
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	csrEd, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, ed)
	_, _, good, _ := NewAgentKey("x")
	tampered := append([]byte(nil), good...)
	tampered[len(tampered)-5] ^= 0xff // inside the signature
	for name, der := range map[string][]byte{"p384": csr384, "ed25519": csrEd, "tampered": tampered, "empty": nil, "junk": []byte("not a csr"), "huge": make([]byte, MaxCSRBytes+1)} {
		if _, err := m.SignAgent(der, "x"); !errors.Is(err, ErrBadCSR) {
			t.Fatalf("%s: err = %v, want ErrBadCSR", name, err)
		}
	}
}

func TestAgentNameRefusesOtherCertificates(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	if _, ok := AgentName(leafOf(t, m)); ok {
		t.Fatal("the hub leaf was read as an agent certificate")
	}
	if _, ok := AgentName(m.ca); ok {
		t.Fatal("the CA was read as an agent certificate")
	}
}

// mtlsHandshake runs one TLS handshake between a client and the hub's listener config.
func mtlsHandshake(t *testing.T, server *tls.Config, client *tls.Config) (*tls.ConnectionState, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type res struct {
		cs  tls.ConnectionState
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- res{err: err}
			return
		}
		defer c.Close()
		tc := tls.Server(c, server)
		_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
		err = tc.Handshake()
		if err == nil {
			// TLS 1.3: the client's certificate is checked by the server after the client's
			// handshake returns; one read makes the client see a refusal.
			_, _ = tc.Write([]byte{1})
		}
		ch <- res{cs: tc.ConnectionState(), err: err}
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), client)
	if err == nil {
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_, err = io.ReadFull(c, make([]byte, 1))
		c.Close()
	}
	r := <-ch
	if r.err != nil {
		return nil, r.err
	}
	return &r.cs, err
}

func agentClient(t *testing.T, m *Manager, cert *tls.Certificate) *tls.Config {
	t.Helper()
	cc, err := ClientTLSConfig("hub.example", m.CAFingerprint(), newClock().Now)
	if err != nil {
		t.Fatal(err)
	}
	cc.ServerName = "hub.example"
	if cert != nil {
		cc.Certificates = []tls.Certificate{*cert}
	}
	return cc
}

func TestServerTLSConfigPassesTheChainToTheHandler(t *testing.T) {
	clk := newClock()
	m := open(t, t.TempDir(), clk, "hub.example")
	srv := m.ServerTLSConfig()
	srv.Time = clk.Now
	key, c := signedAgent(t, m, "web-1")
	cs, err := mtlsHandshake(t, srv, agentClient(t, m, &tls.Certificate{Certificate: [][]byte{c.Raw}, PrivateKey: key}))
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.VerifyAgent(cs.PeerCertificates)
	if err != nil || id.Name != "web-1" || id.Serial != SerialOf(c) || id.SHA256 != Fingerprint(c.Raw) {
		t.Fatalf("%+v %v", id, err)
	}
	cs, err = mtlsHandshake(t, srv, agentClient(t, m, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.PeerCertificates) != 0 {
		t.Fatal("a certificate appeared from nowhere")
	}
}

func TestPanelAndPlainTLSConfigDoNotRequestClientCerts(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	if m.TLSConfig().ClientAuth != tls.NoClientCert {
		t.Fatal("the plain hub config asks for client certificates")
	}
}

func TestHubLeafRefusedAsClientCert(t *testing.T) {
	m := open(t, t.TempDir(), newClock(), "hub.example")
	if _, err := m.VerifyAgent([]*x509.Certificate{leafOf(t, m)}); !errors.Is(err, ErrAgentCert) {
		t.Fatalf("the hub leaf: %v", err)
	}
	if _, err := m.VerifyAgent([]*x509.Certificate{m.ca}); !errors.Is(err, ErrAgentCert) {
		t.Fatalf("the CA: %v", err)
	}
	if _, err := m.VerifyAgent(nil); !errors.Is(err, ErrAgentCert) {
		t.Fatal("no chain accepted")
	}
}

func TestForeignCAClientCertRefused(t *testing.T) {
	clk := newClock()
	m := open(t, t.TempDir(), clk, "hub.example")
	other := open(t, t.TempDir(), clk, "hub.example")
	_, c := signedAgent(t, other, "web-1")
	// Even with the foreign CA sent along as an "intermediate".
	if _, err := m.VerifyAgent([]*x509.Certificate{c, other.ca}); !errors.Is(err, ErrAgentCert) {
		t.Fatalf("foreign: %v", err)
	}
}

func TestExpiredAgentCertSaysSo(t *testing.T) {
	clk := newClock()
	m := open(t, t.TempDir(), clk, "hub.example")
	_, c := signedAgent(t, m, "web-1")
	clk.Add(AgentLifetime + time.Hour)
	_, err := m.VerifyAgent([]*x509.Certificate{c})
	if !errors.Is(err, ErrAgentCert) || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired: %v", err)
	}
}

func TestAgentCertRefusedAsHub(t *testing.T) {
	clk := newClock()
	m := open(t, t.TempDir(), clk, "hub.example")
	key, c := signedAgent(t, m, "hub.example")
	// A server that presents an agent certificate (plus the CA) must fail the agent's hub check.
	srv := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{c.Raw, m.ca.Raw}, PrivateKey: key}}}
	if _, err := mtlsHandshake(t, srv, agentClient(t, m, nil)); err == nil {
		t.Fatal("an agent certificate was accepted as the hub")
	}
}

func TestAgentNameRejectsMalformedURISets(t *testing.T) {
	role, _ := url.Parse(RoleAgent)
	hubRole, _ := url.Parse(RoleHub)
	a, _ := url.Parse(agentURIPrefix + "web-1")
	b, _ := url.Parse(agentURIPrefix + "web-2")
	loc, _ := url.Parse(agentURIPrefix + "Local")
	bad, _ := url.Parse(agentURIPrefix + "a b")
	client := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	cases := map[string]*x509.Certificate{
		"two agent URIs": {URIs: []*url.URL{role, a, b}, ExtKeyUsage: client},
		"no role":        {URIs: []*url.URL{a}, ExtKeyUsage: client},
		"two roles":      {URIs: []*url.URL{role, role, a}, ExtKeyUsage: client},
		"hub role too":   {URIs: []*url.URL{role, hubRole, a}, ExtKeyUsage: client},
		"local":          {URIs: []*url.URL{role, loc}, ExtKeyUsage: client},
		"bad chars":      {URIs: []*url.URL{role, bad}, ExtKeyUsage: client},
		"serverAuth too": {URIs: []*url.URL{role, a}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}},
		"no clientAuth":  {URIs: []*url.URL{role, a}},
		"a CA":           {URIs: []*url.URL{role, a}, ExtKeyUsage: client, IsCA: true},
	}
	for name, c := range cases {
		if n, ok := AgentName(c); ok {
			t.Errorf("%s: accepted as %q", name, n)
		}
	}
	if n, ok := AgentName(&x509.Certificate{URIs: []*url.URL{role, a}, ExtKeyUsage: client}); !ok || n != "web-1" {
		t.Fatalf("good shape refused: %q %v", n, ok)
	}
}
