package store

import "testing"

// Migration 0029 (plan 0044) on a filled database of the version before: a Git source that
// exists does not read the file, a deleted app revokes its upload token and the token stays an
// upload token, and a wait goes with its jobs.
func TestMigration0029OnAFilledDatabase(t *testing.T) {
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
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
		`INSERT INTO services(id, project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (1, 1, 'web', 'nginx:1', 80, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (1, 'git', 'https://example.com/a.git', 'main', 'Dockerfile', '.', 'x', 'x')`)
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	one := func(q string) (v string) {
		t.Helper()
		if err := s.R.QueryRow(q).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	if got := one(`SELECT quote(config_path) || (SELECT quote(run_json) FROM services) FROM git_sources`); got != "NULLNULL" {
		t.Errorf("an existing source: %s", got)
	}
	exec(`INSERT INTO users(id, username, created_at) VALUES (1, 'a', 1)`,
		`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, upload_only, upload_service_id) VALUES (1, 1, 'ci', 'sd_x', x'01', 'write', 1, 2, 1, 1)`,
		`INSERT INTO jobs(id, kind, lock_key, state, payload_json, actor_kind, actor_id, actor_blob, enqueued_at, run_after, timeout_s, created_at)
			VALUES (1, 'deploy', 'service:1', 'queued', '{}', 'user', '1', '{}', 'x', 'x', 1, 'x'), (2, 'deploy', 'service:1', 'queued', '{}', 'user', '1', '{}', 'x', 'x', 1, 'x')`,
		`INSERT INTO job_waits(job_id, after_job_id) VALUES (2, 1)`,
		`DELETE FROM jobs WHERE id = 1`,
		`DELETE FROM services WHERE id = 1`)
	if got := one(`SELECT (revoked_at IS NOT NULL) || '/' || upload_only || '/' || quote(upload_service_id) FROM api_tokens`); got != "1/1/NULL" {
		t.Errorf("the token of a deleted app: %s", got)
	}
	if got := one(`SELECT count(*) || '/' || (SELECT count(*) FROM pragma_foreign_key_check) FROM job_waits`); got != "0/0" {
		t.Errorf("waits left: %s", got)
	}
	for name, q := range map[string]string{
		"an upload token with read scope": `INSERT INTO api_tokens(user_id, name, prefix, hash, scope, created_at, expires_at, upload_only) VALUES (1, 'a', 'sd_y', x'02', 'read', 1, 2, 1)`,
		"a job that waits for itself":     `INSERT INTO job_waits(job_id, after_job_id) VALUES (2, 2)`,
		"an account without a template":   `INSERT INTO compose_stacks(project_id, source, account, applied_at) VALUES (1, 'file', 'unclaimed', 'x')`,
	} {
		if _, err := s.W.Exec(q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
