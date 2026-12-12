package domainstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// seedLegacy makes what a server from before migration 0017 holds for an upload domain: the
// domain (source upload, no certificate_id) and a domain_certificates row whose key is sealed
// under the old per-domain AAD.
func seedLegacy(t *testing.T, s *Store, domain string, v *domains.Validated, origin int) {
	t.Helper()
	uploadDomain(t, s, domain)
	ct, err := s.Box.Seal(legacyKeyAAD(domain), v.KeyPEM())
	if err != nil {
		t.Fatal(err)
	}
	sans, _ := json.Marshal(v.SANs)
	exec(t, s.DB, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES ((SELECT id FROM domains WHERE name = ?), ?, ?, ?, ?, ?, ?, ?, ?, 'token', '9', '2026-11-01T10:00:00.000Z')`,
		domain, v.ChainPEM, ct, v.SHA256, v.Issuer, string(sans), v.NotBefore.UTC().Format(TimeLayout), v.NotAfter.UTC().Format(TimeLayout), origin)
}

func legacyCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The populated 0006-era database of plan 0027, step 6: three uploads (one Cloudflare Origin,
// one wildcard), one Let's Encrypt domain and one domain already flagged cert_key_lost.
func TestMoveLegacyCertificatesFromAPopulatedDatabase(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	vA, vW, vO := validated(t, "files.example.com"), validated(t, "*.wild.example.com"), validated(t, "origin.example.com")
	seedLegacy(t, s, "files.example.com", vA, 0)
	seedLegacy(t, s, "api.wild.example.com", vW, 0)
	seedLegacy(t, s, "origin.example.com", vO, 1)
	if _, err := s.Add(ctx, AddIn{Raw: "auto.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	uploadDomain(t, s, "lost.example.com")
	exec(t, s.DB, `UPDATE domains SET cert_key_lost = 1 WHERE name = 'lost.example.com'`)

	rep, err := s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 3 || len(rep.KeyLost) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	for _, c := range []struct {
		domain, name string
		v            *domains.Validated
		origin       bool
	}{
		{"files.example.com", "files.example.com", vA, false},
		{"api.wild.example.com", "api.wild.example.com", vW, false},
		{"origin.example.com", "origin.example.com", vO, true},
	} {
		si, err := s.GetStored(ctx, c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if si.SHA256 != c.v.SHA256 || si.Issuer != c.v.Issuer || si.MovedFrom != c.domain || si.CloudflareOrigin != c.origin || si.ActorKind != "token" || si.ActorID != "9" ||
			si.UploadedAt != "2026-11-01T10:00:00.000Z" || len(si.UsedBy) != 1 || si.UsedBy[0] != c.domain || strings.Join(si.SANs, ",") != strings.Join(c.v.SANs, ",") {
			t.Errorf("%s: %+v", c.name, si)
		}
		// The key opens only under the new AAD, and the domain loads it.
		var ct []byte
		if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM certificates WHERE id = ?`, si.ID).Scan(&ct); err != nil {
			t.Fatal(err)
		}
		if pt, err := s.Box.Open(keyAAD(si.ID), ct); err != nil || !bytes.Equal(pt, c.v.KeyPEM()) {
			t.Errorf("%s: new AAD: %v", c.name, err)
		}
		if _, err := s.Box.Open(legacyKeyAAD(c.domain), ct); err == nil {
			t.Errorf("%s: opens under the old AAD", c.name)
		}
		loaded, err := s.LoadCertificate(ctx, c.domain)
		if err != nil || loaded.SHA256 != c.v.SHA256 || loaded.ChainPEM != c.v.ChainPEM || !bytes.Equal(loaded.KeyPEM(), c.v.KeyPEM()) {
			t.Errorf("%s: load: %v", c.domain, err)
		}
	}
	// The automatic and the key-lost domains are untouched.
	if d, _ := s.Get(ctx, "auto.example.com"); d.CertificateID != 0 || d.CertSource != SourceACME {
		t.Errorf("%+v", d)
	}
	if d, _ := s.Get(ctx, "lost.example.com"); d.CertificateID != 0 || !d.CertKeyLost {
		t.Errorf("%+v", d)
	}
	// The old rows stay until the proxy accepts the certificate.
	if n := legacyCount(t, s); n != 3 {
		t.Errorf("%d old rows", n)
	}
	// Running it twice changes nothing.
	rep, err = s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 0 {
		t.Errorf("second run: %+v %v", rep, err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM certificates`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d certificates after two runs", n)
	}
}

func TestMoveNamesCollideWithASuffix(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	seedLegacy(t, s, "files.example.com", validated(t, "files.example.com"), 0)
	// A certificate somebody already named "files.example.com", and one "files.example.com-2".
	for _, n := range []string{"files.example.com", "files.example.com-2"} {
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := s.PutStoredTx(ctx, tx, n, validated(t, "files.example.com"), actor)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	si, err := s.GetStored(ctx, "files.example.com-3")
	if err != nil || si.MovedFrom != "files.example.com" || len(si.UsedBy) != 1 {
		t.Errorf("%+v %v", si, err)
	}
}

// A domain name over 64 characters moves, named after the domain in full; with a collision the
// suffixed name (up to 257 characters) is accepted too.
func TestMoveAcceptsLongDomainNames(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	long := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + ".example.com"
	if len(long) <= 64 || len(long) > 253 {
		t.Fatal(len(long))
	}
	seedLegacy(t, s, long, validated(t, long), 0)
	rep, err := s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if si, err := s.GetStored(ctx, long); err != nil || si.MovedFrom != long {
		t.Fatalf("named after the domain in full: %v", err)
	}
	// The same domain name 253 characters long, with a taken name: the suffix still fits (257).
	max253 := strings.Repeat("d", 61) + "." + strings.Repeat("e", 61) + "." + strings.Repeat("f", 61) + "." + strings.Repeat("g", 61) + "." + "hhhhh"
	if len(max253) != 253 {
		t.Fatalf("%d", len(max253))
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := s.PutStoredTx(ctx, tx, max253, validated(t, "files.example.com"), actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedLegacy(t, s, max253, validated(t, "files.example.com"), 0)
	rep, err = s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if si, err := s.GetStored(ctx, max253+"-2"); err != nil || len(si.Name) != 255 {
		t.Fatalf("suffixed name: %v", err)
	}
}

// A damaged row flags its own domain and does not block the others.
func TestMoveDamagedRowFlagsItsDomainOnly(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	seedLegacy(t, s, "good.example.com", validated(t, "good.example.com"), 0)
	seedLegacy(t, s, "bad.example.com", validated(t, "bad.example.com"), 0)
	exec(t, s.DB, `UPDATE domain_certificates SET key_ciphertext = x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff'
		WHERE domain_id = (SELECT id FROM domains WHERE name = 'bad.example.com')`)
	rep, err := s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 || len(rep.KeyLost) != 1 || rep.KeyLost[0] != "bad.example.com" {
		t.Fatalf("%+v %v", rep, err)
	}
	if d, _ := s.Get(ctx, "bad.example.com"); !d.CertKeyLost || d.CertificateID != 0 {
		t.Errorf("%+v", d)
	}
	if d, _ := s.Get(ctx, "good.example.com"); d.CertKeyLost || d.CertificateID == 0 {
		t.Errorf("%+v", d)
	}
	if legacyCount(t, s) != 2 {
		t.Error("the damaged row was deleted")
	}
	// No box at all: refused, nothing changes.
	s3 := &Store{DB: s.DB, Now: s.Now}
	if _, err := s3.MoveLegacyCertificates(ctx); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("no box: %v", err)
	}
}

// A forced verification mismatch rolls back everything and returns ErrMoveVerify.
func TestMoveVerifyMismatchRollsEverythingBack(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	seedLegacy(t, s, "a.example.com", validated(t, "a.example.com"), 0)
	seedLegacy(t, s, "b.example.com", validated(t, "b.example.com"), 0)
	moveVerifyFail = func(d string) bool { return d == "b.example.com" }
	defer func() { moveVerifyFail = nil }()
	if _, err := s.MoveLegacyCertificates(ctx); !errors.Is(err, ErrMoveVerify) {
		t.Fatalf("%v", err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM certificates`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d certificates after a refused move", n)
	}
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domains WHERE certificate_id IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d domains point at a certificate", n)
	}
	if legacyCount(t, s) != 2 {
		t.Error("an old row changed")
	}
	// The next start, without the fault, moves both.
	moveVerifyFail = nil
	if rep, err := s.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 2 {
		t.Errorf("%+v %v", rep, err)
	}
}

