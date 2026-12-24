package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The release step (plan 0043, B): the command before the new version starts. It usually
// migrates a database, so once it may have started the deploy is never retried by itself,
// and ServerDock says that the database may have been changed.

// releaseNoteText is added to the reason of a deploy that failed after its command started.
// releaseStoppedText is for a command that did not end by itself: the database may go on
// with a statement whose client is gone.
const (
	releaseNoteText    = "; the command before the deploy may have changed the database"
	releaseStoppedText = releaseNoteText + " and may still be working in it; check before you deploy again"
)

// releaseNote adds releaseNoteText to a reason that has neither text yet.
func releaseNote(reason string) string { return addNote(reason, releaseNoteText) }

// addNote cuts the reason first, so the note is never the part lost.
func addNote(reason, note string) string {
	if strings.Contains(reason, releaseNoteText) {
		return reason
	}
	return agent.CleanText(reason, agent.MaxReasonText-len(note)) + note
}

// releaseStarted reports that the deploy's release command was started, after which any
// failure is final: a retry could migrate with one image and start another. It reads the
// row, which is written before the command's container starts. When the row cannot be
// read the answer is yes: not retrying is the safe mistake.
func (rn *run) releaseStarted() bool {
	if rn.deploy == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), recordBound)
	defer cancel()
	var ran bool
	err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT release_ran FROM deploys WHERE id = ?`, rn.deploy).Scan(&ran)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	return err != nil || ran
}

// markReleaseStarted stores that the command of a deploy is about to start.
func (r *Runner) markReleaseStarted(ctx context.Context, deploy int64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
	defer cancel()
	return r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploys SET release_ran = 1 WHERE id = ?`, deploy)
		return err
	})
}

// endLeftovers ends the deploy commands of a service that are still there, whatever their
// row says: a start of ServerDock marks a row cancelled before its container is gone, and a
// stop can fail. Containers are found by this install's labels; only this service's are
// touched, and not those of a schedule or a one-off command. A container without a row
// counts as a deploy command. An error means one may still run, so no new command may
// start. The caller holds the service's lock, so none is another deploy's.
func (r *Runner) endLeftovers(ctx context.Context, service int64) error {
	svc := strconv.FormatInt(service, 10)
	for {
		lctx, cancel := context.WithTimeout(ctx, RemoveBound)
		list, err := r.cfg.Ops.TaskList(lctx)
		cancel()
		if err != nil {
			return errors.New("ServerDock could not check that no earlier command is still running: Docker did not answer")
		}
		ended := 0
		for _, t := range list {
			if t.Service != svc {
				continue
			}
			kind, err := r.taskKind(ctx, t.Task, service)
			if err != nil {
				return errors.New("ServerDock could not check that no earlier command is still running: its database could not be read")
			}
			if kind == TaskCron || kind == TaskRun {
				continue
			}
			if _, ok := r.endTask(ctx, r.cfg.Ops, t.ID, taskStopGrace); !ok {
				return errors.New("an earlier command of this app is still running and could not be stopped")
			}
			ended++
		}
		if len(list) < agentops.MaxList {
			break
		}
		if ended == 0 { // the list is cut, and nothing in it makes room
			return errors.New("there are too many command containers to check that no earlier command is still running")
		}
	}
	return r.settleLeftRows(ctx, service)
}

// taskKind is the kind of this service's task run with that id; "" when there is none.
func (r *Runner) taskKind(ctx context.Context, task string, service int64) (string, error) {
	var kind string
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT kind FROM task_runs WHERE id = ? AND service_id = ?`, task, service).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return kind, err
}

// settleLeftRows closes the rows of deploy commands that still say running.
func (r *Runner) settleLeftRows(ctx context.Context, service int64) error {
	fail := errors.New("ServerDock could not record the end of an earlier command")
	rows, err := r.cfg.DB.R.QueryContext(ctx, `SELECT id FROM task_runs WHERE service_id = ? AND kind IN ('before_deploy', 'after_deploy') AND state = 'running'`, service)
	if err != nil {
		return fail
	}
	var left []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fail
		}
		left = append(left, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fail
	}
	for _, id := range left {
		if err := finishTask(ctx, r.cfg.DB, id, taskEnd{State: TaskCancelled, Reason: interruptedReason}, r.cfg.Now()); err != nil {
			return fail
		}
	}
	return nil
}

// releasesAfter counts the later deploys that ran a command which may have changed the
// database since the version of deploy number was current. A rollback or redeploy that
// ran no command of its own runs an older image, so it counts from that image's first
// deploy.
func releasesAfter(ctx context.Context, q rowQuerier, service int64, number int) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM deploys d, (
			SELECT CASE WHEN t.release_ran = 0 AND t.kind IN ('rollback', 'redeploy')
				THEN ifnull((SELECT MIN(f.number) FROM deploys f WHERE f.service_id = t.service_id AND f.image_id = t.image_id AND f.committed_at IS NOT NULL), t.number)
				ELSE t.number END AS since
			FROM deploys t WHERE t.service_id = ?1 AND t.number = ?2) v
		WHERE d.service_id = ?1 AND d.release_ran = 1 AND d.number > v.since`, service, number).Scan(&n)
	return n, err
}

// rollbackWarning is what a person reads before going back behind n releases; "" for none.
func rollbackWarning(n, to int) string {
	if n == 0 {
		return ""
	}
	releases := "releases"
	if n == 1 {
		releases = "release"
	}
	return fmt.Sprintf("%d %s after #%d ran a command that may have changed the database. A rollback doesn't undo that. Version #%d must work with the database as it is now.", n, releases, to, to)
}
