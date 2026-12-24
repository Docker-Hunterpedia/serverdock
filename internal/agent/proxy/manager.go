package proxy

import (
	"context"
	"crypto/tls"
	"errors"
	"slices"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/certmagic"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Manager is tls.get_certificate.serverdock, the certificate manager of D12: it
// answers a handshake for an uploaded name from certMap, and never returns nil.
//
// The policy that lists the uploaded names carries explicit issuers that are never
// used, and the global permission (serverdock_deny) refuses every on-demand
// request, so no handshake can start an order. A listed name with no entry
// (waiting for an upload, key lost, put refused) gets the panel leaf: a nil
// answer plus the deny would fail the handshake before certmagic's own fallback
// (V11).
type Manager struct {
	// Panel are the panel's names: an uploaded wildcard never answers for one of them. Such a
	// name gets here while it has no certificate of its own (a paused panel domain).
	Panel []string `json:"panel,omitempty"`
}

const managerVia = "serverdock"

// CaddyModule implements caddy.Module.
func (Manager) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "tls.get_certificate." + managerVia, New: func() caddy.Module { return new(Manager) }}
}

var errNoPanelLeaf = errors.New("serverdock: no certificate is available")

// GetCertificate returns the upload for the exact, normalised server name or the wildcard one
// label up, else
// the panel leaf, else an error. It never returns (nil, nil).
func (m Manager) GetCertificate(_ context.Context, hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if hello != nil {
		// D2's Host function: without it "UP.example.com" or a trailing dot would get
		// the panel leaf instead of the upload.
		if key, ok := domains.NormaliseHost(hello.ServerName); ok {
			if c := usableUpload(key); c != nil {
				return c, nil
			}
			if c := usableUpload(wildcardOf(key)); c != nil && !slices.Contains(m.Panel, key) {
				return c, nil
			}
		}
	}
	if p := panelLeaf.Load(); p != nil {
		return p, nil
	}
	return nil, errNoPanelLeaf
}

var _ certmagic.Manager = Manager{}
