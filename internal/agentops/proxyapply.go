package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// RouteApplier is what proxy_apply drives: *proxy.Applier. Apply returns the
// ports that could not be bound; an error means the routes were not (all)
// applied and Caddy still serves what it served before.
type RouteApplier interface {
	Apply(ctx context.Context, routes []proxyspec.AppRoute, retryFailed bool) (failedPorts []int, err error)
}

// DesiredApplier is the full interface of *proxy.Applier: the routes and the domain
// part (plan 0006). proxy_apply always uses it when the applier has it, so an apply
// without domains clears them; an applier without it can only take routes.
type DesiredApplier interface {
	ApplyDesired(ctx context.Context, d proxyspec.Desired, retryFailed bool) (proxyspec.Result, error)
}

// domainPart validates and converts the domain fields of a proxy_apply request.
// Braces are refused in every string that could reach Caddy (E2, D13), and every host
// must pass proxyspec.ValidName (which includes SubjectQualifiesForPublicCert).
func (h *handlers) domainPart(a ApplyArgs) (proxyspec.TLSPart, bool, error) {
	var p proxyspec.TLSPart
	keepIP := false
	if len(a.Pools) > MaxRoutes+MaxDomains {
		return p, false, opErr(agent.CodeInvalid, "too many pools")
	}
	if len(a.Domains) > MaxDomains {
		return p, false, opErr(agent.CodeInvalid, "at most %d domains", MaxDomains)
	}
	for _, d := range a.Domains {
		if err := proxyspec.ValidDomainName(d.Host); err != nil {
			return p, false, opErr(agent.CodeInvalid, "domain: %v", err)
		}
		if err := h.checkSite(d.Site); err != nil {
			return p, false, err
		}
		if (d.Upstream != "") && d.Page != "" {
			return p, false, opErr(agent.CodeInvalid, "domain %s needs at most one of an upstream and a page", d.Host)
		}
		rules, err := rulesAt(a.Rules, d.Rules)
		if err != nil {
			return p, false, err
		}
		if err := h.checkNewFields(d); err != nil {
			return p, false, err
		}
		dom, ok := DomainFromSpec(d, rules)
		if ok {
			dom.Pool, err = poolAt(a.Pools, d.Pool)
			if err != nil {
				return p, false, err
			}
		}
		if !ok {
			return p, false, opErr(agent.CodeInvalid, "domain %s: unknown page", d.Host)
		}
		p.Domains = append(p.Domains, dom)
	}
	if a.Panel != nil {
		if a.Panel.Domain != "" {
			if err := proxyspec.ValidName(a.Panel.Domain); err != nil {
				return p, false, opErr(agent.CodeInvalid, "panel domain: %v", err)
			}
		}
		p.PanelDomain, keepIP = a.Panel.Domain, a.Panel.KeepIP
		p.PanelPaused = a.Panel.Paused && a.Panel.Domain != ""
		if a.Panel.FailedAt != "" {
			t, err := time.Parse(time.RFC3339Nano, a.Panel.FailedAt)
			if err != nil {
				return p, false, opErr(agent.CodeInvalid, "panel failed_at is not a time")
			}
			p.PanelFailedAt = t
		}
	}
	if a.ACME != nil {
		p.ACME = proxyspec.ACME{Directory: a.ACME.Directory, Email: a.ACME.Email, CARootFile: a.ACME.CARootFile, Issuer: a.ACME.Issuer}
	}
	for _, u := range a.Uploaded {
		if strings.ContainsAny(u, "{}") {
			return p, false, opErr(agent.CodeInvalid, "an uploaded name holds a brace")
		}
	}
	p.Uploaded = a.Uploaded
	if a.Tunnel && h.Tunnel == nil {
		return p, false, opErr(agent.CodeInvalid, "this server cannot run a tunnel")
	}
	p.Tunnel = a.Tunnel
	if err := p.Validate(); err != nil {
		return p, false, opErr(agent.CodeInvalid, "%v", err)
	}
	return p, keepIP, nil
}

