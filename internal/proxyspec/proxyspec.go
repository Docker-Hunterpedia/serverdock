// Package proxyspec holds the plain data and the validation of the edge proxy's desired
// state (routes, domains, ACME settings, certificate status). It imports no Caddy, so the
// agent's op handlers and the slim worker agent link it without the proxy (plan 0032 D1).
// internal/agent/proxy aliases these names and implements the proxy.
package proxyspec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Bodies of the static pages an app route can serve.
const (
	BodyNotRunning  = "This app is not running (ServerDock)\n"
	BodyMaintenance = "Deploying, back in a moment\n"
)

// AppRoute is one exposed app: plain HTTP on :Port, either proxied to an
// upstream or answered with a static page. Exactly one of Upstream and Static
// is set.
type AppRoute struct {
	Port int
	// Upstream is "ip:port": an IPv4 literal, never a name or a socket.
	Upstream string
	// Pool are the addresses to share requests between when there are several containers
	// (plan 0043, A); Upstream stays the first. Empty: only Upstream.
	Pool []string
	// Static is the page served when there is no upstream (the serverdock_app
	// handler writes it; it never reaches the reverse_proxy).
	Static *Static
	// Rules are the app's site rules (plan 0037); nil: none.
	Rules *SiteRules
	// Site: the port serves a static site's files; then there is no upstream and no page.
	Site *SiteRef
	// Guard and Closed are as in Domain.
	Guard  int64
	Closed bool
}

// SiteRef names the published folder of a static site (plan 0043): it is served from the
// agent's data folder, never from a path in a request.
type SiteRef struct {
	Service int64 `json:"service"`
	Deploy  int64 `json:"deploy"`
	SPA     bool  `json:"spa,omitempty"`
	// Page is the other kind (plan 0063): the one file of a status page, for a domain only.
	// Service and Deploy are then zero.
	Page int64 `json:"page,omitempty"`
}

// Static is a fixed response.
type Static struct {
	Status     int    // 400..599
	Body       string // no placeholders ("{")
	RetryAfter int    // seconds, 0 = no header
}

// NotRunning is the page for an app with no running container.
func NotRunning() *Static { return &Static{Status: 503, Body: BodyNotRunning} }

// Maintenance is the page served during a stop-first gap.
func Maintenance() *Static { return &Static{Status: 503, Body: BodyMaintenance, RetryAfter: 10} }

// ErrNotStarted is returned by Apply before Start (or after Stop): app routes
// are applied only on top of the already loaded panel.
var ErrNotStarted = errors.New("proxy: the panel config is not loaded")

// ErrBadDesired wraps a refusal of the desired state's domain part.
var ErrBadDesired = errors.New("proxy: the domain settings are not valid")

// ErrCertRefused is a refused tls_cert_put. Its text is fixed wording (the refusal
// of domains.CheckStructure, or one of ours); it never holds PEM or key text.
var ErrCertRefused = errors.New("proxy: the certificate was refused")

// Desired is the complete state proxy_apply sends: the public-port routes, the
// domain part and the break-glass switch (table only).
type Desired struct {
	Routes []AppRoute
	TLS    TLSPart
	// KeepIP is the "keep the panel working on the IP address" switch (D14). It
	// lives in the host table only: toggling it loads nothing.
	KeepIP bool
	// PanelFailedAt is when the control plane last saw a cert_failed of kind
	// unauthorized, dns or connection for the panel domain (zero: none known). It only
	// seeds the redirect's failure rule; events seen by this process add to it (D14).
	PanelFailedAt time.Time
}

// Result is what ApplyDesired reports besides an error.
type Result struct {
	// Failed are the public ports that could not be bound.
	Failed []int
	// ConfigError is set when the domain part could not be loaded and the previous
	// part keeps serving (D3); it is a fixed sentence, never Caddy's text. It stays
	// set on later applies until a new part loads or the retry path succeeds.
	ConfigError string
	// Loads is how many caddy.Load calls this apply made (plan 0006 step 7 counts
	// restarts with it).
	Loads int
}

// MaxStatusHosts bounds one cert_status.
const MaxStatusHosts = MaxDomains

