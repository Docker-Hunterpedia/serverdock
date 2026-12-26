package domains

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits of D11 (plan 0006).
const (
	// MaxChainPEM and MaxKeyPEM are checked before any parsing.
	MaxChainPEM = 32 << 10
	MaxKeyPEM   = 16 << 10
	// MaxChainCerts is the most certificates in one upload.
	MaxChainCerts = 5
	// NotYetValidSlack is how far in the future NotBefore may be (clock differences).
	NotYetValidSlack = 5 * time.Minute
	// ExpiryWarning is the time left under which an upload gets a warning.
	ExpiryWarning = 14 * 24 * time.Hour
	// RSA key sizes accepted.
	MinRSABits = 2048
	MaxRSABits = 8192

	maxSANs        = 100
	maxIssuerRunes = 128
)

// Refusal codes. A Refusal's Msg is fixed wording (plus numbers from our own limits and
// a few cleaned names from the certificate); it never contains PEM, a key, a base64
// body or a Go parser error.
const (
	CodeChainTooLarge  = "chain_too_large"
	CodeKeyTooLarge    = "key_too_large"
	CodeChainEmpty     = "chain_empty"
	CodeKeyEmpty       = "key_empty"
	CodeJunk           = "pem_junk"
	CodeNotCerts       = "chain_not_certificates"
	CodeTooManyCerts   = "chain_too_long"
	CodeCertUnreadable = "cert_unreadable"
	CodeDuplicateCert  = "cert_duplicate"
	CodeKeyEncrypted   = "key_encrypted"
	CodeKeyShape       = "key_shape"
	CodeKeyUnreadable  = "key_unreadable"
	CodeKeyWeak        = "key_weak"
	CodeKeyMismatch    = "key_mismatch"
	CodeChainNotChain  = "chain_not_a_chain"
	CodeWeakSignature  = "weak_signature"
	CodeLeafIsCA       = "leaf_is_ca"
	CodeUsage          = "wrong_usage"
	CodeHostname       = "hostname_mismatch"
	CodeExpired        = "expired"
	CodeNotYetValid    = "not_yet_valid"
	CodeBadDomain      = "bad_domain"
	CodeWildcardBroad  = "wildcard_too_broad"
)

// Warning codes (an upload that is accepted but needs attention).
const (
	WarnExpiresSoon          = "expires_soon"
	WarnReordered            = "chain_reordered"
	WarnIntermediateExpired  = "intermediate_expired"
	WarnIntermediateExpiring = "intermediate_expiring"
)

// Refusal is a refused upload.
type Refusal struct {
	Code string
	Msg  string
}

func (r *Refusal) Error() string { return r.Msg }

func refuse(code, msg string, a ...any) error {
	if len(a) > 0 {
		msg = fmt.Sprintf(msg, a...)
	}
	return &Refusal{Code: code, Msg: msg}
}

// Warning is a note on an accepted upload.
type Warning struct {
	Code string
	Msg  string
}

// Validated is an accepted upload: the canonical chain and key to store, and the public
// facts about the leaf. The private key is reachable only through KeyPEM; String,
// GoString and every fmt verb print the fingerprint only.
type Validated struct {
	// ChainPEM is the certificates only, leaf first, re-encoded (no text between blocks).
	ChainPEM string
	keyPEM   []byte // one PKCS#8 "PRIVATE KEY" block, re-encoded
	domain   string // the ASCII name this upload was validated for

	SHA256           string // hex, of the leaf's DER
	Issuer           string // cleaned, for display
	SANs             []string
	NotBefore        time.Time
	NotAfter         time.Time
	CloudflareOrigin bool
	Reordered        bool
	Warnings         []Warning
}

// Domain is the ASCII domain name Validate checked the certificate against. The store
// refuses to save the upload under any other name.
func (v *Validated) Domain() string { return v.domain }

// KeyPEM returns the key as one PKCS#8 PEM block, for sealing. The caller must not log it.
func (v *Validated) KeyPEM() []byte { return v.keyPEM }

// String, GoString and Format are on the value, so printing a Validated or a pointer to
// one, with any verb, shows the fingerprint and never the key.
func (v Validated) String() string { return "certificate " + v.SHA256 }

// GoString implements fmt.GoStringer.
func (v Validated) GoString() string { return v.String() }

// Format implements fmt.Formatter.
func (v Validated) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(v.String())) }

