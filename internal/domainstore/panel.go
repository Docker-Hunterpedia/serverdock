package domainstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The panel domain row (plan 0006 D14, step 10): at most one row of kind 'panel', no
// service, always an automatic production certificate. A name is never edited: a new
// name is a new row, the old one is deleted. acme_restart_log is keyed by name, so
// neither step touches it.

// MetaPanelRedirectFailedAt is the meta key of the panel domain's last failure that stops
// the redirect (a cert_failed of kind unauthorized, dns or connection, D14). It is written
// by RecordCertEvent, read by the control plane's rule and the agent's seed, and cleared by
// a cert_obtained and by any change of the panel domain.
const MetaPanelRedirectFailedAt = "panel_redirect_failed_at"

// PanelRedirectFailedAt is that time, or the zero time.
func (s *Store) PanelRedirectFailedAt(ctx context.Context) (time.Time, error) {
	var v sql.NullString
	if err := s.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaPanelRedirectFailedAt).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	return parseT(v.String), nil
}

// GetPanel returns the panel domain row, if there is one.
func (s *Store) GetPanel(ctx context.Context) (Domain, bool, error) {
	d, err := scanDomain(s.DB.R.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE kind = 'panel'`))
	if errors.Is(err, sql.ErrNoRows) {
		return Domain{}, false, nil
	}
	return d, err == nil, err
}

// SetPanelTx makes raw the panel domain inside the caller's write transaction. It
// checks the name like an app domain (D16, not a --panel-host name, no IP literal or
// reserved name), refuses a name an app domain already has (ErrExists), and counts the
// new row in the 200 cap (a replacement does not add a row, so it is never refused by
// the cap). changed is false when raw already is the panel domain: nothing is written
// and no load is due.
func (s *Store) SetPanelTx(ctx context.Context, tx *sql.Tx, raw string, panelHosts []string) (cur Domain, changed bool, err error) {
	n, err := domains.CheckAppDomain(raw, panelHosts)
	if err != nil {
		return Domain{}, false, err
	}
	var old string
	switch err := tx.QueryRowContext(ctx, `SELECT name FROM domains WHERE kind = 'panel'`).Scan(&old); {
	case errors.Is(err, sql.ErrNoRows):
		if err := s.checkCaps(ctx, tx, 0); err != nil {
			return Domain{}, false, err
		}
	case err != nil:
		return Domain{}, false, err
	case old == n.ASCII:
		d, err := scanDomain(tx.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE kind = 'panel'`))
		return d, false, err
	default:
		if _, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE kind = 'panel'`); err != nil {
			return Domain{}, false, err
		}
	}
	// A new panel domain starts with no recorded failure.
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, MetaPanelRedirectFailedAt); err != nil {
		return Domain{}, false, err
	}
	stamp := s.stamp()
	res, err := tx.ExecContext(ctx, `INSERT INTO domains(name, kind, service_id, cert_source, test_certs, acme_started_at, created_at)
		VALUES (?, 'panel', NULL, 'acme', 0, ?, ?)`, n.ASCII, stamp, stamp)
	if err != nil {
		if isUnique(err) {
			return Domain{}, false, ErrExists
		}
		return Domain{}, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Domain{}, false, err
	}
	d, err := scanDomain(tx.QueryRowContext(ctx, `SELECT `+domainCols+` FROM domains WHERE id = ?`, id))
	return d, true, err
}

// ClearPanelTx deletes the panel domain row; changed is false when there was none.
func (s *Store) ClearPanelTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE kind = 'panel'`)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, MetaPanelRedirectFailedAt); err != nil {
		return false, err
	}
	return n > 0, nil
}
