package agent

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// renewRig is an enrolled identity on disk (signed 30 days ago) and the hub CA that can sign more.
type renewRig struct {
	t    *testing.T
	mgr  *pki.Manager
	data string
	dir  string
	fp   string
	r    *Renewer
	mu   sync.Mutex
	now  time.Time
}

func (g *renewRig) clock() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now }
func (g *renewRig) set(t time.Time)  { g.mu.Lock(); g.now = t; g.mu.Unlock() }

func newRenewRig(t *testing.T, name string) *renewRig {
	t.Helper()
	g := &renewRig{t: t, now: time.Now().Add(-30 * 24 * time.Hour)}
	mgr, err := pki.Open(pki.Options{Dir: filepath.Join(t.TempDir(), "pki"), SANs: []string{"127.0.0.1"}, Now: g.clock})
	if err != nil {
		t.Fatal(err)
	}
	g.mgr, g.fp = mgr, mgr.CAFingerprint()
	_, keyPEM, csr, err := pki.NewAgentKey("")
	if err != nil {
		t.Fatal(err)
	}
	ac, err := mgr.SignAgent(csr, name)
	if err != nil {
		t.Fatal(err)
	}
	g.data = t.TempDir()
	if g.dir, err = identityDir(g.data, os.Geteuid(), true); err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(filepath.Join(g.dir, identityKey), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeExcl(filepath.Join(g.dir, identityCert), pki.PEMCert(ac.DER), 0o644); err != nil {
		t.Fatal(err)
	}
	g.r = &Renewer{Data: g.data, Euid: os.Geteuid(), CAFingerprint: g.fp, Now: time.Now}
	return g
}

// issue signs the CSR the agent made, as the hub would, 30 days after the current certificate.
func (g *renewRig) issue(csrPEM, name string) (certPEM, caPEM string) {
	g.t.Helper()
	blk, _ := pem.Decode([]byte(csrPEM))
	if blk == nil {
		g.t.Fatal("no CSR")
	}
	g.set(time.Now())
	ac, err := g.mgr.SignAgent(blk.Bytes, name)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(pki.PEMCert(ac.DER)), string(g.mgr.CAPEM())
}

func (g *renewRig) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(g.dir, name))
	return err == nil
}

