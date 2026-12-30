package deploy

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The domain actions (plan 0006 steps 6 and 7). Each one that changes what the proxy
// serves puts its database write in the mutate function of Routes, so it runs under
// the route lock, committed before the apply that follows, and never holds a write
// transaction across proxy_apply.

// DomainOut is one domain as the API shows it. It carries public data only: never a
// key, never the chain.
type DomainOut struct {
	Name    string `json:"name" doc:"the ASCII name"`
	Unicode string `json:"unicode,omitempty" doc:"the Unicode form, when it differs from the ASCII one"`
	Service string `json:"service" doc:"<project>/<service> the domain belongs to; empty for a status page's name"`
	// StatusPage is set for a status page's name: it is changed on that page only.
	StatusPage int64  `json:"status_page,omitempty" doc:"the status page this name serves"`
	Primary    bool   `json:"primary,omitempty" doc:"the service's oldest domain that serves the app itself, not one that redirects: what SD_FQDN is"`
	Source     string `json:"source" doc:"automatic or upload"`
	// Challenge is set for an automatic certificate only.
	Challenge string `json:"challenge,omitempty" doc:"how an automatic certificate is proved: http or dns (a DNS check)"`
	Test      bool   `json:"test_certs,omitempty" doc:"uses Let's Encrypt's test service"`
	State     string `json:"state" doc:"secure, setting_up, test, not_public, paused, needs_action, expired or unknown"`
	Code      string `json:"code,omitempty" doc:"the row of the diagnostics table that explains the state"`
	// DaysLeft is set for an upload with 30 days or fewer left.
	DaysLeft         int    `json:"days_left,omitempty"`
	Detail           string `json:"detail,omitempty" doc:"the CA's cleaned problem text for the last failure"`
	Issuer           string `json:"issuer,omitempty"`
	NotBefore        string `json:"not_before,omitempty"`
	NotAfter         string `json:"not_after,omitempty"`
	SHA256           string `json:"sha256,omitempty"`
	CloudflareOrigin bool   `json:"cloudflare_origin,omitempty"`
	CertificateID    int64  `json:"certificate_id,omitempty" doc:"upload: the stored certificate the domain uses"`
	CertificateName  string `json:"certificate_name,omitempty"`
	// Serves counts the preview names that this wildcard's certificate serves (plan 0045):
	// each gets a certificate of its own when the wildcard is removed.
	Serves           int    `json:"serves_names,omitempty" doc:"a wildcard: preview names it serves, each of which needs its own certificate once it is removed"`
	ObtainedAt       string `json:"obtained_at,omitempty"`
	PausedUntil      string `json:"paused_until,omitempty" doc:"when ServerDock tries again (UTC); empty for a name Let's Encrypt paused"`
	RetryAvailableAt string `json:"retry_available_at,omitempty" doc:"when Try again now becomes available, if it is not available now"`
	RouteError       string `json:"route_error,omitempty" doc:"why the proxy leaves this name out"`
	// Message is the copy for Code: heading, what happened, what to do (plain text).
	Message *domains.Message `json:"message,omitempty"`
	// RedirectTo is the domain this one sends its visitors to ("" serves the app).
	RedirectTo        string `json:"redirect_to,omitempty" doc:"the domain of the same service this one sends its visitors to; absent: it serves the app"`
	RedirectPermanent bool   `json:"redirect_permanent,omitempty"`
	// DNS is the main finding of the last domains.check on this domain; domains.list
	// never runs one. The whole result is what domains.check returns.
	DNS *DNSSummaryOut `json:"dns,omitempty"`
	dnsDomainOut
	SiteCertificate *SiteCertOut `json:"site_certificate,omitempty" doc:"the certificate of your own authority, made on the server of the app; present once a signing request was asked for"`
}

// DNSSummaryOut is the stored result of the last domains.check, in short.
type DNSSummaryOut struct {
	CheckedAt string          `json:"checked_at" doc:"when the check ran (UTC)"`
	Code      string          `json:"code"`
	Message   domains.Message `json:"message"`
}

// DomainsOut is the output of domains.list.
type DomainsOut struct {
	Domains []DomainOut `json:"domains"`
	// ConfigError is set when the proxy could not apply the latest domain settings.
	ConfigError string `json:"config_error,omitempty"`
	BootError   string `json:"boot_error,omitempty" doc:"why the proxy started with the panel alone"`
	// Attention lists problems with the uploaded certificates held by the proxy.
	Attention []string `json:"attention,omitempty"`
	// IgnoredEvents counts certificate events for names with no domain (since start).
	IgnoredEvents int64 `json:"ignored_events,omitempty"`
	NoRoots       bool  `json:"no_roots,omitempty" doc:"this server has no system CA certificates, so trust cannot be confirmed"`
}

// DomainChangeOut is the output of the actions that change a domain.
type DomainChangeOut struct {
	Domain   DomainOut `json:"domain"`
	Applied  bool      `json:"applied" doc:"the proxy serves this change now"`
	Notice   string    `json:"notice,omitempty"`
	Warnings []string  `json:"warnings,omitempty"`
	dnsChangeOut
}

// DomainListIn is the input of domains.list.
type DomainListIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service>; omit for every domain"`
}

// Validate implements actions.Validator.
func (in DomainListIn) Validate() error {
	if in.Service == "" {
		return nil
	}
	_, _, err := splitRef(in.Service)
	return err
}

// DomainAddIn is the input of domains.add.
type DomainAddIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name" doc:"the domain name; Unicode names are converted"`
	Source  string `json:"source,omitempty" doc:"automatic (default) or upload"`
	Test    bool   `json:"test_certs,omitempty" doc:"use Let's Encrypt's test service (automatic only)"`
	// AcceptNames is the list a names_covered refusal showed, sent back (plan 0041).
	AcceptNames []string `json:"accept_names,omitempty" doc:"the names of apps on other servers that a DNS check covers, as the refusal names_covered listed them"`
	dnsAddIn
	viaAddIn
}

// Validate implements actions.Validator.
func (in DomainAddIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	switch in.Source {
	case "", "automatic", "upload":
	default:
		return errors.New("source must be automatic or upload")
	}
	if in.Source == "upload" && in.Test {
		return errors.New("test certificates apply to automatic certificates only")
	}
	if len(in.AcceptNames) > domains.MaxTotal {
		return errors.New("accept_names holds too many names")
	}
	if _, err := domains.ParseDomainName(in.Name); err != nil {
		return errors.New("the domain name isn't valid")
	}
	if err := in.validateVia(); err != nil {
		return err
	}
	if in.Via == "tunnel" && (in.dns().Create || in.dns().Proxied) {
		return errors.New("a tunnel domain gets its own record: leave dns out")
	}
	return in.validateDNS()
}

// DomainRefIn names one domain.
type DomainRefIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in DomainRefIn) Validate() error {
	if _, err := domains.ParseDomainName(in.Name); err != nil {
		return errors.New("the domain name isn't valid")
	}
	return nil
}

// DomainMoveIn is the input of domains.move.
type DomainMoveIn struct {
	Name    string `json:"name"`
	Service string `json:"service" doc:"<project>/<service> to move it to"`
}

// Validate implements actions.Validator.
func (in DomainMoveIn) Validate() error {
	if err := (DomainRefIn{Name: in.Name}).Validate(); err != nil {
		return err
	}
	_, _, err := splitRef(in.Service)
	return err
}

// DomainTestIn is the input of domains.set_test_certs.
type DomainTestIn struct {
	Name string `json:"name"`
	On   bool   `json:"on"`
}

// Validate implements actions.Validator.
func (in DomainTestIn) Validate() error { return DomainRefIn{Name: in.Name}.Validate() }

// CertEventIn is the input of domains.record_cert_event (console and system only).
type CertEventIn struct {
	Kind        string `json:"kind" doc:"obtained or failed"`
	Identifier  string `json:"identifier"`
	Renewal     bool   `json:"renewal,omitempty"`
	At          string `json:"at,omitempty" doc:"when the proxy emitted it, RFC 3339"`
	Issuer      string `json:"issuer,omitempty"`
	ProblemType string `json:"problem_type,omitempty"`
	// Detail is the CA's problem text. It is sd:"secret" because a Let's Encrypt
	// paused-identifier message carries an unpause token: the audit row never holds it
	// (the writer also strips it before the call, and the stored text never has it).
	Detail string `json:"detail,omitempty" sd:"secret"`
}

// Validate implements actions.Validator.
func (in CertEventIn) Validate() error {
	if in.Kind != "obtained" && in.Kind != "failed" {
		return errors.New("unknown event kind")
	}
	if len(in.Identifier) > 253 || len(in.Detail) > proxy.MaxEventInput || len(in.ProblemType) > 200 || len(in.Issuer) > 200 {
		return errors.New("event text is too long")
	}
	return nil
}

