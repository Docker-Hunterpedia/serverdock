package proxy

import (
	"net/http"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Serving a static site (plan 0043, C) is track 43-C's: everything here is its stub.

// SiteRef is proxyspec.SiteRef.
type SiteRef = proxyspec.SiteRef

// SetSiteRoot names the folder the published sites are in. The server calls it at its start.
func SetSiteRoot(_ string) {}

// serveSite answers a request for a static site, after its logins and rules.
func serveSite(w http.ResponseWriter, _ *http.Request, _ SiteRef, _ Visit) error {
	s := NotRunning()
	writePage(w, s.Status, []byte(s.Body), "")
	return nil
}