// Certificate sources reported by CertStatus.
const (
	SourceUpload  = "upload"
	SourceManaged = "managed"
	SourceNone    = "none"
)

// HostStatus is the public state of one name's certificate (D13). It holds public
// data only: no key, no chain, no path.
type HostStatus struct {
	Host      string
	Source    string
	Present   bool
	Trusted   bool
	NotBefore time.Time
	NotAfter  time.Time
	Issuer    string // the issuer's common name, cleaned, at most 128 bytes
	SHA256    string // of the leaf
	// Plan 0041: the wildcard whose certificate serves the name meanwhile, and the last
	// failed order.
	CoveredBy string
	FailCode  string
	FailedAt  time.Time
}

// DNS01Request is one TXT record an enrolled server asks the hub to set or remove, and
// DNS01Done the answer to the one before (plan 0041). Op is "present" or "cleanup"; all
// empty means nothing to do.
type DNS01Request struct {
	ID    int64  `json:"id,omitempty"`
	Op    string `json:"op,omitempty"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}

// DNS01Done answers the request with that ID. Code is ServerDock's own word for a failure.
type DNS01Done struct {
	ID   int64  `json:"id"`
	OK   bool   `json:"ok"`
	Code string `json:"code,omitempty"`
}

// The values of DNS01Request.Op.
const (
	DNS01Present = "present"
	DNS01Cleanup = "cleanup"
)

// UploadedCert is one entry of ListCertificates.
type UploadedCert struct {
	Host   string
	SHA256 string
	// Stale is true when the entry is held but not served (an earlier life of the
	// name, D12): the control plane re-puts it from its database.
	Stale bool
}

// MaxDomains is the cap of one proxy_apply (plan 0006 D13, D16).
const MaxDomains = domains.MaxTotal

// Domain is one app domain.
type Domain struct {
	// Host is the ASCII, lowercase name without a trailing dot (domains.ParseName).
	Host string
	// Upstream is "ip:port" (an IPv4 literal, as for AppRoute) or empty.
	Upstream string
	// Pool is as in AppRoute. A table value.
	Pool []string
	// Static is the page served when there is no upstream; both empty means "not
	// running" (the boot base config, before the first route apply).
	Static *Static
	// Site is as in AppRoute.
	Site *SiteRef
	// Test asks for test certificates (staging issuer).
	Test bool
	// Paused leaves the name out of the config (D10a): it keeps its route, and so
	// its table entry, but gets no ACME order.
	Paused bool
	// Rules are the app's site rules and Redirect sends the whole name elsewhere (plan 0037).
	// Table values: neither is in the config hash.
	Rules    *SiteRules
	Redirect *HostRedirect
	// Plan 0041. Challenge is "" (HTTP-01) or ChallengeDNS; Via is "" (direct), ViaTunnel or
	// ViaMoving. Both are config inputs. Proxied (the name is behind Cloudflare) is a table
	// value. Block is a row that only stops a wildcard from answering for this name: a table
	// value too, never automated.
	Challenge string
	Via       string
	Proxied   bool
	Block     bool
	// Plan 0040. Guard is the service whose protection applies, 0: none. Closed: without that
	// policy nobody is let in. Table values.
	Guard  int64
	Closed bool
}

// The values of Domain.Challenge and Domain.Via beside "".
const (
	ChallengeDNS = "dns"
	ViaTunnel    = "tunnel"
	ViaMoving    = "moving"
)

// ACME is the certificate-authority part of the config (D9). The zero value is
// Let's Encrypt production with no contact e-mail.
type ACME struct {
	// Directory is an https URL (http only for a loopback host, for tests); empty
	// means Let's Encrypt production.
	Directory string
	// Email is the optional contact address.
	Email string
	// CARootFile is a PEM file of roots trusted only for Directory.
	CARootFile string
	// Issuer is "" (acme) or "internal" (hidden, tests and the bench: it adds the pki
	// app with install_trust false).
	Issuer string
}

// IssuerInternal is the ACME.Issuer value that selects Caddy's internal issuer.
const IssuerInternal = "internal"

// TLSPart is everything of the Caddy config that domains add. Two parts with the
// same Hash produce the same JSON.
type TLSPart struct {
	Domains []Domain
	// PanelDomain is the panel's own name, or "".
	PanelDomain string
	ACME        ACME
	// Uploaded are the names whose certificate is uploaded (step 5's manager
	// policy); each must be one of Domains.
	Uploaded []string
	// PanelPaused leaves the panel domain out of automation (D10a: the restart budget
	// paused it) while it stays a panel host: routing, HSTS and the redirect are unchanged.
	PanelPaused bool
	// PanelFailedAt seeds the redirect's failure rule (D14); it is a table value, not
	// a config input: it is in no hash and no Caddy JSON.
	PanelFailedAt time.Time
	// Tunnel: this server has a tunnel, so the proxy also listens on its socket (plan 0041).
	Tunnel bool
}

// Empty reports whether the part adds nothing to the config.
func (p TLSPart) Empty() bool {
	return len(p.Domains) == 0 && p.PanelDomain == "" && len(p.Uploaded) == 0 && !p.Tunnel
}

// Hash is the config hash of the part (D3). It covers only inputs an admin
// controls and the applied pause flags: never an upstream, a page, the clock or
// anything a certificate event changes, so a deploy cannot change it.
func (p TLSPart) Hash() string {
	type d struct {
		H string `json:"h"`
		T bool   `json:"t,omitempty"`
		P bool   `json:"p,omitempty"`
		C string `json:"c,omitempty"`
		V string `json:"v,omitempty"`
	}
	in := struct {
		D  []d      `json:"d"`
		PD string   `json:"pd"`
		PP bool     `json:"pp,omitempty"`
		A  ACME     `json:"a"`
		U  []string `json:"u"`
		T  bool     `json:"tun,omitempty"`
	}{PD: p.PanelDomain, PP: p.PanelPaused, A: p.ACME, T: p.Tunnel}
	for _, x := range p.Domains {
		if !x.Block {
			in.D = append(in.D, d{x.Host, x.Test, x.Paused, x.Challenge, x.Via})
		}
	}
	sort.Slice(in.D, func(i, j int) bool { return in.D[i].H < in.D[j].H })
	in.U = append(in.U, p.Uploaded...)
	sort.Strings(in.U)
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// noBraces reports whether s holds neither "{" nor "}" (E2: Caddy expands
// {file.*} and {env.*} placeholders in most string fields).
func noBraces(s string) bool { return !strings.ContainsAny(s, "{}") }

// publicCert reports whether a name qualifies for a public certificate. It is certmagic's
// SubjectQualifiesForPublicCert, registered by the proxy package (SetPublicCertCheck), so
// this package links no Caddy: the slim agent (plan 0032) has no proxy and no certmagic.
// Until it is set every name is refused (fail closed).
var publicCert func(string) bool

// SetPublicCertCheck registers the public-certificate test; the proxy package calls it
// from init.
func SetPublicCertCheck(f func(string) bool) { publicCert = f }

// ValidName is the check every domain name sent to the proxy passes: braces are
// refused first, the name must already be in its ASCII, lowercase form, and it
// must qualify for a public certificate (E2, E3, D13).
func ValidName(s string) error { return validName(s, domains.ParseName) }

// ValidDomainName is ValidName for an app domain of the edge proxy, which may be a wildcard
// (domains.ParseDomainName, plan 0041) or a private name (domains.Private, plan 0046 G): one that
// is served with an uploaded certificate only, so Automated never takes it.
func ValidDomainName(s string) error { return validName(s, domains.ParseDomainName) }

func validName(s string, parse func(string) (domains.Name, error)) error {
	if !noBraces(s) {
		return fmt.Errorf("a name holds a brace")
	}
	n, err := parse(s)
	if err != nil || n.ASCII != s {
		return fmt.Errorf("%q is not a domain name in its ASCII form", clip(s))
	}
	if !domains.Private(n.ASCII) && (publicCert == nil || !publicCert(s)) {
		return fmt.Errorf("%q does not qualify for a public certificate", clip(s))
	}
	return nil
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// ValidateACME checks the ACME settings the agent accepts (D9 (b), D13): no
// braces anywhere, an https directory (http only on a loopback host) and an
// absolute CA root path.
func ValidateACME(a ACME) error {
	for _, s := range []string{a.Directory, a.Email, a.CARootFile, a.Issuer} {
		if !noBraces(s) {
			return fmt.Errorf("an ACME setting holds a brace")
		}
	}
	if a.Issuer != "" && a.Issuer != "acme" && a.Issuer != IssuerInternal {
		return fmt.Errorf("unknown issuer")
	}
	if a.Directory != "" {
		u, err := url.Parse(a.Directory)
		if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
			return fmt.Errorf("the ACME directory must be an https URL")
		}
	}
	if a.Email != "" {
		if _, err := domains.CheckEmail(a.Email); err != nil {
			return fmt.Errorf("the ACME e-mail is not valid")
		}
	}
	if a.CARootFile != "" && !strings.HasPrefix(a.CARootFile, "/") {
		return fmt.Errorf("the CA root file must be an absolute path")
	}
	return nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.Unmap().IsLoopback()
}

// Validate checks a TLSPart as proxy_apply does: at most MaxDomains, unique valid
// names, a valid panel domain that is not an app domain, valid ACME settings,
// uploaded names that are app domains, pages and upstreams of the right shape.
func (p TLSPart) Validate() error {
	if len(p.Domains) > MaxDomains {
		return fmt.Errorf("at most %d domains", MaxDomains)
	}
	seen := map[string]bool{}
	given := map[string]bool{}
	for _, u := range p.Uploaded {
		given[u] = true
	}
	for _, d := range p.Domains {
		if err := ValidDomainName(d.Host); err != nil {
			return err
		}
		// No authority is asked for a private name (plan 0046 G): it comes with a certificate
		// that is uploaded, or only as a block row.
		if domains.Private(d.Host) && !given[d.Host] && !d.Block {
			return fmt.Errorf("a private name has no uploaded certificate")
		}
		if seen[d.Host] {
			return fmt.Errorf("a domain appears twice")
		}
		seen[d.Host] = true
		if d.Site != nil && (d.Upstream != "" || d.Static != nil) {
			return fmt.Errorf("a domain has both a site and an upstream or a page")
		}
		if (d.Upstream != "") && d.Static != nil {
			return fmt.Errorf("a domain has both an upstream and a page")
		}
		if d.Upstream != "" {
			if err := checkUpstream(d.Upstream); err != nil {
				return err
			}
		}
		if err := CheckPool(d.Upstream, d.Pool); err != nil {
			return err
		}
		if d.Static != nil {
			if err := checkStatic(d.Static); err != nil {
				return err
			}
		}
		if d.Rules != nil {
			if err := d.Rules.Validate(); err != nil {
				return err
			}
		}
		if d.Redirect != nil {
			if err := ValidName(d.Redirect.Host); err != nil {
				return err
			}
			if d.Redirect.Host == d.Host {
				return fmt.Errorf("a domain is redirected to itself")
			}
		}
	}
	if p.PanelDomain != "" {
		if err := ValidName(p.PanelDomain); err != nil {
			return err
		}
		if seen[p.PanelDomain] {
			return fmt.Errorf("the panel domain is also an app domain")
		}
	}
	if err := ValidateACME(p.ACME); err != nil {
		return err
	}
	up := map[string]bool{}
	for _, h := range p.Uploaded {
		if !noBraces(h) || !seen[h] {
			return fmt.Errorf("an uploaded name is not an app domain")
		}
		if up[h] {
			return fmt.Errorf("an uploaded name appears twice")
		}
		up[h] = true
	}
	return nil
}

// MaxPool is the most addresses one pool holds (the most containers of a service).
const MaxPool = 20

// CheckPool checks the addresses requests are shared between: only with an upstream, each
// like it, at most MaxPool.
func CheckPool(upstream string, pool []string) error {
	switch {
	case len(pool) == 0:
		return nil
	case upstream == "":
		return fmt.Errorf("a pool needs an upstream")
	case len(pool) > MaxPool:
		return fmt.Errorf("a pool holds at most %d addresses", MaxPool)
	}
	for _, u := range pool {
		if err := checkUpstream(u); err != nil {
			return err
		}
	}
	return nil
}

// checkUpstream: an IPv4 literal and a port, as for AppRoute.
func checkUpstream(u string) error {
	host, port, err := net.SplitHostPort(u)
	if err != nil {
		return fmt.Errorf("the upstream must be an IPv4 address and a port")
	}
	ip, err := netip.ParseAddr(host)
	p, perr := strconv.Atoi(port)
	if err != nil || !ip.Is4() || ip.String() != host || perr != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
		return fmt.Errorf("the upstream must be an IPv4 address and a port")
	}
	return nil
}

func checkStatic(s *Static) error {
	if s.Status < 400 || s.Status > 599 || s.RetryAfter < 0 || s.RetryAfter > 3600 || len(s.Body) > 1024 || !noBraces(s.Body) {
		return fmt.Errorf("bad static page")
	}
	return nil
}

// NeedsCertificate reports whether a name reached by via has a certificate here: one that is
// only reached through the tunnel has none (plan 0041). Cloudflare ends its TLS.
func NeedsCertificate(via string) bool { return via != ViaTunnel }

// Automated returns the names of p that may reach the tls app: not paused, valid
// for a public certificate. A name Caddy would treat as local is left out here
// whatever the caller did (E3, invariant (c)); the second result lists them.
func (p TLSPart) Automated(skip map[string]bool) (prod, test, left []string) {
	up := map[string]bool{}
	for _, u := range p.Uploaded {
		up[u] = true
	}
	for _, d := range p.Domains {
		if ValidDomainName(d.Host) != nil || (domains.Private(d.Host) && !up[d.Host] && !d.Block && NeedsCertificate(d.Via)) {
			left = append(left, d.Host)
			continue
		}
		if d.Block || d.Paused || up[d.Host] || skip[d.Host] || !NeedsCertificate(d.Via) { // an uploaded name is never sent to a CA (D11); a panel host never gets a certificate here
			continue
		}
		if d.Test {
			test = append(test, d.Host)
		} else {
			prod = append(prod, d.Host)
		}
	}
	if p.PanelDomain != "" {
		if ValidName(p.PanelDomain) == nil && !skip[p.PanelDomain] {
			if !p.PanelPaused {
				prod = append(prod, p.PanelDomain)
			}
		} else {
			left = append(left, p.PanelDomain)
		}
	}
	sort.Strings(prod)
	sort.Strings(test)
	return prod, test, left
}

// UploadedNames returns the uploaded names that pass the generator's gate, sorted.
func (p TLSPart) UploadedNames(skip map[string]bool) []string {
	var out []string
	for _, u := range p.Uploaded {
		if ValidDomainName(u) == nil && !skip[u] {
			out = append(out, u)
		}
	}
	sort.Strings(out)
	return out
}

// CheckPanelHosts refuses a domain, an uploaded name or the panel domain that is one
// of the --panel-host names: such a name is a panel host (route A, the control plane),
// never an app domain (D4, D16).
func (p TLSPart) CheckPanelHosts(panelHosts []string) error {
	set := panelSet(panelHosts)
	if len(set) == 0 {
		return nil
	}
	for _, d := range p.Domains {
		if k, ok := domains.NormaliseHost(d.Host); ok && set[k] {
			return fmt.Errorf("a domain is one of the panel's own names")
		}
	}
	for _, u := range p.Uploaded {
		if k, ok := domains.NormaliseHost(u); ok && set[k] {
			return fmt.Errorf("an uploaded name is one of the panel's own names")
		}
	}
	if k, ok := domains.NormaliseHost(p.PanelDomain); ok && p.PanelDomain != "" && set[k] {
		return fmt.Errorf("the panel domain is one of the panel's own names")
	}
	return nil
}

// panelSet is the normalised --panel-host names.
func panelSet(names []string) map[string]bool {
	set := map[string]bool{}
	for _, n := range names {
		if k, ok := domains.NormaliseHost(n); ok {
			set[k] = true
		}
	}
	return set
}
