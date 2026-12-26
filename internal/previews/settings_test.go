package previews

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type rig struct {
	t       *testing.T
	st      *store.Store
	box     *secretbox.Box
	reg     *actions.Registry
	now     time.Time
	settled []int64
}

type m = map[string]any

// newRig has the project shop: web (built from acme/shop, with the address shop.example.com)
// and db (PostgreSQL). The panel is at panel.corp.io.
func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secretbox.New(bytes.Repeat([]byte{7}, 32))
	g := &rig{t: t, st: st, box: box, reg: actions.New(al, log), now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	Register(g.reg, Deps{
		DB: st, Box: box, Log: log, Now: func() time.Time { return g.now },
		Settle:        func(_ context.Context, id int64) error { g.settled = append(g.settled, id); return nil },
		Installation:  func(_ context.Context, repo string) (int64, error) { return 9001, nil },
		PanelDockerID: func(context.Context) (string, error) { return "PANEL", nil },
		HostMemory:    func() int64 { return 2 << 30 },
	})
	g.exec(`INSERT INTO users(id, username, created_at) VALUES (1, 'ada', 0)`)
	g.exec(`INSERT INTO git_credentials(id, name, host, username, created_at, updated_at) VALUES (1, 'fetch', 'git.example.net', 'oauth2', 'x', 'x'),
		(2, 'status', 'git.example.net', 'oauth2', 'x', 'x'), (3, 'elsewhere', 'other.example.net', 'oauth2', 'x', 'x')`)
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	g.service(1, 1, "web", "serverdock.invalid/s1:b1")
	g.service(2, 1, "db", "postgres:17")
	g.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (1, 'git', 'https://git.example.net/acme/shop.git', 'main', 'x', 'x')`)
	g.exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (2, 'postgres', 'app', 'app', 'x')`)
	for service, names := range map[int]string{1: `[{"name":"DATABASE_URL","secret":true},{"name":"KEY","secret":true}]`, 2: `[{"name":"POSTGRES_PASSWORD","secret":true}]`} {
		g.exec(`INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, ?, 1, x'00', ?, 'user', '1', 'x')`, service, service, names)
		g.exec(`UPDATE services SET env_version_id = ? WHERE id = ?`, service, service)
	}
	g.exec(`INSERT INTO domains(name, kind, created_at) VALUES ('panel.corp.io', 'panel', 'x')`)
	g.domain("shop.example.com", 1)
	return g
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
}

func (g *rig) service(id, project int, name, image string) {
	g.t.Helper()
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, project, name, image)
}

func (g *rig) domain(name string, service int) {
	g.t.Helper()
	g.exec(`INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'upload', 'x')`, name, service)
}

func (g *rig) text(q string, args ...any) string {
	g.t.Helper()
	var s string
	if err := g.st.R.QueryRow(q, args...).Scan(&s); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
	return s
}

func admin() actions.Actor {
	return actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func call[T any](g *rig, a actions.Actor, name string, in any) (T, error) {
	g.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		g.t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), a, name, raw, actions.Options{})
	var out T
	if res.Out != nil {
		out = res.Out.(T)
	}
	return out, err
}

// form is a settings form for the Gitea repository of shop, changed by with.
func form(with m) m {
	f := m{"project": "shop", "enabled": true, "provider": "gitea", "repository": "https://git.example.net/acme/shop", "base_domain": "pr.acme.dev"}
	for k, v := range with {
		if v == nil {
			delete(f, k)
			continue
		}
		f[k] = v
	}
	return f
}

func (g *rig) save(with m) SettingsSetOut {
	g.t.Helper()
	out, err := call[SettingsSetOut](g, admin(), "previews.settings_set", form(with))
	if err != nil {
		g.t.Fatalf("save %v: %v", with, err)
	}
	return out
}

