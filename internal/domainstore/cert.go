package domainstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Actor is who uploaded a certificate (the audit actor of the action that called it).
type Actor struct {
	Kind string // "user", "token", ...
	ID   string
}

// legacyKeyAAD is the AAD of a key sealed by an earlier release in domain_certificates:
// the domain's ASCII name. Only the start-up move (MoveLegacyCertificates) opens one.
func legacyKeyAAD(name string) string { return "domain_certificates/" + name + "/key" }

// keyAAD is the additional authenticated data of a stored certificate's key: its id,
// which AUTOINCREMENT never reuses, so a ciphertext copied to another row does not open
// (plan 0027, D6; ADR 0026).
func keyAAD(id int64) string { return "certificates/" + strconv.FormatInt(id, 10) + "/key" }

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

// LoadCertificate returns a domain's stored certificate with its key opened. It is
// ErrNotFound when the domain has none (it waits for one, or the key was forgotten by
// --forget-app-secrets), and ErrKeyUnavailable when the key cannot be opened: the box is
// missing, the key is not the one it was sealed with, or the ciphertext was sealed for
// another row. That error never says which and never carries bytes.
func (s *Store) LoadCertificate(ctx context.Context, name string) (*StoredCert, error) {
	key, err := dbName(name)
	if err != nil {
		return nil, err
	}
	id, err := s.certIDOf(ctx, key)
	if err != nil {
		return nil, err
	}
	return s.LoadStored(ctx, id)
}

// certIDOf is the id of the stored certificate an upload domain uses, ErrNotFound when
// the domain has none.
func (s *Store) certIDOf(ctx context.Context, key string) (int64, error) {
	var id sql.NullInt64
	err := s.DB.R.QueryRowContext(ctx, `SELECT certificate_id FROM domains WHERE name = ? AND kind = 'app' AND cert_source = 'upload'`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !id.Valid {
		return 0, ErrNotFound
	}
	return id.Int64, err
}

// LoadStored returns a stored certificate with its key opened (ErrCertNotFound, or
// ErrKeyUnavailable as for LoadCertificate).
func (s *Store) LoadStored(ctx context.Context, id int64) (*StoredCert, error) {
	var c StoredCert
	var ct []byte
	var sans, nb, na string
	var origin int
	err := s.DB.R.QueryRowContext(ctx, `SELECT chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, uploaded_at
		FROM certificates WHERE id = ?`, id).Scan(&c.ChainPEM, &ct, &c.SHA256, &c.Issuer, &sans, &nb, &na, &origin, &c.UploadedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if s.Box == nil {
		return nil, ErrKeyUnavailable
	}
	pt, err := s.Box.Open(keyAAD(id), ct)
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	if err := json.Unmarshal([]byte(sans), &c.SANs); err != nil {
		wipe(pt)
		return nil, err
	}
	if c.NotBefore, err = time.Parse(TimeLayout, nb); err != nil {
		wipe(pt)
		return nil, err
	}
	if c.NotAfter, err = time.Parse(TimeLayout, na); err != nil {
		wipe(pt)
		return nil, err
	}
	c.CloudflareOrigin = origin == 1
	c.keyPEM = pt
	return &c, nil
}

// Wipe overwrites the opened key. Call it once the key has been put into the proxy.
func (c *StoredCert) Wipe() { wipe(c.keyPEM) }

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// deleteLegacyTx removes a domain's leftover row of the old domain_certificates table.
// ErrNotFound when there is none. (Dropped with the table in the next minor release.)
func (s *Store) deleteLegacyTx(ctx context.Context, tx *sql.Tx, name string) error {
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
