package templates

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	domainstore "github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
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

// swapFS is the catalog of a rig: a test puts an older one in first.
type swapFS struct{ fs.FS }

type rig struct {
	files *swapFS
	t     *testing.T
	st    *store.Store
	reg   *actions.Registry
	box   *secretbox.Box
	log   *bytes.Buffer
	// password plays the agent's app_password; asked are the requests it got.
	password agentops.AppPasswordResult
	asked    []agentops.AppPasswordArgs
	dies     bool // the process ends while the agent is at it
	deployed func(service int64, status string)
	cf       *cftest.Server // Cloudflare, for create_dns
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st := storetest.Open(t)
	g := &rig{files: &swapFS{folders(t)}, t: t, st: st, log: &bytes.Buffer{}}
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
	g.cf = cftest.New(t)
	g.cf.AddZone(cftest.Zone{ID: "z1", Name: "example.com"})
	g.cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}})
	dns := &deploy.DNS{DB: st, Box: box, Log: log, Now: time.Now, API: g.cf.API(), Install: "1a2b3c4d5e6f7a8b"}
	deploy.RegisterServiceActions(g.reg, deploy.ServiceDeps{DB: st, Routes: routes, DomainStore: domainstore.New(st, box), DNS: dns, Box: box, Jobs: sched, Host: hostFacts{}, ReservedPorts: []int{8443}, Log: log})
	deploy.RegisterEnvActions(g.reg, deploy.EnvDeps{DB: st, Box: box, Log: log})
	g.box = box
	d := compose.Deps{Registry: g.reg, DB: st, Box: box}
	compose.Register(g.reg, d)
	databases.RegisterRegistration(g.reg, databases.Deps{DB: st, Registry: g.reg})
	g.password = agentops.AppPasswordResult{State: agentops.PasswordOurs}
	g.deployed = Register(g.reg, Deps{Deps: d, Files: g.files, Password: func(_ context.Context, a agentops.AppPasswordArgs) (agentops.AppPasswordResult, error) {
		g.asked = append(g.asked, a)
		if g.dies {
			runtime.Goexit()
		}
		return g.password, nil
	}})
	return g
}

// session writes the user and the session row an enqueue asks for.
func (g *rig) session() {
	g.t.Helper()
	for _, q := range []string{
		`INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`,
		`INSERT OR IGNORE INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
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
	if len(env.Vars) != 4 {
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
	list := g.must("templates.list", m{}).(ListOut)
	if len(list.Installed) != 1 || list.Installed[0] != (Installed{Project: "stats", Template: "umami", Version: "2", Account: "unclaimed"}) {
		t.Errorf("installed: %+v", list.Installed)
	}
	g.refused("databases.register", m{"service": "stats/db"}, "already")
	g.refused("databases.register", m{"service": "stats/umami"}, "official")
}

func TestInstallWithADomainPutsALoginInFront(t *testing.T) {
	g := newRig(t)
	g.refused("templates.install", m{"template": "vaultwarden", "project": "vw"}, "needs HTTPS")
	g.refused("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com"}, "site login")
	g.refused("templates.install", m{"template": "nothing", "project": "vw"}, "no template")
	g.refused("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.test", "login_user": "owner", "login_password": login}, "domain name isn't valid")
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
	g.ran("up")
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
	g.ran("vw")
	// The address the person confirmed is not the app's: nothing is closed or claimed.
	g.refused("templates.claimed", m{"project": "vw", "address": "other.example.com"}, "not the one you confirmed")
	if got := g.account("vw"); got != "unclaimed" {
		t.Fatal(got)
	}
	g.must("templates.claimed", m{"project": "vw", "address": "vault.example.com"})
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
	tmpl, err := Deps{Files: folders(t)}.find("umami")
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

// edited is the catalog with some of its files changed.
func edited(t *testing.T, changes ...[3]string) fstest.MapFS {
	t.Helper()
	out := folders(t)
	for _, c := range changes {
		text := string(out[c[0]].Data)
		if !strings.Contains(text, c[1]) {
			t.Fatalf("%s: %q is not there", c[0], c[1])
		}
		out[c[0]] = &fstest.MapFile{Data: []byte(strings.Replace(text, c[1], c[2], 1))}
	}
	return out
}

func (g *rig) secrets(service string) map[string]string {
	g.t.Helper()
	var id int64
	project, name, _ := strings.Cut(service, "/")
	if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	env, _, err := deploy.Current(context.Background(), g.st, g.box, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return env
}

// An update takes the new version's images, keeps the passwords and asks for the digest.
func TestUpdateKeepsThePasswordsAndTakesTheTestedImage(t *testing.T) {
	g := newRig(t)
	g.session()
	g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `version  = "2"`, `version  = "1"`},
		[3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	before := g.secrets("stats/umami")
	g.files.FS = folders(t)
	g.refused("templates.update_check", m{"project": "stats"}, "claim it")
	g.claim("stats", "umami")

	status := g.must("templates.status", m{"project": "stats"}).(StatusOut)
	if status.Installed != "1" || status.Available != "2" || strings.Join(status.Databases, " ") != "stats/db" {
		t.Fatalf("%+v", status)
	}
	check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	if !check.OK || check.Refused != "" {
		t.Fatalf("%+v", check)
	}
	var changed []string
	for _, s := range check.Services {
		for _, c := range s.Changes {
			changed = append(changed, s.Service+" "+c.Setting+" "+c.Kind)
		}
	}
	if strings.Join(changed, ",") != "stats/umami image change" {
		t.Errorf("changes: %v", changed)
	}
	g.refused("templates.update", m{"project": "stats"}, "check the update first")
	g.refused("templates.update", m{"project": "stats", "digest": "stale"}, "check again")
	out := g.must("templates.update", m{"project": "stats", "digest": check.Digest, "deploy": true}).(UpdateOut)
	var raw string
	var job int64
	for _, s := range out.Services {
		if s.Service == "stats/umami" {
			job = s.Job
		}
	}
	if err := g.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE job_id = ?`, job).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	snap, err := deploy.ParseSnapshot(raw)
	if err != nil || snap.ImageRef != "ghcr.io/umami-software/umami:3.5.1" || snap.PinDigest == "" || !snap.MajorOK {
		t.Fatalf("%v %+v", err, snap)
	}
	after := g.secrets("stats/umami")
	for _, name := range []string{"APP_SECRET", "TWO_FACTOR_ENCRYPTION_KEY", "DATABASE_URL"} {
		if before[name] == "" || after[name] != before[name] {
			t.Errorf("%s changed", name)
		}
	}
	if got := g.account("stats"); got != "claimed" {
		t.Errorf("account: %s", got)
	}
	if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); got.Installed != "2" {
		t.Errorf("%+v", got)
	}
}

// A database never moves to another major version through a template.
func TestUpdateRefusesANewDatabaseMajorVersion(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.claim("stats", "umami")
	g.files.FS = edited(t, [3]string{"umami/compose.yaml", "postgres:17.11-alpine", "postgres:18.7-alpine"},
		[3]string{"images.lock", "[images]", "[images]\n\"postgres:18.7-alpine\" = \"sha256:" + strings.Repeat("0", 64) + "\""})
	check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	if !strings.Contains(check.Refused, "databases.upgrade") {
		t.Fatalf("%+v", check)
	}
	g.refused("templates.update", m{"project": "stats", "digest": check.Digest}, "databases.upgrade")
	var image string
	if err := g.st.R.QueryRow(`SELECT image_ref FROM services WHERE name = 'db'`).Scan(&image); err != nil || image != "postgres:17.11-alpine" {
		t.Fatal(image, err)
	}
}

