package proxy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// ---- goldens and generator invariants (plan 0006 step 4) ----

func serverCfg(tls TLSPart) Config {
	return Config{DataDir: "/data", Listen: ":80", Upstream: UnixUpstream("/data/run/cp.sock"),
		Panel: &Panel{Listen: ":443", CertFile: "/data/pki/panel.pem", Hosts: []string{"panel.lan.example"}}, TLS: tls}
}

func indent(t *testing.T, b []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	out.WriteByte('\n')
	return out.String()
}

func golden(t *testing.T, name string, c Config) []byte {
	t.Helper()
	b, err := BuildConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	got := indent(t, b)
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s changed (go test -update to accept):\n%s", name, got)
	}
	return b
}

var sampleTLS = TLSPart{
	Domains: []Domain{
		{Host: "app.example.com", Upstream: "10.200.0.2:8080"},
		{Host: "blog.example.org", Static: Maintenance()},
		{Host: "try.example.com", Test: true, Upstream: "10.200.0.3:80"},
		{Host: "paused.example.com", Paused: true},
	},
	ACME: ACME{Email: "ops@example.com"},
}

// The server-mode config with no domain: the M3b panel plus the serverdock_http :80
// server and nothing in the tls app but the panel leaf.
func TestNoDomainGolden(t *testing.T) {
	b := golden(t, "server_nodomain.golden.json", serverCfg(TLSPart{}))
	s := string(b)
	for _, absent := range []string{"serverdock_deny", "automate", "serverdock_panel", "apps\":{\"http\":{\"grace_period\":\"10s\",\"servers\":{\"apps\"", `"pki"`, `"events"`} {
		if strings.Contains(s, absent) {
			t.Errorf("a config with no domain holds %q", absent)
		}
	}
}

func TestDomainGoldens(t *testing.T) {
	golden(t, "server_domains.golden.json", serverCfg(sampleTLS))
	// The panel domain alone: route A and route 0, no route B, one automate name.
	b := golden(t, "server_paneldomain.golden.json", serverCfg(TLSPart{PanelDomain: "panel.example.com"}))
	if strings.Contains(string(b), `"mode":"host"`) {
		t.Error("route B exists with no app domain")
	}
	// Test domains sit in their own policy with the staging directory; a paused
	// name is out of automate and the policies but keeps its route.
	b, _ = BuildConfig(serverCfg(sampleTLS))
	var cfg map[string]any
	_ = json.Unmarshal(b, &cfg)
	tlsApp := cfg["apps"].(map[string]any)["tls"].(map[string]any)
	if got := tlsApp["certificates"].(map[string]any)["automate"]; !reflect.DeepEqual(got, []any{"app.example.com", "blog.example.org", "try.example.com"}) {
		t.Errorf("automate %v", got)
	}
	pol := tlsApp["automation"].(map[string]any)["policies"].([]any)
	// Production, test, and the catch-all (no subjects, the manager, an explicit issuer).
	if len(pol) != 3 || pol[1].(map[string]any)["issuers"].([]any)[0].(map[string]any)["ca"] != stagingDirectory {
		t.Errorf("policies %v", pol)
	}
	checkCatchAll(t, pol)
	if strings.Contains(string(b), "paused.example.com") && strings.Count(string(b), "paused.example.com") != 0 {
		t.Error("the paused name reached the config")
	}
}

