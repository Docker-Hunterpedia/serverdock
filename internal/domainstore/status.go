package domainstore

// The name of a status page (plan 0063, S6): one domain of kind 'status' for each page, on this
// server, with an automatic certificate proved over HTTP. It has no service, so no action on an
// app's domain reaches it: the status page's actions add and remove it here.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// ErrStatusName refuses a name a status page cannot have: the proxy must be able to get a
// certificate for exactly this name by itself.
var ErrStatusName = errors.New("a status page needs a public domain of its own: not a wildcard and not a private name")

// SetStatusTx gives the page the name raw, in the caller's write transaction; an empty raw
// takes its name away. The same name again changes nothing, so its certificate stays.
// panelHosts are the panel's own addresses, which no page may have.
func (s *Store) SetStatusTx(ctx context.Context, tx *sql.Tx, page int64, raw string, panelHosts []string) error {
	name := ""
	if raw != "" {
		n, err := domains.CheckAppDomainName(raw, panelHosts)
		if err != nil {
			return err
		}
		if domains.IsWildcard(n.ASCII) || domains.Private(n.ASCII) {
			return ErrStatusName
		}
		name = n.ASCII
	}
	var cur string
	err := tx.QueryRowContext(ctx, `SELECT name FROM domains WHERE status_page_id = ?`, page).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if cur == name {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM domains WHERE status_page_id = ?`, page); err != nil {
		return err
	}
	if name == "" {
		return nil
	}
	if err := s.checkCaps(ctx, tx, 0); err != nil {
		return err
	}
	// A DNS check of another server's covers it: that server could get a certificate for it.
	if covered, err := coveredElsewhere(ctx, tx, name, 0); err != nil {
		return err
	} else if covered {
		return ErrNameNeedsGate
	}
	stamp := s.stamp()
	_, err = tx.ExecContext(ctx, `INSERT INTO domains(name, kind, status_page_id, acme_started_at, created_at) VALUES (?, 'status', ?, ?, ?)`, name, page, stamp, stamp)
	if isUnique(err) {
		return ErrExists
	}
	return err
}

// StatusName is the name of the page, "" when it has none.
func (s *Store) StatusName(ctx context.Context, page int64) (string, error) {
	var name string
	err := s.DB.R.QueryRowContext(ctx, `SELECT name FROM domains WHERE status_page_id = ?`, page).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}
