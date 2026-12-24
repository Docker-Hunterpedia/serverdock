package templates

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	domainstore "github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

type nopProxy struct{}

func (nopProxy) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{}, nil
}

func (nopProxy) ProxyApplyArgs(context.Context, agentops.ApplyArgs) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{}, nil
}

type hostFacts struct{}

func (hostFacts) Facts(context.Context) (dockerapi.HostFacts, error) {
	return dockerapi.HostFacts{Version: "29.9.3", MemTotal: 4 << 30, NCPU: 4}, nil
}

type rig struct {
	t   *testing.T
	st  *store.Store
	reg *actions.Registry
	log *bytes.Buffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := &rig{t: t, st: st, log: &bytes.Buffer{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, nil), Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	routes := deploy.NewRoutes(st, nopProxy{}, log)
	if err := routes.SetDomains(deploy.DomainConfig{Store: domainstore.New(st, box), PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	deploy.RegisterServiceActions(g.reg, deploy.ServiceDeps{DB: st, Routes: routes, DomainStore: domainstore.New(st, box), Box: box, Jobs: sched, Host: hostFacts{}, ReservedPorts: []int{8443}, Log: log})
	deploy.RegisterEnvActions(g.reg, deploy.EnvDeps{DB: st, Box: box, Log: log})
	d := compose.Deps{Registry: g.reg, DB: st, Box: box}
	compose.Register(g.reg, d)
	databases.RegisterRegistration(g.reg, databases.Deps{DB: st, Registry: g.reg})
	Register(g.reg, Deps{Deps: d, Files: catalogfiles.FS})
	return g
}

// session writes the user and the session row an enqueue asks for.
func (g *rig) session() {
	g.t.Helper()
	for _, q := range []string{
		`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`,
		`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
			VALUES (x'01', 'sess', 1, 1, 1, 9999999999, 9999999999, 9999999999, 'ip', 'ua')`,
	} {
		if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(q)
			return err
		}); err != nil {
			g.t.Fatal(err)
		}
	}
}

func admin() actions.Actor {
	return actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
}

func (g *rig) call(name string, in any) (any, error) {
	g.t.Helper()
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), admin(), name, raw, actions.Options{})
	return res.Out, err
}

func (g *rig) must(name string, in any) any {
	g.t.Helper()
	out, err := g.call(name, in)
	if err != nil {
		g.t.Fatalf("%s: %v", name, err)
	}
	return out
}

func (g *rig) account(project string) (s string) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT ifnull(c.account, '') FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ?`, project).Scan(&s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

func (g *rig) refused(name string, in any, want string) {
	g.t.Helper()
	if _, err := g.call(name, in); err == nil || !strings.Contains(err.Error(), want) {
		g.t.Errorf("%s: want a refusal that says %q, got %v", name, want, err)
	}
}

type m = map[string]any

const login = "a-login-password-0044"

func TestInstallMakesPasswordsAndOpensNothing(t *testing.T) {
	g := newRig(t)
	out := g.must("templates.install", m{"template": "umami", "project": "stats"}).(InstallOut)
	if names(out.Services) != "stats/db stats/umami" || out.Account != "unclaimed" || g.account("stats") != "unclaimed" {
		t.Fatalf("%+v", out)
	}
	env := g.must("services.env_get", m{"service": "stats/umami"}).(deploy.EnvGetOut)
	for _, v := range env.Vars {
		if !v.Secret || v.Value != nil {
			t.Errorf("%s is not a secret", v.Name)
		}
	}
	if len(env.Vars) != 3 {
		t.Errorf("variables: %+v", env.Vars)
	}
	for _, s := range []string{"stats/db", "stats/umami"} {
		if so := g.must("services.get", m{"service": s}).(deploy.ServiceOut); so.PublicPort != nil {
			t.Errorf("%s has a public port", s)
		}
	}
	var deploys int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM deploys`).Scan(&deploys); err != nil || deploys != 0 {
		t.Errorf("deploys: %d %v", deploys, err)
	}
	g.refused("templates.install", m{"template": "umami", "project": "stats"}, "exists already")
	// The template's database is one that ServerDock backs up and upgrades.
	var engine, version, db string
	if err := g.st.R.QueryRow(`SELECT d.engine, d.engine_version, d.db_name FROM databases d JOIN services s ON s.id = d.service_id WHERE s.name = 'db'`).Scan(&engine, &version, &db); err != nil ||
		engine != "postgres" || version != "17" || db != "umami" {
		t.Errorf("not registered: %v %s %s %s", err, engine, version, db)
	}
	g.refused("databases.register", m{"service": "stats/db"}, "already")
	g.refused("databases.register", m{"service": "stats/umami"}, "official")
}

