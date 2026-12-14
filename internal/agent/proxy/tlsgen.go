package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
)

// ownPlaceholders are the only placeholders the generator writes (E2). Caddy
// expands {file.*} and {env.*} in many string fields, so no other brace may reach
// the JSON.
var ownPlaceholders = []string{upstreamDial}

// stagingDirectory is Let's Encrypt's staging CA, used for test certificates when
// the production directory is the default.
const stagingDirectory = "https://acme-staging-v02.api.letsencrypt.org/directory"

// errCARoot is the refusal of an unreadable CA root file; its text is the fixed
// sentence the control plane shows.
var errCARoot = errors.New("proxy: the CA root file could not be read")

// checkCARoot refuses a missing or unreadable CA root file before anything is
// generated (V5: the only input that makes a Caddy load fail). "" is fine.
func checkCARoot(path string) error {
	if path == "" {
		return nil
	}
	// Stat before open: opening a FIFO would block (the applier holds its lock here).
	st, err := os.Stat(path)
	if err != nil {
		return errCARoot
	}
	if !st.Mode().IsRegular() {
		return errCARoot
	}
	f, err := os.Open(path)
	if err != nil {
		return errCARoot
	}
	_ = f.Close()
	return nil
}

// acmeIssuer is the one ACME issuer of a policy. test selects the staging
// directory (or the same custom directory).
func (c Config) acmeIssuer(test bool) m {
	a := c.TLS.ACME
	if a.Issuer == IssuerInternal {
		return m{"module": "internal"}
	}
	iss := m{"module": "acme"}
	dir := a.Directory
	if test && dir == "" {
		dir = stagingDirectory
	}
	if dir != "" {
		iss["ca"] = dir
	}
	if a.Email != "" {
		iss["email"] = a.Email
	}
	if a.CARootFile != "" {
		iss["trusted_roots_pem_files"] = []string{a.CARootFile}
	}
	// Challenges land on the listen ports (D5).
	ch := m{}
	if p := portOf(c.Listen); p != 0 {
		ch["http"] = m{"alternate_port": p}
	}
	if p := portOf(c.httpsListen()); p != 0 {
		ch["tls-alpn"] = m{"alternate_port": p}
	}
	iss["challenges"] = ch
	return iss
}

func portOf(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n := 0
	for _, ch := range p {
		n = n*10 + int(ch-'0')
	}
	return n
}

// tlsApp is the tls app: the panel leaf from a file, the listed names, their
// policies and the global deny permission.
func (c Config) tlsApp() m {
	certs := m{}
	if c.Panel != nil {
		certs["load_files"] = []m{{"certificate": c.Panel.CertFile, "key": c.Panel.CertFile, "format": "pem"}}
	}
	app := m{
		"certificates":          certs,
		"disable_ocsp_stapling": true, // invariant (g): an upload's AIA URL would be an SSRF
		// Managed certificates exist only for the names an admin listed (plan 0006 D1),
		// and since M4a that is real work: certmagic's storage clean-up pass would delete
		// the stored certificate and key of a name that is removed or that a pause leaves
		// out. They are kept on purpose, so a re-added or resumed name reuses what was
		// issued instead of spending a new order against Let's Encrypt's limits; the
		// files stay in DATA/caddy (unsealed, a secret path) until housekeeping removes
		// them (plans 0006 D19 and 0010).
		"disable_storage_clean": true,
	}
	var skip map[string]bool
	if c.Panel != nil {
		skip = panelSet(c.Panel.Hosts)
	}
	prod, test, _ := c.TLS.Automated(skip)
	up := c.TLS.UploadedNames(skip)
	if len(prod)+len(test)+len(up) == 0 && !c.KeepAutomation {
		return app
	}
	if automate := append(append([]string{}, prod...), test...); len(automate) > 0 {
		certs["automate"] = automate
	}
	var policies []m
	if len(prod) > 0 {
		policies = append(policies, m{"subjects": prod, "issuers": []m{c.acmeIssuer(false)}})
	}
	if len(test) > 0 {
		policies = append(policies, m{"subjects": test, "issuers": []m{c.acmeIssuer(true)}})
	}
	if len(up) > 0 {
		// D12: the uploaded names are served by the manager from an in-memory map. The
		// explicit issuer is never used: the names are not in automate and the global
		// permission refuses every on-demand request.
		policies = append(policies, m{"subjects": up, "get_certificate": []m{{"via": managerVia}}, "issuers": []m{c.acmeIssuer(false)}})
	}
	// The catch-all (Revision 8, systems): a name that matches no listed subject (an
	// issuance that finished just after the load that removed its name, a leftover in the
	// cache) would otherwise get Caddy's default public policy (caddytls/tls.go: not
	// on-demand, Let's Encrypt and ZeroSSL, no e-mail), which renews a name no admin
	// lists. This last policy has NO subjects, runs in on-demand mode (it has a
	// certificate manager, so maintenance skips it), uses the explicit issuer, and the
	// global deny blocks any issuance; an unknown SNI still gets the panel leaf.
	policies = append(policies, m{"get_certificate": []m{{"via": managerVia}}, "issuers": []m{c.acmeIssuer(false)}})
	app["automation"] = m{
		"policies": policies,
		// D1: every on-demand path is denied.
		"on_demand": m{"permission": c.denyModule()},
	}
	return app
}

