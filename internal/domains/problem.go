package domains

import (
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Certificate error codes recorded on a domain (plan 0006, "Diagnostics and the UI
// copy"). They are the `acme_*` rows of the copy table.
const (
	CodeConnection      = "acme_connection"
	CodeUnauthorized    = "acme_unauthorized"
	CodeDNS             = "acme_dns"
	CodeRateLimited     = "acme_rate_limited"
	CodeRejected        = "acme_rejected"
	CodeContactDefault  = "acme_contact_default"
	CodeIdentifierPause = "acme_identifier_paused"
	CodeOther           = "acme_other"
)

// ACME problem types (RFC 8555 §6.7), the only ones the classifier knows.
const (
	problemPrefix       = "urn:ietf:params:acme:error:"
	problemConnection   = problemPrefix + "connection"
	problemUnauthorized = problemPrefix + "unauthorized"
	problemDNS          = problemPrefix + "dns"
	problemRateLimited  = problemPrefix + "rateLimited"
	problemRejected     = problemPrefix + "rejectedIdentifier"
	problemCAA          = problemPrefix + "caa"
	problemContact      = problemPrefix + "invalidContact"
)

// pausedPortalHosts is the allowlist of portal hosts a Let's Encrypt "paused
// identifier" message may name. The match is exact; anything else is an ordinary
// rate limit. Departure recorded in plan 0006 Revision 8: Boulder takes the host
// from its configuration (wfe2 `unpauseURL`), so this host is the planner's reading
// of Let's Encrypt's published portal address and step 14 must confirm it.
var pausedPortalHosts = [...]string{"acme-v02.api.letsencrypt.org"}

// pausedPrefix and pausedPath are fixed by Boulder's wfe2/wfe.go (the message built
// where probs.Paused is sent) and unpause/unpause.go (GetForm = "/sfe/v1/unpause").
const (
	pausedPrefix = "Your account is temporarily prevented from requesting certificates for "
	pausedPath   = "/sfe/v1/unpause"
)

var jwtRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`jwt=[A-Za-z0-9._~%+=/-]*`) })
var retryAfterRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`retry after (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}) UTC`)
})

// MaxEventDetail bounds the stored CA text (D7).
const MaxEventDetail = 300

// Problem is what ClassifyProblem makes of one certificate failure.
type Problem struct {
	Code string
	// Detail is the cleaned CA text with any token removed (a paused-identifier
	// message carries a JWT that would let the reader unpause the account).
	Detail string
	// RetryAfter is the time a rate-limit message names, zero when it names none.
	RetryAfter time.Time
	// LEPaused is true for Let's Encrypt's paused-identifier message.
	LEPaused bool
	// Portal is the portal address as cleaned text (host and path only, never a
	// link made from CA text and never the token), for LEPaused.
	Portal string
}

// PortalHostAllowed reports whether host is exactly an allowlisted portal host.
func PortalHostAllowed(host string) bool {
	for _, h := range pausedPortalHosts {
		if host == h {
			return true
		}
	}
	return false
}

// ClassifyProblem maps an ACME problem (its type URN and cleaned detail, as the agent
// passes them) to a certificate error code. Never by matching the whole error text:
// the type decides, and the detail is only read for the three shapes below.
func ClassifyProblem(problemType, detail string) Problem {
	p := Problem{Code: CodeOther, Detail: jwtRe().ReplaceAllString(detail, "jwt=...")}
	switch problemType {
	case problemConnection:
		p.Code = CodeConnection
	case problemUnauthorized:
		p.Code = CodeUnauthorized
	case problemDNS:
		p.Code = CodeDNS
	case problemRejected, problemCAA:
		p.Code = CodeRejected
	case problemContact:
		if strings.Contains(strings.ToLower(detail), "mailto:default") || strings.Contains(strings.ToLower(detail), "default") {
			p.Code = CodeContactDefault
		}
	case problemRateLimited:
		p.Code = CodeRateLimited
		if portal, ok := pausedPortal(detail); ok {
			p.Code, p.LEPaused, p.Portal = CodeIdentifierPause, true, portal
			break
		}
		if m := retryAfterRe().FindStringSubmatch(detail); m != nil {
			if t, err := time.Parse("2006-01-02 15:04:05", m[1]); err == nil {
				p.RetryAfter = t.UTC()
			}
		}
	}
	return p
}

// pausedPortal recognises Let's Encrypt's paused-identifier message: the fixed
// sentence, then "Please visit: https://<allowlisted host>/sfe/v1/unpause?jwt=...".
// It returns the host and path only.
func pausedPortal(detail string) (string, bool) {
	if !strings.HasPrefix(detail, pausedPrefix) {
		return "", false
	}
	_, link, ok := strings.Cut(detail, "Please visit: ")
	if !ok {
		return "", false
	}
	if i := strings.IndexAny(link, " \t"); i >= 0 {
		link = link[:i]
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !PortalHostAllowed(u.Hostname()) || u.Path != pausedPath {
		return "", false
	}
	return "https://" + u.Hostname() + u.Path, true
}
