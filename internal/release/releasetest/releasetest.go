// Package releasetest makes throwaway keys and signatures for tests. Nothing here is
// linked into the binary, and no key made here is ever a release key.
package releasetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"testing"
)

// Key is a throwaway signing key and its public half.
type Key struct {
	Priv *ecdsa.PrivateKey
	// PublicPEM is the "PUBLIC KEY" PEM of the public key.
	PublicPEM []byte
}

// NewKey generates a P-256 key for one test.
func NewKey(t testing.TB) Key {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return Key{Priv: priv, PublicPEM: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})}
}

// Sign returns the DER signature over SHA-256 of manifest, as `openssl dgst -sha256 -sign` does.
func (k Key) Sign(t testing.TB, manifest []byte) []byte {
	t.Helper()
	h := sha256.Sum256(manifest)
	sig, err := ecdsa.SignASN1(rand.Reader, k.Priv, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return sig
}
