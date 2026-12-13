// Package webauthntest is a software authenticator for tests: it makes the
// registration and assertion responses a browser would send for a passkey
// (plan 0013), with knobs to break each check. Only tests import it.
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
)

// Key is one passkey held by the software authenticator.
type Key struct {
	CredID     []byte
	UserHandle []byte
	Alg        int
	Counter    uint32
	signer     crypto.Signer
}

// NewES256 makes a P-256 passkey with a random credential id.
func NewES256() *Key {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &Key{CredID: id, Alg: -7, signer: k}
}

// NewEd25519 makes an Ed25519 passkey with a random credential id.
func NewEd25519() *Key {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &Key{CredID: id, Alg: -8, signer: k}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Flags of the authenticator data.
const (
	UP = 0x01
	UV = 0x04
	BE = 0x08
	AT = 0x40
)

// Opts change what the authenticator claims.
type Opts struct {
	Type   string // default webauthn.create / webauthn.get
	Origin string
	RPID   string
	Flags  byte // default UP|UV (|AT for create)
	// Counter overrides the key's counter for this response (the key's own counter
	// is incremented first unless KeepCounter).
	Counter     *uint32
	KeepCounter bool
}

func (k *Key) authData(rpID string, flags byte, counter uint32, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, counter)
	if attested {
		b = append(b, make([]byte, 16)...) // AAGUID zero
		b = binary.BigEndian.AppendUint16(b, uint16(len(k.CredID)))
		b = append(b, k.CredID...)
		b = append(b, 0xa0) // a stand-in for the COSE key (the server reads SPKI instead)
	}
	return b
}

func clientData(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

// Registration is the JSON the SPA sends as auth.passkey_register's response.
type Registration struct {
	CredentialID      string   `json:"credential_id"`
	ClientDataJSON    string   `json:"client_data_json"`
	AuthenticatorData string   `json:"authenticator_data"`
	PublicKey         string   `json:"public_key"`
	Algorithm         int      `json:"algorithm"`
	Transports        []string `json:"transports,omitempty"`
	AttestationObject string   `json:"attestation_object,omitempty"`
}

// RegisterAttestationOnly answers a creation challenge the way a passkey provider
// that runs as a browser extension does: only an attestation object ("none" format,
// empty statement, a real COSE key, a non-zero AAGUID, backup flags set) and no
// separate key, authenticator data or algorithm.
func (k *Key) RegisterAttestationOnly(challenge string, o Opts) Registration {
	flags := o.Flags
	if flags == 0 {
		flags = UP | UV | BE | 0x10 | AT
	}
	ad := k.authData(o.RPID, flags, k.Counter, true)
	// Replace the stand-in key with the real COSE key, and set an AAGUID.
	ad = append(ad[:len(ad)-1], k.coseKey()...)
	for i := 0; i < 16; i++ {
		ad[37+i] = byte(0xb0 + i)
	}
	obj := []byte{0xa3}
	obj = append(obj, cborText("fmt")...)
	obj = append(obj, cborText("none")...)
	obj = append(obj, cborText("attStmt")...)
	obj = append(obj, 0xa0)
	obj = append(obj, cborText("authData")...)
	obj = append(obj, cborBytes(ad)...)
	return Registration{CredentialID: b64(k.CredID), ClientDataJSON: b64(clientData("webauthn.create", challenge, o.Origin)),
		AttestationObject: b64(obj), Transports: []string{"internal", "hybrid"}}
}

func cborHead(major byte, n int) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	default:
		return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
	}
}
func cborText(s string) []byte  { return append(cborHead(3, len(s)), s...) }
func cborBytes(b []byte) []byte { return append(cborHead(2, len(b)), b...) }
func cborInt(n int) []byte {
	if n >= 0 {
		return cborHead(0, n)
	}
	return cborHead(1, -1-n)
}

// coseKey encodes the public key as a COSE_Key (RFC 9052).
func (k *Key) coseKey() []byte {
	var b []byte
	switch p := k.signer.Public().(type) {
	case *ecdsa.PublicKey:
		b = []byte{0xa5}
		b = append(b, cborInt(1)...)
		b = append(b, cborInt(2)...)
		b = append(b, cborInt(3)...)
		b = append(b, cborInt(-7)...)
		b = append(b, cborInt(-1)...)
		b = append(b, cborInt(1)...)
		b = append(b, cborInt(-2)...)
		b = append(b, cborBytes(p.X.FillBytes(make([]byte, 32)))...)
		b = append(b, cborInt(-3)...)
		b = append(b, cborBytes(p.Y.FillBytes(make([]byte, 32)))...)
	case ed25519.PublicKey:
		b = []byte{0xa4}
		b = append(b, cborInt(1)...)
		b = append(b, cborInt(1)...)
		b = append(b, cborInt(3)...)
		b = append(b, cborInt(-8)...)
		b = append(b, cborInt(-1)...)
		b = append(b, cborInt(6)...)
		b = append(b, cborInt(-2)...)
		b = append(b, cborBytes(p)...)
	}
	return b
}

// Register answers a creation challenge.
func (k *Key) Register(challenge string, o Opts) Registration {
	typ := o.Type
	if typ == "" {
		typ = "webauthn.create"
	}
	flags := o.Flags
	if flags == 0 {
		flags = UP | UV | AT
	}
	spki, _ := x509.MarshalPKIXPublicKey(k.signer.Public())
	return Registration{CredentialID: b64(k.CredID), ClientDataJSON: b64(clientData(typ, challenge, o.Origin)),
		AuthenticatorData: b64(k.authData(o.RPID, flags, k.Counter, true)), PublicKey: b64(spki), Algorithm: k.Alg, Transports: []string{"internal", "bogus"}}
}

// Assertion is the JSON the SPA sends for a passkey sign-in.
type Assertion struct {
	CredentialID      string `json:"credential_id"`
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"user_handle,omitempty"`
}

// Assert answers a request challenge.
func (k *Key) Assert(challenge string, o Opts) Assertion {
	typ := o.Type
	if typ == "" {
		typ = "webauthn.get"
	}
	flags := o.Flags
	if flags == 0 {
		flags = UP | UV
	}
	if !o.KeepCounter {
		k.Counter++
	}
	c := k.Counter
	if o.Counter != nil {
		c = *o.Counter
	}
	ad := k.authData(o.RPID, flags, c, false)
	cd := clientData(typ, challenge, o.Origin)
	cdh := sha256.Sum256(cd)
	msg := append(append([]byte{}, ad...), cdh[:]...)
	var sig []byte
	switch s := k.signer.(type) {
	case ed25519.PrivateKey:
		sig = ed25519.Sign(s, msg)
	default:
		d := sha256.Sum256(msg)
		sig, _ = k.signer.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	a := Assertion{CredentialID: b64(k.CredID), ClientDataJSON: b64(cd), AuthenticatorData: b64(ad), Signature: b64(sig)}
	if k.UserHandle != nil {
		a.UserHandle = b64(k.UserHandle)
	}
	return a
}
