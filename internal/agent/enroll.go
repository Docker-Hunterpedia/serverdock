package agent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// The enrolled server's identity on disk (plan 0028 D9): DATA/identity/agent.key
// (0600) and agent.crt, in a 0700 directory owned by the agent's user. The key is
// made here and never leaves this server.
const (
	IdentityDir  = "identity"
	identityKey  = "agent.key"
	identityCert = "agent.crt"
	// EnrollPath matches hub.EnrollPath (the agent package cannot import the hub).
	EnrollPath = "/agent/enroll"
)

// EnrollConfig configures Enroll.
type EnrollConfig struct {
	// URL is the hub's connect URL (wss://host:port/agent/connect); the enroll URL is
	// derived from it (https, same host, /agent/enroll; http only for a ws:// loopback).
	URL           string
	CAFingerprint string
	Token         string // never logged; redacted from every error
	Data          string // the agent's data directory
	Force         bool   // replace an existing identity (only after the new one is issued)
	Timeout       time.Duration
	Now           func() time.Time
	// Euid is the effective uid the identity must belong to (os.Geteuid by default; tests set it).
	Euid int
	// Warn, if set, receives warnings that do not stop the enrollment.
	Warn func(string)
}

// ErrIdentityExists is returned when an identity exists and Force is not set.
var ErrIdentityExists = errors.New("this server is already enrolled (identity/agent.crt exists); pass --force to replace it with a new enrollment")

