package domainstore

import (
	"context"
	"database/sql"
	"time"
)

// The TXT records of DNS checks (plan 0041): rows of dns_records of the kind "challenge". A row
// is written before the call that makes its record and removed once the record is gone, so a
// record left by a crash is found again.

// Challenge is one such row.
type Challenge struct {
	ID            int64
	ZoneID        int64
	Name, Content string
	CFID          string // "": Cloudflare never confirmed it
}

// DNSNameZone is the zone of the DNS-01 domain of server ("": this one) whose check is at base:
// the name itself or the wildcard under it.
func DNSNameZone(ctx context.Context, q querier, server, base string) (zone int64, ok bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT dm.zone_id FROM domains dm JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id
		WHERE dm.kind = 'app' AND dm.challenge = 'dns' AND dm.zone_id IS NOT NULL AND dm.name IN (?1, '*.' || ?1) AND (ifnull(p.server_name, '') = ?2 COLLATE NOCASE
		-- or arriving there with an open move (plan 0046)
		OR EXISTS (SELECT 1 FROM app_moves m WHERE m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning')
			AND dm.service_id = CASE m.state WHEN 'returning' THEN m.to_service_id ELSE m.from_service_id END
			AND ifnull(CASE m.state WHEN 'returning' THEN m.from_server ELSE m.to_server END, '') = ?2 COLLATE NOCASE))
		ORDER BY dm.id LIMIT 1`, base, server)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&zone); err != nil {
			return 0, false, err
		}
		ok = true
	}
	return zone, ok, rows.Err()
}

// AddChallengeTx writes the row of a record that is about to be made. The same zone, name and
// value again is the same row, made new: it is in use again, so no sweep takes it.
func AddChallengeTx(ctx context.Context, tx *sql.Tx, server string, zone int64, name, content string, now time.Time) error {
	at := now.UTC().Format(TimeLayout)
	_, err := tx.ExecContext(ctx, `INSERT INTO dns_records(zone_id, kind, server_name, type, name, content, state, created_at, updated_at)
		VALUES (?, 'challenge', nullif(?, ''), 'TXT', ?, ?, 'creating', ?, ?) ON CONFLICT DO UPDATE SET created_at = excluded.created_at, updated_at = excluded.updated_at`, zone, server, name, content, at, at)
	return err
}

// ConfirmChallengeTx records the id Cloudflare returned for a row.
func ConfirmChallengeTx(ctx context.Context, tx *sql.Tx, zone int64, name, content, cfID string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE dns_records SET cf_record_id = ?, state = 'ok', updated_at = ? WHERE zone_id = ? AND kind = 'challenge' AND name = ? AND content = ?`,
		cfID, now.UTC().Format(TimeLayout), zone, name, content)
	return err
}

// Challenges lists up to 100 rows of checks, oldest first; where is a trusted SQL condition.
func Challenges(ctx context.Context, q querier, where string, args ...any) ([]Challenge, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, zone_id, name, content, coalesce(cf_record_id, '') FROM dns_records WHERE kind = 'challenge' AND (`+where+`) ORDER BY id LIMIT 100`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Challenge
	for rows.Next() {
		var c Challenge
		if err := rows.Scan(&c.ID, &c.ZoneID, &c.Name, &c.Content, &c.CFID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// NameOn is one app domain and the server its app is on ("" for this server).
type NameOn struct {
	Name, Server string
	DNS          bool // its certificate is proved by DNS-01
}

// NamesByServer lists every app domain with its server, by name.
func NamesByServer(ctx context.Context, q querier) ([]NameOn, error) {
	rows, err := q.QueryContext(ctx, `SELECT dm.name, ifnull(p.server_name, ''), dm.challenge = 'dns' FROM domains dm
		JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id WHERE dm.kind = 'app' ORDER BY dm.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NameOn
	for rows.Next() {
		var n NameOn
		if err := rows.Scan(&n.Name, &n.Server, &n.DNS); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// TrustByServer is NamesByServer for the questions of who may prove a name: one proved over DNS
// that an open move takes to another server is listed for that server too.
func TrustByServer(ctx context.Context, q querier) ([]NameOn, error) {
	rows, err := q.QueryContext(ctx, `SELECT dm.name, ifnull(p.server_name, ''), dm.challenge = 'dns' FROM domains dm
		JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id WHERE dm.kind = 'app'
		UNION SELECT dm.name, ifnull(CASE m.state WHEN 'returning' THEN m.from_server ELSE m.to_server END, ''), 1 FROM app_moves m
			JOIN domains dm ON dm.service_id = CASE m.state WHEN 'returning' THEN m.to_service_id ELSE m.from_service_id END
			WHERE m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning') AND dm.kind = 'app' AND dm.challenge = 'dns' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NameOn
	for rows.Next() {
		var n NameOn
		if err := rows.Scan(&n.Name, &n.Server, &n.DNS); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
