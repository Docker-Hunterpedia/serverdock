package store

import "testing"

// Migration 0038 (plan 0053) on a filled database (schema 37): no service that exists is
// separated or cut from the internet by it, and nothing is pending.
func TestMigration0038OnAFilledDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:37]})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
	} {
		if _, err := s.W.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]string{
		`SELECT no_internet || ',' || network_rev || ',' || network_applied_rev FROM services`: "0,0,0",
		`SELECT count(*) FROM networks`:        "0",
		`SELECT count(*) FROM network_members`: "0",
		`PRAGMA integrity_check`:               "ok",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", q, got, err, want)
		}
	}
}
