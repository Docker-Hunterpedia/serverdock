package proxy

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddytls"
	"github.com/caddyserver/certmagic"
)

// D6: presence and trust are read per request, never tracked by us. Nothing here
// touches caddytls.TLS.managing (an unlocked map written by Manage and Cleanup),
// so HasCertificateForSubject is never called (TestNeverReadsTLSManaging). The
// lookup is the package-level AllMatchingCertificates, which takes certCacheMu
// (race-checked in the step 1 spike, V7).

// matchingCerts is the lookup; tests replace it.
var matchingCerts = func(name string) (certs []certmagic.Certificate) {
	// caddytls keeps its certificate cache in a package variable that is nil until the
	// tls app has been provisioned (before the first load, after Stop): the lookup then
	// panics. Nothing is cached then, so the answer is "none".
	defer func() {
		if recover() != nil {
			certs = nil
		}
	}()
	return caddytls.AllMatchingCertificates(name)
}

// now is the clock of this file's checks; tests replace it.
var now = time.Now

// panelLeafDER is the file-loaded panel leaf, which is never a managed
// certificate: it is left out of every lookup. Set by the Applier at Start.
var panelLeafDER atomic.Pointer[[]byte]

// systemRoots returns the pool trusted() verifies against; tests replace it.
// A nil pool or an empty one makes trusted() false.
var systemRoots = x509.SystemCertPool

// trustCache holds the results of trusted(), keyed by (SHA-256 of the leaf, name).
// It is cleared on every load (Applier.commit), so a changed root pool or issuer
// setting cannot leave a stale answer.
var trustCache struct {
	mu    sync.Mutex
	pool  *x509.CertPool
	known bool
	// hasRoots is whether pool has any certificate, computed once when the pool is
	// read (not per miss).
	hasRoots bool
	m        map[trustKey]bool
}

type trustKey struct {
	sum  [32]byte
	name string
}

// resetTrust drops the cached verdicts and the cached root pool.
func resetTrust() {
	trustCache.mu.Lock()
	trustCache.m, trustCache.pool, trustCache.known, trustCache.hasRoots = nil, nil, false, false
	trustCache.mu.Unlock()
}

// managedCerts are the in-date managed certificates matching name, excluding the
// panel leaf.
func managedCerts(name string) []*x509.Certificate {
	var out []*x509.Certificate
	leaf := panelLeafDER.Load()
	t := now()
	for _, c := range matchingCerts(name) {
		if c.Leaf == nil || len(c.Certificate.Certificate) == 0 {
			continue
		}
		if leaf != nil && bytes.Equal(c.Certificate.Certificate[0], *leaf) {
			continue
		}
		if t.Before(c.Leaf.NotBefore) || t.After(c.Leaf.NotAfter) {
			continue
		}
		out = append(out, c.Leaf)
	}
	return out
}

// present: an upload is in the map (expired or not), or a managed certificate in
// date matches the name. A waiting upload name has no map entry, so it is not
// present.
func present(name string) bool {
	if uploadedPresent(name) {
		return true
	}
	if isUploadName(name) {
		return false // a straggler managed certificate is not this name's certificate
	}
	return len(managedCerts(name)) > 0
}

// trusted: a managed certificate in date for which Verify succeeds with the system
// roots, DNSName = the name, the intermediates of the cached chain and the current
// time. Staging, internal-issuer and private-directory certificates are present
// but not trusted. A host with no system roots never trusts anything.
func trusted(name string) bool {
	_, ok := trustedNotBefore(name)
	return ok
}

// trustedNotBefore is trusted(name) that also says when the newest trusted
// certificate became valid (D14 reads it as the basis of the redirect's failure rule).
func trustedNotBefore(name string) (time.Time, bool) {
	if isUploadName(name) {
		return time.Time{}, false // an upload is present but never trusted (D6)
	}
	var nb time.Time
	found := false
	for _, c := range matchingCerts(name) {
		if c.Leaf == nil || len(c.Certificate.Certificate) == 0 {
			continue
		}
		if leaf := panelLeafDER.Load(); leaf != nil && bytes.Equal(c.Certificate.Certificate[0], *leaf) {
			continue
		}
		if verified(c, name) {
			found = true
			if c.Leaf.NotBefore.After(nb) {
				nb = c.Leaf.NotBefore
			}
		}
	}
	return nb, found
}

func verified(c certmagic.Certificate, name string) bool {
	t := now()
	if t.Before(c.Leaf.NotBefore) || t.After(c.Leaf.NotAfter) {
		return false
	}
	key := trustKey{sum: sha256.Sum256(c.Certificate.Certificate[0]), name: name}
	trustCache.mu.Lock()
	if v, ok := trustCache.m[key]; ok {
		trustCache.mu.Unlock()
		return v
	}
	if !trustCache.known {
		// x509.SystemCertPool caches its result in the standard library; reading it again
		// is cheap, and the verdicts cached here are cleared on every load anyway.
		trustCache.pool, _ = systemRoots()
		trustCache.hasRoots = trustCache.pool != nil && len(trustCache.pool.Subjects()) > 0 //nolint:staticcheck // only to see whether the pool is empty
		trustCache.known = true
	}
	pool, hasRoots := trustCache.pool, trustCache.hasRoots
	trustCache.mu.Unlock()
	ok := false
	if hasRoots {
		inter := x509.NewCertPool()
		for _, der := range c.Certificate.Certificate[1:] {
			if ic, err := x509.ParseCertificate(der); err == nil {
				inter.AddCert(ic)
			}
		}
		_, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool, Intermediates: inter, CurrentTime: t})
		ok = err == nil
	}
	trustCache.mu.Lock()
	if trustCache.m == nil {
		trustCache.m = map[trustKey]bool{}
	}
	if len(trustCache.m) < 1024 { // bounded: names x certificates are few
		trustCache.m[key] = ok
	}
	trustCache.mu.Unlock()
	return ok
}

// NoSystemRoots reports whether this host has no system CA certificates (plan 0006
// D6: panel.status then says so).
func NoSystemRoots() bool {
	p, err := systemRoots()
	return err != nil || p == nil || len(p.Subjects()) == 0 //nolint:staticcheck // see above
}