func TestInstallChecksPinNameKeyAndExpiry(t *testing.T) {
	g := newRenewRig(t, "web-1")
	csr, err := g.r.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(g.dir, identityKey+".next")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("agent.key.next: %v %v", fi, err)
	}
	certPEM, caPEM := g.issue(csr, "web-1")

	// A certificate of another server name.
	_, _, csr2, _ := pki.NewAgentKey("")
	other, err := g.mgr.SignAgent(csr2, "web-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.Install(string(pki.PEMCert(other.DER)), caPEM); err == nil {
		t.Fatal("a certificate for another key and name was installed")
	}
	// A hub CA other than the pinned one.
	g2 := newRenewRig(t, "web-1")
	if err := g.r.Install(certPEM, string(g2.mgr.CAPEM())); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("another CA: %v", err)
	}
	// An oversized request.
	if err := g.r.Install(strings.Repeat("A", MaxIdentityInstall+1), caPEM); err == nil {
		t.Fatal("oversized request accepted")
	}
	if g.exists(identityCert + ".next") {
		t.Fatal("a refused install left agent.crt.next behind")
	}
	// The right one.
	if err := g.r.Install(certPEM, caPEM); err != nil {
		t.Fatalf("install: %v", err)
	}
	if LoadNext(g.data, os.Geteuid(), time.Now(), "web-1") == nil {
		t.Fatal("the installed pair does not load")
	}
	if LoadNext(g.data, os.Geteuid(), time.Now(), "other-name") != nil {
		t.Fatal("the pair loaded for another name")
	}
	// A certificate that does not expire later than the current one: the same expiry, and an older one.
	for what, earlier := range map[string]time.Duration{"the same expiry": 0, "an older certificate": 24 * time.Hour} {
		g3 := newRenewRig(t, "web-1")
		csr3, _ := g3.r.NewCSR()
		g3.set(g3.clock().Add(-earlier)) // from the rig's clock: time.Now() may be a second further by now
		blk, _ := pem.Decode([]byte(csr3))
		old, err := g3.mgr.SignAgent(blk.Bytes, "web-1")
		if err != nil {
			t.Fatal(err)
		}
		if err := g3.r.Install(string(pki.PEMCert(old.DER)), string(g3.mgr.CAPEM())); err == nil || !strings.Contains(err.Error(), "later") {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// Every refusal leaves the current key and certificate byte for byte as they were.
func TestInstallRefusalKeepsCurrentIdentity(t *testing.T) {
	g := newRenewRig(t, "web-1")
	before := func() (string, string) {
		k, _ := os.ReadFile(filepath.Join(g.dir, identityKey))
		c, _ := os.ReadFile(filepath.Join(g.dir, identityCert))
		return string(k), string(c)
	}
	k0, c0 := before()
	if err := g.r.Install("x", "y"); err == nil {
		t.Fatal("an install with no renewal in progress was accepted")
	}
	csr, _ := g.r.NewCSR()
	certPEM, _ := g.issue(csr, "web-1")
	if err := g.r.Install(certPEM, string(newRenewRig(t, "x").mgr.CAPEM())); err == nil {
		t.Fatal("a foreign CA was accepted")
	}
	k1, c1 := before()
	if k0 != k1 || c0 != c1 {
		t.Fatal("a refusal changed the current identity")
	}
	if _, name, err := LoadIdentity(g.data, os.Geteuid(), time.Now()); err != nil || name != "web-1" {
		t.Fatalf("the current identity no longer loads: %q %v", name, err)
	}
	// A new request replaces an unfinished renewal's key.
	first, _ := os.ReadFile(filepath.Join(g.dir, identityKey+".next"))
	if _, err := g.r.NewCSR(); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(filepath.Join(g.dir, identityKey+".next"))
	if string(first) == string(second) {
		t.Fatal("the unfinished renewal's key was kept")
	}
}

// A promotion that stopped between its two renames (the key moved, the certificate not yet) is
// finished by the roll-forward that LoadIdentity runs, which every dial attempt runs.
func TestHalfPromotionRollsForwardInDialLoop(t *testing.T) {
	g := newRenewRig(t, "web-1")
	csr, _ := g.r.NewCSR()
	certPEM, caPEM := g.issue(csr, "web-1")
	if err := g.r.Install(certPEM, caPEM); err != nil {
		t.Fatal(err)
	}
	// The first rename only.
	if err := os.Rename(filepath.Join(g.dir, identityKey+".next"), filepath.Join(g.dir, identityKey)); err != nil {
		t.Fatal(err)
	}
	c, name, err := LoadIdentity(g.data, os.Geteuid(), time.Now())
	if err != nil || name != "web-1" {
		t.Fatalf("a half promotion was not finished: %v", err)
	}
	if g.exists(identityCert + ".next") {
		t.Fatal("agent.crt.next was not moved into place")
	}
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	if sn := pki.SerialOf(leaf); sn == "" {
		t.Fatal("no serial")
	}
	// A complete pair (both .next files) is never rolled forward by itself.
	g2 := newRenewRig(t, "web-1")
	csr2, _ := g2.r.NewCSR()
	c2, ca2 := g2.issue(csr2, "web-1")
	if err := g2.r.Install(c2, ca2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadIdentity(g2.data, os.Geteuid(), time.Now()); err != nil || !g2.exists(identityKey+".next") || !g2.exists(identityCert+".next") {
		t.Fatalf("a complete renewal pair was touched by the roll-forward: %v", err)
	}
	// An unfinished renewal (a key with no certificate) is kept until the next request replaces it.
	g3 := newRenewRig(t, "web-1")
	_, _ = g3.r.NewCSR()
	if LoadNext(g3.data, os.Geteuid(), time.Now(), "web-1") != nil {
		t.Fatal("a key without a certificate counted as a usable pair")
	}
	if _, _, err := LoadIdentity(g3.data, os.Geteuid(), time.Now()); err != nil || !g3.exists(identityKey+".next") {
		t.Fatalf("an unfinished renewal was thrown away: %v", err)
	}
}

func TestPromoteAndDropNextFiles(t *testing.T) {
	g := newRenewRig(t, "web-1")
	csr, _ := g.r.NewCSR()
	certPEM, caPEM := g.issue(csr, "web-1")
	if err := g.r.Install(certPEM, caPEM); err != nil {
		t.Fatal(err)
	}
	DropNext(g.data, os.Geteuid())
	if g.exists(identityKey+".next") || g.exists(identityCert+".next") {
		t.Fatal("DropNext left files")
	}
	csr, _ = g.r.NewCSR()
	certPEM, caPEM = g.issue(csr, "web-1")
	_ = g.r.Install(certPEM, caPEM)
	want, _ := os.ReadFile(filepath.Join(g.dir, identityCert+".next"))
	if err := PromoteNext(g.data, os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(g.dir, identityCert))
	if string(got) != string(want) || g.exists(identityKey+".next") || g.exists(identityCert+".next") {
		t.Fatal("PromoteNext did not move the pair into place")
	}
	if _, _, err := LoadIdentity(g.data, os.Geteuid(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

// dialState: the renewal certificate first; after its 401 the current one; after both 401s they
// alternate; with no pair everything resets.
func TestDialStateChoosesNextThenCurrentThenAlternates(t *testing.T) {
	var st dialState
	if st.choose(false) {
		t.Fatal("used a pair that does not exist")
	}
	if !st.choose(true) {
		t.Fatal("did not try the renewal certificate first")
	}
	st.nextRefused = true
	if st.choose(true) {
		t.Fatal("kept using a refused renewal certificate")
	}
	st.both = true
	seen := []bool{st.choose(true), st.choose(true), st.choose(true), st.choose(true)}
	if seen[0] == seen[1] || seen[0] != seen[2] || seen[1] != seen[3] {
		t.Fatalf("not alternating: %v", seen)
	}
	if st.choose(false); st.nextRefused || st.both {
		t.Fatal("a vanished pair did not reset the state")
	}
}

// A complete .next pair may be the one the running session authenticated with: a new request is
// refused and the pair stays; an unfinished key alone is replaced as before.
func TestNewCSRNeverDeletesACompletePair(t *testing.T) {
	g := newRenewRig(t, "web-1")
	csr, err := g.r.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	// A key without its certificate is an unfinished renewal: replaced.
	if _, err := g.r.NewCSR(); err != nil {
		t.Fatalf("an unfinished pair blocked a new request: %v", err)
	}
	csr, err = g.r.NewCSR()
	if err != nil {
		t.Fatal(err)
	}
	certPEM, caPEM := g.issue(csr, "web-1")
	if err := g.r.Install(certPEM, caPEM); err != nil {
		t.Fatal(err)
	}
	keyBefore, _ := os.ReadFile(filepath.Join(g.dir, identityKey+".next"))
	g.r.promote = func(string, int) error { return errors.New("operation not permitted") } // the move keeps failing
	if _, err := g.r.NewCSR(); !errors.Is(err, ErrRenewalInProgress) || !strings.Contains(err.Error(), "could not be moved over agent.crt") {
		t.Fatalf("a second request with a complete pair: %v", err)
	}
	keyAfter, _ := os.ReadFile(filepath.Join(g.dir, identityKey+".next"))
	if string(keyBefore) != string(keyAfter) || !g.exists(identityCert+".next") {
		t.Fatal("the complete pair was changed or deleted")
	}
	if LoadNext(g.data, os.Geteuid(), time.Now(), "web-1") == nil {
		t.Fatal("the pair no longer loads")
	}
}

// A complete pair that expires later than the current certificate is a renewal whose move failed:
// a new request tries the move once, and goes on when it works.
func TestNewCSRTriesToMoveALaterPairOnce(t *testing.T) {
	g := newRenewRig(t, "web-1")
	csr, _ := g.r.NewCSR()
	certPEM, caPEM := g.issue(csr, "web-1")
	if err := g.r.Install(certPEM, caPEM); err != nil {
		t.Fatal(err)
	}
	moves := 0
	g.r.promote = func(data string, euid int) error { moves++; return PromoteNext(data, euid) }
	if _, err := g.r.NewCSR(); err != nil {
		t.Fatalf("a movable later pair blocked a new request: %v", err)
	}
	if moves != 1 {
		t.Fatalf("the move was tried %d times", moves)
	}
	got, _ := os.ReadFile(filepath.Join(g.dir, identityCert))
	if string(got) != certPEM {
		t.Fatal("the renewed certificate is not agent.crt after the move")
	}
	if !g.exists(identityKey+".next") || g.exists(identityCert+".next") {
		t.Fatal("the new request did not leave a fresh key only")
	}
}