func TestInstallWithADomainPutsALoginInFront(t *testing.T) {
	g := newRig(t)
	g.refused("templates.install", m{"template": "vaultwarden", "project": "vw"}, "needs HTTPS")
	g.refused("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com"}, "site login")
	g.refused("templates.install", m{"template": "nothing", "project": "vw"}, "no template")
	var n int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused install made something: %d %v", n, err)
	}
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM domains d JOIN site_logins l ON l.service_id = d.service_id`).Scan(&n); err != nil || n != 1 {
		t.Errorf("a domain with a login: %d %v", n, err)
	}
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE instr(args_json, ?) > 0`, login).Scan(&n); err != nil || n != 0 {
		t.Errorf("the login's password is in the audit log: %d %v", n, err)
	}
}

// Until the first account is claimed nothing opens the app past a login.
func TestAnUnclaimedProjectStaysShut(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	const web = "up/uptime-kuma"
	g.refused("domains.add", m{"service": web, "name": "status.example.com"}, "add a site login")
	g.refused("services.set_public_port", m{"service": web, "public_port": 3001}, "behind a site login")
	g.refused("services.create", m{"project": "up", "name": "extra", "image_ref": "ghcr.io/acme/x:1", "container_port": 80, "public_port": 8080}, "behind a site login")
	g.refused("ports.set", m{"service": web, "proto": "tcp", "public_port": 3002, "container_port": 3002, "public": true}, "past the site login")
	g.refused("compose.deploy", m{"project": "up", "file": "services:\n  a:\n    image: ghcr.io/acme/a:1\n"}, "not claimed")
	g.must("services.set_login", m{"service": web, "username": "owner", "password": login})
	g.refused("ports.set", m{"service": web, "proto": "tcp", "public_port": 3002, "container_port": 3002, "public": true}, "past the site login")
	g.must("domains.add", m{"service": web, "name": "status.example.com"})
	g.refused("services.remove_login", m{"service": web, "username": "owner", "open_site": true}, "last site login stays")
	if got := g.account("up"); got != "unclaimed" {
		t.Fatal(got)
	}
	g.must("templates.claimed", m{"project": "up"})
	if got := g.account("up"); got != "claimed" {
		t.Fatal(got)
	}
	g.must("services.remove_login", m{"service": web, "username": "owner", "open_site": true})
	g.refused("templates.claimed", m{"project": "up"}, "no first account")
}

func TestClaimedClosesSignUp(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.must("templates.claimed", m{"project": "vw"})
	env := g.must("services.env_get", m{"service": "vw/vaultwarden"}).(deploy.EnvGetOut)
	got := map[string]string{}
	for _, v := range env.Vars {
		if v.Value != nil {
			got[v.Name] = *v.Value
		}
	}
	if got["SIGNUPS_ALLOWED"] != "false" || got["DOMAIN"] != "https://vault.example.com" {
		t.Errorf("%v", got)
	}
	g.refused("templates.claimed", m{"project": "none"}, "not installed from a template")
}

func names(s []compose.DeployedService) string {
	out := make([]string, len(s))
	for i, one := range s {
		out[i] = one.Service
	}
	return strings.Join(out, " ")
}

// A deploy of an install takes the tested digest, the app's may move to a new major
// version and the database's may not.
func TestInstallDeploysTheTestedImages(t *testing.T) {
	g := newRig(t)
	g.session()
	out := g.must("templates.install", m{"template": "umami", "project": "stats", "deploy": true}).(InstallOut)
	if len(out.Services) != 2 || out.Services[0].Job == 0 || out.Services[1].Job == 0 || out.Account != "unclaimed" {
		t.Fatalf("%+v", out)
	}
	tmpl, err := Deps{Files: catalogfiles.FS}.find("umami")
	if err != nil {
		t.Fatal(err)
	}
	for i, img := range tmpl.Images {
		var raw string
		if err := g.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE job_id = ?`, out.Services[i].Job).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snap, err := deploy.ParseSnapshot(raw)
		if err != nil || snap.PinDigest != img.Digest || snap.MajorOK != (img.Service == "umami") {
			t.Errorf("%s: %v %+v", img.Service, err, snap)
		}
	}
	var after int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM job_waits WHERE job_id = ? AND after_job_id = ?`, out.Services[1].Job, out.Services[0].Job).Scan(&after); err != nil || after != 1 {
		t.Errorf("the app does not wait for its database: %d %v", after, err)
	}
}

// The deploy an install queued froze the settings from before the claim, so the account is
// claimed only once it is over.
func TestClaimedWaitsForTheDeploy(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login, "deploy": true})
	g.refused("templates.claimed", m{"project": "vw"}, "is being deployed")
	if got := g.account("vw"); got != "unclaimed" {
		t.Fatal(got)
	}
}
