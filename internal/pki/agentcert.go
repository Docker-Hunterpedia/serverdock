package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Agent client certificates (plan 0028, ADR 0027). The hub CA signs them with the
// clientAuth EKU only, so one can never serve as the hub (agents require
// serverAuth and RoleHub), and the hub leaf can never serve as a client (Go's
// client verification requires clientAuth).

// RoleAgent is the URI SAN every agent client certificate carries.
const RoleAgent = "urn:serverdock:role:agent"

// agentURIPrefix names the server the certificate was issued to.
const agentURIPrefix = "urn:serverdock:agent:"

// AgentLifetime is how long an agent certificate is valid (renewal is M10d).
const AgentLifetime = 365 * 24 * time.Hour

// MaxCSRBytes bounds a certificate request (DER).
const MaxCSRBytes = 4096

// agentNameRe is the agent id rule of the hub (1 to 64 characters).
var agentNameRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
})

// ValidAgentName reports whether name is a valid server name. "local" (any case)
// is reserved for the in-process agent.
func ValidAgentName(name string) bool {
	return agentNameRe().MatchString(name) && !strings.EqualFold(name, "local")
}

// ErrBadCSR marks a certificate request the hub refuses.
var ErrBadCSR = errors.New("bad certificate request")

// CheckCSR parses a DER certificate request and checks it carries an ECDSA
// P-256 key and a valid self-signature. Nothing else in it is used.
func CheckCSR(der []byte) (*ecdsa.PublicKey, error) {
	if len(der) == 0 || len(der) > MaxCSRBytes {
		return nil, fmt.Errorf("%w: size", ErrBadCSR)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadCSR, err)
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%w: the key must be ECDSA P-256", ErrBadCSR)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("%w: signature: %v", ErrBadCSR, err)
	}
	return pub, nil
}

// AgentCert is a signed agent certificate.
type AgentCert struct {
	DER      []byte
	Serial   string // lower-case hex
	SHA256   string // "sha256:<hex>"
	NotAfter time.Time
}

// SignAgent issues a client certificate for name over the key in the DER CSR.
// The CSR's subject and extensions are ignored: the hub decides every field.
func (m *Manager) SignAgent(csrDER []byte, name string) (AgentCert, error) {
	if !ValidAgentName(name) {
		return AgentCert{}, errors.New("pki: bad agent name")
	}
	pub, err := CheckCSR(csrDER)
	if err != nil {
		return AgentCert{}, err
	}
	serial, err := newSerial()
	if err != nil {
		return AgentCert{}, err
	}
	role, _ := url.Parse(RoleAgent)
	who, err := url.Parse(agentURIPrefix + name)
	if err != nil {
		return AgentCert{}, err
	}
	now := m.now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		// From the CA's own start, not from now: a hub clock that was ahead while it renewed a server
		// would otherwise leave that server "not yet valid" once the clock is corrected, with its old
		// certificate already replaced. The early start gives nothing away: the registry accepts a
		// certificate only by the serial and fingerprint it stored when it issued it.
		NotBefore:             m.ca.NotBefore,
		NotAfter:              now.Add(AgentLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		URIs:                  []*url.URL{role, who},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, m.ca, pub, m.caKey)
	if err != nil {
		return AgentCert{}, err
	}
	return AgentCert{DER: der, Serial: serial.Text(16), SHA256: Fingerprint(der), NotAfter: tmpl.NotAfter}, nil
}

// SerialOf is the certificate serial as lower-case hex, the form the registry stores.
func SerialOf(c *x509.Certificate) string { return c.SerialNumber.Text(16) }

