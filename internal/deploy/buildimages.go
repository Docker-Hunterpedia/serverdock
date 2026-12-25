package deploy

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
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

// removeBound bounds one built_images_remove.
const removeBound = 2 * time.Minute

// builtRemoval is what one service of an enrolled server may lose and what it keeps, read in
// one transaction: below is the number of its oldest build that has not ended, otherwise its
// next number, and keep holds what queued and running deploys name too. ok is false for a
// service that was never built.
func builtRemoval(ctx context.Context, db *store.Store, service int64) (a agentops.BuiltImagesRemoveArgs, ok bool, err error) {
	tx, err := db.R.BeginTx(ctx, nil)
	if err != nil {
		return a, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var below sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT MIN(number) FROM builds WHERE service_id = ?1 AND status IN ('queued', 'running')),
		(SELECT MAX(number) + 1 FROM builds WHERE service_id = ?1))`, service).Scan(&below); err != nil || !below.Valid {
		return a, false, err
	}
	keep, err := keepSetOf(ctx, tx, "("+strconv.FormatInt(service, 10)+")")
	if err != nil {
		return a, false, err
	}
	return agentops.BuiltImagesRemoveArgs{Service: service, Below: below.Int64, Keep: slices.Sorted(maps.Keys(keep))}, true, nil
}

// allBuiltBelow is the bound that takes every build of a service that is being deleted.
func (r *Runner) allBuiltBelow(ctx context.Context, service int64) int64 {
	var below int64
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT COALESCE(MAX(number) + 1, 0) FROM builds WHERE service_id = ?`, service).Scan(&below); err != nil {
		return 0
	}
	return below
}

// removeOldBuilt takes, after a deploy on an enrolled server, the images of the service that
// are no version of it any more. What fails, or finds the server busy, the daily job does.
func (r *Runner) removeOldBuilt(ctx context.Context, service int64) {
	a, ok, err := builtRemoval(context.WithoutCancel(ctx), r.cfg.DB, service)
	if err != nil {
		r.cfg.Log.Warn("what to keep of the built images could not be read", "service", service, "err", agent.CleanText(err.Error(), 200))
		return
	}
	if ok {
		r.removeBuilt(ctx, a)
	}
}

// removeBuilt sends one built_images_remove on the job's own lease. a.Below 0: nothing built.
func (r *Runner) removeBuilt(ctx context.Context, a agentops.BuiltImagesRemoveArgs) {
	if a.Below == 0 || r.lease == nil || !r.lease.HasCap(agent.CapImage) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeBound)
	defer cancel()
	if _, err := r.lease.Ops.BuiltImagesRemove(ctx, a); err != nil {
		r.cfg.Log.Warn("old built images were not removed; the daily job tries again", "server", r.server.Name, "service", a.Service, "err", agent.CleanText(err.Error(), 200))
	}
}

// CleanBuiltImages is the daily job's part for enrolled servers: what a crash or a server
// that was away left goes even without another deploy. A server that cannot be used now is
// left for the next day.
func (e *BuildEngine) CleanBuiltImages(ctx context.Context) {
	if e.Servers == nil {
		return
	}
	rows, err := e.DB.R.QueryContext(ctx, `SELECT s.id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE p.server_name IS NOT NULL AND EXISTS (SELECT 1 FROM builds b WHERE b.service_id = s.id) ORDER BY p.server_name, s.id`)
	if err != nil {
		e.Log.Warn("the built apps on other servers could not be read", "err", agent.CleanText(err.Error(), 200))
		return
	}
	services := map[string][]int64{}
	for rows.Next() {
		var id int64
		var server string
		if rows.Scan(&id, &server) == nil {
			services[server] = append(services[server], id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		e.Log.Warn("the built apps on other servers could not all be read", "err", agent.CleanText(err.Error(), 200))
	}
	for _, server := range slices.Sorted(maps.Keys(services)) {
		e.cleanServer(ctx, RemoteServer(server), services[server])
	}
}

func (e *BuildEngine) cleanServer(ctx context.Context, srv Server, services []int64) {
	ctx, cancel := context.WithTimeout(ctx, removeBound)
	defer cancel()
	lease, err := e.Servers.For(ctx, srv, agent.CapImage)
	if err != nil {
		return // away, busy or too old: tomorrow
	}
	defer lease.Release()
	for _, service := range services {
		a, ok, err := builtRemoval(ctx, e.DB, service)
		if err == nil && ok {
			_, err = lease.Ops.BuiltImagesRemove(ctx, a)
		}
		if err != nil {
			e.Log.Warn("old built images were not removed", "server", srv.Name, "service", service, "err", agent.CleanText(err.Error(), 200))
		}
	}
}
