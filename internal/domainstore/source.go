package domainstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Transaction-level helpers for step 6 and 7's actions: each one is the real code of
// its public wrapper, so an action can put several of them in one write transaction
// (a service and its domain; a source switch and the certificate row).

// AddTx is Add inside the caller's write transaction.
func (s *Store) AddTx(ctx context.Context, tx *sql.Tx, in AddIn) (Domain, error) {
	return s.addTx(ctx, tx, in)
}

// ErrNeedsGate: the domain has a leftover row of the old domain_certificates table and
// the caller did not say the inside-the-action check (fresh two-factor, no token) passed.
// The store refuses to delete a key for a caller that never asked (plan 0006 Revision 8,
// review fix 14).
var ErrNeedsGate = errors.New("domainstore: deleting an uploaded certificate needs the fresh two-factor check")

func (s *Store) certExists(ctx context.Context, tx *sql.Tx, key string) (bool, error) {
	var n bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domain_certificates WHERE domain_id = (SELECT id FROM domains WHERE name = ?))`, key).Scan(&n)
	return n, err
}

// RemoveTx deletes the domain row in tx; a leftover row of the old table goes with it, by
// cascade. A stored certificate the domain used stays (plan 0027): only the choice goes, and
// the certificate can be deleted on its own. The restart log is never touched. gated says
// the caller ran the upload gate; without it a domain that has a certificate or a leftover
// key is refused (ErrNeedsGate).
func (s *Store) RemoveTx(ctx context.Context, tx *sql.Tx, name string, gated bool) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	if !gated {
		if has, err := s.certExists(ctx, tx, key); err != nil {
			return err
		} else if has {
			return ErrNeedsGate
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE name = ? AND kind = 'app'`, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetTx reads a domain inside tx.
func (s *Store) GetTx(ctx context.Context, tx *sql.Tx, name string) (Domain, error) {
	key, err := dbName(name)
	if err != nil {
		return Domain{}, err
	}
	d, err := scanDomain(tx.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE name = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Domain{}, ErrNotFound
	}
	return d, err
}

// SwitchToUploadTx makes an automatic app domain use an uploaded certificate. The
// pause state, the streak, Let's Encrypt's flag and the test flag are cleared with
// it (a CHECK requires it); the restart log is kept (D10a).
func (s *Store) SwitchToUploadTx(ctx context.Context, tx *sql.Tx, name string) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE domains SET cert_source = 'upload', test_certs = 0, acme_paused = 0, acme_le_paused = 0, acme_pause_streak = 0,
		paused_until = NULL, acme_started_at = NULL, cert_obtained_at = NULL, cert_error_code = NULL, cert_error_detail = NULL, cert_error_at = NULL, cert_retry_after = NULL,
		cert_fail_times = '[]' WHERE name = ? AND kind = 'app' AND cert_source = 'acme'`, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SwitchToAutomaticTx makes an upload domain automatic, in the caller's transaction, in
// this order: (1) until the old table is dropped, the domain's leftover
// domain_certificates row is deleted (the trigger domains_source_needs_no_certificate
// refuses the switch while one exists); (2) certificate_id is cleared and (3) the source
// switched, in one UPDATE. The stored certificate itself is kept (plan 0027, D9). A
// missing row is fine. The Setting-up clock starts now and the upload flags are cleared.
func (s *Store) SwitchToAutomaticTx(ctx context.Context, tx *sql.Tx, name string, gated bool) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	if domains.Private(key) {
		return ErrPrivateName
	}
	if !gated {
		if has, err := s.certExists(ctx, tx, key); err != nil {
			return err
		} else if has {
			return ErrNeedsGate
		}
	}
	if err := s.deleteLegacyTx(ctx, tx, key); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	// A wildcard is proved by DNS-01 only (plan 0041), so it takes the zone it is in.
	challenge, zone := "", sql.NullInt64{}
	if domains.IsWildcard(key) {
		z, ok, err := ZoneHolding(ctx, tx, key)
		if err != nil {
			return err
		}
		if !ok || z.Token == nil || z.State == ZoneRefused {
			return ErrNoZone
		}
		challenge, zone = "dns", sql.NullInt64{Int64: z.ID, Valid: true}
	}
	res, err := tx.ExecContext(ctx, `UPDATE domains SET challenge = coalesce(nullif(?, ''), challenge), zone_id = coalesce(?, zone_id), certificate_id = NULL, cert_source = 'acme', cert_key_lost = 0, cert_put_refused = 0, acme_started_at = ?, cert_obtained_at = NULL,
		cert_error_code = NULL, cert_error_detail = NULL, cert_error_at = NULL, cert_retry_after = NULL, cert_fail_times = '[]'
		WHERE name = ? AND kind = 'app' AND cert_source = 'upload'`, challenge, zone, fmtT(s.Now()), key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTestCertsTx sets the per-domain test-certificate flag of an automatic app
// domain. Going from test to production restarts the Setting-up clock.
func (s *Store) SetTestCertsTx(ctx context.Context, tx *sql.Tx, name string, on bool) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	v := 0
	if on {
		v = 1
	}
	res, err := tx.ExecContext(ctx, `UPDATE domains SET test_certs = ?, acme_pause_streak = 0, acme_started_at = ?, cert_obtained_at = NULL, cert_error_code = NULL, cert_error_detail = NULL, cert_error_at = NULL,
		cert_retry_after = NULL WHERE name = ? AND kind = 'app' AND cert_source = 'acme'`, v, fmtT(s.Now()), key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MoveTx moves an app domain to another service (a table swap, D3), within the caps.
func (s *Store) MoveTx(ctx context.Context, tx *sql.Tx, name string, serviceID int64) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	var cur int64
	if err := tx.QueryRowContext(ctx, `SELECT service_id FROM domains WHERE name = ? AND kind = 'app'`, key).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services WHERE id = ?)`, serviceID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNoService
	}
	if cur == serviceID {
		return nil
	}
	if err := s.checkCaps(ctx, tx, serviceID); err != nil && !errors.Is(err, ErrTooMany) {
		return err // the total does not grow with a move
	}
	// A redirect stays inside one service: a moved domain takes none with it and leaves none behind.
	if _, err := tx.ExecContext(ctx, `UPDATE domains SET redirect_to_id = NULL WHERE redirect_to_id = (SELECT id FROM domains WHERE name = ?)`, key); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE domains SET service_id = ?, acme_pause_streak = 0, redirect_to_id = NULL WHERE name = ?`, serviceID, key)
	return err
}

// SetRouteError records or clears why the generator left a domain out.
// The name is a stored one (read from the table), so it is used as it is: a row that
// no longer passes the name rules is exactly the one that needs the error.
func (s *Store) SetRouteError(ctx context.Context, name, msg string) error {
	key := name
	var v any
	if msg != "" {
		v = msg
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE domains SET route_error = ? WHERE name = ? AND route_error IS NOT ?`, v, key, v)
		return err
	})
}

