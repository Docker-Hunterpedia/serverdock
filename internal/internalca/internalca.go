// Package internalca is the panel's certificate authority for private names (plan 0046 G):
// a root that signs one issuer and whose key is thrown away, and an issuer limited, by
// critical constraints in the certificates themselves, to server certificates for names
// inside its zones. It holds no database and no state.
package internalca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The limits of a CA.
const (
	MaxZones     = 10
	CALifetime   = 5 * 365 * 24 * time.Hour
	LeafLifetime = 90 * 24 * time.Hour
	// RenewBefore is when the daily run makes a new certificate.
	RenewBefore = 30 * 24 * time.Hour
	// EndWarning is how long before the CA ends the admin is told.
	EndWarning = 90 * 24 * time.Hour

	backdate = time.Hour // for a device whose clock is behind
)

// CA is a new authority. IssuerKey is the only key that is kept (PKCS#8 in PEM, which the support
// bundle can find line by line); the caller seals it.
type CA struct {
	RootPEM   string
	IssuerPEM string
	IssuerKey []byte
	NotAfter  time.Time
}

// Zones checks the zones of a new CA and returns them in their stored form. panelHosts are
// the names of the panel: no zone may be one of them or lie above one.
func Zones(raw, panelHosts []string) ([]string, error) {
	if len(raw) == 0 || len(raw) > MaxZones {
		return nil, fmt.Errorf("give one to %d zones", MaxZones)
	}
	var out []string
	for _, r := range raw {
		z, err := zone(r)
		if err != nil {
			return nil, err
		}
		for _, h := range panelHosts {
			// A --panel-host may be written in Unicode or as a Host value: compare both forms.
			var forms []string
			if host, ok := domains.NormaliseHost(h); ok {
				forms = append(forms, host)
			}
			if n, err := domains.ParseDomainName(h); err == nil {
				forms = append(forms, n.ASCII)
			}
			if len(forms) == 0 && !singleLabel(h) {
				return nil, errors.New("a name of the panel cannot be read, so no zone can be checked against it: correct --panel-host first")
			}
			if slices.ContainsFunc(forms, func(f string) bool { return inZone(z, f) }) {
				return nil, fmt.Errorf("%s holds an address of the panel: the authority may not sign it", z)
			}
		}
		if !slices.Contains(out, z) {
			out = append(out, z)
		}
	}
	slices.Sort(out)
	return out, nil
}

// zone is one zone in its ASCII form: a private ending, or a domain below a public suffix or
// below a private ending.
func zone(raw string) (string, error) {
	s := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if slices.Contains(domains.PrivateEndings(), s) {
		return s, nil
	}
	n, err := domains.ParseDomainName(s)
	if err != nil || domains.IsWildcard(n.ASCII) {
		return "", errors.New("a zone is a domain name such as corp.internal")
	}
	if domains.Private(n.ASCII) {
		return n.ASCII, nil
	}
	if suffix, _ := publicsuffix.PublicSuffix(n.ASCII); suffix == n.ASCII {
		return "", fmt.Errorf("%s is a public suffix: names below it belong to other people", n.ASCII)
	}
	// A rule such as *.kobe.jp makes every name directly below the zone a public suffix.
	if probe := "sd-probe." + n.ASCII; publicsuffixOf(probe) == probe {
		return "", fmt.Errorf("%s has public suffixes below it: names there belong to other people", n.ASCII)
	}
	return n.ASCII, nil
}

func publicsuffixOf(name string) string {
	s, _ := publicsuffix.PublicSuffix(name)
	return s
}

// singleLabel reports a host such as "panel" or "localhost": no zone can hold it, as every
// zone is a private ending or has two labels, and a name equal to an ending is not a host.
func singleLabel(h string) bool { return h != "" && !strings.ContainsAny(h, ". ") }

func inZone(zone, name string) bool { return name == zone || strings.HasSuffix(name, "."+zone) }

// InZones reports whether the authority may sign name; a wildcard counts by the name under
// its star.
func InZones(zones []string, name string) bool {
	name = strings.TrimPrefix(name, "*.")
	return slices.ContainsFunc(zones, func(z string) bool { return inZone(z, name) })
}

