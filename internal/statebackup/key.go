// Package statebackup writes and reads ServerDock's encrypted state archives (plan
// 0010, M7b). The server encrypts without knowing the passphrase: at setup the
// passphrase derives an X25519 key pair with argon2id and only the public key is
// kept; each archive uses an ephemeral X25519 key, ECDH with the kept public key,
// HKDF-SHA256 and chunked AES-256-GCM. Restoring needs the passphrase.
//
// Nothing here runs at package load; nothing starts a goroutine or a timer.
package statebackup

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters for a new key (plan 0010 D10).
const (
	DefaultMemoryKiB = 64 << 10
	DefaultTime      = 3
	DefaultThreads   = 1
	saltLen          = 16
)

// Caps on the parameters a header may ask for. The header is read before the archive
// is authenticated, so a crafted header must not make restore allocate gigabytes or
// spin for hours (plan 0002 M7b; plan 0010 D10).
const (
	MaxMemoryKiB = 256 << 10
	MaxTime      = 10
	MaxThreads   = 4
	MinSaltLen   = 16
	MaxSaltLen   = 64
	minMemoryKiB = 8 << 10
)

// Passphrase rules (plan 0010 D11).
const (
	MinPassphraseLen = 12
	MaxPassphraseLen = 1024
)

// KDF names the argon2id parameters and salt that turn a passphrase into the
// archive key pair.
type KDF struct {
	Alg       string `json:"alg"` // "argon2id"
	MemoryKiB uint32 `json:"m_kib"`
	Time      uint32 `json:"t"`
	Threads   uint8  `json:"p"`
	Salt      []byte `json:"salt"`
}

// Check refuses parameters outside the caps, before anything is allocated.
func (k KDF) Check() error {
	switch {
	case k.Alg != "argon2id":
		return fmt.Errorf("statebackup: the key derivation %q is not argon2id", k.Alg)
	case k.MemoryKiB < minMemoryKiB || k.MemoryKiB > MaxMemoryKiB:
		return fmt.Errorf("statebackup: the archive asks for %d KiB of memory for its key; at most %d KiB (and at least %d) is accepted", k.MemoryKiB, MaxMemoryKiB, minMemoryKiB)
	case k.Time < 1 || k.Time > MaxTime:
		return fmt.Errorf("statebackup: the archive asks for %d passes for its key; 1 to %d are accepted", k.Time, MaxTime)
	case k.Threads < 1 || k.Threads > MaxThreads:
		return fmt.Errorf("statebackup: the archive asks for %d threads for its key; 1 to %d are accepted", k.Threads, MaxThreads)
	case len(k.Salt) < MinSaltLen || len(k.Salt) > MaxSaltLen:
		return fmt.Errorf("statebackup: the archive's salt is %d bytes; %d to %d are accepted", len(k.Salt), MinSaltLen, MaxSaltLen)
	}
	return nil
}

// PublicKey is what the server keeps after a passphrase is set: the derivation
// parameters and the X25519 public key. It holds nothing secret.
type PublicKey struct {
	Format int    `json:"format"` // 1
	KDF    KDF    `json:"kdf"`
	Pub    []byte `json:"pub"` // 32 bytes
}

// Check refuses a malformed stored key.
func (p PublicKey) Check() error {
	if p.Format != 1 {
		return fmt.Errorf("statebackup: unknown key format %d", p.Format)
	}
	if err := p.KDF.Check(); err != nil {
		return err
	}
	if _, err := ecdh.X25519().NewPublicKey(p.Pub); err != nil {
		return fmt.Errorf("statebackup: the stored public key is not usable: %w", err)
	}
	return nil
}

// ErrPassphraseTooShort and ErrPassphraseTooLong are refusals of CheckPassphrase.
var (
	ErrPassphraseTooShort = errors.New("the passphrase must be at least 12 characters") // MinPassphraseLen
	ErrPassphraseTooLong  = errors.New("the passphrase must be at most 1024 bytes")     // MaxPassphraseLen
)

//go:embed common.txt
var commonList string

