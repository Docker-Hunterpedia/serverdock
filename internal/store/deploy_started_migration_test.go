package store

import "testing"

// Migration 0038 (plan 0067) on a filled database: no channel asks to hear about deploys
// after it, and no deploy is waiting for an end.
func TestMigration0038OnAFilledDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:37]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO notify_channels(name, kind, enabled, config_json, created_at, updated_at) VALUES ('ops', 'webhook', 1, '{}', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]string{
		`SELECT deploys FROM notify_channels`:                              "0",
		`SELECT count(*) FROM deploys WHERE start_told IS NOT NULL`:        "0",
		`SELECT name FROM sqlite_master WHERE name = 'deploys_start_told'`: "deploys_start_told",
		`PRAGMA integrity_check`:                                           "ok",
	} {
		var got string
		if err := s.R.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", q, got, err, want)
		}
	}
}
