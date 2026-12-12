package domainstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Stored certificates (plan 0027, D6; ADR 0026): a named certificate, stored once and
// chosen by any app domain its names cover. The private key is sealed under
// secretbox.AppColumns() with the AAD "certificates/<id>/key".

// Name limits (D6): a name typed by a user is 1 to MaxCertName characters, the longest a
// domain name can be; a name made by the start-up move may add a "-2" ... "-999" suffix.
const (
	MaxCertName      = 253
	maxMovedCertName = 257
	// MaxStoredList bounds certificates.list.
	MaxStoredList = 200
)

// Errors of the stored-certificate functions. None carries a certificate or a key.
var (
	ErrCertNotFound  = errors.New("domainstore: no such stored certificate")
	ErrCertNameTaken = errors.New("domainstore: a certificate with that name already exists")
	ErrCertName      = errors.New("domainstore: a certificate name is lowercase letters, digits, dots and dashes, and starts with a letter or digit")
)

// ErrCertUncovered is the refusal of ReplaceStoredTx and UseStoredTx when the certificate's
// names do not cover a domain that uses it (or would). It is raised inside the write
// transaction, from the rows as they are there, so a domain that started to use the
// certificate after the caller looked is still counted. SANs is what the certificate covers.
type ErrCertUncovered struct {
	Domains []string
	SANs    []string
}

func (e *ErrCertUncovered) Error() string {
	return "domainstore: the certificate does not cover a domain that uses it"
}

// ErrCertInUse is Delete's refusal: domains still use the certificate.
type ErrCertInUse struct{ Domains []string }

func (e *ErrCertInUse) Error() string { return "domainstore: the certificate is in use by a domain" }

// ValidCertName applies the name rule: lowercase [a-z0-9] first, then [a-z0-9.-], at most
// MaxCertName characters.
func ValidCertName(s string) bool { return validName(s, MaxCertName) }

func validName(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	if last := s[len(s)-1]; last == '.' || last == '-' {
		return false // the web's NAME_RE: a letter or digit first and last
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '.' || c == '-')
		if !ok {
			return false
		}
	}
	return true
}

// StoredInfo is a stored certificate without its key.
type StoredInfo struct {
	ID        int64
	Name      string
	MovedFrom string
	ActorKind string
	ActorID   string
	CertInfo
	UsedBy []string // domain names, by name
	// DatesUnknown: a stored date could not be read; NotBefore and NotAfter are then zero and
	// the certificate is not described as expired.
	DatesUnknown bool
}

const storedCols = `id, name, chain_pem, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, COALESCE(moved_from, ''), actor_kind, actor_id, uploaded_at`

func scanStored(r rowScanner) (StoredInfo, string, error) {
	var si StoredInfo
	var chain, sans, nb, na string
	var origin int
	if err := r.Scan(&si.ID, &si.Name, &chain, &si.SHA256, &si.Issuer, &sans, &nb, &na, &origin, &si.MovedFrom, &si.ActorKind, &si.ActorID, &si.UploadedAt); err != nil {
		return si, "", err
	}
	if err := json.Unmarshal([]byte(sans), &si.SANs); err != nil {
		return si, "", err
	}
	var e1, e2 error
	si.NotBefore, e1 = parseStrictT(nb)
	si.NotAfter, e2 = parseStrictT(na)
	si.DatesUnknown = e1 != nil || e2 != nil
	si.CloudflareOrigin = origin == 1
	return si, chain, nil
}

// ListStored returns every stored certificate (at most MaxStoredList), by name, each with
// the domains that use it. It opens no key.
func (s *Store) ListStored(ctx context.Context) ([]StoredInfo, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT `+storedCols+` FROM certificates ORDER BY name LIMIT ?`, MaxStoredList)
	if err != nil {
		return nil, err
	}
	var out []StoredInfo
	byID := map[int64]int{}
	for rows.Next() {
		si, _, err := scanStored(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		byID[si.ID] = len(out)
		out = append(out, si)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	ur, err := s.DB.R.QueryContext(ctx, `SELECT certificate_id, name FROM domains WHERE certificate_id IS NOT NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer ur.Close()
	for ur.Next() {
		var id int64
		var n string
		if err := ur.Scan(&id, &n); err != nil {
			return nil, err
		}
		if i, ok := byID[id]; ok {
			out[i].UsedBy = append(out[i].UsedBy, n)
		}
	}
	return out, ur.Err()
}