// CheckPassphrase refuses a passphrase shorter than MinPassphraseLen characters or
// longer than MaxPassphraseLen bytes, and returns warnings (never refusals) for a
// weak one: a common password, one character class only, or few distinct characters.
func CheckPassphrase(p string) (warnings []string, err error) {
	if len(p) > MaxPassphraseLen {
		return nil, ErrPassphraseTooLong
	}
	if len([]rune(p)) < MinPassphraseLen {
		return nil, ErrPassphraseTooShort
	}
	lower := strings.ToLower(p)
	for _, w := range strings.Split(commonList, "\n") {
		if w = strings.TrimSpace(w); w != "" && (lower == w || strings.Contains(lower, w) && 2*len(w) >= len(lower)) {
			warnings = append(warnings, "This passphrase is, or is close to, a commonly used password. Anyone who gets an archive can try such passphrases quickly.")
			break
		}
	}
	var classes [4]bool
	distinct := map[rune]bool{}
	for _, r := range p {
		distinct[r] = true
		switch {
		case unicode.IsLower(r):
			classes[0] = true
		case unicode.IsUpper(r):
			classes[1] = true
		case unicode.IsDigit(r):
			classes[2] = true
		default:
			classes[3] = true
		}
	}
	n := 0
	for _, c := range classes {
		if c {
			n++
		}
	}
	// A long phrase of lower-case words is fine; only a short one-class string is weak.
	if n == 1 && len([]rune(p)) < 20 {
		warnings = append(warnings, "This passphrase uses one kind of character only. A longer one (several unrelated words) is much harder to guess.")
	}
	if len(distinct) < 6 {
		warnings = append(warnings, "This passphrase repeats a few characters. Use more different characters or words.")
	}
	return warnings, nil
}

// NewKey derives a new archive key pair from the passphrase with a fresh random salt
// and returns the public part to keep and the archive MAC key. The private key is
// discarded. The MAC key is secret: the caller keeps it sealed with the master key
// (it authenticates each archive as made by this server, so an archive forged with
// the public key alone is refused at restore; M1).
func NewKey(passphrase string, random io.Reader) (PublicKey, []byte, error) {
	return newKeyWith(passphrase, random, DefaultMemoryKiB, DefaultTime)
}

// newKeyWith is NewKey with the memory and time parameters (tests use the minimum).
func newKeyWith(passphrase string, random io.Reader, memKiB, t uint32) (PublicKey, []byte, error) {
	if _, err := CheckPassphrase(passphrase); err != nil {
		return PublicKey{}, nil, err
	}
	if random == nil {
		random = rand.Reader
	}
	salt := make([]byte, saltLen)
	if _, err := io.ReadFull(random, salt); err != nil {
		return PublicKey{}, nil, err
	}
	kdf := KDF{Alg: "argon2id", MemoryKiB: memKiB, Time: t, Threads: DefaultThreads, Salt: salt}
	priv, mac, err := derive(passphrase, kdf)
	if err != nil {
		return PublicKey{}, nil, err
	}
	return PublicKey{Format: 1, KDF: kdf, Pub: priv.PublicKey().Bytes()}, mac, nil
}

// MACKey derives the archive MAC key from the passphrase (tests and tools; NewKey
// returns it at setup, and restore derives it from the passphrase it is given).
func MACKey(passphrase string, kdf KDF) ([]byte, error) {
	_, mac, err := derive(passphrase, kdf)
	return mac, err
}

// macInfo separates the MAC key from the X25519 key derived from the same seed.
const macInfo = "serverdock state archive mac v1"

// derive turns a passphrase into the X25519 private key and the archive MAC key
// (HKDF-SHA256 of the same argon2id seed). It checks the caps first.
func derive(passphrase string, kdf KDF) (*ecdh.PrivateKey, []byte, error) {
	if err := kdf.Check(); err != nil {
		return nil, nil, err
	}
	seed := argon2.IDKey([]byte(passphrase), kdf.Salt, kdf.Time, kdf.MemoryKiB, kdf.Threads, 32)
	defer clear(seed)
	mac, err := hkdf.Key(sha256.New, seed, nil, macInfo, macSize)
	if err != nil {
		return nil, nil, err
	}
	priv, err := ecdh.X25519().NewPrivateKey(seed)
	return priv, mac, err
}

// ErrWrongPassphrase is returned when the passphrase does not derive the archive's
// public key.
var ErrWrongPassphrase = errors.New("statebackup: the passphrase is wrong for this archive (it does not derive the key the archive was made for)")

// Unlock derives the private key for pub from the passphrase and checks it matches.
func Unlock(passphrase string, pub PublicKey) (*ecdh.PrivateKey, error) {
	priv, _, err := unlock(passphrase, pub)
	return priv, err
}

// unlock is Unlock that also returns the archive MAC key.
func unlock(passphrase string, pub PublicKey) (*ecdh.PrivateKey, []byte, error) {
	if err := pub.Check(); err != nil {
		return nil, nil, err
	}
	priv, mac, err := derive(passphrase, pub.KDF)
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Equal(priv.PublicKey().Bytes(), pub.Pub) {
		return nil, nil, ErrWrongPassphrase
	}
	return priv, mac, nil
}
