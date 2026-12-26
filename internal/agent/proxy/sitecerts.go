package proxy

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Certificates whose key is made on the server that uses them (plan 0046 D). The key is
// written to DATA/site-certs and read from there; it is in no op, log line or error.
// <hash of the name>.next is a key that waits for its certificate; <hash>.pem is the chain
// and the key in one file, so one rename replaces both.

const (
	// MaxSiteCerts is the most names one server holds keys for.
	MaxSiteCerts = 256
	siteDir      = "site-certs"
	// waitingKeyAge is how long a key waits for its certificate.
	waitingKeyAge = 90 * 24 * time.Hour
	// expiredCertAge is how long an expired certificate stays: nothing removes the one of a
	// removed domain, and it would count towards MaxSiteCerts for good.
	expiredCertAge = 90 * 24 * time.Hour
)

// siteMap is the installed certificates by exact name. Uploads (certMap) come first.
var siteMap atomic.Pointer[map[string]*tls.Certificate]

// staleSites are names a committed route list left out: a domain that went back to an
// automatic certificate must not be answered with this one. Listing the name clears it.
var staleSites atomic.Pointer[map[string]bool]

func siteCert(name string) *tls.Certificate {
	if st := staleSites.Load(); st != nil && (*st)[name] {
		return nil
	}
	if m := siteMap.Load(); m != nil {
		return (*m)[name]
	}
	return nil
}

// markStaleSites is called with every committed route list's uploaded names (putMu held).
func markStaleSites(keep []string) {
	m := siteMap.Load()
	if m == nil {
		return
	}
	next := map[string]bool{}
	for name := range *m {
		if !slices.Contains(keep, name) {
			next[name] = true
		}
	}
	staleSites.Store(&next)
}

// setSite puts or (nil) removes a name in the map.
func setSite(host string, pair *tls.Certificate) {
	putMu.Lock()
	defer putMu.Unlock()
	next := map[string]*tls.Certificate{}
	if m := siteMap.Load(); m != nil {
		maps.Copy(next, *m)
	}
	if pair == nil {
		delete(next, host)
	} else {
		next[host] = pair
	}
	siteMap.Store(&next)
	if st := staleSites.Load(); st != nil && (*st)[host] {
		rest := maps.Clone(*st)
		delete(rest, host)
		staleSites.Store(&rest)
	}
}

// SiteCerts keeps the keys and certificates of one server.
type SiteCerts struct {
	dir string
	now func() time.Time
	mu  sync.Mutex // one op at a time on the files
	log *slog.Logger
}

// sweep removes what no certificate will come for: a temporary file a kill left, which may
// hold a key (only at open, when no write runs), a waiting key older than waitingKeyAge, and
// a certificate that ended expiredCertAge ago.
// It runs at open and at a request, never on a timer.
func (s *SiteCerts) sweep(temporary bool) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		old := false
		if strings.HasSuffix(e.Name(), ".next") {
			info, err := e.Info()
			old = err == nil && s.now().Sub(info.ModTime()) > waitingKeyAge
		}
		if hash, ok := strings.CutSuffix(e.Name(), ".pem"); ok {
			if host, pair, err := s.load(hash); err == nil && s.now().Sub(pair.Leaf.NotAfter) > expiredCertAge {
				setSite(host, nil)
				old = true
			}
		}
		if old || temporary && strings.HasPrefix(e.Name(), ".tmp-") {
			_ = os.Remove(filepath.Join(s.dir, e.Name())) // tried again at the next open
		}
	}
}

// OpenSiteCerts reads the certificates under data into the map. It is called before the
// saved routes are applied, so a restart without the panel serves them. A file that cannot
// be read is logged by its file name and left out.
func OpenSiteCerts(data string, log *slog.Logger) *SiteCerts {
	s := &SiteCerts{dir: filepath.Join(data, siteDir), now: time.Now, log: log}
	siteMap.Store(nil)
	staleSites.Store(nil)
	s.sweep(true)
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn("the certificates of this server could not be read", "err", err)
		}
		return s
	}
	for _, e := range entries {
		hash, ok := strings.CutSuffix(e.Name(), ".pem")
		if !ok {
			continue
		}
		host, pair, err := s.load(hash)
		if err != nil {
			log.Warn("a certificate of this server could not be read", "file", e.Name())
			continue
		}
		setSite(host, pair)
	}
	return s
}

