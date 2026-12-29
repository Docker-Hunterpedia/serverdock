package store

import "testing"

// Migration 0033 (ADR 0057): the passkeys that exist are marked, new ones are not.
func TestMigration0033MarksThePasskeysThatExist(t *testing.T) {
	dir := t.TempDir()
	s, err := openWithT(t, dir, Options{Migrations: builtin[:32]})
	if err != nil {
		t.Fatal(err)
	}
	add := func(cred string) {
		t.Helper()
		if _, err := s.W.Exec(`INSERT INTO passkeys(user_id, credential_id, public_key, algorithm, aaguid, user_handle, name, rp_id, created_at) VALUES (1, ?, x'01', -7, x'00', x'02', 'k', 'panel.example.com', 1)`, []byte(cred)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.W.Exec(`INSERT INTO users(id, username, created_at) VALUES (1, 'a', 1)`); err != nil {
		t.Fatal(err)
	}
	add("old1")
	add("old2")
	s.Close()
	if s, err = openWithT(t, dir, Options{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	add("new")
	var got string
	if err := s.R.QueryRow(`SELECT group_concat(CAST(credential_id AS TEXT) || handle_unsure, ' ') FROM (SELECT * FROM passkeys ORDER BY id)`).Scan(&got); err != nil || got != "old11 old21 new0" {
		t.Errorf("%q %v", got, err)
	}
}
