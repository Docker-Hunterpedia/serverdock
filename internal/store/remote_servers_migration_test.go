package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func execW(t *testing.T, s *store.Store, q string, args ...any) error {
	t.Helper()
	_, err := s.W.Exec(q, args...)
	return err
}

func mustW(t *testing.T, s *store.Store, q string, args ...any) {
	t.Helper()
	if err := execW(t, s, q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func addServer(t *testing.T, s *store.Store, name string) {
	t.Helper()
	mustW(t, s, `INSERT INTO servers(name, state, created_at, updated_at) VALUES (?, 'pending', 'x', 'x')`, name)
}

func addProject(t *testing.T, s *store.Store, name string, server any, subnet any) error {
	t.Helper()
	return execW(t, s, `INSERT INTO projects(name, created_at, server_name, subnet) VALUES (?, 'x', ?, ?)`, name, server, subnet)
}

// Migration 0019 (plan 0031): the shape of the schema on a fresh database.
func TestMigration0019RemoteServers(t *testing.T) {
	s := openFresh(t)
	for table, want := range map[string][]string{
		"projects":         {"id", "name", "created_at", "subnet", "server_name"},
		"registry_servers": {"registry_id", "server_name"},
	} {
		got := columnsOf(t, s, table)
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Errorf("%s lacks %s: %v", table, w, got)
			}
		}
	}
	for table, cols := range map[string][]string{"deploys": {"server_name"}, "servers": {"instance_id", "app_subnet", "info_json", "last_seen_at"}} {
		got := strings.Join(columnsOf(t, s, table), ",")
		for _, c := range cols {
			if !strings.Contains(got, c) {
				t.Errorf("%s lacks %s", table, c)
			}
		}
	}
	var strict int
	if err := s.R.QueryRow(`SELECT strict FROM pragma_table_list WHERE name = 'registry_servers'`).Scan(&strict); err != nil || strict != 1 {
		t.Errorf("registry_servers strict=%d %v", strict, err)
	}
	// A project's server must be a registered server (or NULL).
	if err := addProject(t, s, "ghost", "nosuch", nil); err == nil {
		t.Error("a project on an unknown server was accepted")
	}
	if err := addProject(t, s, "here", nil, nil); err != nil {
		t.Errorf("a local project: %v", err)
	}
	// A server with projects cannot be deleted (RESTRICT); one with registry permissions can (CASCADE).
	addServer(t, s, "web1")
	if err := addProject(t, s, "shop", "web1", nil); err != nil {
		t.Fatal(err)
	}
	if err := execW(t, s, `DELETE FROM servers WHERE name = 'web1'`); err == nil {
		t.Error("a server with a project was deleted")
	}
	addServer(t, s, "db1")
	mustW(t, s, `INSERT INTO registries(host, allow_private, created_at, updated_at) VALUES ('ghcr.io', 0, 'x', 'x')`)
	mustW(t, s, `INSERT INTO registry_servers(registry_id, server_name) SELECT id, 'db1' FROM registries WHERE host = 'ghcr.io'`)
	if err := execW(t, s, `INSERT INTO registry_servers(registry_id, server_name) SELECT id, 'DB1' FROM registries WHERE host = 'ghcr.io'`); err == nil {
		t.Error("the same registry/server pair twice (other case) was accepted")
	}
	if err := execW(t, s, `INSERT INTO registry_servers(registry_id, server_name) VALUES (999, 'db1')`); err == nil {
		t.Error("a permission for an unknown registry was accepted")
	}
	mustW(t, s, `DELETE FROM servers WHERE name = 'db1'`)
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM registry_servers`).Scan(&n); err != nil || n != 0 {
		t.Errorf("registry_servers after the server went: %d %v", n, err)
	}
}

// An older database (the 0006 era) keeps every project local with no rewrite.
func TestMigration0019UpgradeKeepsProjectsLocal(t *testing.T) {
	s, err := store.Open(context.Background(), fixtureDir(t, "v6.db"))
	if err != nil {
		t.Fatalf("the v6 fixture no longer opens: %v", err)
	}
	defer s.Close()
	var total, remote int
	if err := s.R.QueryRow(`SELECT count(*), count(server_name) FROM projects`).Scan(&total, &remote); err != nil || remote != 0 {
		t.Fatalf("projects %d, with a server %d: %v", total, remote, err)
	}
	var v int
	if err := s.R.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&v); err != nil || v < 19 {
		t.Fatalf("max version %d %v", v, err)
	}
}

func TestProjectCannotChangeServer(t *testing.T) {
	s := openFresh(t)
	addServer(t, s, "web1")
	addServer(t, s, "web2")
	if err := addProject(t, s, "shop", "web1", nil); err != nil {
		t.Fatal(err)
	}
	if err := addProject(t, s, "local", nil, nil); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]string{
		"to another server":    `UPDATE projects SET server_name = 'web2' WHERE name = 'shop'`,
		"to local":             `UPDATE projects SET server_name = NULL WHERE name = 'shop'`,
		"local to a server":    `UPDATE projects SET server_name = 'web1' WHERE name = 'local'`,
		"to another spelling+": `UPDATE projects SET server_name = 'web2' WHERE name = 'shop'`,
	} {
		err := execW(t, s, q)
		if err == nil || !strings.Contains(err.Error(), "a project cannot change server") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The same server in another spelling is not a change; other columns still update.
	mustW(t, s, `UPDATE projects SET server_name = 'WEB1' WHERE name = 'shop'`)
	mustW(t, s, `UPDATE projects SET subnet = '10.250.0.0/25' WHERE name = 'shop'`)
}

// Two servers may use the same project /25; one server may not use it twice. A local project
// and a remote project may share one too (a different host).
func TestTwoRemoteServersPickSameProjectSubnet(t *testing.T) {
	s := openFresh(t)
	addServer(t, s, "web1")
	addServer(t, s, "web2")
	const sub = "10.250.0.0/25"
	for i, srv := range []any{"web1", "web2", nil} {
		if err := addProject(t, s, "p"+string(rune('a'+i)), srv, sub); err != nil {
			t.Fatalf("project %d on %v: %v", i, srv, err)
		}
	}
	if err := addProject(t, s, "dup1", "web1", sub); err == nil {
		t.Error("a second project on web1 with the same subnet was accepted")
	}
	if err := addProject(t, s, "dup2", nil, sub); err == nil {
		t.Error("a second local project with the same subnet was accepted")
	}
}

// R0031-1: the unique indexes compare names without case, so a stray spelling cannot make a
// second key.
func TestServerNameMixedCaseSharesIndexes(t *testing.T) {
	s := openFresh(t)
	addServer(t, s, "web1")
	if err := addProject(t, s, "one", "Web1", "10.250.1.0/25"); err != nil {
		t.Fatal(err)
	}
	if err := addProject(t, s, "two", "web1", "10.250.1.0/25"); err == nil {
		t.Error("the subnet index treats Web1 and web1 as two servers")
	}
	// The live address index, with the deploys' own server_name column (no foreign key).
	mustW(t, s, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT id, 'api', 'x', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM projects WHERE name = 'one'`)
	ins := func(num int, srv any, ip string, status string) error {
		return execW(t, s, `INSERT INTO deploys(service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at, server_name)
			SELECT id, ?, 'deploy', '{}', ?, ?, 'user', '1', 'x', ? FROM services WHERE name = 'api'`, num, ip, status, srv)
	}
	if err := ins(1, "Web1", "10.250.1.2", "running"); err != nil {
		t.Fatal(err)
	}
	if err := ins(2, "web1", "10.250.1.2", "queued"); err == nil {
		t.Error("the live-address index treats Web1 and web1 as two servers")
	}
	// Another server, or this one (NULL), may hold the same address.
	if err := ins(3, "web2", "10.250.1.2", "running"); err != nil {
		t.Errorf("web2 on the same address: %v", err)
	}
	if err := ins(4, nil, "10.250.1.2", "running"); err != nil {
		t.Errorf("this server on the same address: %v", err)
	}
	if err := ins(5, nil, "10.250.1.2", "queued"); err == nil {
		t.Error("two live deploys on one address of this server")
	}
	// A finished deploy no longer holds the address.
	if err := ins(6, "web1", "10.250.1.2", "succeeded"); err != nil {
		t.Errorf("a finished deploy: %v", err)
	}
}

