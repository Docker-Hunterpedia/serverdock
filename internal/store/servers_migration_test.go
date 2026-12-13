package store

import "testing"

// Migration 0018 (plan 0028): the servers table. A name is one server in any case,
// "local" is reserved, the state and the paired columns are checked, and a token hash
// or a certificate serial belongs to one server only.
func TestMigration0018ServersChecks(t *testing.T) {
	s, err := openWithT(t, t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	const cols = `INSERT INTO servers(name, state, enroll_hash, enroll_expires_at, cert_serial, cert_sha256, created_at, updated_at) VALUES `
	ins := func(vals string) error {
		_, err := s.W.Exec(cols + vals)
		return err
	}
	if err := ins(`('web1', 'pending', x'01', 't', NULL, NULL, 'x', 'x')`); err != nil {
		t.Fatalf("a pending row: %v", err)
	}
	if err := ins(`('db1', 'enrolled', NULL, NULL, 'ab', 'cd', 'x', 'x')`); err != nil {
		t.Fatalf("an enrolled row: %v", err)
	}
	for name, vals := range map[string]string{
		"same name, other case":    `('WEB1', 'pending', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"reserved local":           `('LOCAL', 'pending', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"empty name":               `('', 'pending', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"long name":                `('aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'pending', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"unknown state":            `('a', 'paused', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"hash without expiry":      `('a', 'pending', x'02', NULL, NULL, NULL, 'x', 'x')`,
		"enrolled without serial":  `('a', 'enrolled', NULL, NULL, NULL, NULL, 'x', 'x')`,
		"serial while pending":     `('a', 'pending', NULL, NULL, 'ef', 'gh', 'x', 'x')`,
		"serial without sha256":    `('a', 'enrolled', NULL, NULL, 'ef', NULL, 'x', 'x')`,
		"token hash used twice":    `('a', 'pending', x'01', 't', NULL, NULL, 'x', 'x')`,
		"certificate serial twice": `('a', 'enrolled', NULL, NULL, 'ab', 'zz', 'x', 'x')`,
	} {
		if err := ins(vals); err == nil {
			t.Errorf("%s: a bad row was accepted", name)
		}
	}
	var n int
	if err := s.W.QueryRow(`SELECT count(*) FROM servers WHERE name = 'Web1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a lookup in another case found %d rows (%v), want 1", n, err)
	}
}
