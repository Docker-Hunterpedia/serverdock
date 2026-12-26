package domainstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Certificates whose key is made on the server that uses them (plan 0046 D). The database
// holds the chain only; no key of theirs is ever on the panel. A row with a chain has a
// certificate installed, also while a new one is requested.

// The states of a site_certificates row.
const (
	SiteRequested = "requested"
	SiteInstalled = "installed"
	SiteFailed    = "failed"
)

// SiteCert is the row of one domain and server.
type SiteCert struct {
	State     string
	Reason    string
	Chain     string // the installed one, "" while there is none
	SHA256    string
	NotAfter  string
	Requested string
	Source    string // SiteOwn or SiteInternal
	CAID      int64  // of an internal one
}

// Who signs a site certificate.
const (
	SiteOwn      = "own"
	SiteInternal = "internal"
)

// siteOf matches a site_certificates row s to the domain d and the server its app is on now.
const siteOf = `FROM site_certificates s JOIN domains d ON d.id = s.domain_id
	LEFT JOIN services v ON v.id = d.service_id LEFT JOIN projects p ON p.id = v.project_id
	WHERE ifnull(s.server_name, '') = ifnull(p.server_name, '') COLLATE NOCASE`

// siteInUse is a certificate its domain uses: installed, upload, and no stored certificate.
const siteInUse = ` AND s.chain_pem IS NOT NULL AND d.kind = 'app' AND d.cert_source = 'upload' AND d.certificate_id IS NULL`

// GetSiteCert is the row of name on the server its app is on; ok is false with none.
func (s *Store) GetSiteCert(ctx context.Context, name string) (c SiteCert, ok bool, err error) {
	key, err := dbName(name)
	if err != nil {
		return c, false, nil
	}
	err = s.DB.R.QueryRowContext(ctx, `SELECT s.state, coalesce(s.reason, ''), coalesce(s.chain_pem, ''), coalesce(s.sha256, ''), coalesce(s.not_after, ''), s.requested_at, s.source, coalesce(s.ca_id, 0) `+
		siteOf+` AND d.name = ?`, key).Scan(&c.State, &c.Reason, &c.Chain, &c.SHA256, &c.NotAfter, &c.Requested, &c.Source, &c.CAID)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// RequestSiteCert records that a signing request was handed out; an installed certificate
// stays in the row.
func (s *Store) RequestSiteCert(ctx context.Context, domainID int64, server string) error {
	now := fmtT(s.Now())
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE site_certificates SET state = 'requested', reason = NULL, requested_at = ? WHERE domain_id = ? AND ifnull(server_name, '') = ? COLLATE NOCASE`, now, domainID, server)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) VALUES (?, nullif(?, ''), 'own', 'requested', ?)`, domainID, server, now)
		return err
	})
}

// FailSiteCert records why the last certificate was not installed. The state stays: a request
// that waits keeps its key, and only an explicit new request replaces it.
func (s *Store) FailSiteCert(ctx context.Context, domainID int64, server, reason string) error {
	if r := []rune(reason); len(r) > 300 {
		reason = string(r[:300])
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE site_certificates SET reason = ? WHERE domain_id = ? AND ifnull(server_name, '') = ? COLLATE NOCASE`, reason, domainID, server)
		return err
	})
}

// UseSiteCertTx records an installed certificate and makes the domain use it. d is the
// domain as it was before its server was asked, outside any transaction: what an admin chose
// meanwhile stands (ErrDomainChanged).
func (s *Store) UseSiteCertTx(ctx context.Context, tx *sql.Tx, d Domain, server string, c *domains.SiteChain) error {
	if err := s.unchangedTx(ctx, tx, d); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE site_certificates SET source = 'own', ca_id = NULL, state = 'installed', reason = NULL, chain_pem = ?, sha256 = ?, not_after = ?, installed_at = ?
		WHERE domain_id = ? AND ifnull(server_name, '') = ? COLLATE NOCASE`, string(c.PEM), c.SHA256, fmtT(c.NotAfter), fmtT(s.Now()), d.ID, server)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	cur, err := s.GetTx(ctx, tx, d.Name)
	if err != nil {
		return err
	}
	if cur.CertSource == SourceACME {
		if err := s.SwitchToUploadTx(ctx, tx, d.Name); err != nil {
			return err
		}
	}
	if err := s.deleteLegacyTx(ctx, tx, d.Name); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE domains SET certificate_id = NULL, cert_key_lost = 0, cert_put_refused = 0 WHERE id = ?`, d.ID)
	return err
}

// unchangedTx is ErrDomainChanged when d was removed, moved or given another certificate.
func (s *Store) unchangedTx(ctx context.Context, tx *sql.Tx, d Domain) error {
	now, err := s.GetTx(ctx, tx, d.Name)
	if errors.Is(err, ErrNotFound) {
		return ErrDomainChanged
	} else if err != nil {
		return err
	}
	if now.ID != d.ID || now.ServiceID != d.ServiceID || now.CertSource != d.CertSource || now.CertificateID != d.CertificateID {
		return ErrDomainChanged
	}
	return nil
}

// DeleteSiteCert removes the row of a domain and server.
func (s *Store) DeleteSiteCert(ctx context.Context, domainID int64, server string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM site_certificates WHERE domain_id = ? AND ifnull(server_name, '') = ? COLLATE NOCASE`, domainID, server)
		return err
	})
}