// Every template installs, deploys and has its databases recorded.
func TestEveryTemplateInstalls(t *testing.T) {
	g := newRig(t)
	g.session()
	all, err := Catalog(g.files)
	if err != nil {
		t.Fatal(err)
	}
	for _, tmpl := range all {
		in := m{"template": tmpl.ID, "project": tmpl.ID, "deploy": true}
		if tmpl.Needs.HTTPS {
			in["domain"] = tmpl.ID + ".example.com"
			if tmpl.FirstAccount.Kind != AccountGenerated {
				in["login_user"], in["login_password"] = "owner", login
			}
		}
		res, err := g.call("templates.install", in)
		if err != nil {
			t.Errorf("%s: %v", tmpl.ID, err)
			continue
		}
		for _, s := range res.(InstallOut).Services {
			if s.Job == 0 {
				t.Errorf("%s: %s was not deployed: %s", tmpl.ID, s.Service, s.Note)
			}
		}
		var n int
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, tmpl.ID).Scan(&n); err != nil || n != len(tmpl.Databases) {
			t.Errorf("%s: %d databases recorded, %v", tmpl.ID, n, err)
		}
	}
}

// Security M1: an install that breaks off leaves nothing open.
func TestAnInstallThatBreaksOffStaysShut(t *testing.T) {
	shut := func(t *testing.T, g *rig, project, web string) {
		t.Helper()
		if got := g.account(project); got != "unclaimed" {
			t.Errorf("account %q, want unclaimed", got)
		}
		g.refused("domains.add", m{"service": project + "/" + web, "name": "app.example.com"}, "not claimed")
	}
	t.Run("the browser leaves", func(t *testing.T) {
		g := newRig(t)
		g.session()
		ctx, cancel := context.WithCancel(context.Background())
		// Gone as soon as the first service is made: the rest runs on.
		g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
			if name == "services.create" {
				cancel()
			}
			return nil
		})
		raw, _ := json.Marshal(m{"template": "wordpress", "project": "blog", "deploy": true})
		res, err := g.reg.Invoke(ctx, admin(), "templates.install", raw, actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if out := res.Out.(InstallOut); out.Account != "unclaimed" {
			t.Errorf("install: %+v", out)
		}
		shut(t, g, "blog", "wordpress")
		var databases int
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM databases`).Scan(&databases); err != nil || databases != 1 {
			t.Errorf("databases recorded: %d %v", databases, err)
		}
	})
	t.Run("the database cannot be recorded", func(t *testing.T) {
		g := newRig(t)
		g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
			if name == "databases.register" {
				return actions.Conflict("no")
			}
			return nil
		})
		g.refused("templates.install", m{"template": "wordpress", "project": "blog"}, "could not be recorded")
		shut(t, g, "blog", "wordpress")
	})
	t.Run("an install that was refused can be tried again", func(t *testing.T) {
		g := newRig(t)
		fail := true
		g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
			if name == "services.create" && fail {
				return actions.Conflict("no")
			}
			return nil
		})
		g.refused("templates.install", m{"template": "wordpress", "project": "blog"}, "no")
		fail = false
		g.must("templates.install", m{"template": "wordpress", "project": "blog"})
	})
	t.Run("a row with no mark", func(t *testing.T) {
		g := newRig(t)
		g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
		if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE compose_stacks SET account = NULL`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		g.refused("domains.add", m{"service": "up/uptime-kuma", "name": "app.example.com"}, "not claimed")
		if list := g.must("templates.list", m{}).(ListOut); list.Installed[0].Account != "unclaimed" {
			t.Errorf("installed: %+v", list.Installed)
		}
	})
}

// Systems M1: a process that dies at any step of an install leaves nothing open, and the
// database's record is there before its first deploy.
func TestAnInstallKilledAtEveryStepStaysShut(t *testing.T) {
	for _, template := range []string{"wordpress", "umami", "uptime-kuma"} {
		for kill := 1; ; kill++ {
			g := newRig(t)
			g.session()
			steps, dead := 0, false
			g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
				if name != "templates.install" && !dead {
					if steps++; steps == kill {
						dead = true
						runtime.Goexit()
					}
				}
				return nil
			})
			done := make(chan struct{})
			finished := false
			go func() {
				defer close(done)
				in := m{"template": template, "project": "app", "deploy": true}
				if template != "umami" {
					maps.Copy(in, m{"domain": "app.example.com", "login_user": "owner", "login_password": login})
				}
				g.call("templates.install", in)
				finished = true
			}()
			<-done
			var services []string
			rows, err := g.st.R.Query(`SELECT s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'app'`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatal(err)
				}
				services = append(services, name)
			}
			rows.Close()
			if finished {
				var first string
				if err := g.st.R.QueryRow(`SELECT ifnull(json_extract(d.snapshot_json, '$.health.timeout_s'), 0) FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = 'db'`).Scan(&first); err == nil && first != "600" {
					t.Errorf("%s: the database's first deploy waits %s s, want 600", template, first)
				}
				break
			}
			if len(services) == 0 {
				continue // nothing of it exists
			}
			if got := g.account("app"); got != "unclaimed" {
				t.Errorf("%s, killed at step %d: account %q", template, kill, got)
			}
			var logins int
			if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM site_logins`).Scan(&logins); err != nil {
				t.Fatal(err)
			}
			if logins == 0 {
				for _, s := range services {
					g.refused("domains.add", m{"service": "app/" + s, "name": "other.example.com"}, "not claimed")
				}
			}
		}
	}
}

// ran plays the deploys of a project that are waiting (and queues one for a service that
// never had any) as far as "live".
func (g *rig) ran(project string) {
	g.t.Helper()
	g.session()
	rows, err := g.st.R.Query(`SELECT s.name, EXISTS(SELECT 1 FROM deploys d WHERE d.service_id = s.id) FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
	if err != nil {
		g.t.Fatal(err)
	}
	var never []string
	for rows.Next() {
		var name string
		var has bool
		if err := rows.Scan(&name, &has); err != nil {
			g.t.Fatal(err)
		}
		if !has {
			never = append(never, name)
		}
	}
	rows.Close()
	for _, name := range never {
		g.must("services.deploy", m{"service": project + "/" + name})
	}
	g.exec(`UPDATE deploys SET status = 'succeeded', committed_at = 1, image_id = 'sha256:` + strings.Repeat("a", 64) + `' WHERE status IN ('queued', 'running')`)
	g.exec(`UPDATE services SET active_deploy_id = (SELECT max(id) FROM deploys d WHERE d.service_id = services.id AND d.status = 'succeeded')`)
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(q, args...)
		return err
	}); err != nil {
		g.t.Fatal(err)
	}
}

// live gives the live deploys what the pipeline records of a running container.
func (g *rig) live(project string) {
	g.t.Helper()
	g.exec(`UPDATE deploys SET ip = '10.250.7.' || (id + 10) WHERE ip IS NULL AND status = 'succeeded'`)
}

// ready gives the app what a claim needs: a login, an address and a live deploy.
func (g *rig) ready(project, web string) {
	g.t.Helper()
	g.must("services.set_login", m{"service": project + "/" + web, "username": "owner", "password": login})
	g.must("domains.add", m{"service": project + "/" + web, "name": project + ".example.com"})
	g.ran(project)
}

// claim is the whole claim: the press, and the deploy it queues succeeding. Umami has no
// press: ServerDock changes its password.
func (g *rig) claim(project, web string) {
	g.t.Helper()
	if web == "umami" {
		g.ran(project)
		g.live(project)
		g.must("templates.claimed", m{"project": project})
		return
	}
	g.ready(project, web)
	g.must("templates.claimed", m{"project": project})
	g.ran(project)
	g.must("templates.status", m{"project": project})
	if got := g.account(project); got != "claimed" {
		g.t.Fatalf("%s: %s", project, got)
	}
}