// New makes a CA called name for zones, which Zones has accepted.
func New(name string, zones []string, now time.Time) (*CA, error) {
	if len(zones) == 0 {
		return nil, errors.New("internalca: no zone")
	}
	notBefore, notAfter := now.Add(-backdate).UTC(), now.Add(CALifetime).UTC().Truncate(time.Second)
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	issuerKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	root, err := authority(name+" root", zones, notBefore, notAfter, 1)
	if err != nil {
		return nil, err
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &rootKey.PublicKey, rootKey)
	if err != nil {
		return nil, err
	}
	signed, err := x509.ParseCertificate(rootDER)
	if err != nil {
		return nil, err
	}
	issuer, err := authority(name+" issuer", zones, notBefore, notAfter, 0)
	if err != nil {
		return nil, err
	}
	issuerDER, err := x509.CreateCertificate(rand.Reader, issuer, signed, &issuerKey.PublicKey, rootKey)
	if err != nil {
		return nil, err
	}
	// rootKey is not kept: it goes with this call.
	key, err := x509.MarshalPKCS8PrivateKey(issuerKey)
	if err != nil {
		return nil, err
	}
	return &CA{RootPEM: certPEM(rootDER), IssuerPEM: certPEM(issuerDER), IssuerKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), NotAfter: notAfter}, nil
}

// authority is the template of the root (pathLen 1) and of the issuer (pathLen 0). Both carry
// the limits, so that a verifier that skips one still meets the other.
func authority(cn string, zones []string, notBefore, notAfter time.Time, pathLen int) (*x509.Certificate, error) {
	serial, err := serialNumber()
	if err != nil {
		return nil, err
	}
	_, v4, _ := net.ParseCIDR("0.0.0.0/0")
	_, v6, _ := net.ParseCIDR("::/0")
	return &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn}, NotBefore: notBefore, NotAfter: notAfter,
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: pathLen, MaxPathLenZero: pathLen == 0,
		KeyUsage:    x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// One flag makes the whole name constraints extension critical. E-mail addresses and
		// URIs are permitted only under "invalid", a name nobody can have, so every real one is
		// refused. An empty exclusion would say the same, but Java refuses a certificate that
		// holds one.
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         zones,
		ExcludedIPRanges:            []*net.IPNet{v4, v6},
		PermittedEmailAddresses:     []string{"invalid"},
		PermittedURIDomains:         []string{"invalid"},
	}, nil
}

// Sign makes the certificate of the server key pub for exactly host and returns the chain to
// install, leaf first. Every field is chosen here; nothing of a request is copied.
func Sign(issuerPEM string, issuerKey []byte, pub any, host string, now time.Time) (string, error) {
	b, _ := pem.Decode([]byte(issuerPEM))
	if b == nil {
		return "", errors.New("internalca: the issuer certificate cannot be read")
	}
	issuer, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return "", errors.New("internalca: the issuer certificate cannot be read")
	}
	if !InZones(issuer.PermittedDNSDomains, host) {
		return "", fmt.Errorf("internalca: %s is outside the zones of this authority", host)
	}
	kb, _ := pem.Decode(issuerKey)
	if kb == nil {
		return "", errors.New("internalca: the issuer key cannot be read")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return "", errors.New("internalca: the issuer key cannot be read")
	}
	serial, err := serialNumber()
	if err != nil {
		return "", err
	}
	end := now.Add(LeafLifetime).UTC()
	if end.After(issuer.NotAfter) {
		end = issuer.NotAfter
	}
	if !end.After(now) {
		return "", errors.New("internalca: the authority has ended")
	}
	leaf := &x509.Certificate{
		SerialNumber: serial, DNSNames: []string{host}, NotBefore: now.Add(-backdate).UTC(), NotAfter: end,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if len(host) <= 64 {
		leaf.Subject = pkix.Name{CommonName: host}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, issuer, pub, key)
	if err != nil {
		return "", err
	}
	return certPEM(der) + certPEM(issuer.Raw), nil
}

func serialNumber() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// Fingerprint is how a root is named to the admin: SHA-256, as devices show it.
func Fingerprint(rootPEM string) string { return domains.FingerprintOf([]byte(rootPEM)) }