func siteHash(host string) string {
	sum := sha256.Sum256([]byte(host))
	return hex.EncodeToString(sum[:])
}

// load reads <hash>.pem; the name is the one of the leaf's names that has this hash.
func (s *SiteCerts) load(hash string) (string, *tls.Certificate, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, hash+".pem"))
	if err != nil {
		return "", nil, err
	}
	pair, err := tls.X509KeyPair(raw, raw) // each side takes its own blocks
	if err != nil {
		return "", nil, errors.New("not a certificate with its key")
	}
	if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
		return "", nil, err
	}
	for _, n := range pair.Leaf.DNSNames {
		if n = strings.ToLower(n); siteHash(n) == hash {
			return n, &pair, nil
		}
	}
	return "", nil, errors.New("the certificate is for another name")
}

// HasSiteCert reports whether a certificate made on this server is loaded for the name.
func HasSiteCert(host string) bool {
	m := siteMap.Load()
	return m != nil && (*m)[host] != nil
}

// Has reports whether a certificate is installed for exactly this name.
func (s *SiteCerts) Has(host string) bool { return HasSiteCert(host) }

// Request makes a new key for host, keeps it beside the certificate in use and answers
// with a signing request (PEM) for exactly that name. An earlier waiting key is replaced.
func (s *SiteCerts) Request(host string) (string, error) {
	if proxyspec.ValidDomainName(host) != nil {
		return "", fmt.Errorf("%w: the name is not valid", ErrCertRefused)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := siteHash(host)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	s.sweep(false)
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return "", err
	}
	held := map[string]bool{}
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".pem"); ok {
			held[n] = true
		} else if n, ok := strings.CutSuffix(e.Name(), ".next"); ok {
			held[n] = true
		}
	}
	if !held[hash] && len(held) >= MaxSiteCerts {
		return "", fmt.Errorf("%w: this server already holds %d certificates of your own", ErrCertRefused, MaxSiteCerts)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, domains.SiteCSRTemplate(host), key)
	if err != nil {
		return "", err
	}
	if err := s.write(hash+".next", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})), nil
}

// Install takes the signed chain for the waiting key and serves it from now on; the one in
// use serves until then. An empty chain removes the name with its keys.
func (s *SiteCerts) Install(host, chain string) error {
	if proxyspec.ValidDomainName(host) != nil {
		return fmt.Errorf("%w: the name is not valid", ErrCertRefused)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := siteHash(host)
	next, installed := filepath.Join(s.dir, hash+".next"), filepath.Join(s.dir, hash+".pem")
	if chain == "" {
		setSite(host, nil)
		for _, f := range []string{next, installed} {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	c, err := domains.CheckSiteChain(host, []byte(chain), s.now())
	if err != nil {
		if r, ok := domains.IsRefusal(err); ok {
			return fmt.Errorf("%w: %s", ErrCertRefused, r.Msg)
		}
		return fmt.Errorf("%w: the certificate could not be read", ErrCertRefused)
	}
	key, err := os.ReadFile(next)
	if errors.Is(err, fs.ErrNotExist) {
		// The answer of an earlier install was lost: the same certificate is in use.
		if _, pair, lerr := s.load(hash); lerr == nil {
			if sum := sha256.Sum256(pair.Certificate[0]); hex.EncodeToString(sum[:]) == c.SHA256 {
				setSite(host, pair)
				return nil
			}
		}
		return fmt.Errorf("%w: no signing request is waiting for this name; ask for a new one", ErrCertRefused)
	}
	if err != nil {
		return err
	}
	_, pair, err := loadPair(c.PEM, key)
	if err != nil {
		return fmt.Errorf("%w: the certificate was not made from this server's signing request", ErrCertRefused)
	}
	if err := s.write(hash+".pem", bytes.Join([][]byte{c.PEM, key}, nil)); err != nil {
		return err
	}
	setSite(host, pair)
	DropCertificate(host) // a stored certificate the name had before would come first
	// The certificate is stored and served: a key file that stays behind is not a failed install.
	if err := os.Remove(next); err != nil {
		s.log.Warn("the file of a finished signing request could not be removed", "err", err.Error())
	}
	return nil
}

// write replaces a file in the directory: 0600, synced, then renamed over the old one.
func (s *SiteCerts) write(name string, data []byte) error {
	f, err := os.CreateTemp(s.dir, ".tmp-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing left after the rename
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.dir, name)); err != nil {
		return err
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