// checkNewFields refuses a value of plan 0041's fields that this agent cannot serve: a name
// meant for the tunnel must never be served openly instead. On an enrolled server DNS-01
// needs the hub's answers, so it needs the queue that asks for them.
func (h *handlers) checkNewFields(d DomainSpec) error {
	if err := h.checkGuard(d.Guard, d.Closed); err != nil {
		return err
	}
	switch d.Challenge {
	case "":
	case proxyspec.ChallengeDNS:
		if _, ok := h.Proxy.(DNS01Source); h.Remote && !ok {
			return opErr(agent.CodeInvalid, "domain %s: this server cannot answer a DNS check", d.Host)
		}
	default:
		return opErr(agent.CodeInvalid, "domain %s: unknown certificate check", d.Host)
	}
	switch d.Via {
	case "":
	case proxyspec.ViaTunnel, proxyspec.ViaMoving:
		if h.Tunnel == nil {
			return opErr(agent.CodeInvalid, "domain %s: this server cannot run a tunnel", d.Host)
		}
	default:
		return opErr(agent.CodeInvalid, "domain %s: unknown way in", d.Host)
	}
	return nil
}

// appRoutes validates a proxy_apply request and converts it. The agent does not
// trust the list. The public ports are checked again here (1024..65535, never
// 80, 443 or ServerDock's own), duplicates are refused, and an upstream must be
// an IPv4 literal and a port. That an upstream is a host address of our app
// network's static range (never loopback, the gateway, the network or broadcast
// address, the dynamic range, or another network) is checked by proxyApply
// against the recorded app subnet, when any route has an upstream.
func (h *handlers) appRoutes(a ApplyArgs) ([]proxyspec.AppRoute, error) {
	if len(a.Routes) > MaxRoutes {
		return nil, opErr(agent.CodeInvalid, "at most %d routes", MaxRoutes)
	}
	out := make([]proxyspec.AppRoute, 0, len(a.Routes))
	seen := map[int]bool{}
	for _, r := range a.Routes {
		if err := policy.ValidatePublicPort(r.Port, h.ReservedPorts...); err != nil {
			return nil, opErr(agent.CodeInvalid, "route port %d: %v", r.Port, err)
		}
		if seen[r.Port] {
			return nil, opErr(agent.CodeInvalid, "route port %d appears twice", r.Port)
		}
		seen[r.Port] = true
		if err := h.checkGuard(r.Guard, r.Closed); err != nil {
			return nil, err
		}
		rules, err := rulesAt(a.Rules, r.Rules)
		if err != nil {
			return nil, err
		}
		if r.Site != nil {
			if err := h.checkSite(r.Site); err != nil {
				return nil, err
			}
			if r.Site.Page != 0 {
				return nil, opErr(agent.CodeInvalid, "route port %d: a status page has a domain, not a port", r.Port)
			}
			if r.Upstream != "" || r.Page != "" {
				return nil, opErr(agent.CodeInvalid, "route port %d: a site has no upstream and no page", r.Port)
			}
			out = append(out, proxyspec.AppRoute{Port: r.Port, Site: r.Site, Rules: rules, Guard: r.Guard, Closed: r.Closed})
			continue
		}
		if (r.Upstream == "") == (r.Page == "") {
			return nil, opErr(agent.CodeInvalid, "route port %d needs exactly one of an upstream and a page", r.Port)
		}
		switch r.Page {
		case "":
			host, port, err := net.SplitHostPort(r.Upstream)
			ip, ipErr := netip.ParseAddr(host)
			p, pErr := strconv.Atoi(port)
			if err != nil || ipErr != nil || pErr != nil || !ip.Is4() || ip.String() != host || p < 1 || p > 65535 || strconv.Itoa(p) != port {
				return nil, opErr(agent.CodeInvalid, "route port %d: the upstream must be an IPv4 address and a port", r.Port)
			}
			out = append(out, proxyspec.AppRoute{Port: r.Port, Upstream: r.Upstream, Rules: rules})
		case PageNotRunning:
			out = append(out, proxyspec.AppRoute{Port: r.Port, Static: proxyspec.NotRunning(), Rules: rules})
		case PageMaintenance:
			out = append(out, proxyspec.AppRoute{Port: r.Port, Static: proxyspec.Maintenance(), Rules: rules})
		default:
			return nil, opErr(agent.CodeInvalid, "route port %d: unknown page", r.Port)
		}
		out[len(out)-1].Guard, out[len(out)-1].Closed = r.Guard, r.Closed
		pool, err := poolAt(a.Pools, r.Pool)
		if err != nil {
			return nil, err
		}
		if err := proxyspec.CheckPool(r.Upstream, pool); err != nil {
			return nil, opErr(agent.CodeInvalid, "route port %d: %v", r.Port, err)
		}
		out[len(out)-1].Pool = pool
	}
	return out, nil
}