// refused saves and wants a refusal that says want, with nothing written.
func (g *rig) refused(name string, with m, want string) {
	g.t.Helper()
	before := g.settingsRows()
	_, err := call[SettingsSetOut](g, admin(), "previews.settings_set", form(with))
	if err == nil || !strings.Contains(err.Error(), want) {
		g.t.Errorf("%s: %v (want %q)", name, err, want)
	}
	if after := g.settingsRows(); after != before {
		g.t.Errorf("%s: the settings changed: %s", name, after)
	}
}

func (g *rig) settingsRows() string {
	g.t.Helper()
	return g.text(`SELECT ifnull(group_concat(project_id || enabled || provider || repo_url || base_domain || ifnull(server_name, '') || forks || updated_at), '') FROM preview_settings`)
}

const (
	markerSecret = "SECRET-VALUE-MARKER"
	markerPlain  = "PLAIN-VALUE-MARKER"
	markerLogin  = "LOGIN-PASSWORD-MARKER"
)

func variables() []m {
	return []m{
		{"service": "web", "name": "KEY", "value": markerSecret, "secret": true, "build": true},
		{"service": "web", "name": "MODE", "value": markerPlain},
		{"service": "web", "name": "DATABASE_URL", "value": "postgres://app:{{db.POSTGRES_PASSWORD}}@db/app", "secret": true},
		{"service": "web", "name": "EMPTY", "value": ""},
	}
}

// No answer, audit row or plain column holds a value, a password or its hash; the webhook
// secret is answered once.
func TestSettingsHoldNoValueInAnyAnswer(t *testing.T) {
	g := newRig(t)
	out := g.save(m{"variables": variables(), "login_user": "rev", "login_password": markerLogin, "credential": "fetch", "status_credential": "status"})
	if !strings.HasPrefix(out.HookSecret, "sdwh_") || out.Hook == nil || !out.Hook.HasSecret || !strings.HasPrefix(out.Hook.Path, "/api/v1/hooks/") {
		t.Fatalf("hook: %+v %+v", out.HookSecret != "", out.Hook)
	}
	hash := g.text(`SELECT login_hash FROM preview_settings`)
	got, err := call[SettingsOut](g, admin(), "previews.settings_get", m{"project": "shop"})
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := json.Marshal(got)
	audited := g.text(`SELECT group_concat(args_json, ' ') FROM audit_log`)
	stored := g.text(`SELECT env_names_json || seed_json || hex(env) || hex(hook_secret) FROM preview_settings`)
	for _, secret := range []string{markerSecret, markerPlain, markerLogin, "POSTGRES_PASSWORD}}", out.HookSecret, hash} {
		for where, text := range map[string]string{"answer": string(answer), "audit": audited, "row": stored} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds %q", where, secret)
			}
		}
	}
	want := []VarOut{{Service: "web", Name: "KEY", Secret: true, Build: true}, {Service: "web", Name: "MODE"}, {Service: "web", Name: "DATABASE_URL", Secret: true}}
	if gotVars, wantVars := jsonOf(got.Variables), jsonOf(want); gotVars != wantVars {
		t.Errorf("variables: %s", gotVars)
	}
	if got.Credential != "fetch" || got.StatusCredential != "status" || got.LoginUser != "rev" || got.MaxOpen != 3 || got.MaxAgeDays != 7 || got.MemoryMB != 512 || got.CPUsMilli != 500 ||
		got.ServerMemory != 2<<30 || got.PreviewMemoryMB != 1024 || got.Notice != "" || len(got.Services) != 2 || got.Services[0].Database != "postgres" || !got.Services[1].HasAddress {
		t.Errorf("%s", answer)
	}
	// The sealed document is the one the bundle reads: by service, with the flags.
	opened, err := Deps{Box: g.box}.openEnv(context.Background(), g.st.R, 1)
	if err != nil || len(opened["web"]) != 3 || opened["web"][0] != (envVar{Name: "KEY", Value: markerSecret, Secret: true, Build: true}) {
		t.Errorf("sealed: %v %d", err, len(opened["web"]))
	}
	// A second save makes no new secret.
	if again := g.save(m{"credential": "fetch"}); again.HookSecret != "" || again.Hook.Path != out.Hook.Path {
		t.Errorf("a second save: %q %v", again.HookSecret, again.Hook)
	}
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestSettingsKeepStoredValues(t *testing.T) {
	g := newRig(t)
	g.save(m{"variables": variables(), "login_user": "rev", "login_password": markerLogin})
	hash := g.text(`SELECT login_hash FROM preview_settings`)
	keep := func(name string, secret bool) m {
		return m{"service": "web", "name": name, "keep": true, "secret": secret}
	}
	g.save(m{"variables": []m{keep("KEY", true), keep("MODE", true)}, "login_user": "rev"})
	opened, err := Deps{Box: g.box}.openEnv(context.Background(), g.st.R, 1)
	if err != nil || len(opened["web"]) != 2 || opened["web"][0].Value != markerSecret || opened["web"][1].Value != markerPlain || !opened["web"][1].Secret {
		t.Fatalf("kept: %v %+v", err, len(opened["web"]))
	}
	if g.text(`SELECT login_hash FROM preview_settings`) != hash {
		t.Error("the login was not kept")
	}
	g.refused("a secret kept as plain", m{"variables": []m{keep("KEY", false)}}, "cannot be kept as a plain")
	g.refused("nothing to keep", m{"variables": []m{keep("NONE", true)}}, "no stored value")
	g.refused("keep with a value", m{"variables": []m{{"service": "web", "name": "KEY", "keep": true, "value": "x", "secret": true}}}, "keep takes no value")
	g.refused("another user, no password", m{"login_user": "bob"}, "a new login needs one")
	// A full form without a login takes it away.
	g.save(nil)
	if n := g.text(`SELECT count(*) FROM preview_settings WHERE login_user IS NOT NULL OR env IS NOT NULL`); n != "0" {
		t.Error("login or variables left behind")
	}
}

