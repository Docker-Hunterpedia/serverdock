package movein

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Shaped as Dokploy writes them (research 11, D2 and D17); every value is invented.
const staticYML = `
api:
  insecure: true
entryPoints:
  web:
    address: ':80'
  websecure:
    address: ':443'
`

const appYML = `
http:
  routers:
    web-router:
      rule: Host(` + "`app.example.com`" + `)
      service: web-service
      middlewares: [redirect-to-https]
      entryPoints: [web]
    web-secure:
      rule: Host(` + "`app.example.com`" + `) && PathPrefix(` + "`/api`" + `)
      service: web-service
      entryPoints: [websecure]
      tls:
        certResolver: letsencrypt
  services:
    web-service:
      loadBalancer:
        servers:
          - url: http://web-1a2b:3000
  middlewares:
    redirect-to-https:
      redirectScheme:
        scheme: https
`

func rulesOf(static, file string, labels ...LabelSet) Rules {
	return ReadRules(Proxy{Static: []byte(static), Files: map[string][]byte{"a.yml": []byte(file)}, Labels: labels})
}

func TestRulesOfAFile(t *testing.T) {
	r := rulesOf(staticYML, appYML)
	if !r.Complete || r.APIOpen != Yes || len(r.Hosts) != 2 {
		t.Fatalf("%+v", r)
	}
	for _, h := range r.Hosts {
		if h.Name != "app.example.com" || h.App != "web-1a2b" || h.OtherLock || h.Source != SourceFiles {
			t.Errorf("%+v", h)
		}
	}
}

// route is one secure router with the given rule and more lines of the router.
func route(rule, more string) string {
	return "http:\n  routers:\n    r:\n      rule: '" + rule + "'\n      entryPoints: [websecure]\n" + more
}

func TestEveryLockIsFound(t *testing.T) {
	const h = "Host(`app.example.com`)"
	users := "  middlewares:\n    guard:\n      basicAuth:\n        users: ['invented-user:$apr1$inventedhash']\n"
	cases := []struct {
		name, static, file string
		labels             []LabelSet
		locks              []string
		other              bool
	}{
		{name: "basic auth", file: route(h, "      middlewares: [guard]\n"+users), locks: []string{LockBasicAuth}},
		{name: "a chain", file: route(h, "      middlewares: [all@file]\n"+users+"    all:\n      chain:\n        middlewares: [guard]\n"), locks: []string{LockBasicAuth}},
		{name: "a chain of itself", file: route(h, "      middlewares: [all]\n  middlewares:\n    all:\n      chain:\n        middlewares: [all]\n"), locks: []string{LockOther}},
		{name: "a middleware nobody defines", file: route(h, "      middlewares: [gone]\n"), locks: []string{LockOther}},
		{name: "forward auth and an address list", file: route(h, "      middlewares: [f, i]\n  middlewares:\n    f:\n      forwardAuth:\n        address: http://auth\n    i:\n      ipAllowList:\n        sourceRange: [10.0.0.0/8]\n"), locks: []string{LockForwardAuth, LockIPAllowList}},
		{name: "on the entry point", static: "entryPoints:\n  websecure:\n    address: ':443'\n    http:\n      middlewares: [guard@file]\n", file: route(h, users), locks: []string{LockBasicAuth}},
		{name: "ClientIP", file: route(h+" && ClientIP(`10.0.0.0/8`)", ""), other: true},
		{name: "Header", file: route(h+" && Header(`X-Key`, `invented`)", ""), other: true},
		{name: "Method", file: route(h+" && Method(`GET`)", ""), other: true},
		{name: "a negation", file: route(h+" && !PathPrefix(`/admin`)", ""), other: true},
		{name: "a client certificate on the router", file: route(h, "      tls:\n        options: mtls\ntls:\n  options:\n    mtls:\n      clientAuth:\n        clientAuthType: RequireAndVerifyClientCert\n"), other: true},
		{name: "a client certificate by default", file: route(h, "tls:\n  options:\n    default:\n      clientAuth:\n        clientAuthType: RequireAndVerifyClientCert\n"), other: true},
		{name: "an entry point of its own", static: "entryPoints:\n  websecure:\n    address: '10.8.0.1:443'\n", file: route(h, ""), other: true},
		{name: "in labels", labels: []LabelSet{{App: "x", Labels: map[string]string{
			"traefik.http.routers.r.rule": h, "traefik.http.routers.r.entrypoints": "websecure",
			"traefik.http.routers.r.middlewares": "g@docker", "traefik.http.middlewares.g.basicauth.users": "invented:invented",
		}}}, locks: []string{LockBasicAuth}},
		{name: "a matcher in labels", labels: []LabelSet{{App: "x", Labels: map[string]string{
			"traefik.http.routers.r.rule": h + " && ClientIP(`10.0.0.1`)", "traefik.http.routers.r.entrypoints": "websecure",
		}}}, other: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.static == "" {
				c.static = staticYML
			}
			r := rulesOf(c.static, c.file, c.labels...)
			if len(r.Hosts) != 1 || !r.Complete {
				t.Fatalf("%+v", r)
			}
			if got := r.Hosts[0]; !slices.Equal(got.Locks, c.locks) || got.OtherLock != c.other {
				t.Errorf("locks %v, other %v", got.Locks, got.OtherLock)
			}
			// No value, user name, hash or middleware name comes out.
			b, _ := json.Marshal(r)
			for _, s := range []string{"invented", "apr1", "guard", "X-Key", "10.0.0"} {
				if strings.Contains(string(b), s) {
					t.Errorf("%q in %s", s, b)
				}
			}
		})
	}
}