// TestIPUniquePerServer is the allocator-facing half: the same address is live on two servers.
func TestIPUniquePerServer(t *testing.T) {
	s := openFresh(t)
	mustW(t, s, `INSERT INTO projects(name, created_at) VALUES ('p', 'x')`)
	mustW(t, s, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT id, 'api', 'x', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM projects`)
	ins := func(num int, srv any) error {
		return execW(t, s, `INSERT INTO deploys(service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at, server_name)
			SELECT id, ?, 'deploy', '{}', '10.250.0.9', 'running', 'user', '1', 'x', ? FROM services`, num, srv)
	}
	if err := ins(1, "web1"); err != nil {
		t.Fatal(err)
	}
	if err := ins(2, "web2"); err != nil {
		t.Errorf("another server: %v", err)
	}
	if err := ins(3, "web1"); err == nil {
		t.Error("the same address live twice on one server")
	}
}

// A service cannot move to another project (and so to another server).
func TestServiceCannotChangeProject(t *testing.T) {
	s := openFresh(t)
	addServer(t, s, "web1")
	if err := addProject(t, s, "shop", "web1", nil); err != nil {
		t.Fatal(err)
	}
	if err := addProject(t, s, "home", nil, nil); err != nil {
		t.Fatal(err)
	}
	mustW(t, s, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT 1, id, 'api', 'img:1', 'none', 5, 1, 'blue_green', 10, 10, 'x', 'x' FROM projects WHERE name = 'shop'`)
	err := execW(t, s, `UPDATE services SET project_id = (SELECT id FROM projects WHERE name = 'home') WHERE id = 1`)
	if err == nil || !strings.Contains(err.Error(), "a service cannot change project") {
		t.Fatalf("%v", err)
	}
	mustW(t, s, `UPDATE services SET name = 'api2', updated_at = 'y' WHERE id = 1`)
	mustW(t, s, `UPDATE services SET project_id = project_id WHERE id = 1`)
}
