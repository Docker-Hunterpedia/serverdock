package statebackup

// An archive can hold a server that has since been revoked, removed or enrolled again, and
// would accept its old certificate (plan 0047 F2). The database that is being replaced says
// which certificates are current.

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// RevokedServer is a server the restore revoked: the archive had it enrolled with a
// certificate that is not current in the replaced database.
type RevokedServer struct {
	Name     string `json:"name"`
	Enrolled string `json:"enrolled_at,omitempty"`
	Address  string `json:"enrolled_from,omitempty"`
}

// currentCerts is the certificate serial of each enrolled server in the database of data,
// by name in lower case. ok is false when that database cannot tell: there is none, it is
// another installation's (another authority than the archive's, in src), or it cannot be
// read (a stop by force leaves a log that only a start of the server merges).
func currentCerts(ctx context.Context, data, src string) (serials map[string]string, ok bool) {
	ca := filepath.Join("pki", "ca.crt")
	mine, err1 := os.ReadFile(filepath.Join(data, ca))
	theirs, err2 := os.ReadFile(filepath.Join(src, ca))
	if err1 != nil || err2 != nil || !bytes.Equal(mine, theirs) {
		return nil, false
	}
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		return nil, false
	}
	defer func() { _ = ro.Close() }()
	rows, err := ro.DB.QueryContext(ctx, `SELECT lower(name), cert_serial FROM servers WHERE state = 'enrolled'`)
	if err != nil {
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	serials = map[string]string{}
	for rows.Next() {
		var name, serial string
		if rows.Scan(&name, &serial) != nil {
			return nil, false
		}
		serials[name] = serial
	}
	return serials, rows.Err() == nil
}

// revokeStale revokes, in the copy, each enrolled server whose certificate is not the
// current one. A renewal that the archive saw being issued counts: it accepts that one too.
func revokeStale(ctx context.Context, tx *sql.Tx, current map[string]string, now time.Time) ([]RevokedServer, error) {
	if ok, err := hasTable(ctx, tx, "servers"); err != nil || !ok {
		return nil, err
	}
	var renewals bool // the columns of a renewal came with a later schema
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pragma_table_info('servers') WHERE name = 'next_serial')`).Scan(&renewals); err != nil {
		return nil, err
	}
	next, clearNext := `''`, ""
	if renewals {
		next = `CASE WHEN next_base_serial = cert_serial THEN next_serial ELSE '' END`
		clearNext = `, next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL`
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, cert_serial, COALESCE(`+next+`, ''), COALESCE(enrolled_at, ''), COALESCE(enrolled_from, '')
		FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var stale []RevokedServer
	for rows.Next() {
		var s RevokedServer
		var serial, nextSerial string
		if err := rows.Scan(&s.Name, &serial, &nextSerial, &s.Enrolled, &s.Address); err != nil {
			return nil, err
		}
		if c := current[strings.ToLower(s.Name)]; c == "" || c != serial && c != nextSerial {
			stale = append(stale, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	for _, s := range stale {
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, updated_at = ?`+clearNext+` WHERE name = ?`,
			now.UTC().Format("2006-01-02T15:04:05.000Z"), s.Name); err != nil {
			return nil, err
		}
	}
	return stale, nil
}
