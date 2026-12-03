package domains

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"sync"
	"testing"
	"time"
)

// Test certificates are made in memory with the standard library. Keys are made once
// per process (RSA 2048 takes a moment) and reused.

var (
	keyMu    sync.Mutex
	keyCache = map[string]crypto.Signer{}
	serialN  int64
)

// testKey returns a cached key: "ec256", "ec384", "ec521", "rsa2048", "rsa1024", "ed25519",
// each with an optional "#n" suffix for a second distinct key of the same kind.
func testKey(t testing.TB, kind string) crypto.Signer {
	t.Helper()
	keyMu.Lock()
	defer keyMu.Unlock()
	if k, ok := keyCache[kind]; ok {
		return k
	}
	base := kind
	for i := 0; i < len(kind); i++ {
		if kind[i] == '#' {
			base = kind[:i]
		}
	}
	var k crypto.Signer
	var err error
	switch base {
	case "ec256":
		k, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ec384":
		k, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case "ec521":
		k, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case "rsa2048":
		k, err = rsa.GenerateKey(rand.Reader, 2048)
	case "rsa1024":
		k, err = rsa.GenerateKey(rand.Reader, 1024)
	case "ed25519":
		_, k, err = ed25519.GenerateKey(rand.Reader)
	default:
		t.Fatalf("unknown key kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	keyCache[kind] = k
	return k
}

// issued is a made certificate with its key.
type issued struct {
	cert *x509.Certificate
	key  crypto.Signer
	der  []byte
}

func (i issued) pemBlock() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: i.der}))
}

type certOpt struct {
	cn        string
	dns       []string
	isCA      bool
	notBefore time.Time
	notAfter  time.Time
	eku       []x509.ExtKeyUsage
	keyKind   string
	sigAlg    x509.SignatureAlgorithm
	parent    *issued // nil: self-signed
	org       string
	noBasic   bool
}

var testNowRef = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func makeCert(t testing.TB, o certOpt) issued {
	t.Helper()
	if o.keyKind == "" {
		o.keyKind = "ec256"
	}
	if o.notBefore.IsZero() {
		o.notBefore = testNowRef.Add(-24 * time.Hour)
	}
	if o.notAfter.IsZero() {
		o.notAfter = testNowRef.Add(365 * 24 * time.Hour)
	}
	key := testKey(t, o.keyKind)
	keyMu.Lock()
	serialN++
	sn := serialN
	keyMu.Unlock()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(sn + 1000),
		Subject:      pkix.Name{CommonName: o.cn},
		NotBefore:    o.notBefore,
		NotAfter:     o.notAfter,
		DNSNames:     o.dns,
		ExtKeyUsage:  o.eku,
	}
	if o.org != "" {
		tpl.Subject.Organization = []string{o.org}
	}
	if o.isCA {
		tpl.IsCA = true
		tpl.BasicConstraintsValid = true
		tpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	} else if !o.noBasic {
		tpl.BasicConstraintsValid = true
		tpl.KeyUsage = x509.KeyUsageDigitalSignature
	}
	tpl.SignatureAlgorithm = o.sigAlg
	parentCert, parentKey := tpl, key
	if o.parent != nil {
		parentCert, parentKey = o.parent.cert, o.parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parentCert, key.Public(), parentKey)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return issued{cert: c, key: key, der: der}
}

func keyPEM(t testing.TB, k crypto.Signer) string {
	t.Helper()
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
}

func chainPEM(cs ...issued) string {
	s := ""
	for _, c := range cs {
		s += c.pemBlock()
	}
	return s
}

// A reusable three-level hierarchy: root -> intermediate -> leaf for www.example.com.
type hier struct {
	root, inter, leaf issued
}

func newHier(t testing.TB, leafOpt certOpt) hier {
	t.Helper()
	root := makeCert(t, certOpt{cn: "Test Root", isCA: true, keyKind: "ec384", org: "Test Org"})
	inter := makeCert(t, certOpt{cn: "Test Intermediate", isCA: true, keyKind: "ec256#inter", parent: &root, org: "Test Org"})
	if leafOpt.cn == "" {
		leafOpt.cn = "www.example.com"
	}
	if leafOpt.dns == nil {
		leafOpt.dns = []string{"www.example.com"}
	}
	leafOpt.parent = &inter
	if leafOpt.keyKind == "" {
		leafOpt.keyKind = "ec256#leaf"
	}
	leaf := makeCert(t, leafOpt)
	return hier{root: root, inter: inter, leaf: leaf}
}

func validParams(t testing.TB, h hier, domain string) Params {
	t.Helper()
	return Params{
		Domain:      domain,
		ChainPEM:    []byte(chainPEM(h.leaf, h.inter)),
		KeyPEM:      []byte(keyPEM(t, h.leaf.key)),
		Now:         testNowRef,
		OriginRoots: []*x509.Certificate{}, // none: nothing is an Origin certificate unless a test says so
	}
}
