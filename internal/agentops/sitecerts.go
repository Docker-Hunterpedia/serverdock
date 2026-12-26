package agentops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0046 D: certificates whose key is made on the server that uses them. No op takes or
// returns a key.

// SiteCerts keeps them: *proxy.SiteCerts in the full binary. The worker agent has no proxy
// and no SiteCerts, so it serves neither op and links none of that code.
type SiteCerts interface {
	// Has reports whether a certificate is installed for exactly this name.
	Has(host string) bool
	// Request makes a new key for host and answers with a signing request.
	Request(host string) (csr string, err error)
	// Install takes the signed chain; an empty one removes the name.
	Install(host, chain string) error
}

// siteCertOps are site_cert_request and site_cert_install.
func (h *handlers) siteCertOps() map[string]agent.Handler {
	if h.SiteCerts == nil {
		return nil
	}
	return map[string]agent.Handler{agent.OpSiteCertRequest: h.siteCertRequest, agent.OpSiteCertInstall: h.siteCertInstall}
}

// siteCertCaps is site_certs/1 where the two ops are served: only with the proxy.
func (h *handlers) siteCertCaps() []string {
	if h.SiteCerts == nil || !h.ProxyFacts.On {
		return nil
	}
	return []string{agent.CapSiteCerts}
}

func (h *handlers) siteCertRequest(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a SiteCertRequestArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	csr, err := h.SiteCerts.Request(a.Host)
	if err != nil {
		return nil, h.siteCertError("site_cert_request", a.Host, err)
	}
	return SiteCertRequestResult{CSR: csr}, nil
}

func (h *handlers) siteCertInstall(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a SiteCertInstallArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.SiteCerts.Install(a.Host, a.Chain); err != nil {
		return nil, h.siteCertError("site_cert_install", a.Host, err)
	}
	return SiteCertInstallResult{OK: true}, nil
}

func (h *handlers) siteCertError(op, host string, err error) error {
	if errors.Is(err, proxyspec.ErrCertRefused) {
		return opErr(agent.CodeInvalid, "%v", err)
	}
	h.Log.Warn(op+" failed", "host", agent.CleanText(host, 253), "err", err) // a file error: a path, never its content
	return opErr(agent.CodeConflict, "the certificate could not be written on this server")
}
