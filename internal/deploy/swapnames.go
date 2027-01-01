package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0046, "The name stays": when the last app of a project has moved, the two projects swap
// their names in the commit. Volumes, networks and labels use ids and do not notice.

// otherProjectJobs counts queued or running jobs of any app of the two projects of a move,
// except job (0: none): a queued webhook job is bound to a name.
const otherProjectJobs = `SELECT count(*) FROM jobs j JOIN services s ON j.lock_key = 'service:' || s.id
	WHERE j.state IN ('queued', 'running') AND j.id <> ?3 AND s.project_id IN (?1, ?2)`

// canKeepName reports whether moving app into the project target takes the last app with it:
// every other app of its project has moved to target already. A project with one app qualifies.
// move is the move that asks again while it runs, 0 for one that is not queued yet.
func canKeepName(ctx context.Context, q jobs.RowQuerier, project, app, target, move int64) (bool, error) {
	// Left behind: an app that did not go to target. Strange: an app of target that did not come
	// from here, whose project must not be renamed under it.
	const moved = `(SELECT 1 FROM app_moves m JOIN services o ON o.id = m.from_service_id JOIN services t ON t.id = m.to_service_id
		WHERE m.mode = 'move' AND (m.state IN ('switched', 'done') OR m.id = ?4) AND o.project_id = ?1 AND t.project_id = ?3`
	var no bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s WHERE s.project_id = ?1 AND s.id <> ?2 AND NOT EXISTS `+moved+` AND o.id = s.id))
		OR EXISTS (SELECT 1 FROM services s WHERE s.project_id = ?3 AND NOT EXISTS `+moved+` AND t.id = s.id))`, project, app, target, move).Scan(&no)
	return !no, err
}

// projectsOfMove are the projects of the two apps of a move, as they are now.
func projectsOfMove(ctx context.Context, q jobs.RowQuerier, move int64) (from, to int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT f.project_id, t.project_id FROM app_moves m JOIN services f ON f.id = m.from_service_id
		JOIN services t ON t.id = m.to_service_id WHERE m.id = ?`, move).Scan(&from, &to)
	return from, to, err
}

