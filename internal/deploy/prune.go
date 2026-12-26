package deploy

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// KeepDeploys is how many deploy rows a service keeps (about 2 KB each).
const KeepDeploys = 200

// PruneDeploys deletes a service's finished deploy rows beyond its newest
// KeepDeploys, never the active deploy, never a queued or running one, and never one of the
// newest KeepDeploys that were live: rollback and the rule that a CI job cannot bring an
// old image back rest on them, whatever was queued since. The
// runner calls it when a deploy finishes (lazy: no timer). Stages go with their
// deploy (ON DELETE CASCADE). It returns how many rows it deleted.
func PruneDeploys(ctx context.Context, st *store.Store, serviceID int64) (int64, error) {
	var n int64
	err := st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM deploys WHERE service_id = ?
			AND status IN ('succeeded', 'failed', 'cancelled', 'superseded')
			AND id NOT IN (SELECT id FROM deploys WHERE service_id = ? ORDER BY number DESC LIMIT ?)
			AND id NOT IN (SELECT id FROM deploys WHERE service_id = ? AND committed_at IS NOT NULL ORDER BY number DESC LIMIT ?)
			AND id NOT IN (SELECT active_deploy_id FROM services WHERE id = ? AND active_deploy_id IS NOT NULL)
			AND id NOT IN (`+keptDeploys+`)`,
			serviceID, serviceID, KeepDeploys, serviceID, KeepDeploys, serviceID)
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil {
			return err
		}
		// A service that is only promoted to never builds: its files go here.
		return pruneConfigFiles(ctx, tx, serviceID)
	})
	return n, err
}
