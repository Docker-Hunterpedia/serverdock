package deploy

import (
	"context"
	"database/sql"
	"errors"
)

// BuildRecorded builds the recorded commit of the service app again, for the server of the
// service newApp and under its name (plan 0045, used by plan 0046). next is what the
// transaction that ends a good build queues. Track 45-C fills it in.
func (e *BuildEngine) BuildRecorded(ctx context.Context, app int64, commit string, newApp int64, next func(context.Context, *sql.Tx) error) error {
	return errors.New("building for another server is not built yet")
}