// keepNameRefusal says why the two projects of a move may not swap their names now, "" if
// they may. It is asked again while the move runs and in its commit.
func keepNameRefusal(ctx context.Context, q jobs.RowQuerier, move int64) (string, error) {
	var app, a, b int64
	if err := q.QueryRowContext(ctx, `SELECT m.from_service_id, f.project_id, t.project_id FROM app_moves m JOIN services f ON f.id = m.from_service_id
		JOIN services t ON t.id = m.to_service_id WHERE m.id = ?`, move).Scan(&app, &a, &b); err != nil {
		return "", err
	}
	// The app that is in the way, to name it: of one project and not moved to the other.
	var added string
	err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.project_id IN (?2, ?3) AND s.id <> ?1 AND NOT EXISTS (SELECT 1 FROM app_moves m JOIN services o ON o.id = m.from_service_id
			JOIN services t ON t.id = m.to_service_id WHERE m.mode = 'move' AND (m.state IN ('switched', 'done') OR m.id = ?4)
			AND o.project_id = ?2 AND t.project_id = ?3 AND (o.id = s.id OR t.id = s.id)) ORDER BY s.id LIMIT 1`, app, a, b, move).Scan(&added)
	switch {
	case err == nil:
		return added + " was added", nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	var environment bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id IN (?, ?) AND environment_of IS NOT NULL)`, a, b).Scan(&environment); err != nil {
		return "", err
	}
	if environment {
		return "one of them is an environment", nil
	}
	var previews bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM preview_settings WHERE enabled AND project_id IN (?1, ?2))
		OR EXISTS (SELECT 1 FROM previews WHERE project_id IN (?1, ?2))
		OR EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.name = v.base_project WHERE p.id IN (?1, ?2) AND v.state <> 'closed')`, a, b).Scan(&previews); err != nil {
		return "", err
	}
	if previews {
		return "one of them has previews", nil
	}
	return "", nil
}

const notSwapped = "the names of the two projects were not swapped: "

// swapNames exchanges the names of the two projects of a move and records, on every switched
// row between them, whether the pair is swapped now. job is the one job that may be there: the
// commit's own. If another is, or the projects are not as they were confirmed, nothing is
// swapped and the answer says why.
func swapNames(ctx context.Context, tx *sql.Tx, box *secretbox.Box, move, job int64, swapped bool) (skipped string, err error) {
	a, b, err := projectsOfMove(ctx, tx, move)
	if err != nil {
		return "", err
	}
	why, err := keepNameRefusal(ctx, tx, move)
	if err != nil || why != "" {
		return notSwapped + why, err
	}
	var busy int
	if err := tx.QueryRowContext(ctx, otherProjectJobs, a, b, job).Scan(&busy); err != nil {
		return "", err
	}
	if busy > 0 {
		return notSwapped + "a job of one of them was queued", nil
	}
	var na, nb string
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT name FROM projects WHERE id = ?), (SELECT name FROM projects WHERE id = ?)`, a, b).Scan(&na, &nb); err != nil {
		return "", err
	}
	for _, q := range []struct {
		name string
		id   int64
	}{{fmt.Sprintf("~swap-%d", a), a}, {na, b}, {nb, a}} {
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = ? WHERE id = ?`, q.name, q.id); err != nil {
			return "", err
		}
	}
	// A name in a shared network has the project's name in it: a new connect (plan 0053 D2).
	if _, err := tx.ExecContext(ctx, `UPDATE services SET network_rev = network_rev + 1 WHERE project_id IN (?1, ?2) AND EXISTS
		(SELECT 1 FROM network_members m JOIN networks n ON n.id = m.network_id WHERE n.project_id IS NULL
			AND m.service_id = ifnull((SELECT database_id FROM db_poolers o WHERE o.service_id = services.id), services.id))`, a, b); err != nil {
		return "", err
	}
	// Shared variables follow the public name: to the new app's row, and back on the way back.
	from, to := a, b
	if !swapped {
		from, to = b, a
	}
	if err := moveShared(ctx, tx, box, from, to, jobs.FormatTime(time.Now())); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE app_moves SET swapped = ?1 WHERE mode = 'move' AND (id = ?2 OR state = 'switched' AND EXISTS
		(SELECT 1 FROM services f, services t WHERE f.id = app_moves.from_service_id AND t.id = app_moves.to_service_id
			AND (f.project_id = ?3 AND t.project_id = ?4 OR f.project_id = ?4 AND t.project_id = ?3)))`, swapped, move, a, b)
	return "", err
}

// swappingProjects are the ids of the projects whose names a running move or way back is about
// to swap: nothing new is queued for them, so that no job is bound to a name that changes.
const swappingProjects = `SELECT s.project_id FROM app_moves m JOIN services s ON s.id IN (m.from_service_id, m.to_service_id)
	WHERE m.swap_names = 1 AND m.state = 'running' OR m.swapped = 1 AND m.state = 'returning'
		AND NOT EXISTS (SELECT 1 FROM json_each(m.choices_json, '$.back') WHERE value = 'names_stay')`

const swappingMessage = "an app of this project is being moved and the project's name is about to change; try again when the move has ended"

// swapRefusal refuses new work for an app of a project whose name is about to change.
func swapRefusal(ctx context.Context, q jobs.RowQuerier, service int64) error {
	var yes bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ? AND project_id IN (`+swappingProjects+`))`, service).Scan(&yes); err != nil {
		return err
	}
	if yes {
		return actions.Conflict("%s", swappingMessage)
	}
	return nil
}

// swapGuard is swapRefusal for an action: it may name a project, or apps by <project>/<service>.
func (d *svcDeps) swapGuard(ctx context.Context, in any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Unavailable("the request could not be checked")
	}
	var refs map[string]any
	if json.Unmarshal(raw, &refs) != nil {
		return nil // not an object: it names nothing
	}
	for _, key := range []string{"project", "service", "to", "from"} {
		ref, _ := refs[key].(string)
		if ref == "" {
			continue
		}
		project, _, _ := strings.Cut(ref, "/")
		var yes bool
		err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE name = ? AND id IN (`+swappingProjects+`))`, project).Scan(&yes)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if yes {
			return actions.Conflict("%s", swappingMessage)
		}
	}
	return nil
}
