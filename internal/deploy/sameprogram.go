package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Why an image built here is not taken to be the target's program.
const (
	notShown    = "it was built here, and the source it was built from is not the target's present one, or the build record is gone"
	notRecorded = "it was built before ServerDock recorded the source"
)

// sameProgram reports whether image may run on the service target without an administrator's
// word (plan 0039, "The same program"): it is a pulled image of the repository of targetImage,
// or an image built here by the same app in one of the target's environments, from the
// repository, Dockerfile, folder and build method the target has now. Anything else, and anything that can no
// longer be proved, is another program, and why says so for an image built here. Callers ask
// again inside their transaction.
func (d *svcDeps) sameProgram(ctx context.Context, q queryer, target int64, targetImage, image, imageID string) (same bool, why string, err error) {
	if !builtHere(image) {
		return policy.SameRepository(targetImage, image), "", nil
	}
	// The build is found by its tag, not by builds.deploy_id: that holds one deploy, and a
	// redeploy makes another.
	var built, buildFile, buildDir sql.NullString
	var method, ours, ourFile, ourDir, ourMethod string
	err = q.QueryRowContext(ctx, `SELECT b.source_repo, b.source_dockerfile, b.source_dir, b.method, tg.repo_url, tg.dockerfile, tg.context_dir, tg.method
		FROM builds b
		JOIN services bs ON bs.id = b.service_id
		JOIN projects bp ON bp.id = bs.project_id
		JOIN services ts ON ts.id = ?1
		JOIN projects tp ON tp.id = ts.project_id
		JOIN git_sources tg ON tg.service_id = ts.id
		WHERE b.image_tag = ?2 AND b.image_id = ?3 AND b.status = 'succeeded' AND bs.name = ts.name
			AND ifnull(bp.environment_of, bp.name) = ifnull(tp.environment_of, tp.name)`, target, image, imageID).
		Scan(&built, &buildFile, &buildDir, &method, &ours, &ourFile, &ourDir, &ourMethod)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, notShown, nil
	case err != nil:
		return false, "", err
	case !built.Valid:
		return false, notRecorded, nil
	case !sameRepoURL(built.String, ours) || buildFile.String != ourFile || buildDir.String != ourDir || method != ourMethod:
		return false, notShown, nil
	}
	return true, "", nil
}

// rollbackRefusal is why an administrator has to roll the service back to image, or "".
// current is the image reference of the service now.
func (d *svcDeps) rollbackRefusal(ctx context.Context, q queryer, service int64, current, image, imageID string) (string, error) {
	const another = "that version is from another image repository than the service's current one"
	// The service's own earlier build stays within reach, for an emergency: only a repository
	// that is no longer its source counts, not the Dockerfile or folder, and a build with no
	// record of its source is judged by the image repository, as before there was one.
	if policy.SameRepository(image, build.ImageTag(service, 1)) {
		var built, ours sql.NullString
		err := q.QueryRowContext(ctx, `SELECT b.source_repo, g.repo_url FROM builds b LEFT JOIN git_sources g ON g.service_id = b.service_id
			WHERE b.service_id = ? AND b.image_tag = ?`, service, image).Scan(&built, &ours)
		switch {
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return "", err
		case built.Valid && !sameRepoURL(built.String, ours.String):
			return "that version was built from a repository that is no longer the service's source", nil
		case policy.SameRepository(current, image):
			return "", nil
		}
		// The service runs something else now: the rule for any other image.
	}
	same, why, err := d.sameProgram(ctx, q, service, current, image, imageID)
	switch {
	case err != nil || same:
		return "", err
	case why != "":
		return "ServerDock cannot show that that version is the same program as the service's current one (" + why + ")", nil
	}
	return another, nil
}

// sameRepoURL is sameRepo of two saved repository URLs; one that cannot be read matches none.
func sameRepoURL(a, b string) bool {
	x, errA := build.ParseRepoURL(a)
	y, errB := build.ParseRepoURL(b)
	return errA == nil && errB == nil && sameRepo(x, y)
}

// isAdmin reports an administrator who may decide what runs: a signed-in one, or an admin's
// token with admin scope.
func isAdmin(a actions.Actor) bool { return a.Admin() && a.Scope() >= actions.ScopeAdmin }
