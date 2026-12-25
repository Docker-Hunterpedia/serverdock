package deploy

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A template's app whose first account is nobody's yet stays behind a site login (plan 0044,
// E). The guard of the actions refuses early; this is asked again inside the transaction
// that would open the app, so that two requests at once cannot pass it between them.
func keptShut(ctx context.Context, tx queryer, service int64) error {
	var open bool
	err := queryEach(ctx, tx, `SELECT c.account = 'unclaimed' AND NOT EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = s.id)
		FROM services s JOIN compose_stacks c ON c.project_id = s.project_id WHERE s.id = ? AND c.account IS NOT NULL`, []any{service}, func(rows *sql.Rows) error {
		return rows.Scan(&open)
	})
	if err == nil && open {
		return actions.Conflict("the first account of this template is not claimed yet: the app keeps a site login until you claim it")
	}
	return err
}
