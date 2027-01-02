package deploy

// Catching up (plan 0066 Part 2): the look after a start builds and deploys a newer commit
// as the push that did not arrive would have, and only then when nothing speaks against it.
// Everything else is shown with the Deploy button, as before.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/gitrefs"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

const (
	// CaughtUpLabel is what a build that ServerDock started by itself says.
	CaughtUpLabel = "Caught up after a restart: no delivery was received"
	// chosenAnother ends a caught-up build when a person chose a version while it ran.
	chosenAnother = "You chose another version meanwhile."
)

var errChosenAnother = errors.New(chosenAnother)

// catchUp is what the queuing of a caught-up build is guarded by. It travels in the
// context from the look to builds.start, so no caller of that action can hand one over.
type catchUp struct {
	commit          string
	seen, provenAt  sql.NullString
	repoURL, branch string
	repoID          sql.NullString
	now             func() time.Time
}

type catchUpKey struct{}

func catchUpOf(ctx context.Context) *catchUp {
	c, _ := ctx.Value(catchUpKey{}).(*catchUp)
	return c
}

// proofCounts: pushes were shown to reach the app less than 30 days ago (E1).
func proofCounts(provenAt sql.NullString, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, provenAt.String)
	return provenAt.Valid && err == nil && now.Sub(t) < proofFor
}

// ordinary reports whether what runs and what was built last are both ordinary builds of
// branch, and automatic builds are on (E4): a rollback (also a failed one), an image, a
// promoted version, a sent folder, a named commit and a move are not, nor are rows that are
// gone.
func ordinary(ctx context.Context, q rowQuerier, service int64, branch string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE service_id = ?1 AND branch = ?2 AND auto_deploy = 1)
		AND COALESCE((SELECT d.kind = 'deploy' AND EXISTS (SELECT 1 FROM builds b WHERE b.service_id = ?1 AND b.image_tag = json_extract(d.snapshot_json, '$.image_ref')
				AND b.source = 'git' AND b.ref = ?2 AND b.commit_named = 0)
			FROM deploys d WHERE d.service_id = ?1 AND d.kind <> 'redeploy' ORDER BY d.id DESC LIMIT 1), 0)
		AND COALESCE((SELECT source = 'git' AND ref = ?2 AND commit_named IS 0 FROM builds WHERE service_id = ?1 ORDER BY id DESC LIMIT 1), 0)`,
		service, branch).Scan(&ok)
	return ok, err
}

// working reports whether a build, a deploy or a switch of the data is queued or running.
func working(ctx context.Context, q rowQuerier, service int64) (bool, error) {
	var busy bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key = ?1 AND kind IN ('build', 'deploy', 'data_deploy') AND state IN ('queued', 'running'))
		OR EXISTS (SELECT 1 FROM builds WHERE service_id = ?2 AND status IN ('queued', 'running'))`, jobs.LockKey(service), service).Scan(&busy)
	return busy, err
}