// Security S2, systems S2: nothing is claimed before the app ran and had an address, and a
// claim holds nothing open until its deploy is live.
func TestAClaimHoldsUntilItIsLive(t *testing.T) {
	g := newRig(t)
	g.session()
	const web = "vw/vaultwarden"
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.refused("templates.claimed", m{"project": "vw"}, "has never run")
	g.ran("vw")
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	g.ran("up")
	g.refused("templates.claimed", m{"project": "up"}, "add a domain first")
	open := m{"service": web, "username": "owner", "open_site": true}

	if out := g.must("templates.claimed", m{"project": "vw"}).(ClaimedOut); out.Account != accountClosing || len(out.Changed) != 1 {
		t.Fatalf("%+v", out)
	}
	g.refused("services.remove_login", open, "last site login stays")
	g.refused("templates.claimed", m{"project": "vw"}, "is being deployed")
	// The deploy fails: still closing, still shut, and pressing again queues it again.
	g.exec(`UPDATE deploys SET status = 'failed' WHERE status = 'queued'`)
	if got := g.must("templates.status", m{"project": "vw"}).(StatusOut); got.Account != accountClosing {
		t.Fatalf("%+v", got)
	}
	g.refused("services.remove_login", open, "last site login stays")
	if got := g.must("templates.status", m{"project": "vw"}).(StatusOut).States; len(got) != 1 || got[0] != (ServiceState{Service: web, Deploy: "failed", Live: true, Domain: "vault.example.com", Login: "owner"}) {
		t.Errorf("%+v", got)
	}
	if out := g.must("templates.claimed", m{"project": "vw"}).(ClaimedOut); out.Account != accountClosing || len(out.Changed) != 1 {
		t.Fatalf("%+v", out)
	}
	g.ran("vw")
	g.must("services.remove_login", open)
	if got := g.account("vw"); got != "claimed" {
		t.Fatal(got)
	}
	// Security S3: the first deploy ran with sign-up open.
	g.refused("services.rollback", m{"service": web, "to": 1}, "sign-up open")
	g.must("services.set_login", m{"service": web, "username": "owner", "password": login})
	g.must("services.rollback", m{"service": web, "to": 1})
}

// Systems M2: without the variable there is nothing to close, and nothing is marked.
func TestAClaimRefusesAMissingVariable(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.ran("vw")
	env := g.must("services.env_get", m{"service": "vw/vaultwarden"}).(deploy.EnvGetOut)
	g.must("services.env_set", deploy.EnvSetIn{Service: "vw/vaultwarden", BaseVersion: env.Version, Vars: []deploy.EnvVarIn{{Name: "DOMAIN", Value: "https://vw.example.com"}}})
	g.refused("templates.claimed", m{"project": "vw"}, "has no variable SIGNUPS_ALLOWED")
	if got := g.account("vw"); got != "unclaimed" {
		t.Fatal(got)
	}
}

// Systems S5: a template that left the catalog can still be claimed, and says what it cannot do.
func TestAClaimOfATemplateThatLeftTheCatalog(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	g.files.FS = edited(t, [3]string{"uptime-kuma/template.toml", `name`, `name`})
	g.exec(`UPDATE compose_stacks SET template = 'gone'`)
	out := g.must("templates.claimed", m{"project": "up"}).(ClaimedOut)
	if !strings.Contains(out.Notice, "no longer has the template") || g.account("up") != "claimed" {
		t.Errorf("%+v", out)
	}
}

// Security S4: whatever the new version calls the variable, a claimed project gets the
// value the claim writes.
func TestAnUpdateDoesNotReopenSignUp(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.ran("vw")
	g.must("templates.claimed", m{"project": "vw"})
	g.ran("vw")
	g.must("templates.status", m{"project": "vw"}) // the claim is complete: the deploy is live
	g.files.FS = edited(t, [3]string{"vaultwarden/compose.yaml", "SIGNUPS_ALLOWED: ${", "SIGNUPS: ${"},
		[3]string{"vaultwarden/template.toml", `variable = "SIGNUPS_ALLOWED"`, `variable = "SIGNUPS"`},
		[3]string{"vaultwarden/template.toml", `version  = "1"`, `version  = "2"`})
	check := g.must("templates.update_check", m{"project": "vw"}).(UpdateCheckOut)
	if !check.OK {
		t.Fatalf("%+v", check)
	}
	g.must("templates.update", m{"project": "vw", "digest": check.Digest, "choices": []compose.Choice{{Service: "vaultwarden", Setting: "env.SIGNUPS_ALLOWED", Use: compose.UseKeep}}})
	if got := g.secrets("vw/vaultwarden")["SIGNUPS"]; got != "false" {
		t.Errorf("SIGNUPS = %q", got)
	}
}

// A then variable the file does not take from a [[variable]] cannot be followed.
func TestAThenVariableComesFromAVariable(t *testing.T) {
	files := edited(t, [3]string{"vaultwarden/compose.yaml", "${SIGNUPS_ALLOWED}", `"true"`},
		[3]string{"vaultwarden/template.toml", "name    = \"SIGNUPS_ALLOWED\"\ndefault = \"true\"", "name    = \"UNUSED\"\ndefault = \"true\""})
	if _, err := Catalog(files); err == nil {
		t.Error("accepted")
	}
}

// Systems S3: an update never goes back to an older image.
func TestAnUpdateNeverGoesBack(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.claim("stats", "umami")
	g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
	check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	if !strings.Contains(check.Refused, "never goes back") {
		t.Errorf("%q", check.Refused)
	}
}