func TestSettingsRefusals(t *testing.T) {
	g := newRig(t)
	v := func(name, value string, secret bool) []m {
		return []m{{"service": "web", "name": name, "value": value, "secret": secret}}
	}
	for _, c := range []struct {
		name string
		with m
		want string
	}{
		{"no such project", m{"project": "none"}, "no project none"},
		{"placeholder of an app", m{"variables": v("A", "{{web.KEY}}", false)}, "database service"},
		{"placeholder of an unknown service", m{"variables": v("A", "{{cache.PASSWORD}}", false)}, "database service"},
		{"placeholder of an unknown variable", m{"variables": v("A", "{{db.NOPE}}", false)}, "database service"},
		{"something else in braces", m{"variables": v("A", "x{{ .Name }}", false)}, "database service"},
		{"a variable of no service", m{"variables": []m{{"service": "gone", "name": "A", "value": "1"}}}, "no service gone"},
		{"a short secret", m{"variables": v("A", "short", true)}, "variables of web"},
		{"a reserved name", m{"variables": v("SD_ENV", "x", false)}, "variables"},
		{"set twice", m{"variables": append(v("A", "1", false), v("A", "2", false)...)}, "set twice"},
		{"seed of an app", m{"seed": []string{"web"}, "login_user": "u", "login_password": "password1"}, "not a PostgreSQL, MySQL, Redis or MongoDB"},
		{"seed without a password", m{"seed": []string{"db"}}, "need a password"},
		{"token of another host", m{"credential": "elsewhere"}, "the token is for other.example.net"},
		{"no such token", m{"credential": "nope"}, "no git token"},
		{"one token for both", m{"credential": "fetch", "status_credential": "fetch"}, "store the status token separately"},
		{"github with a token", m{"provider": "github", "repository": "acme/shop", "credential": "fetch"}, "leave the tokens empty"},
		{"github elsewhere", m{"provider": "github", "repository": "https://git.example.net/acme/shop"}, "on github.com"},
		{"bitbucket", m{"provider": "bitbucket"}, "choose github, gitlab or gitea"},
		{"no provider", m{"provider": nil}, "choose github"},
		{"no address for names", m{"base_domain": "localhost"}, "base_domain"},
		{"a public suffix", m{"base_domain": "co.uk"}, "domain of your own"},
		{"a wildcard as base", m{"base_domain": "*.acme.dev"}, "base_domain"},
		{"a compose path outside", m{"compose_path": "../x.yml"}, "compose_path"},
		{"too many open", m{"max_open": 21}, "max_open"},
		{"too little memory", m{"memory_mb": 32}, "memory_mb"},
		{"a processor limit a deploy refuses", m{"cpus_milli": 75}, "cpus_milli: 50 to 64000, in steps of 50"},
		{"no such server", m{"server": "nowhere"}, "no server nowhere"},
		{"forks here", m{"forks": true}, "server of their own"},
		{"forks and shared cookies", m{"forks": true, "server": "x", "shared_site_ok": true}, "domain of their own"},
		{"a seed on another server", m{"server": "x", "seed": []string{"db"}}, "panel's server"},
		{"no wildcard", m{"use_wildcard": true}, "no stored certificate"},
	} {
		g.refused(c.name, c.with, c.want)
	}
	// A token another source sends statuses with cannot fetch.
	g.exec(`UPDATE git_sources SET status_provider = 'gitea', status_credential_id = 2 WHERE service_id = 1`)
	g.refused("a status token of a service", m{"credential": "status"}, "store the status token separately")
	// Seeding is fine with a login, and with a login of the original's own.
	g.save(m{"seed": []string{"db"}, "login_user": "u", "login_password": "password1"})
	g.exec(`INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (1, 'u', 'h', 0, 0)`)
	g.save(m{"seed": []string{"db"}})
	// A server with less than one preview needs takes no copy.
	g.refused("a copy on a small server", m{"seed": []string{"db"}, "memory_mb": 1024}, "no copy is made here")
	g.save(m{"cpus_milli": 100})
}