// CertEventOut is the output of domains.record_cert_event.
type CertEventOut struct {
	Known     bool `json:"known"`
	WantPause bool `json:"want_pause"`
}

// UploadGateMessage is why removing or replacing an uploaded certificate is refused to
// a token or without a signed-in session.
const UploadGateMessage = "this domain uses a stored certificate, so changing it needs a signed-in session; API tokens cannot do it"

// uploadGate is the inside-the-action check (QM3b-11's pattern): when an upload
// exists, a signed-in user, and no token or MCP client.
func (d *svcDeps) uploadGate(ctx context.Context, c actions.Call, name string) error {
	has, err := d.DomainStore.HasUpload(ctx, name)
	if err != nil {
		return err
	}
	if !has {
		return nil
	}
	if c.Actor.Kind() != actions.KindUser {
		return &actions.DeniedError{Reason: UploadGateMessage}
	}
	if !c.Actor.TwoFactorUntil().After(d.Now()) {
		return &actions.DeniedError{Reason: "a signed-in session is required: " + UploadGateMessage, Code: "mfa_required"}
	}
	return nil
}

// WildcardGateMessage refuses a wildcard without a signed-in person.
const WildcardGateMessage = "adding a wildcard domain needs a signed-in session; API tokens cannot"

// wildcardGate is what adding a wildcard needs (plan 0041): a signed-in person,
// an app on this server, and for an automatic certificate a stored Cloudflare zone, whose id
// it returns. wild is false for any other name, which needs none of this.
func (d *svcDeps) wildcardGate(ctx context.Context, c actions.Call, name, source string) (wild bool, zone int64, err error) {
	n, err := domains.ParseDomainName(name)
	if err != nil || !domains.IsWildcard(n.ASCII) {
		return false, 0, nil // the store refuses a bad name itself
	}
	if err := d.freshGate(c, WildcardGateMessage); err != nil {
		return true, 0, err
	}
	if source != domainstore.SourceACME {
		return true, 0, nil
	}
	if d.DNS == nil {
		return true, 0, mapDomainErr(domainstore.ErrNoZone)
	}
	if err := d.DNS.RefuseUnderHold(ctx); err != nil {
		return true, 0, err
	}
	z, ok, err := d.DNS.ZoneFor(ctx, n.ASCII)
	if err != nil {
		return true, 0, err
	}
	if !ok || z.Token == nil || z.State == domainstore.ZoneRefused {
		return true, 0, mapDomainErr(domainstore.ErrNoZone)
	}
	return true, z.ID, nil
}

// retryLimiter allows "Try again now" once a minute per domain and ten a minute per
// install (D10). No timer: it prunes on use.
type retryLimiter struct {
	mu      sync.Mutex
	perName map[string]time.Time
	all     []time.Time
}