// Security S1: every action whose input can publish an app is judged by the guard, or is
// listed here with the reason it need not be.
func TestEveryPublishingInputIsGuarded(t *testing.T) {
	exempt := map[string]string{
		"databases.open_access": "a database, not the app: every opening first makes a live check of the running database (a wrong password is refused, the stored one works, no open access rule), then TLS and a list of addresses, by a signed-in administrator with a fresh code",
		"guard.unban":           "the domain says where an address is banned",
		"panel.set_domain":      "the panel's own domain",
		"ports.activity":        "reads",
		"ports.close":           "closes",
		"ports.confirm":         "keeps a port ports.set opened, which is refused",
		"templates.install":     "only into a new project, behind its own login",
	}
	raw, err := os.ReadFile("../../docs/api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]struct {
			Post struct {
				RequestBody struct {
					Content map[string]struct {
						Schema struct {
							Ref        string         `json:"$ref"`
							Properties map[string]any `json:"properties"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
			} `json:"post"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for path, p := range doc.Paths {
		name := path[strings.LastIndex(path, "/")+1:]
		s := p.Post.RequestBody.Content["application/json"].Schema
		props := s.Properties
		if s.Ref != "" {
			props = doc.Components.Schemas[s.Ref[strings.LastIndex(s.Ref, "/")+1:]].Properties
		}
		for _, field := range []string{"domain", "public_port", "public"} {
			if _, ok := props[field]; !ok {
				continue
			}
			seen++
			if !guarded[name] && exempt[name] == "" {
				t.Errorf("%s takes %q and the guard does not judge it", name, field)
			}
		}
	}
	// domains.add and domains.move take a name: the guard lists them itself.
	if seen < 5 {
		t.Fatalf("only %d publishing fields found: is the schema read right?", seen)
	}
}

// Systems S4: an update that stops half way still shows the old version, and can be repeated.
func TestAHalfAppliedUpdateKeepsTheOldVersion(t *testing.T) {
	g := newRig(t)
	g.session()
	g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `version  = "2"`, `version  = "1"`},
		[3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.claim("stats", "umami")
	g.files.FS = folders(t)
	check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if name == "services.update" {
			return actions.Conflict("no")
		}
		return nil
	})
	g.refused("templates.update", m{"project": "stats", "digest": check.Digest}, "no")
	if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); got.Installed != "1" {
		t.Errorf("%+v", got)
	}
}

// databases.register judges again, in its transaction, what it judged: nothing that changed
// in between, is open, or runs something else is recorded.
func TestRegisterJudgesWhatIsThere(t *testing.T) {
	const db = "p/db"
	make := func(t *testing.T) *rig {
		g := newRig(t)
		g.session()
		g.must("services.create", m{"project": "p", "name": "db", "image_ref": "postgres:17.11-alpine", "container_port": 5432,
			"env": []m{{"name": "POSTGRES_PASSWORD", "value": login, "secret": true}}})
		g.exec(`INSERT INTO service_volumes(service_id, kind, name, target, created_at) SELECT id, 'volume', 'data', '/var/lib/postgresql/data', 'now' FROM services`)
		return g
	}
	t.Run("as it is", func(t *testing.T) {
		g := make(t)
		g.must("databases.register", m{"service": db})
		g.refused("services.set_run_options", m{"service": db, "run": m{"user": "0"}}, "is a database")
	})
	for name, c := range map[string]struct{ sql, want string }{
		"an open port": {`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, public, created_at, updated_at) SELECT id, 'tcp', 15432, 5432, 'plain', 1, 1, 1 FROM services`, "open port"},
	} {
		t.Run(name, func(t *testing.T) {
			g := make(t)
			g.exec(c.sql)
			g.refused("databases.register", m{"service": db}, c.want)
		})
	}
	t.Run("a domain", func(t *testing.T) {
		g := make(t)
		g.must("domains.add", m{"service": db, "name": "db.example.com"})
		g.refused("databases.register", m{"service": db}, "has a domain")
	})
	t.Run("another server", func(t *testing.T) {
		g := make(t)
		g.exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'now', 'now')`)
		g.exec(`DROP TRIGGER projects_server_fixed`)
		g.exec(`UPDATE projects SET server_name = 'far'`)
		g.refused("databases.register", m{"service": db}, "this server only")
	})
	t.Run("another version runs", func(t *testing.T) {
		g := make(t)
		g.exec(`DROP TRIGGER deploys_snapshot_immutable`)
		g.ran("p")
		g.exec(`UPDATE deploys SET snapshot_json = json_set(snapshot_json, '$.image_ref', 'postgres:18.1-alpine')`)
		g.refused("databases.register", m{"service": db}, "runs another version")
	})
	t.Run("another version waits", func(t *testing.T) {
		g := make(t)
		g.exec(`DROP TRIGGER deploys_snapshot_immutable`)
		g.must("services.deploy", m{"service": db})
		g.exec(`UPDATE deploys SET snapshot_json = json_set(snapshot_json, '$.image_ref', 'postgres:18.1-alpine')`)
		g.refused("databases.register", m{"service": db}, "is being deployed")
	})
	for name, change := range map[string]string{
		"the image":  `UPDATE services SET image_ref = 'postgres:17.5-alpine'`,
		"a port":     `UPDATE services SET public_port = 15432`,
		"the copies": `UPDATE services SET replicas = 2`,
	} {
		t.Run(name+" changes meanwhile", func(t *testing.T) {
			g := make(t)
			// A registry that passes the two reads on, and makes the change between the look
			// and the record.
			al, err := audit.New(g.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			proxy := actions.New(al, slog.New(slog.NewTextHandler(io.Discard, nil)))
			actions.Register(proxy, actions.Def[deploy.ServiceRefIn, deploy.ServiceOut]{
				Name: "services.get", Summary: "x", Risk: actions.RiskRead, Scope: actions.ScopeRead,
				Execute: func(_ context.Context, _ actions.Call, in deploy.ServiceRefIn) (deploy.ServiceOut, error) {
					return g.must("services.get", in).(deploy.ServiceOut), nil
				},
			})
			actions.Register(proxy, actions.Def[deploy.ServiceRefIn, deploy.EnvGetOut]{
				Name: "services.env_get", Summary: "x", Risk: actions.RiskRead, Scope: actions.ScopeRead,
				Execute: func(_ context.Context, _ actions.Call, in deploy.ServiceRefIn) (deploy.EnvGetOut, error) {
					out := g.must("services.env_get", in).(deploy.EnvGetOut)
					g.exec(change)
					return out, nil
				},
			})
			databases.RegisterRegistration(proxy, databases.Deps{DB: g.st, Registry: proxy})
			_, err = proxy.Invoke(context.Background(), admin(), "databases.register", []byte(`{"service":"p/db"}`), actions.Options{})
			if err == nil || !strings.Contains(err.Error(), "changed while it was being checked") {
				t.Error(err)
			}
		})
	}
	t.Run("its own config file", func(t *testing.T) {
		g := make(t)
		g.must("services.files_set", m{"service": db, "base_version": 0, "files": []m{{"path": "/etc/postgresql/open.conf", "content": "x"}}})
		g.refused("databases.register", m{"service": db}, "config files")
	})
}

// Accessibility MUST 1: what an unfinished install left out is said.
func TestTheStatusSaysWhatIsMissing(t *testing.T) {
	g := newRig(t)
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if name == "databases.register" {
			return actions.Conflict("no")
		}
		return nil
	})
	_, err := g.call("templates.install", m{"template": "wordpress", "project": "blog"})
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "install_unfinished" {
		t.Fatalf("%v", err)
	}
	got := g.must("templates.status", m{"project": "blog"}).(StatusOut)
	if len(got.Missing) != 1 || !strings.Contains(got.Missing[0], "blog/db is not recorded") || got.ClosesSignup || len(got.States) != 2 || got.States[0].Deploy != "none" {
		t.Errorf("%+v", got)
	}
}

// An app with a published password: nothing is published until ServerDock changed it and
// proved it, and whatever stops that leaves it shut.
func TestAPublishedPasswordIsChangedBeforeAnAddress(t *testing.T) {
	defer func(was time.Duration) { passwordPause = was }(passwordPause)
	passwordPause = 0 // the presses here follow each other at once
	g := newRig(t)
	g.session()
	g.refused("templates.install", m{"template": "umami", "project": "stats", "domain": "stats.example.com"}, "published password")
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	const web = "stats/umami"
	shut := func() {
		t.Helper()
		if got := g.account("stats"); got != "unclaimed" {
			t.Fatal(got)
		}
		g.must("services.set_login", m{"service": web, "username": "owner", "password": login})
		g.refused("domains.add", m{"service": web, "name": "stats.example.com"}, "published password")
		g.refused("services.set_public_port", m{"service": web, "public_port": 3000}, "published password")
		g.refused("ports.set", m{"service": web, "proto": "tcp", "public_port": 3002, "container_port": 3000, "public": true}, "published password")
	}
	status := func() StatusOut { return g.must("templates.status", m{"project": "stats"}).(StatusOut) }
	shut()
	g.refused("templates.claimed", m{"project": "stats"}, "not running yet")
	g.ran("stats")
	g.live("stats")
	for state, want := range map[string]string{agentops.PasswordOther: "neither the published one", agentops.PasswordUnclear: "nothing is proven"} {
		g.password = agentops.AppPasswordResult{State: state, Err: "why"}
		g.refused("templates.claimed", m{"project": "stats"}, want)
		shut()
		if got := status(); got.PasswordStep != stepTodo || !strings.Contains(got.PasswordNote, want) {
			t.Errorf("%+v", got)
		}
	}
	g.password = agentops.AppPasswordResult{State: agentops.PasswordOurs}
	// The process dies with the password already changed: the mark stays, and the repeat,
	// which finds ours signing in, finishes.
	g.dies = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.call("templates.claimed", m{"project": "stats"})
	}()
	<-done
	shut()
	g.dies = false
	g.must("templates.claimed", m{"project": "stats"})
	if got := status(); got.Account != "claimed" || got.PasswordStep != "" {
		t.Fatalf("%+v", got)
	}
	last := g.asked[len(g.asked)-1]
	if last.Recipe != "umami" || last.Password != g.secrets(web)["SERVERDOCK_ADMIN_PASSWORD"] || len(last.Password) < 24 || !strings.HasSuffix(last.Target, ":3000") {
		t.Errorf("asked %s %s", last.Recipe, last.Target)
	}
	if strings.Contains(g.log.String(), last.Password) {
		t.Error("the password was logged")
	}
	g.must("domains.add", m{"service": web, "name": "stats.example.com"})

	// Old data can hold the published password again.
	err := Deps{Deps: compose.Deps{DB: g.st}, Files: g.files}.recipeGuard(context.Background(), "backups.restore", "stats", false)
	if err == nil || !strings.Contains(err.Error(), "remove the project's domain") {
		t.Error(err)
	}
}

// The first healthy deploy starts the change by itself, once; a restore asks for it again.
func TestAHealthyDeployChangesThePassword(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.ran("stats")
	g.live("stats")
	var web int64
	if err := g.st.R.QueryRow(`SELECT s.id FROM services s WHERE s.name = 'umami'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	g.deployed(web, "failed")
	g.deployed(web, "succeeded")
	for end := time.Now().Add(10 * time.Second); g.account("stats") != "claimed"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not claimed")
		}
	}
	d := Deps{Deps: compose.Deps{DB: g.st}, Files: g.files}
	if err := d.recipeGuard(context.Background(), "volumes.restore", "stats", false); err != nil {
		t.Fatal(err)
	}
	if got := g.account("stats"); got != "unclaimed" {
		t.Errorf("after a restore: %s", got)
	}
}

func TestResetsOfACopy(t *testing.T) {
	resets := Resets(folders(t))
	if got := resets("vaultwarden")["vaultwarden"]["SIGNUPS_ALLOWED"]; got != "true" {
		t.Errorf("%q", got)
	}
	if got := resets("wordpress"); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// A tag that was built again is a changed image: the update deploys it, though no setting
// differs.
func TestAnUpdateDeploysARebuiltImage(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "listmonk", "project": "mail", "deploy": true})
	g.ran("mail")
	tmpl, err := Deps{Files: folders(t)}.find("listmonk")
	if err != nil {
		t.Fatal(err)
	}
	var old string
	for _, img := range tmpl.Images {
		g.exec(`UPDATE deploys SET repo_digest = ? WHERE service_id = (SELECT id FROM services WHERE name = ?)`, "x@"+img.Digest, img.Service)
		if img.Service == tmpl.Web.Service {
			old = img.Digest
		}
	}
	if got := g.must("templates.update_check", m{"project": "mail"}).(UpdateCheckOut); len(got.NewImages) != 0 {
		t.Fatalf("%v", got.NewImages)
	}
	rebuilt := "sha256:" + strings.Repeat("1", 64)
	g.files.FS = edited(t, [3]string{"images.lock", old, rebuilt})
	check := g.must("templates.update_check", m{"project": "mail"}).(UpdateCheckOut)
	if strings.Join(check.NewImages, " ") != "mail/"+tmpl.Web.Service {
		t.Fatalf("%v", check.NewImages)
	}
	out := g.must("templates.update", m{"project": "mail", "digest": check.Digest, "deploy": true}).(UpdateOut)
	var job int64
	for _, s := range out.Services {
		if s.Job != 0 {
			job = s.Job
		}
	}
	if !strings.Contains(out.Notice, "Another tested build") {
		t.Errorf("notice: %s", out.Notice)
	}
	var pin string
	if err := g.st.R.QueryRow(`SELECT json_extract(snapshot_json, '$.pin_digest') FROM deploys WHERE job_id = ?`, job).Scan(&pin); err != nil || pin != rebuilt {
		t.Errorf("%q %v %+v", pin, err, out)
	}
}

