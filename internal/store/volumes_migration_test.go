package store

import (
	"fmt"
	"strings"
	"testing"
)

// Migration 0026 (plan 0042): backup targets, volume backups, spare volumes, switches and
// poolers, and the rebuild of backups and databases without their engine and kind lists. What
// must hold: every row and id stays, the restores and restore tests point at the same backups,
// an id that was used once is never used again, and the new CHECKs, keys and indexes refuse
// what the plan says they refuse.

const volService = `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
	VALUES (%d, 1, '%s', '%s', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`

// volumesSeed is the data that exists at schema n, with a deleted highest backup id.
func volumesSeed(n int) []string {
	var q []string
	if n >= 4 {
		q = append(q, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`,
			fmt.Sprintf(volService, 3, "db", "postgres:17.6-alpine"), fmt.Sprintf(volService, 4, "app", "nginx:1"))
	}
	if n >= 5 {
		q = append(q, `INSERT INTO service_volumes(id, service_id, kind, name, target, created_at) VALUES (2, 3, 'volume', 'data', '/var/lib/postgresql/data', 'x')`)
	}
	if n >= 9 {
		bk := `INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, started_at) VALUES (%d, 3, 'p/db', 'postgres', '%s', '%s', '%s', 10, 'ab', 'x')`
		q = append(q,
			`INSERT INTO databases(service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at) VALUES (3, 'postgres', 'app', 'app', '0 3 * * *', 'UTC', 5, 'x')`,
			fmt.Sprintf(bk, 1, "scheduled", "verified", "k1"), fmt.Sprintf(bk, 2, "pre_restore", "failed", "k2"),
			fmt.Sprintf(bk, 5, "manual", "deleted", "k5"), fmt.Sprintf(bk, 9, "manual", "verified", "k9"),
			`INSERT INTO restores(id, service_id, backup_id, pre_backup_id, state, started_at) VALUES (1, 3, 1, 2, 'succeeded', 'x')`,
			`DELETE FROM backups WHERE id = 9`) // the counter stays at 9
	}
	if n >= 16 {
		q = append(q, `UPDATE backups SET missing_at = 'gone' WHERE id = 5`)
	}
	if n >= 22 {
		q = append(q, `UPDATE databases SET restore_test_days = 7 WHERE service_id = 3`,
			`INSERT INTO restore_tests(id, service_id, backup_id, state, started_at, finished_at) VALUES (1, 3, 1, 'passed', 'x', 'y')`)
	}
	return q
}

func TestMigration0026FromEveryOlderSchema(t *testing.T) {
	for n := 1; n < 26; n++ {
		t.Run(fmt.Sprintf("from %d", n), func(t *testing.T) {
			dir := t.TempDir()
			s, err := openWithT(t, dir, Options{Migrations: builtin[:n]})
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range volumesSeed(n) {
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
			want := map[string]string{
				`SELECT count(*) FROM pragma_foreign_key_check`: "0",
				`SELECT count(*) FROM backup_targets`:           "0",
			}
			if n >= 5 {
				want[`SELECT id || '/' || name || '/' || (part = '') FROM service_volumes`] = "2/data/1"
			}
			if n >= 9 {
				want[`SELECT group_concat(id || '/' || kind || '/' || state || '/' || object_key || '/' || dump_bytes || '/' || (target_id IS NULL AND engine_version IS NULL)) FROM (SELECT * FROM backups ORDER BY id)`] = "1/scheduled/verified/k1/10/1,2/pre_restore/failed/k2/10/1,5/manual/deleted/k5/10/1"
				want[`SELECT service_id || '/' || engine || '/' || db_name || '/' || schedule_cron || '/' || keep || '/' || (engine_version IS NULL AND target_id IS NULL) FROM databases`] = "3/postgres/app/0 3 * * */5/1"
				want[`SELECT backup_id || '/' || pre_backup_id FROM restores WHERE id = 1`] = "1/2"
			}
			if n >= 16 {
				want[`SELECT missing_at FROM backups WHERE id = 5`] = "gone"
			}
			if n >= 22 {
				want[`SELECT restore_test_days FROM databases`] = "7"
				want[`SELECT backup_id || '/' || (engine_version IS NULL) FROM restore_tests`] = "1/1"
			}
			for q, w := range want {
				var got string
				if err := s.R.QueryRow(q).Scan(&got); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
				if got != w {
					t.Errorf("%s = %q, want %q", q, got, w)
				}
			}
			if n >= 9 {
				// The id of a deleted backup, the highest ever used, is not given out again.
				res, err := s.W.Exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (3, 'p/db', 'mongodb', 'pre_upgrade', 'running', 'new', 'x')`)
				if err != nil {
					t.Fatal(err)
				}
				if id, _ := res.LastInsertId(); id != 10 {
					t.Errorf("the next backup id is %d, want 10", id)
				}
				// The restore still holds its backup.
				if _, err := s.W.Exec(`DELETE FROM backups WHERE id = 1`); err == nil || !strings.Contains(err.Error(), fkFailed) {
					t.Errorf("deleting a restored backup: %v", err)
				}
			}
		})
	}
}