// SiteCertNames are the domains that use a certificate of their own server, server ""
// being this one.
func (s *Store) SiteCertNames(ctx context.Context, server string) (map[string]bool, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT d.name `+siteOf+siteInUse+` AND ifnull(p.server_name, '') = ? COLLATE NOCASE`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

// ShownUploads is Uploads with the certificates made on a server: what pages and expiry
// alerts read. Only Uploads says what the panel can load into a proxy.
func (s *Store) ShownUploads(ctx context.Context) (map[string]UploadSummary, error) {
	out, err := s.Uploads(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.R.QueryContext(ctx, `SELECT d.name, s.chain_pem, s.sha256, s.not_after, s.source = 'internal',
		ifnull((SELECT name FROM internal_ca c WHERE c.id = s.ca_id AND c.state <> 'active'), '') `+siteOf+siteInUse)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u UploadSummary
		var chain, na string
		if err := rows.Scan(&u.Name, &chain, &u.SHA256, &na, &u.Internal, &u.Replaced); err != nil {
			return nil, err
		}
		u.NotAfter, u.Issuer, u.Site = parseT(na), domains.IssuerOf([]byte(chain)), true
		out[u.Name] = u
	}
	return out, rows.Err()
}

// DropMissingSiteCerts marks the certificates of this server that it does not hold as not
// installed: after a restore the database says they are, and their keys are in no archive.
func (s *Store) DropMissingSiteCerts(ctx context.Context, has func(host string) bool) error {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT s.id, d.name FROM site_certificates s JOIN domains d ON d.id = s.domain_id
		WHERE s.server_name IS NULL AND s.chain_pem IS NOT NULL`)
	if err != nil {
		return err
	}
	var gone []int64
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		if !has(name) {
			gone = append(gone, id)
		}
	}
	if err := errors.Join(rows.Close(), rows.Err()); err != nil || len(gone) == 0 {
		return err
	}
	return s.loseSiteCerts(ctx, gone)
}

// LoseSiteCert marks the certificate of a domain that its server said it does not hold.
func (s *Store) LoseSiteCert(ctx context.Context, server, name string) error {
	var id int64
	err := s.DB.R.QueryRowContext(ctx, `SELECT s.id FROM site_certificates s JOIN domains d ON d.id = s.domain_id
		WHERE s.chain_pem IS NOT NULL AND d.name = ? AND ifnull(s.server_name, '') = ? COLLATE NOCASE`, name, server).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.loseSiteCerts(ctx, []int64{id})
}

func (s *Store) loseSiteCerts(ctx context.Context, ids []int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE site_certificates SET state = 'failed', chain_pem = NULL, sha256 = NULL, not_after = NULL,
				reason = CASE source WHEN 'internal' THEN 'the server does not hold this certificate: it has to be signed again'
					ELSE 'the server does not hold this certificate. Install the same certificate again; if it is refused, make a new signing request' END WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}
