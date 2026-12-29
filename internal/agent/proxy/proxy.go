// Package proxy embeds Caddy, owned by the agent runtime (ADR 0004). Only the
// http app and the reverse_proxy handler are linked in (not caddy/modules/standard),
// the admin API is disabled, and configuration is applied in-process with
// caddy.Load.
package proxy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// GracePeriod bounds how long Caddy waits for in-flight requests on shutdown
// and reload; it matches the control plane's shutdown grace.
const GracePeriod = 10 * time.Second

// Config describes the proxy: one HTTP listener, everything proxied to the
// control plane. Remote agents do not come through here: the hub serves
// /agent/connect on its own TLS listener, which a Caddy reload cannot touch.
type Config struct {
	// DataDir is the ServerDock data directory; Caddy storage lives in DataDir/caddy.
	DataDir string
	// Listen is the public listen address, for example ":80".
	Listen string
	// Upstream is where requests go: a host:port, or "unix//<absolute path>"
	// (UnixUpstream) for the server's control-plane socket.
	Upstream string
	// LogLevel is Caddy's log level: WARN when empty or not one of DEBUG, INFO,
	// WARN, ERROR. Only the secret-sentinel test sets it (through an environment
	// variable the server reads for no other purpose), to see what Caddy logs.
	LogLevel string
	// Panel, if set (server mode only), serves the panel over HTTPS and turns the
	// Listen address into a redirect-only HTTP server. The remote agent's proxy
	// never sets it, so its config stays byte-identical.
	Panel *Panel
	// Edge, if set, makes this the edge proxy of an enrolled remote server (plan 0031 D1):
	// :Listen answers ACME HTTP-01 and the redirect for the route list's app domains, and
	// Edge.HTTPSListen serves them. There is no panel, no control-plane upstream, no public
	// port route and no uploaded certificate; Panel, Apps and Upstream must stay empty.
	Edge *Edge
	// Apps are the exposed apps' routes, all in one Caddy server with one listen
	// entry per public port (server mode only: they need Panel). Only the set of
	// ports reaches the config; what each port answers is the Applier's table
	// (app.go). The remote agent never sets it, so its config and the panel
	// servers stay byte-identical.
	Apps []AppRoute
	// TLS is the domain part of the config (plan 0006 step 4): app domains, the
	// panel domain, the ACME settings and the uploaded names. Server mode only; it
	// needs Panel. The zero value adds nothing.
	TLS TLSPart
	// KeepIP is the break-glass switch (D14, --panel-keep-ip): it lives in the host
	// table only, never in the JSON, and Start stores it so it holds before the first
	// route apply.
	KeepIP bool
	// KeepAutomation makes the tls app keep its catch-all policy and the deny permission
	// when the part has no names. The Applier sets it once a part with names was
	// committed in this process: a name that leaves the config (the last one too) can
	// still have an issuance finishing after the load, and it must meet the catch-all
	// and not Caddy's default public policy (plan 0006 Revision 8, review fix 8). A
	// process that never had a name keeps the M2 shape byte for byte.
	KeepAutomation bool
	// Guest is a server beside another panel that holds ports 80 and 443 (plan 0056 D3):
	// whatever TLS says, no certificate is asked for and no domain is served on the panel's
	// port. A domain that comes through a tunnel needs neither and stays served.
	Guest bool
	// NoHTTP leaves Listen closed: no redirect and no certificate check.
	NoHTTP bool
}

// Edge is the edge-mode part of a Config.
type Edge struct {
	// HTTPSListen is the HTTPS listen address, for example ":443".
	HTTPSListen string
}

// httpsListen is the HTTPS listen address of the config, "" when it has none.
func (c Config) httpsListen() string {
	switch {
	case c.Edge != nil:
		return c.Edge.HTTPSListen
	case c.Panel != nil:
		return c.Panel.Listen
	}
	return ""
}

// MaxApps bounds Apps (the service cap of plan 0004).
const MaxApps = 100

// Panel is the HTTPS panel part of the config (ADR 0010).
type Panel struct {
	// Listen is the HTTPS listen address, for example ":443".
	Listen string
	// CertFile is DATA/pki/panel.pem, used as both certificate and key.
	CertFile string
	// Hosts are the --panel-host names. The :80 redirect answers only for an IP
	// literal, "localhost" and these names (the control plane's Host allowlist);
	// any other Host gets 421 instead of a redirect to an attacker-chosen name.
	Hosts []string
}

