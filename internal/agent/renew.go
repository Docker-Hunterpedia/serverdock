package agent

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Certificate renewal on the agent (plan 0033 D2, D3, ADR 0032). The key of a renewal is made
// here, written to identity/agent.key.next, and never leaves this server; the hub signs its
// certificate request and sends the certificate back, which is written to agent.crt.next. The
// agent dials with the pair first and moves it over agent.key and agent.crt only after `hello`
// has shown that the hub promoted it.
const (
	// CapIdentity is the capability of identity_csr and identity_install.
	CapIdentity = "identity/1"
	// MaxIdentityCSRResult bounds the identity_csr result {csr}.
	MaxIdentityCSRResult = 2 << 10
	// MaxIdentityInstall bounds the certificate and CA text of identity_install.
	MaxIdentityInstall = 8 << 10
	// MaxIdentityInstallResult bounds the identity_install result {ok}.
	MaxIdentityInstallResult = 256
	// identityOpTimeout bounds both ops (a key, a file write, a verification).
	identityOpTimeout = 10 * time.Second

	nextSuffix = ".next"
)

// IdentityCSRResult is the identity_csr result.
type IdentityCSRResult struct {
	CSR string `json:"csr"`
}

// IdentityInstallArgs is the identity_install request: the certificate the hub issued and the hub
// CA, both PEM. Nothing in it is trusted: the agent checks it against its pinned CA.
type IdentityInstallArgs struct {
	Certificate string `json:"certificate"`
	CA          string `json:"ca"`
}

// IdentityInstallResult is the identity_install result.
type IdentityInstallResult struct {
	OK bool `json:"ok"`
}

// ErrInvalidInstall marks a certificate the agent refuses; its text says why (no key material).
var ErrInvalidInstall = errors.New("identity install refused")

// Renewer makes the key and the certificate request of a renewal and installs the certificate the
// hub issues. One renewal at a time.
type Renewer struct {
	Data          string
	Euid          int
	CAFingerprint string
	Now           func() time.Time
	mu            sync.Mutex
	promote       func(data string, euid int) error // tests: replaces PromoteNext
}

func (r *Renewer) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// ErrRenewalInProgress: a complete renewal pair is on disk. It may be the pair the running session
// authenticated with (the dial loop moves it over the current one once `hello` shows the hub
// promoted it), so it is never replaced or deleted here.
var ErrRenewalInProgress = errors.New("a renewed certificate is on disk in agent.crt.next and is not in use yet")

// NewCSR makes a new P-256 key in identity/agent.key.next and returns the PEM certificate request
// for it. An unfinished older pair (a key without its certificate) is removed first; a complete
// pair is never touched: the request is refused (ErrRenewalInProgress).
func (r *Renewer) NewCSR() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dir, err := identityDir(r.Data, r.Euid, false)
	if err != nil {
		return "", err
	}
	cur, name, err := LoadIdentity(r.Data, r.Euid, r.now())
	if err != nil {
		return "", err // no usable current identity: nothing to renew
	}
	if next := LoadNext(r.Data, r.Euid, r.now(), name); next != nil {
		// A complete pair here is a renewal whose move into place failed (the dial loop moves it once
		// the hub has promoted it; the session that installed an unused pair is closed right after):
		// try the move once more. Install only accepts a later expiry, so the check below is a guard
		// against a pair that was tampered with, not a way to tell an unused pair from a promoted one.
		if !next.Leaf.NotAfter.After(cur.Leaf.NotAfter) {
			return "", ErrRenewalInProgress
		}
		promote := r.promote
		if promote == nil {
			promote = PromoteNext
		}
		if err := promote(r.Data, r.Euid); err != nil {
			return "", fmt.Errorf("%w: it could not be moved over agent.crt (%v); fix the files' permissions or remove agent.crt.next and agent.key.next", ErrRenewalInProgress, err)
		}
	}
	_, keyPEM, csrDER, err := pki.NewAgentKey("")
	if err != nil {
		return "", err
	}
	keyNext, crtNext := filepath.Join(dir, identityKey+nextSuffix), filepath.Join(dir, identityCert+nextSuffix)
	_ = os.Remove(crtNext) // Remove never follows a symlink
	_ = os.Remove(keyNext)
	if err := writeExcl(keyNext, keyPEM, 0o600); err != nil {
		_ = os.Remove(keyNext)
		return "", fmt.Errorf("the new key could not be saved: %w", err)
	}
	syncDir(dir)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})), nil
}

