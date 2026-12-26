package agentops

import (
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// DomainFromSpec is the one conversion of a domain on the wire into the proxy's (plan 0041), so
// no field is lost on one of two ways. rules are the site rules d.Rules names. ok is false for
// a page this build does not know.
func DomainFromSpec(d DomainSpec, rules *proxyspec.SiteRules) (proxyspec.Domain, bool) {
	out := proxyspec.Domain{Host: d.Host, Test: d.Test, Paused: d.Paused, Rules: rules, Redirect: d.Redirect,
		Challenge: d.Challenge, Via: d.Via, Proxied: d.Proxied, Block: d.Block,
		Guard: d.Guard, Closed: d.Closed, Site: d.Site}
	switch d.Page {
	case "":
		out.Upstream = d.Upstream // the shape is checked by TLSPart.Validate
	case PageNotRunning:
		out.Static = proxyspec.NotRunning()
	case PageMaintenance:
		out.Static = proxyspec.Maintenance()
	default:
		return proxyspec.Domain{}, false
	}
	return out, true
}

// needsNewNames reports whether a holds a name that an older agent must not serve from its
// saved state: DNS-01, a wildcard, the tunnel or a blocked name. The version of proxy-state.json asks it
// (plan 0040, step 40-A).
// A certificate of the server's own (plan 0046 D) is one too: an older agent cannot serve it.
func (a ApplyArgs) needsNewNames() bool {
	if a.Tunnel || len(a.Uploaded) > 0 {
		return true
	}
	for _, d := range a.Domains {
		if d.Challenge != "" || d.Via != "" || d.Block || strings.HasPrefix(d.Host, "*.") {
			return true
		}
	}
	return false
}
