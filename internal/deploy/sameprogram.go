package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// sameProgram reports whether image may run on the service target without an administrator's
// word, for a promote and for a rollback (plan 0039, "The same program"): it is of the repository
// of targetImage, or it was built here by the same app in one of the target's environments from
// the same source. Anything else, and anything that can no longer be proved, is another program.
// Callers ask again inside their transaction.
func (d *svcDeps) sameProgram(ctx context.Context, q queryer, target int64, targetImage, image string) (bool, error) {
	if policy.SameRepository(targetImage, image) {
		return true, nil
	}
	if !builtHere(image) {
		return false, nil
	}
	// The build is found by its tag, not by builds.deploy_id: that holds one deploy, and a
	// redeploy makes another. It must have started after the last save of its source, since a
	// build reads the source after it starts and stores no repository.
	var built, buildFile, buildDir, ours, ourFile, ourDir string
	err := q.QueryRowContext(ctx, `SELECT bg.repo_url, bg.dockerfile, bg.context_dir, tg.repo_url, tg.dockerfile, tg.context_dir
		FROM builds b
		JOIN services bs ON bs.id = b.service_id
		JOIN projects bp ON bp.id = bs.project_id
		JOIN git_sources bg ON bg.service_id = bs.id
		JOIN services ts ON ts.id = ?1
		JOIN projects tp ON tp.id = ts.project_id
		JOIN git_sources tg ON tg.service_id = ts.id
		WHERE b.image_tag = ?2 AND b.status = 'succeeded' AND b.started_at > bg.updated_at AND bs.name = ts.name
			AND ifnull(bp.environment_of, bp.name) = ifnull(tp.environment_of, tp.name)`, target, image).
		Scan(&built, &buildFile, &buildDir, &ours, &ourFile, &ourDir)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	a, err := build.ParseRepoURL(built)
	if err != nil {
		return false, nil
	}
	b, err := build.ParseRepoURL(ours)
	if err != nil {
		return false, nil
	}
	return sameRepo(a, b) && buildFile == ourFile && buildDir == ourDir, nil
}

// isAdmin reports an administrator who may decide what runs: a signed-in one, or an admin's
// token with admin scope.
func isAdmin(a actions.Actor) bool { return a.Admin() && a.Scope() >= actions.ScopeAdmin }
