package previews

import (
	"context"
	"database/sql"
)

// Removing a preview. The button, the daily age check and a missing base project only mark
// the row; Settle queues the deletes (plan 0045, "Removing").

// remove marks the preview for removal by the button. It starts again only by a reopen or
// Rebuild. Pressed again, it retries a delete that failed.
func (d Deps) remove(ctx context.Context, in NumberIn) (PreviewOut, error) {
	return d.change(ctx, in, func(tx *sql.Tx, r row) error {
		if r.state == "closed" {
			return nil
		}
		return endRow(ctx, tx, r, reasonRemoved, d.stamp())
	})
}

// endRow sets an open row on its way out for reason. A row that holds nothing is closed at
// once. One closed at the provider keeps that: only a reopen brings it back. updated_at
// always moves, since a delete that failed before it is tried again. event_at is the
// provider's and is not touched.
func endRow(ctx context.Context, tx *sql.Tx, r row, reason, now string) error {
	if r.state == "removing" && (r.reason == reasonClosed || r.reason == reasonBaseGone) {
		reason = r.reason
	}
	if (r.state == "waiting" || r.state == "limit") && !r.hasProject && r.approved == "" && !r.hasRead {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'closed', reason_code = ?1, reason = NULL, closed_at = ?2, updated_at = ?2 WHERE id = ?3`, reason, now, r.id)
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'removing', reason_code = ?, reason = NULL, updated_at = ? WHERE id = ?`, reason, now, r.id)
	return err
}
