package store

import "testing"

// Migration 0035 (plan 0052) on a filled database of v0.2.1 (schema 33): no service that
// exists is stopped by it, and its jobs are indexed by their lock.
func TestMigration0035OnAFilledDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:33]})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, timeout_s, payload_json, enqueued_at, run_after, created_at) VALUES ('deploy', 'service:1', 'succeeded', 'user', '1', '{}', 60, '{}', 'x', 'x', 'x')`,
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
		`SELECT quote(stopped_at) || quote(stop_job_id) || quote(stopped_by_kind) || stopped_by_admin || refused_push_stopped FROM services`: "NULLNULLNULL00",
		`SELECT count(*) FROM jobs`: "1",
		`SELECT group_concat(name) FROM sqlite_master WHERE type = 'index' AND name IN ('jobs_lock', 'jobs_power')`: "jobs_lock,jobs_power",
		`PRAGMA integrity_check`: "ok",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", q, got, err, want)
		}
	}
}