// Systems, "kill at every action" for an update: whatever it stops at, running it again
// finishes it.
func TestAnUpdateKilledAtEveryStepCanBeRepeated(t *testing.T) {
	for kill := 1; ; kill++ {
		g := newRig(t)
		g.session()
		g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `version  = "2"`, `version  = "1"`},
			[3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
		g.must("templates.install", m{"template": "umami", "project": "stats"})
		g.claim("stats", "umami")
		g.files.FS = folders(t)
		before := g.secrets("stats/umami")
		check := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
		steps, dead := 0, false
		g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
			if name != "templates.update" && !dead {
				if steps++; steps == kill {
					dead = true
					runtime.Goexit()
				}
			}
			return nil
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			g.call("templates.update", m{"project": "stats", "digest": check.Digest, "deploy": true})
		}()
		<-done
		if !dead {
			if kill == 1 {
				t.Fatal("nothing was killed")
			}
			return
		}
		again := g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
		if !again.OK || again.Refused != "" {
			t.Fatalf("killed at %d: %+v", kill, again)
		}
		g.must("templates.update", m{"project": "stats", "digest": again.Digest, "deploy": true})
		if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); got.Installed != "2" || got.Account != "claimed" {
			t.Errorf("killed at %d: %+v", kill, got)
		}
		var image string
		if err := g.st.R.QueryRow(`SELECT image_ref FROM services WHERE name = 'umami'`).Scan(&image); err != nil || !strings.HasSuffix(image, ":3.5.1") {
			t.Errorf("killed at %d: %s %v", kill, image, err)
		}
		var newest, pin string
		if err := g.st.R.QueryRow(`SELECT json_extract(x.snapshot_json, '$.image_ref'), ifnull(json_extract(x.snapshot_json, '$.pin_digest'), '') FROM deploys x
			JOIN services s ON s.id = x.service_id WHERE s.name = 'umami' ORDER BY x.number DESC LIMIT 1`).Scan(&newest, &pin); err != nil || !strings.HasSuffix(newest, ":3.5.1") || pin == "" {
			t.Errorf("killed at %d: the newest deploy: %s %q %v", kill, newest, pin, err)
		}
		if after := g.secrets("stats/umami"); !maps.Equal(after, before) {
			t.Errorf("killed at %d: the passwords changed", kill)
		}
	}
}

// Breaks the earlier tests did not notice (code review): a claim.
func TestClaimDetails(t *testing.T) {
	vw := func(t *testing.T) *rig {
		g := newRig(t)
		g.session()
		g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
		g.ran("vw")
		return g
	}
	t.Run("a redeploy that is refused is said", func(t *testing.T) {
		g := vw(t)
		g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
			if name == "services.redeploy" {
				return actions.Conflict("no redeploy")
			}
			return nil
		})
		g.refused("templates.claimed", m{"project": "vw"}, "no redeploy")
	})
	t.Run("a running deploy is waited for", func(t *testing.T) {
		g := vw(t)
		g.must("services.deploy", m{"service": "vw/vaultwarden"})
		g.exec(`UPDATE deploys SET status = 'running' WHERE status = 'queued'`)
		g.refused("templates.claimed", m{"project": "vw"}, "is being deployed")
	})
	t.Run("the other variables stay as they are", func(t *testing.T) {
		g := vw(t)
		env := g.must("services.env_get", m{"service": "vw/vaultwarden"}).(deploy.EnvGetOut)
		g.must("services.env_set", deploy.EnvSetIn{Service: "vw/vaultwarden", BaseVersion: env.Version, Vars: []deploy.EnvVarIn{
			{Name: "DOMAIN", Value: "https://vault.example.com"}, {Name: "SIGNUPS_ALLOWED", Value: "true"}, {Name: "SMTP_PASSWORD", Value: "kept-as-it-was", Secret: true}}})
		g.ran("vw")
		g.must("templates.claimed", m{"project": "vw"})
		if got := g.secrets("vw/vaultwarden"); got["SMTP_PASSWORD"] != "kept-as-it-was" || got["DOMAIN"] != "https://vault.example.com" || got["SIGNUPS_ALLOWED"] != "false" {
			t.Errorf("%d variables", len(got))
		}
	})
}

// The guard: a moved domain is judged, and a login of another service does not count.
func TestGuardOfOtherServices(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	g.must("services.create", m{"project": "up", "name": "extra", "image_ref": "ghcr.io/acme/x:1", "container_port": 80})
	g.must("services.create", m{"project": "other", "name": "web", "image_ref": "ghcr.io/acme/x:1", "container_port": 80})
	g.must("domains.add", m{"service": "other/web", "name": "x.example.com"})
	g.must("services.set_login", m{"service": "up/extra", "username": "owner", "password": login})
	g.refused("domains.add", m{"service": "up/uptime-kuma", "name": "up.example.com"}, "add a site login")
	g.refused("domains.move", m{"service": "up/uptime-kuma", "name": "x.example.com"}, "add a site login")
}