func (l *retryLimiter) allow(name string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perName == nil {
		l.perName = map[string]time.Time{}
	}
	if t, ok := l.perName[name]; ok && now.Sub(t) < time.Minute {
		return false
	}
	keep := l.all[:0]
	for _, t := range l.all {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	l.all = keep
	if len(l.all) >= 10 {
		return false
	}
	l.all = append(l.all, now)
	l.perName[name] = now
	for n, t := range l.perName { // bounded by the 200-domain cap; pruned on use
		if now.Sub(t) >= time.Minute {
			delete(l.perName, n)
		}
	}
	return true
}

// needDomains refuses the domain actions when the domain part is off.
func (d *svcDeps) needDomains() error {
	if d.DomainStore == nil || !d.Routes.Domains() {
		return actions.Unavailable("domains are not available on this server (the embedded proxy is off)")
	}
	return nil
}

// serviceServers maps each service on another server to that server's name (this server's
// services are absent).
func (d *svcDeps) serviceServers(ctx context.Context) (map[int64]string, error) {
	rs, err := d.DB.R.QueryContext(ctx, `SELECT s.id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.server_name IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[int64]string{}
	for rs.Next() {
		var id int64
		var n string
		if err := rs.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rs.Err()
}

func (d *svcDeps) serviceNames(ctx context.Context) (map[int64]string, error) {
	rs, err := d.DB.R.QueryContext(ctx, `SELECT s.id, p.name, s.name FROM services s JOIN projects p ON p.id = s.project_id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[int64]string{}
	for rs.Next() {
		var id int64
		var p, n string
		if err := rs.Scan(&id, &p, &n); err != nil {
			return nil, err
		}
		out[id] = p + "/" + n
	}
	return out, rs.Err()
}

// domainRedirects maps each domain that sends its visitors away to where it sends them.
func (d *svcDeps) domainRedirects(ctx context.Context) (map[string]proxyspec.HostRedirect, error) {
	rs, err := d.DB.R.QueryContext(ctx, `SELECT f.name, t.name, f.redirect_permanent FROM domains f JOIN domains t ON t.id = f.redirect_to_id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]proxyspec.HostRedirect{}
	for rs.Next() {
		var from string
		var to proxyspec.HostRedirect
		var permanent int
		if err := rs.Scan(&from, &to.Host, &permanent); err != nil {
			return nil, err
		}
		to.Permanent = permanent == 1
		out[from] = to
	}
	return out, rs.Err()
}

func noSystemRoots() bool {
	p, err := x509.SystemCertPool()
	return err != nil || p == nil || p.Equal(x509.NewCertPool())
}

// domainOuts turns rows into DomainOut with one cert_status call for the automatic
// ones (public data only). An agent that does not answer makes those "unknown".
func (d *svcDeps) domainOuts(ctx context.Context, rows []domainstore.Domain) ([]DomainOut, error) {
	if len(rows) == 0 {
		return []DomainOut{}, nil
	}
	svc, err := d.serviceNames(ctx)
	if err != nil {
		return nil, err
	}
	ups, err := d.DomainStore.ShownUploads(ctx)
	if err != nil {
		return nil, err
	}
	dom := d.Routes.dom
	srvOf, err := d.serviceServers(ctx)
	if err != nil {
		return nil, err
	}
	// The automatic names by server ("" is this one): each server is asked for its own.
	byServer := map[string][]string{}
	wildcards := map[string]DomainOut{} // each is looked up once
	for _, r := range rows {
		if r.CertSource == domainstore.SourceACME && r.ServedByID == 0 {
			byServer[srvOf[r.ServiceID]] = append(byServer[srvOf[r.ServiceID]], r.Name)
		}
	}
	statuses := map[string]agentops.HostCertStatus{}
	knownBy := map[string]bool{}
	for server, names := range byServer {
		if len(names) == 0 {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var sts []agentops.HostCertStatus
		var err error
		switch {
		case server != "":
			// Another server's certificates: cert_status there, or "unknown" (never "valid").
			if d.Servers == nil {
				err = errors.New("no servers")
			} else {
				sts, err = d.Servers.CertStatus(cctx, server, names)
			}
		case dom != nil && dom.cfg.Status != nil:
			sts, err = dom.cfg.Status(cctx, names)
		default:
			err = errors.New("no status")
		}
		cancel()
		if err == nil {
			knownBy[server] = true
			for _, s := range sts {
				statuses[server+"\x00"+s.Host] = s
			}
		}
	}
	noRoots := false
	if dom != nil && dom.cfg.NoRoots != nil {
		noRoots = dom.cfg.NoRoots()
	} else {
		noRoots = noSystemRoots()
	}
	stats := map[string]DomainStatus{"": d.Routes.DomainStatus()}
	statOf := func(server string) DomainStatus {
		if st, ok := stats[server]; ok {
			return st
		}
		st := DomainStatus{}
		if d.Servers != nil {
			if r := d.Servers.Routes(server); r != nil {
				st = r.DomainStatus()
			}
		}
		stats[server] = st
		return st
	}
	now := d.Now().UTC()
	away, err := d.domainRedirects(ctx)
	if err != nil {
		return nil, err
	}
	// The primary domain is the oldest one that serves the app itself (what SD_FQDN is).
	primary := map[int64]string{}
	for _, serving := range []bool{true, false} {
		for _, r := range rows {
			if _, ok := primary[r.ServiceID]; !ok && r.Kind == domainstore.KindApp && !domains.IsWildcard(r.Name) && (away[r.Name].Host == "") == serving {
				primary[r.ServiceID] = r.Name
			}
		}
	}
	out := make([]DomainOut, 0, len(rows))
	for _, r := range rows {
		server := srvOf[r.ServiceID]
		stat := statOf(server)
		o := DomainOut{Name: r.Name, Service: svc[r.ServiceID], StatusPage: r.StatusPageID, Source: "automatic", Test: r.TestCerts, Detail: r.CertErrorDetail,
			ObtainedAt: r.CertObtainedAt, RouteError: r.RouteError, Primary: primary[r.ServiceID] == r.Name,
			RedirectTo: away[r.Name].Host, RedirectPermanent: away[r.Name].Permanent}
		if n, err := domains.ParseDomainName(r.Name); err == nil && n.Differs() {
			o.Unicode = n.Unicode
		}
		f := domains.Facts{Now: now, Upload: r.CertSource == domainstore.SourceUpload, Test: r.TestCerts, StartedAt: r.StartedAt(), ErrCode: r.CertErrorCode, Untried: !hadFailures(r.CertFailTimes),
			ErrAt: r.ErrAt(), RetryAfter: r.RetryAfter(), ObtainedAt: r.ObtainedAt(), Paused: r.AcmePaused, LEPaused: r.AcmeLEPaused,
			PausedUntil: r.PausedUntilT(), KeyLost: r.CertKeyLost, PutRefused: r.CertPutRefused,
			AppliedPaused: stat.Paused[r.Name], InApplied: stat.Applied[r.Name], ConfigFailed: stat.ConfigError != "", NoRoots: noRoots}
		if o.SiteCertificate, err = d.siteCertOut(ctx, r.Name); err != nil {
			return nil, err
		}
		if f.Upload {
			o.Source = "upload"
			if u, ok := ups[r.Name]; ok {
				f.HasUploadedCert, f.UploadNotAfter = true, u.NotAfter
				o.Issuer, o.SHA256, o.CloudflareOrigin = u.Issuer, u.SHA256, u.Origin
				o.CertificateID, o.CertificateName = u.CertID, u.CertName
				o.NotAfter = u.NotAfter.Format(time.RFC3339)
			}
		} else if st, ok := statuses[server+"\x00"+r.Name]; ok && knownBy[server] {
			f.AgentKnown, f.Present, f.Trusted = true, st.Present, st.Trusted
			if t, err := time.Parse(time.RFC3339, st.NotBefore); err == nil {
				f.NotBefore = t
				o.NotBefore = st.NotBefore
			}
			if t, err := time.Parse(time.RFC3339, st.NotAfter); err == nil {
				f.NotAfter = t
				o.NotAfter = st.NotAfter
			}
			o.Issuer, o.SHA256 = st.Issuer, st.SHA256
			// Another server sends no events: why its last order failed comes with its status.
			if t, err := time.Parse(time.RFC3339, st.FailedAt); err == nil && server != "" && domains.KnownFailCode(st.FailCode) {
				f.ErrCode, f.ErrAt = st.FailCode, t
			}
		} else {
			f.AgentKnown = false
		}
		f.Tunnel = !proxyspec.NeedsCertificate(r.Via)
		if !f.Upload && !f.Tunnel {
			o.Challenge = r.Challenge
		}
		s := domains.Derive(f)
		// A certificate made on its server is not called installed while that server does not
		// serve it (plan 0046 D).
		siteState, siteProblem := "", ""
		if f.Upload && r.CertificateID == 0 && o.SiteCertificate != nil && o.SiteCertificate.Installed {
			siteState, siteProblem = d.siteCertProblem(ctx, server, stat.Uploaded[r.Name])
		}
		// One its server lost leaves the site down: nothing is waiting for an upload.
		if f.Upload && r.CertificateID == 0 && o.SiteCertificate != nil && o.SiteCertificate.State == "failed" {
			siteState, siteProblem = "failed", o.SiteCertificate.Reason
		}
		if siteState != "" {
			o.SiteCertificate.State, o.SiteCertificate.Reason = siteState, siteProblem
			s = domains.State{Kind: domains.StateNeedsAction, Code: "site_cert_" + siteState}
		}
		if r.RouteError != "" { // the proxy leaves the name out, whatever its certificate says
			s = domains.State{Kind: domains.StateNeedsAction, Code: "route_error"}
		}
		o.State, o.Code, o.DaysLeft = s.Kind, s.Code, s.DaysLeft
		if server != "" && o.Detail == "" && (s.Code == domains.CodeRejected || s.Code == domains.CodeOther) {
			o.Detail = "The request failed on " + agent.CleanText(server, 64) + "; its proxy log has Let's Encrypt's words."
		}
		if r.AcmePaused && r.PausedUntil != "" {
			o.PausedUntil = r.PausedUntil
		}
		if r.AcmePaused || r.AcmeLEPaused {
			if rs, err := d.DomainStore.Restarts(ctx, r.Name); err == nil && len(rs) >= domainstore.RestartLimit {
				o.RetryAvailableAt = rs[len(rs)-domainstore.RestartLimit].Add(domainstore.RestartWindow).UTC().Format(time.RFC3339)
			}
			if ra := r.RetryAfter(); r.CertErrorCode == domains.CodeRateLimited && ra.After(now) {
				o.RetryAvailableAt = ra.Format(time.RFC3339)
			}
		}
		o.Message = domainMessage(o, r, s, stat.ConfigError)
		if by := statuses[server+"\x00"+r.Name].CoveredBy; s.Kind == domains.StateSettingUp && d.servedBy(ctx, r.Name, by) {
			o.Message = &domains.Message{Heading: "… Setting up HTTPS", Happened: "Served with the certificate of " + by + "; its own is still being issued."}
		}
		if r.RouteError != "" {
			o.Message = &domains.Message{Code: s.Code, Heading: "▲ Left out of the proxy", Happened: r.RouteError}
		}
		if siteState != "" && r.RouteError == "" {
			o.Message = &domains.Message{Code: s.Code, Heading: "▲ Certificate not in use", Happened: siteProblem}
			if siteState == "failed" {
				o.Message.ToDo = "Make a new signing request on the domain's page."
				if o.SiteCertificate.InternalCA {
					o.Message.Happened = "The server does not hold the certificate of the internal CA."
					o.Message.ToDo = "ServerDock signs a new one at its daily run. To do it now, use the internal CA on the domain's Certificate page."
				}
			}
		}
		if domains.IsWildcard(r.Name) {
			if err := d.DomainStore.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM domains WHERE served_by_id = ?`, r.ID).Scan(&o.Serves); err != nil {
				return nil, err
			}
		}
		if r.ServedByID != 0 && r.RouteError == "" {
			if err := d.asWildcard(ctx, &o, wildcards); err != nil {
				return nil, err
			}
		}
		if res := decodeStoredCheck(r.DNSCheckJSON); res != nil {
			o.DNS = &DNSSummaryOut{CheckedAt: res.CheckedAt, Code: res.Code, Message: res.Message}
		}
		out = append(out, o)
	}
	if err := d.DNS.FillDomains(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// asWildcard gives a name that the certificate of a stored wildcard serves that
// certificate's state: it never gets one of its own (plan 0045).
func (d *svcDeps) asWildcard(ctx context.Context, o *DomainOut, seen map[string]DomainOut) error {
	_, parent, _ := strings.Cut(o.Name, ".")
	name := "*." + parent
	w, ok := seen[name]
	if !ok {
		row, err := d.DomainStore.Get(ctx, name)
		switch {
		case errors.Is(err, domainstore.ErrNotFound): // removed just now: the name waits
			w = DomainOut{State: domains.StateUnknown}
		case err != nil:
			return err
		default:
			outs, err := d.domainOuts(ctx, []domainstore.Domain{row})
			if err != nil {
				return err
			}
			w = outs[0]
		}
		seen[name] = w
	}
	o.State, o.Code, o.DaysLeft, o.NotAfter, o.Issuer, o.SHA256, o.Challenge = w.State, w.Code, w.DaysLeft, w.NotAfter, w.Issuer, w.SHA256, ""
	o.Message = &domains.Message{Heading: "Served by a wildcard", Happened: "Served with the certificate of " + name + "; it has none of its own."}
	if w.State != domains.StateSecure {
		o.Message = &domains.Message{Code: w.Code, Heading: "… Waiting for the wildcard", Happened: "The address works when the certificate of " + name + " is there."}
	}
	return nil
}

// servedBy reports whether by is the stored wildcard over name. It comes from a server, so
// nothing else it says is shown.
func (d *svcDeps) servedBy(ctx context.Context, name, by string) bool {
	_, parent, ok := strings.Cut(name, ".")
	if !ok || by != "*."+parent {
		return false
	}
	_, err := d.DomainStore.Get(ctx, by)
	return err == nil
}

// fillDomains attaches the domains to service outputs (services.get, services.list).
func (d *svcDeps) fillDomains(ctx context.Context, outs []*ServiceOut) {
	if d.needDomains() != nil || len(outs) == 0 {
		return
	}
	rows, err := d.DomainStore.List(ctx)
	rows = appRowsOnly(rows)
	if err != nil || len(rows) == 0 {
		return
	}
	dos, err := d.domainOuts(ctx, rows)
	if err != nil {
		return
	}
	by := map[string][]DomainOut{}
	for _, o := range dos {
		by[o.Service] = append(by[o.Service], o)
	}
	for _, so := range outs {
		so.Domains = by[so.Service]
	}
}

func (d *svcDeps) oneDomainOut(ctx context.Context, name string) (DomainOut, error) {
	row, err := d.DomainStore.Get(ctx, name)
	if err != nil {
		return DomainOut{}, err
	}
	o, err := d.domainOuts(ctx, []domainstore.Domain{row})
	if err != nil || len(o) == 0 {
		return DomainOut{}, err
	}
	return o[0], nil
}

// mapDomainErr turns the store's errors into refusals the caller sees.
func mapDomainErr(err error) error {
	if r := portRefusal(err); r != err { // the trigger behind checkWebPort, when a forward was saved meanwhile
		return r
	}
	var ne *domains.NameError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ne):
		return actions.InvalidInput("%s", ne.Msg)
	case errors.Is(err, domainstore.ErrExists):
		return actions.Conflict("that domain is already added")
	case errors.Is(err, domainstore.ErrNotFound):
		return actions.NotFound("no such domain")
	case errors.Is(err, domainstore.ErrNoService):
		return actions.NotFound("no such service")
	case errors.Is(err, domainstore.ErrTooManyForService), errors.Is(err, domainstore.ErrTooMany):
		return actions.Conflict("%s", strings.TrimPrefix(err.Error(), "domainstore: "))
	case errors.Is(err, domainstore.ErrNameNeedsGate):
		return actions.ConflictCode("name_needs_gate", "%s: add it on the service's Domains page", CoveredGateMessage)
	case errors.Is(err, domainstore.ErrNoZone):
		return actions.Conflict("%s", err.Error())
	case errors.Is(err, domainstore.ErrPrivateName):
		return actions.Conflict("a private name gets no automatic HTTPS: add it while an active internal CA has a zone that holds it")
	case errors.Is(err, domainstore.ErrNotUploadDomain):
		return actions.Conflict("this domain doesn't use an uploaded certificate")
	}
	return err
}

