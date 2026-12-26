package domainstore

import (
	"context"
	"database/sql"
	"time"
)

// The rows of dns_records (plan 0041, section B): every record ServerDock made or is about to
// make. Database work only; the control plane talks to Cloudflare.

// The kinds and states of a record row.
const (
	RecordAddress   = "address"
	RecordTunnel    = "tunnel"
	RecordChallenge = "challenge"

	RecordCreating       = "creating"
	RecordOK             = "ok"
	RecordMissing        = "missing"
	RecordChangedOutside = "changed_outside"
	RecordDeletePending  = "delete_pending"
)

// DNSRecord is one row of dns_records.
type DNSRecord struct {
	ID       int64
	ZoneID   int64
	DomainID int64 // 0: no domain (any more)
	Kind     string
	Server   string // "": this server
	CFID     string // "": Cloudflare has not returned it
	Type     string
	Name     string
	Content  string // what ServerDock last wrote, or is about to write
	Proxied  bool
	State    string
	Detail   string
	Updated  string
	Created  string // when the row was first written: a swapped record has a new row
}

const recordCols = `SELECT id, zone_id, coalesce(domain_id, 0), kind, coalesce(server_name, ''), coalesce(cf_record_id, ''), type, name, content, proxied, state, detail, updated_at, created_at FROM dns_records`

// DNSRecords lists the record rows; where is a trusted SQL condition ("" all). The challenge
// records of DNS-01 are never among them: track 41-C owns those.
func DNSRecords(ctx context.Context, q querier, where string, args ...any) ([]DNSRecord, error) {
	cond := " WHERE kind <> 'challenge'"
	if where != "" {
		cond += " AND (" + where + ")"
	}
	rows, err := q.QueryContext(ctx, recordCols+cond+` ORDER BY name, type, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DNSRecord
	for rows.Next() {
		var r DNSRecord
		if err := rows.Scan(&r.ID, &r.ZoneID, &r.DomainID, &r.Kind, &r.Server, &r.CFID, &r.Type, &r.Name, &r.Content, &r.Proxied, &r.State, &r.Detail, &r.Updated, &r.Created); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullID(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// SaveDNSRecordTx inserts r (ID 0, which it sets) or writes every column of it.
func SaveDNSRecordTx(ctx context.Context, tx *sql.Tx, r *DNSRecord, now time.Time) error {
	ts := fmtT(now)
	r.Updated = ts
	if r.ID == 0 {
		r.Created = ts
		return tx.QueryRowContext(ctx, `INSERT INTO dns_records(zone_id, domain_id, kind, server_name, cf_record_id, type, name, content, proxied, state, detail, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			r.ZoneID, nullID(r.DomainID), r.Kind, nullStr(r.Server), nullStr(r.CFID), r.Type, r.Name, r.Content, r.Proxied, r.State, r.Detail, ts, ts).Scan(&r.ID)
	}
	_, err := tx.ExecContext(ctx, `UPDATE dns_records SET domain_id = ?, server_name = ?, cf_record_id = ?, content = ?, proxied = ?, state = ?, detail = ?, updated_at = ? WHERE id = ?`,
		nullID(r.DomainID), nullStr(r.Server), nullStr(r.CFID), r.Content, r.Proxied, r.State, r.Detail, ts, r.ID)
	return err
}

// DeleteDNSRecordTx forgets a record row.
func DeleteDNSRecordTx(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM dns_records WHERE id = ?`, id)
	return err
}

// StaleDetail marks a record taken back with an address that is not the server's any more.
const StaleDetail = "This record holds an address that is no longer entered for the server: press Fix it"

// RetakeDNSRecordsTx takes the rows of name that wait to be deleted back for a domain that has
// the name again on the same server, so nothing deletes a record the site needs. A row of
// another server stays and is deleted: its address may be a stranger's by now.
func RetakeDNSRecordsTx(ctx context.Context, tx *sql.Tx, name string, domainID int64, server string, now time.Time) error {
	// A record that holds an address no longer entered for the server is not said to be ok.
	const stale = `(kind = 'address' AND content IS NOT (SELECT CASE dns_records.type WHEN 'A' THEN a.ipv4 ELSE a.ipv6 END
		FROM server_addresses a WHERE ifnull(a.server_name, '') = ifnull(dns_records.server_name, '') COLLATE NOCASE))`
	_, err := tx.ExecContext(ctx, `UPDATE dns_records SET
		state = CASE WHEN cf_record_id IS NULL OR content LIKE '% %' OR `+stale+` THEN 'creating' ELSE 'ok' END,
		detail = CASE WHEN cf_record_id IS NOT NULL AND `+stale+` THEN ? ELSE '' END,
		domain_id = ?, updated_at = ? WHERE name = ? AND ifnull(server_name, '') = ? COLLATE NOCASE AND state = 'delete_pending' AND kind <> 'challenge'`,
		StaleDetail, domainID, fmtT(now), name, server)
	return err
}

// LiveDomain is the domain that uses name, if there is one whose server is not revoked: the
// records of such a name are not deleted.
func LiveDomain(ctx context.Context, q querier, name string) (id int64, server string, ok bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT d.id, coalesce(p.server_name, '') FROM domains d
		LEFT JOIN services s ON s.id = d.service_id LEFT JOIN projects p ON p.id = s.project_id LEFT JOIN servers v ON v.name = p.server_name
		WHERE d.name = ? AND coalesce(v.state, '') <> 'revoked'`, name)
	if err != nil {
		return 0, "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		ok = true
		err = rows.Scan(&id, &server)
	}
	if err == nil {
		err = rows.Err()
	}
	return id, server, ok, err
}

// DomainWay is how a stored name is reached and certified (plan 0041's columns of domains).
type DomainWay struct {
	Proxied   bool
	Via       string
	ViaTo     string // where a moving name is going: "direct" or "tunnel"
	Challenge string
}

// Way reads it; ok is false for a name that is not stored.
func Way(ctx context.Context, q querier, name string) (w DomainWay, ok bool, err error) {
	rows, err := q.QueryContext(ctx, `SELECT proxied, via, coalesce(via_to, ''), challenge FROM domains WHERE name = ?`, name)
	if err != nil {
		return w, false, err
	}
	defer rows.Close()
	if rows.Next() {
		ok = true
		err = rows.Scan(&w.Proxied, &w.Via, &w.ViaTo, &w.Challenge)
	}
	if err == nil {
		err = rows.Err()
	}
	return w, ok, err
}

// Ways are the names that do not come in directly.
func Ways(ctx context.Context, q querier) (map[string]DomainWay, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, via, coalesce(via_to, '') FROM domains WHERE via <> 'direct'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DomainWay{}
	for rows.Next() {
		var name string
		var w DomainWay
		if err := rows.Scan(&name, &w.Via, &w.ViaTo); err != nil {
			return nil, err
		}
		out[name] = w
	}
	return out, rows.Err()
}

// ProxiedNames are the names marked as behind Cloudflare's proxy.
func ProxiedNames(ctx context.Context, q querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM domains WHERE proxied = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
