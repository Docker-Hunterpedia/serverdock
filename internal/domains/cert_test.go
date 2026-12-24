package domains

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func mustRefuse(t *testing.T, p Params, code string) *Refusal {
	t.Helper()
	v, err := Validate(p)
	if err == nil {
		t.Fatalf("accepted (%v), want refusal %s", v, code)
	}
	r, ok := IsRefusal(err)
	if !ok {
		t.Fatalf("error %T %v is not a *Refusal", err, err)
	}
	if code != "" && r.Code != code {
		t.Fatalf("refusal %s (%s), want %s", r.Code, r.Msg, code)
	}
	return r
}

func mustAccept(t *testing.T, p Params) *Validated {
	t.Helper()
	v, err := Validate(p)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	return v
}

func TestValidUploadIsAcceptedAndStoredCanonically(t *testing.T) {
	h := newHier(t, certOpt{})
	p := validParams(t, h, "www.example.com")
	// Messy but legal input: leading and trailing white space and CRLF line ends.
	p.ChainPEM = []byte("\n\n" + strings.ReplaceAll(string(p.ChainPEM), "\n", "\r\n") + "\n  \n")
	p.KeyPEM = []byte("  " + string(p.KeyPEM) + "\n\n")
	v := mustAccept(t, p)
	sum := sha256.Sum256(h.leaf.der)
	if v.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("fingerprint %s", v.SHA256)
	}
	if want := chainPEM(h.leaf, h.inter); v.ChainPEM != want {
		t.Errorf("the stored chain is not the canonical leaf-first text:\n%s", v.ChainPEM)
	}
	if v.Reordered || len(v.Warnings) != 0 || v.CloudflareOrigin {
		t.Errorf("%+v", v.Warnings)
	}
	if v.Issuer != "Test Intermediate" || len(v.SANs) != 1 || v.SANs[0] != "www.example.com" {
		t.Errorf("issuer %q sans %v", v.Issuer, v.SANs)
	}
	if !v.NotBefore.Equal(h.leaf.cert.NotBefore) || !v.NotAfter.Equal(h.leaf.cert.NotAfter) {
		t.Errorf("dates %v %v", v.NotBefore, v.NotAfter)
	}
	// The key is stored as one PKCS#8 block whatever form it arrived in, and still matches.
	b, rest := pem.Decode(v.KeyPEM())
	if b == nil || b.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("stored key block %v", b)
	}
	if _, err := CheckStructure([]byte(v.ChainPEM), v.KeyPEM()); err != nil {
		t.Errorf("the canonical form fails the agent's check: %v", err)
	}
	// A leaf alone, with no chain, is fine too (no check against system roots).
	p.ChainPEM = []byte(h.leaf.pemBlock())
	mustAccept(t, p)
}

func TestAcceptedKeyTypesAndForms(t *testing.T) {
	for _, kind := range []string{"ec256#k", "ec384#k", "rsa2048#k"} {
		leaf := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: kind})
		p := Params{Domain: "a.example.com", ChainPEM: []byte(leaf.pemBlock()), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
		forms := map[string][]byte{"pkcs8": []byte(keyPEM(t, leaf.key))}
		switch k := leaf.key.(type) {
		case *rsa.PrivateKey:
			forms["pkcs1"] = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
		case *ecdsa.PrivateKey:
			b, err := x509.MarshalECPrivateKey(k)
			if err != nil {
				t.Fatal(err)
			}
			forms["sec1"] = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
		}
		for name, kp := range forms {
			p.KeyPEM = kp
			if v := mustAccept(t, p); !bytes.HasPrefix(v.KeyPEM(), []byte("-----BEGIN PRIVATE KEY-----")) {
				t.Errorf("%s %s: stored key is not PKCS#8", kind, name)
			}
		}
	}
}

func TestUploadRefusesKeyThatDoesNotMatch(t *testing.T) {
	h := newHier(t, certOpt{})
	other := makeCert(t, certOpt{cn: "x.example.com", dns: []string{"x.example.com"}, keyKind: "ec256#other"})
	p := validParams(t, h, "www.example.com")
	// A key of the same type that belongs to nothing here, and a key of another type.
	for _, k := range []string{keyPEM(t, other.key), keyPEM(t, testKey(t, "ec384#other")), keyPEM(t, testKey(t, "rsa2048#other"))} {
		p.KeyPEM = []byte(k)
		r := mustRefuse(t, p, CodeKeyMismatch)
		if !strings.Contains(r.Msg, "doesn't match") {
			t.Errorf("message %q", r.Msg)
		}
	}
	// The key of the INTERMEDIATE is not the leaf's key either.
	p.KeyPEM = []byte(keyPEM(t, h.inter.key))
	mustRefuse(t, p, CodeKeyMismatch)
	// The same test through the agent's check.
	if _, err := CheckStructure(p.ChainPEM, p.KeyPEM); err == nil {
		t.Error("CheckStructure accepted a key that does not match the first certificate")
	}
	// The right key is accepted.
	p.KeyPEM = []byte(keyPEM(t, h.leaf.key))
	mustAccept(t, p)
}