func TestMigration0026Rules(t *testing.T) {
	s, ok, no := volumesRules(t)
	target := func(cols, vals string) string {
		return `INSERT INTO backup_targets(` + cols + `, settings_json, marker, place_since, created_at, updated_at) VALUES (` + vals + `, '{}', 'm', 'x', 'x', 'x')`
	}
	ok(target("id, name, kind, is_default, state_archives, secret", `1, 's3', 's3', 1, 1, x'00'`))
	no(uniqueFailed, target("name, kind", `'s3', 'local'`))
	no(uniqueFailed, target("name, kind, is_default", `'b', 'local', 1`))
	no(uniqueFailed, target("name, kind, state_archives", `'b', 'sftp', 1`))
	no(checkFailed, target("name, kind", `'', 'local'`))
	no(checkFailed, target("name, kind, is_default", `'b', 'local', 2`))
	// A removed target keeps its row, without the secret and without a role.
	ok(target("id, name, kind, removed_at", `2, 'old', 'local', 'x'`))
	ok(target("name, kind", `'old', 'local'`)) // its name is free again
	no(checkFailed, target("name, kind, removed_at, secret", `'c', 's3', 'x', x'00'`))
	no(checkFailed, `UPDATE backup_targets SET removed_at = 'x' WHERE id = 1`)

	ok(`UPDATE service_volumes SET part = '3f9a1c2e' WHERE id = 2`)
	no(checkFailed, `UPDATE service_volumes SET part = 'abc' WHERE id = 2`)
	no(checkFailed, `INSERT INTO service_volumes(service_id, kind, host_path, target, part, created_at) VALUES (4, 'bind', '/srv/x', '/x', '3f9a1c2e', 'x')`)

	sched := func(vals string) string {
		return `INSERT INTO volume_schedules(service_id, volume, mode, keep, max_hold_min, target_id, created_at) VALUES (` + vals + `, 'x')`
	}
	ok(sched(`4, 'data', 'stop', 7, 30, 1`))
	no(uniqueFailed, sched(`4, 'data', 'live', 7, 30, NULL`))
	no(checkFailed, sched(`4, 'a', 'live', 0, 30, NULL`))
	no(checkFailed, sched(`4, 'b', 'live', 91, 30, NULL`))
	no(checkFailed, sched(`4, 'c', 'live', 7, 361, NULL`))
	no(fkFailed, sched(`4, 'd', 'live', 7, 30, 99`))

	copyRow := func(cols, vals string) string {
		return `INSERT INTO volume_backups(` + cols + `, service_ref, volume, kind, mode, started_at) VALUES (` + vals + `, 'p/app', 'data', 'manual', 'stop', 'x')`
	}
	ok(copyRow("id, service_id, state, object_key, target_id", `7, 4, 'verified', 'v1', 1`))
	no(checkFailed, copyRow("service_id, state, object_key", `4, 'done', 'v2'`))
	no(uniqueFailed, copyRow("service_id, state, object_key", `4, 'running', 'v1'`))
	no(fkFailed, copyRow("service_id, state, object_key, target_id", `4, 'running', 'v3', 99`))

	spare := func(vol, part, state, reason string) string {
		return `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, volume_backup_id, created_at, since)
			VALUES (4, '` + vol + `', '` + part + `', '` + state + `', '` + reason + `', '/data', 7, 'x', 'x')`
	}
	ok(spare("data", "aaaaaaaa", "ready", "restore"))
	no(uniqueFailed, spare("data", "bbbbbbbb", "filling", "restore")) // one not yet switched restore
	ok(spare("data", "bbbbbbbb", "kept", "restore"))
	ok(spare("data", "", "found", "found"))
	ok(spare("data", "cccccccc", "failed", "restore"))
	no(uniqueFailed, spare("data", "aaaaaaaa", "kept", "upgrade"))
	no(checkFailed, spare("data", "dddddddd", "live", "restore"))
	// ServerDock removes a failed row's volume by itself: no row a person decides on becomes one.
	no("cannot become a failed one", `UPDATE spare_volumes SET state = 'failed' WHERE state = 'found'`)
	no("cannot become a failed one", `UPDATE spare_volumes SET state = 'failed' WHERE state = 'kept'`)
	ok(`UPDATE spare_volumes SET state = 'kept' WHERE state = 'found'`)

	ok(`INSERT INTO volume_switches(id, service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, created_at)
		VALUES (5, 3, 'data', 'upgrade', '', 'aaaaaaaa', '/a', '/b', 'postgres:17', 'postgres:18', 'x')`)
	no(checkFailed, `UPDATE volume_switches SET from_command_json = '[' WHERE id = 5`)

	pooler := func(svc, db int, max, size int) string {
		return fmt.Sprintf(`INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (%d, %d, 'transaction', %d, %d, 'x')`, svc, db, max, size)
	}
	ok(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (3, 'postgres', 'app', 'app', 'x')`)
	no(fkFailed, pooler(4, 4, 200, 10)) // 4 is not a database
	no(checkFailed, pooler(4, 3, 9, 10))
	no(checkFailed, pooler(4, 3, 2001, 10))
	no(checkFailed, pooler(4, 3, 200, 51))
	ok(pooler(4, 3, 200, 10))

	// No id of the new tables is used twice.
	for del, ins := range map[string]string{
		`DELETE FROM volume_backups WHERE id = 7`:  copyRow("service_id, state, object_key", `4, 'running', 'v9'`),
		`DELETE FROM volume_switches WHERE id = 5`: `INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, created_at) VALUES (3, 'data', 'undo', '', '', '/a', '/a', 'i', 'i', 'x')`,
		`DELETE FROM backup_targets WHERE id = 2`:  target("name, kind", `'fresh', 'local'`),
	} {
		var max int64
		table := strings.Fields(del)[2]
		if err := s.R.QueryRow(`SELECT max(id) FROM ` + table).Scan(&max); err != nil {
			t.Fatal(err)
		}
		ok(`DELETE FROM ` + table + fmt.Sprintf(` WHERE id = %d`, max))
		res, err := s.W.Exec(ins)
		if err != nil {
			t.Fatalf("%s: %v", ins, err)
		}
		if id, _ := res.LastInsertId(); id <= max {
			t.Errorf("%s: id %d was used before (highest %d)", table, id, max)
		}
	}

	// What belongs to a service goes with it; the history of its copies stays.
	ok(`DELETE FROM services WHERE id = 4`)
	var left string
	if err := s.R.QueryRow(`SELECT (SELECT count(*) FROM volume_schedules) || '/' || (SELECT count(*) FROM spare_volumes) || '/' || (SELECT count(*) FROM db_poolers)
		|| '/' || (SELECT count(*) FROM volume_backups WHERE service_id IS NULL AND service_ref = 'p/app')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "0/0/0/1" {
		t.Errorf("after the service: %s", left)
	}
}

// volumesRules opens a fresh database with a project and two services.
func volumesRules(t *testing.T) (s *Store, ok func(string), no func(want, q string)) {
	t.Helper()
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ok = func(q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err != nil {
			t.Errorf("refused: %s: %v", q, err)
		}
	}
	no = func(want, q string) {
		t.Helper()
		if _, err := s.W.Exec(q); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q: %s", err, want, q)
		}
	}
	for _, q := range volumesSeed(5) {
		ok(q)
	}
	return s, ok, no
}
