package domains

import (
	"crypto/x509"
	"encoding/pem"
	"slices"
	"strconv"
	"time"
)

// SiteChain is a chain that was signed for a key made on a server (plan 0046 D).
type SiteChain struct {
	PEM      []byte // the leaf first, re-encoded
	SHA256   string // of the leaf
	NotAfter time.Time
}

// CheckSiteChain checks the pasted certificate for exactly the name host: certificates only,
// at most five, a server certificate that is no CA, covers host, is in date and signed by the
// next one given. The key is not here: the server that holds it checks that it belongs.
// Every refusal is a *Refusal with fixed text.
func CheckSiteChain(host string, chainPEM []byte, now time.Time) (*SiteChain, error) {
	if len(chainPEM) > MaxChainPEM {
		return nil, refuse(CodeChainTooLarge, "The certificate chain is too large (the limit is %d KiB).", MaxChainPEM>>10)
	}
	certs, err := parseChain(chainPEM)
	if err != nil {
		return nil, err
	}
	ordered, _, err := orderChain(certs)
	if err != nil {
		return nil, err
	}
	leaf := ordered[0]
	if err := checkLeaf(leaf, "", now); err != nil {
		return nil, err
	}
	// A wildcard needs exactly that wildcard: Covers matches "*.x" only with itself.
	if !Covers(sanList(leaf), host) {
		return nil, refuse(CodeHostname, "The certificate doesn't cover %s.", host)
	}
	out := encodeChain(ordered)
	if len(out) > MaxChainPEM {
		return nil, refuse(CodeChainTooLarge, "The certificate chain is too large (the limit is %d KiB).", MaxChainPEM>>10)
	}
	return &SiteChain{PEM: out, SHA256: fingerprint(leaf), NotAfter: leaf.NotAfter.UTC()}, nil
}

// IssuerOf is the issuer of a chain's first certificate as it is shown, "" when it cannot
// be read.
func IssuerOf(chainPEM []byte) string {
	certs, err := parseChain(chainPEM)
	if err != nil {
		return ""
	}
	return issuerName(certs[0])
}

// FingerprintOf is the SHA-256 of a chain's first certificate, "" when it cannot be read.
func FingerprintOf(chainPEM []byte) string {
	certs, err := parseChain(chainPEM)
	if err != nil {
		return ""
	}
	return fingerprint(certs[0])
}

// Limits of LeafNames: what a page can show.
const (
	maxShownNames = 100
	maxShownName  = 253
)

// LeafNames are the names in the first certificate of a stored chain, which is the leaf: DNS
// names, then the other kinds with a word that says which. None when it cannot be read.
func LeafNames(chainPEM []byte) []string {
	b, _ := pem.Decode(chainPEM)
	if b == nil {
		return nil
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil
	}
	names := slices.Clone(c.DNSNames)
	for _, ip := range c.IPAddresses {
		names = append(names, "the IP address "+ip.String())
	}
	for _, mail := range c.EmailAddresses {
		names = append(names, "the e-mail address "+mail)
	}
	for _, u := range c.URIs {
		names = append(names, "the address "+u.String())
	}
	more := len(names) - maxShownNames
	names = names[:min(len(names), maxShownNames)]
	for i, n := range names {
		names[i] = n[:min(len(n), maxShownName)]
	}
	// A cut list says so: a name that is not shown is in the certificate all the same.
	if more > 0 {
		names = append(names, "and "+strconv.Itoa(more)+" more")
	}
	return names
}
