package store

import "testing"

// Migration 0013 adds quiet and digested_at to alerts. A row written before it stays
// loud (quiet = 0) and unreported (digested_at NULL), and 0012's send_state list accepts
// 'digest', which a handled alert uses.
func TestMigration0013KeepsOldRowsLoud(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:12]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO alerts(key, kind, title, first_at, last_at, count, send_state) VALUES ('disk_low:data', 'disk_low', 'Disk space low', 1, 1, 1, 'sent')`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = openWithT(t, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var quiet int
	var digested *int64
	if err := s.R.QueryRow(`SELECT quiet, digested_at FROM alerts WHERE key = 'disk_low:data'`).Scan(&quiet, &digested); err != nil {
		t.Fatal(err)
	}
	if quiet != 0 || digested != nil {
		t.Fatalf("an old row is quiet=%d digested_at=%v: existing kinds must stay loud", quiet, digested)
	}
	if _, err := s.W.Exec(`INSERT INTO alerts(key, kind, title, first_at, last_at, count, send_state, quiet) VALUES ('h', 'shield', 't', 1, 1, 1, 'digest', 1)`); err != nil {
		t.Fatalf("a handled row is refused by the real schema: %v", err)
	}
	if _, err := s.W.Exec(`INSERT INTO alerts(key, kind, title, first_at, last_at, count, quiet) VALUES ('bad', 'shield', 't', 1, 1, 1, 2)`); err == nil {
		t.Fatal("quiet accepts a value other than 0 and 1")
	}
}
