package domains

import (
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
	// CodeDNSFailed is a DNS-01 check that failed before Let's Encrypt said anything (plan 0041).
	CodeDNSFailed = "dns_failed"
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
// rate limit. Boulder takes the host from its configuration (wfe2 `unpauseURL`), so
// the host is not in its source: portal.letsencrypt.org is what real production error
// texts show (confirmed in plan 0006 step 14; the sources are in
// testdata/paused_identifier.txt). Staging uses portal-staging.letsencrypt.org, which is
// deliberately not listed (testdata/paused_identifier_staging.txt).
var pausedPortalHosts = [...]string{"portal.letsencrypt.org"}

// pausedPrefix and pausedPath are fixed by Boulder's wfe2/wfe.go (the message built
// where probs.Paused is sent) and unpause/unpause.go (GetForm = "/sfe/v1/unpause").
const (
	pausedPrefix = "Your account is temporarily prevented from requesting certificates for "
	pausedPath   = "/sfe/v1/unpause"
)

// StripTokens removes the value of every `jwt=` parameter in CA text: the unpause link
// carries a token that would let its reader unpause the account, and it must never
// reach a row, an audit entry or a log (plan 0006 Revision 8, review fix 7).
//
// It also masks the contact e-mail: a CA's rejection can quote the address (a mailto: URL
// or a plain addr-spec), and that text is stored where a read token can see it (security
// review L2). The literal contact "default" of certmagic's unnamed account is kept, since
// it is what tells the two apart.
func StripTokens(s string) string {
	s = jwtRe().ReplaceAllString(s, "jwt=...")
	s = mailtoRe().ReplaceAllStringFunc(s, func(m string) string {
		if strings.EqualFold(m, "mailto:default") {
			return m
		}
		return "mailto:..."
	})
	return addrRe().ReplaceAllString(s, "...@...")
}

var mailtoRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?i)mailto:[^\s,;"'<>()\]\\]*`) })
var addrRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`) })

// CutText cuts s to at most max bytes on a rune boundary.
func CutText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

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
	p := Problem{Code: CodeOther, Detail: StripTokens(detail)}
	if code, ok := strings.CutPrefix(problemType, checkProblemPrefix); ok && IsDNSCheckCode(code) {
		p.Code, p.Detail = code, ""
		return p
	}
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
		if low := strings.ToLower(detail); strings.Contains(low, "mailto:default") || strings.Contains(low, "@default") ||
			strings.Contains(low, `email "default"`) || strings.Contains(low, `email 'default'`) { // the last two: Pebble's wording (recorded at step 11)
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
