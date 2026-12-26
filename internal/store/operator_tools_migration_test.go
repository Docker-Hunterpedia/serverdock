package store

import (
	"strings"
	"testing"
)

// Migration 0022 (plan 0038): two rebuilds that keep every row, id and counter, and the CHECKs
// and triggers of the new columns and tables.

// upTo21 opens a database at 0021 with one project and two services.
func upTo21(t *testing.T, dir string) (exec func(string, ...any), closeDB func()) {
	t.Helper()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:21]})
	if err != nil {
		t.Fatal(err)
	}
	exec = func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	for id, name := range map[int]string{1: "web", 2: "api"} {
		exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, 1, ?, 'nginx:1', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`, id, name)
	}
	return exec, func() { s.Close() }
}

func TestMigration0022KeepsTaskRunsAndChannels(t *testing.T) {
	dir := t.TempDir()
	exec, closeDB := upTo21(t, dir)
	exec(`INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, next_at, created_at, updated_at) VALUES (4, 1, 'nightly', '0 3 * * *', 'UTC', '["a"]', 60, 99, 1, 1)`)
	exec(`INSERT INTO task_runs(id, service_id, kind, cron_id, version, manual, state, container_id, scheduled_at, started_at, deadline_at) VALUES (7, 1, 'cron', 4, 2, 1, 'running', 'cid', 5, 6, 66)`)
	exec(`INSERT INTO task_runs(id, service_id, kind, cron_id, state, started_at, finished_at, exit_code, reason, output, output_cut) VALUES (8, 1, 'cron', 4, 'failed', 6, 7, 3, 'why', 'text', 1)`)
	exec(`INSERT INTO task_runs(id, service_id, kind, cron_id, state, started_at, finished_at) VALUES (20, 1, 'cron', 4, 'succeeded', 6, 7)`)
	exec(`DELETE FROM task_runs WHERE id = 20`)
	exec(`INSERT INTO notify_channels(id, name, kind, enabled, config_json, secret, created_at, updated_at, last_sent_at, last_error, last_attempt_at) VALUES (3, 'ops', 'telegram', 0, '{"a":1}', x'01', 1, 2, 3, 'no', 4)`)
	exec(`INSERT INTO notify_channels(id, name, kind, config_json, created_at, updated_at) VALUES (9, 'x', 'webhook', '{}', 1, 1)`)
	exec(`DELETE FROM notify_channels WHERE id = 9`)
	closeDB()

	s, err := openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	str := func(q string) (v string) {
		t.Helper()
		if err := s.R.QueryRow(q).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	if got := str(`SELECT group_concat(id || '/' || kind || '/' || cron_id || '/' || ifnull(version, '-') || '/' || manual || '/' || state || '/' || ifnull(container_id, '-') || '/' || ifnull(scheduled_at, '-') || '/' || started_at || '/' || ifnull(deadline_at, '-') || '/' || ifnull(exit_code, '-') || '/' || reason || '/' || output || '/' || output_cut) FROM (SELECT * FROM task_runs ORDER BY id)`); got != "7/cron/4/2/1/running/cid/5/6/66/-///0,8/cron/4/-/0/failed/-/-/6/-/3/why/text/1" {
		t.Errorf("task_runs after the rebuild: %s", got)
	}
	if got := str(`SELECT name || '/' || kind || '/' || enabled || '/' || config_json || '/' || hex(secret) || '/' || created_at || '/' || updated_at || '/' || last_sent_at || '/' || last_error || '/' || last_attempt_at || '/' || (projects_json IS NULL) FROM notify_channels WHERE id = 3`); got != `ops/telegram/0/{"a":1}/01/1/2/3/no/4/1` {
		t.Errorf("notify_channels after the rebuild: %s", got)
	}
	if got := str(`SELECT group_concat(name) FROM (SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'task_runs' AND name LIKE 'task_runs%' ORDER BY name)`); got != "task_runs_cron,task_runs_deploy,task_runs_running,task_runs_service" {
		t.Errorf("indexes: %s", got)
	}
	// An id is never used twice: both counters stand above the deleted maximum.
	for q, above := range map[string]int64{
		`INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (1, 'run', 'running', 1, '["ls"]')`: 20,
		`INSERT INTO notify_channels(name, kind, config_json, created_at, updated_at) VALUES ('d', 'discord', '{}', 1, 1)`:   9,
	} {
		res, err := s.W.Exec(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if id, _ := res.LastInsertId(); id <= above {
			t.Errorf("new id %d, want above %d", id, above)
		}
	}
	if got := str(`SELECT count(*) FROM pragma_foreign_key_check`); got != "0" {
		t.Errorf("%s broken foreign keys", got)
	}
	// Deleting the service still takes its runs along.
	if _, err := s.W.Exec(`DELETE FROM services WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if got := str(`SELECT count(*) FROM task_runs`); got != "0" {
		t.Errorf("%s runs left after the service was deleted", got)
	}
}

func TestMigration0022Rules(t *testing.T) {
	dir := t.TempDir()
	_, closeDB := upTo21(t, dir)
	closeDB()
	s, err := openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ok := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err != nil {
			t.Errorf("refused: %s: %v", q, err)
		}
	}
	no := func(want, q string, args ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q: %s", err, want, q)
		}
	}
	const check = "CHECK constraint failed"

	no(check, `INSERT INTO task_runs(service_id, kind, state, started_at) VALUES (1, 'run', 'running', 1)`)                              // no command
	no(check, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (1, 'after_deploy', 'running', 1, '[]')`) // no deploy

	ok(`INSERT INTO users(id, username, created_at) VALUES (1, 'admin', 1)`)
	ok(`INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, can_propose) VALUES (1, 1, 'ai', 'sd_', x'01', 'read', 1, 2, 1)`)
	no(check, `INSERT INTO api_tokens(id, user_id, name, prefix, hash, scope, created_at, expires_at, can_propose) VALUES (2, 1, 'w', 'sd_', x'02', 'write', 1, 2, 1)`)
	no(check, `UPDATE api_tokens SET scope = 'admin' WHERE id = 1`)

	const cr = `INSERT INTO change_requests(token_id, token_name, action, target, service_id, risk, input_json, reason, state, created_at, expires_at, decided_at) VALUES (1, 'ai', 'services.restart', 'p/web', 1, `
	ok(cr + `'mutate', '{}', 'r', 'pending', 1, 2, NULL)`)
	no(check, cr+`'read', '{}', 'r', 'pending', 1, 2, NULL)`)
	no(check, cr+`'mutate', '{}', 'r', 'done', 1, 2, NULL)`) // decided, but when?
	no(check, cr+`'mutate', '{}', ?, 'pending', 1, 2, NULL)`, strings.Repeat("a", 1001))
	ok(`DELETE FROM api_tokens WHERE id = 1`) // the request outlives its token

	ok(`INSERT INTO service_file_versions(id, service_id, version, ciphertext, paths_json, actor_kind, actor_id, created_at) VALUES (1, 1, 1, x'01', '[]', 'user', '1', 'x')`)
	ok(`UPDATE services SET file_version_id = 1 WHERE id = 1`)
	no("same service", `UPDATE services SET file_version_id = 1 WHERE id = 2`)
	no("immutable", `UPDATE service_file_versions SET ciphertext = x'02' WHERE id = 1`)
	no("FOREIGN KEY", `DELETE FROM service_file_versions WHERE id = 1`)

	no(check, `INSERT INTO notify_channels(name, kind, config_json, created_at, updated_at, projects_json) VALUES ('a', 'ntfy', '{}', 1, 1, 'x')`)
	ok(`DELETE FROM services WHERE id = 1`) // with its current file version
}
