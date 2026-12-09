package release

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"errors"
	"fmt"
)

// Verify checks sig, a DER ECDSA P-256 signature over the SHA-256 of the exact manifest
// bytes (what `openssl dgst -sha256 -sign` writes), against each key of the set, and
// returns the id of the key that verified. It refuses first what is out of bounds: a
// signature over 80 bytes, a manifest over 16 KiB, an empty one. A set with no usable
// key (placeholders) fails with ErrNoKeys; so does everything else, closed.
//
// It checks the signature only: ParseManifest checks the content, and the caller checks
// the version, the floor and the file it needs.
func Verify(manifest, sig []byte, keys *KeySet) (keyID string, err error) {
	switch {
	case len(sig) == 0:
		return "", errors.New("release: the signature is empty")
	case len(sig) > MaxSignatureSize:
		return "", fmt.Errorf("release: the signature is larger than %d bytes", MaxSignatureSize)
	case len(manifest) == 0:
		return "", errors.New("release: the manifest is empty")
	case len(manifest) > MaxManifestSize:
		return "", fmt.Errorf("release: the manifest is larger than %d bytes", MaxManifestSize)
	case !keys.Usable():
		return "", ErrNoKeys
	}
	digest := sha256.Sum256(manifest)
	for _, k := range keys.Keys {
		if ecdsa.VerifyASN1(k.Pub, digest[:], sig) {
			return k.ID, nil
		}
	}
	return "", errors.New("release: the signature does not match any release key (the manifest was changed, or it was signed by another key)")
}

// Check is Verify followed by ParseManifest: the manifest is parsed only after its
// signature is good.
func Check(manifest, sig []byte, keys *KeySet) (*Manifest, string, error) {
	id, err := Verify(manifest, sig, keys)
	if err != nil {
		return nil, "", err
	}
	m, err := ParseManifest(manifest)
	if err != nil {
		return nil, id, err
	}
	return m, id, nil
}