// Install checks the certificate against the pinned CA, this server's own current name, the key in
// agent.key.next and the current certificate's expiry, and only then writes agent.crt.next. A
// refusal leaves every current file as it was.
func (r *Renewer) Install(certPEM, caPEM string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(certPEM) > MaxIdentityInstall || len(caPEM) > MaxIdentityInstall {
		return fmt.Errorf("%w: too large", ErrInvalidInstall)
	}
	dir, err := identityDir(r.Data, r.Euid, false)
	if err != nil {
		return err
	}
	cur, name, err := LoadIdentity(r.Data, r.Euid, r.now())
	if err != nil {
		return err
	}
	keyNext := filepath.Join(dir, identityKey+nextSuffix)
	if err := privateFile(keyNext, r.Euid); err != nil {
		return fmt.Errorf("%w: no renewal is in progress", ErrInvalidInstall)
	}
	raw, err := os.ReadFile(keyNext)
	if err != nil {
		return err
	}
	blk, _ := pem.Decode(raw)
	if blk == nil {
		return fmt.Errorf("%w: the new key is unreadable", ErrInvalidInstall)
	}
	key, err := x509.ParseECPrivateKey(blk.Bytes)
	if err != nil {
		return fmt.Errorf("%w: the new key is unreadable", ErrInvalidInstall)
	}
	c, err := checkIssued(certPEM, caPEM, r.CAFingerprint, key, r.now())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInstall, err)
	}
	if got, _ := pki.AgentName(c); !strings.EqualFold(got, name) {
		return fmt.Errorf("%w: the certificate is for another server name", ErrInvalidInstall)
	}
	if !c.NotAfter.After(cur.Leaf.NotAfter) {
		return fmt.Errorf("%w: it does not expire later than the current certificate", ErrInvalidInstall)
	}
	crtNext := filepath.Join(dir, identityCert+nextSuffix)
	_ = os.Remove(crtNext)
	if err := writeExcl(crtNext, pki.PEMCert(c.Raw), 0o644); err != nil {
		_ = os.Remove(crtNext)
		return fmt.Errorf("the certificate could not be saved: %w", err)
	}
	syncDir(dir)
	return nil
}

// LoadNext returns the complete renewal pair (agent.key.next with agent.crt.next) when it is usable:
// the key is private and ours, the certificate matches it, names curName, and has not expired.
// It returns nil for anything else (no pair, an unfinished renewal, a damaged one).
func LoadNext(data string, euid int, now time.Time, curName string) *tls.Certificate {
	dir, err := identityDir(data, euid, false)
	if err != nil {
		return nil
	}
	keyPath, crtPath := filepath.Join(dir, identityKey+nextSuffix), filepath.Join(dir, identityCert+nextSuffix)
	if privateFile(keyPath, euid) != nil {
		return nil
	}
	if fi, err := os.Lstat(crtPath); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	pair, err := tls.LoadX509KeyPair(crtPath, keyPath)
	if err != nil {
		return nil
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil
	}
	if n, ok := pki.AgentName(leaf); !ok || !strings.EqualFold(n, curName) || !now.Before(leaf.NotAfter) {
		return nil
	}
	if _, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok {
		return nil
	}
	pair.Leaf = leaf
	return &pair
}

// PromoteNext moves the renewal pair over the current one: the key first, then the certificate,
// then the directory is synced. A crash between the two renames leaves a key that matches
// agent.crt.next, which rollForward finishes on the next dial.
func PromoteNext(data string, euid int) error {
	dir, err := identityDir(data, euid, false)
	if err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, identityKey+nextSuffix), filepath.Join(dir, identityKey)); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, identityCert+nextSuffix), filepath.Join(dir, identityCert)); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// DropNext deletes the renewal pair.
func DropNext(data string, euid int) {
	dir, err := identityDir(data, euid, false)
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(dir, identityCert+nextSuffix))
	_ = os.Remove(filepath.Join(dir, identityKey+nextSuffix))
	syncDir(dir)
}