// Params is the input of Validate.
type Params struct {
	// Domain is the ASCII name the certificate must cover (a domains.name).
	Domain string
	// NoDomain is set for a stored certificate (plan 0027): Domain must be empty and the
	// leaf only has to name one domain.
	NoDomain bool
	ChainPEM []byte
	KeyPEM   []byte
	Now      time.Time
	// OriginRoots are the roots a Cloudflare Origin certificate is recognised against.
	// nil means the embedded Cloudflare roots; tests inject their own.
	OriginRoots []*x509.Certificate
}

// Validate applies every D11 check, in the control plane, before anything is stored:
// sizes before parsing; PEM only with no text between blocks and no passphrase;
// the key matches the leaf; the leaf covers the domain (a wildcard covers one label);
// not expired and not valid in more than 5 minutes; fewer than 14 days left is a
// warning; the leaf first (reordered and reported otherwise) and each certificate
// signed by the next one present, with no check against the system roots; RSA
// 2048 to 8192 or ECDSA P-256 or P-384; no SHA-1 or MD5 signature; the leaf is not a CA
// and may be used for server authentication.
//
// Every refusal is a *Refusal with fixed text.
func Validate(p Params) (*Validated, error) {
	if len(p.ChainPEM) > MaxChainPEM {
		return nil, refuse(CodeChainTooLarge, "The certificate chain is too large (the limit is %d KiB).", MaxChainPEM>>10)
	}
	if len(p.KeyPEM) > MaxKeyPEM {
		return nil, refuse(CodeKeyTooLarge, "The private key is too large (the limit is %d KiB).", MaxKeyPEM>>10)
	}
	// The domain is a stored domains.name: already in its ASCII form. Anything else is a bug in the caller.
	// NoDomain is a stored certificate (plan 0027): it has no domain yet, so the name check
	// is replaced by "it names at least one domain". An empty Domain is still refused.
	if !p.NoDomain {
		if k, ok := NormaliseHost(p.Domain); !ok || k != p.Domain || checkASCIIName(k, Private(k)) != "" {
			return nil, refuse(CodeBadDomain, "The domain name isn't valid.")
		}
	}
	domain := p.Domain
	if p.NoDomain && domain != "" {
		return nil, refuse(CodeBadDomain, "The domain name isn't valid.")
	}
	certs, err := parseChain(p.ChainPEM)
	if err != nil {
		return nil, err
	}
	key, err := parseKey(p.KeyPEM)
	if err != nil {
		return nil, err
	}
	ordered, reordered, err := orderChain(certs)
	if err != nil {
		return nil, err
	}
	leaf := ordered[0]

	canonKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, refuse(CodeKeyUnreadable, "The private key couldn't be read.")
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: canonKey})
	chainPEM := encodeChain(ordered)
	// The agent re-checks the stored (re-encoded) form against the same cap, and the
	// re-encoding wraps lines at 64 columns, so it can be longer than the upload was:
	// refuse here what the agent would refuse later.
	if len(chainPEM) > MaxChainPEM {
		return nil, refuse(CodeChainTooLarge, "The certificate chain is too large (the limit is %d KiB).", MaxChainPEM>>10)
	}
	if err := keyMatches(key, leaf, chainPEM, keyPEM); err != nil {
		return nil, err
	}
	if err := checkLeaf(leaf, domain, p.Now); err != nil {
		return nil, err
	}
	v := &Validated{
		ChainPEM:  string(chainPEM),
		keyPEM:    keyPEM,
		domain:    domain,
		SHA256:    fingerprint(leaf),
		Issuer:    issuerName(leaf),
		SANs:      sanList(leaf),
		NotBefore: leaf.NotBefore.UTC(),
		NotAfter:  leaf.NotAfter.UTC(),
		Reordered: reordered,
	}
	roots := p.OriginRoots
	if roots == nil {
		roots = embeddedOriginRoots()
	}
	for _, c := range ordered {
		if signedByAny(c, roots) {
			v.CloudflareOrigin = true
			break
		}
	}
	if reordered {
		v.Warnings = append(v.Warnings, Warning{WarnReordered, "The certificates weren't in the usual order, so they were put in order: your certificate first."})
	}
	if left := leaf.NotAfter.Sub(p.Now); left < ExpiryWarning {
		days := int(left / (24 * time.Hour))
		v.Warnings = append(v.Warnings, Warning{WarnExpiresSoon, fmt.Sprintf("This certificate expires in %d days. ServerDock can't renew an uploaded certificate.", days)})
	}
	// An expired or soon-expiring intermediate is a warning, not a refusal (D11 names the
	// leaf's dates only; browsers refuse the chain once an intermediate has expired).
	for _, c := range ordered[1:] {
		if selfIssued(c) {
			continue // a root: nothing trusts it by its dates
		}
		switch left := c.NotAfter.Sub(p.Now); {
		case left <= 0:
			v.Warnings = append(v.Warnings, Warning{WarnIntermediateExpired, "One of the other certificates in the chain has expired. Browsers may refuse this chain; ask your certificate authority for a new one."})
		case left < ExpiryWarning:
			v.Warnings = append(v.Warnings, Warning{WarnIntermediateExpiring, fmt.Sprintf("One of the other certificates in the chain expires in %d days.", int(left/(24*time.Hour)))})
		}
	}
	return v, nil
}

