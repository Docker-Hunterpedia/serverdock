package release

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
)

// The three places in build/install.sh that the release build fills in. Each must occur
// exactly once, and nothing else in the script may contain "@@".
const (
	StampFloor   = "@@FLOOR@@"
	StampCurrent = "@@KEY_CURRENT@@"
	StampNext    = "@@KEY_NEXT@@"
)

// StampInstaller returns script with the security floor and both public keys filled in
// (plan 0009 D3, step 7). It refuses a placeholder or damaged key, a key given twice, a
// floor that is not X.Y.Z, and a script whose stamp places are not exactly the three
// above: a release script is never stamped with keys that cannot verify. Each key is
// written from its parsed form (canonical PEM), so no text of the key file other than
// the key itself can reach the script.
func StampInstaller(script, currentPEM, nextPEM []byte, floor string) ([]byte, error) {
	ks, err := NewKeySet(currentPEM, nextPEM)
	if err != nil {
		return nil, fmt.Errorf("release: stamping: %w", err)
	}
	if len(ks.Placeholders) > 0 || len(ks.Keys) != 2 {
		return nil, fmt.Errorf("release: stamping refused: the key file(s) %v hold the placeholder, not a public key", ks.Placeholders)
	}
	v, err := ParseSemVer(floor)
	if err != nil || len(v.Pre) != 0 {
		return nil, errors.New("release: stamping refused: the floor must be X.Y.Z")
	}
	var texts [2][]byte
	for i, k := range ks.Keys {
		der, err := x509.MarshalPKIXPublicKey(k.Pub)
		if err != nil {
			return nil, fmt.Errorf("release: stamping: %w", err)
		}
		texts[i] = bytes.TrimRight(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), "\n")
	}
	out := script
	for _, r := range []struct {
		mark string
		text []byte
	}{
		{StampFloor, []byte(floor)},
		{StampCurrent, texts[0]},
		{StampNext, texts[1]},
	} {
		if n := bytes.Count(out, []byte(r.mark)); n != 1 {
			return nil, fmt.Errorf("release: stamping refused: %s must occur exactly once in the script, it occurs %d times", r.mark, n)
		}
		out = bytes.Replace(out, []byte(r.mark), r.text, 1)
	}
	if bytes.Contains(out, []byte("@@")) {
		return nil, errors.New("release: stamping refused: the script has another @@ place that was not filled")
	}
	return out, nil
}
