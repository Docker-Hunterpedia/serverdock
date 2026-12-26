package jobs

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The system actor's delete of the new app that a failed move left behind (plan 0046).
// Nobody is asked for a second code: the person confirmed the move, and a move takes longer
// than the five minutes a code lasts. What may be deleted this way is narrow, and asked in the
// transaction that queues the job and again when it runs.

// CheckMoveCleanup refuses (actions.ErrDenied) unless service is the new app of the move, the
// move failed, and not because a restore ended it: then the new app may hold the only current
// data. And unless its server still is the machine it was made on: asking another one would
// say "already gone" of data that stays.
func CheckMoveCleanup(ctx context.Context, q RowQuerier, service, move int64) error {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE id = ? AND mode IN ('move', 'copy') AND to_service_id = ?
		AND state = 'failed' AND reason_code IS NOT 'restored'
		AND NOT EXISTS (SELECT 1 FROM servers s WHERE s.name = app_moves.to_server AND s.instance_id <> app_moves.to_instance))`, move, service).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return &actions.DeniedError{Reason: "move cleanup: this is not the new app of a move that failed"}
	}
	return nil
}

// EnqueueMoveCleanup is EnqueueDelete as the system, for the new app of the failed move.
func (s *Scheduler) EnqueueMoveCleanup(ctx context.Context, n NewDelete, move int64) (Deleted, error) {
	n.Actor, n.DeleteVolumes, n.cleanup, n.preview = previewActor, true, move, nil
	n.InTx = nil
	return s.EnqueueDelete(ctx, n)
}
