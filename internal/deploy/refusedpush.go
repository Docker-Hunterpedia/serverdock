package deploy

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// RefusedPushOut is a push that started nothing and was not deployed since.
type RefusedPushOut struct {
	At     string `json:"at" doc:"when the newest such push arrived"`
	Commit string `json:"commit,omitempty" doc:"the commit it named; left out when it named none"`
	Reason string `json:"reason,omitempty" doc:"held: a restore of the server held the app; moved: a move of the app refused it; stopped: the service was stopped; locked: its deploys were locked"`
}

// RefusedLocked is the reason of a push that a deploy lock refused.
const RefusedLocked = "locked"

// NoteRefusedPush records on the app named "<project>/<service>" that a push to it started
// nothing, when a restore holds the app, it is stopped or locked, or a move is why (plans 0046,
// 0052, 0074): the git host and the CI job get the answer, and whoever looks at the app must see
// it too. The first of those that fits is named. For any other app it does nothing: a push
// refused for another reason has its own place.
func NoteRefusedPush(ctx context.Context, db *store.Store, ref, commit string, at time.Time) error {
	project, name, err := splitRef(ref)
	if err != nil {
		return err
	}
	if !commitShape(commit) {
		commit = ""
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id
			WHERE p.name = ?1 AND s.name = ?2 AND (s.restore_hold = 1 OR s.stopped_at IS NOT NULL OR s.locked_at IS NOT NULL OR EXISTS
				(SELECT 1 FROM app_moves m WHERE m.from_service_id = s.id AND (m.state = 'switched' OR m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning'))
					OR m.to_service_id = s.id AND m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning')))`, project, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET refused_push_at = ?1, refused_push_commit = NULLIF(?2, ''),
			refused_push_reason = CASE WHEN restore_hold = 1 THEN 'held' WHEN stopped_at IS NOT NULL OR locked_at IS NOT NULL THEN NULL ELSE 'moved' END,
			refused_push_stopped = CASE WHEN restore_hold = 0 AND stopped_at IS NOT NULL THEN 1 ELSE 0 END,
			refused_push_locked = CASE WHEN restore_hold = 0 AND stopped_at IS NULL AND locked_at IS NOT NULL THEN 1 ELSE 0 END
			WHERE id = ?3`, jobs.FormatTime(at), commit, id); err != nil {
			return err
		}
		// Plan 0066 E2: it was refused, so a later start must not deploy it. A call without
		// a commit (a short id too) leaves what was seen.
		if build.ValidCommit(commit) != nil {
			return nil
		}
		_, err = tx.ExecContext(ctx, `UPDATE git_sources SET seen_sha = ? WHERE service_id = ?`, commit, id)
		return err
	})
}

// commitShape reports whether s can be a commit id: 7 to 64 hex digits.
func commitShape(s string) bool {
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// clearRefusedPush forgets a refused push: a new version went live since. A lock's note stays
// while the lock is on: the deploy that went live was started before that push was refused.
func clearRefusedPush(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE services SET refused_push_at = NULL, refused_push_commit = NULL, refused_push_reason = NULL, refused_push_stopped = 0, refused_push_locked = 0 WHERE id = ? AND refused_push_at IS NOT NULL AND NOT (refused_push_locked = 1 AND locked_at IS NOT NULL)`, service)
	return err
}
