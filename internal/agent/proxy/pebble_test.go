package proxy

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

// Pebble (a test ACME CA) for the tests that need real issuance (plan 0006 step 11). The
// harness is internal/testpebble: binaries (PEBBLE_BIN, CHALLTESTSRV_BIN, PEBBLE_CERTS)
// or the official images pinned by digest (PEBBLE_IMAGE, CHALLTESTSRV_IMAGE,
// PEBBLE_CERTS; the pebble CI job). Every test that needs it skips, with the reason,
// when neither is set. This file only gives the proxy tests their short names.

type pebble struct {
	*testpebble.Pebble
	dirURL  string
	root    string // pebble.minica.pem
	chalMgm string
	mgmtURL string
}

type pebbleOpts struct {
	validity   int // seconds; 0 = 90 days
	httpPort   int // where Pebble's HTTP-01 validation connects
	tlsPort    int // where Pebble's TLS-ALPN-01 validation connects
	retryAfter int
}

func pebbleImages() (pebbleImg, chalImg string) { return testpebble.Images() }

func needPebble(t *testing.T) { t.Helper(); testpebble.Need(t) }

func startPebble(t *testing.T, o pebbleOpts) *pebble {
	t.Helper()
	p := testpebble.Start(t, testpebble.Opts{Validity: o.validity, HTTPPort: o.httpPort, TLSPort: o.tlsPort, RetryAfter: o.retryAfter})
	return &pebble{Pebble: p, dirURL: p.DirURL, root: p.Root, chalMgm: p.ChalMgm, mgmtURL: p.MgmtURL}
}

func (p *pebble) mgmt(path string, body map[string]any) { p.Mgmt(path, body) }
func (p *pebble) unreachable(host string)               { p.Unreachable(host) }
func (p *pebble) count(sub string) int                  { return p.Count(sub) }
func (p *pebble) issued() int                           { return p.Issued() }
func (p *pebble) invalid() int                          { return p.Invalid() }
func (p *pebble) failedValidations(name string) int     { return p.FailedValidations(name) }
func (p *pebble) validationTimes(name string) []time.Time {
	return p.ValidationTimes(name)
}
func (p *pebble) issuanceRoot() *x509.CertPool { return p.IssuanceRoot() }
