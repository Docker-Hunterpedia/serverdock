package servers

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

// removeEnv is a panel with a revoked server "web-1".
type removeEnv struct {
	*actEnv
	resolved  []string
	testT     *testing.T
	forgotten []string
}

func newRemoveEnv(t *testing.T) *removeEnv {
	t.Helper()
	e := &removeEnv{actEnv: newActEnv(t, "sha256:"+strings.Repeat("ab", 32)), testT: t}
	al, err := audit.New(e.st, nil, audit.WithClock(e.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	e.reg = actions.New(al, nil, actions.WithClock(e.clk.Now))
	e.fixture.reg.Audit = al
	Register(e.reg, Deps{Registry: e.fixture.reg, Resolve: func(k string) { e.resolved = append(e.resolved, k) },
		Forget: func(name string) { e.forgotten = append(e.forgotten, name) }})
	if _, err := e.fixture.reg.Add(ctx, "web-1", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fixture.reg.Revoke(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *removeEnv) exec(q string, args ...any) {
	e.testT.Helper()
	if _, err := e.st.W.Exec(q, args...); err != nil {
		e.testT.Fatal(err)
	}
}

func (e *removeEnv) remove(a actions.Actor, name string, confirm string) (RemoveOut, error) {
	r, err := e.reg.Invoke(ctx, a, "servers.remove", []byte(`{"name":"`+name+`"}`), actions.Options{Confirm: confirm})
	o, _ := r.Out.(RemoveOut)
	return o, err
}

func (e *removeEnv) count(q string) (n int) {
	e.testT.Helper()
	if err := e.st.R.QueryRow(q).Scan(&n); err != nil {
		e.testT.Fatal(err)
	}
	return n
}

func TestRemoveIsRefusedByNameForEveryThingInTheWay(t *testing.T) {
	const zone = `INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES (1, 'example.com', 'z', 'a', 'refused', 'x', 'x')`
	const project = `INSERT INTO projects(id, name, created_at) VALUES (7, 'shop', 'x')`
	for _, c := range []struct {
		name string
		rows []string
		want []string
	}{
		{"a project without apps", []string{`INSERT INTO projects(id, name, server_name, created_at) VALUES (7, 'shop', 'WEB-1', 'x')`}, []string{"Projects: shop (move or delete their apps"}},
		{"a DNS record", []string{zone, `INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at) VALUES (1, 'address', 'Web-1', 'A', 'a.example.com', '203.0.113.5', 'creating', 'x', 'x')`},
			[]string{"DNS records: A a.example.com (delete them first"}},
		{"a tunnel that is on", []string{`INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at) VALUES ('web-1', 'a', 't1', 'sd-web', x'00', 'on', 'x', 'x')`},
			[]string{"A Cloudflare tunnel: sd-web (remove the tunnel)"}},
		{"a tunnel being removed", []string{`INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at) VALUES ('web-1', 'a', 't1', 'sd-web', x'00', 'removing', 'x', 'x')`},
			[]string{"A Cloudflare tunnel: sd-web"}},
		{"preview settings", []string{project, `INSERT INTO preview_settings(project_id, provider, repo_url, base_domain, server_name, hook_public_id, hook_secret, created_at, updated_at) VALUES (7, 'gitea', 'r', 'preview.example.com', 'web-1', '0123456789abcdef01234567', x'00', 'x', 'x')`},
			[]string{"Preview settings: shop (choose another server for previews)"}},
		{"an open move from it", []string{move("web-1", "other", "preparing")}, []string{"Open moves: a/s to b/s (finish or cancel them)"}},
		{"an open move to it", []string{move("other", "WEB-1", "returning")}, []string{"Open moves: a/s to b/s"}},
		{"the default builder", []string{`INSERT INTO meta(key, value) VALUES ('build.server.arm64', 'Web-1')`}, []string{"Default builder: arm64 (choose another builder)"}},
		{"two at once", []string{project, `UPDATE projects SET name = 'shop' WHERE id = 7`, `INSERT INTO meta(key, value) VALUES ('build.server.amd64', 'web-1')`,
			`INSERT INTO projects(id, name, server_name, created_at) VALUES (8, 'blog', 'web-1', 'x')`}, []string{"Projects: blog", "Default builder: amd64"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newRemoveEnv(t)
			e.testT = t
			for _, q := range c.rows {
				e.exec(q)
			}
			_, err := e.remove(e.fresh(), "web-1", "web-1")
			if !errors.Is(err, actions.ErrConflict) {
				t.Fatalf("%v", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("no %q in %q", w, err)
				}
			}
			if e.count(`SELECT count(*) FROM servers`) != 1 || len(e.resolved) != 0 {
				t.Error("a refused removal changed something")
			}
		})
	}
}

func move(from, to, state string) string {
	return `INSERT INTO app_moves(mode, from_ref, from_server, from_instance, from_cert_serial, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, actor_kind, actor_id, created_at)
		VALUES ('move', 'a/s', '` + from + `', 'i', '1', 'b/s', '` + to + `', 'i', '1', '` + state + `', '{}', 'user', '1', 'x')`
}

func TestRemoveTakesWhatIsItsAndKeepsHistory(t *testing.T) {
	e := newRemoveEnv(t)
	// Finished moves do not block; a lost tunnel, the address, the registry permission and the
	// site certificate go with the row.
	e.exec(move("web-1", "other", "done"))
	e.exec(move("other", "web-1", "switched"))
	// A check record that is left over does not block: the daily run removes it.
	e.exec(`INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES (1, 'example.com', 'z', 'a', 'refused', 'x', 'x')`)
	e.exec(`INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at) VALUES (1, 'challenge', 'web-1', 'TXT', '_acme-challenge.a.example.com', 'v', 'creating', 'x', 'x')`)
	e.exec(`INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, state, created_at, updated_at) VALUES ('web-1', 'a', 'cf-1', 'sd-old', 'lost', 'x', 'x')`)
	e.exec(`INSERT INTO server_addresses(server_name, ipv4, updated_at) VALUES ('web-1', '203.0.113.5', 'x')`)
	// Kept for a sync with the server: it goes too, and another server's stays.
	e.exec(`INSERT INTO meta(key, value) VALUES ('built_gone:1', '{"server":"WEB-1"}'), ('built_gone:2', '{"server":"other"}')`)
	e.exec(`INSERT INTO registries(id, host, created_at, updated_at) VALUES (1, 'r.example.com', 'x', 'x')`)
	e.exec(`INSERT INTO registry_servers(registry_id, server_name) VALUES (1, 'web-1')`)
	e.exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	e.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	e.exec(`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (1, 'a.example.com', 'app', 1, 'x')`)
	e.exec(`INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) VALUES (1, 'web-1', 'own', 'requested', 'x')`)
	e.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, server_name) VALUES (1, 1, 'deploy', '{}', 'succeeded', 'user', '1', 'x', 'web-1')`)

	// The internal CA's confirmation goes; another server's stays, and so does the time of the
	// last signing, which makes a new server of this name wait.
	e.exec(`INSERT INTO meta(key, value) VALUES ('internal_ca_confirmed:web-1', 'x'), ('internal_ca_confirmed:other', 'x'), ('internal_ca_signed:web-1', 'x')`)

	out, err := e.remove(e.fresh(), "WEB-1", "WEB-1")
	if err != nil || out.Name != "web-1" || !slices.Equal(out.LostTunnels, []string{"sd-old (cf-1)"}) {
		t.Fatalf("%+v %v", out, err)
	}
	for _, table := range []string{"servers", "tunnels", "server_addresses", "registry_servers", "site_certificates"} {
		if n := e.count(`SELECT count(*) FROM ` + table); n != 0 {
			t.Errorf("%s: %d rows", table, n)
		}
	}
	if e.count(`SELECT count(*) FROM deploys WHERE server_name = 'web-1'`) != 1 || e.count(`SELECT count(*) FROM app_moves WHERE from_server = 'web-1' OR to_server = 'web-1'`) != 2 {
		t.Error("history lost the name")
	}
	if n := e.count(`SELECT count(*) FROM meta WHERE substr(key, 1, 11) = 'built_gone:'`); n != 1 {
		t.Errorf("%d built_gone rows", n)
	}
	if n := e.count(`SELECT count(*) FROM meta WHERE key GLOB 'internal_ca_*:*'`); n != 2 || e.count(`SELECT count(*) FROM meta WHERE key = 'internal_ca_confirmed:web-1'`) != 0 {
		t.Errorf("%d internal CA rows", n)
	}
	if !slices.Equal(e.forgotten, []string{"web-1"}) {
		t.Errorf("forgotten: %v", e.forgotten)
	}
	for _, key := range []string{"server_offline:web-1", "tunnel_down:web-1", "tunnel_down:revoked:web-1", "dns_revoked_server:web-1", "dns01_refused:web-1", "dns01_refused:web-1:panel", "internal_ca_confirm:web-1"} {
		if !slices.Contains(e.resolved, key) {
			t.Errorf("%s stands: %v", key, e.resolved)
		}
	}
	// Their rows are gone and the answer is shown once: the audit log keeps them.
	if e.count(`SELECT count(*) FROM audit_log WHERE action = 'servers.remove.lost_tunnels' AND target = 'web-1' AND args_json LIKE '%sd-old (cf-1)%'`) != 1 {
		t.Error("the lost tunnel is not in the audit log")
	}
	if _, err := e.remove(e.fresh(), "web-1", "web-1"); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("again: %v", err)
	}
}

func TestRemoveNeedsARevokedServerAndAPerson(t *testing.T) {
	e := newRemoveEnv(t)
	for _, c := range []struct {
		a       actions.Actor
		confirm string
	}{
		{actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "web-1"},
		{actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, e.clk.Now().Add(-1)), "web-1"},
		{actions.UserSessionActor("2", "s2", actions.RoleMember, actions.ScopeWrite, e.clk.Now().Add(1e9)), "web-1"},
		{e.fresh(), ""},
		{e.fresh(), "web-2"},
	} {
		if _, err := e.remove(c.a, "web-1", c.confirm); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s %q: %v", c.a.Kind(), c.confirm, err)
		}
	}
	a, err := e.fixture.reg.Add(ctx, "web-2", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(){func() {}, func() {
		if _, err := e.fixture.reg.Enroll(ctx, a.Token, csr(t), "203.0.113.9"); err != nil {
			t.Fatal(err)
		}
	}} {
		step()
		if _, err := e.remove(e.fresh(), "web-2", "web-2"); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "revoke it first") {
			t.Errorf("not revoked: %v", err)
		}
	}
}

func TestRevokeEndsTheInternalCAsConfirmation(t *testing.T) {
	e := newRemoveEnv(t)
	if _, err := e.fixture.reg.Add(ctx, "web-2", 0, false); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO meta(key, value) VALUES ('internal_ca_confirmed:web-2', 'x')`)
	if _, err := e.reg.Invoke(ctx, e.fresh(), "servers.revoke", []byte(`{"name":"WEB-2"}`), actions.Options{Confirm: "WEB-2"}); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM meta WHERE key = 'internal_ca_confirmed:web-2'`) != 0 || !slices.Contains(e.resolved, "internal_ca_confirm:web-2") {
		t.Errorf("stands: %v", e.resolved)
	}
}

// A project made at the same moment: one of the two is refused, and no project is ever left on
// a server that is gone.
func TestRemoveAgainstAProjectMadeAtTheSameMoment(t *testing.T) {
	for i := range 20 {
		e := newRemoveEnv(t)
		var wg sync.WaitGroup
		var made, removed error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, made = e.st.W.Exec(`INSERT INTO projects(name, server_name, created_at) VALUES ('shop', 'web-1', 'x')`)
		}()
		go func() {
			defer wg.Done()
			_, removed = e.fixture.reg.Remove(ctx, "web-1")
		}()
		wg.Wait()
		if (made == nil) == (removed == nil) {
			t.Fatalf("run %d: project %v, removal %v", i, made, removed)
		}
	}
}
