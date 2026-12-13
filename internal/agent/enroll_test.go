package agent

import (
	"crypto/ecdsa"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

func TestAgentRefusesSymlinkedIdentityDirAndLooseKeyMode(t *testing.T) {
	euid := os.Geteuid()
	data := t.TempDir()
	real := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(data, IdentityDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := identityDir(data, euid, true); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlinked dir: %v", err)
	}
	data2 := t.TempDir()
	dir, err := identityDir(data2, euid, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadIdentity(data2, euid, time.Now()); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Fatalf("loose dir: %v", err)
	}
	_ = os.Chmod(dir, 0o700)
	key := filepath.Join(dir, identityKey)
	if err := os.WriteFile(key, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadIdentity(data2, euid, time.Now()); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("loose key: %v", err)
	}
	if _, _, err := LoadIdentity(data2, euid+1, time.Now()); err == nil {
		t.Fatal("another user's identity accepted")
	}
}

func TestWriteExclRefusesExistingAndSymlink(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := writeExcl(p, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(p, []byte("b"), 0o600); err == nil {
		t.Fatal("overwrote an existing file")
	}
	l := filepath.Join(dir, "l")
	_ = os.Symlink(filepath.Join(dir, "target"), l)
	if err := writeExcl(l, []byte("c"), 0o600); err == nil {
		t.Fatal("wrote through a symlink")
	}
}

func TestEnrollURL(t *testing.T) {
	for in, want := range map[string]string{
		"wss://hub.example:7443/agent/connect?id=x": "https://hub.example:7443/agent/enroll",
		"ws://127.0.0.1:7443/agent/connect":         "http://127.0.0.1:7443/agent/enroll",
	} {
		if got := enrollURL(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// issueForTest makes a hub CA and an agent key and certificate for name.
func issueForTest(t *testing.T, name string, now time.Time) (keyPEM, certPEM, caPEM []byte, fp string, key *ecdsa.PrivateKey, notBefore time.Time) {
	t.Helper()
	mgr, err := pki.Open(pki.Options{Dir: filepath.Join(t.TempDir(), "pki"), SANs: []string{"127.0.0.1"}, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	key, keyPEM, csr, err := pki.NewAgentKey(name)
	if err != nil {
		t.Fatal(err)
	}
	ac, err := mgr.SignAgent(csr, name)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(ac.DER)
	if err != nil {
		t.Fatal(err)
	}
	return keyPEM, pki.PEMCert(ac.DER), mgr.CAPEM(), mgr.CAFingerprint(), key, c.NotBefore
}

// An enrollment that stopped after the key was moved into place but before its
// certificate was is finished on the next start, not thrown away (systems review).
func TestHalfFinishedEnrollmentRollsForward(t *testing.T) {
	keyPEM, certPEM, _, _, _, _ := issueForTest(t, "web-1", time.Now())
	data := t.TempDir()
	dir, err := identityDir(data, os.Geteuid(), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(filepath.Join(dir, identityKey), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(filepath.Join(dir, identityCert+".new"), certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasIdentity(data) {
		t.Fatal("the half-finished identity was not rolled forward")
	}
	if _, name, err := LoadIdentity(data, os.Geteuid(), time.Now()); err != nil || name != "web-1" {
		t.Fatalf("load after roll-forward: %q %v", name, err)
	}

	// With agent.key.new still there the key was never moved: nothing is rolled forward.
	data2 := t.TempDir()
	dir2, _ := identityDir(data2, os.Geteuid(), true)
	_ = writeExcl(filepath.Join(dir2, identityKey+".new"), keyPEM, 0o600)
	_ = writeExcl(filepath.Join(dir2, identityKey), keyPEM, 0o600)
	_ = writeExcl(filepath.Join(dir2, identityCert+".new"), certPEM, 0o644)
	if HasIdentity(data2) {
		t.Fatal("an abandoned attempt was taken for a finished one")
	}
}

// A clock that is behind the hub must not throw away a certificate the hub already
// recorded: the hub judges validity, the agent only checks it is ours.
func TestCheckIssuedToleratesASlowClock(t *testing.T) {
	now := time.Now()
	_, certPEM, caPEM, fp, key, nb := issueForTest(t, "web-1", now)
	if _, err := checkIssued(string(certPEM), string(caPEM), fp, key, nb.Add(-2*time.Hour)); err != nil {
		t.Fatalf("a clock 2 h behind: %v", err)
	}
	other, _, _, _ := pki.NewAgentKey("x")
	if _, err := checkIssued(string(certPEM), string(caPEM), fp, other, now); err == nil {
		t.Fatal("a certificate for another key was accepted")
	}
}