// Structure is what CheckStructure returns.
type Structure struct {
	SHA256 string // hex, of the first certificate's DER
	Certs  int
}

// CheckStructure is the agent's re-check of a stored upload (D11: "structure and
// safety only"): sizes, PEM shape, certificates only, at most five, one key of an
// accepted type and size, and the key matches the FIRST certificate. It does not look
// at dates, names, usage or signatures, so an expired upload still loads, and it does
// not reorder. The agent refuses a put with a refusal from here, and sets
// cert_put_refused.
func CheckStructure(chainPEM, keyPEM []byte) (*Structure, error) {
	if len(chainPEM) > MaxChainPEM {
		return nil, refuse(CodeChainTooLarge, "The certificate chain is too large (the limit is %d KiB).", MaxChainPEM>>10)
	}
	if len(keyPEM) > MaxKeyPEM {
		return nil, refuse(CodeKeyTooLarge, "The private key is too large (the limit is %d KiB).", MaxKeyPEM>>10)
	}
	certs, err := parseChain(chainPEM)
	if err != nil {
		return nil, err
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	canonKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, refuse(CodeKeyUnreadable, "The private key couldn't be read.")
	}
	if err := keyMatches(key, certs[0], encodeChain(certs), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: canonKey})); err != nil {
		return nil, err
	}
	return &Structure{SHA256: fingerprint(certs[0]), Certs: len(certs)}, nil
}

func fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

func encodeChain(certs []*x509.Certificate) []byte {
	var buf bytes.Buffer
	for _, c := range certs {
		_ = pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}) // a bytes.Buffer never fails
	}
	return buf.Bytes()
}

// strictPEM decodes data as a run of PEM blocks and nothing else: only white space may
// sit before, between and after the blocks (pem.Decode alone skips any text before a
// BEGIN line). It stops with ok=false once there are more than max blocks.
func strictPEM(data []byte, max int) (blocks []*pem.Block, ok bool) {
	rest := bytes.TrimSpace(data)
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return nil, false
		}
		b, r := pem.Decode(rest)
		if b == nil {
			return nil, false
		}
		// pem.Decode lets text follow the END marker on its line. What it consumed must be
		// exactly the block it decoded, white space aside.
		if !sameIgnoringSpace(rest[:len(rest)-len(r)], pem.EncodeToMemory(b)) {
			return nil, false
		}
		blocks = append(blocks, b)
		if len(blocks) > max {
			return blocks, true // the caller counts and refuses
		}
		rest = bytes.TrimSpace(r)
	}
	return blocks, true
}

func sameIgnoringSpace(a, b []byte) bool {
	strip := func(x []byte) []byte {
		out := make([]byte, 0, len(x))
		for _, c := range x {
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				out = append(out, c)
			}
		}
		return out
	}
	return bytes.Equal(strip(a), strip(b))
}

// parseChain reads the certificate field: certificates only, 1 to 5, no headers.
func parseChain(data []byte) ([]*x509.Certificate, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, refuse(CodeChainEmpty, "Paste the certificate chain.")
	}
	blocks, ok := strictPEM(data, MaxChainCerts)
	if !ok || len(blocks) == 0 {
		return nil, refuse(CodeJunk, "The certificate field has text that isn't part of a certificate. Paste the text of the certificate only, with nothing before or after it.")
	}
	if len(blocks) > MaxChainCerts {
		return nil, refuse(CodeTooManyCerts, "The chain has more than %d certificates.", MaxChainCerts)
	}
	certs := make([]*x509.Certificate, 0, len(blocks))
	for _, b := range blocks {
		if b.Type != "CERTIFICATE" || len(b.Headers) != 0 {
			return nil, refuse(CodeNotCerts, "The certificate field must hold certificates only. A private key or another kind of file was found there.")
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, refuse(CodeCertUnreadable, "A certificate in the chain couldn't be read.")
		}
		for _, o := range certs {
			if bytes.Equal(o.Raw, c.Raw) {
				return nil, refuse(CodeDuplicateCert, "The same certificate appears twice in the chain.")
			}
		}
		certs = append(certs, c)
	}
	return certs, nil
}