// Breaks the earlier tests did not notice: an update.
func TestUpdateDetails(t *testing.T) {
	old := func(t *testing.T) *rig {
		g := newRig(t)
		g.session()
		g.files.FS = edited(t, [3]string{"umami/compose.yaml", "umami:3.5.1", "umami:3.4.1"}, [3]string{"umami/template.toml", `version  = "2"`, `version  = "1"`},
			[3]string{"umami/template.toml", `umami = "3.4.1"`, `umami = "3.5.1"`})
		g.must("templates.install", m{"template": "umami", "project": "stats"})
		g.claim("stats", "umami")
		g.files.FS = folders(t)
		return g
	}
	newer := func(t *testing.T) fstest.MapFS {
		return edited(t, [3]string{"umami/compose.yaml", "postgres:17.11-alpine", "postgres:18.7-alpine"},
			[3]string{"images.lock", "[images]", "[images]\n\"postgres:18.7-alpine\" = \"sha256:" + strings.Repeat("0", 64) + "\""})
	}
	check := func(g *rig) UpdateCheckOut {
		return g.must("templates.update_check", m{"project": "stats"}).(UpdateCheckOut)
	}
	t.Run("the recorded version counts, not the image's", func(t *testing.T) {
		g := old(t)
		g.files.FS = newer(t)
		g.exec(`UPDATE databases SET engine_version = '18'`)
		if got := check(g); got.Refused != "" {
			t.Errorf("%q", got.Refused)
		}
	})
	t.Run("a database nobody recorded is judged", func(t *testing.T) {
		g := old(t)
		g.files.FS = newer(t)
		g.exec(`DELETE FROM databases`)
		if got := check(g); !strings.Contains(got.Refused, "major version") {
			t.Errorf("%q", got.Refused)
		}
	})
	t.Run("a database image changed by hand", func(t *testing.T) {
		g := old(t)
		g.files.FS = newer(t)
		g.exec(`UPDATE services SET image_ref = 'postgres:17.5-alpine' WHERE name = 'db'`)
		g.exec(`UPDATE databases SET engine_version = '17'`)
		// Unanswered it is a conflict, not the file's; answered "file" it moves the major version.
		got := check(g)
		if got.Refused != "" {
			t.Errorf("unanswered: %q", got.Refused)
		}
		file := []compose.Choice{{Service: "db", Setting: "image", Use: compose.UseFile}}
		g.refused("templates.update", m{"project": "stats", "digest": got.Digest, "choices": file}, "major version")
	})
	t.Run("an image the person keeps", func(t *testing.T) {
		g := old(t)
		g.exec(`UPDATE services SET image_ref = 'ghcr.io/umami-software/umami:3.3.0' WHERE name = 'umami'`)
		got := check(g)
		keep := []compose.Choice{{Service: "umami", Setting: "image", Use: compose.UseKeep}}
		g.must("templates.update", m{"project": "stats", "digest": got.Digest, "choices": keep})
		var image string
		if err := g.st.R.QueryRow(`SELECT image_ref FROM services WHERE name = 'umami'`).Scan(&image); err != nil || !strings.HasSuffix(image, ":3.3.0") {
			t.Errorf("%s %v", image, err)
		}
	})
	t.Run("a variable that is gone gets a new long value", func(t *testing.T) {
		g := old(t)
		g.exec(`UPDATE services SET env_version_id = NULL WHERE name = 'db'`)
		g.exec(`UPDATE services SET env_version_id = NULL WHERE name = 'umami'`)
		d := Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files}
		tmpl, err := d.find("umami")
		if err != nil {
			t.Fatal(err)
		}
		vars, err := d.current(context.Background(), tmpl, "stats")
		if err != nil {
			t.Fatal(err)
		}
		again, err := d.current(context.Background(), tmpl, "stats")
		if err != nil || len(vars) != 4 {
			t.Fatal(len(vars), err)
		}
		seen := map[string]bool{}
		for i, v := range vars {
			if len(v.Value) < 24 || seen[v.Value] || v.Value != again[i].Value {
				t.Errorf("%s: %d characters", v.Name, len(v.Value))
			}
			seen[v.Value] = true
		}
		if derive("other", "DB_PASSWORD", 24) == derive("stats", "DB_PASSWORD", 24) {
			t.Error("two projects got one password")
		}
	})
	t.Run("a new database is recorded", func(t *testing.T) {
		g := old(t)
		g.exec(`DELETE FROM databases`)
		g.must("templates.update", m{"project": "stats", "digest": check(g).Digest})
		if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); len(got.Databases) != 1 {
			t.Errorf("%+v", got.Databases)
		}
	})
	t.Run("the template left the catalog", func(t *testing.T) {
		g := old(t)
		g.exec(`UPDATE compose_stacks SET template = 'gone'`)
		g.refused("templates.update_check", m{"project": "stats"}, "left the catalog")
		if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); got.Available != "" {
			t.Errorf("%+v", got)
		}
	})
	t.Run("an app that needs its address has none", func(t *testing.T) {
		g := newRig(t)
		g.session()
		g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
		g.ran("vw")
		g.must("templates.claimed", m{"project": "vw"})
		g.ran("vw")
		g.must("templates.status", m{"project": "vw"})
		g.exec(`DELETE FROM domains`)
		g.exec(`UPDATE services SET env_version_id = NULL`)
		g.refused("templates.update_check", m{"project": "vw"}, "has no domain")
	})
}

// Breaks the earlier tests did not notice: what a catalog and a pin refuse.
func TestCatalogRefusals(t *testing.T) {
	for name, change := range map[string][3]string{
		"an effect for a generated password": {"listmonk/template.toml", "[[database]]", "[[first_account.then]]\neffect = \"close_signup\"\nservice = \"listmonk\"\nvariable = \"X\"\n\n[[database]]"},
		"an unknown engine":                  {"listmonk/template.toml", `engine  = "postgres"`, `engine  = "oracle"`},
		"a value that cannot be read back":   {"vaultwarden/compose.yaml", "DOMAIN: ${DOMAIN}", "DOMAIN: at-${DOMAIN}"},
	} {
		if _, err := Catalog(edited(t, change)); err == nil {
			t.Error(name + " was taken")
		}
	}
	// Systems and code: a variable that is "true" in the file passes every other check, so
	// only the account's kind refuses it.
	open := func(more ...[3]string) error {
		_, err := Catalog(edited(t, append([][3]string{{"listmonk/compose.yaml", "LISTMONK_db__host:", "SIGNUPS: \"true\"\n      LISTMONK_db__host:"}}, more...)...))
		return err
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	if err := open([3]string{"listmonk/template.toml", "[[database]]", "[[first_account.then]]\neffect = \"close_signup\"\nservice = \"listmonk\"\nvariable = \"SIGNUPS\"\n\n[[database]]"}); err == nil {
		t.Error("an effect for a generated password was taken")
	}
	if _, err := Catalog(edited(t, [3]string{"uptime-kuma/template.toml", "[test]", "[unused]"})); err == nil {
		t.Error("a template without test.from was taken")
	}
}

// A stop while a deploy just ended: the password step is cancelled and waited for, and
// nothing starts afterwards. "Try again" remains.
func TestAStopWaitsForThePasswordStep(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.ran("stats")
	g.live("stats")
	var web int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'umami'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	asking, ended := make(chan struct{}), atomic.Bool{}
	work := NewBackground()
	d := Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files, Background: work,
		Password: func(ctx context.Context, _ agentops.AppPasswordArgs) (agentops.AppPasswordResult, error) {
			close(asking)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			ended.Store(true)
			return agentops.AppPasswordResult{}, ctx.Err()
		}}
	d.deployed(web, "succeeded")
	<-asking
	work.Stop()
	if !ended.Load() {
		t.Fatal("Stop did not wait")
	}
	d.deployed(web, "succeeded") // would close asking again if it ran
	work.Stop()
	if got := g.account("stats"); got != "unclaimed" {
		t.Errorf("%s", got)
	}
}

// Presses do not reach the app again at once after it was asked in vain.
func TestPressingAgainAtOnceDoesNotAskTheAppAgain(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.ran("stats")
	g.live("stats")
	g.password = agentops.AppPasswordResult{State: agentops.PasswordOther}
	g.refused("templates.claimed", m{"project": "stats"}, "neither the published one")
	g.refused("templates.claimed", m{"project": "stats"}, "less than half a minute ago")
	if len(g.asked) != 1 {
		t.Fatalf("asked %d times", len(g.asked))
	}
	if got := g.must("templates.status", m{"project": "stats"}).(StatusOut); !strings.Contains(got.PasswordNote, "neither the published one") {
		t.Errorf("%q", got.PasswordNote)
	}
	defer func(was time.Duration) { passwordPause = was }(passwordPause)
	passwordPause = 0
	g.password = agentops.AppPasswordResult{State: agentops.PasswordOurs}
	g.must("templates.claimed", m{"project": "stats"})
}