// Enroll makes a key, sends a CSR with the one-time token and stores the
// certificate the hub issues. It returns the server name the hub assigned.
func Enroll(ctx context.Context, cfg EnrollConfig) (name string, err error) {
	defer func() {
		if err != nil {
			err = redact(err, cfg.Token)
		}
	}()
	cc := ClientConfig{URL: cfg.URL, CAFingerprint: cfg.CAFingerprint}
	if err := cc.Validate(); err != nil {
		return "", err
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.Euid == 0 && os.Geteuid() != 0 {
		cfg.Euid = os.Geteuid()
	}
	dir, err := identityDir(cfg.Data, cfg.Euid, true)
	if err != nil {
		return "", err
	}
	crtPath, keyPath := filepath.Join(dir, identityCert), filepath.Join(dir, identityKey)
	rollForward(dir)
	if _, err := os.Lstat(crtPath); err == nil && !cfg.Force {
		return "", ErrIdentityExists
	}
	key, keyPEM, csrDER, err := pki.NewAgentKey("")
	if err != nil {
		return "", err
	}
	// The new files are written beside the old ones and renamed only once the hub has
	// answered, so a failed --force keeps the identity that works.
	keyNew, crtNew := keyPath+".new", crtPath+".new"
	_ = os.Remove(keyNew) // Remove never follows a symlink
	_ = os.Remove(crtNew)
	if err := writeExcl(keyNew, keyPEM, 0o600); err != nil {
		return "", err
	}
	keyMoved := false
	defer func() {
		if !keyMoved { // once the key is in place, agent.crt.new is the only copy of its certificate
			_ = os.Remove(keyNew)
			_ = os.Remove(crtNew)
		}
	}()

	cc.Now = cfg.Now
	hc, err := httpClient(&cc)
	if err != nil {
		return "", err
	}
	defer hc.CloseIdleConnections()
	hc.Timeout = cfg.Timeout
	body, _ := json.Marshal(map[string]string{"token": cfg.Token, "csr": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}))})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, enrollURL(cfg.URL), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(err, pki.ErrVerify) {
			return "", fmt.Errorf("hub certificate not trusted: check --ca-fingerprint and --server (%w)", err)
		}
		return "", fmt.Errorf("could not reach the hub (the token was not used if the request never arrived; if the hub lists this server as enrolled, ask for a new token): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the hub refused the enrollment (%d: %s)", resp.StatusCode, hubReason(resp))
	}
	var out struct {
		Name        string `json:"name"`
		Certificate string `json:"certificate"`
		CA          string `json:"ca"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", fmt.Errorf("the hub's answer was lost, so the token is probably used up: ask for a new token (servers add --reenroll) and enroll again: %w", err)
	}
	cert, err := checkIssued(out.Certificate, out.CA, cfg.CAFingerprint, key, cfg.Now())
	if err != nil {
		return "", fmt.Errorf("the hub's certificate is not usable (%v); ask for a new token and enroll again", err)
	}
	gotName, _ := pki.AgentName(cert)
	if err := writeExcl(crtNew, pki.PEMCert(cert.Raw), 0o644); err != nil {
		return "", fmt.Errorf("the certificate could not be saved, so the token is used up: free the disk, ask for a new token and enroll again: %w", err)
	}
	if now := cfg.Now(); now.Before(cert.NotBefore) && cfg.Warn != nil {
		cfg.Warn(fmt.Sprintf("this server's clock is behind the hub's (the certificate starts at %s UTC): fix the clock (NTP) or the connection will be refused", cert.NotBefore.UTC().Format(time.DateTime)))
	}
	const usedUp = "the certificate was issued but could not be put in place, so the token is used up"
	if err := os.Rename(keyNew, keyPath); err != nil {
		return "", fmt.Errorf("%s: ask for a new token and enroll again: %w", usedUp, err)
	}
	keyMoved = true
	if err := os.Rename(crtNew, crtPath); err != nil {
		// agent.crt.new is kept: the next start of the agent or of enroll moves it into place.
		return "", fmt.Errorf("%s yet (it is kept as %s and moved into place on the next start): %w", usedUp, crtNew, err)
	}
	syncDir(dir)
	return gotName, nil
}

// enrollURL turns the connect URL into the enroll URL.
func enrollURL(connect string) string {
	u, _ := url.Parse(connect)
	if u.Scheme == "ws" {
		u.Scheme = "http" // loopback only (ValidateURL)
	} else {
		u.Scheme = "https"
	}
	u.Path, u.RawQuery = EnrollPath, ""
	return u.String()
}

// checkIssued verifies the hub's answer: the CA is the pinned one, the
// certificate chains to it for clientAuth, names a server, and is for our key.
func checkIssued(certPEM, caPEM, fingerprint string, key *ecdsa.PrivateKey, now time.Time) (*x509.Certificate, error) {
	want, err := pki.ParseFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	cb, _ := pem.Decode([]byte(certPEM))
	ab, _ := pem.Decode([]byte(caPEM))
	if cb == nil || ab == nil {
		return nil, errors.New("not PEM")
	}
	if pki.DigestOf(ab.Bytes) != want {
		return nil, errors.New("signed by a CA other than the pinned one")
	}
	ca, err := x509.ParseCertificate(ab.Bytes)
	if err != nil {
		return nil, err
	}
	c, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	// The hub, not this server, judges validity: a clock that is behind must not throw
	// away a certificate the hub has already recorded (the token is spent). Enroll warns.
	if now.Before(c.NotBefore) {
		now = c.NotBefore
	}
	if _, err := c.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, err
	}
	if _, ok := pki.AgentName(c); !ok {
		return nil, errors.New("not an agent certificate")
	}
	pub, ok := c.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("issued for another key")
	}
	return c, nil
}

// HasIdentity reports whether DATA/identity/agent.crt exists. It first finishes an
// enrollment that stopped between its two renames (rollForward).
func HasIdentity(data string) bool {
	dir := filepath.Join(data, IdentityDir)
	rollForward(dir)
	_, err := os.Lstat(filepath.Join(dir, identityCert))
	return err == nil
}

// rollForward finishes an enrollment (suffix .new) or a renewal (.next) that stopped after the
// key was renamed into place but before its certificate was: agent.crt<suffix> is moved to
// agent.crt when agent.key<suffix> is gone and the certificate is for agent.key. Anything else is
// left alone (Enroll cleans it up, LoadIdentity reports it). It runs at the start of every dial.
func rollForward(dir string) {
	for _, suffix := range []string{".new", nextSuffix} {
		rollForwardSuffix(dir, suffix)
	}
}

func rollForwardSuffix(dir, suffix string) {
	keyPath, crtNew := filepath.Join(dir, identityKey), filepath.Join(dir, identityCert+suffix)
	if fi, err := os.Lstat(crtNew); err != nil || !fi.Mode().IsRegular() {
		return
	}
	if _, err := os.Lstat(keyPath + suffix); err == nil {
		return // the key was never moved: an abandoned attempt (or a renewal not yet used), not a half-finished one
	}
	if fi, err := os.Lstat(keyPath); err != nil || !fi.Mode().IsRegular() {
		return
	}
	if _, err := tls.LoadX509KeyPair(crtNew, keyPath); err != nil {
		return
	}
	if os.Rename(crtNew, filepath.Join(dir, identityCert)) == nil {
		syncDir(dir)
	}
}

// ErrCertExpired: the current certificate on disk has expired (a valid renewal pair may still exist).
var ErrCertExpired = errors.New("this server's certificate expired")

// LoadIdentity reads the enrolled identity. It refuses a symlinked or loose
// directory, a key readable by others or owned by another user, a key that does
// not match the certificate, and an expired certificate, each with the fix.
func LoadIdentity(data string, euid int, now time.Time) (*tls.Certificate, string, error) {
	dir, err := identityDir(data, euid, false)
	if err != nil {
		return nil, "", err
	}
	rollForward(dir) // a renewal that stopped between its two renames (plan 0033 D3)
	keyPath := filepath.Join(dir, identityKey)
	if err := privateFile(keyPath, euid); err != nil {
		return nil, "", err
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, identityCert), keyPath)
	if err != nil {
		return nil, "", fmt.Errorf("the identity in %s is damaged (%v): enroll again with a new token and --force", dir, err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, "", err
	}
	name, ok := pki.AgentName(leaf)
	if !ok {
		return nil, "", fmt.Errorf("%s is not a ServerDock agent certificate", filepath.Join(dir, identityCert))
	}
	if !now.Before(leaf.NotAfter) {
		return nil, "", fmt.Errorf("%w on %s: ask the hub admin for a token (servers add %s --reenroll) and run serverdock agent enroll --force", ErrCertExpired, leaf.NotAfter.UTC().Format(time.DateOnly), name)
	}
	pair.Leaf = leaf
	return &pair, name, nil
}

// identityDir returns DATA/identity after checking it is a real directory (not a
// symlink), owned by euid, with no group or other permission. create makes it.
func identityDir(data string, euid int, create bool) (string, error) {
	if data == "" {
		return "", errors.New("--data is required")
	}
	dir := filepath.Join(data, IdentityDir)
	if create {
		if err := os.MkdirAll(data, 0o700); err != nil {
			return "", err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s does not exist: run serverdock agent enroll first", dir)
		}
		return "", err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", fmt.Errorf("%s must be a directory, not a symlink", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s is open to other users (mode %v); chmod 700 it", dir, st.Mode().Perm())
	}
	if err := ownedBy(st, euid, dir); err != nil {
		return "", err
	}
	return dir, nil
}

func privateFile(path string, euid int) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s: %w (enroll again with --force)", path, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file, not a symlink", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is readable by other users (mode %v); chmod 600 it", path, st.Mode().Perm())
	}
	return ownedBy(st, euid, path)
}

func ownedBy(st os.FileInfo, euid int, path string) error {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || euid < 0 {
		return nil
	}
	if int(sys.Uid) != euid {
		return fmt.Errorf("%s belongs to uid %d, not to the user the agent runs as (uid %d)", path, sys.Uid, euid)
	}
	return nil
}

// writeExcl creates path (never through an existing file or symlink), writes and syncs it.
func writeExcl(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