// parseKey reads the key field: exactly one unencrypted RSA or ECDSA key of an
// accepted size.
func parseKey(data []byte) (crypto.Signer, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, refuse(CodeKeyEmpty, "Paste the private key.")
	}
	blocks, ok := strictPEM(data, 1)
	if !ok || len(blocks) == 0 {
		return nil, refuse(CodeJunk, "The key field has text that isn't part of a key. Paste the text of the key only, with nothing before or after it.")
	}
	if len(blocks) != 1 {
		return nil, refuse(CodeKeyShape, "The key field must hold exactly one private key.")
	}
	b := blocks[0]
	if b.Type == "ENCRYPTED PRIVATE KEY" || b.Headers["Proc-Type"] != "" || b.Headers["DEK-Info"] != "" {
		return nil, refuse(CodeKeyEncrypted, "The private key is protected by a passphrase. Upload the key without a passphrase.")
	}
	if len(b.Headers) != 0 {
		return nil, refuse(CodeJunk, "The key field has text that isn't part of a key. Paste the PEM text only, from the BEGIN line to the END line.")
	}
	var key any
	var err error
	switch b.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		return nil, refuse(CodeKeyShape, "The key field must hold one RSA or ECDSA private key. Other kinds of file aren't supported.")
	}
	if err != nil {
		return nil, refuse(CodeKeyUnreadable, "The private key couldn't be read.")
	}
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if !rsaSizeOK(k.N.BitLen()) {
			return nil, refuse(CodeKeyWeak, "RSA keys must be %d to %d bits.", MinRSABits, MaxRSABits)
		}
		return k, nil
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() {
			return nil, refuse(CodeKeyWeak, "ECDSA keys must use the P-256 or P-384 curve.")
		}
		return k, nil
	}
	return nil, refuse(CodeKeyWeak, "Only RSA and ECDSA (P-256 or P-384) private keys are supported.")
}

// keyMatches checks that the key belongs to the leaf, twice: by comparing the public
// keys, and with tls.X509KeyPair on the canonical PEM (D11).
func keyMatches(key crypto.Signer, leaf *x509.Certificate, chainPEM, keyPEM []byte) error {
	mismatch := refuse(CodeKeyMismatch, "The private key doesn't match the certificate. Check that you pasted the key that was made for this certificate.")
	pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(key.Public()) {
		return mismatch
	}
	if _, err := tls.X509KeyPair(chainPEM, keyPEM); err != nil {
		return mismatch
	}
	return nil
}

// orderChain puts the certificates in one chain, leaf first. The leaf is the one
// certificate that signed none of the others; each next certificate is the one that
// signed the one before. Anything that doesn't fit one chain is refused. A SHA-1 or MD5
// signature on any certificate that isn't self-issued is refused.
func orderChain(certs []*x509.Certificate) (ordered []*x509.Certificate, reordered bool, err error) {
	n := len(certs)
	// A weak signature is refused first, with its own message: Go's CheckSignatureFrom
	// rejects SHA-1 and MD5, so such a link would otherwise read as "not one chain".
	// A self-issued certificate (a root) may keep an old signature: nothing trusts it.
	for _, c := range certs {
		if !selfIssued(c) && !strongSignature(c.SignatureAlgorithm) {
			return nil, false, refuseWeak()
		}
	}
	signed := func(child, parent *x509.Certificate) bool { return child.CheckSignatureFrom(parent) == nil }
	issuer := make([]bool, n) // certs[i] signed some other certificate
	for i, parent := range certs {
		for j, child := range certs {
			if i != j && signed(child, parent) {
				issuer[i] = true
			}
		}
	}
	leafIdx := -1
	for i := range certs {
		if issuer[i] {
			continue
		}
		if leafIdx >= 0 {
			// Two certificates that signed nothing: not one chain.
			return nil, false, refuse(CodeChainNotChain, "The certificates don't form one chain. Each certificate must be signed by the next one, and yours must come first.")
		}
		leafIdx = i
	}
	if leafIdx < 0 {
		return nil, false, refuse(CodeChainNotChain, "The certificates don't form one chain. Each certificate must be signed by the next one, and yours must come first.")
	}
	used := make([]bool, n)
	used[leafIdx] = true
	order := []int{leafIdx}
	for cur := leafIdx; ; {
		next := -1
		for j := range certs {
			if !used[j] && signed(certs[cur], certs[j]) {
				next = j
				break
			}
		}
		if next < 0 {
			break
		}
		used[next] = true
		order = append(order, next)
		cur = next
	}
	if len(order) != n {
		return nil, false, refuse(CodeChainNotChain, "The certificates don't form one chain. Each certificate must be signed by the next one, and yours must come first.")
	}
	for k, idx := range order {
		c := certs[idx]
		if k == 0 && !strongSignature(c.SignatureAlgorithm) { // the leaf, even when self-signed
			return nil, false, refuseWeak()
		}
		ordered = append(ordered, c)
		if idx != k {
			reordered = true
		}
	}
	return ordered, reordered, nil
}

