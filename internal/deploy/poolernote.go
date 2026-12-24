package deploy

import (
	"context"
	"database/sql"
	"errors"
)

// PoolerNotes is what to add before a database gets another volume, or its password is set
// again: the server then stores a new SCRAM secret, and its connection pooler keeps the old
// one. It is empty for a database without a pooler.
func PoolerNotes(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, database int64) ([]string, error) {
	var pooler string
	err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM db_poolers d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE d.database_id = ?`, database).Scan(&pooler)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []string{"Apps that use the connection pooler (" + pooler + ") cannot reach the database afterwards until you choose Update pooler."}, nil
}