// poolAt is the pool a route or a domain names; a place that does not exist is refused.
func poolAt(pools [][]string, i *int) ([]string, error) {
	switch {
	case i == nil:
		return nil, nil
	case *i < 0 || *i >= len(pools):
		return nil, opErr(agent.CodeInvalid, "a route names a pool that is not in the request")
	}
	return pools[*i], nil
}

// checkRules validates the shared rules once. No refusal carries a hash.
func checkRules(rules []proxyspec.SiteRules) error {
	if len(rules) > MaxRoutes+MaxDomains {
		return opErr(agent.CodeInvalid, "too many site rules")
	}
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			return opErr(agent.CodeInvalid, "site rules: %v", err)
		}
	}
	return nil
}

// withoutCert takes the uploaded names this agent holds no certificate for out of a: each
// becomes a block row, so that it is neither served nor sent to a certificate authority.
func (h *handlers) withoutCert(a *ApplyArgs) []string {
	var gone []string
	a.Uploaded = slices.DeleteFunc(slices.Clone(a.Uploaded), func(host string) bool {
		if h.SiteCerts.Has(host) {
			return false
		}
		gone = append(gone, host)
		return true
	})
	if len(gone) > 0 {
		a.Domains = slices.Clone(a.Domains)
		for i, d := range a.Domains {
			if slices.Contains(gone, d.Host) {
				a.Domains[i] = DomainSpec{Host: d.Host, Block: true}
			}
		}
		h.Log.Warn("names are left out: this server holds no certificate for them", "names", len(gone))
	}
	return gone
}

// rulesAt is the rules a route or a domain names; a place that does not exist is refused, so
// a protected site can never be served without its login.
func rulesAt(rules []proxyspec.SiteRules, i int) (*proxyspec.SiteRules, error) {
	switch {
	case i == 0:
		return nil, nil
	case i < 0 || i > len(rules):
		return nil, opErr(agent.CodeInvalid, "a route names site rules that are not in the request")
	}
	return &rules[i-1], nil
}

