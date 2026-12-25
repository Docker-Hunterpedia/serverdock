package domains

import "time"

// SiteChain is a chain that was signed for a key made on a server (plan 0046 D).
type SiteChain struct {
	PEM       []byte // the leaf first, re-encoded
	SHA256    string // of the leaf
	Issuer    string
	NotBefore time.Time
	NotAfter  time.Time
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
	return &SiteChain{PEM: out, SHA256: fingerprint(leaf), Issuer: issuerName(leaf), NotBefore: leaf.NotBefore.UTC(), NotAfter: leaf.NotAfter.UTC()}, nil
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