func TestWildcardCoversOneLabelOnly(t *testing.T) {
	h := newHier(t, certOpt{cn: "*.example.com", dns: []string{"*.example.com"}})
	cases := []struct {
		domain string
		ok     bool
	}{
		{"www.example.com", true},
		{"app.example.com", true},
		{"a.b.example.com", false}, // two labels
		{"example.com", false},     // the apex is not covered by *.example.com
		{"www.example.org", false},
		{"xexample.com", false},
	}
	for _, c := range cases {
		p := validParams(t, h, c.domain)
		if c.ok {
			mustAccept(t, p)
		} else {
			mustRefuse(t, p, CodeHostname)
		}
	}
	// A wildcard that is not a whole label does not match.
	h2 := newHier(t, certOpt{cn: "w*.example.com", dns: []string{"w*.example.com"}})
	mustRefuse(t, validParams(t, h2, "www.example.com"), CodeHostname)
	// The refusal names what the certificate does cover, cleaned.
	r := mustRefuse(t, validParams(t, h, "a.b.example.com"), CodeHostname)
	if !strings.Contains(r.Msg, "*.example.com") {
		t.Errorf("message %q", r.Msg)
	}
	// A certificate with only a common name (no SAN) covers nothing.
	cn := newHier(t, certOpt{cn: "www.example.com", dns: []string{}})
	mustRefuse(t, validParams(t, cn, "www.example.com"), CodeHostname)
}

// Plan 0041: an upload for a wildcard domain must hold exactly that name.
func TestAWildcardDomainNeedsThatNameOnItsCertificate(t *testing.T) {
	if !Covers([]string{"*.example.com"}, "*.example.com") {
		t.Error("the name itself was refused")
	}
	for _, sans := range [][]string{{"shop.example.com", "example.com"}, {"*.shop.example.com"}, {"*.example.org"}} {
		if Covers(sans, "*.example.com") {
			t.Errorf("%v covers the wildcard", sans)
		}
	}
}

func TestWildcardOverAWholeSuffixRefused(t *testing.T) {
	for _, dns := range [][]string{{"*.com"}, {"*.com", "www.example.com"}, {"www.example.com", "*.co"}} {
		h := newHier(t, certOpt{cn: "www.example.com", dns: dns})
		mustRefuse(t, validParams(t, h, "www.example.com"), CodeWildcardBroad)
	}
	mustAccept(t, validParams(t, newHier(t, certOpt{dns: []string{"*.example.com", "www.example.com"}}), "www.example.com"))
	// Two labels remain: accepted (the plan's rule is "at least 2 labels").
	mustAccept(t, validParams(t, newHier(t, certOpt{dns: []string{"*.co.uk"}}), "a.co.uk"))
}

func TestValidatedRecordsItsDomain(t *testing.T) {
	v := mustAccept(t, validParams(t, newHier(t, certOpt{}), "www.example.com"))
	if v.Domain() != "www.example.com" {
		t.Errorf("%q", v.Domain())
	}
}

// originroots/ holds exactly the two roots and the README: a stray file fails the build.
func TestOriginRootsDirectoryHoldsOnlyTheTwoRoots(t *testing.T) {
	ents, err := os.ReadDir("originroots")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	want := "README.md origin_ca_ecc_root.pem origin_ca_rsa_root.pem"
	if strings.Join(names, " ") != want {
		t.Errorf("originroots/ holds %v, want %s", names, want)
	}
}

func TestUploadRefusesExpiredAndNotYetValid(t *testing.T) {
	now := testNowRef
	mk := func(nb, na time.Time) Params {
		return validParams(t, newHier(t, certOpt{notBefore: nb, notAfter: na}), "www.example.com")
	}
	mustRefuse(t, mk(now.Add(-48*time.Hour), now.Add(-time.Second)), CodeExpired)
	mustRefuse(t, mk(now.Add(-48*time.Hour), now), CodeExpired) // the instant it ends is already over
	mustAccept(t, mk(now.Add(-48*time.Hour), now.Add(30*24*time.Hour)))
	// Not valid yet: up to 5 minutes ahead is clock difference, more is refused.
	mustAccept(t, mk(now.Add(NotYetValidSlack), now.Add(90*24*time.Hour)))
	mustRefuse(t, mk(now.Add(NotYetValidSlack+time.Second), now.Add(90*24*time.Hour)), CodeNotYetValid)
	mustRefuse(t, mk(now.Add(24*time.Hour), now.Add(90*24*time.Hour)), CodeNotYetValid)
}

func TestUploadWarnsUnder14Days(t *testing.T) {
	now := testNowRef
	mk := func(left time.Duration) *Validated {
		return mustAccept(t, validParams(t, newHier(t, certOpt{notAfter: now.Add(left)}), "www.example.com"))
	}
	has := func(v *Validated, code string) bool {
		for _, w := range v.Warnings {
			if w.Code == code {
				return true
			}
		}
		return false
	}
	if v := mk(14*24*time.Hour + time.Minute); has(v, WarnExpiresSoon) {
		t.Errorf("a warning with 14 days and a minute left: %+v", v.Warnings)
	}
	if v := mk(14*24*time.Hour - time.Minute); !has(v, WarnExpiresSoon) {
		t.Error("no warning with just under 14 days left")
	}
	v := mk(3*24*time.Hour + time.Hour)
	if !has(v, WarnExpiresSoon) {
		t.Fatal("no warning with 3 days left")
	}
	for _, w := range v.Warnings {
		if w.Code == WarnExpiresSoon && !strings.Contains(w.Msg, "3 days") {
			t.Errorf("%q", w.Msg)
		}
	}
	// The warning never refuses.
	if v := mk(time.Hour); !has(v, WarnExpiresSoon) {
		t.Error("no warning with an hour left")
	}
}