// E3 (a) to (g) and the rest of D4, on every shape of server-mode config.
func TestGeneratorInvariants(t *testing.T) {
	shapes := map[string]Config{
		"none":        serverCfg(TLSPart{}),
		"domains":     serverCfg(sampleTLS),
		"panel":       serverCfg(TLSPart{PanelDomain: "panel.example.com"}),
		"internal":    serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: IssuerInternal}}),
		"with ports":  withApps(serverCfg(sampleTLS)),
		"test only":   serverCfg(TLSPart{Domains: []Domain{{Host: "t.example.com", Test: true}}}),
		"custom acme": serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Directory: "https://ca.example.net/dir", Email: "a@example.net"}}),
		// The edge mode of a remote server (plan 0031 D1) keeps every invariant.
		"edge none":     edgeCfg(TLSPart{}),
		"edge domains":  edgeCfg(sampleTLS),
		"edge internal": edgeCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: IssuerInternal}}),
	}
	for name, c := range shapes {
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		apps := cfg["apps"].(map[string]any)
		// (a) every server keeps automatic_https disabled.
		for sn, srv := range apps["http"].(map[string]any)["servers"].(map[string]any) {
			if srv.(map[string]any)["automatic_https"].(map[string]any)["disable"] != true {
				t.Errorf("%s: server %s has automatic HTTPS", name, sn)
			}
			// No server ever sets trusted_proxies (security C1).
			if _, ok := srv.(map[string]any)["trusted_proxies"]; ok {
				t.Errorf("%s: server %s sets trusted_proxies", name, sn)
			}
		}
		// (b) pki only with the internal issuer, install_trust false.
		pki, hasPKI := apps["pki"]
		if hasPKI != (c.TLS.ACME.Issuer == IssuerInternal) {
			t.Errorf("%s: pki app present=%v", name, hasPKI)
		}
		if hasPKI && pki.(map[string]any)["certificate_authorities"].(map[string]any)["local"].(map[string]any)["install_trust"] != false {
			t.Errorf("%s: pki installs trust", name)
		}
		if c.TLS.ACME.Issuer != IssuerInternal && strings.Contains(string(b), `"module":"internal"`) {
			t.Errorf("%s: an internal issuer without the flag", name)
		}
		// (d) admin off, no autosave. (e) storage set.
		adm := cfg["admin"].(map[string]any)
		if adm["disabled"] != true || adm["config"].(map[string]any)["persist"] != false {
			t.Errorf("%s: admin %v", name, adm)
		}
		if cfg["storage"].(map[string]any)["root"] != "/data/caddy" {
			t.Errorf("%s: storage %v", name, cfg["storage"])
		}
		// (f) no file log writers and no insecure_secrets_log.
		s := string(b)
		for _, bad := range []string{`"writer"`, "insecure_secrets_log", `"filename"`} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: config holds %s", name, bad)
			}
		}
		// (g) OCSP stapling stays off.
		if apps["tls"].(map[string]any)["disable_ocsp_stapling"] != true {
			t.Errorf("%s: OCSP stapling is on", name)
		}
		// The agent never gets an events app: the subscription is in Provision (D7).
		if _, ok := apps["events"]; ok {
			t.Errorf("%s: an events app in the config", name)
		}
	}
	// (c) is the next test.
}

func withApps(c Config) Config {
	c.Apps = []AppRoute{{Port: 9000, Upstream: "10.200.0.2:80"}}
	return c
}

// The brace walk: the golden configs hold no brace but the generator's own.
func TestNoBracesInGeneratedConfigExceptOwnPlaceholders(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Config{serverCfg(TLSPart{}), serverCfg(sampleTLS), withApps(serverCfg(sampleTLS)),
		serverCfg(TLSPart{PanelDomain: "p.example.com", ACME: ACME{Directory: "https://ca.example.net/d", Email: "o@example.net", CARootFile: root}})} {
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		left := strings.ReplaceAll(string(b), upstreamDial, "")
		if strings.ContainsAny(left, "{}") && !strings.Contains(left, `{"`) {
			t.Errorf("a brace outside a JSON object")
		}
		var v any
		_ = json.Unmarshal(b, &v)
		if err := walkBraces(v); err != nil {
			t.Error(err)
		}
	}
	// A brace in any input string is refused, never generated.
	for name, c := range map[string]Config{
		"email":     serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Email: "{file./data/secret}@example.com"}}),
		"directory": serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Directory: "https://ca.example.net/{env.X}"}}),
		"ca root":   serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{CARootFile: "/x/{env.X}"}}),
		"hosts":     func() Config { c := serverCfg(TLSPart{}); c.Panel.Hosts = []string{"{env.X}.example.com"}; return c }(),
	} {
		if b, err := BuildConfig(c); err == nil {
			t.Errorf("%s: a brace reached the config: %s", name, b)
		}
	}
	// A name with a brace is left out of the config (the generator's gate).
	b, err := BuildConfig(serverCfg(TLSPart{Domains: []Domain{{Host: "a.example.com"}, {Host: "{env.X}.example.com"}}}))
	if err != nil || strings.Contains(string(b), "env.X") {
		t.Errorf("%v: %s", err, b)
	}
}