// umami is a claimed umami, live, with its web service's id.
func (g *rig) umami() (web int64) {
	g.t.Helper()
	g.session()
	g.must("templates.install", m{"template": "umami", "project": "stats"})
	g.ran("stats")
	g.live("stats")
	g.must("templates.claimed", m{"project": "stats"})
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'umami'`).Scan(&web); err != nil {
		g.t.Fatal(err)
	}
	return web
}

const restoreJob = `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, payload_json, actor_blob, enqueued_at, run_after, timeout_s, created_at)
	VALUES ('restore', 'service:' || (SELECT id FROM services WHERE name = 'db'), ?, 'user', '1', '{}', '', 'x', 'x', 60, 'x')`

// Security M1: nothing claims a project while its data is being replaced, and the end of a
// restore is followed by the same one try as a deploy.
func TestARestoreKeepsTheProjectShutUntilItEnded(t *testing.T) {
	g := newRig(t)
	web := g.umami()
	work := NewBackground()
	d := Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files, Background: work,
		Password: func(context.Context, agentops.AppPasswordArgs) (agentops.AppPasswordResult, error) {
			return agentops.AppPasswordResult{State: agentops.PasswordOurs}, nil
		}}
	replacing, restored := Restoring(d)
	if err := d.recipeGuard(context.Background(), "backups.restore", "stats", false); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"queued", "running"} {
		g.exec(`DELETE FROM jobs WHERE kind = 'restore'`)
		g.exec(restoreJob, state)
		g.refused("templates.claimed", m{"project": "stats"}, "being restored")
		if got := g.account("stats"); got != "unclaimed" {
			t.Fatal(state, got)
		}
	}
	g.exec(`DELETE FROM jobs WHERE kind = 'restore'`)

	// A step that was under way when the restore was accepted does not mark it claimed.
	under := d
	under.Password = func(context.Context, agentops.AppPasswordArgs) (agentops.AppPasswordResult, error) {
		g.exec(restoreJob, "queued")
		return agentops.AppPasswordResult{State: agentops.PasswordOurs}, nil
	}
	tmpl, err := under.find("umami")
	if err != nil {
		t.Fatal(err)
	}
	if err := under.secure(context.Background(), "stats", tmpl); err == nil || g.account("stats") != "unclaimed" {
		t.Fatal(err, g.account("stats"))
	}

	// A claim that finished between the acceptance and the job is taken back right before the
	// data is replaced.
	g.exec(`DELETE FROM jobs WHERE kind = 'restore'`)
	g.must("templates.claimed", m{"project": "stats"})
	if err := replacing(context.Background(), web); err != nil || g.account("stats") != "unclaimed" {
		t.Fatal(err, g.account("stats"))
	}
	restored(web)
	for end := time.Now().Add(10 * time.Second); g.account("stats") != "claimed"; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no try after the restore")
		}
	}
	work.Stop()
}

// Security M2: an open port is a way in, too.
func TestARestoreSeesAnOpenPort(t *testing.T) {
	g := newRig(t)
	web := g.umami()
	g.exec(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, public, created_at, updated_at) VALUES (?, 'tcp', 3999, 3000, 'plain', 1, 1, 1)`, web)
	err := Deps{Deps: compose.Deps{DB: g.st}, Files: g.files}.recipeGuard(context.Background(), "backups.restore", "stats", false)
	if err == nil || !strings.Contains(err.Error(), "tcp/3999") || g.account("stats") != "claimed" {
		t.Fatal(err)
	}
}

// Security S2: an app that may have started on empty data is looked at after every deploy,
// and one with a password of its own stays as it is.
func TestEveryHealthyDeployOfAClaimedAppIsLookedAt(t *testing.T) {
	g := newRig(t)
	web := g.umami()
	asked := atomic.Int32{}
	work := NewBackground()
	d := Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files, Background: work,
		Password: func(context.Context, agentops.AppPasswordArgs) (agentops.AppPasswordResult, error) {
			asked.Add(1)
			return agentops.AppPasswordResult{State: agentops.PasswordOther}, nil
		}}
	d.deployed(web, "succeeded")
	for end := time.Now().Add(30 * time.Second); asked.Load() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not asked")
		}
	}
	work.Stop()
	if got := g.account("stats"); got != "claimed" {
		t.Error(got)
	}
}

// Security S2: other volumes mean the app can start over.
func TestOtherVolumesOfAClaimedApp(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up", "domain": "up.example.com", "login_user": "owner", "login_password": login})
	g.ran("up")
	g.live("up")
	g.must("templates.claimed", m{"project": "up"})
	same := []m{{"kind": "volume", "name": "data", "target": "/app/data"}}
	other := []m{{"kind": "volume", "name": "fresh", "target": "/app/data"}}
	guard := func(volumes []m) error {
		return Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files}.guard(context.Background(), "services.set_volumes", m{"service": "up/uptime-kuma", "volumes": volumes})
	}
	if err := guard(same); err != nil || g.account("up") != "claimed" {
		t.Fatal("unchanged:", err, g.account("up"))
	}
	if err := guard(other); err != nil || g.account("up") != "unclaimed" {
		t.Fatal("behind the login:", err, g.account("up"))
	}
	g.must("templates.claimed", m{"project": "up"})
	// One more volume, as a template update adds it, takes nothing away.
	if err := guard(append(slices.Clone(same), m{"kind": "volume", "name": "more", "target": "/more"})); err != nil || g.account("up") != "claimed" {
		t.Fatal("one more:", err, g.account("up"))
	}
	g.must("services.remove_login", m{"service": "up/uptime-kuma", "username": "owner", "open_site": true})
	if err := guard(other); err == nil || !strings.Contains(err.Error(), "up.example.com") || g.account("up") != "claimed" {
		t.Fatal("in public:", err, g.account("up"))
	}
}

// Security S1: the last login stays while what runs has sign-up open, whatever the mark says.
func TestTheLastLoginStaysWhileTheRunningVersionIsOpen(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.ran("vw")
	g.must("templates.claimed", m{"project": "vw"})
	g.ran("vw")
	g.must("templates.status", m{"project": "vw"})
	// Behind the login a rollback to the open version is allowed.
	g.must("services.rollback", m{"service": "vw/vaultwarden", "to": 1})
	g.ran("vw")
	g.refused("services.remove_login", m{"service": "vw/vaultwarden", "username": "owner", "open_site": true}, "sign-up open")
}

// Actions that replace an app's data or take away what stands in front of it are judged
// by the guard: they publish nothing, so the list is fixed here.
func TestActionsThatReplaceDataAreGuarded(t *testing.T) {
	raw, err := os.ReadFile("../../docs/api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"backups.restore", "volumes.restore", "volumes.switch", "databases.upgrade_undo",
		"services.set_volumes", "services.rollback", "services.remove_login"} {
		if !guarded[name] || !strings.Contains(string(raw), "/"+name+`"`) {
			t.Errorf("%s is not judged, or there is no such action", name)
		}
	}
}

// Security S2: an update does not make a claimed app's deleted database again, empty.
func TestAnUpdateDoesNotMakeADeletedDatabaseAgain(t *testing.T) {
	g := newRig(t)
	g.umami()
	g.exec(`DELETE FROM services WHERE name = 'db'`)
	g.refused("templates.update_check", m{"project": "stats"}, "stats/db is gone")
}

// Security S2 and systems E2: what a state restore leaves ends its maintenance only behind a
// login; an app whose live version runs with sign-up closed is claimed by itself.
func TestEndingMaintenanceOfAnUnclaimedApp(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	g.refused("services.set_maintenance", m{"service": "up/uptime-kuma", "on": false}, "add a site login")
	g.must("services.set_maintenance", m{"service": "up/uptime-kuma", "on": true})
	g.must("services.set_login", m{"service": "up/uptime-kuma", "username": "owner", "password": login})
	g.must("services.set_maintenance", m{"service": "up/uptime-kuma", "on": false})

	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.ran("vw")
	g.must("templates.claimed", m{"project": "vw"})
	g.ran("vw")
	g.exec(`UPDATE compose_stacks SET account = 'unclaimed' WHERE template = 'vaultwarden'`)
	if got := g.must("templates.status", m{"project": "vw"}).(StatusOut); got.Account != "claimed" {
		t.Errorf("%s", got.Account)
	}
}

