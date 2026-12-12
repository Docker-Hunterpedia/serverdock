package domainstore

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// validated makes a self-signed certificate for name and runs it through the real validator.
func validated(t *testing.T, name string) *domains.Validated {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name, Organization: []string{"Test Org"}},
		NotBefore: testNow.Add(-time.Hour), NotAfter: testNow.Add(90 * 24 * time.Hour), DNSNames: []string{name},
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	v, err := domains.Validate(domains.Params{
		NoDomain:    true,
		ChainPEM:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		KeyPEM:      pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}),
		Now:         testNow,
		OriginRoots: []*x509.Certificate{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

var actor = Actor{Kind: "user", ID: "1"}

func uploadDomain(t *testing.T, s *Store, name string) {
	t.Helper()
	if _, err := s.Add(context.Background(), AddIn{Raw: name, ServiceID: 1, Source: SourceUpload}); err != nil {
		t.Fatal(err)
	}
}

// putFor stores v under the domain's own name and makes the domain use it (replacing the
// certificate the domain already uses): the shape of the old per-domain upload, for tests.
func (s *Store) putFor(ctx context.Context, domain string, v *domains.Validated, who Actor) error {
	key, err := dbName(domain)
	if err != nil {
		return err
	}
	if v == nil || len(v.KeyPEM()) == 0 || v.ChainPEM == "" {
		return errors.New("an upload needs a validated certificate")
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id sql.NullInt64
		var kind, source string
		err := tx.QueryRowContext(ctx, `SELECT kind, cert_source, certificate_id FROM domains WHERE name = ?`, key).Scan(&kind, &source, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if kind != KindApp || source != SourceUpload {
			return ErrNotUploadDomain
		}
		if id.Valid {
			_, err := s.ReplaceStoredTx(ctx, tx, id.Int64, v, who)
			return err
		}
		nid, err := s.PutStoredTx(ctx, tx, key, v, who)
		if err != nil {
			return err
		}
		return s.UseStoredTx(ctx, tx, key, nid)
	})
}

func TestPutAndLoadStoredCertificateRoundTrip(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	v := validated(t, "files.example.com")
	if err := s.putFor(ctx, "Files.Example.com.", v, actor); err != nil {
		t.Fatal(err)
	}
	c, err := s.LoadCertificate(ctx, "files.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if c.ChainPEM != v.ChainPEM || !bytes.Equal(c.KeyPEM(), v.KeyPEM()) || c.SHA256 != v.SHA256 || c.Issuer != v.Issuer || len(c.SANs) != 1 || c.SANs[0] != "files.example.com" ||
		!c.NotBefore.Equal(v.NotBefore.Truncate(time.Millisecond)) || !c.NotAfter.Equal(v.NotAfter.Truncate(time.Millisecond)) || c.CloudflareOrigin || c.UploadedAt == "" {
		t.Errorf("round trip: %+v", c.CertInfo)
	}
	si, err := s.GetStored(ctx, "files.example.com")
	if err != nil || si.ActorKind != "user" || si.ActorID != "1" || si.MovedFrom != "" || len(si.UsedBy) != 1 || si.UsedBy[0] != "files.example.com" {
		t.Errorf("%+v %v", si, err)
	}
	// Replacing keeps the id and the name; the domain keeps pointing at it.
	v2 := validated(t, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", v2, Actor{Kind: "token", ID: "7"}); err != nil {
		t.Fatal(err)
	}
	c2, err := s.LoadCertificate(ctx, "files.example.com")
	if err != nil || c2.SHA256 != v2.SHA256 || c2.SHA256 == c.SHA256 || !bytes.Equal(c2.KeyPEM(), v2.KeyPEM()) {
		t.Errorf("replace: %v", err)
	}
	si2, _ := s.GetStored(ctx, "files.example.com")
	if si2.ID != si.ID {
		t.Errorf("the id changed: %d -> %d", si.ID, si2.ID)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM certificates`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows after replace", n)
	}
	// Delete is refused while the domain uses it, and names the domain.
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteStoredTx(ctx, tx, si.ID) })
	var inUse *ErrCertInUse
	if !errors.As(err, &inUse) || len(inUse.Domains) != 1 || inUse.Domains[0] != "files.example.com" {
		t.Fatalf("delete in use: %v", err)
	}
	// Detach, then delete; the domain stays.
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.SwitchToAutomaticTx(ctx, tx, "files.example.com", true) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetStored(ctx, "files.example.com"); err != nil {
		t.Errorf("the certificate went with the detach: %v", err)
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteStoredTx(ctx, tx, si.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteStoredTx(ctx, tx, si.ID) }); !errors.Is(err, ErrCertNotFound) {
		t.Error(err)
	}
	if _, err := s.LoadCertificate(ctx, "files.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.Get(ctx, "files.example.com"); err != nil {
		t.Error(err)
	}
}

func TestPutStoredNeedsAValidNameAndAnActor(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	v := validated(t, "up.example.com")
	put := func(name string, v *domains.Validated, who Actor) error {
		return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { _, err := s.PutStoredTx(ctx, tx, name, v, who); return err })
	}
	for _, name := range []string{"", "-lead", ".lead", "Upper", "has space", "under_score", "a/b", strings.Repeat("a", 254)} {
		if err := put(name, v, actor); !errors.Is(err, ErrCertName) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	for _, who := range []Actor{{}, {Kind: "user"}, {ID: "1"}} {
		if err := put("ok", v, who); err == nil {
			t.Errorf("actor %+v accepted", who)
		}
	}
	if err := put("ok", nil, actor); err == nil {
		t.Error("a nil upload")
	}
	if err := put("ok", &domains.Validated{}, actor); err == nil {
		t.Error("an empty upload")
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM certificates`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d certificates stored by refused puts", n)
	}
	// 253 characters with dots and dashes is a valid name; a taken name is refused.
	long := strings.Repeat("a", 61) + "." + strings.Repeat("b", 61) + "." + strings.Repeat("c", 61) + "." + strings.Repeat("d", 61) + "-x"
	if len(long) > MaxCertName {
		t.Fatal(len(long))
	}
	if err := put(long, v, actor); err != nil {
		t.Errorf("a %d character name: %v", len(long), err)
	}
	if err := put(long, v, actor); !errors.Is(err, ErrCertNameTaken) {
		t.Errorf("a taken name: %v", err)
	}
}

func TestUseStoredNeedsAnAppDomainAndClearsTheFlags(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	exec(t, s.DB, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', ?)`, ts)
	if _, err := s.Add(ctx, AddIn{Raw: "auto.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		id, err = s.PutStoredTx(ctx, tx, "wild", validated(t, "*.example.com"), actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	use := func(name string, id int64) error {
		return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.UseStoredTx(ctx, tx, name, id) })
	}
	if err := use("panel.example.com", id); !errors.Is(err, ErrNotUploadDomain) {
		t.Errorf("panel: %v", err)
	}
	if err := use("nope.example.com", id); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing domain: %v", err)
	}
	if err := use("auto.example.com", id+99); !errors.Is(err, ErrCertNotFound) {
		t.Errorf("missing certificate: %v", err)
	}
	// An automatic domain switches to the upload source with the choice.
	if err := use("auto.example.com", id); err != nil {
		t.Fatal(err)
	}
	d, _ := s.Get(ctx, "auto.example.com")
	if d.CertSource != SourceUpload || d.CertificateID != id || d.AcmeStartedAt != "" {
		t.Errorf("%+v", d)
	}
	// A domain waiting for a certificate (flagged lost) is cleared by choosing one.
	uploadDomain(t, s, "files.example.com")
	exec(t, s.DB, `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 1 WHERE name = 'files.example.com'`)
	if err := use("files.example.com", id); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(ctx, "files.example.com"); d.CertKeyLost || d.CertPutRefused || d.CertificateID != id {
		t.Errorf("%+v", d)
	}
	// Uploads lists both with the certificate's name.
	ups, err := s.Uploads(ctx)
	if err != nil || len(ups) != 2 || ups["files.example.com"].CertName != "wild" || ups["files.example.com"].CertID != id {
		t.Errorf("%+v %v", ups, err)
	}
}

// The schema: the two triggers refuse a stored certificate on a panel domain or an automatic
// one, and RESTRICT blocks deleting a certificate that a domain uses.
func TestStoredCertificateSchemaRules(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	exec(t, s.DB, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', ?)`, ts)
	if _, err := s.Add(ctx, AddIn{Raw: "auto.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	uploadDomain(t, s, "files.example.com")
	exec(t, s.DB, `INSERT INTO certificates(id, name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (7, 'c', 'x', x'00', 'sha', 'i', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	for _, q := range []string{
		`UPDATE domains SET certificate_id = 7 WHERE name = 'panel.example.com'`,
		`UPDATE domains SET certificate_id = 7 WHERE name = 'auto.example.com'`,
		`INSERT INTO domains(name, kind, service_id, cert_source, certificate_id, created_at) VALUES ('ins.example.com', 'app', 1, 'acme', 7, 'x')`,
		`INSERT INTO domains(name, kind, created_at, certificate_id) VALUES ('p2.example.com', 'panel', 'x', 7)`,
	} {
		if _, err := s.DB.W.Exec(q); err == nil || !strings.Contains(err.Error(), "only for an app domain") && !strings.Contains(err.Error(), "UNIQUE") {
			t.Errorf("%s: %v", q, err)
		}
	}
	exec(t, s.DB, `UPDATE domains SET certificate_id = 7 WHERE name = 'files.example.com'`)
	if _, err := s.DB.W.Exec(`DELETE FROM certificates WHERE id = 7`); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Errorf("RESTRICT: %v", err)
	}
	// Switching the source away while a certificate is chosen is refused too.
	if _, err := s.DB.W.Exec(`UPDATE domains SET cert_source = 'acme' WHERE name = 'files.example.com'`); err == nil {
		t.Error("switched to automatic with a certificate chosen")
	}
	// An id is never reused: AUTOINCREMENT.
	exec(t, s.DB, `UPDATE domains SET certificate_id = NULL WHERE name = 'files.example.com'`)
	exec(t, s.DB, `DELETE FROM certificates WHERE id = 7`)
	exec(t, s.DB, `INSERT INTO certificates(name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES ('d', 'x', x'00', 'sha', 'i', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	var id int64
	if err := s.DB.R.QueryRow(`SELECT id FROM certificates WHERE name = 'd'`).Scan(&id); err != nil || id <= 7 {
		t.Errorf("id %d %v: reused", id, err)
	}
}

// The key is sealed with the AAD of its own row: copied to another row it does not open,
// the old per-domain AAD does not open it, and nothing says why.
func TestStoredKeyOpensOnlyForItsOwnRow(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "a.example.com")
	uploadDomain(t, s, "b.example.com")
	va, vb := validated(t, "a.example.com"), validated(t, "b.example.com")
	if err := s.putFor(ctx, "a.example.com", va, actor); err != nil {
		t.Fatal(err)
	}
	if err := s.putFor(ctx, "b.example.com", vb, actor); err != nil {
		t.Fatal(err)
	}
	ia, _ := s.GetStored(ctx, "a.example.com")
	ib, _ := s.GetStored(ctx, "b.example.com")
	exec(t, s.DB, `UPDATE certificates SET key_ciphertext = (SELECT key_ciphertext FROM certificates WHERE id = ?) WHERE id = ?`, ia.ID, ib.ID)
	if _, err := s.LoadCertificate(ctx, "a.example.com"); err != nil {
		t.Errorf("a's own key no longer opens: %v", err)
	}
	_, err := s.LoadCertificate(ctx, "b.example.com")
	if !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("a's key opened for b: %v", err)
	}
	if strings.Contains(err.Error(), "a.example.com") || strings.Contains(err.Error(), "PRIVATE") {
		t.Errorf("the error says too much: %q", err)
	}
	var ct []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM certificates WHERE id = ?`, ia.ID).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Box.Open(keyAAD(ib.ID), ct); err == nil {
		t.Error("opens under b's AAD")
	}
	if _, err := s.Box.Open(legacyKeyAAD("a.example.com"), ct); err == nil {
		t.Error("a new ciphertext opens under the old per-domain AAD")
	}
	if pt, err := s.Box.Open(keyAAD(ia.ID), ct); err != nil || !bytes.Equal(pt, va.KeyPEM()) {
		t.Errorf("a's AAD: %v", err)
	}
	// An old ciphertext does not open under the new AAD.
	old, err := s.Box.Seal(legacyKeyAAD("a.example.com"), va.KeyPEM())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Box.Open(keyAAD(ia.ID), old); err == nil {
		t.Error("an old ciphertext opens under the new AAD")
	}
	other, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s2 := &Store{DB: s.DB, Box: other, Now: s.Now}
	if _, err := s2.LoadCertificate(ctx, "a.example.com"); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("another master key: %v", err)
	}
	s3 := &Store{DB: s.DB, Now: s.Now}
	if _, err := s3.LoadCertificate(ctx, "a.example.com"); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("no box: %v", err)
	}
	if err := s3.putFor(ctx, "a.example.com", va, actor); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("no box, put: %v", err)
	}
}

// The key never reaches the database in the clear: not in the file, not in the WAL, and
// the chain (public data) is stored as text.
func TestStoredKeyIsNeverInTheDatabaseInTheClear(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	v := validated(t, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", v, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.W.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	der := mustDER(t, v.KeyPEM())
	files, _ := filepath.Glob(filepath.Join(s.DB.Dir, "serverdock.db*"))
	if len(files) == 0 {
		t.Fatal("no database files")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for what, needle := range map[string][]byte{"the key PEM": v.KeyPEM(), "the key's DER": der, "a PEM key marker": []byte("PRIVATE KEY")} {
			if bytes.Contains(b, needle) {
				t.Errorf("%s contains %s", filepath.Base(f), what)
			}
		}
	}
	var chain string
	var ct []byte
	if err := s.DB.R.QueryRow(`SELECT chain_pem, key_ciphertext FROM certificates`).Scan(&chain, &ct); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(chain, "-----BEGIN CERTIFICATE-----") || len(ct) < 33 || ct[0] != 1 {
		t.Errorf("chain %.30q, ciphertext header %v", chain, ct[:1])
	}
	for _, err := range []error{ErrKeyUnavailable, ErrNotUploadDomain, ErrNotFound, ErrCertNotFound, ErrCertName} {
		if strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("%v", err)
		}
	}
}

func mustDER(t *testing.T, keyPEM []byte) []byte {
	t.Helper()
	b, _ := pem.Decode(keyPEM)
	if b == nil {
		t.Fatal("no PEM block")
	}
	return b.Bytes
}

func TestStoredKeyIsAnAppColumn(t *testing.T) {
	found := false
	for _, c := range secretbox.AppColumns() {
		found = found || (c.Table == "certificates" && c.Column == "key_ciphertext")
	}
	if !found {
		t.Fatal("certificates.key_ciphertext is not in secretbox.AppColumns()")
	}
	s := newStore(t, 1)
	ctx := context.Background()
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); err != nil || ok {
		t.Fatalf("a new database has app ciphertexts: %v %v", ok, err)
	}
	uploadDomain(t, s, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); err != nil || !ok {
		t.Errorf("the stored key does not count: %v %v", ok, err)
	}
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AdminColumns()); err != nil || ok {
		t.Errorf("the stored key counts as admin data: %v %v", ok, err)
	}
	si, _ := s.GetStored(ctx, "files.example.com")
	exec(t, s.DB, `UPDATE domains SET certificate_id = NULL WHERE name = 'files.example.com'`)
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteStoredTx(ctx, tx, si.ID) }); err != nil {
		t.Fatal(err)
	}
	if ok, _ := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); ok {
		t.Error("still counted after delete")
	}
}

func TestStoredCertNeverPrintsOrSerialisesTheKey(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	c, err := s.LoadCertificate(ctx, "files.example.com")
	if err != nil || len(c.KeyPEM()) == 0 {
		t.Fatalf("%v", err)
	}
	for _, out := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", *c), fmt.Sprint(c)} {
		if strings.Contains(out, "PRIVATE KEY") || strings.Contains(out, "BEGIN") || !strings.Contains(out, c.SHA256) {
			t.Errorf("formatted: %q", out)
		}
	}
	for _, v := range []any{c, *c} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "PRIVATE") || strings.Contains(strings.ToLower(string(b)), "keypem") {
			t.Errorf("json: %s", b)
		}
	}
	c.Wipe()
	if bytes.Contains(c.KeyPEM(), []byte("PRIVATE")) {
		t.Error("Wipe left the key")
	}
}

// secure_delete: a replaced or deleted key ciphertext is not left in the database file.
func TestRetiredSealedKeysAreOverwritten(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	var first []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM certificates`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := s.putFor(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil { // replaced
		t.Fatal(err)
	}
	var second []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM certificates`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	si, _ := s.GetStored(ctx, "files.example.com")
	exec(t, s.DB, `UPDATE domains SET certificate_id = NULL WHERE name = 'files.example.com'`)
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.DeleteStoredTx(ctx, tx, si.ID) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.W.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(s.DB.Dir, "serverdock.db*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, first) || bytes.Contains(b, second) {
			t.Errorf("%s still holds a retired sealed key", filepath.Base(f))
		}
	}
	var on int
	if err := s.DB.W.QueryRow(`PRAGMA secure_delete`).Scan(&on); err != nil || on != 1 {
		t.Errorf("secure_delete = %d %v", on, err)
	}
}

// The detach (plan 0027, D9): the leftover old-table row is deleted FIRST, then certificate_id
// is cleared and the source switched. A control case shows the trigger aborts the switch when the
// row is left, so the order matters.
func TestSwitchToAutomaticDeletesTheLeftoverRowFirst(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.putFor(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	// A kept old row (the move keeps it until the proxy has accepted the certificate).
	exec(t, s.DB, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
		VALUES (1, 'x', x'00', 'sha', 'i', '[]', ?, ?, 0, 'user', '1', ?)`, ts, ts, ts)
	// Control: switching with the row there is refused by the schema.
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE domains SET certificate_id = NULL, cert_source = 'acme' WHERE name = 'files.example.com'`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "delete the certificate") {
		t.Fatalf("control: %v", err)
	}
	// Ungated: refused, nothing changes.
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.SwitchToAutomaticTx(ctx, tx, "files.example.com", false) }); !errors.Is(err, ErrNeedsGate) {
		t.Fatalf("ungated: %v", err)
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.SwitchToAutomaticTx(ctx, tx, "files.example.com", true) }); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d old rows %v", n, err)
	}
	d, _ := s.Get(ctx, "files.example.com")
	if d.CertSource != SourceACME || d.CertificateID != 0 {
		t.Errorf("%+v", d)
	}
	if _, err := s.LoadCertificate(ctx, "files.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.GetStored(ctx, "files.example.com"); err != nil {
		t.Errorf("the stored certificate was deleted by the detach: %v", err)
	}
}

func TestValidCertName(t *testing.T) {
	for _, ok := range []string{"a", "0", "a-b", "a.b", "example.com", "x1.2-3", strings.Repeat("a", 253)} {
		if !ValidCertName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-a", ".a", "A", "a b", "a_b", "é", strings.Repeat("a", 254)} {
		if ValidCertName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
