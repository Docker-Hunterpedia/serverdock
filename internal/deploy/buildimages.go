package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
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

// A deleted app's images are on another server, which may be busy or away. What is to go is
// written down in the transaction that deletes the app (a meta row), and stays until that
// server answered well after the time a late load may still give a name has passed.
const builtGonePrefix = "built_gone:"

type builtGone struct {
	Server string `json:"server"`
	Below  int64  `json:"below"` // one past the app's newest build
	At     int64  `json:"at"`    // Unix seconds of the delete
}

// noteBuiltGone records, for an app on another server that was ever built, what its delete
// leaves there.
func noteBuiltGone(ctx context.Context, tx *sql.Tx, service int64, now time.Time) error {
	var server sql.NullString
	var below sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT p.server_name, (SELECT MAX(number) + 1 FROM builds WHERE service_id = s.id)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&server, &below)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (server.String == "" || !below.Valid) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := json.Marshal(builtGone{Server: server.String, Below: below.Int64, At: now.Unix()})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		builtGonePrefix+strconv.FormatInt(service, 10), string(raw))
	return err
}

// goneBuilt reads what deleted apps left on other servers.
func goneBuilt(ctx context.Context, db *store.Store) (map[int64]builtGone, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT key, value FROM meta WHERE substr(key, 1, ?) = ?`, len(builtGonePrefix), builtGonePrefix)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]builtGone{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(key[len(builtGonePrefix):], 10, 64)
		var g builtGone
		if err == nil && json.Unmarshal([]byte(value), &g) == nil && id > 0 && g.Below > 0 {
			out[id] = g
		}
	}
	return out, rows.Err()
}

// removeGoneBuilt asks at once for what the delete of service left; the row stays for the
// daily job, which also catches a load that ends late.
func (r *Runner) removeGoneBuilt(ctx context.Context, service int64) {
	gone, err := goneBuilt(context.WithoutCancel(ctx), r.cfg.DB)
	if err != nil {
		r.cfg.Log.Warn("what a deleted app left could not be read; the daily job removes it", "service", service, "err", agent.CleanText(err.Error(), 200))
		return
	}
	if g, ok := gone[service]; ok {
		r.removeBuilt(ctx, agentops.BuiltImagesRemoveArgs{Service: service, Below: g.Below})
	}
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
	gone, err := goneBuilt(ctx, e.DB)
	if err != nil {
		e.Log.Warn("what deleted apps left on other servers could not be read", "err", agent.CleanText(err.Error(), 200))
	}
	e.forgetRevoked(ctx, gone)
	for _, g := range gone {
		if _, ok := services[g.Server]; !ok {
			services[g.Server] = nil
		}
	}
	for _, server := range slices.Sorted(maps.Keys(services)) {
		e.cleanServer(ctx, RemoteServer(server), services[server], gone)
	}
}

// revokedKeep is how long a deleted app's images are waited for on a revoked server.
const revokedKeep = 90 * 24 * time.Hour

// forgetRevoked drops the rows of revoked servers that did not come back.
func (e *BuildEngine) forgetRevoked(ctx context.Context, gone map[int64]builtGone) {
	for service, g := range gone {
		if e.now().Sub(time.Unix(g.At, 0)) < revokedKeep {
			continue
		}
		err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			r, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?1 AND EXISTS (SELECT 1 FROM servers WHERE name = ?2 COLLATE NOCASE AND state = 'revoked')`,
				builtGonePrefix+strconv.FormatInt(service, 10), g.Server)
			if err != nil {
				return err
			}
			if n, err := r.RowsAffected(); err == nil && n > 0 {
				delete(gone, service)
			}
			return nil
		})
		if err != nil {
			e.Log.Warn("an old record of a revoked server could not be removed", "server", g.Server, "err", agent.CleanText(err.Error(), 200))
		}
	}
}

func (e *BuildEngine) cleanServer(ctx context.Context, srv Server, services []int64, gone map[int64]builtGone) {
	ctx, cancel := context.WithTimeout(ctx, removeBound)
	defer cancel()
	lease, err := e.Servers.For(ctx, srv, agent.CapImage)
	if err != nil {
		return // away, busy or too old: tomorrow
	}
	defer lease.Release()
	failed := func(service int64, err error) {
		e.Log.Warn("old built images were not removed", "server", srv.Name, "service", service, "err", agent.CleanText(err.Error(), 200))
	}
	for _, service := range services {
		a, ok, err := builtRemoval(ctx, e.DB, service)
		if err == nil && ok {
			_, err = lease.Ops.BuiltImagesRemove(ctx, a)
		}
		if err != nil {
			failed(service, err)
		}
	}
	for _, service := range slices.Sorted(maps.Keys(gone)) {
		g := gone[service]
		if !strings.EqualFold(g.Server, srv.Name) {
			continue
		}
		if _, err := lease.Ops.BuiltImagesRemove(ctx, agentops.BuiltImagesRemoveArgs{Service: service, Below: g.Below}); err != nil {
			failed(service, err)
			continue
		}
		if e.now().Sub(time.Unix(g.At, 0)) < 2*build.LoadMaxTime {
			continue // a load that was running may still give its name
		}
		err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, builtGonePrefix+strconv.FormatInt(service, 10))
			return err
		})
		if err != nil {
			failed(service, err)
		}
	}
}
