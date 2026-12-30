package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Migration 0036 (plan 0063, S6) builds the domains table again. On a database made by every
// earlier migration, with rows in every table that points at domains: nothing else of the
// schema changes, no row is lost or changed, the references hold, and the rules of the new
// kind are there.
func TestMigration0036RebuildsDomains(t *testing.T) {
	at := slices.IndexFunc(builtin, func(m Migration) bool { return m.Version == 36 })
	if at < 0 {
		t.Fatal("no migration 36")
	}
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:at]})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	for id, name := range map[int]string{1: "web", 2: "game"} {
		exec(fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (%d, 1, '%s', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, name))
	}
	exec(`INSERT INTO certificates(id, name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'own', 'c', x'00', 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`)
	exec(`INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, token, state, created_at, updated_at) VALUES (1, 'example.com', 'z', 'a', x'00', 'ok', 'x', 'x')`)
	exec(`INSERT INTO domains(id, name, kind, created_at, route_error) VALUES (1, 'panel.example.com', 'panel', 'x', 'kept')`)
	exec(`INSERT INTO domains(id, name, kind, service_id, created_at, zone_id, challenge, proxied) VALUES (2, '*.example.com', 'app', 1, 'x', 1, 'dns', 1)`)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, certificate_id, created_at) VALUES (3, 'shop.example.com', 'app', 1, 'upload', 1, 'x')`)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at, redirect_to_id, redirect_permanent, served_by_id)
		VALUES (4, 'old.example.com', 'app', 1, 'upload', 'x', 3, 1, 2)`)
	exec(`INSERT INTO domains(id, name, kind, service_id, created_at) VALUES (9, 'gone.example.com', 'app', 1, 'x')`)
	exec(`DELETE FROM domains WHERE id = 9`) // its id must never come back
	exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (4, 'c', x'00', 's', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`)
	exec(`INSERT INTO dns_records(zone_id, domain_id, kind, type, name, content, state, cf_record_id, created_at, updated_at)
		VALUES (1, 2, 'address', 'A', '*.example.com', '192.0.2.1', 'ok', 'r', 'x', 'x')`)
	exec(`INSERT INTO preview_settings(project_id, provider, repo_url, base_domain, hook_public_id, created_at, updated_at, wildcard_id)
		VALUES (1, 'gitlab', 'https://git.example.com/a/b', 'example.com', NULL, 'x', 'x', 2)`)
	exec(`INSERT INTO site_certificates(domain_id, source, state, requested_at) VALUES (3, 'own', 'requested', 'x')`)
	exec(`INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, public, allow_json, created_at, updated_at)
		VALUES (2, 'tcp', 25565, 25565, 'plain', 1, '[]', 1, 1)`)

	pointing := []string{"domains", "domain_certificates", "dns_records", "preview_settings", "site_certificates"}
	// Every table that points at domains is one of the list, so the test cannot miss a new one.
	found := queryLines(t, s, `SELECT DISTINCT m.name FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table' AND f."table" = 'domains' ORDER BY 1`)
	for _, table := range found {
		if !slices.Contains(pointing, table) {
			t.Fatalf("%s points at domains and has no rows here", table)
		}
	}
	rows := func() map[string][]string {
		out := map[string][]string{}
		for _, table := range pointing {
			cols := queryLines(t, s, `SELECT name FROM pragma_table_info('`+table+`') WHERE name <> 'status_page_id' ORDER BY cid`)
			out[table] = queryLines(t, s, `SELECT quote(`+strings.Join(cols, `) || '|' || quote(`)+`) FROM `+table+` ORDER BY 1`)
			if len(out[table]) == 0 {
				t.Fatalf("%s has no rows", table)
			}
		}
		return out
	}
	schema := func() map[string]string {
		out := map[string]string{}
		for _, line := range queryLines(t, s, `SELECT type || ' ' || name || char(1) || ifnull(sql, '') FROM sqlite_master ORDER BY 1`) {
			name, sql, _ := strings.Cut(line, "\x01")
			out[name] = sql
		}
		return out
	}
	wantRows, wantSchema := rows(), schema()
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}

	got := schema()
	for name, sql := range wantSchema {
		if name != "table domains" && got[name] != sql {
			t.Errorf("%s changed:\n was %s\n is  %s", name, sql, got[name])
		}
	}
	for name := range got {
		if _, old := wantSchema[name]; !old && !strings.Contains(name, "status_") {
			t.Errorf("new object %s", name)
		}
	}
	for table, want := range wantRows {
		if have := rows()[table]; !slices.Equal(have, want) {
			t.Errorf("%s:\n was %v\n is  %v", table, want, have)
		}
	}
	if bad := queryLines(t, s, `SELECT "table" || ' ' || ifnull(rowid, '') FROM pragma_foreign_key_check`); len(bad) != 0 {
		t.Errorf("foreign keys: %v", bad)
	}

	exec(`INSERT INTO status_pages(id, title, created_at) VALUES (1, 'Shop', 0)`)
	exec(`INSERT INTO domains(name, kind, status_page_id, created_at) VALUES ('status.example.net', 'status', 1, 'x')`)
	if ids := queryLines(t, s, `SELECT id FROM domains WHERE kind = 'status'`); !slices.Equal(ids, []string{"10"}) {
		t.Errorf("the new id is %v, want 10: 9 was used by a removed domain", ids)
	}
	for what, q := range map[string]string{
		"a status name without a page":  `INSERT INTO domains(name, kind, created_at) VALUES ('a.example.net', 'status', 'x')`,
		"a status name with a service":  `INSERT INTO domains(name, kind, service_id, status_page_id, created_at) VALUES ('b.example.net', 'status', 1, 1, 'x')`,
		"an app's name with a page":     `INSERT INTO domains(name, kind, service_id, status_page_id, created_at) VALUES ('c.example.net', 'app', 1, 1, 'x')`,
		"an app's name with no service": `INSERT INTO domains(name, kind, created_at) VALUES ('d.example.net', 'app', 'x')`,
		"a second name of one page":     `INSERT INTO domains(name, kind, status_page_id, created_at) VALUES ('e.example.net', 'status', 1, 'x')`,
		"an uploaded certificate":       `UPDATE domains SET cert_source = 'upload' WHERE kind = 'status'`,
		"test certificates":             `UPDATE domains SET test_certs = 1 WHERE kind = 'status'`,
		"a wildcard":                    `INSERT INTO domains(name, kind, status_page_id, created_at) VALUES ('*.example.net', 'status', 1, 'x')`,
		"a tunnel":                      `UPDATE domains SET via = 'tunnel' WHERE kind = 'status'`,
		"a DNS check":                   `UPDATE domains SET zone_id = 1 WHERE kind = 'status'`,
		"a redirect":                    `UPDATE domains SET redirect_to_id = 3 WHERE kind = 'status'`,
		"a renamed domain":              `UPDATE domains SET name = 'f.example.net' WHERE id = 3`,
		"a second panel":                `INSERT INTO domains(name, kind, created_at) VALUES ('g.example.net', 'panel', 'x')`,
		"a certificate on the panel":    `UPDATE domains SET certificate_id = 1 WHERE id = 1`,
		"a forward of the web port": `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, public, allow_json, created_at, updated_at)
			VALUES (1, 'tcp', 2000, 80, 'plain', 1, '[]', 1, 1)`,
	} {
		if _, err := s.W.Exec(q); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	// Removing the page takes its name with it; removing a domain still queues its records.
	exec(`DELETE FROM status_pages WHERE id = 1`)
	exec(`DELETE FROM domains WHERE id = 2`)
	if left := queryLines(t, s, `SELECT kind FROM domains WHERE kind = 'status' UNION ALL SELECT state FROM dns_records`); !slices.Equal(left, []string{"delete_pending"}) {
		t.Errorf("after the deletes: %v", left)
	}
}

func queryLines(t *testing.T, s *Store, q string) []string {
	t.Helper()
	rows, err := s.R.Query(q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
