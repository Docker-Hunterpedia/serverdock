package hostpanel

import (
	"crypto/ed25519"
	"crypto/rsa"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// testID is a request id of the tests.
const testID = "0123456789abcdef0123456789abcdef"

// testKey is a key of no use: its private half is known to anyone who reads this.
var testKey, testFingerprint = keyOf(1)

func keyOf(seed byte) (line, fingerprint string) {
	s := make([]byte, ed25519.SeedSize)
	s[0] = seed
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(s).Public())
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub)
}

func rsaKey(bits uint) string {
	n := new(big.Int).Lsh(big.NewInt(1), bits-1)
	n.SetBit(n, 0, 1)
	pub, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

var parts = hostjob.AllParts()

func id(n int) string { return fmt.Sprintf("%032x", n) }

const (
	bootA = "11111111-1111-1111-1111-111111111111"
	bootB = "22222222-2222-2222-2222-222222222222"
)
