package domains

import (
	"crypto/x509"
	_ "embed" // the two Origin CA root files
	"encoding/pem"
	"sync"
)

// Cloudflare's Origin CA roots (RSA and ECC), embedded as PEM text. See
// originroots/README.md for the source, the date and the fingerprints. A string
// embed is data in the binary: nothing runs at load.
//
//go:embed originroots/origin_ca_rsa_root.pem
var originRSARootPEM string

//go:embed originroots/origin_ca_ecc_root.pem
var originECCRootPEM string

// embeddedOriginRoots parses the two roots once, on first use. A file that does not
// parse is skipped (the pinned-fingerprint test fails the build first).
var embeddedOriginRoots = sync.OnceValue(func() []*x509.Certificate {
	var out []*x509.Certificate
	for _, text := range [...]string{originRSARootPEM, originECCRootPEM} {
		b, _ := pem.Decode([]byte(text))
		if b == nil || b.Type != "CERTIFICATE" {
			continue
		}
		if c, err := x509.ParseCertificate(b.Bytes); err == nil {
			out = append(out, c)
		}
	}
	return out
})

// EmbeddedOriginRoots returns Cloudflare's Origin CA roots. Callers must not modify
// the certificates.
func EmbeddedOriginRoots() []*x509.Certificate { return embeddedOriginRoots() }

// signedByAny reports whether c carries a valid signature by one of roots. Only the
// signature is checked: not dates, names or any issuer string, so a certificate with
// Cloudflare's issuer name signed by another key is not recognised, and a real Origin
// certificate stays recognised after the root's own validity ends.
func signedByAny(c *x509.Certificate, roots []*x509.Certificate) bool {
	for _, r := range roots {
		if c.CheckSignatureFrom(r) == nil {
			return true
		}
	}
	return false
}
