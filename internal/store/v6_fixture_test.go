package store_test

import (
	"context"
	"database/sql"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

var updateV6 = flag.Bool("update-v6", false, "regenerate testdata/v6.db from testdata/v5.db (a new migration never edits it: add v7.db instead)")

const (
	fixtureCertKey   = "fixture-not-a-real-private-key"
	fixtureUploadDom = "files.example.com"
)

// TestGenerateV6Fixture rebuilds testdata/v6.db the way v5.db was made: it opens a
// copy of the frozen previous fixture (v5.db) with the real migration list, so
// migration 0006 runs, adds the rows below with plain SQL, and writes one clean file
// with VACUUM INTO. Run it with -update-v6 only to create the file; the file is then
// frozen. The rows: an automatic app domain with an error and a failure time, an
// uploaded-certificate app domain with one stored certificate whose key is sealed under
// the fixed test key of v3.db (a made-up key, which is also the key id recorded in meta),
// the panel domain, and two restart-log rows for a name that has no domain row any more.
func TestGenerateV6Fixture(t *testing.T) {
	if !*updateV6 {
		t.Skip("pass -update-v6 to regenerate testdata/v6.db")
	}
	ctx := context.Background()
	dir := fixtureDir(t, "v5.db")
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := box.Seal("domain_certificates/"+fixtureUploadDom+"/key", []byte(fixtureCertKey))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.W.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE meta SET value = 'v6' WHERE key = 'fixture'`)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, test_certs, acme_started_at, cert_error_code, cert_error_detail, cert_error_at, cert_fail_times, created_at)
		VALUES (1, 'app.example.com', 'app', 1, 'acme', 1, ?, 'acme_connection', 'could not connect', ?, '["2026-12-01T10:00:00.000Z"]', ?)`, ts, ts, ts)
	exec(`INSERT INTO domains(id, name, kind, service_id, cert_source, created_at) VALUES (2, ?, 'app', 1, 'upload', ?)`, fixtureUploadDom, ts)
	exec(`INSERT INTO domains(id, name, kind, created_at) VALUES (3, 'panel.example.com', 'panel', ?)`, ts)
	exec(`INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (2, 'fixture-chain-not-a-real-certificate', ?, 'aa', 'Fixture CA', '["files.example.com"]', ?, '2036-11-22T10:00:00.000Z', 0, 'user', '1', ?)`, key, ts, ts)
	exec(`INSERT INTO acme_restart_log(name, at) VALUES ('gone.example.com', ?)`, ts)
	exec(`INSERT INTO acme_restart_log(name, at) VALUES ('gone.example.com', ?)`, "2026-11-22T10:01:00.000Z")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := filepath.Join("testdata", "v6.db")
	_ = os.Remove(out)
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, out); err != nil {
		t.Fatal(err)
	}
}

// testdata/v6.db is a database as the end of M4a step 2 leaves a server with domains.
// It must keep opening with the real migration list, every row must survive later
// migrations, and the uploaded key must open with the fixture key under its AAD, and
// only under it.
func TestV6FixtureOpensAndKeepsItsRows(t *testing.T) {
	ctx := context.Background()
	dir := fixtureDir(t, "v6.db")
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("the v6 fixture no longer opens with the builtin migrations: %v", err)
	}
	defer s.Close()
	var maxV int
	if err := s.R.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&maxV); err != nil || maxV < 6 {
		t.Fatalf("max version %d %v", maxV, err)
	}
	for tbl, want := range map[string]int{"projects": 1, "services": 1, "service_env_versions": 1, "registries": 1, "deploys": 1,
		"domains": 3, "domain_certificates": 1, "acme_restart_log": 2} {
		var n int
		if err := s.R.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d rows, want %d (%v)", tbl, n, want, err)
		}
	}
	var test, paused, streak int
	var code string
	if err := s.R.QueryRow(`SELECT test_certs, acme_paused, acme_pause_streak, cert_error_code FROM domains WHERE name = 'app.example.com'`).Scan(&test, &paused, &streak, &code); err != nil ||
		test != 1 || paused != 0 || streak != 0 || code != "acme_connection" {
		t.Errorf("app.example.com: %d %d %d %q %v", test, paused, streak, code, err)
	}
	var kind string
	if err := s.R.QueryRow(`SELECT kind FROM domains WHERE name = 'panel.example.com' AND service_id IS NULL`).Scan(&kind); err != nil || kind != "panel" {
		t.Errorf("panel domain: %q %v", kind, err)
	}
	box, err := secretbox.New(fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	var ct []byte
	if err := s.R.QueryRow(`SELECT key_ciphertext FROM domain_certificates WHERE domain_id = 2`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if pt, err := box.Open("domain_certificates/"+fixtureUploadDom+"/key", ct); err != nil || string(pt) != fixtureCertKey {
		t.Errorf("uploaded key: %v", err)
	}
	if _, err := box.Open("domain_certificates/app.example.com/key", ct); err == nil {
		t.Error("the uploaded key opens under another domain's AAD")
	}
	if ok, err := secretbox.CiphertextsExist(ctx, s.R, secretbox.AppColumns()); err != nil || !ok {
		t.Errorf("AppColumns do not see the fixture's ciphertexts: %v %v", ok, err)
	}
	ro, err := store.OpenReadOnly(dir, store.ReadOnlyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if res, err := audit.Verify(ctx, ro.DB); err != nil || !res.OK {
		t.Errorf("audit chain: %+v %v", res, err)
	}
}
