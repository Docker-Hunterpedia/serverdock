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
		Domain:      name,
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

func TestPutAndLoadCertificateRoundTrip(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	v := validated(t, "files.example.com")
	if err := s.PutCertificate(ctx, "Files.Example.com.", v, actor); err != nil {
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
	var kind, id string
	if err := s.DB.R.QueryRow(`SELECT actor_kind, actor_id FROM domain_certificates`).Scan(&kind, &id); err != nil || kind != "user" || id != "1" {
		t.Errorf("actor %q %q %v", kind, id, err)
	}
	// Replacing swaps in place: one row, the new fingerprint.
	v2 := validated(t, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", v2, Actor{Kind: "token", ID: "7"}); err != nil {
		t.Fatal(err)
	}
	c2, err := s.LoadCertificate(ctx, "files.example.com")
	if err != nil || c2.SHA256 != v2.SHA256 || c2.SHA256 == c.SHA256 || !bytes.Equal(c2.KeyPEM(), v2.KeyPEM()) {
		t.Errorf("replace: %v", err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows after replace", n)
	}
	// Delete removes the certificate and keeps the domain.
	if err := s.DeleteCertificate(ctx, "files.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCertificate(ctx, "files.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.LoadCertificate(ctx, "files.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.Get(ctx, "files.example.com"); err != nil {
		t.Error(err)
	}
}

func TestPutCertificateNeedsAnUploadDomainAndAnActor(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	if _, err := s.Add(ctx, AddIn{Raw: "auto.example.com", ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
	exec(t, s.DB, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', ?)`, ts)
	for _, name := range []string{"auto.example.com", "panel.example.com"} {
		if err := s.PutCertificate(ctx, name, validated(t, name), actor); !errors.Is(err, ErrNotUploadDomain) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.PutCertificate(ctx, "nope.example.com", validated(t, "nope.example.com"), actor); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	uploadDomain(t, s, "up.example.com")
	v := validated(t, "up.example.com")
	for _, who := range []Actor{{}, {Kind: "user"}, {ID: "1"}} {
		if err := s.PutCertificate(ctx, "up.example.com", v, who); err == nil {
			t.Errorf("actor %+v accepted", who)
		}
	}
	if err := s.PutCertificate(ctx, "up.example.com", nil, actor); err == nil {
		t.Error("a nil upload")
	}
	if err := s.PutCertificate(ctx, "up.example.com", &domains.Validated{}, actor); err == nil {
		t.Error("an empty upload")
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d certificates stored by refused puts", n)
	}
}

func TestPutCertificateClearsTheFlagsOfTheOldOne(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	exec(t, s.DB, `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 1 WHERE name = 'files.example.com'`)
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(ctx, "files.example.com")
	if err != nil || d.CertKeyLost || d.CertPutRefused {
		t.Errorf("%+v %v", d, err)
	}
}

// The key is sealed with the AAD of its own domain: moved to another domain's row it
// does not open, and nothing says why.
func TestUploadedKeyOpensOnlyForItsDomain(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "a.example.com")
	uploadDomain(t, s, "b.example.com")
	va, vb := validated(t, "a.example.com"), validated(t, "b.example.com")
	if err := s.PutCertificate(ctx, "a.example.com", va, actor); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCertificate(ctx, "b.example.com", vb, actor); err != nil {
		t.Fatal(err)
	}
	// Copy a's key ciphertext over b's row (what a database edit or a bug could do).
	exec(t, s.DB, `UPDATE domain_certificates SET key_ciphertext = (SELECT key_ciphertext FROM domain_certificates WHERE domain_id = 1) WHERE domain_id = 2`)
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
	// Directly: the AAD of another domain does not open it.
	var ct []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM domain_certificates WHERE domain_id = 1`).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Box.Open(keyAAD("b.example.com"), ct); err == nil {
		t.Error("opens under b's AAD")
	}
	if pt, err := s.Box.Open(keyAAD("a.example.com"), ct); err != nil || !bytes.Equal(pt, va.KeyPEM()) {
		t.Errorf("a's AAD: %v", err)
	}
	// A different master key: not openable either, with the same plain error.
	other, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s2 := &Store{DB: s.DB, Box: other, Now: s.Now}
	if _, err := s2.LoadCertificate(ctx, "a.example.com"); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("another master key: %v", err)
	}
	// No box at all: sealing and opening both fail the same way.
	s3 := &Store{DB: s.DB, Now: s.Now}
	if _, err := s3.LoadCertificate(ctx, "a.example.com"); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("no box: %v", err)
	}
	if err := s3.PutCertificate(ctx, "a.example.com", va, actor); !errors.Is(err, ErrKeyUnavailable) {
		t.Errorf("no box, put: %v", err)
	}
}

// The key never reaches the database in the clear: not in the file, not in the WAL, and
// the chain (public data) is stored as text.
func TestUploadedKeyIsNeverInTheDatabaseInTheClear(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	v := validated(t, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", v, actor); err != nil {
		t.Fatal(err)
	}
	// Force the WAL into the file, then read every database file.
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
	// The chain is in the table as text, the key as a BLOB that starts with the secretbox header.
	var chain string
	var ct []byte
	if err := s.DB.R.QueryRow(`SELECT chain_pem, key_ciphertext FROM domain_certificates`).Scan(&chain, &ct); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(chain, "-----BEGIN CERTIFICATE-----") || len(ct) < 33 || ct[0] != 1 {
		t.Errorf("chain %.30q, ciphertext header %v", chain, ct[:1])
	}
	// No error of the store carries the key either.
	for _, err := range []error{ErrKeyUnavailable, ErrNotUploadDomain, ErrNotFound} {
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

func TestUploadedKeyIsAnAppColumn(t *testing.T) {
	found := false
	for _, c := range secretbox.AppColumns() {
		found = found || (c.Table == "domain_certificates" && c.Column == "key_ciphertext")
	}
	if !found {
		t.Fatal("domain_certificates.key_ciphertext is not in secretbox.AppColumns()")
	}
	s := newStore(t, 1)
	ctx := context.Background()
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); err != nil || ok {
		t.Fatalf("a new database has app ciphertexts: %v %v", ok, err)
	}
	uploadDomain(t, s, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	// An uploaded key alone (no env version, no registry credential) is enough.
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); err != nil || !ok {
		t.Errorf("the uploaded key does not count: %v %v", ok, err)
	}
	if ok, err := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AdminColumns()); err != nil || ok {
		t.Errorf("the uploaded key counts as admin data: %v %v", ok, err)
	}
	// Deleting the certificate removes it from the count.
	if err := s.DeleteCertificate(ctx, "files.example.com"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := secretbox.CiphertextsExist(ctx, s.DB.R, secretbox.AppColumns()); ok {
		t.Error("still counted after delete")
	}
}

// A certificate checked for one domain cannot be stored under another, even one it would
// also cover: the key's AAD and the audit trail both name the domain.
func TestPutCertificateRefusesAMismatchedDomain(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "a.example.com")
	uploadDomain(t, s, "b.example.com")
	va := validated(t, "a.example.com")
	if err := s.PutCertificate(ctx, "b.example.com", va, actor); !errors.Is(err, ErrWrongDomain) {
		t.Fatalf("a's certificate stored under b: %v", err)
	}
	if _, err := s.LoadCertificate(ctx, "b.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error("something was stored")
	}
	if err := s.PutCertificate(ctx, "A.example.com.", va, actor); err != nil {
		t.Errorf("another spelling of the same name: %v", err)
	}
	// An upload that did not come from Validate has no domain and is refused.
	fake := &domains.Validated{ChainPEM: "x"}
	if err := s.PutCertificate(ctx, "a.example.com", fake, actor); err == nil {
		t.Error("an unvalidated upload was stored")
	}
}

func TestStoredCertNeverPrintsOrSerialisesTheKey(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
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
}

// secure_delete: a replaced or deleted key ciphertext is not left in the database file.
func TestRetiredSealedKeysAreOverwritten(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	var first []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM domain_certificates`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil { // replaced
		t.Fatal(err)
	}
	var second []byte
	if err := s.DB.R.QueryRow(`SELECT key_ciphertext FROM domain_certificates`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCertificate(ctx, "files.example.com"); err != nil {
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

// The source switch deletes the certificate in the SAME transaction: the helpers compose.
func TestSwitchToAutomaticDeletesTheRowInTheSameTransaction(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "files.example.com")
	if err := s.PutCertificate(ctx, "files.example.com", validated(t, "files.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	// Switching with the row still there is refused by the schema.
	if _, err := s.DB.W.Exec(`UPDATE domains SET cert_source = 'acme' WHERE name = 'files.example.com'`); err == nil {
		t.Fatal("switched to automatic with a certificate row")
	}
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := s.deleteCertTx(ctx, tx, "files.example.com"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE domains SET cert_source = 'acme' WHERE name = 'files.example.com'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows %v", n, err)
	}
	// And an automatic domain's name finds no certificate even if a row were forced in.
	if _, err := s.LoadCertificate(ctx, "files.example.com"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}