// claim runs in the transaction that queues the build: everything that was judged must
// still hold. It marks the commit as handled and uses the proof up; on any refusal nothing
// is written.
func (c *catchUp) claim(ctx context.Context, tx *sql.Tx, service int64) error {
	changed := actions.Conflict("what this app builds from changed while it was looked at")
	if !proofCounts(c.provenAt, c.now()) {
		return changed
	}
	busy, err := working(ctx, tx, service)
	if err != nil {
		return err
	}
	usual, err := ordinary(ctx, tx, service, c.branch)
	if err != nil {
		return err
	}
	var built bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM builds WHERE service_id = ? AND commit_sha = ?)`, service, c.commit).Scan(&built); err != nil {
		return err
	}
	if busy || !usual || built {
		return changed
	}
	res, err := tx.ExecContext(ctx, `UPDATE git_sources SET seen_sha = ?1, push_proven_at = NULL
		WHERE service_id = ?2 AND seen_sha IS ?3 AND repo_url = ?4 AND branch = ?5 AND push_proven_at IS ?6 AND repo_id IS ?7 AND repo_id IS NOT NULL AND repo_warning IS NULL`,
		c.commit, service, c.seen, c.repoURL, c.branch, c.provenAt, c.repoID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return changed
	}
	return nil
}

// serverAway reports whether the app's server cannot be reached now.
func (e *BuildEngine) serverAway(ctx context.Context, service int64) bool {
	var name sql.NullString
	if err := e.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&name); err != nil {
		return true
	}
	srv := OfProject(name.String, name.Valid)
	if srv.Local {
		return false
	}
	if e.Servers == nil {
		return true
	}
	lease, err := e.Servers.For(ctx, srv)
	lease.Release()
	return err != nil
}

// hookActor is the actor a push of this app would have had.
func (e *BuildEngine) hookActor(ctx context.Context, a watchedApp) (actions.Actor, error) {
	if a.kind == "github" {
		var app string
		err := e.DB.R.QueryRowContext(ctx, `SELECT CAST(app_id AS TEXT) FROM github_app WHERE id = 1`).Scan(&app)
		return actions.WebhookActor(GitHubActorPrefix+app, a.ref), err
	}
	return actions.WebhookActor(GenericActorPrefix+a.hook.String, a.ref), nil
}

// catchUp judges one app whose branch is at a commit that was not built here, of a
// repository whose id is the known one, and builds it when the first fitting line of E3
// says so. queued says that it did; again that a second round should look once more, also
// when the round's time ran out before this app could be judged: that is no failure.
func (e *BuildEngine) catchUp(ctx context.Context, hc *http.Client, repo build.Repo, a watchedApp, ans repoAnswer, commit, requestID string) (queued, again bool, err error) {
	if e.Inv == nil || e.NoCatchUp || !proofCounts(a.provenAt, e.now()) {
		return false, false, nil
	}
	defer func() {
		if !queued && ctx.Err() != nil {
			again, err = true, nil
		}
	}()
	if usual, err := ordinary(ctx, e.DB.R, a.service, a.branch); err != nil || !usual {
		return false, false, err
	}
	if busy, err := working(ctx, e.DB.R, a.service); err != nil || busy || e.serverAway(ctx, a.service) {
		return false, true, err
	}
	message, merr := gitrefs.Message(ctx, hc, repo, ans.user, ans.token, commit)
	if merr != nil {
		return false, gitrefs.HostDown(merr), nil
	}
	wctx := context.WithoutCancel(ctx)
	if webhook.SkipsBuild(message) {
		return false, false, e.DB.WriteTx(wctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(wctx, `UPDATE git_sources SET seen_sha = ?1, check_commit = NULL, check_result = 'current'
				WHERE service_id = ?2 AND seen_sha IS ?3 AND repo_url = ?4 AND branch = ?5`, commit, a.service, a.seen, a.repoURL, a.branch)
			return err
		})
	}
	actor, err := e.hookActor(ctx, a)
	if err != nil {
		return false, false, nil // no app of GitHub: the commit stays shown
	}
	guard := &catchUp{commit: commit, seen: a.seen, provenAt: a.provenAt, repoURL: a.repoURL, branch: a.branch, repoID: a.repoID, now: e.now}
	in, _ := json.Marshal(BuildStartIn{Service: a.ref, Commit: commit})
	res, err := e.Inv.InvokeAs(context.WithValue(wctx, catchUpKey{}, guard), actor, "builds.start", in, actions.Options{RequestID: requestID})
	switch out, ok := res.Out.(BuildStartOut); {
	case err == nil:
		return ok && out.Status == jobs.StateQueued, false, nil
	case refusedByPolicy(err):
		// Stopped, held, moved or locked: noted as a push's refusal is, and handled.
		return false, false, NoteRefusedPush(wctx, e.DB, a.ref, commit, e.now())
	}
	e.Log.Warn("a missed push could not be caught up; its commit stays shown", "service", a.ref, "err", err.Error())
	return false, false, nil
}

// refusedByPolicy: the call was judged and refused, rather than failed.
func refusedByPolicy(err error) bool {
	var ue *actions.UserError
	var de *actions.DeniedError
	return errors.As(err, &ue) && !errors.Is(err, actions.ErrUnavailable) || errors.As(err, &de)
}
