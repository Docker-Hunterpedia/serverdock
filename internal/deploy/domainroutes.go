package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The domain part of the route code (plan 0006 steps 6 and 7). Everything here runs
// under the one route lock, inside Routes.apply: the domains are read from the
// database, the restart budget (D10a) is committed just BEFORE proxy_apply and never
// held across it, and the agent's upload map is kept equal to the database (M1(a)).
//
// A deploy never loads the proxy: the domain upstreams are table entries, so the
// config part (names, test and paused flags, the panel domain, the ACME settings and
// the uploaded names) is the only thing that can make the agent load, and the control
// plane runs the budget only when that part or the port set differs from the last one
// it sent.

// ArgsApplier is the agent client with the domain part (*agentops.Client).
type ArgsApplier interface {
	ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error)
}

// CertClient is the three certificate ops the reconciliation uses (*agentops.Client).
type CertClient interface {
	CertPut(ctx context.Context, host, chainPEM, keyPEM string) (string, error)
	CertDrop(ctx context.Context, host string) error
	CertList(ctx context.Context) ([]agentops.CertListed, error)
}

// SystemJobs queues the install-wide domain jobs (*jobs.Scheduler).
type SystemJobs interface {
	EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (int64, bool, error)
}

// DomainConfig wires the domain part into Routes.
type DomainConfig struct {
	Store *domainstore.Store
	Certs CertClient
	Jobs  SystemJobs
	// PanelHosts is the current --panel-host list (the generator leaves out a domain
	// equal to one, D4).
	PanelHosts func() []string
	// ACME returns the certificate-authority settings (the contact e-mail; the flags
	// of step 8 join it). Nil means Let's Encrypt production with no contact. An error
	// (a database read failed) stops the send: a part built with an unknown e-mail would
	// change the config hash and load for nothing.
	ACME func(ctx context.Context) (agentops.ACMESpec, error)
	// KeepIP is the break-glass switch (step 10). Nil means off.
	KeepIP func(ctx context.Context) bool
	// Status asks the agent for the certificate state of names (cert_status). A nil
	// function, or an error, makes the budget fall back to the database (a certificate
	// was obtained) and the read side say "unknown".
	Status func(ctx context.Context, names []string) ([]agentops.HostCertStatus, error)
	// AgentStatusOnly says that the database records no certificate events for these names
	// (an enrolled server): when Status fails, the send fails, and no restart is counted.
	AgentStatusOnly bool
	// NoRoots reports a host with no system CA certificates (D6). Nil checks this
	// process's pool; the local agent runs on the same host.
	NoRoots func() bool
	// KeepIPFlag is --panel-keep-ip: the break-glass switch held by a server flag.
	KeepIPFlag bool
	Now        func() time.Time
}

// domainRoutes is the state of the domain part. The fields marked "lock" are guarded
// by the route lock; the status block by Routes.statusMu.
type domainRoutes struct {
	cfg DomainConfig
	px  ArgsApplier

	lastPorts, lastTLS string // lock: the port set and TLS part last sent
	// committedUploaded are the uploaded names the agent's COMMITTED part lists: updated
	// only by an apply whose result has no config error (and by the boot part once Start
	// loaded it). While the committed part lists a name, its entry is never dropped, so a
	// failed load can never take an upload away from a config that still serves it.
	committedUploaded map[string]bool
	hide              map[string]bool // lock: names left out of one load (test to production)

	bootPart   domainPart      // lock: the base part BootPart built (applied once Start loaded it)
	bootPaused map[string]bool // lock: names the base part pauses in memory because the budget failed

	// ignored counts certificate events for names with no domain row (a leftover
	// issuance that finished after its name was removed): dropped, never stored.
	ignored atomic.Int64

	// status, guarded by mu (readers never hold the route lock)
	mu            sync.Mutex
	configErr     string
	bootErr       string
	applied       map[string]bool
	appliedPaused map[string]bool
	appliedPanel  string // the panel domain of the last successfully loaded part
	dropFailed    map[string]string

	// The panel domain's last answer from the agent (cert_status), so the sign-in refusal
	// check does not ask on every request. Guarded by pmu, never by mu (setApplied calls
	// invalidatePanel with mu held).
	pmu       sync.Mutex
	pcache    panelCache
	putFailed map[string]string
}