func FuzzGeneratedConfigHasNoBraces(f *testing.F) {
	f.Add("a.example.com", "ops@example.com", "https://ca.example.net/dir")
	f.Add("{env.X}.example.com", "{file.x}", "https://{env.Y}/")
	f.Add("x.example.com\n", "a@b\r\n", "http://127.0.0.1/dir")
	f.Fuzz(func(t *testing.T, host, email, dir string) {
		c := serverCfg(TLSPart{Domains: []Domain{{Host: host}, {Host: "ok.example.com"}}, ACME: ACME{Email: email, Directory: dir}})
		b, err := BuildConfig(c)
		if err != nil {
			return
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		if err := walkBraces(v); err != nil {
			t.Fatalf("host %q email %q dir %q: %v", host, email, dir, err)
		}
	})
}

// Names Caddy treats as local made the pki app try to install its root with sudo
// (E3): the generator leaves them out whatever the caller sent.
func TestGeneratorNeverEmitsANameCaddyTreatsAsLocal(t *testing.T) {
	for _, bad := range []string{"10.0.0.1", "[2001:db8::1]", "has space.example.com", "a.*.example.com", "*.com", "", "localhost", "foo.local", "foo.internal", "nodot"} {
		c := serverCfg(TLSPart{Domains: []Domain{{Host: bad}, {Host: "good.example.com"}}, PanelDomain: bad})
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatalf("%q: %v", bad, err)
		}
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		certs := cfg["apps"].(map[string]any)["tls"].(map[string]any)["certificates"].(map[string]any)
		if got := certs["automate"]; !reflect.DeepEqual(got, []any{"good.example.com"}) {
			t.Errorf("%q: automate %v", bad, got)
		}
		pols := cfg["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)["policies"].([]any)
		for _, pol := range pols {
			subj, _ := pol.(map[string]any)["subjects"].([]any) // the catch-all has none
			for _, s := range subj {
				if s != "good.example.com" {
					t.Errorf("%q: policy subject %v", bad, s)
				}
			}
		}
		checkCatchAll(t, pols)
	}
}

// The deny permission is present in every config that has automate names.
func TestDenyModulePresentWheneverAutomateIsNonEmpty(t *testing.T) {
	for name, c := range map[string]Config{
		"domains":      serverCfg(sampleTLS),
		"panel domain": serverCfg(TLSPart{PanelDomain: "p.example.com"}),
		"test":         serverCfg(TLSPart{Domains: []Domain{{Host: "t.example.com", Test: true}}}),
		"internal":     serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: IssuerInternal}}),
		"none":         serverCfg(TLSPart{}),
		"all paused":   serverCfg(TLSPart{Domains: []Domain{{Host: "p.example.com", Paused: true}}}),
	} {
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		tlsApp := cfg["apps"].(map[string]any)["tls"].(map[string]any)
		_, hasAutomate := tlsApp["certificates"].(map[string]any)["automate"]
		perm := map[string]any(nil)
		if a, ok := tlsApp["automation"].(map[string]any); ok {
			if od, ok := a["on_demand"].(map[string]any); ok {
				perm, _ = od["permission"].(map[string]any)
			}
		}
		if hasAutomate && (perm == nil || perm["module"] != "serverdock_deny") {
			t.Errorf("%s: automate names with no deny permission", name)
		}
		if !hasAutomate && perm != nil && name != "none" {
			t.Logf("%s: deny present with nothing to deny", name)
		}
	}
	// The remote agent's config has none of it.
	b, _ := BuildConfig(Config{DataDir: "/data", Listen: ":8080", Upstream: "sdbench-srv:80"})
	if strings.Contains(string(b), "serverdock_deny") || strings.Contains(string(b), "automate") {
		t.Error("the remote agent's config holds the deny permission")
	}
}