// Systems, second look: an older template of an older ServerDock is no update.
func TestAnOlderTemplateIsNotOffered(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up", "domain": "up.example.com", "login_user": "owner", "login_password": login})
	g.ran("up")
	g.live("up")
	g.must("templates.claimed", m{"project": "up"})
	g.exec(`UPDATE compose_stacks SET template_version = '7'`)
	got := g.must("templates.update_check", m{"project": "up"}).(UpdateCheckOut)
	if !strings.Contains(got.Refused, "never goes back") {
		t.Fatalf("%q", got.Refused)
	}
	g.refused("templates.update", m{"project": "up", "digest": got.Digest}, "never goes back")
	for _, bad := range []string{`version  = "1.0"`, `version  = "v2"`, `version  = "01"`} {
		if _, err := Catalog(edited(t, [3]string{"uptime-kuma/template.toml", `version  = "1"`, bad})); err == nil || !strings.Contains(err.Error(), "whole number") {
			t.Error(bad, err)
		}
	}
}

// Accessibility: a domain or a site login that an install did not get is said.
func TestTheStatusSaysWhenTheAddressOrItsLoginIsMissing(t *testing.T) {
	g := newRig(t)
	g.session()
	status := func(p string) string {
		return strings.Join(g.must("templates.status", m{"project": p}).(StatusOut).Missing, " ")
	}
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	if got := status("up"); got != "" {
		t.Errorf("installed without a domain: %q", got)
	}
	g.must("services.set_login", m{"service": "up/uptime-kuma", "username": "owner", "password": login})
	if got := status("up"); !strings.Contains(got, "has no domain") {
		t.Errorf("a login and no domain: %q", got)
	}
	g.must("templates.install", m{"template": "uptime-kuma", "project": "two", "domain": "two.example.com", "login_user": "owner", "login_password": login})
	if got := status("two"); got != "" {
		t.Errorf("whole: %q", got)
	}
	g.exec(`DELETE FROM site_logins`)
	if got := status("two"); !strings.Contains(got, "no site login") {
		t.Errorf("no login: %q", got)
	}
	g.must("templates.install", m{"template": "vaultwarden", "project": "vw", "domain": "vault.example.com", "login_user": "owner", "login_password": login})
	g.exec(`DELETE FROM domains WHERE name = 'vault.example.com'`)
	if got := status("vw"); !strings.Contains(got, "has no domain") {
		t.Errorf("needs HTTPS: %q", got)
	}
}

// Security F1 and F2: an app in maintenance is not claimed, also when its template left the
// catalog, and a public port is an address.
func TestNoClaimInMaintenanceAndAPublicPortIsAnAddress(t *testing.T) {
	g := newRig(t)
	g.session()
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up", "domain": "up.example.com", "login_user": "owner", "login_password": login})
	g.ran("up")
	g.live("up")
	g.exec(`UPDATE services SET maintenance = 1`)
	g.refused("templates.claimed", m{"project": "up"}, "in maintenance")
	g.exec(`UPDATE compose_stacks SET template = 'gone'`)
	g.refused("templates.claimed", m{"project": "up"}, "in maintenance")
	g.exec(`UPDATE compose_stacks SET template = 'uptime-kuma'`)
	g.exec(`UPDATE services SET maintenance = 0, public_port = 3999`)
	g.exec(`DELETE FROM domains`)
	g.must("templates.claimed", m{"project": "up"})
}

// Security, low: a restore of a published-password app does not replace data while the
// project has an address.
func TestARestoreDoesNotReplaceDataBehindAnAddress(t *testing.T) {
	g := newRig(t)
	web := g.umami()
	g.must("domains.add", m{"service": "stats/umami", "name": "stats.example.com"})
	replacing, _ := Restoring(Deps{Deps: compose.Deps{DB: g.st, Box: g.box}, Files: g.files})
	if err := replacing(context.Background(), web); err == nil || !strings.Contains(err.Error(), "stats.example.com") {
		t.Fatal(err)
	}
}

// Security, low: a volume inside one that is there hides its data.
func TestAVolumeInsideAnotherCountsAsOtherData(t *testing.T) {
	g := newRig(t)
	g.must("templates.install", m{"template": "uptime-kuma", "project": "up"})
	d := Deps{Deps: compose.Deps{DB: g.st}, Files: g.files}
	for target, want := range map[string]bool{"/app/data/upload": true, "/app/database": false, "/more": false} {
		got, err := d.otherVolumes(context.Background(), "up", "uptime-kuma", []string{"data:/app/data", "more:" + target})
		if err != nil || got != want {
			t.Error(target, got, err)
		}
	}
}

// Security, low: an update does not make a claimed app's deleted web service again.
func TestAnUpdateDoesNotMakeADeletedAppAgain(t *testing.T) {
	g := newRig(t)
	g.umami()
	g.exec(`DELETE FROM services WHERE name = 'umami'`)
	g.refused("templates.update_check", m{"project": "stats"}, "stats/umami is gone")
}

const zoneToken = "a-zone-token-for-the-tests-0123456789"

func TestInstallMakesTheDNSRecordWhenAsked(t *testing.T) {
	g := newRig(t)
	in := func(project, domain string) m {
		return m{"template": "vaultwarden", "project": project, "domain": domain, "create_dns": true, "login_user": "owner", "login_password": login}
	}
	nothingMade := func() {
		t.Helper()
		var n int
		if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("projects: %d %v", n, err)
		}
	}
	g.refused("templates.install", m{"template": "umami", "project": "stats", "create_dns": true}, "give the domain")
	g.refused("templates.install", in("vault", "vault.corp.internal"), "private name")
	g.refused("templates.install", in("vault", "vault.example.com"), "no stored Cloudflare zone holds vault.example.com")
	g.must("dns.zone_set", m{"zone": "example.com", "token": zoneToken})
	g.refused("templates.install", in("vault", "vault.example.com"), "public address of this server")
	g.must("dns.address_set", m{"ipv4": "93.184.216.34"})
	g.exec(`INSERT INTO meta(key, value) VALUES (?, 'now')`, domainstore.HoldKey)
	g.refused("templates.install", in("vault", "vault.example.com"), "restored from a backup")
	g.exec(`DELETE FROM meta WHERE key = ?`, domainstore.HoldKey)
	nothingMade()
	if n := len(g.cf.Records("z1")); n != 0 {
		t.Fatalf("records after refusals: %d", n)
	}

	out := g.must("templates.install", in("vault", "vault.example.com")).(InstallOut)
	if out.RecordResult == nil || !out.RecordResult.Done {
		t.Fatalf("record: %+v", out.RecordResult)
	}
	if got := g.cf.Records("z1"); len(got) != 1 || got[0].Name != "vault.example.com" || got[0].Content != "93.184.216.34" {
		t.Errorf("at Cloudflare: %+v", got)
	}

	// Cloudflare refuses the record: the app is installed, and nothing says the record exists.
	g.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records", Status: 400, Once: true})
	out = g.must("templates.install", in("vault2", "vault2.example.com")).(InstallOut)
	if r := out.RecordResult; r == nil || r.Done || r.Message == "" || strings.Contains(r.Message, zoneToken) {
		t.Errorf("record: %+v", out.RecordResult)
	}
	if n := len(g.cf.Records("z1")); n != 1 {
		t.Errorf("records: %d", n)
	}

	// Without create_dns nothing is made or said.
	out = g.must("templates.install", m{"template": "vaultwarden", "project": "vault3", "domain": "vault3.example.com", "login_user": "owner", "login_password": login}).(InstallOut)
	if out.RecordResult != nil || len(g.cf.Records("z1")) != 1 {
		t.Errorf("record: %+v", out.RecordResult)
	}
}
