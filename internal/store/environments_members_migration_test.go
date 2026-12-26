package store

import (
	"strings"
	"testing"
)

// Migration 0023 (plan 0039): environments and members. It only adds, so what must hold is that
// existing rows keep their ids and names, and that the new CHECKs and indexes refuse what the
// plan says they refuse.

// environmentRows lists every project with its environment columns.
const environmentRows = `SELECT group_concat(id || '/' || name || '/' || environment || '/' || ifnull(environment_of, '-') || '/' || ifnull(server_name, '-'))
	FROM (SELECT * FROM projects ORDER BY id)`

func TestMigration0023KeepsASchema22Install(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:22]})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'x', 'x')`,
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`,
		`INSERT INTO projects(id, name, created_at) VALUES (4, 'Blog', 'x')`,
		`INSERT INTO projects(id, name, created_at, server_name) VALUES (7, 'edge', 'x', 'far')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (3, 7, 'web', 'nginx:1', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`,
		`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`,
	} {
		if _, err := s.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()

	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]string{
		environmentRows: "1/shop/production/-/-,4/Blog/production/-/-,7/edge/production/-/far",
		`SELECT id || '/' || project_id || '/' || name FROM services`:                                                     "3/7/web",
		`SELECT id || '/' || username || '/' || scope || '/' || (removed_at IS NULL AND removed_name IS NULL) FROM users`: "1/admin/admin/1",
		`SELECT count(*) FROM pragma_foreign_key_check`:                                                                   "0",
		`SELECT count(*) FROM member_invites`:                                                                             "0",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

func TestMigration0023Rules(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ok := func(q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err != nil {
			t.Errorf("refused: %s: %v", q, err)
		}
	}
	no := func(want, q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q: %s", err, want, q)
		}
	}
	const check, unique = "CHECK constraint failed", "UNIQUE constraint failed"
	const project = `INSERT INTO projects(name, created_at, environment, environment_of) VALUES `

	ok(`INSERT INTO projects(name, created_at) VALUES ('shop', 'x')`)
	ok(project + `('shop-staging', 'x', 'staging', 'shop')`)
	ok(project + `('blog-staging', 'x', 'staging', 'blog')`) // the same name under another project; its production may be gone

	no(check, `INSERT INTO projects(name, created_at, environment) VALUES ('a', 'x', 'staging')`) // an environment of what?
	no(check, project+`('b', 'x', 'production', 'shop')`)
	no(check, project+`('Self', 'x', 'staging', 'sELF')`) // of itself, in another case
	no(unique, project+`('c', 'x', 'staging', 'shop')`)
	no(unique, project+`('d', 'x', 'staging', 'SHOP')`)

	const user = `INSERT INTO users(username, created_at, removed_at, removed_name) VALUES `
	ok(user + `('admin', 1, NULL, NULL)`)
	ok(user + `('removed:2', 1, 5, 'bob')`)
	no(check, user+`('e', 1, 5, NULL)`)
	no(check, user+`('f', 1, NULL, 'bob')`)

	const invite = `INSERT INTO member_invites(username, token_hash, expires_at, invited_by, created_at) VALUES `
	no("FOREIGN KEY constraint failed", invite+`('carol', x'01', 2, 99, 1)`)
	ok(invite + `('carol', x'01', 2, (SELECT id FROM users WHERE username = 'admin'), 1)`)
	no(unique, invite+`('CAROL', x'02', 2, (SELECT id FROM users WHERE username = 'admin'), 1)`)
}

// Cleanup's list of images is this server's: the migration takes the images of enrolled
// servers off it, and the marks cleanup set on their deploys.
func TestMigration0023ImagesPerServer(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:22]})
	if err != nil {
		t.Fatal(err)
	}
	id := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('far', 'pending', 'x', 'x')`)
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	exec(`INSERT INTO projects(id, name, created_at, server_name) VALUES (2, 'edge', 'x', 'far')`)
	for i := 1; i <= 2; i++ {
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, ?, 'web', 'nginx:1', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`, i, i)
	}
	for i, d := range []struct {
		service int
		server  any
		image   string
	}{{1, nil, id("a")}, {1, nil, id("b")}, {2, "far", id("b")}, {2, "far", id("c")}} {
		exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, server_name) VALUES (?, ?, ?, 'deploy', '{}', 'succeeded', 'user', '1', 'x', ?)`, i+1, d.service, i+1, d.server)
		exec(`UPDATE deploys SET image_id = ? WHERE id = ?`, d.image, i+1)
	}
	// A built image has a row and no deploy yet; the app that used "e" on far is deleted.
	exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'serverdock.invalid/s1:b1', 1), (?, 'postgres:16', 1)`, id("d"), id("e"))
	exec(`UPDATE deploys SET image_removed_at = 5 WHERE id IN (1, 3, 4)`)
	s.Close()

	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]string{
		`SELECT group_concat(substr(image_id, 8, 1), '') FROM (SELECT image_id FROM managed_images ORDER BY image_id)`: "abd",
		`SELECT group_concat(id) FROM (SELECT id FROM deploys WHERE image_removed_at IS NOT NULL ORDER BY id)`:         "1",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

// What a build was built from: three columns a build from before has no value for.
func TestMigration0023BuildSource(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got string
	if err := s.R.QueryRow(`SELECT group_concat(name || '/' || type || '/' || "notnull", ',') FROM pragma_table_info('builds') WHERE name LIKE 'source\_%' ESCAPE '\'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "source_repo/TEXT/0,source_dockerfile/TEXT/0,source_dir/TEXT/0"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