// SNI is the server name both the default (no SNI) and the fallback (unknown
// SNI) handshakes resolve to. The one panel leaf has it in its SANs, so it is
// served for every handshake on the panel port, IP literals included.
const SNI = "localhost"

// redirectPort is ":<port>" for a port other than 443, else "".
func (p Panel) redirectPort() string {
	_, port, _ := net.SplitHostPort(p.Listen)
	if port == "443" {
		return ""
	}
	return ":" + port
}

// UnixUpstream returns the Upstream value for a unix socket at the absolute path.
func UnixUpstream(path string) string { return "unix/" + path }

func (c Config) validate() error {
	if c.DataDir == "" {
		return fmt.Errorf("proxy: DataDir is required")
	}
	if _, port, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("proxy: Listen %q: %w", c.Listen, err)
	} else if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("proxy: Listen %q: bad port", c.Listen)
	}
	if c.Edge != nil {
		return c.validateEdge()
	}
	if c.Panel != nil {
		if _, port, err := net.SplitHostPort(c.Panel.Listen); err != nil {
			return fmt.Errorf("proxy: Panel.Listen %q: %w", c.Panel.Listen, err)
		} else if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("proxy: Panel.Listen %q: bad port", c.Panel.Listen)
		}
		if !strings.HasPrefix(c.Panel.CertFile, "/") {
			return fmt.Errorf("proxy: Panel.CertFile %q must be an absolute path", c.Panel.CertFile)
		}
		if c.Panel.Listen == c.Listen {
			return fmt.Errorf("proxy: the HTTP and HTTPS listen addresses are the same (%q)", c.Listen)
		}
	}
	if err := c.validateApps(); err != nil {
		return err
	}
	if err := c.validateTLS(); err != nil {
		return err
	}
	if sock, ok := strings.CutPrefix(c.Upstream, "unix/"); ok {
		if !strings.HasPrefix(sock, "/") {
			return fmt.Errorf("proxy: Upstream %q: a unix socket path must be absolute", c.Upstream)
		}
		return nil
	}
	if _, _, err := net.SplitHostPort(c.Upstream); err != nil {
		return fmt.Errorf("proxy: Upstream %q: %w", c.Upstream, err)
	}
	return nil
}

// validateEdge is validate for the edge mode: two distinct listen addresses and nothing of
// the server mode.
func (c Config) validateEdge() error {
	if _, port, err := net.SplitHostPort(c.Edge.HTTPSListen); err != nil {
		return fmt.Errorf("proxy: HTTPS listen %q: %w", c.Edge.HTTPSListen, err)
	} else if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("proxy: HTTPS listen %q: bad port", c.Edge.HTTPSListen)
	}
	switch {
	case c.Edge.HTTPSListen == c.Listen:
		return fmt.Errorf("proxy: the HTTP and HTTPS listen addresses are the same (%q)", c.Listen)
	case c.Panel != nil:
		return fmt.Errorf("proxy: the edge proxy has no panel")
	case len(c.Apps) > 0:
		return fmt.Errorf("proxy: the edge proxy takes no public-port routes")
	case c.Upstream != "":
		return fmt.Errorf("proxy: the edge proxy has no control-plane upstream")
	case c.TLS.PanelDomain != "":
		return fmt.Errorf("proxy: the edge proxy has no panel domain")
	}
	return c.validateTLS()
}

// validateTLS checks what BuildConfig itself needs of the domain part, structure
// only (no file is touched): it needs the panel and the ACME settings carry no
// placeholder. The CA root file check (the one load-time failure the step 1 spike
// found, V5) is precheck, which only a load that is actually attempted makes.
func (c Config) validateTLS() error {
	if c.TLS.Empty() && c.TLS.ACME == (ACME{}) {
		return nil
	}
	if c.Panel == nil && c.Edge == nil {
		return fmt.Errorf("proxy: domains need the panel (server mode) or the edge mode")
	}
	if err := ValidateACME(c.TLS.ACME); err != nil {
		return fmt.Errorf("proxy: %w", err)
	}
	if len(c.TLS.Domains) > MaxDomains {
		return fmt.Errorf("proxy: %d domains (at most %d)", len(c.TLS.Domains), MaxDomains)
	}
	return nil
}