func TestSettingsRefuseProjects(t *testing.T) {
	g := newRig(t)
	g.exec(`INSERT INTO projects(id, name, created_at, environment, environment_of) VALUES (2, 'shop-staging', 'x', 'staging', 'shop'), (3, 'shop-pr-4', 'x', 'pr-4', 'shop'), (4, 'blog', 'x', 'production', NULL)`)
	g.exec(`INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES ('shop', 4, 3, 'active', 0, 'x', '0123456789012345678901234567890123456789', 'x', 'gitea', 'git.example.net', 'Acme/Shop', 'x', 'x', 'x')`)
	g.exec(`INSERT INTO compose_stacks(project_id, source, template, template_version, account, applied_at) VALUES (4, 'template', 'wordpress', '1', 'claimed', 'x')`)
	g.refused("an environment", m{"project": "shop-staging"}, "is an environment of shop")
	g.refused("a preview", m{"project": "shop-pr-4"}, "is a preview")
	g.refused("a template", m{"project": "blog"}, "made from a template")
	// Open previews of one repository: another one is refused, the same one is not.
	g.save(nil)
	g.refused("another repository", m{"repository": "https://git.example.net/acme/other"}, "pull request numbers would collide")
	g.refused("another provider", m{"provider": "gitlab"}, "pull request numbers would collide")
	// Closed ones do not hold it, and give their numbers back.
	g.exec(`UPDATE previews SET state = 'closed', closed_at = 'x', project_id = NULL`)
	g.save(m{"credential": "fetch"})
	if g.text(`SELECT count(*) FROM previews`) != "1" {
		t.Error("the same repository lost its closed previews")
	}
	g.save(m{"repository": "https://git.example.net/acme/other"})
	if g.text(`SELECT count(*) FROM previews`) != "0" {
		t.Error("another repository keeps the old one's closed previews")
	}
}