func TestNoPKIAppUnlessInternalIssuer(t *testing.T) {
	for _, iss := range []string{"", "acme"} {
		b, _ := BuildConfig(serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: iss}}))
		if strings.Contains(string(b), `"pki"`) || strings.Contains(string(b), `"internal"`) {
			t.Errorf("issuer %q: pki in the config", iss)
		}
	}
}

func TestInternalIssuerNeverInstallsTrust(t *testing.T) {
	b, _ := BuildConfig(serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: IssuerInternal}}))
	if !strings.Contains(string(b), `"install_trust":false`) || strings.Contains(string(b), `"install_trust":true`) {
		t.Errorf("%s", b)
	}
}

func TestNoTrustedProxiesInAnyServerWithDomains(t *testing.T) {
	b, _ := BuildConfig(withApps(serverCfg(sampleTLS)))
	if strings.Contains(string(b), "trusted_proxies") || strings.Contains(string(b), "client_ip_headers") {
		t.Error("a server trusts forwarded headers")
	}
}

func TestCARootPrecheck(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(good, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(dir, "no.pem")
	if err := os.WriteFile(unreadable, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"missing": filepath.Join(dir, "gone.pem"), "a directory": dir, "unreadable": unreadable} {
		if os.Geteuid() == 0 && name == "unreadable" {
			continue // root reads any file
		}
		if _, err := BuildConfig(serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{CARootFile: path}})); err == nil {
			t.Errorf("%s: a CA root that cannot be read reached the generator", name)
		}
	}
	if _, err := BuildConfig(serverCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{CARootFile: good}})); err != nil {
		t.Errorf("a readable CA root refused: %v", err)
	}
}

// The hash holds only admin-controlled inputs and the applied pause flags: never
// an upstream or a page (a deploy changes those).
func TestConfigHashIgnoresUpstreamsAndPages(t *testing.T) {
	a := TLSPart{Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}, {Host: "b.example.com"}}}
	b := TLSPart{Domains: []Domain{{Host: "b.example.com", Static: Maintenance()}, {Host: "a.example.com", Upstream: "10.0.0.9:81"}}}
	if a.Hash() != b.Hash() {
		t.Error("an upstream, a page or the order changed the config hash")
	}
	for name, c := range map[string]TLSPart{
		"paused":   {Domains: []Domain{{Host: "a.example.com", Paused: true}, {Host: "b.example.com"}}},
		"test":     {Domains: []Domain{{Host: "a.example.com", Test: true}, {Host: "b.example.com"}}},
		"added":    {Domains: append(append([]Domain{}, a.Domains...), Domain{Host: "c.example.com"})},
		"panel":    {Domains: a.Domains, PanelDomain: "p.example.com"},
		"email":    {Domains: a.Domains, ACME: ACME{Email: "x@example.com"}},
		"uploaded": {Domains: a.Domains, Uploaded: []string{"a.example.com"}},
	} {
		if c.Hash() == a.Hash() {
			t.Errorf("%s did not change the hash", name)
		}
	}
}

// checkCatchAll asserts the last policy is the catch-all of Revision 8: no subjects,
// the serverdock manager (so it is on-demand and maintenance skips it), an explicit
// issuer, and that no other policy lacks subjects (a second one would shadow it).
func checkCatchAll(t *testing.T, pols []any) {
	t.Helper()
	if len(pols) == 0 {
		t.Fatal("no policies")
	}
	for i, p := range pols {
		pm := p.(map[string]any)
		_, hasSubjects := pm["subjects"]
		last := i == len(pols)-1
		if last == hasSubjects {
			t.Errorf("policy %d (last=%v) has subjects=%v: only the last policy may be subject-less", i, last, hasSubjects)
		}
		if len(pm["issuers"].([]any)) == 0 {
			t.Errorf("policy %d has no explicit issuer", i)
		}
	}
	gc, _ := pols[len(pols)-1].(map[string]any)["get_certificate"].([]any)
	if len(gc) != 1 || gc[0].(map[string]any)["via"] != "serverdock" {
		t.Errorf("the catch-all must use the serverdock manager: %v", gc)
	}
}