// SetDomains turns the domain part on. It is called once, before the routes are used.
func (r *Routes) SetDomains(cfg DomainConfig) error {
	if cfg.Store == nil {
		return errors.New("deploy: the domain part needs a domain store")
	}
	px, ok := r.px.(ArgsApplier)
	if !ok {
		return errors.New("deploy: the proxy client cannot carry domains")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.PanelHosts == nil {
		cfg.PanelHosts = func() []string { return nil }
	}
	if cfg.KeepIP == nil {
		cfg.KeepIP = func(ctx context.Context) bool { on, _ := r.KeepIPState(ctx); return on }
	}
	r.dom = &domainRoutes{cfg: cfg, px: px, hide: map[string]bool{}, committedUploaded: map[string]bool{},
		applied: map[string]bool{}, appliedPaused: map[string]bool{}, dropFailed: map[string]string{}, putFailed: map[string]string{}}
	return nil
}

// Domains reports whether the domain part is on.
func (r *Routes) Domains() bool { return r.dom != nil }

// domainPart is the built domain part of one proxy_apply.
type domainPart struct {
	specs    []agentops.DomainSpec
	panel    *agentops.PanelSpec
	acme     *agentops.ACMESpec
	uploaded []string
	source   map[string]string // name -> cert source
	tunnel   bool              // this server has a tunnel (plan 0041)
}

func (p domainPart) tlsKey() string {
	var b strings.Builder
	ds := make([]string, 0, len(p.specs))
	for _, d := range p.specs {
		if d.Block {
			continue // not configuration
		}
		e := fmt.Sprintf("%s|%t|%t", d.Host, d.Test, d.Paused)
		if d.Challenge != "" || d.Via != "" {
			e += "|" + d.Challenge + "|" + d.Via
		}
		ds = append(ds, e)
	}
	sort.Strings(ds)
	b.WriteString(strings.Join(ds, "\n"))
	b.WriteString("\n#")
	if p.tunnel {
		b.WriteString("tunnel#")
	}
	if p.panel != nil {
		b.WriteString(p.panel.Domain)
		if p.panel.Paused {
			b.WriteString("|paused")
		}
	}
	b.WriteString("\n#")
	if p.acme != nil {
		fmt.Fprintf(&b, "%s|%s|%s|%s", p.acme.Directory, p.acme.Email, p.acme.CARootFile, p.acme.Issuer)
	}
	up := append([]string(nil), p.uploaded...)
	sort.Strings(up)
	b.WriteString("\n#" + strings.Join(up, ","))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// hash covers everything that makes a send necessary: the TLS part, the table
// entries (upstreams, pages) and the break-glass flag.
func (p domainPart) hash() string {
	var b strings.Builder
	b.WriteString(p.tlsKey())
	ds := append([]agentops.DomainSpec(nil), p.specs...)
	sort.Slice(ds, func(i, j int) bool { return ds[i].Host < ds[j].Host })
	for _, d := range ds {
		fmt.Fprintf(&b, "\n%s|%s|%s|%d", d.Host, d.Upstream, d.Page, d.Rules)
		if d.Proxied {
			b.WriteString("|proxied") // a table value: it is sent, and costs no load
		}
		if d.Guard != 0 {
			fmt.Fprintf(&b, "|guard %d %t", d.Guard, d.Closed)
		}
		if d.Site != nil {
			fmt.Fprintf(&b, "|site %+v", *d.Site)
		}
		if d.Pool != nil {
			fmt.Fprintf(&b, "|pool %d", *d.Pool)
		}
		if d.Block {
			b.WriteString("|block") // a table value: it is sent, and costs no load
		}
		if d.Redirect != nil {
			fmt.Fprintf(&b, "|to %s %t", d.Redirect.Host, d.Redirect.Permanent)
		}
	}
	if p.panel != nil {
		fmt.Fprintf(&b, "\nkeep=%t", p.panel.KeepIP)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func portsKey(routes []agentops.Route) string {
	ps := make([]int, 0, len(routes))
	for _, r := range routes {
		ps = append(ps, r.Port)
	}
	sort.Ints(ps)
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(strconv.Itoa(p) + ",")
	}
	return b.String()
}

// autoNames are the automatic names in the part that the budget looks at: not paused
// already, not a name left out of this load.
func (p domainPart) autoNames() []string {
	var out []string
	for _, d := range p.specs {
		if p.source[d.Host] == domainstore.SourceACME && !d.Paused && proxyspec.NeedsCertificate(d.Via) {
			out = append(out, d.Host)
		}
	}
	// The panel domain is budgeted like an app name (D10a): an automatic name with no
	// certificate that is not paused already.
	if p.panel != nil && p.panel.Domain != "" && !p.panel.Paused {
		out = append(out, p.panel.Domain)
	}
	sort.Strings(out)
	return out
}

func (p *domainPart) setPaused(name string) {
	if p.panel != nil && p.panel.Domain == name {
		p.panel.Paused = true
	}
	for i := range p.specs {
		if p.specs[i].Host == name {
			p.specs[i].Paused = true
		}
	}
}

type domainRow struct {
	name, source  string
	test, paused  bool
	service       int64
	containerPort int
	deploy        int64
	ip            string
	obtained      string
	routeErr      string
	challenge     string // "http" or "dns" (plan 0041)
	via           string // "direct", "tunnel" or "moving"
	proxied       bool   // marked as behind Cloudflare (plan 0041)
	redirectTo    string // the domain this one sends its visitors to
	permanent     bool
	static        bool // a static site: it has no container port and needs none
	served        bool // a wildcard's certificate serves it: never automated (plan 0045)
}

// domainRows reads the app domains of this server's projects only (the panel domain is always
// this server's); a remote project's domains go to its server's own route list (plan 0031 D6).
func (r *Routes) domainRows(ctx context.Context) ([]domainRow, error) {
	// This server's routes read the projects with no server; a server's own routes read its own.
	rs, err := r.db.R.QueryContext(ctx, `
		SELECT dm.name, dm.cert_source, dm.test_certs, dm.acme_paused, dm.service_id,
		       COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END, s.container_port, 0),
		       COALESCE(s.active_deploy_id, 0), COALESCE(d.ip, ''), COALESCE(dm.cert_obtained_at, ''), COALESCE(dm.route_error, ''),
		       COALESCE(rt.name, ''), dm.redirect_permanent, dm.challenge, dm.via, dm.proxied,
		       s.static_json IS NOT NULL OR COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.static') IS NOT NULL END, 0),
		       dm.served_by_id IS NOT NULL
		FROM domains dm LEFT JOIN domains rt ON rt.id = dm.redirect_to_id AND rt.service_id = dm.service_id JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE dm.kind = 'app' AND ifnull(p.server_name, '') = ? COLLATE NOCASE ORDER BY dm.id`, r.server)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []domainRow
	for rs.Next() {
		var x domainRow
		var test, paused, permanent int
		if err := rs.Scan(&x.name, &x.source, &test, &paused, &x.service, &x.containerPort, &x.deploy, &x.ip, &x.obtained, &x.routeErr, &x.redirectTo, &permanent, &x.challenge, &x.via, &x.proxied, &x.static, &x.served); err != nil {
			return nil, err
		}
		x.test, x.paused, x.permanent = test == 1, paused == 1, permanent == 1
		out = append(out, x)
	}
	return out, rs.Err()
}

type statusRow struct {
	name, routeErr string
	page           int64
	paused         bool
}

// statusRows reads the names of the status pages.
func (r *Routes) statusRows(ctx context.Context) ([]statusRow, error) {
	rs, err := r.db.R.QueryContext(ctx, `SELECT name, status_page_id, acme_paused, COALESCE(route_error, '') FROM domains WHERE kind = 'status' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []statusRow
	for rs.Next() {
		var x statusRow
		if err := rs.Scan(&x.name, &x.page, &x.paused, &x.routeErr); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rs.Err()
}

// RouteError texts the generator records on a domain it leaves out (D4).
const (
	routeErrPanelHost = "this name is one of the panel's own addresses"
	routeErrNoPort    = "the service has no container port, so there is nothing to send visitors to"
	routeErrName      = "this name can't get a public certificate"
)

// build makes the domain part from the database and the state map. boot is true for
// the base config at start: no Docker state, every domain "not running". The caller
// holds the route lock (or, at boot, nothing else runs).
func (d *domainRoutes) build(ctx context.Context, r *Routes, boot bool) (domainPart, error) {
	rows, err := r.domainRows(ctx)
	if err != nil {
		return domainPart{}, fmt.Errorf("reading the domains: %w", err)
	}
	var containers []Container
	if !boot {
		containers = r.state.snapshot()
	}
	panelHosts := d.cfg.PanelHosts()
	own, err := r.siteCertNames(ctx) // plan 0046 D
	if err != nil {
		return domainPart{}, fmt.Errorf("reading the certificates of this server: %w", err)
	}
	p := domainPart{source: map[string]string{}}
	// While this server has a wildcard, a name that is left out below would be answered by the
	// wildcard's app, so it is sent as a block row, which only says "not running" (plan 0041).
	wild := map[string]bool{} // the names under this server's wildcards
	for _, x := range rows {
		if base, ok := strings.CutPrefix(x.name, "*."); ok {
			wild[base] = true
		}
	}
	full := false // a block row found no room
	block := func(name string) {
		// A name the proxy would refuse cannot be sent: it would refuse the whole list. ParseName
		// stores no such name. On this server a panel host is answered before any app.
		if len(wild) == 0 || proxyspec.ValidDomainName(name) != nil {
			return
		}
		if _, err := domains.CheckAppDomainName(name, panelHosts); err != nil && r.server == "" {
			return
		}
		if len(p.specs) >= domains.MaxTotal {
			full = true
			return
		}
		p.specs = append(p.specs, agentops.DomainSpec{Host: name, Block: true})
	}
	for _, x := range rows {
		if d.hide[x.name] {
			block(x.name)
			continue
		}
		// Per-route validation: one bad domain never blocks the others.
		reason := ""
		switch {
		case func() bool { _, err := domains.CheckAppDomainName(x.name, panelHosts); return err != nil }():
			reason = routeErrPanelHost
		// A private name is served with an uploaded certificate only (plan 0046 G).
		case proxyspec.ValidDomainName(x.name) != nil, domains.Private(x.name) && x.source != domainstore.SourceUpload:
			reason = routeErrName
		case x.containerPort <= 0 && !x.static:
			reason = routeErrNoPort
		}
		// routeErrWildcardFull is set and cleared below, where it is known.
		if reason != x.routeErr && !(reason == "" && x.routeErr == routeErrWildcardFull) { // a write only when it changes
			_ = d.cfg.Store.SetRouteError(ctx, x.name, reason)
		}
		if reason != "" {
			block(x.name)
			continue
		}
		if r.server != "" && x.source != domainstore.SourceACME && !own[x.name] {
			block(x.name)
			continue // never send a stored certificate's key to another server
		}
		spec := agentops.DomainSpec{Host: x.name, Test: x.test, Paused: x.served || x.paused && x.source == domainstore.SourceACME, Proxied: x.proxied}
		if x.challenge == "dns" {
			spec.Challenge = proxyspec.ChallengeDNS
		}
		if x.via != "direct" {
			spec.Via = x.via
		}
		if !boot {
			spec.Upstream, spec.Page, spec.Pool = r.domainTarget(containers, x)
			var site *proxyspec.SiteRef
			if x.static {
				if site, err = r.staticRef(ctx, x.service); err != nil {
					return domainPart{}, err
				}
			}
			if site != nil {
				spec.Upstream, spec.Page, spec.Site, spec.Pool = "", "", site, nil
			}
			spec.Rules = r.rules.at[x.service]
			spec.Guard, spec.Closed = r.guards.of(x.service)
			if x.redirectTo != "" {
				spec.Redirect = &proxyspec.HostRedirect{Host: x.redirectTo, Permanent: x.permanent}
			}
		}
		p.specs = append(p.specs, spec)
		p.source[x.name] = x.source
		if x.source == domainstore.SourceUpload {
			p.uploaded = append(p.uploaded, x.name)
		}
	}
	// A status page's name (plan 0063): this server's only, and never the panel's route. It serves
	// the page's one file, whether or not the page is published.
	if r.server == "" {
		pages, err := r.statusRows(ctx)
		if err != nil {
			return domainPart{}, fmt.Errorf("reading the names of the status pages: %w", err)
		}
		for _, x := range pages {
			if d.hide[x.name] {
				block(x.name)
				continue
			}
			reason := ""
			if _, err := domains.CheckAppDomainName(x.name, panelHosts); err != nil {
				reason = routeErrPanelHost
			} else if proxyspec.ValidDomainName(x.name) != nil || domains.Private(x.name) {
				reason = routeErrName
			}
			if reason != x.routeErr {
				_ = d.cfg.Store.SetRouteError(ctx, x.name, reason)
			}
			if reason != "" {
				block(x.name)
				continue
			}
			spec := agentops.DomainSpec{Host: x.name, Paused: x.paused}
			if !boot {
				spec.Site = &proxyspec.SiteRef{Page: x.page}
			}
			p.specs = append(p.specs, spec)
			p.source[x.name] = domainstore.SourceACME
		}
	}
	sort.Strings(p.uploaded)
	var acme agentops.ACMESpec
	if d.cfg.ACME != nil {
		a, err := d.cfg.ACME(ctx)
		if err != nil {
			return domainPart{}, fmt.Errorf("reading the ACME settings: %w", err)
		}
		acme = a
	}
	p.acme = &acme
	if err := r.moveNames(ctx, &p); err != nil { // plan 0046 A
		return domainPart{}, fmt.Errorf("reading the names of the moves: %w", err)
	}
	if len(wild) > 0 {
		// Names a wildcard here covers and that are not this server's to answer: the apps' of the
		// other servers, and on an enrolled server the panel's, which nothing there answers first.
		others, err := r.otherServersNames(ctx, r.server)
		if err != nil {
			return domainPart{}, fmt.Errorf("reading the domains of the other servers: %w", err)
		}
		if r.server != "" {
			pages, err := r.statusRows(ctx)
			if err != nil {
				return domainPart{}, err
			}
			for _, x := range pages {
				others = append(others, x.name)
			}
			prow, ok, err := d.cfg.Store.GetPanel(ctx)
			if err != nil {
				return domainPart{}, err
			}
			if ok {
				others = append(others, prow.Name)
			}
			others = append(others, panelHosts...)
		}
		for _, h := range others {
			k, ok := domains.NormaliseHost(h) // not a wildcard: "*" is no Host
			if !ok {
				continue
			}
			if _, base, _ := strings.Cut(k, "."); wild[base] && !slices.ContainsFunc(p.specs, func(s agentops.DomainSpec) bool { return s.Host == k }) {
				block(k)
			}
		}
		if full {
			// No room: the wildcards are left out, with their block rows, so that everything
			// else still applies.
			p.specs = slices.DeleteFunc(p.specs, func(s agentops.DomainSpec) bool { return s.Block || domains.IsWildcard(s.Host) })
			p.uploaded = slices.DeleteFunc(p.uploaded, domains.IsWildcard)
			maps.DeleteFunc(p.source, func(name, _ string) bool { return domains.IsWildcard(name) })
		}
	}
	for _, x := range rows {
		if !domains.IsWildcard(x.name) {
			continue
		}
		switch {
		case full && x.routeErr != routeErrWildcardFull:
			r.log.Warn("a wildcard is switched off", "name", x.name, "reason", routeErrWildcardFull)
			_ = d.cfg.Store.SetRouteError(ctx, x.name, routeErrWildcardFull)
		case !full && x.routeErr == routeErrWildcardFull:
			_ = d.cfg.Store.SetRouteError(ctx, x.name, "")
		}
	}
	if err := d.viaPart(ctx, r, &p); err != nil {
		return domainPart{}, err
	}
	if r.server != "" {
		return p, nil
	}
	prow, hasPanel, err := d.cfg.Store.GetPanel(ctx)
	if err != nil {
		return domainPart{}, err
	}
	panelDomain := ""
	if hasPanel {
		panelDomain = prow.Name
	}
	keep := d.cfg.KeepIP != nil && d.cfg.KeepIP(ctx)
	if panelDomain != "" || keep {
		p.panel = &agentops.PanelSpec{Domain: panelDomain, KeepIP: keep, Paused: hasPanel && prow.AcmePaused && prow.CertSource == domainstore.SourceACME}
		if hasPanel {
			// The last failure that stops the redirect, kept apart from the row's last error
			// (a later rate limit must not erase it); seeds the agent's rule only.
			if t, ferr := d.cfg.Store.PanelRedirectFailedAt(ctx); ferr == nil && !t.IsZero() {
				p.panel.FailedAt = t.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return p, nil
}

// domainTarget is the upstream or page of one domain: the same rule as an app route,
// through the same overrides and the same state map (a deploy's switch, the
// maintenance page and "not running" all reach a domain the way they reach a port).
func (r *Routes) domainTarget(containers []Container, x domainRow) (upstream, page string, pool *int) {
	deploy, ip, port := x.deploy, x.ip, x.containerPort
	if o, ok := r.overrideOf(x.service); ok {
		switch o.Kind {
		case OverrideMaintenance:
			return "", agentops.PageMaintenance, nil
		case OverrideNotRunning:
			return "", agentops.PageNotRunning, nil
		case OverrideUpstream:
			deploy, ip = o.Deploy, o.IP
			if o.Port > 0 {
				port = o.Port
			}
		}
	}
	if upstream, pool := r.upstreamOf(containers, x.service, deploy, ip, port); upstream != "" {
		return upstream, "", pool
	}
	return "", agentops.PageNotRunning, nil
}

// BootPart is the base config's domain part for Start (D4): from the database, no
// Docker call, every domain "not running". The restart budget has already been run
// over its names by BootBudget. It also seeds the "last sent" keys, so the first route
// apply loads only if the ports or the part differ.
func (r *Routes) BootPart(ctx context.Context) (proxy.TLSPart, bool, error) {
	if r.dom == nil {
		return proxy.TLSPart{}, false, nil
	}
	if ended, err := endSessionsForDroppedHosts(ctx, r.db, r.dom.cfg.PanelHosts(), r.CancelJobs); err != nil {
		r.log.Warn("the sessions of a removed --panel-host could not be ended", "err", err.Error())
	} else if ended {
		r.sessionsEnded("")
	}
	p, err := r.dom.build(ctx, r, true)
	if err != nil {
		return proxy.TLSPart{}, false, err
	}
	if p.panel != nil && r.dom.bootPaused[p.panel.Domain] {
		p.panel.Paused = true // the budget failed: the panel name stays out of automation too, in memory only
	}
	for i := range p.specs {
		if r.dom.bootPaused[p.specs[i].Host] { // the budget failed: certless names stay out of the base part, in memory only
			p.specs[i].Paused = true
		}
	}
	r.dom.lastTLS = p.tlsKey()
	r.dom.lastPorts = ""
	r.dom.bootPart = p
	out := proxy.TLSPart{PanelDomain: "", Uploaded: p.uploaded, Tunnel: p.tunnel}
	for _, s := range p.specs {
		// The one conversion, so the start loads what the first apply would (no second load).
		dom, ok := agentops.DomainFromSpec(s, nil)
		if !ok {
			return proxy.TLSPart{}, false, fmt.Errorf("a domain has a page this build does not know")
		}
		out.Domains = append(out.Domains, dom)
	}
	keep := false
	if p.panel != nil {
		out.PanelDomain, keep, out.PanelPaused = p.panel.Domain, p.panel.KeepIP, p.panel.Paused
		if t, err := time.Parse(time.RFC3339Nano, p.panel.FailedAt); err == nil {
			out.PanelFailedAt = t
		}
	}
	if p.acme != nil {
		out.ACME = proxy.ACME{Directory: p.acme.Directory, Email: p.acme.Email, CARootFile: p.acme.CARootFile, Issuer: p.acme.Issuer}
	}
	return out, keep, nil
}

// BootLoaded tells the domain part how Start went (call it after Applier.Start): with no
// error the base part is what the proxy serves, so its pauses and uploaded names are the
// applied and committed ones; with one, Start fell back to the panel alone, nothing of the
// domain part is applied, and the error is shown (review fix 9).
func (r *Routes) BootLoaded(startErr error, reason string) {
	d := r.dom
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if startErr != nil {
		d.applied, d.appliedPaused = map[string]bool{}, map[string]bool{}
		d.appliedPanel = ""
		d.committedUploaded = map[string]bool{}
		d.bootErr = reason
		return
	}
	d.setApplied(d.bootPart)
	d.committedUploaded = setOf(d.bootPart.uploaded)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.endLateSessions(ctx)
}

// BootBudget runs the restart budget over the names the base config would include,
// before Start loads it (D4 step 3; D10a: boot follows the same rule). Which names
// already have a certificate is not known before the first load, so a name counts as
// present when the database says a certificate was obtained (the agent reloads it
// from DATA/caddy); a restore without that directory re-issues, which plan 0010 warns
// about.
func (r *Routes) BootBudget(ctx context.Context) (domainstore.BudgetResult, error) {
	if r.dom == nil {
		return domainstore.BudgetResult{}, nil
	}
	p, err := r.dom.build(ctx, r, true)
	if err != nil {
		return domainstore.BudgetResult{}, err
	}
	need, err := r.dom.needing(ctx, p.autoNames(), true)
	if err != nil {
		r.dom.bootPaused = setOf(p.autoNames()) // unknown: every automatic name stays out of the base part
		return domainstore.BudgetResult{}, err
	}
	res, err := r.dom.cfg.Store.RunBudget(ctx, need)
	if err != nil {
		// The restarts could not be recorded: a load that cannot be counted must not happen
		// for a name that may be over its budget. The base part leaves out (pauses, in memory
		// only; the database is untouched) every name that has no certificate.
		r.dom.bootPaused = setOf(need)
		return res, err
	}
	// Always: a resume job that was running when the last process died ended "failed",
	// and the paused_until in the database is what says when the next one is due.
	r.dom.scheduleResume(ctx)
	return res, err
}

// needing filters names down to those with no present certificate. boot uses the
// database only; at run time the agent is asked first.
func (d *domainRoutes) needing(ctx context.Context, names []string, boot bool) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	present := map[string]bool{}
	asked := false
	if !boot && d.cfg.Status != nil {
		sts, err := d.cfg.Status(ctx, names)
		switch {
		case err == nil:
			for _, st := range sts {
				present[st.Host] = st.Present
			}
			asked = true
		case d.cfg.AgentStatusOnly:
			return nil, fmt.Errorf("asking for the certificates of the names: %w", err)
		}
	}
	if !asked {
		for _, n := range names {
			dm, err := d.cfg.Store.Get(ctx, n)
			if err != nil {
				return nil, err
			}
			// The database's word: a certificate was obtained AND after the name's newest
			// restart (a restart after it means the name had to be issued again: a test to
			// production switch, a changed CA). Used at boot, and when the agent cannot be asked.
			last, lerr := d.cfg.Store.LastRestart(ctx, dm.Name)
			if lerr != nil {
				return nil, lerr
			}
			present[n] = dm.CertObtainedAt != "" && dm.ObtainedAt().After(last)
		}
	}
	var out, have []string
	for _, n := range names {
		if present[n] {
			have = append(have, n)
		} else {
			out = append(out, n)
		}
	}
	if len(have) > 0 && !boot {
		_ = d.cfg.Store.ResetStreakFor(ctx, have) // a present certificate ends the back-off
	}
	return out, nil
}

func setOf(l []string) map[string]bool {
	m := make(map[string]bool, len(l))
	for _, s := range l {
		m[s] = true
	}
	return m
}

// setApplied records what the last successful load serves (D10: ⏸ only for a name out
// of the last good config).
func (d *domainRoutes) setApplied(p domainPart) {
	names := map[string]bool{}
	paused := map[string]bool{}
	for _, s := range p.specs {
		if s.Block {
			continue // not served
		}
		names[s.Host] = true
		if s.Paused {
			paused[s.Host] = true
		}
	}
	d.appliedPanel = ""
	if p.panel != nil {
		d.appliedPanel = p.panel.Domain
		if p.panel.Domain != "" {
			names[p.panel.Domain] = true
			if p.panel.Paused {
				paused[p.panel.Domain] = true
			}
		}
	}
	d.applied, d.appliedPaused = names, paused
	d.invalidatePanel() // a load is what changes the verdict of the panel domain
}

// scheduleResume queues the single domains_resume job at the earliest paused_until.
func (d *domainRoutes) scheduleResume(ctx context.Context) {
	if d.cfg.Jobs == nil {
		return
	}
	at, ok, err := d.cfg.Store.NextResume(ctx)
	if err != nil || !ok {
		return
	}
	_, _, _ = d.cfg.Jobs.EnqueueSystem(ctx, jobs.KindDomainsResume, at)
}

// budget runs D10a's restart budget for a load that is about to happen. It commits
// before the load and returns the part with any newly paused names marked, and the
// names whose restart was recorded. With count false it only asks for the certificates, so
// that nothing is sent to a server that cannot say which it has, and returns the names
// without one as asked.
func (d *domainRoutes) budget(ctx context.Context, p domainPart, count bool) (out domainPart, recorded, asked []string, err error) {
	need, err := d.needing(ctx, p.autoNames(), false)
	if err != nil {
		return p, nil, nil, err
	}
	if !count {
		return p, nil, need, nil
	}
	res, err := d.cfg.Store.RunBudget(ctx, need)
	if err != nil {
		return p, nil, nil, fmt.Errorf("recording the certificate restart budget: %w", err)
	}
	for _, n := range res.Paused {
		p.setPaused(n)
	}
	if len(res.Paused) > 0 {
		d.scheduleResume(ctx)
	}
	return p, res.Recorded, nil, nil
}

// reconcile keeps the proxy's upload map equal to the database (M1(a)); listed is the
// uploaded set of the part being sent. Rules:
//   - an entry with no stored upload is dropped, EXCEPT while the agent's committed part
//     still lists the name (committedUploaded): then the entry is what that config serves,
//     and a failed load must never take it away (the removal is apply-then-drop);
//   - an entry whose SHA-256 differs from the database's, or that the agent reports stale,
//     is put again from the database; when that fails, or when the name is not listed at
//     all, the entry is dropped: a retired key is never served, the panel leaf is better;
//   - a stored upload the agent lacks is put (a failed first put is not forgotten);
//   - every failure is remembered, shown in Attention, and retried by the next reconcile.
func (d *domainRoutes) reconcile(ctx context.Context, listed map[string]bool) {
	if d.cfg.Certs == nil {
		return
	}
	list, err := d.cfg.Certs.CertList(ctx)
	if err != nil {
		d.setDropFailed("", "the proxy's certificate list could not be read")
		return
	}
	db, err := d.cfg.Store.Uploads(ctx)
	if err != nil {
		return
	}
	have := map[string]bool{}
	still := map[string]bool{}
	for _, e := range list {
		have[e.Host] = true
		u, has := db[e.Host]
		switch {
		case !has:
			if d.committedUploaded[e.Host] {
				continue
			}
			if !d.drop(ctx, e.Host) {
				still[e.Host] = true
			}
		case e.SHA256 != u.SHA256 || e.Stale:
			if !listed[e.Host] && !d.committedUploaded[e.Host] {
				if !d.drop(ctx, e.Host) {
					still[e.Host] = true
				}
				continue
			}
			if err := d.putFromDB(ctx, e.Host); err != nil {
				d.setPutFailed(e.Host, "the certificate could not be loaded into the proxy")
				if !d.drop(ctx, e.Host) { // fail closed
					still[e.Host] = true
				}
				continue
			}
			d.setPutFailed(e.Host, "")
		}
	}
	for name := range db {
		if have[name] || !(listed[name] || d.committedUploaded[name]) {
			continue
		}
		if err := d.putFromDB(ctx, name); err != nil {
			d.setPutFailed(name, "the certificate could not be loaded into the proxy")
			continue
		}
		d.setPutFailed(name, "")
	}
	d.clearResolved(still, db)
}

// drop removes host's entry and says whether it is gone.
func (d *domainRoutes) drop(ctx context.Context, host string) bool {
	if err := d.cfg.Certs.CertDrop(ctx, host); err != nil {
		d.setDropFailed(host, "the old certificate could not be removed from the proxy; ServerDock tries again at the next change")
		return false
	}
	d.setDropFailed(host, "")
	return true
}

func (d *domainRoutes) putFromDB(ctx context.Context, host string) error {
	c, err := d.cfg.Store.LoadCertificate(ctx, host)
	if err != nil {
		return err
	}
	_, err = d.cfg.Certs.CertPut(ctx, host, c.ChainPEM, string(c.KeyPEM()))
	c.Wipe()
	return err
}

func (d *domainRoutes) setDropFailed(host, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if msg == "" {
		delete(d.dropFailed, host)
		return
	}
	d.dropFailed[host] = msg
}

func (d *domainRoutes) setPutFailed(host, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if msg == "" {
		delete(d.putFailed, host)
		return
	}
	d.putFailed[host] = msg
}

// clearResolved forgets a failure that no longer holds: the entry is gone from the list,
// or the database has no upload for the name any more.
func (d *domainRoutes) clearResolved(still map[string]bool, db map[string]domainstore.UploadSummary) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.dropFailed, "")
	for h := range d.dropFailed {
		if !still[h] {
			delete(d.dropFailed, h)
		}
	}
	for h := range d.putFailed {
		if _, ok := db[h]; !ok {
			delete(d.putFailed, h)
		}
	}
}

// listedUploads is the set of upload domains in the database (every one is listed in the
// part the next apply sends, unless the generator leaves it out).
func (d *domainRoutes) listedUploads(ctx context.Context) map[string]bool {
	rows, err := d.cfg.Store.List(ctx)
	out := map[string]bool{}
	if err != nil {
		return out
	}
	for _, r := range rows {
		if r.Kind == domainstore.KindApp && r.CertSource == domainstore.SourceUpload {
			out[r.Name] = true
		}
	}
	return out
}

// dropRemoved drops the entry of a domain that was just removed after the proxy could
// not be told (fail closed). A failure is remembered and shown like any failed drop.
func (d *domainRoutes) dropRemoved(ctx context.Context, name string) {
	if d.cfg.Certs != nil {
		d.drop(ctx, name)
	}
}

// putUpload is the "put" of put-then-apply: under the route lock, right after the
// database commit, and immediately before the apply that lists the name (nothing else
// can apply between them). It frees stale entries first (they count against
// MaxUploaded). A put that fails drops the name's old entry, so a replaced key is never
// served after a failed replacement (fail closed), and is remembered: the reconcile after
// each apply puts it again. A refusal also sets cert_put_refused.
func (d *domainRoutes) putUpload(ctx context.Context, host string) error {
	if d.cfg.Certs == nil {
		return errors.New("no proxy")
	}
	d.reconcile(ctx, d.listedUploads(ctx))
	return d.putOne(ctx, host)
}

// putUploads is putUpload for several hosts with ONE reconcile (one certificate list read
// and one pass over the stale entries) instead of one per host. It returns the hosts whose
// put failed, in the order given.
func (d *domainRoutes) putUploads(ctx context.Context, hosts []string) []string {
	if len(hosts) == 0 {
		return nil
	}
	if d.cfg.Certs == nil {
		return append([]string(nil), hosts...)
	}
	d.reconcile(ctx, d.listedUploads(ctx))
	var failed []string
	for _, h := range hosts {
		if d.putOne(ctx, h) != nil {
			failed = append(failed, h)
		}
	}
	return failed
}

// putOne is one host's put without the reconcile: success clears its flags; a failure
// sets the matching flag, is remembered and drops the host's old entry (fail closed).
func (d *domainRoutes) putOne(ctx context.Context, host string) error {
	err := d.putFromDB(ctx, host)
	if err == nil {
		d.setPutFailed(host, "")
		return d.cfg.Store.ClearFlags(ctx, host)
	}
	if errors.Is(err, domainstore.ErrKeyUnavailable) {
		_ = d.cfg.Store.SetFlag(ctx, host, "cert_key_lost")
	} else if agentops.IsCode(err, agent.CodeInvalid) {
		_ = d.cfg.Store.SetFlag(ctx, host, "cert_put_refused")
	}
	d.setPutFailed(host, "the certificate could not be loaded into the proxy")
	d.drop(ctx, host) // fail closed: the old entry, if any, is a retired key
	return err
}

// Status is what the read side shows of the domain part.
type DomainStatus struct {
	ConfigError string
	BootError   string
	// IgnoredEvents counts certificate events for names with no domain row.
	IgnoredEvents int64
	Applied       map[string]bool
	Paused        map[string]bool
	// Uploaded are the uploaded names of the committed part.
	Uploaded map[string]bool
	// Attention lists problems of the upload map the control plane could not fix.
	Attention []string
}

// DomainStatus returns a snapshot of the applier's committed state.
func (r *Routes) DomainStatus() DomainStatus {
	if r.dom == nil {
		return DomainStatus{}
	}
	d := r.dom
	d.mu.Lock()
	defer d.mu.Unlock()
	out := DomainStatus{ConfigError: d.configErr, BootError: d.bootErr, IgnoredEvents: d.ignored.Load(), Applied: map[string]bool{}, Paused: map[string]bool{}}
	for k := range d.applied {
		out.Applied[k] = true
	}
	out.Uploaded = maps.Clone(d.committedUploaded)
	for k := range d.appliedPaused {
		out.Paused[k] = true
	}
	for h, m := range d.dropFailed {
		if h != "" {
			m = h + ": " + m
		}
		out.Attention = append(out.Attention, m)
	}
	for h, m := range d.putFailed {
		out.Attention = append(out.Attention, h+": "+m)
	}
	sort.Strings(out.Attention)
	return out
}

// sendDomains is send with the domain part. The caller holds the route lock.
func (r *Routes) sendDomains(ctx context.Context, retry bool) error {
	d := r.dom
	routes, err := r.build(ctx)
	if err != nil {
		return err
	}
	part, err := d.build(ctx, r, false)
	if err != nil {
		return err
	}
	if r.noGuard { // plan 0040
		part.specs = dropStrayPools(withoutGuard(agentops.ApplyArgs{Domains: part.specs})).Domains
	}
	h := hashRoutes(routes) + "|" + part.hash() + r.rules.hash() + r.pools.hash()
	troubled := r.hasFailed() || d.configError() != ""
	if h == r.lastHash && !(retry && troubled) {
		return nil
	}
	ports := portsKey(routes)
	// A load happens only for a new port set, a new TLS part, or a retry of something
	// that failed (the agent's own rule, D3). The budget runs once before it.
	mayLoad := ports != d.lastPorts || part.tlsKey() != d.lastTLS || (retry && troubled)
	// The first list this process sends to an enrolled server: ServerDock's restart is none of
	// that server's proxy, which may run exactly this list with an order under way. A pause
	// here would make the load that cancels it, so no name is counted or paused before, and a
	// load the server reports is counted after.
	first := r.server != "" && d.lastTLS == ""
	var recorded []string
	var asked []string // the names without a certificate, when the budget did not count them
	if mayLoad {
		d.reconcile(ctx, setOf(part.uploaded))
		part, recorded, asked, err = d.budget(ctx, part, !first)
		if err != nil {
			// Nothing was sent: an unrecorded restart must not be taken.
			return err
		}
		h = hashRoutes(routes) + "|" + part.hash() + r.rules.hash() + r.pools.hash()
	}
	// RetryFailed asks the agent to try again what failed: a port it could not bind, or a
	// domain part it could not load (D3's retry path).
	args := agentops.ApplyArgs{Routes: routes, RetryFailed: retry && troubled, Domains: part.specs,
		Panel: part.panel, ACME: part.acme, Uploaded: part.uploaded, Rules: r.rules.list, Tunnel: part.tunnel, Pools: r.pools.list}
	res, err := d.px.ProxyApplyArgs(ctx, args)
	if err != nil {
		r.lastHash = ""
		// An agent that could not take the request at all loaded nothing: there is nothing to count.
		if mayLoad && len(recorded) > 0 && !errors.Is(err, errRequestTooLarge) {
			// The outcome is unknown: the agent may have made its loads (a port retry, the
			// fallback, the restore) before the reply was lost. Count the worst case for the
			// names already recorded (D10a: over-counting is the safe side).
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = d.cfg.Store.RecordRestarts(rctx, recorded, 2)
			cancel()
		}
		return fmt.Errorf("applying the app routes: %w", err)
	}
	r.lastHash, r.configRefused = h, res.ConfigError != ""
	if res.LeftOut > 0 {
		r.lastHash = "" // see sendPorts
	}
	d.lastPorts, d.lastTLS = ports, part.tlsKey()
	failed := make(map[int]bool, len(res.FailedPorts))
	for _, p := range res.FailedPorts {
		failed[p] = true
	}
	r.statusMu.Lock()
	r.failed = failed
	r.statusMu.Unlock()
	if r.server != "" && len(res.NoCert) > 0 { // plan 0046 D: it holds no certificate for these
		// What was sent is not what the server serves: a new certificate for the same list must go out.
		r.lastHash = ""
		// Only names this list sent as uploaded: an agent names nothing else.
		for _, name := range res.NoCert {
			i := slices.Index(part.uploaded, name)
			if i < 0 {
				continue
			}
			part.uploaded = slices.Delete(slices.Clone(part.uploaded), i, i+1)
			if err := d.cfg.Store.LoseSiteCert(context.WithoutCancel(ctx), r.server, name); err != nil {
				r.log.Warn("a lost certificate could not be recorded", "name", name, "err", err.Error())
			}
		}
	}
	d.mu.Lock()
	d.configErr = res.ConfigError
	if res.ConfigError == "" {
		d.setApplied(part)
		d.bootErr = ""
		// Only a result with no config error says the new part is the committed one.
		d.committedUploaded = setOf(part.uploaded)
	}
	d.mu.Unlock()
	if res.ConfigError == "" && r.server == "" { // the stored panel name is what the proxy has
		r.endLateSessions(context.WithoutCancel(ctx))
	}
	if len(failed) > 0 {
		r.log.Warn("some app ports could not be opened", "ports", res.FailedPorts)
	}
	if res.ConfigError != "" {
		r.log.Warn("the proxy configuration could not be applied; the previous one keeps serving", "reason", res.ConfigError)
	}
	// The loads the call made beyond the one the budget recorded (bind-isolation
	// retries, the fallback, the restore load) are restarts too (D10a, amended).
	extra := res.Loads
	if mayLoad && !first {
		extra--
	}
	if extra > 0 {
		names := recorded
		switch {
		case mayLoad && first:
			names = asked // answered before the send: a second question that fails loses nothing
		case names == nil:
			names, _ = d.needing(ctx, part.autoNames(), false)
		}
		_ = d.cfg.Store.RecordRestarts(ctx, names, extra)
	}
	// After every apply that sends (not only a load): drops what the committed part no
	// longer lists, puts what the database has and the agent lacks.
	d.reconcile(ctx, setOf(part.uploaded))
	return nil
}

func (d *domainRoutes) configError() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.configErr
}

// ConfigErrorMessage is what Needs attention says when the last load could not be
// applied (D3): the previous configuration keeps serving and the app routes are updated.
func ConfigErrorMessage(reason string) string {
	return "previous configuration kept; app routes updated. The proxy couldn't apply the latest domain settings: " + reason + ". Fix the cause, then use Try again."
}

// ApplyRoutesStaged is ApplyRoutes for a change that needs two loads, with the named
// domain left out of the first (test to production: the staging certificate is evicted
// by the first load, D3). Both loads happen under one hold of the route lock.
func (r *Routes) ApplyRoutesStaged(ctx context.Context, mutate func() error, hideName string) error {
	if r.dom == nil {
		return r.ApplyRoutes(ctx, mutate)
	}
	return r.applyStaged(ctx, mutate, hideName)
}

func (r *Routes) applyStaged(ctx context.Context, mutate func() error, hideName string) error {
	if err := r.acquire(ctx); err != nil {
		return &MutateError{Err: fmt.Errorf("waiting for the route lock: %w", err)}
	}
	defer r.release()
	defer func() {
		r.dom.hide = map[string]bool{}
		if p := recover(); p != nil {
			r.lastHash = ""
			r.setStale(true)
			panic(p)
		}
	}()
	if err := mutate(); err != nil {
		return &MutateError{Err: err}
	}
	if !r.state.Ready() {
		return ErrRoutesNotReady
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*ApplyBound)
	defer cancel()
	r.dom.hide[hideName] = true
	err := r.send(ctx, false)
	delete(r.dom.hide, hideName)
	if err == nil {
		err = r.send(ctx, false)
	}
	r.setStale(err != nil)
	return err
}