// applyDomainChange runs one domain change through the route lock and says honestly
// whether the proxy has it.
func (d *svcDeps) applyDomainChange(ctx context.Context, mutate func() error, staged string) (applied bool, notice string, err error) {
	applied, notice, _, err = d.applyDomainChangeSend(ctx, mutate, staged)
	// The first DNS-01 name of a connected server starts the hub's question to it, and the
	// last one gone ends it (plan 0041).
	if asks, ok := d.Servers.(interface{ DNS01Changed(server string) }); ok && err == nil && domainServerOf(ctx) != "" {
		asks.DNS01Changed(domainServerOf(ctx))
	}
	return
}

// applyDomainChangeSend is applyDomainChange that also says whether the apply itself
// failed (an error from the proxy after the change was saved).
func (d *svcDeps) applyDomainChangeSend(ctx context.Context, mutate func() error, staged string) (applied bool, notice string, sendErr error, err error) {
	routes, ctx0 := d.Routes, ctx // ctx0: without the lease of the changed server
	if server := domainServerOf(ctx); server != "" {
		// A domain of a service on another server goes into THAT server's route list, applied
		// through its own proxy_apply under a lease bound to its session (plan 0031 D9).
		if d.Servers == nil {
			return false, "", nil, actions.Conflict("domains of services on %s are not available here", agent.CleanText(server, 64))
		}
		r2, lease, err := d.Servers.DomainRoutes(ctx, server)
		if err != nil {
			return false, "", nil, domainGateConflict(err, server)
		}
		defer lease.Release()
		routes, ctx = r2, WithLease(ctx, lease)
	} else {
		if err := d.needProxy(); err != nil {
			return false, "", nil, err
		}
		d.ensureRoutes(ctx)
	}
	before := d.domainPlaces(ctx)
	var routeErr error
	if staged != "" {
		routeErr = routes.ApplyRoutesStaged(ctx, mutate, staged)
	} else {
		routeErr = routes.ApplyRoutesNoRetry(ctx, mutate)
	}
	var me *MutateError
	if errors.As(routeErr, &me) {
		return false, "", nil, mapDomainErr(me.Err)
	}
	// The change is saved: the wildcard of another server must keep from a new name too.
	added, removed := changedNames(before, d.domainPlaces(ctx0))
	behind := d.applyWildcardServers(ctx0, domainServerOf(ctx0), added, removed)
	defer func() {
		if behind != "" {
			notice = strings.TrimSpace(notice + " " + behind)
		}
	}()
	switch {
	case errors.Is(routeErr, ErrRoutesNotReady) || (routeErr == nil && !routes.Ready()):
		return false, "Saved, but not applied yet: ServerDock has not finished listing the containers on this server (is Docker running?). Use Try again once it is.", nil, nil
	case errors.Is(routeErr, errRequestTooLarge):
		return false, oldAgentNotice(routeErr), routeErr, nil
	case routeErr != nil:
		d.Log.Warn("applying the domain change failed", "err", routeErr.Error())
		return false, "Saved, but the proxy could not apply the change; the previous configuration keeps running. Use Try again.", routeErr, nil
	}
	if reason := routes.DomainStatus().ConfigError; reason != "" {
		return false, ConfigErrorMessage(reason), nil, nil
	}
	return true, "", nil, nil
}

// oldAgentNotice is what a person reads when the server's agent cannot take the route list.
func oldAgentNotice(err error) string {
	server := "this server"
	var se *ServerError
	if errors.As(err, &se) {
		server = agent.CleanText(se.Server, 64)
	}
	return "Saved, but not applied: update the agent of this server (" + server + "). It is too old for this many domain names, so the previous configuration keeps running."
}

func (d *svcDeps) serviceID(ctx context.Context, ref string) (svcRow, error) {
	return d.load(ctx, d.DB.R, ref)
}