// GetStored returns one stored certificate by name, with its users.
func (s *Store) GetStored(ctx context.Context, name string) (StoredInfo, error) {
	if !validName(name, maxMovedCertName) {
		return StoredInfo{}, ErrCertNotFound
	}
	si, _, err := scanStored(s.DB.R.QueryRowContext(ctx, `SELECT `+storedCols+` FROM certificates WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return StoredInfo{}, ErrCertNotFound
	}
	if err != nil {
		return StoredInfo{}, err
	}
	si.UsedBy, err = s.usedBy(ctx, s.DB.R, si.ID)
	return si, err
}

// GetStoredByID is GetStored by id.
func (s *Store) GetStoredByID(ctx context.Context, id int64) (StoredInfo, error) {
	si, _, err := scanStored(s.DB.R.QueryRowContext(ctx, `SELECT `+storedCols+` FROM certificates WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return StoredInfo{}, ErrCertNotFound
	}
	if err != nil {
		return StoredInfo{}, err
	}
	si.UsedBy, err = s.usedBy(ctx, s.DB.R, si.ID)
	return si, err
}

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

func (s *Store) usedBy(ctx context.Context, q querier, id int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM domains WHERE certificate_id = ? ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// storedRow is what insertStored writes.
type storedRow struct {
	name, movedFrom, chain, sha, issuer string
	sans                                []string
	notBefore, notAfter                 time.Time
	origin                              bool
	who                                 Actor
	uploadedAt                          string // empty: now
}

// insertStored inserts the row with an empty placeholder key, reads the id, seals the key
// under certificates/<id>/key and updates the row, in the caller's write transaction: the
// row is never visible without its key. It returns the id and the sealed ciphertext.
func (s *Store) insertStored(ctx context.Context, tx *sql.Tx, r storedRow, key []byte) (int64, []byte, error) {
	if s.Box == nil {
		return 0, nil, ErrKeyUnavailable
	}
	sans := r.sans
	if sans == nil {
		sans = []string{}
	}
	sj, err := json.Marshal(sans)
	if err != nil {
		return 0, nil, err
	}
	origin := 0
	if r.origin {
		origin = 1
	}
	var moved any
	if r.movedFrom != "" {
		moved = r.movedFrom
	}
	at := r.uploadedAt
	if at == "" {
		at = s.stamp()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO certificates(name, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after,
			cloudflare_origin, moved_from, actor_kind, actor_id, uploaded_at) VALUES (?, ?, x'', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.name, r.chain, r.sha, r.issuer, string(sj), r.notBefore.UTC().Format(TimeLayout), r.notAfter.UTC().Format(TimeLayout),
		origin, moved, r.who.Kind, r.who.ID, at)
	if err != nil {
		if isUnique(err) {
			return 0, nil, ErrCertNameTaken
		}
		return 0, nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, nil, err
	}
	ct, err := s.Box.Seal(keyAAD(id), key)
	if err != nil {
		return 0, nil, ErrKeyUnavailable
	}
	if _, err := tx.ExecContext(ctx, `UPDATE certificates SET key_ciphertext = ? WHERE id = ?`, ct, id); err != nil {
		return 0, nil, err
	}
	return id, ct, nil
}

// PutStoredTx stores a validated certificate under a name, in the caller's write
// transaction, and returns its id. The certificate is validated by the caller
// (domains.Params.NoDomain for a new one). The plaintext key belongs to Validated.
func (s *Store) PutStoredTx(ctx context.Context, tx *sql.Tx, name string, v *domains.Validated, who Actor) (int64, error) {
	if !ValidCertName(name) {
		return 0, ErrCertName
	}
	if v == nil || len(v.KeyPEM()) == 0 || v.ChainPEM == "" || who.Kind == "" || who.ID == "" {
		return 0, errors.New("domainstore: a stored certificate needs a validated certificate and an actor")
	}
	id, _, err := s.insertStored(ctx, tx, storedRow{name: name, chain: v.ChainPEM, sha: v.SHA256, issuer: v.Issuer, sans: v.SANs,
		notBefore: v.NotBefore, notAfter: v.NotAfter, origin: v.CloudflareOrigin, who: who}, v.KeyPEM())
	return id, err
}

// ReplaceStoredTx replaces a stored certificate's chain, key and facts, keeping its id,
// name and AAD. The domains that use it keep pointing at it; the flags that described the
// old certificate are cleared on them. It reads the users inside the transaction and
// refuses with *ErrCertUncovered, changing nothing, when the new names do not cover one of
// them; it returns those users, in name order, for the puts that follow. ErrCertNotFound
// when the id is gone.
func (s *Store) ReplaceStoredTx(ctx context.Context, tx *sql.Tx, id int64, v *domains.Validated, who Actor) ([]string, error) {
	if v == nil || len(v.KeyPEM()) == 0 || v.ChainPEM == "" || who.Kind == "" || who.ID == "" {
		return nil, errors.New("domainstore: a stored certificate needs a validated certificate and an actor")
	}
	if s.Box == nil {
		return nil, ErrKeyUnavailable
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM certificates WHERE id = ?)`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrCertNotFound
	}
	users, err := s.usedBy(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	var uncovered []string
	for _, n := range users {
		if !domains.Covers(v.SANs, n) {
			uncovered = append(uncovered, n)
		}
	}
	if len(uncovered) > 0 {
		return nil, &ErrCertUncovered{Domains: uncovered, SANs: v.SANs}
	}
	ct, err := s.Box.Seal(keyAAD(id), v.KeyPEM())
	if err != nil {
		return nil, ErrKeyUnavailable
	}
	sj, err := json.Marshal(append([]string{}, v.SANs...))
	if err != nil {
		return nil, err
	}
	origin := 0
	if v.CloudflareOrigin {
		origin = 1
	}
	// secure_delete is on for every connection (store.go), so the replaced ciphertext is
	// overwritten in the page rather than left in a free page.
	res, err := tx.ExecContext(ctx, `UPDATE certificates SET chain_pem = ?, key_ciphertext = ?, sha256 = ?, issuer = ?, sans_json = ?, not_before = ?, not_after = ?,
		cloudflare_origin = ?, actor_kind = ?, actor_id = ?, uploaded_at = ? WHERE id = ?`,
		v.ChainPEM, ct, v.SHA256, v.Issuer, string(sj), v.NotBefore.UTC().Format(TimeLayout), v.NotAfter.UTC().Format(TimeLayout),
		origin, who.Kind, who.ID, s.stamp(), id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrCertNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 0, cert_put_refused = 0 WHERE certificate_id = ?`, id); err != nil {
		return nil, err
	}
	return users, nil
}

// DeleteStoredTx deletes a stored certificate that no domain uses (*ErrCertInUse
// otherwise, naming the domains; the foreign key's RESTRICT is the backstop).
func (s *Store) DeleteStoredTx(ctx context.Context, tx *sql.Tx, id int64) error {
	if used, err := s.usedBy(ctx, tx, id); err != nil {
		return err
	} else if len(used) > 0 {
		return &ErrCertInUse{Domains: used}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM certificates WHERE id = ?`, id)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return &ErrCertInUse{}
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCertNotFound
	}
	return nil
}

// UseStoredTx makes an app domain use a stored certificate: an automatic domain is
// switched to the upload source first, then certificate_id is set and the upload flags
// (cert_key_lost, cert_put_refused) are cleared, and a leftover row of the old
// domain_certificates table is deleted. It checks inside the transaction, from the
// certificate's names as they are there, that the certificate covers the domain
// (*ErrCertUncovered otherwise), so a replace that committed first is seen. It does not
// touch the proxy.
func (s *Store) UseStoredTx(ctx context.Context, tx *sql.Tx, name string, id int64) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	var sansJSON string
	err = tx.QueryRowContext(ctx, `SELECT sans_json FROM certificates WHERE id = ?`, id).Scan(&sansJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCertNotFound
	}
	if err != nil {
		return err
	}
	var sans []string
	if err := json.Unmarshal([]byte(sansJSON), &sans); err != nil {
		return err
	}
	var kind, source string
	err = tx.QueryRowContext(ctx, `SELECT kind, cert_source FROM domains WHERE name = ?`, key).Scan(&kind, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if kind != KindApp {
		return ErrNotUploadDomain
	}
	if !domains.Covers(sans, key) {
		return &ErrCertUncovered{Domains: []string{key}, SANs: sans}
	}
	if source == SourceACME {
		if err := s.SwitchToUploadTx(ctx, tx, key); err != nil {
			return err
		}
	}
	if err := s.deleteLegacyTx(ctx, tx, key); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE domains SET certificate_id = ?, cert_key_lost = 0, cert_put_refused = 0 WHERE name = ?`, id, key)
	return err
}

// UsersOf lists the domains that use a certificate, inside a write transaction.
func (s *Store) UsersOf(ctx context.Context, tx *sql.Tx, id int64) ([]string, error) {
	return s.usedBy(ctx, tx, id)
}

// StoredUsers returns, for each stored certificate id, how many domains use it. Used by
// the alert check and the summary: counts only.
func (s *Store) StoredUsers(ctx context.Context) (map[int64]int, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT certificate_id, count(*) FROM domains WHERE certificate_id IS NOT NULL GROUP BY certificate_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// CoveredDomains returns the domain names (of the given rows) a certificate covers,
// sorted: the app domains only.
func CoveredDomains(sans []string, names []string) []string {
	var out []string
	for _, n := range names {
		if domains.Covers(sans, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
