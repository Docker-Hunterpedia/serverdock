package statebackup

import (
	"context"
	"database/sql"
)

// holdRestoredPorts is what a restore of the state does to the public ports of the copy
// (plan 0043, D): database access is deleted and the others are held until an admin
// confirms them. Track 43-D builds it; until then nothing can save a forward.
func holdRestoredPorts(_ context.Context, _ *sql.Tx) error { return nil }
