package domainstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/internalca"
)

// The panel's authority for private names (plan 0046 G). The only key here is the issuer's,
// sealed; the root's is kept nowhere.

// The states of an internal_ca row.
const (
	CAActive  = "active"
	CARetired = "retired" // replaced: its root is still on devices
	CALost    = "lost"    // its key cannot be opened any more
)

var (
	// ErrPrivateName: a private name outside the zones of the active authority, or with a
	// certificate source that cannot serve it.
	ErrPrivateName = errors.New("domainstore: a private name needs a certificate of the internal CA, and a zone of it that holds the name")
	// ErrEnrollmentChanged: the server was enrolled again since it was looked at.
	ErrEnrollmentChanged = errors.New("domainstore: the server was enrolled again")
	// ErrCAExists: there is an active authority already, or an older root is still listed.
	ErrCAExists = errors.New("domainstore: an internal CA exists")
	// ErrDomainChanged: the domain was removed, moved or given another certificate while its
	// server was asked.
	ErrDomainChanged = errors.New("domainstore: the domain changed meanwhile")
	// ErrCAInUse: a name is served with a certificate of this authority.
	ErrCAInUse = errors.New("domainstore: a name uses a certificate of this internal CA")
)

// CA is an internal_ca row without its key.
type CA struct {
	ID        int64
	Name      string
	Zones     []string
	RootPEM   string
	IssuerPEM string
	State     string
	NotAfter  string
	CreatedAt string
}

const caCols = `id, name, zones_json, root_pem, issuer_pem, state, not_after, created_at`

func scanCA(row interface{ Scan(...any) error }) (CA, error) {
	var c CA
	var zones string
	if err := row.Scan(&c.ID, &c.Name, &zones, &c.RootPEM, &c.IssuerPEM, &c.State, &c.NotAfter, &c.CreatedAt); err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(zones), &c.Zones)
}

