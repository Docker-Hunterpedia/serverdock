package statebackup

// An archive can hold a server that has since been revoked, removed or enrolled again, and
// would accept its old certificate (plan 0047 F2). The database that is being replaced says
// which certificates are current.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// ServersUncheckedKey is the meta row of a database that a restore put in place without
// being able to check its server certificates. A second restore must not take that database
// for the one that knows them. The first start of the server removes the row.
const ServersUncheckedKey = "restore_servers_unchecked"

// RevokedServer is a server of the archive that the restore names: it revoked it, or could
// not check it.
type RevokedServer struct {
	Name     string `json:"name"`
	Enrolled string `json:"enrolled_at,omitempty"`
	Address  string `json:"enrolled_from,omitempty"`
}

// currentCerts is the certificate serial of each enrolled server in the database of data,
// by name in lower case. ok is false when that database cannot tell: there is none, it is
// another installation's (another authority or install id than the archive's, in src), or it
// is itself an unchecked restore. err is that it should be able to and could not be read
// (which a stop by force can cause); ok is then false too.
func currentCerts(ctx context.Context, data, src string) (serials map[string]string, ok bool, err error) {
	ca := filepath.Join("pki", "ca.crt")
	mine, err1 := os.ReadFile(filepath.Join(data, ca))
	theirs, err2 := os.ReadFile(filepath.Join(src, ca))
	if errors.Is(err1, os.ErrNotExist) || errors.Is(err2, os.ErrNotExist) {
		return nil, false, nil
	}
	if err := errors.Join(err1, err2); err != nil {
		return nil, false, err
	}
	if !bytes.Equal(mine, theirs) {
		return nil, false, nil
	}
	if there, err := exists(filepath.Join(data, ItemDB)); err != nil || !there {
		return nil, false, err
	}
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = ro.Close() }()
	arch, err := store.OpenReadOnly(src, store.ReadOnlyOptions{Immutable: true})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = arch.Close() }()
	meta := func(db *sql.DB, key string) (v string, err error) {
		err = db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	id, err1 := meta(ro.DB, "install_id")
	archID, err2 := meta(arch.DB, "install_id")
	mark, err3 := meta(ro.DB, ServersUncheckedKey)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, false, err
	}
	if id != archID || mark != "" {
		return nil, false, nil
	}
	rows, err := ro.DB.QueryContext(ctx, `SELECT lower(name), cert_serial FROM servers WHERE state = 'enrolled'`)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	serials = map[string]string{}
	for rows.Next() {
		var name, serial string
		if err := rows.Scan(&name, &serial); err != nil {
			return nil, false, err
		}
		serials[name] = serial
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return serials, true, nil
}

// checkServers revokes, in the copy, each enrolled server whose certificate is not the
// current one, and returns them. A renewal that the archive saw being issued counts: it
// accepts that one too. When that cannot be checked, it revokes nothing, returns every
// enrolled server and marks the copy.
func checkServers(ctx context.Context, tx *sql.Tx, current map[string]string, checked bool, now time.Time) ([]RevokedServer, error) {
	if ok, err := hasTable(ctx, tx, "servers"); err != nil || !ok {
		return nil, err
	}
	// The row of an earlier restore is not this one's.
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, ServersUncheckedKey); err != nil {
		return nil, err
	}
	if !checked {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, '1')`, ServersUncheckedKey); err != nil {
			return nil, err
		}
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
		if c := current[strings.ToLower(s.Name)]; !checked || c == "" || c != serial && c != nextSerial {
			stale = append(stale, s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	if !checked {
		return stale, nil
	}
	for _, s := range stale {
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, updated_at = ?`+clearNext+` WHERE name = ?`,
			now.UTC().Format("2006-01-02T15:04:05.000Z"), s.Name); err != nil {
			return nil, err
		}
	}
	return stale, nil
}