// denyModule is the global on-demand permission. Server mode subscribes the
// certificate events from its Provision (D7).
func (c Config) denyModule() m {
	d := m{"module": denyModuleName}
	if c.Panel != nil {
		d["events"] = true
	}
	return d
}

// panelRoutes is the HTTPS server's route list. Without domains it is the one
// reverse_proxy to the control plane, byte for byte as before M4a. With domains it
// is route 0 (serverdock_panel), route A (panel hosts, the control plane's socket)
// and route B (every other host, the host table) (D2).
func (c Config) panelRoutes() []m {
	cp := reverseProxy(c.Upstream, nil)
	if len(c.TLS.Domains) == 0 && c.TLS.PanelDomain == "" {
		return []m{{"handle": []m{cp}}}
	}
	registerAppHandler()
	registerDomainModules()
	h := m{"handler": panelHandlerName}
	if p := c.Panel.redirectPort(); p != "" {
		h["https_port"] = p
	}
	if len(c.Panel.Hosts) > 0 {
		h["hosts"] = c.Panel.Hosts
	}
	if len(c.TLS.Domains) > 0 {
		h["app_routes"] = true
	}
	routes := []m{
		{"handle": []m{h}},
		{"match": []m{{"vars": m{panelVar: []string{"1"}}}}, "handle": []m{cp}, "terminal": true},
	}
	if len(c.TLS.Domains) > 0 {
		app := reverseProxy(upstreamDial, m{"transport": m{"protocol": "http", "network_proxy": m{"from": "none"}}})
		routes = append(routes, m{"handle": []m{{"handler": appHandlerName, "mode": modeHost}, app}})
	}
	return routes
}

// checkBraces fails when a string of the generated config holds a brace that is
// not one of the generator's own placeholders (E2, D4).
func checkBraces(cfg []byte) error {
	var v any
	if err := json.Unmarshal(cfg, &v); err != nil {
		return err
	}
	return walkBraces(v)
}

func walkBraces(v any) error {
	switch x := v.(type) {
	case string:
		s := x
		for _, p := range ownPlaceholders {
			s = strings.ReplaceAll(s, p, "")
		}
		if strings.ContainsAny(s, "{}") {
			return fmt.Errorf("proxy: a generated config string holds a placeholder brace")
		}
	case []any:
		for _, e := range x {
			if err := walkBraces(e); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range x {
			if err := walkBraces(k); err != nil {
				return err
			}
			if err := walkBraces(e); err != nil {
				return err
			}
		}
	}
	return nil
}