func registerDomainActions(r *actions.Registry, d *svcDeps) {
	nameTarget := func(in DomainRefIn) string { return in.Name }
	registerZoneActions(r, d)
	registerDNSRecordActions(r, d)
	registerViaActions(r, d)
	registerTunnelActions(r, d)
	actions.Register(r, actions.Def[DomainListIn, DomainsOut]{
		Name: "domains.list", Summary: "List the domains with their certificate states. It never looks anything up on the network and never probes.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in DomainListIn) (DomainsOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainsOut{Domains: []DomainOut{}}, nil
			}
			var rows []domainstore.Domain
			var err error
			if in.Service != "" {
				sv, serr := d.serviceID(ctx, in.Service)
				if serr != nil {
					return DomainsOut{}, serr
				}
				rows, err = d.DomainStore.ListByService(ctx, sv.id)
			} else {
				rows, err = d.DomainStore.List(ctx)
				rows = notPanelRows(rows) // the panel domain is panel.status's
			}
			if err != nil {
				return DomainsOut{}, err
			}
			outs, err := d.domainOuts(ctx, rows)
			if err != nil {
				return DomainsOut{}, err
			}
			st := d.Routes.DomainStatus()
			noRoots := noSystemRoots()
			if d.Routes.dom.cfg.NoRoots != nil {
				noRoots = d.Routes.dom.cfg.NoRoots()
			}
			return DomainsOut{Domains: outs, ConfigError: st.ConfigError, BootError: st.BootError, Attention: st.Attention, IgnoredEvents: st.IgnoredEvents, NoRoots: noRoots}, nil
		},
	})
	actions.Register(r, actions.Def[DomainAddIn, DomainChangeOut]{
		Name: "domains.add", Summary: "Add a domain to a service. One proxy configuration load; the certificate is requested automatically unless the source is upload.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DomainAddIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DomainAddIn) (DomainChangeOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainChangeOut{}, err
			}
			sv, err := d.serviceID(ctx, in.Service)
			if err != nil {
				return DomainChangeOut{}, err
			}
			if !hasWebPort(ctx, d.DB.R, sv) {
				return DomainChangeOut{}, actions.InvalidInput("this service has no container port, so a domain has nothing to send visitors to; set one first, or deploy a version whose serverdock.toml names one")
			}
			if err := checkWebPort(ctx, d.DB.R, sv.id, 0); err != nil {
				return DomainChangeOut{}, err
			}
			src := domainstore.SourceACME
			if in.Source == "upload" {
				src = domainstore.SourceUpload
			}
			// A private name (plan 0046 G): no public authority is asked, and nothing of it
			// goes into public DNS. It is signed with domains.use_internal_ca.
			private := false
			if n, err := domains.ParseDomainName(in.Name); err == nil && domains.Private(n.ASCII) {
				private = true
				if in.Source == "automatic" || in.Test {
					return DomainChangeOut{}, actions.InvalidInput("a private name cannot get a public certificate: it uses the internal CA")
				}
				if in.Via == "tunnel" || in.dns().Create || in.dns().Proxied {
					return DomainChangeOut{}, actions.InvalidInput("a private name gets no public DNS record and no tunnel")
				}
				src = domainstore.SourceUpload
			}
			server, err := d.serverOfServiceID(ctx, sv.id)
			if err != nil {
				return DomainChangeOut{}, err
			}
			gated, zone, err := d.wildcardGate(ctx, c, in.Name, src)
			if err != nil {
				return DomainChangeOut{}, err
			}
			if !gated {
				if gated, err = d.coveredGate(ctx, c, in.Name, server); err != nil {
					return DomainChangeOut{}, err
				}
			}
			if server != "" {
				if src == domainstore.SourceUpload && !private {
					return DomainChangeOut{}, actions.Conflict("an uploaded certificate cannot be used for an app on %s: its private key would have to be sent there. Use an automatic certificate", agent.CleanText(server, 64))
				}
				// The server must be able to serve it before the row exists (plan 0031 D9).
				if d.Gate == nil {
					return DomainChangeOut{}, actions.Conflict("domains of services on %s are not available here", agent.CleanText(server, 64))
				}
				if err := d.proxyGate(ctx, server); err != nil {
					return DomainChangeOut{}, err
				}
				if private {
					_, release, err := d.siteOps(ctx, server)
					if err != nil {
						return DomainChangeOut{}, err
					}
					release()
				}
				if zone != 0 {
					if err := d.dns01Gate(ctx, server); err != nil {
						return DomainChangeOut{}, err
					}
				}
				ctx = withDomainServer(ctx, server)
			}
			warnings, err := d.checkDNSAdd(ctx, c, in)
			if err != nil {
				return DomainChangeOut{}, err
			}
			var row domainstore.Domain
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				var e error
				row, e = d.DomainStore.Add(ctx, domainstore.AddIn{Raw: in.Name, ServiceID: sv.id, Source: src, TestCerts: in.Test, PanelHosts: d.Routes.dom.cfg.PanelHosts(),
					Gated: gated, DNSZone: zone,
					InTx: func(ctx context.Context, tx *sql.Tx, row domainstore.Domain) error {
						if err := checkTrustTx(ctx, tx, row.Name, server, zone != 0, d.Routes.dom.cfg.PanelHosts(), in.AcceptNames); err != nil {
							return err
						}
						if err := d.DNS.AddedTx(ctx, tx, row, in); err != nil {
							return err
						}
						if err := keptShut(ctx, tx, sv.id); err != nil {
							return err
						}
						return checkEdgeTx(ctx, tx, row.Name, sv.id)
					}})
				return e
			}, "")
			if err != nil {
				return DomainChangeOut{}, err
			}
			out, err := d.oneDomainOut(ctx, row.Name)
			if err != nil {
				return DomainChangeOut{}, err
			}
			res := DomainChangeOut{Domain: out, Applied: applied, Notice: notice}
			res.Warnings = append(res.Warnings, warnings...)
			d.DNS.AfterAdd(ctx, row.Name, &res)
			return res, nil
		},
	})
	actions.Register(r, actions.Def[DomainRemoveIn, DomainChangeOut]{
		Name: "domains.remove", Summary: "Remove a domain. One proxy configuration load. The stored certificate files of an automatic domain are kept, and so is a stored certificate the domain used (delete it on the Certificates page). Removing a domain that uses a stored certificate needs a signed-in session (tokens cannot).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DomainRemoveIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DomainRemoveIn) (DomainChangeOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainChangeOut{}, err
			}
			if err := d.uploadGate(ctx, c, in.Name); err != nil {
				return DomainChangeOut{}, err
			}
			before, err := d.oneDomainOut(ctx, in.Name)
			if err != nil {
				return DomainChangeOut{}, mapDomainErr(err)
			}
			if server, err := d.serverOfDomain(ctx, in.Name); err != nil {
				return DomainChangeOut{}, err
			} else if server != "" {
				ctx = withDomainServer(ctx, server)
			}
			var usedCert int64
			if row, gerr := d.DomainStore.Get(ctx, in.Name); gerr == nil {
				usedCert = row.CertificateID
			}
			applied, notice, sendErr, err := d.applyDomainChangeSend(ctx, func() error {
				// The gate again, under the route lock: the earlier check may be minutes old, and
				// RemoveTx refuses a domain with a certificate unless the caller says it passed.
				if err := d.uploadGate(ctx, c, in.Name); err != nil {
					return err
				}
				return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error {
					if err := d.DNS.BeforeRemoveTx(ctx, tx, in); err != nil {
						return err
					}
					return d.DomainStore.RemoveTx(ctx, tx, in.Name, true)
				})
			}, "")
			if err != nil {
				return DomainChangeOut{}, err
			}
			d.resolveAlert("cert_expiring:" + before.Name)
			d.resolveAlert(alerts.InternalCAServedDiffers(before.Name).Key)
			d.resolveIfUnused(ctx, usedCert) // the certificate may have lost its last user
			if sendErr != nil && d.Routes.dom != nil {
				// The domain no longer uses the key but the proxy could not be told: the entry
				// the old config serves is a retired key. Fail closed: drop it (an unlisted name
				// meets the manager's panel leaf).
				d.Routes.dom.dropRemoved(ctx, before.Name)
			}
			res := DomainChangeOut{Domain: before, Applied: applied, Notice: notice}
			d.DNS.AfterRemove(ctx, in, &res)
			return res, nil
		},
	})
	actions.Register(r, actions.Def[DomainMoveIn, DomainChangeOut]{
		Name: "domains.move", Summary: "Move a domain to another service. The proxy's table is swapped; nothing is reloaded and the certificate stays.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DomainMoveIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DomainMoveIn) (DomainChangeOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainChangeOut{}, err
			}
			// A wildcard decides who gets every name below it: moving one is as adding one. No
			// source is given, so only who asks is checked here.
			if _, _, err := d.wildcardGate(ctx, c, in.Name, ""); err != nil {
				return DomainChangeOut{}, err
			}
			if err := d.refuseRemoteDomain(ctx, in.Name); err != nil {
				return DomainChangeOut{}, err
			}
			if err := movedUnpointed(ctx, d.DB.R, in.Name); err != nil {
				return DomainChangeOut{}, err
			}
			sv, err := d.serviceID(ctx, in.Service)
			if err != nil {
				return DomainChangeOut{}, err
			}
			if !hasWebPort(ctx, d.DB.R, sv) {
				return DomainChangeOut{}, actions.InvalidInput("that service has no container port, so a domain has nothing to send visitors to; set one first, or deploy a version whose serverdock.toml names one")
			}
			if err := checkWebPort(ctx, d.DB.R, sv.id, 0); err != nil {
				return DomainChangeOut{}, err
			}
			if server, err := d.serverOfServiceID(ctx, sv.id); err != nil {
				return DomainChangeOut{}, err
			} else if server != "" {
				return DomainChangeOut{}, actions.Conflict("a domain cannot be moved to a service on another server (%s)", agent.CleanText(server, 64))
			}
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error {
					if err := checkEdgeTx(ctx, tx, in.Name, sv.id); err != nil {
						return err
					}
					if err := keptShut(ctx, tx, sv.id); err != nil {
						return err
					}
					return d.DomainStore.MoveTx(ctx, tx, in.Name, sv.id)
				})
			}, "")
			if err != nil {
				return DomainChangeOut{}, err
			}
			out, err := d.oneDomainOut(ctx, in.Name)
			return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, err
		},
	})
	actions.Register(r, actions.Def[DomainTestIn, DomainChangeOut]{
		Name: "domains.set_test_certs", Summary: "Turn Let's Encrypt's test certificates on or off for an automatic domain. Turning them on is refused while the domain has a trusted certificate. Turning them off is two proxy configuration loads, so the test certificate is replaced.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DomainTestIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in DomainTestIn) (DomainChangeOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainChangeOut{}, err
			}
			cur, err := d.DomainStore.Get(ctx, in.Name)
			if err != nil {
				return DomainChangeOut{}, mapDomainErr(err)
			}
			if cur.Kind != domainstore.KindApp || cur.CertSource != domainstore.SourceACME {
				return DomainChangeOut{}, actions.Conflict("test certificates apply to automatic certificates of app domains only")
			}
			if in.On == cur.TestCerts {
				out, err := d.oneDomainOut(ctx, cur.Name)
				return DomainChangeOut{Domain: out, Applied: true}, err
			}
			// A domain of a service on another server: its own server must be able to serve it, and
			// the change goes into that server's route list (plan 0031 D9).
			if server, err := d.serverOfDomain(ctx, cur.Name); err != nil {
				return DomainChangeOut{}, err
			} else if server != "" {
				if d.Gate == nil {
					return DomainChangeOut{}, actions.Conflict("domains of services on %s are not available here", agent.CleanText(server, 64))
				}
				if err := d.proxyGate(ctx, server); err != nil {
					return DomainChangeOut{}, err
				}
				ctx = withDomainServer(ctx, server)
			}
			if in.On {
				// Not because it evicts (it does not), but because the production certificate
				// would keep being served until renewal and then be replaced by an untrusted one.
				st, known := d.agentStatus(ctx, cur.Name)
				if !known {
					// Refused while trust is unknown: a certificate that is trusted now would be
					// replaced by one browsers reject at the next renewal.
					return DomainChangeOut{}, actions.Unavailable("ServerDock can't tell right now whether this domain has a trusted certificate (the proxy did not answer); try again in a moment")
				}
				if st.Trusted {
					return DomainChangeOut{}, actions.Conflict("this domain has a trusted certificate; test certificates would replace it with one browsers reject at the next renewal")
				}
			}
			staged := ""
			if !in.On {
				staged = cur.Name // production: the name leaves the first load, so the staging certificate is evicted
			}
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error { return d.DomainStore.SetTestCertsTx(ctx, tx, cur.Name, in.On) })
			}, staged)
			if err != nil {
				return DomainChangeOut{}, err
			}
			out, err := d.oneDomainOut(ctx, cur.Name)
			return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, err
		},
	})
	actions.Register(r, actions.Def[DomainRefIn, DomainChangeOut]{
		Name: "domains.use_automatic", Summary: "Switch a domain from a stored certificate to an automatic one. The stored certificate is kept (the proxy keeps serving it until the new configuration loads); delete it in Certificates when nothing uses it. Needs a signed-in session; API tokens cannot.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: nameTarget,
		Execute: func(ctx context.Context, c actions.Call, in DomainRefIn) (DomainChangeOut, error) {
			if err := d.needDomains(); err != nil {
				return DomainChangeOut{}, err
			}
			// A domain on another server goes back only from a certificate made there (plan 0046 D);
			// a stored one was never allowed for it.
			server, err := d.serverOfDomain(ctx, in.Name)
			if err != nil {
				return DomainChangeOut{}, err
			}
			cur, err := d.DomainStore.Get(ctx, in.Name)
			if err != nil {
				return DomainChangeOut{}, mapDomainErr(err)
			}
			if server != "" {
				if cur.CertSource != domainstore.SourceUpload {
					return DomainChangeOut{}, d.refuseRemoteDomain(ctx, in.Name)
				}
				if d.Gate == nil {
					return DomainChangeOut{}, actions.Conflict("domains of services on %s are not available here", agent.CleanText(server, 64))
				}
				if err := d.proxyGate(ctx, server); err != nil {
					return DomainChangeOut{}, err
				}
				ctx = withDomainServer(ctx, server)
			}
			if cur.Kind != domainstore.KindApp || cur.CertSource != domainstore.SourceUpload {
				return DomainChangeOut{}, actions.Conflict("this domain already uses an automatic certificate")
			}
			if err := d.uploadGate(ctx, c, cur.Name); err != nil {
				return DomainChangeOut{}, err
			}
			// Detach, in one transaction and in this order: the leftover old-table row is deleted
			// FIRST (a trigger refuses the switch while one exists), then certificate_id is cleared
			// and the source switched. The stored certificate stays. The agent's map keeps serving
			// the upload until the load succeeds, and the drop follows the apply (reconciliation),
			// so there is no window. The gate is checked again under the route lock.
			applied, notice, err := d.applyDomainChange(ctx, func() error {
				if err := d.uploadGate(ctx, c, cur.Name); err != nil {
					return err
				}
				return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error { return d.DomainStore.SwitchToAutomaticTx(ctx, tx, cur.Name, true) })
			}, "")
			if err != nil {
				return DomainChangeOut{}, err
			}
			d.resolveIfUnused(ctx, cur.CertificateID)
			out, err := d.oneDomainOut(ctx, cur.Name)
			return DomainChangeOut{Domain: out, Applied: applied, Notice: notice}, err
		},
	})
	actions.Register(r, actions.Def[DomainRefIn, DomainChangeOut]{
		Name: "domains.retry", Summary: "Try again now: resume a name that was paused to stay under Let's Encrypt's limits. Refused while a rate-limit window is open or the name already has two restarts in the last 70 minutes; the reply says when it becomes available.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: nameTarget,
		Execute: func(ctx context.Context, _ actions.Call, in DomainRefIn) (DomainChangeOut, error) {
			return d.retry(ctx, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, jobRunOut]{
		Name: "domains.pause_acme", Summary: "Pause every name that has failed repeatedly, in one proxy configuration load, to stay under Let's Encrypt's limits. Run only by the install-wide job.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, Target: func(actions.None) string { return "domains" },
		System:  "pause failing names to stay under Let's Encrypt's rate limits (plan 0006, D10a)",
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (jobRunOut, error) { return d.runPause(ctx) },
	})
	actions.Register(r, actions.Def[actions.None, jobRunOut]{
		Name: "domains.resume_acme", Summary: "Resume every paused name whose time has come, in one proxy configuration load. Run only by the install-wide job.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, Target: func(actions.None) string { return "domains" },
		System:  "resume paused names when their pause has ended (plan 0006, D10a)",
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (jobRunOut, error) { return d.runResume(ctx) },
	})
	actions.Register(r, actions.Def[CertEventIn, CertEventOut]{
		Name: "domains.record_cert_event", Summary: "Record a certificate event from the embedded proxy on the domain's row: the classified problem and the cleaned CA text, never a path or a key.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record a certificate event from the embedded proxy on the domain's row (plan 0006, D7)",
		Target: func(in CertEventIn) string { return in.Identifier },
		Execute: func(ctx context.Context, _ actions.Call, in CertEventIn) (CertEventOut, error) {
			return d.recordEvent(ctx, in)
		},
	})
}

// jobRunOut is the output of the two install-wide jobs.
type jobRunOut struct {
	Names []string `json:"names"`
	Load  bool     `json:"load" doc:"a proxy configuration load was made"`
	// NotApplied: the change is saved but the proxy was not updated (the routes were not
	// ready, or the proxy did not answer): nothing was loaded.
	NotApplied bool `json:"not_applied,omitempty"`
}

// agentStatus reads one name's certificate state; ok is false when the agent does not
// answer (the caller must not read "not trusted" into that).
func (d *svcDeps) agentStatus(ctx context.Context, name string) (st agentops.HostCertStatus, ok bool) {
	if server := domainServerOf(ctx); server != "" {
		if d.Servers == nil {
			return agentops.HostCertStatus{}, false
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		sts, err := d.Servers.CertStatus(cctx, server, []string{name})
		if err != nil || len(sts) == 0 {
			return agentops.HostCertStatus{}, false
		}
		return sts[0], true
	}
	dom := d.Routes.dom
	if dom == nil || dom.cfg.Status == nil {
		return agentops.HostCertStatus{}, false
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sts, err := dom.cfg.Status(cctx, []string{name})
	if err != nil || len(sts) == 0 {
		return agentops.HostCertStatus{}, false
	}
	return sts[0], true
}

func (d *svcDeps) retry(ctx context.Context, in DomainRefIn) (DomainChangeOut, error) {
	if err := d.needDomains(); err != nil {
		return DomainChangeOut{}, err
	}
	n, err := domains.ParseDomainName(in.Name)
	if err != nil {
		return DomainChangeOut{}, actions.InvalidInput("the domain name isn't valid")
	}
	if !d.retries.allow(n.ASCII, d.Now()) {
		return DomainChangeOut{}, actions.Conflict("Try again now can be used once a minute for a domain, and ten times a minute on this server; wait a moment")
	}
	if err := d.DomainStore.Retry(ctx, n.ASCII); err != nil {
		var rr *domainstore.RetryRefused
		switch {
		case errors.As(err, &rr):
			why := "the name already had two restarts in the last 70 minutes, and a third would pause it again at once"
			if rr.Reason == "rate_limit" {
				why = "Let's Encrypt's rate limit is still open"
			}
			return DomainChangeOut{}, actions.Conflict("Try again now is not available yet: %s. It is available from %s UTC.", why, rr.Until.UTC().Format("2006-01-02 15:04"))
		case errors.Is(err, domainstore.ErrNotPaused):
			// The name's own server first: a standing error of this server's proxy is not its own.
			if o, sent, rerr := d.retryServer(ctx, n.ASCII); sent || rerr != nil {
				return o, rerr
			}
			if _, gerr := d.DomainStore.Get(ctx, n.ASCII); gerr == nil && d.Routes.DomainStatus().ConfigError != "" {
				// Not paused, but the proxy could not apply the latest domain settings: this is
				// the retry of that standing config error (the agent tries the failed part again).
				return d.retryConfig(ctx, n.ASCII)
			}
			return DomainChangeOut{}, actions.Conflict("this domain is not paused: ServerDock keeps retrying automatically")
		}
		return DomainChangeOut{}, mapDomainErr(err)
	}
	server, err := d.serverOfName(ctx, n.ASCII)
	if err != nil {
		return DomainChangeOut{}, err
	}
	// One load now, through the install-wide resume job's code path.
	res, behind, err := d.resume(ctx)
	if err != nil {
		return DomainChangeOut{}, err
	}
	out, err := d.oneDomainOut(ctx, n.ASCII)
	if err != nil {
		return DomainChangeOut{}, err
	}
	if server != "" {
		return d.retryOutOn(server, behind[server], out), nil
	}
	o := DomainChangeOut{Domain: out, Applied: !res.NotApplied && d.Routes.DomainStatus().ConfigError == ""}
	switch {
	case res.NotApplied:
		o.Notice = "Saved, but the proxy was not updated yet: ServerDock has not finished listing the containers, or the proxy did not answer. It resumes this name at its next update. Use Try again."
	case d.Routes.DomainStatus().ConfigError != "":
		o.Notice = ConfigErrorMessage(d.Routes.DomainStatus().ConfigError)
	}
	return o, nil
}

// retryServer is a retry for a name that is not paused any more while its enrolled server
// has not taken that yet (a send that failed): the list is sent again. sent false: there is
// nothing to send, the name is on this server or its server has what it should.
func (d *svcDeps) retryServer(ctx context.Context, name string) (o DomainChangeOut, sent bool, err error) {
	server, err := d.serverOfName(ctx, name)
	if err != nil || server == "" || d.Servers == nil {
		return o, false, err
	}
	r := d.Servers.Routes(server)
	if r == nil || (!r.Stale() && !r.DomainStatus().Paused[name]) {
		return o, false, nil
	}
	behind := d.refreshServer(ctx, server) != nil
	out, err := d.oneDomainOut(ctx, name)
	if err != nil {
		return o, false, err
	}
	return d.retryOutOn(server, behind, out), true, nil
}

// retryOutOn is the answer of a retry for a name of an enrolled server: what that server
// got, not this one.
func (d *svcDeps) retryOutOn(server string, behind bool, out DomainOut) DomainChangeOut {
	name := agent.CleanText(server, 64)
	if behind {
		// Its certificate may be there, but the server may still hold the name paused.
		// This state has no text of its own: the one of the state read before goes.
		out.State, out.Code, out.Message = domains.StateUnknown, domains.CodeStatusMissing, nil
		return DomainChangeOut{Domain: out, Notice: "Saved, but " + name + " did not get the change; it gets it at its next sync. Use Check now on " + name + "."}
	}
	o := DomainChangeOut{Domain: out, Applied: true}
	if d.Servers != nil {
		if r := d.Servers.Routes(server); r != nil {
			if reason := r.DomainStatus().ConfigError; reason != "" {
				o.Applied, o.Notice = false, ConfigErrorMessage(reason)
			}
		}
	}
	return o
}

// retryConfig sends the routes again with the retry flag: the agent tries the domain part
// it could not load (D3's retry path).
func (d *svcDeps) retryConfig(ctx context.Context, name string) (DomainChangeOut, error) {
	err := d.Routes.Refresh(ctx)
	out, oerr := d.oneDomainOut(ctx, name)
	if oerr != nil {
		return DomainChangeOut{}, oerr
	}
	o := DomainChangeOut{Domain: out, Applied: err == nil && d.Routes.DomainStatus().ConfigError == ""}
	switch {
	case errors.Is(err, ErrRoutesNotReady):
		o.Notice = "ServerDock has not finished listing the containers on this server (is Docker running?). Use Try again once it is."
	case err != nil:
		o.Notice = "The proxy did not answer; the previous configuration keeps running. Use Try again."
	case d.Routes.DomainStatus().ConfigError != "":
		o.Notice = ConfigErrorMessage(d.Routes.DomainStatus().ConfigError)
	}
	return o, nil
}

// errPauseStatus is the pause job's mutate refusing to pause on a guess.
var errPauseStatus = errors.New("domains: the proxy's certificate state is not known")

// pauseRetryDelay is how long the pause job waits before it tries again after cert_status
// failed: it pauses nothing on a guess (a trusted name left out of the config is evicted).
const pauseRetryDelay = 5 * time.Minute

// runPause is domains.pause_acme: under the route lock, pause every eligible name and
// load once (none when nothing changed the hash). If cert_status cannot be read it
// pauses nothing and queues itself again a few minutes later.
func (d *svcDeps) runPause(ctx context.Context) (jobRunOut, error) {
	if err := d.needDomains(); err != nil {
		return jobRunOut{}, err
	}
	var paused []string
	err := d.Routes.ApplyRoutesNoRetry(ctx, func() error {
		// The re-check: presence comes from the agent now, under the lock.
		names, err := d.eligibleNames(ctx)
		if err != nil {
			return err
		}
		present := map[string]bool{}
		if len(names) > 0 {
			dom := d.Routes.dom
			if dom == nil || dom.cfg.Status == nil {
				return errPauseStatus
			}
			sts, serr := dom.cfg.Status(ctx, names)
			if serr != nil {
				return errPauseStatus
			}
			for _, s := range sts {
				present[s.Host] = s.Present
			}
		}
		var have []string
		for n, ok := range present {
			if ok {
				have = append(have, n)
			}
		}
		_ = d.DomainStore.ResetStreakFor(ctx, have)
		paused, err = d.DomainStore.PauseEligible(ctx, present)
		return err
	})
	var me *MutateError
	if errors.As(err, &me) {
		if errors.Is(me.Err, errPauseStatus) {
			if jq := d.Routes.dom.cfg.Jobs; jq != nil {
				_, _, _ = jq.EnqueueSystem(ctx, jobs.KindDomainsPause, d.Now().Add(pauseRetryDelay))
			}
			return jobRunOut{}, nil
		}
		return jobRunOut{}, me.Err
	}
	notReady := errors.Is(err, ErrRoutesNotReady)
	if err != nil && !notReady {
		// The pause is committed (with its resume row); the proxy was not updated.
		return jobRunOut{Names: paused, NotApplied: true}, err
	}
	return jobRunOut{Names: paused, Load: len(paused) > 0 && !notReady, NotApplied: notReady && len(paused) > 0}, nil
}

// eligibleNames are the automatic, unpaused names (the only ones a pause can touch).
func (d *svcDeps) eligibleNames(ctx context.Context) ([]string, error) {
	rows, err := d.DomainStore.List(ctx)
	if err != nil {
		return nil, err
	}
	all, err := domainstore.NamesByServer(ctx, d.DomainStore.DB.R)
	if err != nil {
		return nil, err
	}
	// Not the names of enrolled servers: this server's proxy knows nothing of their
	// certificates, their failures never reach the database, and the restart budget pauses
	// them where needed.
	remote := map[string]bool{}
	for _, n := range all {
		remote[n.Name] = n.Server != ""
	}
	var out []string
	for _, r := range rows {
		if !remote[r.Name] && r.Kind == domainstore.KindApp && r.CertSource == domainstore.SourceACME && !r.AcmePaused && proxyspec.NeedsCertificate(r.Via) && r.ServedByID == 0 {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

// runResume is domains.resume_acme: every due name is resumed in one load of this server,
// and every other server with a resumed name is sent its list. The next due name's job row
// is queued in the same transaction as the resume.
func (d *svcDeps) runResume(ctx context.Context) (jobRunOut, error) {
	out, behind, err := d.resume(ctx)
	out.NotApplied = out.NotApplied || len(behind) > 0
	return out, err
}

// resume is runResume with the outcomes apart: NotApplied of the result is about this
// server, behind holds the other servers that did not get their list (their next sync
// sends it).
func (d *svcDeps) resume(ctx context.Context) (jobRunOut, map[string]bool, error) {
	if err := d.needDomains(); err != nil {
		return jobRunOut{}, nil, err
	}
	var resumed []string
	err := d.Routes.ApplyRoutesNoRetry(ctx, func() error {
		var e error
		resumed, _, _, e = d.DomainStore.ResumeDue(ctx)
		return e
	})
	var me *MutateError
	if errors.As(err, &me) {
		return jobRunOut{}, nil, me.Err
	}
	notReady := errors.Is(err, ErrRoutesNotReady)
	res := jobRunOut{Names: resumed, Load: len(resumed) > 0 && !notReady, NotApplied: notReady && len(resumed) > 0}
	if err != nil && !notReady {
		res = jobRunOut{Names: resumed, NotApplied: true}
	}
	if len(resumed) == 0 {
		return res, nil, nil
	}
	all, err := domainstore.NamesByServer(ctx, d.DomainStore.DB.R)
	if err != nil {
		return res, nil, fmt.Errorf("reading the servers of the resumed names: %w", err)
	}
	behind := map[string]bool{}
	asked := map[string]bool{}
	for _, n := range all {
		if n.Server == "" || asked[n.Server] || !slices.Contains(resumed, n.Name) {
			continue
		}
		asked[n.Server] = true
		if err := d.refreshServer(ctx, n.Server); err != nil {
			d.Log.Warn("a server did not get a resumed domain", "server", n.Server, "err", agent.CleanText(err.Error(), 200))
			behind[n.Server] = true
		}
	}
	return res, behind, nil
}

// serverOfName is the enrolled server of an app's domain, "" for this one.
func (d *svcDeps) serverOfName(ctx context.Context, name string) (string, error) {
	all, err := domainstore.NamesByServer(ctx, d.DomainStore.DB.R)
	if err != nil {
		return "", err
	}
	for _, n := range all {
		if n.Name == name {
			return n.Server, nil
		}
	}
	return "", nil
}

// recordEvent is domains.record_cert_event.
func (d *svcDeps) recordEvent(ctx context.Context, in CertEventIn) (CertEventOut, error) {
	if err := d.needDomains(); err != nil {
		return CertEventOut{}, err
	}
	ev := domainstore.CertEvent{Obtained: in.Kind == "obtained", Identifier: in.Identifier, Renewal: in.Renewal,
		Issuer: in.Issuer, ProblemType: in.ProblemType, Detail: in.Detail}
	if in.At != "" {
		if t, err := time.Parse(time.RFC3339Nano, in.At); err == nil {
			ev.At = t
		}
	}
	out, err := d.DomainStore.RecordCertEvent(ctx, ev)
	d.Routes.dom.invalidatePanel() // a certificate event can change the panel domain's verdict
	if err != nil {
		return CertEventOut{}, err
	}
	if out.Known && ev.Obtained && d.DNS != nil {
		// A move back to direct may have waited for this certificate. Apart: this runs on the
		// certificate library's goroutine, which must not wait for the route lock.
		go func() {
			lctx, cancel := context.WithTimeout(d.DNS.life(), moveTimeout)
			defer cancel()
			d.lookAtMove(lctx, ev.Identifier)
		}()
	}
	if !out.Known {
		// An event for a name with no row (an issuance that finished after the load that
		// removed it): dropped and counted, never stored, never a reason to pause or load.
		d.Routes.dom.ignored.Add(1)
	}
	// The pause job (debounced two minutes, at most one queued) was queued in the event's
	// own transaction. No route lock is taken here (certmagic's goroutine), and no load.
	return CertEventOut{Known: out.Known, WantPause: out.WantPause}, nil
}

// DomainEventWriter returns the callback step 5's adapter wants: it turns one agent
// event into a domains.record_cert_event call as the system invoker. The context is the
// adapter's (a real 2 s deadline that bounds the database wait).
func DomainEventWriter(invoke func(ctx context.Context, name string, raw json.RawMessage) error) func(ctx context.Context, kind string, identifier string, renewal bool, at time.Time, issuer, problemType, detail string) error {
	return func(ctx context.Context, kind, identifier string, renewal bool, at time.Time, issuer, problemType, detail string) error {
		// The unpause token is removed BEFORE the text goes into an action input (and so
		// into an audit row, a log or a job); the control plane classifies the text first
		// and stores at most MaxEventDetail bytes of it.
		in := CertEventIn{Kind: kind, Identifier: agent.CleanText(identifier, 253), Renewal: renewal, Issuer: agent.CleanText(issuer, 200),
			ProblemType: agent.CleanText(problemType, 200), Detail: agent.CleanText(domains.StripTokens(detail), proxy.MaxEventInput)}
		if !at.IsZero() {
			in.At = at.UTC().Format(time.RFC3339Nano)
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		return invoke(ctx, "domains.record_cert_event", raw)
	}
}

const copyTime = "2006-01-02 15:04 MST"

// domainMessage is the copy of a state's code, filled with the row's cleaned values (the
// CA's text is already cleaned and cut; the UI shows it as text). Nil for a state with no
// copy (secure, setting up, and the unknown state when the agent did not answer).
func domainMessage(o DomainOut, r domainstore.Domain, s domains.State, configErr string) *domains.Message {
	if o.Code == "" {
		return nil
	}
	a := domains.Args{"name": o.Name, "addr": o.Name, "detail": o.Detail, "portal": o.Detail, "issuer": o.Issuer, "reason": configErr,
		"limit": "Let's Encrypt's rate limit", "check": "it failed the safety check", "cause": "resolver error"}
	utc := func(t time.Time) string { return t.UTC().Format(copyTime) }
	// "ServerDock tries again at <time>" is paused_until (the latest of the windows, the
	// Retry-After and the back-off); cert_retry_after is the CA's own word and belongs
	// to the rate-limit row only.
	if o.Code == domains.CodeRateLimited {
		if ra := r.RetryAfter(); !ra.IsZero() {
			a["time"] = utc(ra)
		}
	} else if t := r.PausedUntilT(); !t.IsZero() {
		a["time"] = utc(t)
	}
	if o.RetryAvailableAt != "" {
		if t, err := time.Parse(time.RFC3339, o.RetryAvailableAt); err == nil {
			a["available"] = utc(t)
		}
	}
	if t, err := time.Parse(time.RFC3339, o.NotAfter); err == nil {
		a["date"] = utc(t)
	}
	// A certificate made on the server is not replaced by an upload.
	if sc := o.SiteCertificate; sc != nil && sc.Installed && o.Source == "upload" && o.CertificateID == 0 {
		a["site"] = domainstore.SiteOwn
		if sc.InternalCA {
			a["site"] = domainstore.SiteInternal
		}
	}
	if o.DaysLeft > 0 || o.Code == domains.CodeBYOExpiring {
		a["n"] = strconv.Itoa(o.DaysLeft)
		if s.Kind == domains.StateNeedsAction {
			a["urgent"] = "1"
		}
	}
	if r.AcmePauseStreak >= 2 {
		a["streak"], a["n"] = "1", strconv.Itoa(r.AcmePauseStreak)
	}
	if o.Code == domains.CodeRateLimited && s.Kind == domains.StateNeedsAction {
		a["trusted"] = "1"
	}
	m, ok := domains.CopyFor(o.Code, a)
	if !ok {
		return nil
	}
	return &m
}

// appRowsOnly drops the panel domain's row: it belongs to panel.status.
func appRowsOnly(rows []domainstore.Domain) []domainstore.Domain {
	out := rows[:0:0]
	for _, r := range rows {
		if r.Kind == domainstore.KindApp {
			out = append(out, r)
		}
	}
	return out
}

// notPanelRows is the apps' and the status pages' names: what domains.list shows.
func notPanelRows(rows []domainstore.Domain) []domainstore.Domain {
	out := rows[:0:0]
	for _, r := range rows {
		if r.Kind != domainstore.KindPanel {
			out = append(out, r)
		}
	}
	return out
}

// hadFailures reports whether the row's cert_fail_times array holds any entry. Anything
// that does not parse as an array counts as a recorded failure, so the old copy is kept.
func hadFailures(js string) bool {
	var raw []string
	if json.Unmarshal([]byte(js), &raw) != nil {
		return true
	}
	return len(raw) > 0
}

// CoveredGateMessage is why a name that another server's DNS check covers needs more.
const CoveredGateMessage = "a DNS check of another server covers this name, so adding it needs a signed-in session; API tokens cannot do it"

// freshGate lets only a signed-in person through (two-factor at sign-in).
func (d *svcDeps) freshGate(c actions.Call, message string) error {
	if c.Actor.Kind() != actions.KindUser {
		return &actions.DeniedError{Reason: message}
	}
	if !c.Actor.TwoFactorUntil().After(d.Now()) {
		return &actions.DeniedError{Reason: "a signed-in session is required: " + message, Code: "mfa_required"}
	}
	return nil
}

// coveredGate runs the two-factor check when name, on server, is below a DNS-01 name of an
// app on another server (domainstore.ErrNameNeedsGate without it).
func (d *svcDeps) coveredGate(ctx context.Context, c actions.Call, name, server string) (bool, error) {
	n, err := domains.ParseDomainName(name)
	if err != nil {
		return false, nil // the store refuses a bad name itself
	}
	all, err := domainstore.TrustByServer(ctx, d.DB.R)
	if err != nil {
		return false, err
	}
	for _, o := range all {
		if o.DNS && !strings.EqualFold(o.Server, server) && covers(dnsBase(o.Name), n.ASCII) {
			return true, d.freshGate(c, CoveredGateMessage)
		}
	}
	return false, nil
}