func TestWhatCannotBeReadIsNotComplete(t *testing.T) {
	cases := map[string]Rules{
		"a file that cannot be parsed": rulesOf(staticYML, "http: ["),
		"no static settings":           ReadRules(Proxy{Files: map[string][]byte{"a.yml": []byte(appYML)}}),
		"a file not read":              ReadRules(Proxy{Static: []byte(staticYML), Unread: true}),
		"a rule that cannot be parsed": rulesOf(staticYML, route("Host(`app.example.com`) &&", "")),
		"a rule without a host":        rulesOf(staticYML, route("PathPrefix(`/`)", "")),
		"a host by pattern":            rulesOf(staticYML, route("HostRegexp(`.+`)", "")),
		"a TCP route":                  rulesOf(staticYML, "", LabelSet{App: "x", Labels: map[string]string{"traefik.tcp.routers.r.rule": "HostSNI(`*`)"}}),
		"too much":                     rulesOf(staticYML, "#"+strings.Repeat("x", MaxProxyBytes)),
	}
	for name, r := range cases {
		if r.Complete {
			t.Errorf("%s: complete", name)
		}
		if got := SignIns(Report{ProxyRead: r.Complete, Hosts: r.Hosts}, HostFacts{Answers: answered}); len(got) == 1 && got[0].SignIn == SignInNone {
			t.Errorf("%s: no sign-in found", name)
		}
	}
}