func TestChainReorderedWhenLeafIsNotFirst(t *testing.T) {
	h := newHier(t, certOpt{})
	for name, order := range map[string][]issued{
		"leaf last":         {h.inter, h.root, h.leaf},
		"root first":        {h.root, h.inter, h.leaf},
		"middle first":      {h.inter, h.leaf, h.root},
		"intermediate only": {h.inter, h.leaf},
	} {
		p := validParams(t, h, "www.example.com")
		p.ChainPEM = []byte(chainPEM(order...))
		v := mustAccept(t, p)
		if !v.Reordered {
			t.Errorf("%s: not reported as reordered", name)
		}
		want := chainPEM(h.leaf, h.inter, h.root)
		if len(order) == 2 {
			want = chainPEM(h.leaf, h.inter)
		}
		if v.ChainPEM != want {
			t.Errorf("%s: wrong order stored", name)
		}
		found := false
		for _, w := range v.Warnings {
			found = found || w.Code == WarnReordered
		}
		if !found {
			t.Errorf("%s: no reorder warning", name)
		}
	}
	// Already in order: not reported.
	p := validParams(t, h, "www.example.com")
	p.ChainPEM = []byte(chainPEM(h.leaf, h.inter, h.root))
	if v := mustAccept(t, p); v.Reordered || len(v.Warnings) != 0 {
		t.Errorf("%+v", v.Warnings)
	}
}

func TestChainRefusedWhenALinkIsNotSigned(t *testing.T) {
	h := newHier(t, certOpt{})
	stranger := makeCert(t, certOpt{cn: "Other Root", isCA: true, keyKind: "ec256#stranger"})
	p := validParams(t, h, "www.example.com")
	// An unrelated certificate in the chain.
	p.ChainPEM = []byte(chainPEM(h.leaf, h.inter, stranger))
	mustRefuse(t, p, CodeChainNotChain)
	// The leaf's issuer is missing and another CA stands in.
	p.ChainPEM = []byte(chainPEM(h.leaf, stranger))
	mustRefuse(t, p, CodeChainNotChain)
	// Two server certificates.
	other := makeCert(t, certOpt{cn: "x.example.com", dns: []string{"x.example.com"}, parent: &h.inter, keyKind: "ec256#x"})
	p.ChainPEM = []byte(chainPEM(h.leaf, other, h.inter))
	mustRefuse(t, p, CodeChainNotChain)
	// A certificate with the right name but a different key than the one that signed the leaf.
	fakeInter := makeCert(t, certOpt{cn: "Test Intermediate", isCA: true, keyKind: "ec256#fakeinter", org: "Test Org"})
	p.ChainPEM = []byte(chainPEM(h.leaf, fakeInter))
	mustRefuse(t, p, CodeChainNotChain)
	// A leaf alone whose issuer is not present is fine: nothing says the chain must be complete.
	p.ChainPEM = []byte(chainPEM(h.leaf))
	mustAccept(t, p)
	// Not a chain at all: only CA certificates (the "leaf" is a CA).
	p.ChainPEM = []byte(chainPEM(h.inter, h.root))
	p.KeyPEM = []byte(keyPEM(t, h.inter.key))
	mustRefuse(t, p, CodeLeafIsCA)
	// The same certificate twice.
	p = validParams(t, h, "www.example.com")
	p.ChainPEM = []byte(chainPEM(h.leaf, h.leaf))
	mustRefuse(t, p, CodeDuplicateCert)
}