func (c Config) validateApps() error {
	if len(c.Apps) == 0 {
		return nil
	}
	if c.Panel == nil {
		return fmt.Errorf("proxy: app routes need the panel (server mode)")
	}
	if len(c.Apps) > MaxApps {
		return fmt.Errorf("proxy: %d app routes (at most %d)", len(c.Apps), MaxApps)
	}
	own := map[int]bool{}
	for _, addr := range []string{c.Listen, c.Panel.Listen} {
		_, port, _ := net.SplitHostPort(addr)
		p, _ := strconv.Atoi(port)
		own[p] = true
	}
	seen := map[int]bool{}
	for _, a := range c.Apps {
		switch {
		case a.Port < 1024 || a.Port > 65535:
			return fmt.Errorf("proxy: app port %d is outside 1024..65535", a.Port)
		case own[a.Port]:
			return fmt.Errorf("proxy: app port %d is one of the panel's listen ports", a.Port)
		case seen[a.Port]:
			return fmt.Errorf("proxy: app port %d appears twice", a.Port)
		}
		seen[a.Port] = true
		if a.Site != nil {
			if a.Upstream != "" || a.Static != nil {
				return fmt.Errorf("proxy: app port %d: a site has no upstream and no page", a.Port)
			}
			continue
		}
		if (a.Upstream == "") == (a.Static == nil) {
			return fmt.Errorf("proxy: app port %d needs exactly one of an upstream and a static page", a.Port)
		}
		if a.Static != nil {
			s := a.Static
			if s.Status < 400 || s.Status > 599 || s.RetryAfter < 0 || s.RetryAfter > 3600 || len(s.Body) > 1024 || strings.Contains(s.Body, "{") {
				return fmt.Errorf("proxy: app port %d: bad static page", a.Port)
			}
			continue
		}
		host, port, err := net.SplitHostPort(a.Upstream)
		if err != nil {
			return fmt.Errorf("proxy: app port %d: upstream: %w", a.Port, err)
		}
		ip, err := netip.ParseAddr(host)
		if p, perr := strconv.Atoi(port); err != nil || !ip.Is4() || ip.String() != host || perr != nil || p < 1 || p > 65535 || strconv.Itoa(p) != port {
			return fmt.Errorf("proxy: app port %d: the upstream must be an IPv4 address and a port", a.Port)
		}
	}
	return nil
}

// appServer is the one Caddy server of every app route (plan 0004 step 6b):
// plain HTTP on every public port (one listen entry each), HTTP/1.1 only (no
// h2c, no HTTP/3, so no UDP), the panel's public limits. Its route is the
// serverdock_app handler (static pages, and the sd_upstream variable for an
// upstream) followed by the ONE reverse_proxy of all apps, which dials
// {http.vars.sd_upstream}. Nothing else is configured on that reverse_proxy: no
// passive health checks, no max_requests, no retries (lb_try_duration), no
// dynamic_upstreams. The single upstream host entry is shared by every app, so
// a failing app must never be able to mark it down or fill it for the others
// (reverseproxy/hosts.go:93-103: health only counts failures when a health
// policy exists, line 95; hosts.go:106-107: Full only with max_requests;
// reverseproxy.go:1440-1442: tryAgain is false with no try duration and no
// retries). Never follow HTTP_PROXY/HTTPS_PROXY from the environment: an app
// route dials its container directly.
func appServer(apps []AppRoute, limits func(m) m) m {
	listen := make([]string, len(apps))
	for i, a := range apps {
		listen[i] = ":" + strconv.Itoa(a.Port)
	}
	proxy := reverseProxy(upstreamDial, m{"transport": m{"protocol": "http", "network_proxy": m{"from": "none"}}})
	return limits(m{
		"listen":    listen,
		"routes":    []m{{"handle": []m{{"handler": appHandlerName}, proxy}}},
		"protocols": []string{"h1"},
	})
}

type m = map[string]any

