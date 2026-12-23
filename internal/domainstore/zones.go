package domainstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The Cloudflare zones and the address of a server (plan 0041, section A). Database work only.
// A zone's token is here as its ciphertext; only the control plane opens it.

// The states of a zone.
const (
	ZoneOK          = "ok"
	ZoneRefused     = "refused"
	ZoneUnreachable = "unreachable"
)

// Zone is one row of dns_zones.
type Zone struct {
	ID              int64
	Name            string
	CFZoneID        string
	AccountID       string
	Token           []byte // ciphertext; nil: removed by `admin reset`
	TokenHint       string
	TokenExpiresAt  string // "": not known, or no end date
	CanReadSettings bool
	State           string
	StateDetail     string
	SSLMode         string // "": not read
	CheckedAt       string
}

// ZoneTokenAAD is the AAD a zone's token is sealed under.
func ZoneTokenAAD(id int64) string { return fmt.Sprintf("dns_zones/%d/token", id) }

const zoneCols = `SELECT id, name, cf_zone_id, cf_account_id, token, token_hint, coalesce(token_expires_at, ''), can_read_settings, state, state_detail, coalesce(ssl_mode, ''), coalesce(checked_at, '') FROM dns_zones`

// Zones lists the zones by name; where is a trusted SQL condition ("" none).
func Zones(ctx context.Context, q querier, where string, args ...any) ([]Zone, error) {
	if where != "" {
		where = " WHERE " + where
	}
	rows, err := q.QueryContext(ctx, zoneCols+where+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Zone
	for rows.Next() {
		var z Zone
		if err := rows.Scan(&z.ID, &z.Name, &z.CFZoneID, &z.AccountID, &z.Token, &z.TokenHint, &z.TokenExpiresAt, &z.CanReadSettings, &z.State, &z.StateDetail, &z.SSLMode, &z.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, z)
	}
	return out, rows.Err()
}

// ZoneHasToken reports whether the zone is still there with that token (its ciphertext).
func ZoneHasToken(ctx context.Context, q querier, id int64, token []byte) (bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT 1 FROM dns_zones WHERE id = ? AND token = ?`, id, token)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

// ZoneHolding is the zone a domain name (a wildcard too) belongs to: the longest stored zone
// that is the name or a suffix of it.
func ZoneHolding(ctx context.Context, q querier, name string) (Zone, bool, error) {
	all, err := Zones(ctx, q, "")
	if err != nil {
		return Zone{}, false, err
	}
	var best Zone
	for _, z := range all {
		if (name == z.Name || strings.HasSuffix(name, "."+z.Name)) && len(z.Name) > len(best.Name) {
			best = z
		}
	}
	return best, best.ID != 0, nil
}

// SaveZoneTx stores a verified zone, new or with a replaced token, and returns its id. seal
// is called with the row's AAD.
func SaveZoneTx(ctx context.Context, tx *sql.Tx, z Zone, seal func(aad string) ([]byte, error), now time.Time) (int64, error) {
	ts := fmtT(now)
	var expires, mode any
	if z.TokenExpiresAt != "" {
		expires = z.TokenExpiresAt
	}
	if z.SSLMode != "" {
		mode = z.SSLMode
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM dns_zones WHERE name = ?`, z.Name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// The AAD needs the id, so the row is 'refused' without a token until the next statement.
		err = tx.QueryRowContext(ctx, `INSERT INTO dns_zones(name, cf_zone_id, cf_account_id, state, created_at, updated_at) VALUES (?, ?, ?, 'refused', ?, ?) RETURNING id`,
			z.Name, z.CFZoneID, z.AccountID, ts, ts).Scan(&id)
	}
	if err != nil {
		return 0, err
	}
	ct, err := seal(ZoneTokenAAD(id))
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE dns_zones SET cf_zone_id = ?, cf_account_id = ?, token = ?, token_hint = ?, token_expires_at = ?, can_read_settings = ?,
		state = 'ok', state_detail = '', ssl_mode = ?, checked_at = ?, updated_at = ? WHERE id = ?`,
		z.CFZoneID, z.AccountID, ct, z.TokenHint, expires, z.CanReadSettings, mode, ts, ts, id)
	return id, err
}

// SetZoneStateTx records how the last call with a token (its ciphertext) went, and says whether
// the state changed. It changes nothing once the zone has another token or is gone.
func SetZoneStateTx(ctx context.Context, tx *sql.Tx, id int64, token []byte, state, detail string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE dns_zones SET state = ?, state_detail = ?, updated_at = ? WHERE id = ? AND (state <> ? OR state_detail <> ?) AND token = ?`,
		state, detail, fmtT(now), id, state, detail, token)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetZoneSSLTx records the encryption mode as just read ("": it could not be read).