func (h *handlers) proxyApply(ctx context.Context, raw json.RawMessage, _ *agent.Out) (reply any, refusal error) {
	var a ApplyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	// Deferred before applyMu is taken, so it runs after it is free again.
	defer func() {
		if res, ok := reply.(ApplyResult); refusal != nil || ok && res.ConfigError != "" {
			h.blockRefused(ctx, a)
		}
	}()
	var noCert []string
	if h.Remote {
		// Plan 0046 D: a name this agent holds its own certificate for may be listed. One it
		// holds none for is left out of this list and reported: one lost file must not stop
		// every change of the server's routes. A server with no SiteCerts takes no name.
		rest := a
		if h.SiteCerts != nil {
			noCert = h.withoutCert(&a)
			rest.Uploaded = nil
		}
		if err := checkRemoteApply(rest, h.acmeExtra); err != nil {
			return nil, err
		}
	}
	if err := checkRules(a.Rules); err != nil {
		return nil, err
	}
	routes, err := h.appRoutes(a)
	if err != nil {
		return nil, err
	}
	tlsPart, keepIP, err := h.domainPart(a)
	if err != nil {
		return nil, err
	}
	if h.Proxy == nil {
		return nil, opErr(agent.CodeConflict, "the proxy is not running on this server")
	}
	// Only a list with an upstream needs the app subnet (a list of static pages
	// works before it is recorded). The check is against the recorded
	// meta.app_subnet and the gateway and dynamic range derived from it
	// (policy.StaticAddr), with no Docker call: a switch, a revert or the
	// maintenance path works while Docker is hung or restarting (plan 0004
	// step 6b). This drops the network inspect, and with it the app network's
	// instance-label and drift check that ourNetwork gave every proxy_apply;
	// network_ensure and the deploy-time checks (create, health) still cover a
	// missing, foreign or drifted network. AppSubnet is read on each call (it is
	// recorded lazily, after the agent starts); nothing is cached.
	subnet := ""
	var own map[netip.Addr]bool
	checkUpstream := func(upstream, what string) error {
		if upstream == "" {
			return nil
		}
		if subnet == "" {
			s, err := h.recordedSubnet(ctx)
			if err != nil {
				return err
			}
			subnet = s
		}
		host, _, _ := net.SplitHostPort(upstream) // shape checked by appRoutes and TLSPart.Validate
		if err := policy.StaticAddr(subnet, "", "", netip.MustParseAddr(host)); err != nil {
			return opErr(agent.CodePolicy, "%s: the upstream is not a host address of the app network's static range", what)
		}
		if h.Remote && !isStartup(ctx) {
			// A remote agent proxies only to its own running containers (its own list,
			// read once per apply), never to an address the hub merely says is one.
			if own == nil {
				var err error
				if own, err = h.ownRunningAddrs(ctx, agent.OpProxyApply); err != nil {
					return err
				}
			}
			if err := checkOwnTarget(own, netip.MustParseAddr(host), what); err != nil {
				return &stoppedError{err}
			}
			return nil
		}
		return nil
	}
	// A pool never blocks a server: its members that are not running are left out (on a
	// remote server, where that is asked), while one outside the static range is refused like
	// any upstream. The upstream is one of them.
	leftOut := 0
	pooled := func(upstream *string, pool *[]string, static **proxyspec.Static, what string) error {
		if len(*pool) == 0 {
			return checkUpstream(*upstream, what)
		}
		live := make([]string, 0, len(*pool))
		for _, u := range *pool {
			err := checkUpstream(u, what)
			if err == nil {
				live = append(live, u)
				continue
			}
			if !notRunning(err) {
				return err
			}
		}
		leftOut += len(*pool) - len(live)
		err := checkUpstream(*upstream, what)
		if err != nil && !notRunning(err) {
			return err
		}
		switch {
		case len(live) == 0 && err != nil:
			*upstream, *pool, *static = "", nil, proxyspec.NotRunning()
		case err != nil:
			*upstream = live[0]
		}
		if len(live) < 2 {
			*pool = nil
		} else {
			*pool = live
		}
		return nil
	}
	for i := range routes {
		if err := pooled(&routes[i].Upstream, &routes[i].Pool, &routes[i].Static, "route port "+strconv.Itoa(routes[i].Port)); err != nil {
			return nil, err
		}
	}
	for i := range tlsPart.Domains {
		d := &tlsPart.Domains[i]
		if err := pooled(&d.Upstream, &d.Pool, &d.Static, "domain "+d.Host); err != nil {
			return nil, err
		}
	}
	// One apply at a time reaches the proxy and the saved file, so what is saved is what the last
	// apply to land left running (two applies cannot save in the opposite order of their loads).
	h.applyMu.Lock()
	defer h.applyMu.Unlock()
	var failed []int
	var res proxyspec.Result
	if da, ok := h.Proxy.(DesiredApplier); ok {
		res, err = da.ApplyDesired(ctx, proxyspec.Desired{Routes: routes, TLS: tlsPart, KeepIP: keepIP, PanelFailedAt: tlsPart.PanelFailedAt}, a.RetryFailed)
		failed = res.Failed
	} else if len(a.Rules) > 0 || len(a.Domains) > 0 || a.Panel != nil || a.ACME != nil || len(a.Uploaded) > 0 {
		return nil, opErr(agent.CodeConflict, "the proxy on this server takes no domains")
	} else {
		failed, err = h.Proxy.Apply(ctx, routes, a.RetryFailed)
	}
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		h.markStale(ctx, a, &ApplyResult{}) // it may have landed: an older file must not open an app
		return nil, opErr(agent.CodeTimeout, "timed out")
	case errors.Is(err, context.Canceled):
		h.markStale(ctx, a, &ApplyResult{})
		return nil, opErr(agent.CodeCancelled, "cancelled")
	case errors.Is(err, proxyspec.ErrNotStarted):
		return nil, opErr(agent.CodeConflict, "the proxy is not running on this server")
	case errors.Is(err, proxyspec.ErrBadDesired):
		h.Log.Warn("proxy apply refused the domain settings", "err", err)
		return nil, opErr(agent.CodeInvalid, "the domain settings were refused")
	default:
		// Caddy's message can name paths and sockets: keep it in the agent's log.
		h.Log.Warn("proxy apply failed", "err", err)
		if res.ConfigError != "" {
			// Every load failed, but the tables landed (the applier swapped them for what
			// the running config serves) and the key is remembered: say so as a result with
			// its fixed sentence, not as a plain failure (plan 0006, Revision 8).
			failed = res.Failed
			if failed == nil {
				failed = []int{}
			}
			sort.Ints(failed)
			out := ApplyResult{Applied: true, FailedPorts: failed, ConfigError: res.ConfigError, Loads: res.Loads, LeftOut: leftOut, NoCert: noCert}
			h.markStale(ctx, a, &out)
			return out, nil
		}
		return nil, opErr(agent.CodeConflict, "the proxy could not apply the routes; the previous routes keep running")
	}
	sort.Ints(failed)
	if failed == nil {
		failed = []int{}
	}
	out := ApplyResult{Applied: true, FailedPorts: failed, ConfigError: res.ConfigError, Loads: res.Loads, LeftOut: leftOut, NoCert: noCert}
	if h.ProxyStore != nil && !isStartup(ctx) {
		if res.ConfigError == "" {
			// The result is the truth: what runs now is what is saved. A failed write does not
			// fail the apply; the result says so.
			saved, why := h.ProxyStore.Save(a)
			out.Saved, out.SaveReason = &saved, why
			if !saved {
				h.Log.Warn("the proxy state was not saved", "reason", why)
			}
		} else {
			h.markStale(ctx, a, &out)
		}
	}
	return out, nil
}

