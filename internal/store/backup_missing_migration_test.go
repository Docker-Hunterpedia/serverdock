package store

import "testing"

// Migration 0016 (plan 0026 C): missing_at on the backups table 0015 rebuilt. A database
// at 0015 with rows in every state keeps them all, gets a NULL missing_at, and accepts
// the one-write "deleted and missing" update; the list refuses 0016 without 0015.
func TestMigration0016BackupMissing(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:15]})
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
	for i, st := range []string{"verified", "verified", "running", "failed", "deleted", "verified"} {
		exec(`INSERT INTO backups(id, service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (?, 1, 'p/db', 'postgres', 'scheduled', ?, ?, 'x')`,
			i+1, st, "k"+string(rune('a'+i)))
	}
	exec(`INSERT INTO restores(id, service_id, backup_id, state, started_at) VALUES (1, 1, 2, 'succeeded', 'x')`)
	s.Close()

	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n, nulls int
	var states string
	if err := s.R.QueryRow(`SELECT count(*), count(*) FILTER (WHERE missing_at IS NULL), group_concat(state) FROM (SELECT state, missing_at FROM backups ORDER BY id)`).Scan(&n, &nulls, &states); err != nil {
		t.Fatal(err)
	}
	if n != 6 || nulls != 6 || states != "verified,verified,running,failed,deleted,verified" {
		t.Fatalf("rows after 0016: %d %d %s", n, nulls, states)
	}
	if _, err := s.W.Exec(`UPDATE backups SET state = 'deleted', missing_at = 'now' WHERE id = 2 AND state = 'verified'`); err != nil {
		t.Fatal(err)
	}
	var r int
	if err := s.R.QueryRow(`SELECT backup_id FROM restores WHERE id = 1`).Scan(&r); err != nil || r != 2 {
		t.Fatalf("restore: %d %v", r, err)
	}
	// The 0015 rebuild's id counter and index survive.
	var idx int
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'backups_service'`).Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("index: %d %v", idx, err)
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

// The runner refuses 0016 without 0015 (a gap in the numbers).
func TestMigration0016NeedsTheEarlierOnes(t *testing.T) {
	l := append([]Migration(nil), builtin[:14]...)
	l = append(l, builtin[15])
	if err := checkList(l); err == nil {
		t.Fatal("0016 without 0015 was accepted")
	}
	if builtin[15].Version != 16 || builtin[15].Name != "0016_backup_missing" && builtin[15].Name != "0016_backup_missing.sql" {
		t.Fatalf("%+v", builtin[15].Name)
	}
}
