package agentops

import "github.com/Docker-Hunterpedia/serverdock/internal/agent"

// Plan 0046 D: certificates whose key is made on the server that uses them. Track D fills
// this file.

// SiteCerts are the certificates this agent holds keys for (DATA/site-certs).
type SiteCerts interface {
	// Has reports whether a certificate is installed for exactly this name.
	Has(host string) bool
}

// NewSiteCerts keeps them under data. Nil: there are none, and the two ops are not served.
func NewSiteCerts(data string) SiteCerts { return nil }

// siteCertOps are site_cert_request and site_cert_install.
func (h *handlers) siteCertOps() map[string]agent.Handler { return nil }

// siteCertCaps is site_certs/1 where the two ops are served: only with the proxy.
func (h *handlers) siteCertCaps() []string { return nil }
