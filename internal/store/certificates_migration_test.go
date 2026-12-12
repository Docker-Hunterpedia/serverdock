package store_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

var storedCertCols = []string{"id", "name", "chain_pem", "key_ciphertext", "sha256", "issuer", "sans_json", "not_before", "not_after",
	"cloudflare_origin", "moved_from", "actor_kind", "actor_id", "uploaded_at"}

// Migration 0017 on a fresh database: the table, the domains column, the index and both
// triggers exist, and the table is STRICT.
func TestFreshDatabaseHasTheStoredCertificatesSchema(t *testing.T) {
	s := openFresh(t)
	if got := columnsOf(t, s, "certificates"); !sameList(got, storedCertCols) {
		t.Errorf("certificates columns:\n got %v\nwant %v", got, storedCertCols)
	}
	var strict int
	if err := s.R.QueryRow(`SELECT strict FROM pragma_table_list WHERE name = 'certificates'`).Scan(&strict); err != nil || strict != 1 {
		t.Errorf("strict=%d %v", strict, err)
	}
	var n int
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'certificates' AND sql LIKE '%AUTOINCREMENT%'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("AUTOINCREMENT: %d %v", n, err)
	}
	if err := s.R.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type IN ('trigger', 'index') AND name IN ('domains_certificate', 'domains_certificate_kind_ins', 'domains_certificate_kind_upd')`).Scan(&n); err != nil || n != 3 {
		t.Errorf("index and triggers: %d %v", n, err)
	}
}

// A database from the 0006 era (testdata/v6.db: an automatic domain, an upload domain with one
// stored certificate, the panel domain) upgrades through every migration to 0017 with its rows,
// moves no data by itself, and the start-up move then turns the upload into a stored
// certificate with the same facts, its key re-sealed so it opens only under the new AAD.
func TestUpgradeFromV6KeepsTheUploadAndTheMoveReSealsIt(t *testing.T) {
	ctx := context.Background()
	dir := fixtureDir(t, "v6.db")
	s, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatalf("the v6 fixture no longer opens: %v", err)
	}
	defer s.Close()
	var maxV int
	if err := s.R.QueryRow(`SELECT max(version) FROM schema_migrations`).Scan(&maxV); err != nil || maxV < 17 {
		t.Fatalf("max version %d %v", maxV, err)
	}
	// The migration changed the schema only.
	for tbl, want := range map[string]int{"domains": 3, "domain_certificates": 1, "certificates": 0} {
		var n int
		if err := s.R.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d rows, want %d (%v)", tbl, n, want, err)
		}
	}
	var withCert int
	if err := s.R.QueryRow(`SELECT count(*) FROM domains WHERE certificate_id IS NOT NULL`).Scan(&withCert); err != nil || withCert != 0 {
		t.Errorf("%d domains already point at a certificate", withCert)
	}
	box, err := secretbox.New(fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	ds := domainstore.New(s, box)
	rep, err := ds.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 || len(rep.KeyLost) != 0 {
		t.Fatalf("move: %+v %v", rep, err)
	}
	si, err := ds.GetStored(ctx, fixtureUploadDom)
	if err != nil || si.MovedFrom != fixtureUploadDom || si.SHA256 != "aa" || si.Issuer != "Fixture CA" || len(si.UsedBy) != 1 {
		t.Fatalf("%+v %v", si, err)
	}
	var ct []byte
	if err := s.R.QueryRow(`SELECT key_ciphertext FROM certificates WHERE id = ?`, si.ID).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	newAAD := "certificates/" + itoa(si.ID) + "/key"
	if pt, err := box.Open(newAAD, ct); err != nil || !bytes.Equal(pt, []byte(fixtureCertKey)) {
		t.Errorf("the re-sealed key under the new AAD: %v", err)
	}
	if _, err := box.Open("domain_certificates/"+fixtureUploadDom+"/key", ct); err == nil {
		t.Error("the re-sealed key still opens under the old AAD")
	}
	// The old row is kept until the proxy accepts the certificate; the key there still opens.
	var old []byte
	if err := s.R.QueryRow(`SELECT key_ciphertext FROM domain_certificates`).Scan(&old); err != nil {
		t.Fatalf("the old row is gone before the proxy accepted it: %v", err)
	}
	if _, err := box.Open("domain_certificates/"+fixtureUploadDom+"/key", old); err != nil {
		t.Errorf("the old key no longer opens: %v", err)
	}
	// A second run finds nothing to do.
	if rep, err := ds.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 0 {
		t.Errorf("second move: %+v %v", rep, err)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
