package statebackup

import (
	"context"
	"database/sql"
	"time"
)

// holdRestoredPorts is what a restore of the state does to the public ports of the copy
// (plan 0043, D), before it is put in place: the records are from another time, so no port
// may open by itself. Database access is deleted and the other forwards are held until a
// signed-in admin confirms them (ports.confirm).
func holdRestoredPorts(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if ok, err := hasTable(ctx, tx, "port_forwards"); err != nil || !ok {
		return err // an archive from before public ports
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE mode <> 'plain'`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE port_forwards SET held = 1, updated_at = ?`, now.Unix())
	return err
}
