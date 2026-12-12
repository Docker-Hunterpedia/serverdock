package store

import "testing"

// Migration 0015 (plan 0021): the policies table with its CHECKs, and the backups
// rebuild that adds the kind 'pre_update' while keeping every id, the id counter, the
// index and the restores that point at backups.
func TestBackupsRebuildKeepsIdsAndRestores(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:14]})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'db', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	n := 0
	bk := func(id int, kind, state string) {
		t.Helper()
		n++
		exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (?, 1, 'p/db', 'postgres', ?, ?, ?, 'x')`,
			id, kind, state, "k"+string(rune('a'+n)))
	}
	bk(1, "scheduled", "verified")
	bk(2, "manual", "running")
	bk(3, "pre_restore", "failed")
	bk(5, "scheduled", "deleted") // ids 4 was deleted: the counter is above the gaps
	exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (9, 1, 'p/db', 'postgres', 'manual', 'verified', 'k9', 'x')`)
	exec(`DELETE FROM backups WHERE id = 9`) // the counter stays at 9
	exec(`INSERT INTO restores(id, service_id, backup_id, pre_backup_id, state, started_at) VALUES (1, 1, 1, 3, 'succeeded', 'x')`)
	exec(`INSERT INTO restores(id, service_id, backup_id, state, started_at) VALUES (2, 1, 5, 'failed', 'x')`)
	s.Close()

	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ids, kinds string
	if err := s.R.QueryRow(`SELECT group_concat(id), group_concat(kind) FROM (SELECT id, kind FROM backups ORDER BY id)`).Scan(&ids, &kinds); err != nil {
		t.Fatal(err)
	}
	if ids != "1,2,3,5" || kinds != "scheduled,manual,pre_restore,scheduled" {
		t.Fatalf("rows after the rebuild: ids %s kinds %s", ids, kinds)
	}
	var r1, r2 int
	var pre *int
	if err := s.R.QueryRow(`SELECT (SELECT backup_id FROM restores WHERE id = 1), (SELECT pre_backup_id FROM restores WHERE id = 1), (SELECT backup_id FROM restores WHERE id = 2)`).Scan(&r1, &pre, &r2); err != nil {
		t.Fatal(err)
	}
	if r1 != 1 || pre == nil || *pre != 3 || r2 != 5 {
		t.Fatalf("restores point at %d/%v/%d, want 1/3/5", r1, pre, r2)
	}
	// The counter was carried over: the next id is above 9, the old maximum ever used.
	if _, err := s.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'p/db', 'postgres', 'pre_update', 'verified', 'knew', 'x')`); err != nil {
		t.Fatalf("pre_update refused: %v", err)
	}
	var next int
	if err := s.R.QueryRow(`SELECT max(id) FROM backups`).Scan(&next); err != nil || next != 10 {
		t.Fatalf("the next backup id is %d (%v), want 10: the counter was not carried over", next, err)
	}
	if _, err := s.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'p/db', 'postgres', 'bogus', 'verified', 'kb', 'x')`); err == nil {
		t.Fatal("an unknown kind was accepted")
	}
	var idx int
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'backups_service'`).Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("backups_service index: %d (%v)", idx, err)
	}
	rows, err := s.R.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Fatal("foreign_key_check found a violation")
	}
	rows.Close()
}

func TestAutoUpdatePoliciesChecks(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1.27.3', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
	} {
		if _, err := s.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ins := func(set string) error {
		_, err := s.W.Exec(`DELETE FROM auto_update_policies`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.W.Exec(`INSERT INTO auto_update_policies(service_id, enabled, level, approved_repo, set_by_kind, set_by_id, set_at` + set)
		return err
	}
	if err := ins(`) VALUES (1, 1, 'patch', 'docker.io/library/nginx', 'user', '1', 1)`); err != nil {
		t.Fatalf("a good row: %v", err)
	}
	for name, set := range map[string]string{
		"level":        `) VALUES (1, 1, 'major', 'r', 'user', '1', 1)`,
		"enabled":      `) VALUES (1, 2, 'patch', 'r', 'user', '1', 1)`,
		"repo empty":   `) VALUES (1, 1, 'patch', '', 'user', '1', 1)`,
		"half window":  `, window_start) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 60)`,
		"equal window": `, window_start, window_end) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 60, 60)`,
		"window range": `, window_start, window_end) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 60, 1440)`,
		"half cand":    `, candidate_ref) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, '1.2.4')`,
		"outcome":      `, last_outcome) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 'weird')`,
		"notify":       `, notify) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 'shout')`,
	} {
		if err := ins(set); err == nil {
			t.Errorf("%s: a bad row was accepted", name)
		}
	}
	if err := ins(`, window_start, window_end, candidate_ref, candidate_digest, last_outcome) VALUES (1, 1, 'minor', 'r', 'user', '1', 1, 1380, 120, '1.2.4', 'sha256:x', 'running')`); err != nil {
		t.Fatalf("a window that crosses midnight and a running marker: %v", err)
	}
	// A policy goes with its service.
	if _, err := s.W.Exec(`DELETE FROM services WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM auto_update_policies`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a policy outlived its service: %d (%v)", n, err)
	}
}

// A deploy that ends without the runner settles the marker in the same statement.
func TestAutoUpdateEndedTriggerSettlesTheMarker(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1.27.3', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	for _, c := range []struct{ status, outcome string }{{"superseded", "superseded"}, {"cancelled", "cancelled"}} {
		exec(`DELETE FROM auto_update_policies`)
		exec(`DELETE FROM deploys`)
		exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (5, 1, 1, 'auto_update', '{}', 'queued', 'system', 'system', 'x')`)
		exec(`INSERT INTO auto_update_policies(service_id, enabled, level, approved_repo, set_by_kind, set_by_id, set_at, last_outcome, last_deploy_id) VALUES (1, 1, 'patch', 'r', 'user', '1', 1, 'running', 5)`)
		exec(`UPDATE deploys SET status = ? WHERE id = 5`, c.status)
		var out string
		var at int64
		if err := s.R.QueryRow(`SELECT last_outcome, last_at FROM auto_update_policies`).Scan(&out, &at); err != nil || out != c.outcome || at == 0 {
			t.Fatalf("%s: marker %q at %d (%v)", c.status, out, at, err)
		}
	}
	// A deploy of another kind, or a marker that is not running, is left alone.
	exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (6, 1, 2, 'deploy', '{}', 'queued', 'user', '1', 'x')`)
	exec(`UPDATE auto_update_policies SET last_outcome = 'running', last_deploy_id = 6`)
	exec(`UPDATE deploys SET status = 'cancelled' WHERE id = 6`)
	var out string
	if err := s.R.QueryRow(`SELECT last_outcome FROM auto_update_policies`).Scan(&out); err != nil || out != "running" {
		t.Fatalf("a user deploy settled the marker: %q (%v)", out, err)
	}
}