// rsaSizeOK is the one RSA size rule: 2048 to 8192 bits.
func rsaSizeOK(bits int) bool { return bits >= MinRSABits && bits <= MaxRSABits }

func selfIssued(c *x509.Certificate) bool { return bytes.Equal(c.RawSubject, c.RawIssuer) }

func refuseWeak() error {
	return refuse(CodeWeakSignature, "A certificate is signed with a weak algorithm (SHA-1 or MD5), which browsers refuse.")
}

func strongSignature(a x509.SignatureAlgorithm) bool {
	switch a {
	case x509.SHA256WithRSA, x509.SHA384WithRSA, x509.SHA512WithRSA,
		x509.SHA256WithRSAPSS, x509.SHA384WithRSAPSS, x509.SHA512WithRSAPSS,
		x509.ECDSAWithSHA256, x509.ECDSAWithSHA384, x509.ECDSAWithSHA512,
		x509.PureEd25519:
		return true
	}
	return false
}

// checkLeaf applies the checks on the leaf alone: type, strength, usage, name, dates.
func checkLeaf(leaf *x509.Certificate, domain string, now time.Time) error {
	if leaf.IsCA {
		return refuse(CodeLeafIsCA, "The first certificate is a certificate authority's, not a server certificate. Put your server certificate first.")
	}
	switch pk := leaf.PublicKey.(type) {
	case *rsa.PublicKey:
		if !rsaSizeOK(pk.N.BitLen()) {
			return refuse(CodeKeyWeak, "RSA keys must be %d to %d bits.", MinRSABits, MaxRSABits)
		}
	case *ecdsa.PublicKey:
		if pk.Curve != elliptic.P256() && pk.Curve != elliptic.P384() {
			return refuse(CodeKeyWeak, "ECDSA keys must use the P-256 or P-384 curve.")
		}
	default:
		return refuse(CodeKeyWeak, "Only RSA and ECDSA (P-256 or P-384) keys are supported.")
	}
	if len(leaf.ExtKeyUsage) > 0 || len(leaf.UnknownExtKeyUsage) > 0 {
		server := false
		for _, u := range leaf.ExtKeyUsage {
			server = server || u == x509.ExtKeyUsageServerAuth
		}
		if !server {
			return refuse(CodeUsage, "This certificate isn't meant for web servers (it has no server authentication usage).")
		}
	}
	// A wildcard must leave at least two labels: "*.com" would cover a whole public suffix.
	for _, n := range leaf.DNSNames {
		if strings.HasPrefix(n, "*.") && strings.Count(n[2:], ".") < 1 {
			return refuse(CodeWildcardBroad, "The certificate has a wildcard name that is too broad. A wildcard must stay under a full domain, such as *.example.com.")
		}
	}
	if domain == "" {
		if len(sanList(leaf)) == 0 {
			return refuse(CodeHostname, "The certificate names no domains, so no domain can use it.")
		}
	} else if err := leaf.VerifyHostname(domain); err != nil {
		sans := sanList(leaf)
		if len(sans) > 5 {
			sans = sans[:5]
		}
		if len(sans) == 0 {
			return refuse(CodeHostname, "The certificate doesn't cover %s. It names no domains.", domain)
		}
		return refuse(CodeHostname, "The certificate doesn't cover %s. It covers: %s.", domain, strings.Join(sans, ", "))
	}
	if leaf.NotBefore.After(now.Add(NotYetValidSlack)) {
		return refuse(CodeNotYetValid, "This certificate isn't valid yet. It starts on %s UTC.", leaf.NotBefore.UTC().Format("2006-01-02 15:04"))
	}
	if !leaf.NotAfter.After(now) {
		return refuse(CodeExpired, "This certificate expired on %s UTC.", leaf.NotAfter.UTC().Format("2006-01-02 15:04"))
	}
	return nil
}

