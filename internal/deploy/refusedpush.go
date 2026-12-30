package deploy

import (
	"context"
	"database/sql"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// RefusedPushOut is a push that started nothing and was not deployed since.
type RefusedPushOut struct {
	At     string `json:"at" doc:"when the newest such push arrived"`
	Commit string `json:"commit,omitempty" doc:"the commit it named; left out when it named none"`
	Reason string `json:"reason,omitempty" doc:"held: a restore of the server held the app; moved: a move of the app refused it; stopped: the service was stopped"`
}

// NoteRefusedPush records on the app named "<project>/<service>" that a push to it started
// nothing, when a restore holds the app or a move is why (plan 0046): the git host and the CI
// job get the answer, and whoever looks at the app must see it too. For any other app it does
// nothing: a push refused for another reason has its own place.
func NoteRefusedPush(ctx context.Context, db *store.Store, ref, commit string, at time.Time) error {
	project, name, err := splitRef(ref)
	if err != nil {
		return err
	}
	if !commitShape(commit) {
		commit = ""
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET refused_push_at = ?1, refused_push_commit = NULLIF(?2, ''),
			refused_push_reason = CASE WHEN restore_hold = 1 THEN 'held' WHEN stopped_at IS NOT NULL THEN NULL ELSE 'moved' END,
			refused_push_stopped = CASE WHEN restore_hold = 0 AND stopped_at IS NOT NULL THEN 1 ELSE 0 END
			WHERE name = ?4 AND project_id = (SELECT id FROM projects WHERE name = ?3) AND (restore_hold = 1 OR stopped_at IS NOT NULL OR EXISTS
				(SELECT 1 FROM app_moves m WHERE m.from_service_id = services.id AND (m.state = 'switched' OR m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning'))
					OR m.to_service_id = services.id AND m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning')))`,
			jobs.FormatTime(at), commit, project, name)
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

// clearRefusedPush forgets a refused push: a new version went live since.
func clearRefusedPush(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE services SET refused_push_at = NULL, refused_push_commit = NULL, refused_push_reason = NULL, refused_push_stopped = 0 WHERE id = ? AND refused_push_at IS NOT NULL`, service)
	return err
}
