package domainstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Actor is who uploaded a certificate (the audit actor of the action that called it).
type Actor struct {
	Kind string // "user", "token", ...
	ID   string
}

// keyAAD is the additional authenticated data of an uploaded key: the domain's ASCII
// name, which is never edited, so a ciphertext copied to another domain's row does not
// open (plan 0006, D11).
func keyAAD(name string) string { return "domain_certificates/" + name + "/key" }

// CertInfo is the public description of a stored certificate. It never holds the key.
type CertInfo struct {
	SHA256           string
	Issuer           string
	SANs             []string
	NotBefore        time.Time
	NotAfter         time.Time
	CloudflareOrigin bool
	UploadedAt       string
}

// StoredCert is a stored certificate with its opened key, for the boot pass that puts
// it into the proxy (step 5). The key is reachable only through KeyPEM and is never
// printed or serialised: every fmt verb shows the fingerprint, and the struct has no
// exported key field for encoding/json. Never log, return or echo KeyPEM.
type StoredCert struct {
	CertInfo
	ChainPEM string
	keyPEM   []byte
}

// KeyPEM returns the opened private key (one PEM block).
func (c *StoredCert) KeyPEM() []byte { return c.keyPEM }

// String, GoString and Format keep the key out of formatted output.
func (c StoredCert) String() string { return "stored certificate " + c.SHA256 }

// GoString implements fmt.GoStringer.
func (c StoredCert) GoString() string { return c.String() }

// Format implements fmt.Formatter.
func (c StoredCert) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

// PutCertificate stores a validated upload for an app domain whose source is
// 'upload', sealing the private key under AppColumns with the domain's AAD, and replacing
// any earlier certificate in the same transaction. A new certificate clears
// cert_key_lost and cert_put_refused: the flags describe the old one.
//
// It does not switch the domain's source (step 7's actions do, in one transaction with
// the load), it does not check fresh sign-in, and it does not touch the proxy.
func (s *Store) PutCertificate(ctx context.Context, name string, v *domains.Validated, who Actor) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.putTx(ctx, tx, name, v, who) })
}

// putTx is PutCertificate inside the caller's write transaction (step 7 switches the
// source and stores the certificate in one). The upload must have been validated for this
// very domain: Validated.Domain() must equal the name's ASCII form.
func (s *Store) putTx(ctx context.Context, tx *sql.Tx, name string, v *domains.Validated, who Actor) error {
	if v == nil || len(v.KeyPEM()) == 0 || v.ChainPEM == "" || who.Kind == "" || who.ID == "" {
		return errors.New("domainstore: an upload needs a validated certificate and an actor")
	}
	key, err := dbName(name)
	if err != nil {
		return err
	}
	if v.Domain() != key {
		return ErrWrongDomain
	}
	if s.Box == nil {
		return ErrKeyUnavailable
	}
	ct, err := s.Box.Seal(keyAAD(key), v.KeyPEM())
	if err != nil {
		return ErrKeyUnavailable
	}
	sansList := v.SANs
	if sansList == nil {
		sansList = []string{}
	}
	sans, err := json.Marshal(sansList)
	if err != nil {
		return err
	}
	origin := 0
	if v.CloudflareOrigin {
		origin = 1
	}
	var id int64
	var kind, source string
	err = tx.QueryRowContext(ctx, `SELECT id, kind, cert_source FROM domains WHERE name = ?`, key).Scan(&id, &kind, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if kind != KindApp || source != SourceUpload {
		return ErrNotUploadDomain
	}
	// secure_delete is on for every connection (store.go), so the replaced ciphertext is
	// overwritten in the page rather than left in a free page.
	if _, err := tx.ExecContext(ctx, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after,
			cloudflare_origin, actor_kind, actor_id, uploaded_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(domain_id) DO UPDATE SET chain_pem = excluded.chain_pem, key_ciphertext = excluded.key_ciphertext, sha256 = excluded.sha256,
			issuer = excluded.issuer, sans_json = excluded.sans_json, not_before = excluded.not_before, not_after = excluded.not_after,
			cloudflare_origin = excluded.cloudflare_origin, actor_kind = excluded.actor_kind, actor_id = excluded.actor_id, uploaded_at = excluded.uploaded_at`,
		id, v.ChainPEM, ct, v.SHA256, v.Issuer, string(sans), v.NotBefore.UTC().Format(TimeLayout), v.NotAfter.UTC().Format(TimeLayout),
		origin, who.Kind, who.ID, s.stamp()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 0, cert_put_refused = 0 WHERE id = ?`, id)
	return err
}

// LoadCertificate returns a domain's stored certificate with its key opened. It is
// ErrNotFound when the domain has none (never uploaded, or deleted by
// --forget-app-secrets), and ErrKeyUnavailable when the key cannot be opened: the box is
// missing, the key is not the one it was sealed with, or the ciphertext was sealed for
// another domain. That error never says which and never carries bytes.
func (s *Store) LoadCertificate(ctx context.Context, name string) (*StoredCert, error) {
	key, err := dbName(name)
	if err != nil {
		return nil, err
	}
	var c StoredCert
	var ct []byte
	var sans, nb, na string
	var origin int
	err = s.DB.R.QueryRowContext(ctx, `SELECT c.chain_pem, c.key_ciphertext, c.sha256, c.issuer, c.sans_json, c.not_before, c.not_after, c.cloudflare_origin, c.uploaded_at
		FROM domain_certificates c JOIN domains d ON d.id = c.domain_id WHERE d.name = ? AND d.kind = 'app' AND d.cert_source = 'upload'`, key).
		Scan(&c.ChainPEM, &ct, &c.SHA256, &c.Issuer, &sans, &nb, &na, &origin, &c.UploadedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if s.Box == nil {
		return nil, ErrKeyUnavailable
	}
	pt, err := s.Box.Open(keyAAD(key), ct)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	if err := json.Unmarshal([]byte(sans), &c.SANs); err != nil {
		return nil, err
	}
	if c.NotBefore, err = time.Parse(TimeLayout, nb); err != nil {
		return nil, err
	}
	if c.NotAfter, err = time.Parse(TimeLayout, na); err != nil {
		return nil, err
	}
	c.CloudflareOrigin = origin == 1
	c.keyPEM = pt
	return &c, nil
}

// DeleteCertificate removes a domain's stored certificate and key. The domain row stays.
// ErrNotFound when there is none. (Step 7's use_automatic and remove run the fresh
// two-factor check first.)
func (s *Store) DeleteCertificate(ctx context.Context, name string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return s.deleteCertTx(ctx, tx, name) })
}

// deleteCertTx is DeleteCertificate inside the caller's transaction: the switch to
// automatic runs it BEFORE changing cert_source, in the same transaction (a trigger
// refuses the switch while a certificate row exists).
func (s *Store) deleteCertTx(ctx context.Context, tx *sql.Tx, name string) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM domain_certificates WHERE domain_id = (SELECT id FROM domains WHERE name = ?)`, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
