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
	seedLegacyRow(t, s, domain, v, origin)
}

// seedLegacyRow is the old-table row alone, for a domain that already exists.
func seedLegacyRow(t *testing.T, s *Store, domain string, v *domains.Validated, origin int) {
	t.Helper()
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
	// The old rows of the moved domains are gone (deleted in the move transaction).
	if n := legacyCount(t, s); n != 0 {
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
	if legacyCount(t, s) != 1 {
		t.Error("the damaged row was deleted, or the moved one kept")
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

// The move deletes a moved domain's old row in its own transaction, right after the new copy
// verified; a domain it could not move keeps its row. Then the boot put pass, across a
// simulated restart between the steps, finds the moved certificate and its report is exact.
func TestMoveDeletesTheOldRowThenBootPutWorksAfterARestart(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	for _, n := range []string{"ok.example.com", "refused.example.com", "down.example.com"} {
		seedLegacy(t, s, n, validated(t, n), 0)
	}
	seedLegacy(t, s, "lost.example.com", validated(t, "lost.example.com"), 0)
	exec(t, s.DB, `UPDATE domain_certificates SET key_ciphertext = x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff'
		WHERE domain_id = (SELECT id FROM domains WHERE name = 'lost.example.com')`)
	if rep, err := s.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 3 || len(rep.KeyLost) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if legacyCount(t, s) != 1 {
		t.Fatalf("%d old rows after the move, want only the damaged one", legacyCount(t, s))
	}
	// Restart between the move and the boot put: a new Store over the same database; the move
	// finds nothing new to do (the damaged row's domain is flagged again, nothing else).
	s2 := &Store{DB: s.DB, Box: s.Box, Now: s.Now}
	if rep, err := s2.MoveLegacyCertificates(ctx); err != nil || rep.Moved != 0 || len(rep.KeyLost) != 1 {
		t.Fatalf("second start: %+v %v", rep, err)
	}
	put := func(_ context.Context, host, chain, key string) (string, error) {
		switch host {
		case "refused.example.com":
			return "", ErrPutRefused
		case "down.example.com":
			return "", errors.New("agent unreachable")
		}
		c, _ := s2.LoadCertificate(ctx, host)
		return c.SHA256, nil
	}
	rep, err := s2.BootPutPass(ctx, put)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Accepted, ",") != "ok.example.com" || rep.Put != 1 || len(rep.Refused) != 1 || len(rep.Failed) != 1 {
		t.Fatalf("%+v", rep)
	}
	if d, _ := s2.Get(ctx, "refused.example.com"); !d.CertPutRefused || d.CertificateID == 0 {
		t.Errorf("%+v", d)
	}
	if legacyCount(t, s2) != 1 {
		t.Error("an old row came back or went missing")
	}
}

// One unreadable row (a bad names list, a bad date) is flagged and kept, and the good row
// beside it still moves: the server starts.
func TestMoveOneUnreadableRowDoesNotStopTheMove(t *testing.T) {
	for _, tc := range []struct{ name, set string }{
		{"names", `sans_json = 'not json'`},
		{"date", `not_after = 'yesterday'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t, 1)
			ctx := context.Background()
			seedLegacy(t, s, "bad.example.com", validated(t, "bad.example.com"), 0)
			seedLegacy(t, s, "good.example.com", validated(t, "good.example.com"), 0)
			exec(t, s.DB, `UPDATE domain_certificates SET `+tc.set+` WHERE domain_id = (SELECT id FROM domains WHERE name = 'bad.example.com')`)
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
			var n int
			if err := s.DB.R.QueryRow(`SELECT count(*) FROM certificates`).Scan(&n); err != nil || n != 1 {
				t.Errorf("%d certificates, a half-moved row was left behind", n)
			}
			if legacyCount(t, s) != 1 {
				t.Error("the unreadable row was deleted, or the good one kept")
			}
		})
	}
}

// A malformed stored date is shown as unknown, not as an expired certificate.
func TestStoredMalformedDateIsUnknown(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	seedLegacy(t, s, "a.example.com", validated(t, "a.example.com"), 0)
	if _, err := s.MoveLegacyCertificates(ctx); err != nil {
		t.Fatal(err)
	}
	exec(t, s.DB, `UPDATE certificates SET not_after = 'garbage'`)
	si, err := s.GetStored(ctx, "a.example.com")
	if err != nil || !si.DatesUnknown || !si.NotAfter.IsZero() {
		t.Fatalf("%+v %v", si, err)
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
	// What the restored archive looks like to the new binary: the old row is back too.
	exec(t, s.DB, `UPDATE domains SET certificate_id = NULL`)
	exec(t, s.DB, `DELETE FROM certificates`)
	seedLegacyRow(t, s, "files.example.com", validated(t, "files.example.com"), 0)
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

// The two orders of a use and a replace that would uncover the domain (plan 0027 review fix 1
// and 2), driven one after the other through the store functions: whichever commits second
// re-reads the other's result inside its own transaction and is refused, changing nothing.
func TestUseAndReplaceInEitherOrderNeverLeaveAnUncoveredDomain(t *testing.T) {
	setup := func(t *testing.T) (*Store, int64) {
		s := newStore(t, 1)
		ctx := context.Background()
		uploadDomain(t, s, "files.example.com")
		var id int64
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) (err error) {
			id, err = s.PutStoredTx(ctx, tx, "shared", validated(t, "files.example.com"), actor)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return s, id
	}
	ctx := context.Background()
	other := func(t *testing.T) *domains.Validated { return validated(t, "other.example.com") }

	t.Run("use commits first, then the replace is refused", func(t *testing.T) {
		s, id := setup(t)
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.UseStoredTx(ctx, tx, "files.example.com", id) }); err != nil {
			t.Fatal(err)
		}
		var unc *ErrCertUncovered
		err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { _, err := s.ReplaceStoredTx(ctx, tx, id, other(t), actor); return err })
		if !errors.As(err, &unc) || len(unc.Domains) != 1 || unc.Domains[0] != "files.example.com" {
			t.Fatalf("%v", err)
		}
		si, _ := s.GetStored(ctx, "shared")
		if strings.Join(si.SANs, ",") != "files.example.com" || len(si.UsedBy) != 1 {
			t.Errorf("the refused replace changed the row: %+v", si)
		}
	})
	t.Run("replace commits first, then the use is refused", func(t *testing.T) {
		s, id := setup(t)
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { _, err := s.ReplaceStoredTx(ctx, tx, id, other(t), actor); return err }); err != nil {
			t.Fatal(err) // no user yet: the replace is allowed
		}
		var unc *ErrCertUncovered
		err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.UseStoredTx(ctx, tx, "files.example.com", id) })
		if !errors.As(err, &unc) {
			t.Fatalf("%v", err)
		}
		if d, _ := s.Get(ctx, "files.example.com"); d.CertificateID != 0 {
			t.Errorf("the domain points at an uncovering certificate: %+v", d)
		}
	})
}

func TestValidNameNeedsAFinalLetterOrDigit(t *testing.T) {
	for n, want := range map[string]bool{"a": true, "a-b": true, "a.b": true, "a-": false, "a.": false, "-a": false, "A": false, "example.com-2": true} {
		if ValidCertName(n) != want {
			t.Errorf("%q: want %v", n, want)
		}
	}
}