// Each row once gave "complete" and no sign-in (security review R1).
func TestWhatIsNotKnownIsNeverOpen(t *testing.T) {
	const h = "Host(`app.example.com`)"
	users := "  middlewares:\n    g:\n      basicAuth:\n        users: ['invented:invented']\n"
	found := func(name string, r Rules) {
		t.Helper()
		got := SignIns(Report{ProxyRead: r.Complete, Hosts: r.Hosts}, HostFacts{Answers: answered})
		if len(got) == 0 && !r.Complete {
			return
		}
		if len(got) != 1 || got[0].SignIn == SignInNone {
			t.Errorf("%s: complete %v, %+v", name, r.Complete, got)
		}
	}
	guardOnEntry := "entryPoints:\n  websecure:\n    address: ':443'\n    http:\n      middleWares: [g]\n"
	found("a router's key in another case", rulesOf(staticYML, route(h, "      Middlewares: [g]\n"+users)))
	found("an entry point's key in another case", rulesOf(guardOnEntry, route(h, users)))
	found("a client certificate in another case", rulesOf(staticYML, route(h, "TLS:\n  options:\n    default:\n      clientauth:\n        clientAuthType: RequireAndVerifyClientCert\n")))
	found("a parent router", rulesOf(staticYML, route(h, "      parentRefs: [p]\n")))
	found("an unknown key of a router", rulesOf(staticYML, route(h, "      somethingNew: true\n")))
	found("an unknown key of http", rulesOf(staticYML, route(h, "  somethingNew: {}\n")))
	found("an unknown key of a file", rulesOf(staticYML, route(h, "somethingNew: {}\n")))
	found("an unknown key of an entry point", rulesOf("entryPoints:\n  websecure:\n    address: ':443'\n    http:\n      somethingNew: 1\n", route(h, "")))
	found("TLS options nobody defines", rulesOf(staticYML, route(h, "      tls:\n        options: nobody\n")))
	found("a TCP route in a file", rulesOf(staticYML, route(h, "tcp:\n  routers: {}\n")))
	found("a template", rulesOf(staticYML, route(h, "# {{ env \"X\" }}\n")))
	found("a second document", rulesOf(staticYML, route(h, "---\nhttp: {}\n")))
	found("one key twice in two cases", rulesOf(staticYML, route(h, "      middlewares: []\n      Middlewares: [g]\n"+users)))
	found("another provider", rulesOf(staticYML+"providers:\n  http:\n    endpoint: http://x\n", route(h, "")))
	found("one file beside the folder", rulesOf(staticYML+"providers:\n  file:\n    filename: /x.yml\n", route(h, "")))
	found("two kinds on one name in labels", rulesOf(staticYML, "", LabelSet{App: "x", Labels: map[string]string{
		"traefik.http.routers.r.rule": h, "traefik.http.routers.r.entrypoints": "websecure", "traefik.http.routers.r.middlewares": "g",
		"traefik.http.middlewares.g.basicauth.users": "invented:invented", "traefik.http.middlewares.g.chain.middlewares": "s",
		"traefik.http.middlewares.s.redirectscheme.scheme": "https",
	}}))
	found("a parent router in labels", rulesOf(staticYML, "", LabelSet{App: "x", Labels: map[string]string{
		"traefik.http.routers.r.rule": h, "traefik.http.routers.r.entrypoints": "websecure", "traefik.http.routers.r.parentrefs": "p",
	}}))
}

// A route to the proxy's own API without a lock opens it, whatever api.insecure says.
func TestAnOpenRouteToTheAPI(t *testing.T) {
	static := "entryPoints:\n  websecure:\n    address: ':443'\n"
	if r := rulesOf(static, route("Host(`t.example.com`)", "      service: api@internal\n")); r.APIOpen != Yes {
		t.Errorf("%+v", r)
	}
}

// The labels of an image become labels of its container: a chain that names itself, or
// very many names and paths, must cost almost nothing (security review R3).
func TestHostileRulesEnd(t *testing.T) {
	const n = 50
	labels := map[string]string{"traefik.http.routers.r.entrypoints": "websecure"}
	var names, paths, chains []string
	for i := range 200 {
		names = append(names, fmt.Sprintf("`h%d.example.com`", i))
		paths = append(paths, fmt.Sprintf("`/%d`", i))
	}
	for i := range n {
		chains = append(chains, fmt.Sprintf("c%d", i))
	}
	for i := range n {
		labels[fmt.Sprintf("traefik.http.middlewares.c%d.chain.middlewares", i)] = strings.Join(chains, ",")
	}
	labels["traefik.http.routers.r.middlewares"] = "c0"
	labels["traefik.http.routers.r.rule"] = "Host(" + strings.Join(names[:100], ",") + ") && Path(" + strings.Join(paths[:100], ",") + ")"
	start := time.Now()
	r := rulesOf(staticYML, "", LabelSet{App: "x", Labels: labels})
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("took %v", d)
	}
	if r.Complete || len(r.Hosts) != maxRoutes || !slices.Equal(r.Hosts[0].Locks, []string{LockOther}) {
		t.Errorf("complete %v, %d hosts", r.Complete, len(r.Hosts))
	}
}

func FuzzParseRule(f *testing.F) {
	for _, s := range []string{"Host(`a.example.com`)", "(Host(\"a\") || Host(\"b\")) && !Path(`/x`)", "((((", "Host(`a`,`b`)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		hosts, _, _, _ := parseRule(s)
		for _, h := range hosts {
			if !PlainHost(h) {
				t.Errorf("%q", h)
			}
		}
	})
}