// BootPutReport.Accepted lists exactly the accepted domains, and the old rows go only for a
// domain that was accepted, not in Mismatch, and whose stored sha256 equals the old row's.
func TestDropMovedLegacyKeepsWhatWasNotVerifiedByUse(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	names := []string{"ok.example.com", "refused.example.com", "mismatch.example.com", "down.example.com", "diff.example.com", "lost.example.com"}
	for _, n := range names[:5] {
		seedLegacy(t, s, n, validated(t, n), 0)
	}
	seedLegacy(t, s, "lost.example.com", validated(t, "lost.example.com"), 0)
	exec(t, s.DB, `UPDATE domain_certificates SET key_ciphertext = x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff'
		WHERE domain_id = (SELECT id FROM domains WHERE name = 'lost.example.com')`)
	if rep, err := s.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 5 || len(rep.KeyLost) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	// diff: the stored certificate's sha256 differs from the old row's (it was changed after the move).
	exec(t, s.DB, `UPDATE certificates SET sha256 = 'changed' WHERE moved_from = 'diff.example.com'`)
	put := func(_ context.Context, host, chain, key string) (string, error) {
		switch host {
		case "refused.example.com":
			return "", ErrPutRefused
		case "down.example.com":
			return "", errors.New("agent unreachable")
		case "mismatch.example.com":
			return "00", nil
		}
		c, _ := s.LoadCertificate(ctx, host)
		return c.SHA256, nil
	}
	rep, err := s.BootPutPass(ctx, put)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(sorted(rep.Accepted), ",") != "diff.example.com,ok.example.com" || rep.Put != 2 || len(rep.Mismatch) != 1 || rep.Mismatch[0] != "mismatch.example.com" {
		t.Fatalf("%+v", rep)
	}
	// diff's put "succeeded" (the fake answers the stored sha), but the old row differs: kept.
	dropped, err := s.DropMovedLegacy(ctx, append(rep.Accepted, "mismatch.example.com"), rep.Mismatch)
	if err != nil || dropped != 1 {
		t.Fatalf("dropped %d %v", dropped, err)
	}
	var left []string
	rows, err := s.DB.R.Query(`SELECT d.name FROM domain_certificates c JOIN domains d ON d.id = c.domain_id ORDER BY d.name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		left = append(left, n)
	}
	rows.Close()
	if strings.Join(left, ",") != "diff.example.com,down.example.com,lost.example.com,mismatch.example.com,refused.example.com" {
		t.Errorf("rows left: %v", left)
	}
	// Refused domains get cert_put_refused as before; the drop is retried at the next start.
	if d, _ := s.Get(ctx, "refused.example.com"); !d.CertPutRefused {
		t.Error("refused flag not set")
	}
	again, err := s.DropMovedLegacy(ctx, nil, nil)
	if err != nil || again != 0 {
		t.Errorf("%d %v", again, err)
	}
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// Restoring a pre-migration state archive into the new binary: the database is back at the old
// shape (domains without certificate_id values, old rows present, no stored certificates), and
// the move at the next start does it all again.
func TestRestoredOldDatabaseMovesAgain(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	seedLegacy(t, s, "files.example.com", validated(t, "files.example.com"), 0)
	if rep, err := s.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	// What the restored archive looks like to the new binary.
	exec(t, s.DB, `UPDATE domains SET certificate_id = NULL`)
	exec(t, s.DB, `DELETE FROM certificates`)
	rep, err := s.MoveLegacyCertificates(ctx)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	si, err := s.GetStored(ctx, "files.example.com")
	if err != nil || si.MovedFrom != "files.example.com" {
		t.Errorf("%+v %v", si, err)
	}
	// The AUTOINCREMENT id is not reused, so the old AAD cannot meet a new row.
	if si.ID < 2 {
		t.Errorf("id %d reused", si.ID)
	}
}
