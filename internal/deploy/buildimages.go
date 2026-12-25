package deploy

import (
	"context"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// What builds leave in Docker under their own names and no deploy will ever run (plan 0045).

// untagger is *build.Builder.
type untagger interface {
	Untag(ctx context.Context, ref string) error
}

// lateImageAge is how long after its end a failed build's name is looked for.
const lateImageAge = 48 * time.Hour

// UntagLateImages removes, on this server, the names of builds that ended without an image
// in the last two days: Docker's older image store finishes a load it has in full although
// the build was stopped. Called by the daily job. A name Docker does not have is the usual
// case.
func (e *BuildEngine) UntagLateImages(ctx context.Context) {
	u, ok := e.Builder.(untagger)
	if !ok {
		return
	}
	since := jobs.FormatTime(e.now().Add(-lateImageAge))
	rows, err := e.DB.R.QueryContext(ctx, `SELECT b.service_id, b.number FROM builds b
		JOIN services s ON s.id = b.service_id JOIN projects p ON p.id = s.project_id
		WHERE p.server_name IS NULL AND b.image_id IS NULL AND b.status IN ('failed', 'cancelled', 'superseded') AND b.finished_at > ?`, since)
	if err != nil {
		e.Log.Warn("the builds that failed could not be read", "err", agent.CleanText(err.Error(), 200))
		return
	}
	var refs []string
	for rows.Next() {
		var service int64
		var number int
		if rows.Scan(&service, &number) == nil {
			refs = append(refs, build.ImageTag(service, number))
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		e.Log.Warn("the builds that failed could not all be read", "err", agent.CleanText(err.Error(), 200))
	}
	for _, ref := range refs {
		if err := u.Untag(ctx, ref); err != nil {
			e.Log.Warn("the name a failed build left could not be removed", "image", ref, "err", agent.CleanText(err.Error(), 200))
		}
	}
}
