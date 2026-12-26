package proxy

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Uploaded certificates (plan 0006 D11, D12). The private key reaches the agent
// through tls_cert_put, lives only here, in memory, and never enters the JSON
// config, a log line or an error. The map is one atomic pointer to an immutable
// value, so a handshake costs one map read and a replacement is one pointer swap
// with no Caddy load.

// certMap is the uploaded certificates by exact name. nil means "none". Server mode
// only (nothing stores it in agent mode).
var certMap atomic.Pointer[map[string]*tls.Certificate]

// staleUploads are names whose entry in certMap belongs to an earlier life of the
// domain: a load that committed a part without the name marked it, so switching the
// domain back to an upload does not serve the old certificate until a new put. A
// put clears the mark, a drop removes the entry. nil means none.
var staleUploads atomic.Pointer[map[string]bool]

// panelLeaf is the file-loaded panel certificate: what the manager answers for a
// listed name that has no upload (a nil answer plus the global deny would fail the
// handshake, V11).
var panelLeaf atomic.Pointer[tls.Certificate]

// putMu serialises the writers of certMap. Readers never take it.
var putMu sync.Mutex

// MaxUploaded is the most uploaded certificates held (one per domain, D16).
const MaxUploaded = domains.MaxTotal

// uploadedPresent reports whether name has an uploaded certificate in the map
// (expired or not).
func uploadedPresent(name string) bool { return usableUpload(name) != nil }

// usableUpload is the upload for name, or nil when there is none or it is stale.
func usableUpload(name string) *tls.Certificate {
	if st := staleUploads.Load(); st != nil && (*st)[name] {
		return siteCert(name)
	}
	if m := certMap.Load(); m != nil && (*m)[name] != nil {
		return (*m)[name]
	}
	return siteCert(name)
}

// wildcardOf is the wildcard that covers name: one label only, "" for a name with none.
func wildcardOf(name string) string {
	label, parent, ok := strings.Cut(name, ".")
	if !ok || label == "*" {
		return ""
	}
	return "*." + parent
}

// markStaleUploads marks every entry whose name is not in keep (the committed part's
// uploaded names). Called under no lock of ours except putMu.
func markStaleUploads(keep []string) {
	putMu.Lock()
	defer putMu.Unlock()
	markStaleSites(keep)
	m := certMap.Load()
	if m == nil {
		return
	}
	in := map[string]bool{}
	for _, k := range keep {
		in[k] = true
	}
	next := map[string]bool{}
	if old := staleUploads.Load(); old != nil {
		for k := range *old {
			if _, ok := (*m)[k]; ok {
				next[k] = true
			}
		}
	}
	for name := range *m {
		if !in[name] {
			next[name] = true
		}
	}
	if len(next) == 0 {
		staleUploads.Store(nil)
		return
	}
	staleUploads.Store(&next)
}

// clearStale removes name from the stale set (putMu held).
func clearStale(name string) {
	old := staleUploads.Load()
	if old == nil || !(*old)[name] {
		return
	}
	next := map[string]bool{}
	for k := range *old {
		if k != name {
			next[k] = true
		}
	}
	if len(next) == 0 {
		staleUploads.Store(nil)
		return
	}
	staleUploads.Store(&next)
}

var errKeyMismatch = errors.New("the key does not match the certificate")

// loadPair checks that a chain and a key belong together and loads them, with Leaf set:
// certmagic and Go read it at every handshake (D12).
func loadPair(chainPEM, keyPEM []byte) (*domains.Structure, *tls.Certificate, error) {
	st, err := domains.CheckStructure(chainPEM, keyPEM)
	if err != nil {
		return nil, nil, err
	}
	pair, err := tls.X509KeyPair(chainPEM, keyPEM)
	if err != nil || len(pair.Certificate) == 0 {
		return nil, nil, errKeyMismatch
	}
	if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
		return nil, nil, err
	}
	return st, &pair, nil
}

// PutCertificate checks structure and safety (the agent's half of D11) and stores
// the certificate for host, replacing any earlier one. It returns the SHA-256 of
// the leaf. Dates, names and usage are not looked at: an expired upload still
// loads. The key never appears in an error.
func PutCertificate(host string, chainPEM, keyPEM []byte) (string, error) {
	if err := proxyspec.ValidDomainName(host); err != nil {
		return "", fmt.Errorf("%w: the name is not valid", ErrCertRefused)
	}
	st, pair, err := loadPair(chainPEM, keyPEM)
	if errors.Is(err, errKeyMismatch) {
		return "", fmt.Errorf("%w: %v", ErrCertRefused, err)
	}
	if err != nil {
		if r, ok := domains.IsRefusal(err); ok {
			return "", fmt.Errorf("%w: %s", ErrCertRefused, r.Msg)
		}
		return "", fmt.Errorf("%w: the certificate could not be read", ErrCertRefused)
	}
	sum := sha256.Sum256(pair.Certificate[0])
	if hex.EncodeToString(sum[:]) != st.SHA256 {
		return "", fmt.Errorf("%w: the certificate could not be read", ErrCertRefused)
	}
	putMu.Lock()
	defer putMu.Unlock()
	next := cloneCerts()
	if _, exists := next[host]; !exists && len(next) >= MaxUploaded {
		return "", fmt.Errorf("%w: too many uploaded certificates", ErrCertRefused)
	}
	next[host] = pair
	certMap.Store(&next)
	clearStale(host)
	return st.SHA256, nil
}

// DropCertificate removes host's upload (a name with none is not an error).
func DropCertificate(host string) {
	putMu.Lock()
	defer putMu.Unlock()
	next := cloneCerts()
	delete(next, host)
	clearStale(host)
	if len(next) == 0 {
		certMap.Store(nil)
		return
	}
	certMap.Store(&next)
}

func cloneCerts() map[string]*tls.Certificate {
	out := map[string]*tls.Certificate{}
	if m := certMap.Load(); m != nil {
		for k, v := range *m {
			out[k] = v
		}
	}
	return out
}

// ListCertificates is the uploaded names with the SHA-256 of each leaf, sorted: the
// boot comparison of D4. Public data only.
func ListCertificates() []UploadedCert {
	out := []UploadedCert{}
	if m := certMap.Load(); m != nil {
		st := staleUploads.Load()
		for h, c := range *m {
			sum := sha256.Sum256(c.Certificate[0])
			out = append(out, UploadedCert{Host: h, SHA256: hex.EncodeToString(sum[:]), Stale: st != nil && (*st)[h]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// uploadedCert is the upload for host, or nil (cert_status).
func uploadedCert(host string) *tls.Certificate { return usableUpload(host) }

// committedUploaded is the uploaded names of the committed part. For such a name a
// managed certificate in certmagic's cache is not its certificate (the connection
// policy never reads the cache for it): present, trusted and CertStatus ignore it.
var committedUploaded atomic.Pointer[map[string]bool]

func setCommittedUploaded(names []string) {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	committedUploaded.Store(&m)
}

func isUploadName(name string) bool {
	m := committedUploaded.Load()
	return m != nil && (*m)[name]
}