func TestLeafMustNotBeACAAndMustAllowServerAuth(t *testing.T) {
	ca := makeCert(t, certOpt{cn: "www.example.com", dns: []string{"www.example.com"}, isCA: true, keyKind: "ec256#caleaf"})
	p := Params{Domain: "www.example.com", ChainPEM: []byte(ca.pemBlock()), KeyPEM: []byte(keyPEM(t, ca.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
	mustRefuse(t, p, CodeLeafIsCA)
	for name, eku := range map[string][]x509.ExtKeyUsage{
		"client auth only": {x509.ExtKeyUsageClientAuth},
		"code signing":     {x509.ExtKeyUsageCodeSigning},
		"any usage only":   {x509.ExtKeyUsageAny},
	} {
		h := newHier(t, certOpt{eku: eku})
		if name == "any usage only" {
			// Plan: "its EKU includes server authentication or is absent": anyExtendedKeyUsage alone is refused too.
			mustRefuse(t, validParams(t, h, "www.example.com"), CodeUsage)
			continue
		}
		mustRefuse(t, validParams(t, h, "www.example.com"), CodeUsage)
	}
	mustAccept(t, validParams(t, newHier(t, certOpt{eku: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}), "www.example.com"))
	mustAccept(t, validParams(t, newHier(t, certOpt{eku: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}), "www.example.com"))
	mustAccept(t, validParams(t, newHier(t, certOpt{}), "www.example.com")) // no EKU at all
}

func TestWeakKeysAndSHA1Refused(t *testing.T) {
	// Weak keys: RSA 1024, ECDSA P-521, Ed25519.
	for _, kind := range []string{"rsa1024#w", "ec521#w", "ed25519#w"} {
		leaf := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: kind})
		p := Params{Domain: "a.example.com", ChainPEM: []byte(leaf.pemBlock()), KeyPEM: []byte(keyPEM(t, leaf.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
		mustRefuse(t, p, CodeKeyWeak)
	}
	// SHA-1 and MD5 signatures on the leaf (self-signed, and signed by a CA).
	// (Go will not sign with MD5, so MD5 is covered by the classifier test below.)
	for _, alg := range []x509.SignatureAlgorithm{x509.SHA1WithRSA} {
		leaf := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: "rsa2048#sha1", sigAlg: alg})
		p := Params{Domain: "a.example.com", ChainPEM: []byte(leaf.pemBlock()), KeyPEM: []byte(keyPEM(t, leaf.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
		mustRefuse(t, p, CodeWeakSignature)
		root := makeCert(t, certOpt{cn: "RSA Root", isCA: true, keyKind: "rsa2048#root"})
		weak := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: "rsa2048#sha1b", sigAlg: alg, parent: &root})
		p = Params{Domain: "a.example.com", ChainPEM: []byte(chainPEM(weak, root)), KeyPEM: []byte(keyPEM(t, weak.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
		mustRefuse(t, p, CodeWeakSignature)
	}
	// An old self-signed root with a SHA-1 signature at the top does not refuse a good chain.
	oldRoot := makeCert(t, certOpt{cn: "Old Root", isCA: true, keyKind: "rsa2048#oldroot", sigAlg: x509.SHA1WithRSA})
	good := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: "rsa2048#good", parent: &oldRoot})
	p := Params{Domain: "a.example.com", ChainPEM: []byte(chainPEM(good, oldRoot)), KeyPEM: []byte(keyPEM(t, good.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
	mustAccept(t, p)
	// A SHA-1 INTERMEDIATE is refused (its signature over the leaf is fine, its own is weak).
	root := makeCert(t, certOpt{cn: "RSA Root 2", isCA: true, keyKind: "rsa2048#root2"})
	inter := makeCert(t, certOpt{cn: "Weak Inter", isCA: true, keyKind: "rsa2048#inter2", sigAlg: x509.SHA1WithRSA, parent: &root})
	leaf := makeCert(t, certOpt{cn: "a.example.com", dns: []string{"a.example.com"}, keyKind: "rsa2048#leaf2", parent: &inter})
	p = Params{Domain: "a.example.com", ChainPEM: []byte(chainPEM(leaf, inter, root)), KeyPEM: []byte(keyPEM(t, leaf.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{}}
	mustRefuse(t, p, CodeWeakSignature)
	// The classifier behind it: only the modern algorithms pass.
	for alg, want := range map[x509.SignatureAlgorithm]bool{
		x509.MD2WithRSA: false, x509.MD5WithRSA: false, x509.SHA1WithRSA: false, x509.DSAWithSHA1: false, x509.DSAWithSHA256: false,
		x509.ECDSAWithSHA1: false, x509.UnknownSignatureAlgorithm: false,
		x509.SHA256WithRSA: true, x509.SHA384WithRSA: true, x509.SHA512WithRSA: true, x509.SHA256WithRSAPSS: true,
		x509.ECDSAWithSHA256: true, x509.ECDSAWithSHA384: true, x509.ECDSAWithSHA512: true, x509.PureEd25519: true,
	} {
		if strongSignature(alg) != want {
			t.Errorf("strongSignature(%v) = %v", alg, !want)
		}
	}
}

// The RSA size bounds, without generating a 8192-bit key (that takes tens of seconds): the
// one rule both the key and the leaf go through.
func TestRSASizeBounds(t *testing.T) {
	for bits, want := range map[int]bool{0: false, 1024: false, 2047: false, 2048: true, 3072: true, 4096: true, 8191: true, 8192: true, 8193: false, 16384: false} {
		if rsaSizeOK(bits) != want {
			t.Errorf("rsaSizeOK(%d) = %v", bits, !want)
		}
	}
}

func TestEncryptedKeyRefusedWithAPlainMessage(t *testing.T) {
	h := newHier(t, certOpt{})
	p := validParams(t, h, "www.example.com")
	der, err := x509.MarshalPKCS8PrivateKey(h.leaf.key)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", der, []byte("hunter2-secret"), x509.PEMCipherAES256) //nolint:staticcheck // the old format is exactly what an admin may paste
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string][]byte{
		"legacy Proc-Type": pem.EncodeToMemory(legacy),
		"PKCS#8 encrypted": pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der}),
		"headers by hand":  []byte("-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00112233445566778899AABBCCDDEEFF\n\nAAAA\n-----END RSA PRIVATE KEY-----\n"),
	}
	for name, kp := range forms {
		p.KeyPEM = kp
		r := mustRefuse(t, p, CodeKeyEncrypted)
		if !strings.Contains(r.Msg, "without a passphrase") || strings.Contains(r.Msg, "hunter2") {
			t.Errorf("%s: message %q", name, r.Msg)
		}
		if _, err := CheckStructure(p.ChainPEM, kp); err == nil {
			t.Errorf("%s: CheckStructure accepted an encrypted key", name)
		}
	}
}

func TestJunkBetweenPEMBlocksRefused(t *testing.T) {
	h := newHier(t, certOpt{})
	good := validParams(t, h, "www.example.com")
	leaf, inter, key := h.leaf.pemBlock(), h.inter.pemBlock(), string(good.KeyPEM)
	chains := map[string]string{
		"text before":            "Here is my certificate:\n" + leaf + inter,
		"text between":           leaf + "and the intermediate:\n" + inter,
		"text after":             leaf + inter + "thanks\n",
		"junk after the END":     strings.Replace(leaf, "-----END CERTIFICATE-----", "-----END CERTIFICATE----- extra", 1) + inter,
		"a BEGIN with no END":    leaf + "-----BEGIN CERTIFICATE-----\nAAAA\n",
		"a comment line":         "# comment\n" + leaf,
		"text on the BEGIN line": strings.Replace(leaf, "-----BEGIN CERTIFICATE-----", "x -----BEGIN CERTIFICATE-----", 1),
		"a header":               strings.Replace(leaf, "-----BEGIN CERTIFICATE-----\n", "-----BEGIN CERTIFICATE-----\nX-Note: hi\n\n", 1),
	}
	for name, c := range chains {
		p := good
		p.ChainPEM = []byte(c)
		r := mustRefuse(t, p, "")
		if r.Code != CodeJunk && r.Code != CodeNotCerts {
			t.Errorf("%s: refusal %s", name, r.Code)
		}
	}
	keys := map[string]string{
		"text before": "my key:\n" + key,
		"text after":  key + "\nthe end",
		"two blocks":  key + key,
		"a comment":   "# comment\n" + key,
	}
	for name, k := range keys {
		p := good
		p.KeyPEM = []byte(k)
		r := mustRefuse(t, p, "")
		if r.Code != CodeJunk && r.Code != CodeKeyShape {
			t.Errorf("%s: refusal %s", name, r.Code)
		}
	}
	// White space around and between blocks is fine (see TestValidUploadIsAcceptedAndStoredCanonically).
	p := good
	p.ChainPEM = []byte(leaf + "\n\n	 \n" + inter)
	mustAccept(t, p)
	// Swapped fields are told apart: a key in the certificate field, a certificate in the key field.
	p = good
	p.ChainPEM = []byte(key)
	mustRefuse(t, p, CodeNotCerts)
	p = good
	p.KeyPEM = []byte(leaf)
	mustRefuse(t, p, CodeKeyShape)
	for _, e := range []struct{ chain, key string }{{"", key}, {"  \n", key}, {leaf, ""}, {leaf, " \n"}} {
		p := good
		p.ChainPEM, p.KeyPEM = []byte(e.chain), []byte(e.key)
		mustRefuse(t, p, "")
	}
	// More than five certificates.
	six := ""
	for i := 0; i < 6; i++ {
		six += makeCert(t, certOpt{cn: fmt.Sprintf("c%d", i), isCA: true, keyKind: fmt.Sprintf("ec256#six%d", i)}).pemBlock()
	}
	p = good
	p.ChainPEM = []byte(six)
	mustRefuse(t, p, CodeTooManyCerts)
}

func TestSizeCapsCheckedBeforeParsing(t *testing.T) {
	h := newHier(t, certOpt{})
	good := validParams(t, h, "www.example.com")
	// Oversized junk gets the SIZE refusal, which proves the check came before any parsing.
	big := bytes.Repeat([]byte("A"), MaxChainPEM+1)
	p := good
	p.ChainPEM = big
	mustRefuse(t, p, CodeChainTooLarge)
	p = good
	p.KeyPEM = bytes.Repeat([]byte("B"), MaxKeyPEM+1)
	mustRefuse(t, p, CodeKeyTooLarge)
	// Oversized but PEM-shaped.
	p = good
	p.ChainPEM = []byte(strings.Repeat(h.leaf.pemBlock(), 200))
	mustRefuse(t, p, CodeChainTooLarge)
	// The limits themselves are accepted by the size check (a PEM padded with white space to exactly the cap).
	p = good
	p.ChainPEM = append(append([]byte{}, good.ChainPEM...), bytes.Repeat([]byte(" "), MaxChainPEM-len(good.ChainPEM))...)
	if len(p.ChainPEM) != MaxChainPEM {
		t.Fatal("setup")
	}
	mustAccept(t, p)
	p.KeyPEM = append(append([]byte{}, good.KeyPEM...), bytes.Repeat([]byte("\n"), MaxKeyPEM-len(good.KeyPEM))...)
	mustAccept(t, p)
	p.ChainPEM = append(p.ChainPEM, ' ')
	mustRefuse(t, p, CodeChainTooLarge)
	// The agent's check has the same caps.
	if _, err := CheckStructure(big, good.KeyPEM); err == nil {
		t.Error("CheckStructure took an oversized chain")
	}
	if _, err := CheckStructure(good.ChainPEM, bytes.Repeat([]byte("B"), MaxKeyPEM+1)); err == nil {
		t.Error("CheckStructure took an oversized key")
	}
}

func TestBadDomainIsRefusedNotMatched(t *testing.T) {
	h := newHier(t, certOpt{})
	for _, d := range []string{"", "WWW.example.com", "www.example.com.", "www.example.com:443", "*.example.com", "1.2.3.4", "[::1]", "bücher.de", "a b.com"} {
		p := validParams(t, h, d)
		mustRefuse(t, p, CodeBadDomain)
	}
}

func TestCloudflareOriginRecognisedOnlyBySignature(t *testing.T) {
	// A stand-in for Cloudflare's root, with a made-up key: the test injects it as the
	// "embedded" root, so a leaf signed by it is recognised.
	cfRoot := makeCert(t, certOpt{cn: "CloudFlare Origin SSL Certificate Authority", org: "CloudFlare, Inc.", isCA: true, keyKind: "rsa2048#cfroot"})
	origin := makeCert(t, certOpt{cn: "origin", dns: []string{"www.example.com"}, parent: &cfRoot, keyKind: "ec256#origin"})
	p := Params{Domain: "www.example.com", ChainPEM: []byte(origin.pemBlock()), KeyPEM: []byte(keyPEM(t, origin.key)), Now: testNowRef}

	p.OriginRoots = []*x509.Certificate{cfRoot.cert}
	if v := mustAccept(t, p); !v.CloudflareOrigin {
		t.Error("a leaf signed by an Origin CA root is not recognised")
	}
	// With the chain carrying the root as well: still recognised (and reordered if needed).
	p.ChainPEM = []byte(chainPEM(cfRoot, origin))
	if v := mustAccept(t, p); !v.CloudflareOrigin {
		t.Error("not recognised with the root in the chain")
	}

	// An impostor: Cloudflare's names, a different key. It must not be recognised, however
	// it describes itself.
	impostor := makeCert(t, certOpt{cn: "CloudFlare Origin SSL Certificate Authority", org: "CloudFlare, Inc.", isCA: true, keyKind: "rsa2048#impostor"})
	fake := makeCert(t, certOpt{cn: "origin", dns: []string{"www.example.com"}, parent: &impostor, keyKind: "ec256#fake", org: "CloudFlare, Inc."})
	for name, roots := range map[string][]*x509.Certificate{"the injected root": {cfRoot.cert}, "the embedded roots": nil, "no roots": {}} {
		q := Params{Domain: "www.example.com", ChainPEM: []byte(fake.pemBlock()), KeyPEM: []byte(keyPEM(t, fake.key)), Now: testNowRef, OriginRoots: roots}
		if v := mustAccept(t, q); v.CloudflareOrigin {
			t.Errorf("%s: an impostor with Cloudflare's names was recognised", name)
		}
	}
	// The issuer text the uploader controls changes nothing either way.
	liar := makeCert(t, certOpt{cn: "origin", dns: []string{"www.example.com"}, parent: &impostor, keyKind: "ec256#liar", org: "Cloudflare Origin CA"})
	q := Params{Domain: "www.example.com", ChainPEM: []byte(liar.pemBlock()), KeyPEM: []byte(keyPEM(t, liar.key)), Now: testNowRef}
	if v := mustAccept(t, q); v.CloudflareOrigin {
		t.Error("recognised by issuer text")
	}
	// An ordinary certificate is not an Origin certificate.
	h := newHier(t, certOpt{})
	q = validParams(t, h, "www.example.com")
	q.OriginRoots = []*x509.Certificate{cfRoot.cert}
	if v := mustAccept(t, q); v.CloudflareOrigin {
		t.Error("an ordinary chain was recognised")
	}
	// The signature is all that counts: the root's own dates are never looked at.
	old := makeCert(t, certOpt{cn: "Old Origin Root", isCA: true, keyKind: "rsa2048#oldcf", notBefore: testNowRef.Add(-10 * 365 * 24 * time.Hour), notAfter: testNowRef.Add(-24 * time.Hour)})
	lf := makeCert(t, certOpt{cn: "origin", dns: []string{"www.example.com"}, parent: &old, keyKind: "ec256#oldleaf"})
	q = Params{Domain: "www.example.com", ChainPEM: []byte(lf.pemBlock()), KeyPEM: []byte(keyPEM(t, lf.key)), Now: testNowRef, OriginRoots: []*x509.Certificate{old.cert}}
	if v := mustAccept(t, q); !v.CloudflareOrigin {
		t.Error("an expired root stops recognition")
	}
}

// The embedded roots are exactly the two files Cloudflare publishes: a changed file
// fails here until originroots/README.md and this table are updated together.
func TestEmbeddedOriginRootsAreTheCloudflareOnes(t *testing.T) {
	roots := EmbeddedOriginRoots()
	if len(roots) != 2 {
		t.Fatalf("%d embedded roots", len(roots))
	}
	want := map[string]string{
		"d3c7e85c91707fc0a12abc5d88266747aa4fa8e7b162f633ffb3c9d989947620": "CloudFlare Origin SSL Certificate Authority",
		"aa63697a22764b67b2134ce14cb5690ea336940b93986113f49545917832d80d": "CloudFlare Origin SSL ECC Certificate Authority",
	}
	for _, r := range roots {
		sum := sha256.Sum256(r.Raw)
		ou, ok := want[hex.EncodeToString(sum[:])]
		if !ok {
			t.Errorf("unexpected root %x", sum)
			continue
		}
		delete(want, hex.EncodeToString(sum[:]))
		if len(r.Subject.OrganizationalUnit) != 1 || r.Subject.OrganizationalUnit[0] != ou || !r.IsCA || !bytes.Equal(r.RawSubject, r.RawIssuer) {
			t.Errorf("root %v: OU %v CA %v", ou, r.Subject.OrganizationalUnit, r.IsCA)
		}
		if err := r.CheckSignatureFrom(r); err != nil {
			t.Errorf("%s does not verify its own signature: %v", ou, err)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing %v", want)
	}
	// A leaf made by some other CA is not signed by them (a sanity check of signedByAny).
	h := newHier(t, certOpt{})
	if signedByAny(h.leaf.cert, roots) || signedByAny(h.inter.cert, roots) {
		t.Error("an unrelated certificate is signed by the embedded roots")
	}
	if !signedByAny(roots[0], roots[:1]) {
		t.Error("a root does not verify against itself")
	}
}

var b64Run = regexp.MustCompile(`[A-Za-z0-9+/=]{16,}`)

// echoes returns a reason when msg repeats part of any input: a base64 run of 16 or more
// characters, a PEM marker, or the sentinel text.
func echoes(msg string, inputs ...[]byte) string {
	if strings.Contains(msg, "-----") || strings.Contains(msg, "BEGIN") || strings.Contains(msg, "PRIVATE KEY") {
		return "a PEM marker"
	}
	for _, in := range inputs {
		for _, run := range b64Run.FindAll(in, -1) {
			if strings.Contains(msg, string(run[:16])) {
				return "a run of the input (" + string(run[:16]) + ")"
			}
		}
		if strings.Contains(msg, "SENTINEL") {
			return "the sentinel"
		}
	}
	return ""
}

func TestRefusalsNeverEchoPEM(t *testing.T) {
	h := newHier(t, certOpt{})
	good := validParams(t, h, "www.example.com")
	leaf, key := h.leaf.pemBlock(), string(good.KeyPEM)
	// A marker inside the key body would be echoed by a careless parser error.
	enc, err := x509.EncryptPEMBlock(rand.Reader, "EC PRIVATE KEY", []byte("SENTINEL-key-bytes"), []byte("pw"), x509.PEMCipherAES128) //nolint:staticcheck
	if err != nil {
		t.Fatal(err)
	}
	garbage := base64.StdEncoding.EncodeToString([]byte("SENTINEL-garbage-that-is-not-der-at-all-0123456789"))
	cases := map[string]Params{
		"junk text in the chain":     {Domain: "www.example.com", ChainPEM: []byte("SENTINEL-text\n" + leaf), KeyPEM: good.KeyPEM},
		"junk text in the key":       {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte("SENTINEL-text\n" + key)},
		"garbage certificate":        {Domain: "www.example.com", ChainPEM: []byte("-----BEGIN CERTIFICATE-----\n" + garbage + "\n-----END CERTIFICATE-----\n"), KeyPEM: good.KeyPEM},
		"garbage key":                {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte("-----BEGIN PRIVATE KEY-----\n" + garbage + "\n-----END PRIVATE KEY-----\n")},
		"garbage RSA key":            {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte("-----BEGIN RSA PRIVATE KEY-----\n" + garbage + "\n-----END RSA PRIVATE KEY-----\n")},
		"garbage EC key":             {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte("-----BEGIN EC PRIVATE KEY-----\n" + garbage + "\n-----END EC PRIVATE KEY-----\n")},
		"encrypted key":              {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: pem.EncodeToMemory(enc)},
		"key of another certificate": {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte(keyPEM(t, testKey(t, "ec256#echo")))},
		"key in the chain field":     {Domain: "www.example.com", ChainPEM: good.KeyPEM, KeyPEM: good.KeyPEM},
		"certificate in key field":   {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte(leaf)},
		"wrong name":                 {Domain: "other.example.com", ChainPEM: good.ChainPEM, KeyPEM: good.KeyPEM},
		"oversized chain":            {Domain: "www.example.com", ChainPEM: bytes.Repeat([]byte(leaf), 200), KeyPEM: good.KeyPEM},
		"oversized key":              {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: bytes.Repeat([]byte(key), 200)},
		"two keys":                   {Domain: "www.example.com", ChainPEM: good.ChainPEM, KeyPEM: []byte(key + key)},
	}
	for name, p := range cases {
		p.Now = testNowRef
		p.OriginRoots = []*x509.Certificate{}
		_, err := Validate(p)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if why := echoes(err.Error(), p.ChainPEM, p.KeyPEM); why != "" {
			t.Errorf("%s: the refusal echoes %s: %q", name, why, err.Error())
		}
		_, serr := CheckStructure(p.ChainPEM, p.KeyPEM)
		if serr != nil {
			if why := echoes(serr.Error(), p.ChainPEM, p.KeyPEM); why != "" {
				t.Errorf("%s: CheckStructure echoes %s: %q", name, why, serr.Error())
			}
		}
	}
	// And the accepted value never prints its key.
	v := mustAccept(t, good)
	for _, s := range []string{fmt.Sprint(v), fmt.Sprintf("%v", *v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", *v), fmt.Sprintf("%s", v)} {
		if strings.Contains(s, "PRIVATE") || strings.Contains(s, "BEGIN") || !strings.Contains(s, v.SHA256) {
			t.Errorf("formatted value: %q", s)
		}
	}
}

func TestCheckStructureIsStructureOnly(t *testing.T) {
	// Expired, wrong name, weak leaf signature chain order: none matters to the agent.
	h := newHier(t, certOpt{notBefore: testNowRef.Add(-10 * 24 * time.Hour), notAfter: testNowRef.Add(-time.Hour)})
	chain := []byte(chainPEM(h.leaf, h.inter))
	st, err := CheckStructure(chain, []byte(keyPEM(t, h.leaf.key)))
	if err != nil || st.Certs != 2 || st.SHA256 == "" {
		t.Fatalf("%+v %v", st, err)
	}
	// Not reordered: a chain whose first certificate is not the key's is a mismatch, not fixed up.
	if _, err := CheckStructure([]byte(chainPEM(h.inter, h.leaf)), []byte(keyPEM(t, h.leaf.key))); err == nil {
		t.Error("the agent accepted a chain whose first certificate does not match the key")
	}
	// Structure refusals still apply.
	for _, c := range []struct{ chain, key string }{
		{"junk", keyPEM(t, h.leaf.key)}, {string(chain), "junk"}, {string(chain), ""}, {"", keyPEM(t, h.leaf.key)},
		{string(chain), keyPEM(t, testKey(t, "rsa1024"))},
	} {
		if _, err := CheckStructure([]byte(c.chain), []byte(c.key)); err == nil {
			t.Errorf("accepted %q / %.20q", c.chain, c.key)
		}
	}
}

// FuzzCertUpload feeds both processes' entry points. Whatever the bytes: no panic, only
// *Refusal errors, no echo of the input, and an accepted value is canonical.
func FuzzCertUpload(f *testing.F) {
	h := newHier(f, certOpt{})
	good := validParams(f, h, "www.example.com")
	other := keyPEM(f, testKey(f, "ec256#fuzzother"))
	rsaLeaf := makeCert(f, certOpt{cn: "www.example.com", dns: []string{"www.example.com"}, keyKind: "rsa2048#fuzzrsa"})
	pk1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey(f, "rsa2048#fuzzrsa").(*rsa.PrivateKey))})
	f.Add(good.ChainPEM, good.KeyPEM, "www.example.com")
	f.Add([]byte(chainPEM(h.leaf)), good.KeyPEM, "www.example.com")
	f.Add([]byte(chainPEM(h.root, h.inter, h.leaf)), good.KeyPEM, "www.example.com")
	f.Add(good.ChainPEM, []byte(other), "www.example.com")
	f.Add(good.ChainPEM, good.KeyPEM, "other.example.com")
	f.Add([]byte(rsaLeaf.pemBlock()), pk1, "www.example.com")
	f.Add([]byte("junk\n"+string(good.ChainPEM)), good.KeyPEM, "www.example.com")
	f.Add(good.ChainPEM[:len(good.ChainPEM)/2], good.KeyPEM, "www.example.com")
	f.Add(good.ChainPEM, good.KeyPEM[:len(good.KeyPEM)/2], "www.example.com")
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"), []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), "a.example.com")
	f.Add([]byte(""), []byte(""), "")
	f.Add(good.ChainPEM, []byte("-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\nAAAA\n-----END RSA PRIVATE KEY-----\n"), "www.example.com")
	f.Fuzz(func(t *testing.T, chain, key []byte, domain string) {
		check := func(where string, err error) {
			if err == nil {
				return
			}
			r, ok := IsRefusal(err)
			if !ok {
				t.Fatalf("%s: error %T %v is not a *Refusal", where, err, err)
			}
			if why := echoes(r.Msg, chain, key); why != "" && !strings.Contains(string(chain)+string(key), r.Msg) {
				// A cleaned SAN may legitimately repeat a name that is also plain text in the input; the
				// check is for runs of 16 base64 characters, which a SAN list never produces from base64.
				t.Fatalf("%s: the refusal echoes %s: %q", where, why, r.Msg)
			}
		}
		v, err := Validate(Params{Domain: domain, ChainPEM: chain, KeyPEM: key, Now: testNowRef, OriginRoots: []*x509.Certificate{}})
		check("Validate", err)
		if err == nil {
			if v.SHA256 == "" || v.Issuer == "" || len(v.SANs) > maxSANs || !strings.HasPrefix(v.ChainPEM, "-----BEGIN CERTIFICATE-----") {
				t.Fatalf("accepted a bad value: %v", v)
			}
			// What was accepted is accepted again in its canonical form, by both checks.
			v2, err := Validate(Params{Domain: domain, ChainPEM: []byte(v.ChainPEM), KeyPEM: v.KeyPEM(), Now: testNowRef, OriginRoots: []*x509.Certificate{}})
			if err != nil || v2.ChainPEM != v.ChainPEM || v2.SHA256 != v.SHA256 || v2.Reordered {
				t.Fatalf("the canonical form is not stable: %v", err)
			}
			if _, err := CheckStructure([]byte(v.ChainPEM), v.KeyPEM()); err != nil {
				t.Fatalf("the agent refuses what the control plane accepted: %v", err)
			}
		}
		_, err = CheckStructure(chain, key)
		check("CheckStructure", err)
	})
}

// The stored form is the re-encoded chain: its cap is checked after the re-encoding,
// so the agent never refuses what the control plane accepted (security L3).
func TestCanonicalChainOverTheCapIsRefusedByTheValidator(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var names []string
	for i := 0; len(names) < 900; i++ {
		names = append(names, fmt.Sprintf("n%05d.example-filler-domain.com", i))
	}
	names[0] = "up.example.com"
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "x"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(90 * 24 * time.Hour), DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	var chain []byte
	for n := 600; n <= 900; n += 4 {
		tpl.DNSNames = names[:n]
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
		if err != nil {
			t.Fatal(err)
		}
		one := []byte("-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString(der) + "\n-----END CERTIFICATE-----\n") // one long line
		kb, _ := x509.MarshalPKCS8PrivateKey(k)
		key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
		v, err := Validate(Params{Domain: "up.example.com", ChainPEM: one, KeyPEM: key, Now: time.Now()})
		if err != nil {
			continue
		}
		chain = []byte(v.ChainPEM)
		// Whatever the validator accepts, the agent's re-check accepts.
		if _, err := CheckStructure(chain, v.KeyPEM()); err != nil {
			t.Fatalf("n=%d: validated, but the agent refuses the stored form (%d bytes): %v", n, len(chain), err)
		}
		if len(chain) > MaxChainPEM {
			t.Fatalf("n=%d: the stored chain is %d bytes, over the cap", n, len(chain))
		}
	}
	if chain == nil {
		t.Fatal("no certificate was accepted: the test does not reach the cap")
	}
}
