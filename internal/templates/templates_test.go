package templates

import (
	"bytes"
	"context"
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
	Register(g.reg, Deps{Deps: d, Files: catalogfiles.FS})
	return g
}

func admin() actions.Actor {
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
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
	if strings.Join(out.Services, " ") != "stats/db stats/umami" || out.Account != "unclaimed" || g.account("stats") != "unclaimed" {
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