// sanList returns the leaf's DNS names that are plain host names or wildcards, at most
// maxSANs. Anything with another character is dropped, so the list is safe to store
// and show.
func sanList(c *x509.Certificate) []string {
	var out []string
	for _, n := range c.DNSNames {
		if len(out) == maxSANs {
			break
		}
		if n == "" || len(n) > MaxNameLen || !plainSAN(n) {
			continue
		}
		out = append(out, strings.ToLower(n))
	}
	return out
}

func plainSAN(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '*' || c == '_') {
			return false
		}
	}
	return true
}

// issuerName is the leaf's issuer for display: the common name, else the first
// organisation, cleaned and cut. It is a label, never a trust decision (Origin
// recognition is by signature).
func issuerName(c *x509.Certificate) string {
	s := c.Issuer.CommonName
	if s == "" && len(c.Issuer.Organization) > 0 {
		s = c.Issuer.Organization[0]
	}
	if s = cleanText(s, maxIssuerRunes); s == "" {
		return "unknown"
	}
	return s
}

// cleanText is a small local copy of the rule agent.CleanText follows (internal/agent
// imports the proxy that will import this package, so it cannot be used here): invalid
// UTF-8, control, format and line-separator characters are dropped, and the result is at
// most max bytes, cut on a rune boundary.
func cleanText(s string, max int) string {
	var sb strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			continue
		}
		if sb.Len()+utf8.RuneLen(r) > max {
			break
		}
		sb.WriteRune(r)
	}
	return strings.TrimSpace(sb.String())
}

// IsRefusal reports whether err is a refused upload, and returns it.
func IsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r, true
	}
	return nil, false
}

// LeafFacts are the public facts of an uploaded chain's leaf: all an audit row keeps.
type LeafFacts struct {
	SHA256 string   `json:"sha256"`
	Issuer string   `json:"issuer"`
	SANs   []string `json:"sans"`
}

// Describe returns the leaf's fingerprint, issuer and names without validating
// anything (the audit row of a refused upload carries them too). ok is false when the
// chain cannot be parsed. It never echoes PEM.
func Describe(chainPEM []byte) (LeafFacts, bool) {
	if len(chainPEM) > MaxChainPEM {
		return LeafFacts{}, false
	}
	certs, err := parseChain(chainPEM)
	if err != nil || len(certs) == 0 {
		return LeafFacts{}, false
	}
	ordered, _, err := orderChain(certs)
	if err != nil {
		ordered = certs
	}
	leaf := ordered[0]
	return LeafFacts{SHA256: fingerprint(leaf), Issuer: issuerName(leaf), SANs: sanList(leaf)}, true
}

// ChainFacts are the public facts of a chain's leaf (certificates.inspect): no key,
// nothing stored.
type ChainFacts struct {
	SHA256           string
	Issuer           string
	SANs             []string
	NotBefore        time.Time
	NotAfter         time.Time
	CloudflareOrigin bool
}

// Inspect reads a chain alone (no key): the same size, PEM and chain-order rules as
// Validate, then the leaf's public facts. It checks nothing against the clock: the page
// shows the dates and Save refuses what Validate refuses. originRoots nil means the
// embedded Cloudflare roots.
func Inspect(chainPEM []byte, originRoots []*x509.Certificate) (*ChainFacts, error) {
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
	if leaf.IsCA {
		return nil, refuse(CodeLeafIsCA, "The first certificate is a certificate authority's, not a server certificate. Put your server certificate first.")
	}
	f := &ChainFacts{SHA256: fingerprint(leaf), Issuer: issuerName(leaf), SANs: sanList(leaf), NotBefore: leaf.NotBefore.UTC(), NotAfter: leaf.NotAfter.UTC()}
	roots := originRoots
	if roots == nil {
		roots = embeddedOriginRoots()
	}
	for _, c := range ordered {
		if signedByAny(c, roots) {
			f.CloudflareOrigin = true
			break
		}
	}
	return f, nil
}