// stoppedError marks the one refusal of an upstream that a pool only leaves out.
type stoppedError struct{ error }

func (e *stoppedError) Unwrap() error { return e.error }

func notRunning(err error) bool {
	var s *stoppedError
	return errors.As(err, &s)
}

// markStale is for an apply whose tables landed but whose configuration did not load: what runs
// is not what the file holds and the file is not rewritten with a state that did not load, so
// the result says the saved routes are not current.
func (h *handlers) markStale(ctx context.Context, a ApplyArgs, out *ApplyResult) {
	if h.ProxyStore == nil || isStartup(ctx) {
		return
	}
	saved, why := h.ProxyStore.MarkStale(a)
	out.Saved, out.SaveReason = &saved, why
	h.Log.Warn("the proxy state was not saved", "reason", why)
}

// recordedSubnet is the recorded app subnet, or CodeNotFound while none is
// recorded (or no getter is wired), so any upstream route is refused.
func (h *handlers) recordedSubnet(ctx context.Context) (string, error) {
	if h.AppSubnet == nil {
		return "", opErr(agent.CodeNotFound, "the app network has no recorded subnet yet")
	}
	s, err := h.AppSubnet(ctx)
	if err != nil {
		h.Log.Warn("reading the recorded app subnet failed", "err", err)
		return "", opErr(agent.CodeConflict, "the recorded app subnet could not be read")
	}
	if s == "" {
		return "", opErr(agent.CodeNotFound, "the app network has no recorded subnet yet")
	}
	return s, nil
}

// acmeDirectories is the allowlist of ACME directories a remote server may use (plan 0031
// security follow-ups C3 and the step-5 review): the Let's Encrypt production and staging
// directories, by exact host and path. ZeroSSL is not on it: it needs External Account Binding,
// which a remote server cannot be given. The hub names the directory but this agent decides, so
// a compromised hub cannot point the agent's ACME client at an address inside the server's own
// network.
var acmeDirectories = map[string]string{
	"acme-v02.api.letsencrypt.org":         "/directory",
	"acme-staging-v02.api.letsencrypt.org": "/directory",
}

// checkACMEDirectory accepts an https URL with no user, port, query or fragment whose host is on
// the allowlist and whose path is exactly that host's directory path. extra is the test hook's one
// additional directory (plan 0036 D2): "" in every shipped build, otherwise accepted as that exact URL.
func checkACMEDirectory(dir, extra string) error {
	if extra != "" && dir == extra {
		return nil
	}
	u, err := url.Parse(dir)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.Opaque != "" || u.RawPath != "" || acmeDirectories[u.Hostname()] == "" || u.Path != acmeDirectories[u.Hostname()] {
		return opErr(agent.CodePolicy, "a remote server accepts only the ACME directories of Let's Encrypt (production and staging)")
	}
	return nil
}

// checkRemoteApply is the remote-only rule set of proxy_apply (plan 0031 D2): a remote
// proxy serves app domains only. No public-port routes, no panel, no uploaded certificates,
// and an ACME setting that names only a directory on the allowlist and an e-mail: no CA root
// file and no other issuer.
func checkRemoteApply(a ApplyArgs, extraACME string) error {
	switch {
	case len(a.Routes) > 0:
		return opErr(agent.CodePolicy, "a remote server takes no public-port routes")
	case a.Panel != nil:
		return opErr(agent.CodePolicy, "a remote server serves no panel domain")
	case len(a.Uploaded) > 0:
		return opErr(agent.CodePolicy, "a remote server takes no uploaded certificates")
	}
	if a.ACME != nil {
		if a.ACME.CARootFile != "" || a.ACME.Issuer != "" {
			return opErr(agent.CodePolicy, "a remote server takes only an ACME directory and an e-mail")
		}
		if a.ACME.Directory != "" {
			return checkACMEDirectory(a.ACME.Directory, extraACME)
		}
	}
	return nil
}