// UploadSummary is the public part of the stored certificate an upload domain uses, read
// without opening the key.
type UploadSummary struct {
	Name     string // the domain
	CertID   int64
	CertName string
	SHA256   string
	NotAfter time.Time
	Issuer   string
	Origin   bool
	Site     bool // the key was made on the server and only it holds it (plan 0046 D)
	Internal bool // and the panel's internal CA signed it (plan 0046 G)
	// Replaced is that authority's name once it signs no more.
	Replaced string
}

// Uploads returns the stored certificate of every upload domain that has one, by domain
// name, without opening any key.
func (s *Store) Uploads(ctx context.Context) (map[string]UploadSummary, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT d.name, c.id, c.name, c.sha256, c.not_after, c.issuer, c.cloudflare_origin FROM certificates c
		JOIN domains d ON d.certificate_id = c.id WHERE d.kind = 'app' AND d.cert_source = 'upload'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]UploadSummary{}
	for rows.Next() {
		var u UploadSummary
		var na string
		var origin int
		if err := rows.Scan(&u.Name, &u.CertID, &u.CertName, &u.SHA256, &na, &u.Issuer, &origin); err != nil {
			return nil, err
		}
		u.NotAfter, u.Origin = parseT(na), origin == 1
		out[u.Name] = u
	}
	return out, rows.Err()
}

// Primary is the name of the service's oldest app domain (D20), or "". Never a wildcard: it
// becomes SD_FQDN, which must be a real address.
func (s *Store) Primary(ctx context.Context, serviceID int64) (string, error) {
	var n string
	err := s.DB.R.QueryRowContext(ctx, `SELECT name FROM domains WHERE service_id = ? AND kind = 'app' AND name NOT LIKE '*.%' ORDER BY id LIMIT 1`, serviceID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return n, err
}

// SetFlag and ClearFlags expose the boot pass's certificate flags to the actions.
func (s *Store) SetFlag(ctx context.Context, name, col string) error {
	return s.setFlag(ctx, name, col)
}

// ClearFlags clears cert_key_lost and cert_put_refused.
func (s *Store) ClearFlags(ctx context.Context, name string) error { return s.clearFlags(ctx, name) }

// AcmeStartedAt is the Setting-up clock of the row.
func (d Domain) StartedAt() time.Time { return parseT(d.AcmeStartedAt) }

// Times of a row, parsed.
func (d Domain) ErrAt() time.Time        { return parseT(d.CertErrorAt) }
func (d Domain) RetryAfter() time.Time   { return parseT(d.CertRetryAfter) }
func (d Domain) ObtainedAt() time.Time   { return parseT(d.CertObtainedAt) }
func (d Domain) PausedUntilT() time.Time { return parseT(d.PausedUntil) }

// MaxDNSCheckJSON bounds the stored result of domains.check.
const MaxDNSCheckJSON = 16 << 10

// SetDNSCheck stores the cleaned result of the last domains.check for a domain that
// exists (D8). It reports false when there is no such domain (a check made from the Add
// form before the name was added stores nothing). A result larger than MaxDNSCheckJSON
// is not stored.
func (s *Store) SetDNSCheck(ctx context.Context, name, resultJSON string) (bool, error) {
	if len(resultJSON) > MaxDNSCheckJSON {
		return false, errors.New("domainstore: the check result is too large to store")
	}
	var found bool
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE domains SET dns_check_json = ?, dns_checked_at = ? WHERE name = ?`, resultJSON, s.stamp(), name)
		if err != nil {
			return err
		}
		n, _ := r.RowsAffected()
		found = n > 0
		return nil
	})
	return found, err
}

// HasUpload reports whether a domain holds a certificate key: a stored certificate, or a
// leftover row of the old table. It is the question the upload gate asks.
func (s *Store) HasUpload(ctx context.Context, name string) (bool, error) {
	key, err := dbName(name)
	if err != nil {
		return false, nil
	}
	var has bool
	err = s.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains d WHERE d.name = ? AND (d.certificate_id IS NOT NULL
		OR EXISTS(SELECT 1 FROM domain_certificates c WHERE c.domain_id = d.id)
		OR d.cert_source = 'upload' AND EXISTS(SELECT 1 FROM site_certificates s WHERE s.domain_id = d.id AND s.chain_pem IS NOT NULL)))`, key).Scan(&has)
	return has, err
}
