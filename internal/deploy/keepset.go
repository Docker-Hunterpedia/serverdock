package deploy

import (
	"context"
	"database/sql"
	"slices"
	"sort"
)

// The keep set (plan 0019 D3, R5): the one place that decides which images ServerDock
// keeps. cleanup.preview, cleanup.run, services.versions and the disk-use split of
// "App images ServerDock pulled" all call keepSet. Nothing else computes a keep rule.

// KeepWhy says why an image is kept and by which services.
type KeepWhy struct {
	// Live: the image of some service's live deploy.
	Live bool
	// InUse: the image of a deploy that is queued or running (for a queued rollback or
	// redeploy whose image_id is still NULL, the image its snapshot names).
	InUse bool
	// LiveFor are the services whose live version it is.
	LiveFor []int64
	// Volume: an app image that a kept volume's data was written by (plan 0042).
	Volume bool
	// Upload are the services built from uploads only whose newest build it is.
	Upload []int64
	// Window are the services whose newest versions (their Versions kept setting) hold it.
	Window []int64
}

// KeepSet maps an image id to why it is kept. An image that is absent is kept by nobody.
type KeepSet map[string]*KeepWhy

func (k KeepSet) at(id string) *KeepWhy {
	w := k[id]
	if w == nil {
		w = &KeepWhy{}
		k[id] = w
	}
	return w
}

// Kept reports whether any service keeps the image, for any reason.
func (k KeepSet) Kept(id string) bool { _, ok := k[id]; return ok }

// keepQuerier is the read side of the database (*sql.DB, *sql.Tx).
type keepQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// localServicesSQL selects the services of this server's projects: the keep set protects this
// server's images only (remote servers are not cleaned up in M10b, plan 0031 D6).
const localServicesSQL = `(SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.server_name IS NULL)`

// keepWindowSQL ranks each service's versions (one image is one version, named by its
// newest committed deploy) and leaves out the live one and the images already marked
// removed. The caller keeps rn <= keep_versions.
func keepWindowSQL(sel string) string {
	return `WITH v AS (SELECT d.service_id, d.image_id, MAX(d.number) AS last FROM deploys d
		WHERE d.committed_at IS NOT NULL AND d.image_id IS NOT NULL AND d.image_removed_at IS NULL
		AND d.service_id IN ` + sel + `
		GROUP BY d.service_id, d.image_id),
	r AS (SELECT v.*, ROW_NUMBER() OVER (PARTITION BY v.service_id ORDER BY v.last DESC) AS rn
		FROM v JOIN services s ON s.id = v.service_id
		WHERE v.image_id IS NOT (SELECT image_id FROM deploys WHERE id = s.active_deploy_id))
	SELECT r.image_id, r.service_id FROM r JOIN services s ON s.id = r.service_id WHERE r.rn <= s.keep_versions`
}

// keepSet runs the keep queries once, for this server's images. It reads only.
func keepSet(ctx context.Context, q keepQuerier) (KeepSet, error) {
	return keepSetOf(ctx, q, localServicesSQL)
}

// keepSetOf is the keep set of the services sel selects, a parenthesised SQL list that holds
// no input: this server's, or one service of an enrolled server by its number.
func keepSetOf(ctx context.Context, q keepQuerier, sel string) (KeepSet, error) {
	ks := KeepSet{}
	// Live versions, and the one a move keeps for the way back (plan 0046).
	if err := scanPairs(ctx, q, `SELECT d.image_id, s.id FROM services s JOIN deploys d ON d.id = COALESCE(s.active_deploy_id, `+keptVersion("s.id")+`) WHERE d.image_id IS NOT NULL AND s.id IN `+sel,
		func(id string, svc int64) {
			w := ks.at(id)
			w.Live = true
			w.LiveFor = append(w.LiveFor, svc)
		}); err != nil {
		return nil, err
	}
	// In use: any queued or running deploy of any service, by its recorded image or, while
	// that is still NULL, by the image its snapshot names.
	if err := scanPairs(ctx, q, `SELECT img, service_id FROM (
			SELECT image_id AS img, service_id FROM deploys WHERE status IN ('queued', 'running') AND image_id IS NOT NULL
			UNION SELECT json_extract(snapshot_json, '$.image_id'), service_id FROM deploys WHERE status IN ('queued', 'running'))
		WHERE img IS NOT NULL AND service_id IN `+sel, func(id string, _ int64) { ks.at(id).InUse = true }); err != nil {
		return nil, err
	}
	// The image that goes with a kept volume: the way back needs both.
	// from_image is a reference: the id is that of the newest live version that had it.
	if err := scanPairs(ctx, q, `SELECT d.image_id, w.service_id FROM volume_switches w
			JOIN spare_volumes x ON x.service_id = w.service_id AND x.volume = w.volume AND x.part = w.from_part
			JOIN deploys d ON d.id = (SELECT id FROM deploys WHERE service_id = w.service_id AND committed_at IS NOT NULL AND image_id IS NOT NULL
				AND json_extract(snapshot_json, '$.image_ref') = w.from_image ORDER BY id DESC LIMIT 1)
			WHERE w.from_image <> '' AND w.service_id IN `+sel, func(id string, _ int64) { ks.at(id).Volume = true }); err != nil {
		return nil, err
	}
	// An app without a Git source cannot build again, the uploaded folder being gone: its
	// newest build's image is kept, live or not. It is what Deploy runs (deployUpload).
	if err := scanPairs(ctx, q, `SELECT image_id, service_id FROM builds b WHERE source = 'upload' AND image_id IS NOT NULL
			AND number = (SELECT MAX(number) FROM builds WHERE service_id = b.service_id AND source = 'upload' AND status = 'succeeded' AND image_tag IS NOT NULL AND image_id IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM git_sources g WHERE g.service_id = b.service_id)
			AND service_id IN `+sel, func(id string, svc int64) {
		w := ks.at(id)
		w.Upload = append(w.Upload, svc)
	}); err != nil {
		return nil, err
	}
	// Each service's window of newest versions.
	if err := scanPairs(ctx, q, keepWindowSQL(sel), func(id string, svc int64) {
		w := ks.at(id)
		w.Window = append(w.Window, svc)
	}); err != nil {
		return nil, err
	}
	for _, w := range ks {
		slices.Sort(w.Upload)
		sort.Slice(w.Window, func(i, j int) bool { return w.Window[i] < w.Window[j] })
		sort.Slice(w.LiveFor, func(i, j int) bool { return w.LiveFor[i] < w.LiveFor[j] })
	}
	return ks, nil
}

func scanPairs(ctx context.Context, q keepQuerier, query string, fn func(id string, svc int64)) error {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var svc int64
		if err := rows.Scan(&id, &svc); err != nil {
			return err
		}
		fn(id, svc)
	}
	return rows.Err()
}