// AgentName returns the server name of an agent certificate: it must carry
// RoleAgent exactly once, exactly one agent URI with a valid name, the clientAuth EKU and no
// serverAuth. It does not verify the chain (the TLS layer did).
func AgentName(c *x509.Certificate) (string, bool) {
	if c == nil || c.IsCA {
		return "", false
	}
	roles, name, n := 0, "", 0
	for _, u := range c.URIs {
		s := u.String()
		switch {
		case s == RoleAgent:
			roles++
		case s == RoleHub:
			return "", false
		case strings.HasPrefix(s, agentURIPrefix):
			name = strings.TrimPrefix(s, agentURIPrefix)
			n++
		}
	}
	if roles != 1 || n != 1 || !ValidAgentName(name) {
		return "", false
	}
	client := false
	for _, e := range c.ExtKeyUsage {
		switch e {
		case x509.ExtKeyUsageClientAuth:
			client = true
		case x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageAny:
			return "", false
		}
	}
	return name, client
}

// ServerTLSConfig is TLSConfig plus a request for a client certificate. The TLS
// layer does not verify it (tls.RequestClientCert): a bad, expired or foreign
// certificate must reach the handler, which refuses it with a 401 the agent can
// explain and counts it on the failure limiter (VerifyAgent). A client without
// one still completes the handshake (the shared-token path and enrollment).
func (m *Manager) ServerTLSConfig() *tls.Config {
	c := m.TLSConfig()
	c.ClientAuth = tls.RequestClientCert
	return c
}

// ErrAgentCert marks a client certificate the hub refuses.
var ErrAgentCert = errors.New("agent certificate refused")

// AgentIdentity is a verified agent certificate.
type AgentIdentity struct {
	Name   string
	Serial string
	SHA256 string
}

// VerifyAgent verifies a client chain as the TLS layer would, against this CA
// only (system roots never), for the clientAuth EKU at the hub's clock, and then
// reads the server name (AgentName). Only the leaf and this CA are used: any
// other certificate the client sent is ignored.
func (m *Manager) VerifyAgent(chain []*x509.Certificate) (AgentIdentity, error) {
	if len(chain) == 0 {
		return AgentIdentity{}, fmt.Errorf("%w: none sent", ErrAgentCert)
	}
	leaf := chain[0]
	pool := x509.NewCertPool()
	pool.AddCert(m.ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: m.now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		var inv x509.CertificateInvalidError
		if m.now().Before(leaf.NotBefore) {
			return AgentIdentity{}, fmt.Errorf("%w: not yet valid (check the hub's clock)", ErrAgentCert)
		}
		if errors.As(err, &inv) && inv.Reason == x509.Expired {
			return AgentIdentity{}, fmt.Errorf("%w: expired (re-enroll this server)", ErrAgentCert)
		}
		return AgentIdentity{}, fmt.Errorf("%w: not issued by this hub", ErrAgentCert)
	}
	name, ok := AgentName(leaf)
	if !ok {
		return AgentIdentity{}, fmt.Errorf("%w: not an agent certificate", ErrAgentCert)
	}
	return AgentIdentity{Name: name, Serial: SerialOf(leaf), SHA256: Fingerprint(leaf.Raw)}, nil
}

// CAPEM returns the CA certificate as PEM (public).
func (m *Manager) CAPEM() []byte { return PEMCert(m.ca.Raw) }

// PEMCert encodes a DER certificate as PEM.
func PEMCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// NewAgentKey makes the agent's P-256 key and a CSR for it (the agent side of
// enrollment: the key never leaves the agent). The CSR names the server only as a
// hint; the hub ignores it.
func NewAgentKey(name string) (key *ecdsa.PrivateKey, keyPEM, csrDER []byte, err error) {
	key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	csrDER, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: name}}, key)
	if err != nil {
		return nil, nil, nil, err
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), csrDER, nil
}

// HasCA reports whether dir (DATA/pki) holds any part of a hub CA. Open creates a
// new CA only when it holds none; a caller with enrolled servers checks this first,
// because a new CA orphans every one of them (plan 0028, systems review).
func HasCA(dir string) bool {
	for _, f := range []string{caKeyFile, caCrtFile} {
		if _, err := os.Lstat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}