// A new project of an old name does not inherit the old one's closed previews.
func TestSettingsForgetPreviewsOfAnEarlierProject(t *testing.T) {
	g := newRig(t)
	g.exec(`INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at, closed_at)
		VALUES ('shop', 4, 'closed', 0, 'x', '0123456789012345678901234567890123456789', 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x', 'x')`)
	g.save(nil)
	if g.text(`SELECT count(*) FROM previews`) != "0" {
		t.Error("a closed preview of an earlier project still holds its number")
	}
}

func TestSettingsSharedCookies(t *testing.T) {
	g := newRig(t)
	g.domain("www.firm.co.uk", 1)
	for name, c := range map[string]struct{ base, other string }{
		"an app's domain":    {"pr.example.com", "shop.example.com"},
		"the panel's domain": {"pr.corp.io", "panel.corp.io"},
		"co.uk":              {"pr.firm.co.uk", "www.firm.co.uk"},
	} {
		g.refused(name, m{"base_domain": c.base}, "set cookies of "+c.other)
		if out := g.save(m{"base_domain": c.base, "shared_site_ok": true}); !out.SharedSiteOK {
			t.Errorf("%s: not stored", name)
		}
	}
	// Two names under co.uk share nothing.
	if out := g.save(m{"base_domain": "other.co.uk", "shared_site_ok": true}); out.SharedSiteOK {
		t.Error("a tick that was not needed is stored")
	}
	// The names previews have themselves do not count.
	g.exec(`INSERT INTO projects(id, name, created_at) VALUES (2, 'shop-pr-1', 'x')`)
	g.service(9, 2, "web", "nginx:1")
	g.exec(`INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES ('shop', 1, 2, 'active', 0, 'x', '0123456789012345678901234567890123456789', 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x')`)
	g.domain("pr-1-web-shop.pr.acme.dev", 9)
	if out := g.save(nil); out.SharedSiteOK {
		t.Error("a preview's own name counted")
	}
	// The wildcard that serves them is an app's, wherever it is: its cookies are shared.
	g.domain("*.pr.acme.dev", 1)
	g.refused("under an app's wildcard", m{"use_wildcard": true}, "cookies of *.pr.acme.dev")
	if out := g.save(m{"use_wildcard": true, "shared_site_ok": true}); !out.UseWildcard || !out.SharedSiteOK {
		t.Error("the wildcard is not used")
	}
}

// server enrols a server that can be the one for forks.
func (g *rig) server(name, dockerID string, caps ...string) {
	g.t.Helper()
	if caps == nil {
		caps = []string{"deploy/1", "proxy/1", "build/1", "image/1"}
	}
	info := jsonOf(m{"caps": caps, "docker_id": dockerID, "mem_bytes": 4 << 30})
	g.exec(`INSERT INTO servers(name, state, cert_serial, cert_sha256, created_at, updated_at, info_json) VALUES (?, 'enrolled', ?, 'x', 'x', 'x', ?)`, name, name, info)
}