func reverseProxy(upstream string, extra m) m {
	h := m{"handler": "reverse_proxy", "upstreams": []m{{"dial": upstream}}}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// BuildConfig returns the Caddy JSON config for c.
func BuildConfig(c Config) ([]byte, error) {
	if c.Guest {
		// The one place of the rule: nothing below sees a name to get a certificate for.
		c.TLS, c.KeepAutomation = TLSPart{Tunnel: c.TLS.Tunnel}, false
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	if err := checkCARoot(c.TLS.ACME.CARootFile); err != nil {
		return nil, err
	}
	limits := func(server m) m {
		// Public-facing limits: slow headers, idle keep-alives and header size.
		server["automatic_https"] = m{"disable": true}
		server["read_header_timeout"] = "10s"
		server["idle_timeout"] = "2m"
		server["max_header_bytes"] = 64 << 10
		return server
	}
	httpApp := m{"grace_period": GracePeriod.String()}
	logDefault := m{"level": logLevel(c.LogLevel)}
	if c.Panel != nil {
		// Server mode only: never log the CSRF header (see redact.go).
		registerRedactEncoder()
		logDefault["encoder"] = m{"format": redactEncoderName}
	}
	cfg := m{
		// Admin API off; persist=false so caddy.Load never writes autosave.json
		// outside DataDir.
		"admin":   m{"disabled": true, "config": m{"persist": false}},
		"storage": m{"module": "file_system", "root": filepath.Join(c.DataDir, "caddy")},
		"logging": m{"logs": m{"default": logDefault}},
		"apps":    m{"http": httpApp},
	}
	if c.Edge != nil {
		c.edgeServers(httpApp, limits)
		cfg["apps"].(m)["tls"] = c.tlsApp()
		if c.TLS.ACME.Issuer == IssuerInternal {
			cfg["apps"].(m)["pki"] = m{"certificate_authorities": m{"local": m{"install_trust": false}}}
		}
	} else if c.Panel == nil {
		httpApp["servers"] = m{"main": limits(m{
			"listen": []string{c.Listen},
			"routes": []m{{"handle": []m{reverseProxy(c.Upstream, nil)}}},
		})}
	} else {
		// :80 is answered by serverdock_http (probe, redirects, 421): nothing on it
		// reaches the control plane. The port in Location is the one of
		// --https-listen as seen inside this process.
		registerDomainModules()
		httpH := m{"handler": httpHandlerName}
		if p := c.Panel.redirectPort(); p != "" {
			httpH["https_port"] = p
		}
		if len(c.Panel.Hosts) > 0 {
			httpH["hosts"] = c.Panel.Hosts
		}
		httpApp["servers"] = m{
			"panel": limits(m{
				"listen": []string{c.Panel.Listen},
				"routes": c.panelRoutes(),
				// HTTP/1.1 and HTTP/2 only: no HTTP/3, so Caddy opens no UDP listener
				// and sends no Alt-Svc header (nothing for a browser to switch to).
				"protocols":               []string{"h1", "h2"},
				"tls_connection_policies": c.connectionPolicies(),
			}),
		}
		servers := httpApp["servers"].(m)
		if !c.NoHTTP {
			servers["main"] = limits(m{
				"listen": []string{c.Listen},
				"routes": []m{{"handle": []m{httpH}}},
			})
		}
		apps := append([]AppRoute(nil), c.Apps...)
		sort.Slice(apps, func(i, j int) bool { return apps[i].Port < apps[j].Port })
		if len(apps) > 0 {
			registerAppHandler()
			servers["apps"] = appServer(apps, limits)
		}
		cfg["apps"].(m)["tls"] = c.tlsApp()
		if c.TLS.ACME.Issuer == IssuerInternal {
			// E3 (b): the pki app exists only for the hidden internal issuer, and it
			// never installs its root into the host's trust store (that would run sudo).
			cfg["apps"].(m)["pki"] = m{"certificate_authorities": m{"local": m{"install_trust": false}}}
		}
	}
	if s := c.tunnelServer(limits); s != nil {
		httpApp["servers"].(m)["tunnel"] = s
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	// E2: no generated string may hold a brace except the generator's own placeholders.
	if err := checkBraces(b); err != nil {
		return nil, err
	}
	return b, nil
}

// edgeServers is the two servers of the edge mode (plan 0031 D1). :80 is answered by
// serverdock_http in its edge form (ACME HTTP-01 is answered by Caddy before the handler;
// no probe path, no panel hosts). :443 sends every request to the host table (the
// serverdock_app handler in host mode) and one reverse_proxy. There is no fallback or
// default SNI and no panel leaf: a handshake for a name with no certificate fails. Its
// uploaded names are those of certificates made on this server (plan 0046 D).
func (c Config) edgeServers(httpApp m, limits func(m) m) {
	registerDomainModules()
	registerAppHandler()
	httpH := m{"handler": httpHandlerName, "edge": true}
	if p := (Panel{Listen: c.Edge.HTTPSListen}).redirectPort(); p != "" {
		httpH["https_port"] = p
	}
	app := reverseProxy(upstreamDial, m{"transport": m{"protocol": "http", "network_proxy": m{"from": "none"}}})
	httpApp["servers"] = m{
		"main": limits(m{
			"listen": []string{c.Listen},
			"routes": []m{{"handle": []m{httpH}}},
		}),
		"https": limits(m{
			"listen":                  []string{c.Edge.HTTPSListen},
			"routes":                  []m{{"handle": []m{{"handler": appHandlerName, "mode": modeHost}, app}}},
			"protocols":               []string{"h1", "h2"},
			"tls_connection_policies": c.connectionPolicies(),
		}),
	}
}

// loadAttempts counts calls of Load. It exists only so tests can count load
// attempts independently of Caddy's log writer (which is pooled per process and
// so unreliable to count from); one atomic add per load, nothing else.
var loadAttempts atomic.Int64

// LoadAttempts is the number of times Load was called in this process (test use).
func LoadAttempts() int64 { return loadAttempts.Load() }

// notLoadedError marks a refusal before Caddy was called: the running config and
// certmagic's state are untouched, so no restore load is due (plan 0006 Revision 7,
// review fixes).
type notLoadedError struct{ err error }

func (e *notLoadedError) Error() string { return e.err.Error() }
func (e *notLoadedError) Unwrap() error { return e.err }

// Load builds and applies the config in-process. It can be called again with
// a changed Config to reload live.
func Load(c Config) error {
	loadAttempts.Add(1)
	b, err := BuildConfig(c)
	if err == nil {
		err = c.prepareTunnel()
	}
	if err != nil {
		return &notLoadedError{err}
	}
	return caddy.Load(b, true)
}

// Stop shuts the embedded Caddy down.
func Stop() error { return caddy.Stop() }

func logLevel(l string) string {
	switch l {
	case "DEBUG", "INFO", "WARN", "ERROR":
		return l
	}
	return "WARN"
}

// noCacheTag is a certificate tag no certificate in the cache has.
const noCacheTag = "serverdock-uploaded"

// panelNames are the names the panel answers to: the --panel-host names and its domain.
func (c Config) panelNames() []string {
	var out []string
	if c.Panel != nil {
		for k := range panelSet(c.Panel.Hosts) {
			out = append(out, k)
		}
	}
	if c.TLS.PanelDomain != "" && !slices.Contains(out, c.TLS.PanelDomain) {
		out = append(out, c.TLS.PanelDomain)
	}
	sort.Strings(out)
	return out
}

// connectionPolicies is the HTTPS server's TLS connection policies. With uploaded names
// the first policy matches exactly those names and selects only certificates tagged
// noCacheTag: none is, so certmagic finds nothing in its cache for them and asks the
// manager (D12), which serves the upload, or the panel leaf for a listed name with
// none. Without it the cache would be consulted first and a managed certificate left
// in it (a straggler of an issuance that finished after the load that moved the name
// to an upload, which no Cleanup evicts: nothing in Caddy's API reaches the cache)
// would shadow the upload until it expires. Plan 0006 Revision 7 review fixes.
func (c Config) connectionPolicies() []m {
	base := func() m {
		if c.Panel == nil { // the edge proxy has no panel leaf to fall back on
			return m{"protocol_min": "tls1.2"}
		}
		return m{
			"protocol_min": "tls1.2",
			"default_sni":  SNI, // handshakes without SNI (IP literals)
			"fallback_sni": SNI, // SNI that matches no loaded certificate
		}
	}
	var skip map[string]bool
	if c.Panel != nil {
		skip = panelSet(c.Panel.Hosts)
	}
	var exact, wild []string
	for _, u := range c.TLS.UploadedNames(skip) {
		if domains.IsWildcard(u) {
			wild = append(wild, u)
		} else {
			exact = append(exact, u)
		}
	}
	policies := []m{}
	uploads := func(names []string) {
		p := base()
		p["match"] = m{"sni": names}
		p["certificate_selection"] = m{"any_tag": []string{noCacheTag}}
		policies = append(policies, p)
	}
	if len(exact) > 0 {
		uploads(exact)
	}
	if len(wild) > 0 {
		// The SNI matcher takes wildcards: every other exact name is matched first, so it keeps
		// its own certificate (plan 0041).
		var others []string
		for _, d := range c.TLS.Domains {
			if !d.Block && !domains.IsWildcard(d.Host) && !slices.Contains(exact, d.Host) {
				others = append(others, d.Host)
			}
		}
		// The panel's names are never an uploaded wildcard's either: an app's upload must not
		// take over (or, expired, lock) the panel.
		others = append(others, c.panelNames()...)
		if len(others) > 0 {
			sort.Strings(others)
			others = slices.Compact(others)
			p := base()
			p["match"] = m{"sni": others}
			policies = append(policies, p)
		}
		uploads(wild)
	}
	return append(policies, base())
}