func SetZoneSSLTx(ctx context.Context, tx *sql.Tx, id int64, mode string, now time.Time) error {
	var m any
	if mode != "" {
		m = mode
	}
	_, err := tx.ExecContext(ctx, `UPDATE dns_zones SET ssl_mode = ?, can_read_settings = ?, checked_at = ?, updated_at = ? WHERE id = ?`,
		m, mode != "", fmtT(now), fmtT(now), id)
	return err
}

// ZoneRecord is a record of dns_records in short.
type ZoneRecord struct {
	Zone, Name, Type, Content, State string
	Server                           string // "": this server
}

// ZoneRecords lists ServerDock's records; where is a trusted SQL condition ("" all).
func ZoneRecords(ctx context.Context, q querier, where string, args ...any) ([]ZoneRecord, error) {
	if where != "" {
		where = " WHERE " + where
	}
	rows, err := q.QueryContext(ctx, `SELECT z.name, r.name, r.type, r.content, r.state, coalesce(r.server_name, '') FROM dns_records r JOIN dns_zones z ON z.id = r.zone_id`+where+` ORDER BY r.name, r.type, r.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ZoneRecord
	for rows.Next() {
		var r ZoneRecord
		if err := rows.Scan(&r.Zone, &r.Name, &r.Type, &r.Content, &r.State, &r.Server); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PausedDNSName is a DNS-01 name of a zone that is paused and may be resumed, with its server
// ("": this one).
type PausedDNSName struct{ Name, Server string }

// PausedDNSNames lists them: never a name Let's Encrypt itself paused.
func PausedDNSNames(ctx context.Context, q querier, zone int64) ([]PausedDNSName, error) {
	rows, err := q.QueryContext(ctx, `SELECT d.name, coalesce(p.server_name, '') FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		WHERE d.zone_id = ? AND d.challenge = 'dns' AND d.cert_source = 'acme' AND d.acme_paused = 1 AND d.acme_le_paused = 0 ORDER BY p.server_name, d.name`, zone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PausedDNSName
	for rows.Next() {
		var n PausedDNSName
		if err := rows.Scan(&n.Name, &n.Server); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ResumeNames ends the pause of those names, their "Setting up" clock restarted. The restart
// log is not touched.
func (s *Store) ResumeNames(ctx context.Context, names []string) error {
	now := fmtT(s.Now())
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, n := range names {
			if _, err := tx.ExecContext(ctx, `UPDATE domains SET acme_paused = 0, paused_until = NULL, acme_started_at = ?
				WHERE name = ? AND cert_source = 'acme' AND acme_le_paused = 0`, now, n); err != nil {
				return err
			}
		}
		return nil
	})
}

// ServerAddress reads the entered public address of a server ("" name: this server).
func ServerAddress(ctx context.Context, q querier, server string) (ipv4, ipv6 string, err error) {
	rows, err := q.QueryContext(ctx, `SELECT coalesce(ipv4, ''), coalesce(ipv6, '') FROM server_addresses WHERE ifnull(server_name, '') = ? COLLATE NOCASE`, server)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	if rows.Next() {
		err = rows.Scan(&ipv4, &ipv6)
	}
	if err == nil {
		err = rows.Err()
	}
	return ipv4, ipv6, err
}

// SetServerAddressTx stores a server's address; both empty removes it. The caller has checked
// the addresses.
func SetServerAddressTx(ctx context.Context, tx *sql.Tx, server, ipv4, ipv6 string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM server_addresses WHERE ifnull(server_name, '') = ? COLLATE NOCASE`, server); err != nil {
		return err
	}
	if ipv4 == "" && ipv6 == "" {
		return nil
	}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO server_addresses(server_name, ipv4, ipv6, updated_at) VALUES (?, ?, ?, ?)`, null(server), null(ipv4), null(ipv6), fmtT(now))
	return err
}

// HoldKey is the meta row of the hold after a restore (plan 0041): while it is there,
// ServerDock changes nothing at Cloudflare. Its value is when the restore was.
const HoldKey = "cloudflare_hold"

// Hold reports the hold, with when the restore was.
func Hold(ctx context.Context, q querier) (since string, held bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT value FROM meta WHERE key = ?`, HoldKey)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		held = true
		err = rows.Scan(&since)
	}
	if err == nil {
		err = rows.Err()
	}
	return since, held, err
}

// SetHoldTx sets the hold.
func SetHoldTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, HoldKey, fmtT(now))
	return err
}

// EndHoldTx ends it.
func EndHoldTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, HoldKey)
	return err
}
