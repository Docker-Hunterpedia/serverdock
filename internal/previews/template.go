package previews

import (
	"context"
	"database/sql"
)

// FromTemplate reports whether the project was made from a template. Such a project has no
// previews: a preview starts with an empty database, so its first visitor could claim its
// first account. Asked when the settings are saved (45-A) and again by settle in the
// transaction that makes a preview's project (45-B).
func FromTemplate(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, project string) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ? AND c.source = 'template')`, project).Scan(&yes)
	return yes, err
}
