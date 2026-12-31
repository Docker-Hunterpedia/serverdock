package statebackup

// What a restore must not take for its own to remove (plan 0054 D6). The restored database
// does not know the apps that were added or deployed since the backup, and their containers are
// still there. The counters that a restore raises are the line: what has an id up to it was made
// before the restore.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// OutsideKey is the meta row that holds the marks of the last restore. It stays.
const OutsideKey = "restore_outside"

// Marks are the raised counters of the last restore: the highest ids that something made
// before it can have. Zero when there was none.
type Marks struct {
	Deploy  int64 `json:"deploy"`
	Service int64 `json:"service"`
	Project int64 `json:"project"`
}

// ReadMarks reads the marks of the last restore.
func ReadMarks(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (Marks, error) {
	var m Marks
	var raw string
	switch err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, OutsideKey).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		return m, nil
	case err != nil:
		return m, err
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return Marks{}, err
	}
	return m, nil
}

func markOutside(ctx context.Context, tx *sql.Tx, raised map[string]int64) error {
	if ok, err := hasTable(ctx, tx, "meta"); err != nil || !ok {
		return err
	}
	b, err := json.Marshal(Marks{Deploy: raised["deploys"], Service: raised["services"], Project: raised["projects"]})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, OutsideKey, string(b))
	return err
}

// liveCounters are the id counters of the database that is being replaced, nil when it cannot
// be read (a restore is also for a database that is lost). The restored counters are raised past
// them, so that nothing made before the restore is above a mark, whatever the clock says.
func liveCounters(ctx context.Context, data string) (map[string]int64, error) {
	ro, err := store.OpenReadOnly(data, store.ReadOnlyOptions{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = ro.Close() }()
	rows, err := ro.DB.QueryContext(ctx, `SELECT name, seq FROM sqlite_sequence`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var seq int64
		if err := rows.Scan(&name, &seq); err != nil {
			return nil, err
		}
		out[name] = seq
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
