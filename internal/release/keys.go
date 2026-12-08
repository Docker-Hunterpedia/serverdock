package release

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// The two committed public keys: the current one, and the next one that takes over at
// the next rotation (ADR 0017). Until the maintainer commits real keys the files hold a
// placeholder, which verifies nothing and makes a release fail.
//
//go:embed keys/current.pem keys/next.pem
var keyFiles embed.FS

// PlaceholderMarker begins the text of a key file that holds no key yet.
const PlaceholderMarker = "PLACEHOLDER"

// ErrNoKeys is returned by Verify when the key set has no usable key: a build whose
// key files are still placeholders cannot verify anything, so nothing it signs or checks is trusted.
var ErrNoKeys = errors.New("release: this build has no release keys (the key files are placeholders); nothing can be verified")

// Key is one trusted public key.
type Key struct {
	// Slot is "current" or "next".
	Slot string
	// ID is the first 16 hex digits of the SHA-256 of the key's SPKI DER: the id
	// printed by the tools and published outside releases.
	ID  string
	Pub *ecdsa.PublicKey
}

// KeySet is the keys a binary trusts: at most current and next.
type KeySet struct {
	Keys []Key
	// Placeholders lists the slots whose file holds the placeholder.
	Placeholders []string
}

// Usable reports whether at least one key can verify.
func (s *KeySet) Usable() bool { return s != nil && len(s.Keys) > 0 }

// IDs returns the key ids in slot order.
func (s *KeySet) IDs() []string {
	var out []string
	if s != nil {
		for _, k := range s.Keys {
			out = append(out, k.ID)
		}
	}
	return out
}

// KeyID is the key id of a public key.
func KeyID(pub *ecdsa.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8]), nil
}

// ParsePublicKey reads one PEM "PUBLIC KEY" block holding a P-256 key, and nothing else
// (no second block, nothing before or after it other than white space).
func ParsePublicKey(b []byte) (*ecdsa.PublicKey, error) {
	// pem.Decode skips whatever comes before the block; a key file has none.
	if i := bytes.Index(b, []byte("-----BEGIN")); i > 0 && len(bytes.TrimSpace(b[:i])) != 0 {
		return nil, errors.New("release: data before the PEM block")
	}
	blk, rest := pem.Decode(b)
	if blk == nil || blk.Type != "PUBLIC KEY" {
		return nil, errors.New("release: not a PEM PUBLIC KEY")
	}
	if len(strings.TrimSpace(string(rest))) != 0 {
		return nil, errors.New("release: data after the PEM block")
	}
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("release: %w", err)
	}
	pub, ok := k.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("release: the key is not an ECDSA P-256 public key")
	}
	return pub, nil
}

// NewKeySet builds a set from the PEM text of the current and next slots. A slot that
// starts with the placeholder marker is recorded and left out; any other text that is
// not a P-256 public key is an error, so a damaged file never yields an empty-looking
// "fine" set. The same key in both slots is refused.
func NewKeySet(current, next []byte) (*KeySet, error) {
	s := &KeySet{}
	for _, slot := range []struct {
		name string
		pem  []byte
	}{{"current", current}, {"next", next}} {
		if strings.HasPrefix(strings.TrimSpace(string(slot.pem)), PlaceholderMarker) {
			s.Placeholders = append(s.Placeholders, slot.name)
			continue
		}
		pub, err := ParsePublicKey(slot.pem)
		if err != nil {
			return nil, fmt.Errorf("release key %q: %w", slot.name, err)
		}
		id, err := KeyID(pub)
		if err != nil {
			return nil, err
		}
		for _, k := range s.Keys {
			if k.ID == id {
				return nil, fmt.Errorf("release key %q is the same key as %q", slot.name, k.Slot)
			}
		}
		s.Keys = append(s.Keys, Key{Slot: slot.name, ID: id, Pub: pub})
	}
	return s, nil
}

// embedded parses the committed key files once.
var embedded = sync.OnceValues(func() (*KeySet, error) {
	cur, err := keyFiles.ReadFile("keys/current.pem")
	if err != nil {
		return nil, err
	}
	next, err := keyFiles.ReadFile("keys/next.pem")
	if err != nil {
		return nil, err
	}
	return NewKeySet(cur, next)
})

// EmbeddedKeys is the key set committed to the repository (internal/release/keys).
// It never includes a test key.
func EmbeddedKeys() (*KeySet, error) { return embedded() }

// ProductionKeys is the key set this binary trusts: the embedded keys, except in a
// build made with the releasetestkeys tag (tests only), which a test may replace.
// With placeholder keys the set is empty and Verify fails closed.
func ProductionKeys() (*KeySet, error) {
	if ks, ok := testKeyOverride(); ok {
		return ks, nil
	}
	return embedded()
}

// KeyFiles returns the text of the committed key files (current, then next), exactly as
// embedded in the binary. The installer script is stamped from these bytes, so what
// install.sh trusts is what the binary trusts (plan 0009 D3; TestScriptStampedKeysEqualRepositoryKeys).
func KeyFiles() (current, next []byte, err error) {
	if current, err = keyFiles.ReadFile("keys/current.pem"); err != nil {
		return nil, nil, err
	}
	if next, err = keyFiles.ReadFile("keys/next.pem"); err != nil {
		return nil, nil, err
	}
	return current, next, nil
}