func TestSettingsServers(t *testing.T) {
	g := newRig(t)
	g.server("fork", "D1")
	// shop as it is cannot run previews on an enrolled server.
	g.refused("a database", m{"server": "fork"}, "the database db cannot be on an enrolled server")
	g.exec(`DELETE FROM databases`)
	g.exec(`DELETE FROM services WHERE id = 2`)
	g.service(3, 1, "img", "serverdock.invalid/s3:b2")
	g.refused("an upload", m{"server": "fork"}, "service img runs an uploaded build")
	g.exec(`UPDATE services SET image_ref = 'reg.example.net/x/y:1' WHERE id = 3`)
	g.exec(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (3, 'git', 'https://git.example.net/acme/lib', 'main', 'x', 'x')`)
	g.refused("another repository", m{"server": "fork"}, "service img is built from another repository")
	g.exec(`DELETE FROM git_sources WHERE service_id = 3`)

	g.exec(`INSERT INTO registries(host, username, secret, created_at, updated_at) VALUES ('reg.example.net', 'u', x'00', 'x', 'x')`)
	g.refused("a registry password", m{"server": "fork", "forks": true}, "needs a stored password")
	g.save(m{"server": "fork"}) // own branches: the image is pulled and sent as today
	g.exec(`DELETE FROM preview_settings`)
	g.exec(`DELETE FROM registries`)

	g.server("nobuild", "D2", "proxy/1", "image/1")
	g.server("noimage", "D3", "proxy/1", "build/1")
	g.server("noproxy", "D4", "build/1", "image/1")
	g.server("noid", "")
	g.server("panelclone", "PANEL")
	g.server("twin-a", "D5")
	g.server("twin-b", "D5")
	g.server("busy", "D6")
	g.server("builder", "D7")
	g.exec(`INSERT INTO projects(id, name, created_at, server_name) VALUES (5, 'api', 'x', 'busy')`)
	g.exec(`INSERT INTO meta(key, value) VALUES ('build.server.arm64', 'builder')`)
	g.exec(`INSERT INTO servers(name, state, enroll_hash, enroll_expires_at, created_at, updated_at) VALUES ('pending', 'pending', x'00', 'x', 'x', 'x')`)
	for server, want := range map[string]string{
		"nobuild": "is not a builder", "noimage": "cannot take an image", "noproxy": "has no proxy", "noid": "cannot be told",
		"panelclone": "the machine of the panel", "twin-a": "the same machine as twin-b", "busy": "holds project api",
		"builder": "default builder", "pending": "is not enrolled",
	} {
		g.refused(server, m{"server": server, "forks": true}, want)
	}
	out := g.save(m{"server": "FORK", "forks": true})
	if out.Server != "fork" || !out.Forks || out.ServerMemory != 4<<30 {
		t.Errorf("%+v", out)
	}
	// With forks, shared cookies are refused, not offered as a tick.
	g.refused("forks under an app's domain", m{"server": "fork", "forks": true, "base_domain": "pr.example.com"}, "need a domain of their own")
	// A preview's project on the server does not take it from forks.
	g.exec(`INSERT INTO projects(id, name, created_at, server_name) VALUES (6, 'shop-pr-1', 'x', 'fork')`)
	g.exec(`INSERT INTO previews(base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES ('shop', 1, 6, 'active', 0, 'x', '0123456789012345678901234567890123456789', 'x', 'gitea', 'git.example.net', 'acme/shop', 'x', 'x', 'x')`)
	g.save(m{"server": "fork", "forks": true})
	// A wildcard of the panel's server does not serve names on another.
	g.domain("*.pr.acme.dev", 1)
	g.refused("forks beside an app's wildcard", m{"server": "fork", "forks": true}, "need a domain of their own")
	g.refused("wildcard elsewhere", m{"server": "fork", "use_wildcard": true, "shared_site_ok": true}, "on another server")
}

func TestSettingsGitHubAndSwitchOff(t *testing.T) {
	g := newRig(t)
	g.exec(`UPDATE git_sources SET repo_url = 'https://github.com/Acme/Shop'`)
	gh := m{"provider": "github", "repository": "Acme/Shop", "compose_path": "compose.yaml"}
	out := g.save(gh)
	if out.HookSecret != "" || out.Hook != nil || out.Repository != "https://github.com/acme/shop" || out.ComposePath != "compose.yaml" ||
		!strings.Contains(out.Notice, "No pull request event has made or changed a preview yet") || !strings.Contains(out.Notice, "accept") {
		t.Fatalf("%+v", out)
	}
	if got := g.text(`SELECT github_repo || ' ' || github_installation || ' ' || enabled || ' ' || enabled_by FROM preview_settings`); got != "acme/shop 9001 1 1" {
		t.Fatal(got)
	}
	// Switching off keeps the rest.
	off, err := call[SettingsSetOut](g, admin(), "previews.settings_set", m{"project": "shop", "enabled": false})
	if err != nil || off.Enabled || off.ComposePath != "compose.yaml" || off.BaseDomain != "pr.acme.dev" {
		t.Fatalf("%v %+v", err, off)
	}
	if _, err := call[SettingsSetOut](g, admin(), "previews.settings_set", m{"project": "none", "enabled": false}); err == nil {
		t.Error("switched off what is not set up")
	}
	if _, err := call[HookResetOut](g, admin(), "previews.hook_reset", m{"project": "shop"}); err == nil || !strings.Contains(err.Error(), "GitHub App") {
		t.Errorf("a GitHub hook: %v", err)
	}
}

func TestHookReset(t *testing.T) {
	g := newRig(t)
	if _, err := call[HookResetOut](g, admin(), "previews.hook_reset", m{"project": "shop"}); err == nil {
		t.Fatal("reset with nothing set up")
	}
	first := g.save(nil)
	out, err := call[HookResetOut](g, admin(), "previews.hook_reset", m{"project": "shop"})
	if err != nil || out.Path != first.Hook.Path || out.Secret == first.HookSecret || !strings.HasPrefix(out.Secret, "sdwh_") {
		t.Fatalf("%v %v", err, out.Path)
	}
	// After admin reset the secret is gone; a save makes one again, at the same address.
	g.exec(`UPDATE preview_settings SET hook_secret = NULL`)
	got, _ := call[SettingsOut](g, admin(), "previews.settings_get", m{"project": "shop"})
	if got.Hook == nil || got.Hook.HasSecret {
		t.Fatalf("%+v", got.Hook)
	}
	if again := g.save(nil); again.HookSecret == "" || again.Hook.Path != first.Hook.Path {
		t.Error("no new secret")
	}
}

// A token pasted into the address is refused before it is recorded.
func TestSettingsAddressWithATokenIsNotRecorded(t *testing.T) {
	g := newRig(t)
	g.refused("a token in the address", m{"repository": "https://oauth2:TOKEN-MARKER@git.example.net/acme/shop"}, "no user name or token")
	if n := g.text(`SELECT count(*) FROM audit_log WHERE args_json LIKE '%TOKEN-MARKER%'`); n != "0" {
		t.Error("the token is in the audit log")
	}
}

// Whoever runs the old Git host knows the old webhook secret.
func TestSettingsNewHookForAnotherRepository(t *testing.T) {
	g := newRig(t)
	first := g.save(nil)
	g.exec(`UPDATE preview_settings SET hook_last_used_at = '2026-03-01T00:00:00.000Z'`)
	if same := g.save(nil); same.HookSecret != "" || same.Hook.LastUsedAt == "" {
		t.Errorf("the same repository: a new secret %v, last used %q", same.HookSecret != "", same.Hook.LastUsedAt)
	}
	for name, with := range map[string]m{
		"another repository": {"repository": "https://git.example.net/acme/other"},
		"another provider":   {"repository": "https://git.example.net/acme/other", "provider": "gitlab"},
	} {
		g.exec(`UPDATE preview_settings SET hook_last_used_at = '2026-03-01T00:00:00.000Z'`)
		before := g.text(`SELECT hex(hook_secret) FROM preview_settings`)
		out := g.save(with)
		if out.HookSecret == "" || out.HookSecret == first.HookSecret || g.text(`SELECT hex(hook_secret) FROM preview_settings`) == before {
			t.Errorf("%s keeps the secret", name)
		}
		if out.Hook.LastUsedAt != "" {
			t.Errorf("%s keeps the last use", name)
		}
	}
}

// A call that only switches off is recorded too.
func TestSettingsSwitchOffWithATokenIsRefused(t *testing.T) {
	g := newRig(t)
	g.save(nil)
	_, err := call[SettingsSetOut](g, admin(), "previews.settings_set", m{"project": "shop", "enabled": false, "repository": "https://u:TOKEN-MARKER@git.example.net/acme/shop"})
	if err == nil || !strings.Contains(err.Error(), "no user name or token") || g.text(`SELECT count(*) FROM audit_log WHERE args_json LIKE '%TOKEN-MARKER%'`) != "0" {
		t.Errorf("%v", err)
	}
}
