package auth

// Reading a registration from the attestation object (plan 0013). Browsers expose
// the authenticator data and the SPKI key as getters, but passkey providers that
// run as browser extensions (password managers) often replace the response object
// and give only attestationObject. This file extracts the same two values from it:
// a minimal, bounded CBOR reader, then the COSE key to SPKI. The attestation
// statement is skipped, never verified (attestation is "none", ADR 0020); every
// other check stays in verifyRegistration.

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"errors"
	"math/big"
)

const (
	maxAttestationObject = 8 << 10
	maxCBORDepth         = 6
	maxCBORItems         = 256
)

var errCBOR = errors.New("auth: malformed CBOR")

// cborReader decodes definite-length CBOR into int64, []byte, string, []any,
// map[any]any (integer and text keys only), bool and nil.
type cborReader struct {
	b     []byte
	pos   int
	items int
}

func (r *cborReader) head() (major byte, arg uint64, err error) {
	if r.pos >= len(r.b) {
		return 0, 0, errCBOR
	}
	ib := r.b[r.pos]
	r.pos++
	major, info := ib>>5, ib&0x1f
	switch {
	case info < 24:
		return major, uint64(info), nil
	case info > 27:
		return 0, 0, errCBOR // indefinite lengths and reserved values
	}
	n := 1 << (info - 24)
	if len(r.b)-r.pos < n {
		return 0, 0, errCBOR
	}
	for i := 0; i < n; i++ {
		arg = arg<<8 | uint64(r.b[r.pos+i])
	}
	r.pos += n
	return major, arg, nil
}

func (r *cborReader) next(depth int) (any, error) {
	if depth > maxCBORDepth {
		return nil, errCBOR
	}
	if r.items++; r.items > maxCBORItems {
		return nil, errCBOR
	}
	major, arg, err := r.head()
	if err != nil {
		return nil, err
	}
	switch major {
	case 0:
		if arg > 1<<62 {
			return nil, errCBOR
		}
		return int64(arg), nil
	case 1:
		if arg > 1<<62 {
			return nil, errCBOR
		}
		return -1 - int64(arg), nil
	case 2, 3:
		if arg > uint64(len(r.b)-r.pos) {
			return nil, errCBOR
		}
		v := r.b[r.pos : r.pos+int(arg)]
		r.pos += int(arg)
		if major == 3 {
			return string(v), nil
		}
		return v, nil
	case 4:
		if arg > maxCBORItems {
			return nil, errCBOR
		}
		out := make([]any, 0, min(arg, uint64(len(r.b)-r.pos))) // each item is at least one byte
		for i := uint64(0); i < arg; i++ {
			v, err := r.next(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 5:
		if arg > maxCBORItems {
			return nil, errCBOR
		}
		out := make(map[any]any, min(arg, uint64(len(r.b)-r.pos)/2)) // each entry is at least two bytes
		for i := uint64(0); i < arg; i++ {
			k, err := r.next(depth + 1)
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, errCBOR
			}
			v, err := r.next(depth + 1)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case 6: // a tag: read the tagged item
		return r.next(depth + 1)
	default: // 7: simple values (floats are not used by WebAuthn here)
		switch arg {
		case 20:
			return false, nil
		case 21:
			return true, nil
		case 22, 23:
			return nil, nil
		}
		return nil, errCBOR
	}
}

// attestedRegistration is what a registration needs from an attestation object.
type attestedRegistration struct {
	authData []byte
	spki     []byte
	alg      int
}

// parseAttestationObject returns the authenticator data and the credential public
// key (as SPKI DER, with its COSE algorithm) of an attestation object.
func parseAttestationObject(raw []byte) (attestedRegistration, error) {
	var out attestedRegistration
	r := &cborReader{b: raw}
	v, err := r.next(0)
	if err != nil || r.pos != len(raw) {
		return out, ErrPasskeyInvalid
	}
	m, ok := v.(map[any]any)
	if !ok {
		return out, ErrPasskeyInvalid
	}
	ad, ok := m["authData"].([]byte)
	if !ok || len(ad) > maxAuthData {
		return out, ErrPasskeyInvalid
	}
	a, err := parseAuthData(ad)
	if err != nil || a.flags&flagAT == 0 {
		return out, ErrPasskeyInvalid
	}
	// The COSE key starts after rpIdHash, flags, counter, AAGUID, id length and id.
	kr := &cborReader{b: ad[37+16+2+len(a.credID):]}
	kv, err := kr.next(0)
	if err != nil {
		return out, ErrPasskeyInvalid // extensions may follow the key; they are ignored
	}
	key, ok := kv.(map[any]any)
	if !ok {
		return out, ErrPasskeyInvalid
	}
	spki, alg, err := coseToSPKI(key)
	if err != nil {
		return out, err
	}
	return attestedRegistration{authData: ad, spki: spki, alg: alg}, nil
}

func coseInt(m map[any]any, k int64) (int64, bool) { v, ok := m[k].(int64); return v, ok }

// coseToSPKI converts an EC2/P-256, OKP/Ed25519 or RSA COSE key to SPKI DER. The
// algorithm comes from the key's alg label, or from its type when that is absent.
func coseToSPKI(m map[any]any) ([]byte, int, error) {
	kty, _ := coseInt(m, 1)
	alg, hasAlg := coseInt(m, 3)
	var pub any
	switch kty {
	case 2: // EC2
		crv, _ := coseInt(m, -1)
		x, _ := m[int64(-2)].([]byte)
		y, _ := m[int64(-3)].([]byte)
		if crv != 1 || len(x) != 32 || len(y) != 32 || (hasAlg && alg != AlgES256) {
			return nil, 0, ErrPasskeyInvalid
		}
		k := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !k.Curve.IsOnCurve(k.X, k.Y) {
			return nil, 0, ErrPasskeyInvalid
		}
		pub, alg = k, AlgES256
	case 1: // OKP
		crv, _ := coseInt(m, -1)
		x, _ := m[int64(-2)].([]byte)
		if crv != 6 || len(x) != ed25519.PublicKeySize || (hasAlg && alg != AlgEdDSA) {
			return nil, 0, ErrPasskeyInvalid
		}
		pub, alg = ed25519.PublicKey(x), AlgEdDSA
	case 3: // RSA
		n, _ := m[int64(-1)].([]byte)
		e, _ := m[int64(-2)].([]byte)
		if (hasAlg && alg != AlgRS256) || len(n) == 0 || len(n) > 512 || len(e) == 0 || len(e) > 4 {
			return nil, 0, ErrPasskeyInvalid
		}
		pub, alg = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, AlgRS256
	default:
		return nil, 0, ErrPasskeyInvalid
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, 0, ErrPasskeyInvalid
	}
	return spki, int(alg), nil
}