// CAs lists every authority, the newest first.
func (s *Store) CAs(ctx context.Context) ([]CA, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT `+caCols+` FROM internal_ca ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CA
	for rows.Next() {
		c, err := scanCA(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type queryRow interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func activeCA(ctx context.Context, q queryRow) (CA, bool, error) {
	c, err := scanCA(q.QueryRowContext(ctx, `SELECT `+caCols+` FROM internal_ca WHERE state = 'active'`))
	if errors.Is(err, sql.ErrNoRows) {
		return CA{}, false, nil
	}
	return c, err == nil, err
}

// ActiveCA is the authority that signs; ok is false with none.
func (s *Store) ActiveCA(ctx context.Context) (CA, bool, error) { return activeCA(ctx, s.DB.R) }

// SealedCAKey is the issuer key of an active authority, still sealed.
func (s *Store) SealedCAKey(ctx context.Context, id int64) ([]byte, error) {
	var b []byte
	err := s.DB.R.QueryRowContext(ctx, `SELECT issuer_key FROM internal_ca WHERE id = ? AND state = 'active'`, id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

// AddCA stores a new active authority. seal gets the row's id, which the key is bound to.
// With replace the active one becomes retired; without it there must be no active one.
// A retired or lost authority may stay beside a new one only when it was lost: a replacement
// waits until the older root is removed.
func (s *Store) AddCA(ctx context.Context, c CA, replace bool, seal func(id int64) ([]byte, error)) (CA, error) {
	zones, err := json.Marshal(c.Zones)
	if err != nil {
		return CA{}, err
	}
	var out CA
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var active, retired int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state = 'active'), count(*) FILTER (WHERE state <> 'active') FROM internal_ca`).Scan(&active, &retired); err != nil {
			return err
		}
		switch {
		case !replace && active > 0, replace && (active == 0 || retired > 0):
			return ErrCAExists
		case replace:
			if _, err := tx.ExecContext(ctx, `UPDATE internal_ca SET state = 'retired', issuer_key = NULL WHERE state = 'active'`); err != nil {
				return err
			}
		}
		// A new authority is the admin's own of now: no restore's doubt is about it.
		if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, CAUnconfirmedKey); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO internal_ca(name, zones_json, root_pem, issuer_pem, state, not_after, created_at)
			VALUES (?, ?, ?, ?, 'retired', ?, ?)`, c.Name, string(zones), c.RootPEM, c.IssuerPEM, c.NotAfter, fmtT(s.Now()))
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		key, err := seal(id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE internal_ca SET state = 'active', issuer_key = ? WHERE id = ?`, key, id); err != nil {
			return err
		}
		out, err = scanCA(tx.QueryRowContext(ctx, `SELECT `+caCols+` FROM internal_ca WHERE id = ?`, id))
		return err
	})
	return out, err
}

// CAUnconfirmedKey is the meta row that holds the id of the authority which was active when
// ServerDock was restored from a backup (deploy.HoldRestored): an older state may name an
// authority the devices no longer trust. Nothing is signed with it until an admin confirms.
const CAUnconfirmedKey = "internal_ca_unconfirmed"

// CAUnconfirmed reports whether the authority waits for that confirmation.
func (s *Store) CAUnconfirmed(ctx context.Context, id int64) (bool, error) {
	var held bool
	err := s.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM meta WHERE key = ? AND value = ?)`, CAUnconfirmedKey, strconv.FormatInt(id, 10)).Scan(&held)
	return held, err
}

// ConfirmCA records that an admin confirmed the authority after a restore.
func (s *Store) ConfirmCA(ctx context.Context, id int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ? AND value = ?`, CAUnconfirmedKey, strconv.FormatInt(id, 10))
		return err
	})
}

// caInUse matches the site certificates of an authority that their domain is served with, on
// whichever server.
const caInUse = `FROM site_certificates s JOIN domains d ON d.id = s.domain_id
	WHERE s.ca_id = ? AND s.chain_pem IS NOT NULL AND d.kind = 'app' AND d.cert_source = 'upload' AND d.certificate_id IS NULL`

// CANames are the names served with a certificate of the authority.
func (s *Store) CANames(ctx context.Context, id int64) ([]string, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT DISTINCT d.name `+caInUse+` ORDER BY d.name`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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

// RemoveCA deletes an authority that no name uses, with the rows of certificates it signed
// that are no longer in use. A private name must stay inside the zones of an active one.
func (s *Store) RemoveCA(ctx context.Context, id int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+caInUse+`)`, id).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrCAInUse
		}
		// A row that is waiting for a certificate keeps the domain's request: it becomes the
		// admin's own to answer.
		if _, err := tx.ExecContext(ctx, `UPDATE site_certificates SET source = 'own', ca_id = NULL, chain_pem = NULL, sha256 = NULL, not_after = NULL, installed_at = NULL
			WHERE ca_id = ? AND state = 'requested'`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM site_certificates WHERE ca_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM internal_ca WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// privateAllowed says whether an app may be served under the private name: only with an
// uploaded certificate, inside a zone of the active authority.
func privateAllowed(ctx context.Context, tx *sql.Tx, name, source string) error {
	if !domains.Private(name) {
		return nil
	}
	c, ok, err := activeCA(ctx, tx)
	if err != nil {
		return err
	}
	if !ok || source != SourceUpload || !internalca.InZones(c.Zones, name) {
		return ErrPrivateName
	}
	return nil
}

// ZoneOverName is the authority that may sign name, "" for none: the panel's address may not
// move inside one (plan 0046 G). Every listed root counts, also a retired one: devices still
// trust it.
func (s *Store) ZoneOverName(ctx context.Context, name string) (string, error) {
	cas, err := s.CAs(ctx)
	if err != nil {
		return "", err
	}
	// In the stored form of zones: a Unicode spelling or a space must not slip past.
	n, err := domains.ParseDomainName(name)
	if err != nil {
		return "", nil // no domain name: the caller refuses it
	}
	name = n.ASCII
	for _, c := range cas {
		if internalca.InZones(c.Zones, name) {
			return c.Name, nil
		}
	}
	return "", nil
}

// UseInternalCertTx records a certificate the authority signed for a key on server, and makes
// the domain use it. It takes over the row of an earlier certificate of the pair.
func (s *Store) UseInternalCertTx(ctx context.Context, tx *sql.Tx, d Domain, server, enrolledAt string, caID int64, c *domains.SiteChain) error {
	if err := enrollmentUnchanged(ctx, tx, server, enrolledAt); err != nil {
		return err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM internal_ca WHERE id = ? AND state = 'active')`, caID).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrNotFound
	}
	// Before the row is made: for a removed domain the insert itself fails, with another error.
	if err := s.unchangedTx(ctx, tx, d); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO site_certificates(domain_id, server_name, source, state, requested_at) VALUES (?, nullif(?, ''), 'own', 'requested', ?)
		ON CONFLICT DO NOTHING`, d.ID, server, fmtT(s.Now())); err != nil {
		return err
	}
	if err := s.UseSiteCertTx(ctx, tx, d, server, c); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE site_certificates SET source = 'internal', ca_id = ? WHERE domain_id = ? AND ifnull(server_name, '') = ? COLLATE NOCASE`, caID, d.ID, server)
	return err
}

// InternalRow is a domain served with the active authority.
type InternalRow struct {
	Name   string
	Server string // "" for this one
	// Due: the certificate ends before the asked time, or its server holds none any more. A
	// signing request of the admin's own, made in the last two weeks, keeps its key.
	Due bool
	// Held: its server waits for a confirmation (HeldServers). Nothing is signed for it: a
	// stolen enrollment token must not yield a certificate.
	Held bool
}

// confirmedKey is the meta key of the enrollment of a server that an admin confirmed: the
// server's enrolled_at at that moment.
func confirmedKey(server string) string { return "internal_ca_confirmed:" + strings.ToLower(server) }

// RequestKeeps is how long a signing request of the admin's own keeps its key: nothing is
// signed for the name by itself meanwhile.
const RequestKeeps = 14 * 24 * time.Hour

// InternalRows lists the domains served with the active authority, those without a certificate
// and then those that end first at the front; before says what is due.
func (s *Store) InternalRows(ctx context.Context, before time.Time) ([]InternalRow, error) {
	held, err := s.HeldServers(ctx)
	if err != nil {
		return nil, err
	}
	ca, _, err := s.ActiveCA(ctx)
	if err != nil {
		return nil, err
	}
	// A certificate that already ends with the authority cannot be given a later end: it is
	// not due, or every name would be signed again each day of the authority's last month.
	var end time.Time
	if ca.NotAfter != "" {
		if end, err = time.Parse(time.RFC3339, ca.NotAfter); err != nil {
			return nil, err
		}
	}
	rows, err := s.DB.R.QueryContext(ctx, `SELECT d.name, ifnull(s.server_name, ''), s.chain_pem IS NULL OR s.not_after < ? AND s.not_after < ?,
		s.state = 'requested' AND s.requested_at > ? `+siteOf+`
		AND s.ca_id = (SELECT id FROM internal_ca WHERE state = 'active')
		AND d.kind = 'app' AND d.cert_source = 'upload' AND d.certificate_id IS NULL
		ORDER BY CASE WHEN s.chain_pem IS NULL THEN '' ELSE s.not_after END, d.name`,
		fmtT(before), fmtT(end), fmtT(s.Now().Add(-RequestKeeps)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []InternalRow
	for rows.Next() {
		var r InternalRow
		var waiting bool
		if err := rows.Scan(&r.Name, &r.Server, &r.Due, &waiting); err != nil {
			return nil, err
		}
		r.Due = r.Due && !waiting
		r.Held = slices.ContainsFunc(held, func(h HeldServer) bool { return strings.EqualFold(h.Server, r.Server) })
		out = append(out, r)
	}
	return out, rows.Err()
}

// HeldServer is a server the authority has signed for, enrolled since (or known from a restored
// state), whose present enrollment no admin has confirmed. Nothing is signed for it until one does.
type HeldServer struct {
	Server, EnrolledAt, EnrolledFrom string
}

// signedKey is the meta key of the last signing for a server. It is kept apart from the
// certificate rows: removing a domain or an authority must not lift the wait.
func signedKey(server string) string { return "internal_ca_signed:" + strings.ToLower(server) }

// HeldServers lists the servers that wait for a confirmation.
func (s *Store) HeldServers(ctx context.Context) ([]HeldServer, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT sv.name, sv.enrolled_at, ifnull(sv.enrolled_from, ''), m.value,
		ifnull((SELECT value FROM meta WHERE key = 'internal_ca_confirmed:' || lower(sv.name)), '')
		FROM servers sv JOIN meta m ON m.key = 'internal_ca_signed:' || lower(sv.name)
		WHERE sv.enrolled_at IS NOT NULL AND sv.state = 'enrolled' ORDER BY sv.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []HeldServer
	for rows.Next() {
		var h HeldServer
		var signed, confirmed string
		if err := rows.Scan(&h.Server, &h.EnrolledAt, &h.EnrolledFrom, &signed, &confirmed); err != nil {
			return nil, err
		}
		if confirmed != h.EnrolledAt && signedBefore(signed, h.EnrolledAt) {
			out = append(out, h)
		}
	}
	return out, rows.Err()
}

// SignedServers are the names of the servers that ever got a certificate of an internal CA,
// also removed and revoked ones: the alerts that may be open for them.
func (s *Store) SignedServers(ctx context.Context) ([]string, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT substr(key, length('internal_ca_signed:') + 1) FROM meta WHERE key GLOB 'internal_ca_signed:*'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// Enrollment is the present enrollment of server ("" for this one and for one that has none)
// and whether it waits for a confirmation.
func (s *Store) Enrollment(ctx context.Context, server string) (enrolledAt string, held bool, err error) {
	if server == "" {
		return "", false, nil
	}
	err = s.DB.R.QueryRowContext(ctx, `SELECT ifnull(enrolled_at, '') FROM servers WHERE name = ?`, server).Scan(&enrolledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	all, err := s.HeldServers(ctx)
	return enrolledAt, slices.ContainsFunc(all, func(h HeldServer) bool { return strings.EqualFold(h.Server, server) }), err
}

// enrollmentUnchanged is ErrEnrollmentChanged when server is not enrolled as it was.
func enrollmentUnchanged(ctx context.Context, tx *sql.Tx, server, enrolledAt string) error {
	if server == "" {
		return nil
	}
	var now string
	err := tx.QueryRowContext(ctx, `SELECT ifnull(enrolled_at, '') FROM servers WHERE name = ?`, server).Scan(&now)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if now != enrolledAt {
		return ErrEnrollmentChanged
	}
	return nil
}

// MarkSigned records, before a certificate leaves the panel, that one is signed for server,
// if it is still enrolled as enrolledAt. at is a time read before enrolledAt, so that any
// later enrollment counts as newer than the certificate.
func (s *Store) MarkSigned(ctx context.Context, server, enrolledAt string, at time.Time) error {
	if server == "" {
		return nil
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := enrollmentUnchanged(ctx, tx, server, enrolledAt); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, signedKey(server), fmtT(at))
		return err
	})
}

// signedBefore says whether a certificate was installed before its server's enrollment.
// enrolled_at is kept to the second, so the same second counts as before; a time that cannot
// be read does too.
func signedBefore(installed, enrolled string) bool {
	e, err := time.Parse(time.RFC3339, enrolled)
	i := parseT(installed)
	return err != nil || i.IsZero() || i.Before(e.Add(time.Second))
}

// ConfirmServer records that an admin accepts the enrollment of server made at enrolledAt,
// the one the admin saw, for the certificates of the internal CA.
func (s *Store) ConfirmServer(ctx context.Context, server, enrolledAt string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) SELECT ?, enrolled_at FROM servers WHERE name = ? AND enrolled_at = ?
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, confirmedKey(server), server, enrolledAt)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrEnrollmentChanged
		}
		return nil
	})
}
