package store

import "testing"

// Migration 0029 lifts, on a filled database, the pauses that restarts of ServerDock put on
// names of enrolled servers. Names of this server and Let's Encrypt's own pauses stay.
func TestMigration0029LiftsPausesOfEnrolledServers(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:28]})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(qs ...string) {
		t.Helper()
		for _, q := range qs {
			if _, err := s.W.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`,
		`INSERT INTO projects(id, name, created_at, server_name) VALUES (1, 'away', 'x', 'web1'), (2, 'here', 'x', NULL)`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x'), (2, 2, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	for _, d := range []struct {
		name    string
		service int
		le      int
	}{{"away.example.org", 1, 0}, {"le.example.org", 1, 1}, {"here.example.org", 2, 0}} {
		if _, err := s.W.Exec(`INSERT INTO domains(name, kind, service_id, acme_paused, acme_pause_streak, acme_le_paused, paused_until, created_at) VALUES (?, 'app', ?, 1, 2, ?, 'later', 'x')`, d.name, d.service, d.le); err != nil {
			t.Fatal(err)
		}
		if _, err := s.W.Exec(`INSERT INTO acme_restart_log(name, at) VALUES (?, 'x')`, d.name); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for name, want := range map[string]string{
		"away.example.org": "0/0/NULL/0",
		"le.example.org":   "1/2/'later'/1",
		"here.example.org": "1/2/'later'/1",
	} {
		var got string
		if err := s.R.QueryRow(`SELECT acme_paused || '/' || acme_pause_streak || '/' || quote(paused_until) || '/' ||
			(SELECT count(*) FROM acme_restart_log l WHERE l.name = d.name) FROM domains d WHERE name = ?`, name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
