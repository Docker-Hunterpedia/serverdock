package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Plan 0006 step 4: app domains, the panel domain, the ACME settings and the
// names whose certificate is uploaded. They are the "TLS/domain part" of the
// config (TLSPart); what each name answers (the upstream or the page) is only in
// the host table (hosttable.go), so a deploy never changes the config.

// MaxDomains is the cap of one proxy_apply (plan 0006 D13, D16).
const MaxDomains = domains.MaxTotal

// Domain is one app domain.
type Domain struct {
	// Host is the ASCII, lowercase name without a trailing dot (domains.ParseName).
	Host string
	// Upstream is "ip:port" (an IPv4 literal, as for AppRoute) or empty.
	Upstream string
	// Static is the page served when there is no upstream; both empty means "not
	// running" (the boot base config, before the first route apply).
	Static *Static
	// Test asks for test certificates (staging issuer).
	Test bool
	// Paused leaves the name out of the config (D10a): it keeps its route, and so
	// its table entry, but gets no ACME order.
	Paused bool
}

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
}

// Empty reports whether the part adds nothing to the config.
func (p TLSPart) Empty() bool {
	return len(p.Domains) == 0 && p.PanelDomain == "" && len(p.Uploaded) == 0
}

// Hash is the config hash of the part (D3). It covers only inputs an admin
// controls and the applied pause flags: never an upstream, a page, the clock or
// anything a certificate event changes, so a deploy cannot change it.
func (p TLSPart) Hash() string {
	type d struct {
		H string `json:"h"`
		T bool   `json:"t,omitempty"`
		P bool   `json:"p,omitempty"`
	}
	in := struct {
		D  []d      `json:"d"`
		PD string   `json:"pd"`
		PP bool     `json:"pp,omitempty"`
		A  ACME     `json:"a"`
		U  []string `json:"u"`
	}{PD: p.PanelDomain, PP: p.PanelPaused, A: p.ACME}
	for _, x := range p.Domains {
		in.D = append(in.D, d{x.Host, x.Test, x.Paused})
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

// ValidName is the check every domain name sent to the proxy passes: braces are
// refused first, the name must already be in its ASCII, lowercase form, and it
// must qualify for a public certificate (E2, E3, D13).
func ValidName(s string) error {
	if !noBraces(s) {
		return fmt.Errorf("a name holds a brace")
	}
	n, err := domains.ParseName(s)
	if err != nil || n.ASCII != s {
		return fmt.Errorf("%q is not a domain name in its ASCII form", clip(s))
	}
	if !certmagic.SubjectQualifiesForPublicCert(s) {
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
	for _, d := range p.Domains {
		if err := ValidName(d.Host); err != nil {
			return err
		}
		if seen[d.Host] {
			return fmt.Errorf("a domain appears twice")
		}
		seen[d.Host] = true
		if (d.Upstream != "") && d.Static != nil {
			return fmt.Errorf("a domain has both an upstream and a page")
		}
		if d.Upstream != "" {
			if err := checkUpstream(d.Upstream); err != nil {
				return err
			}
		}
		if d.Static != nil {
			if err := checkStatic(d.Static); err != nil {
				return err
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

// automated returns the names of p that may reach the tls app: not paused, valid
// for a public certificate. A name Caddy would treat as local is left out here
// whatever the caller did (E3, invariant (c)); the second result lists them.
func (p TLSPart) automated(skip map[string]bool) (prod, test, left []string) {
	up := map[string]bool{}
	for _, u := range p.Uploaded {
		up[u] = true
	}
	for _, d := range p.Domains {
		if ValidName(d.Host) != nil {
			left = append(left, d.Host)
			continue
		}
		if d.Paused || up[d.Host] || skip[d.Host] { // an uploaded name is never sent to a CA (D11); a panel host never gets a certificate here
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

// uploaded returns the uploaded names that pass the generator's gate, sorted.
func (p TLSPart) uploaded(skip map[string]bool) []string {
	var out []string
	for _, u := range p.Uploaded {
		if ValidName(u) == nil && !skip[u] {
			out = append(out, u)
		}
	}
	sort.Strings(out)
	return out
}

// checkPanelHosts refuses a domain, an uploaded name or the panel domain that is one
// of the --panel-host names: such a name is a panel host (route A, the control plane),
// never an app domain (D4, D16).
func (p TLSPart) checkPanelHosts(panelHosts []string) error {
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
