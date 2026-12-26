package deploy

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// accessGateMessage is why a change is refused while a database is open from outside.
const accessGateMessage = "database access from outside is open for this database: only a signed-in administrator with fresh two-factor confirmation may change what runs with its password; API tokens cannot (close the access first)"

// accessClosingNote is added where the access is removed already and only the
// confirmation is missing.
const accessClosingNote = ". The access was removed, but the server has not confirmed yet that the port is closed; it is tried again by itself, and a restart of ServerDock closes it"

// closingPrefix marks in meta a database whose access was removed while the server may
// still hold its port open.
const closingPrefix = "database_port_open:"

func closingKey(service int64) string { return closingPrefix + strconv.FormatInt(service, 10) }

// ForgetClosingMarks removes every mark at the start of ServerDock: a new process holds
// no port, so none is still closing.
func ForgetClosingMarks(ctx context.Context, db *store.Store) error {
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key LIKE ?`, closingPrefix+"%")
		return err
	})
}

// The mark's value is the public port that was removed, so that it can still be listed.
func markClosing(ctx context.Context, tx *sql.Tx, service int64, port int) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		closingKey(service), strconv.Itoa(port))
	return err
}

// accessGate refuses, while the database of the service is open from outside, a change
// that runs something with its password, unless a person with a fresh code asks (plan
// 0043, "While access is open").
func accessGate(ctx context.Context, q queryer, c actions.Call, service int64, now time.Time) error {
	var row, closing bool
	// The row, or a port that was removed and is not yet confirmed closed.
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ? AND mode <> 'plain'),
		EXISTS (SELECT 1 FROM meta WHERE key = ?)`, service, closingKey(service)).Scan(&row, &closing); err != nil || !row && !closing {
		return err
	}
	reason := accessGateMessage
	if !row {
		reason += accessClosingNote
	}
	if c.Actor.Kind() != actions.KindUser || !c.Actor.Admin() {
		return &actions.DeniedError{Reason: reason}
	}
	if !c.Actor.MFAFreshUntil().After(now) {
		return &actions.DeniedError{Reason: "fresh two-factor confirmation required: " + reason, Code: "mfa_required"}
	}
	return nil
}
