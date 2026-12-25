package previews

// Each preview keeps one version of what was built for it (plan 0045, "Images and disk"):
// after a deploy, good or not, the other built images of the service go, and before a
// service is deleted all of them do. Only images of builds are touched, and none that
// another service also uses. A preview on an enrolled server has none yet: it builds
// nothing there.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// dropImages removes built images of a preview's service: all, or those that neither run nor
// are about to.
func (p *Previews) dropImages(ctx context.Context, service int64, all bool) error {
	if p.RemoveImage == nil {
		return nil
	}
	o, err := p.previewOf(ctx, service)
	if err != nil || o == nil || o.server != "" {
		return err
	}
	rows, err := p.DB.R.QueryContext(ctx, `SELECT DISTINCT b.image_id FROM builds b
		WHERE b.service_id = ?1 AND b.image_id IS NOT NULL AND b.status NOT IN ('queued', 'running')
		AND (?2 OR b.image_id NOT IN (
			SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?1 AND d.image_id IS NOT NULL
			UNION SELECT image_id FROM deploys WHERE service_id = ?1 AND status IN ('queued', 'running') AND image_id IS NOT NULL))
		AND NOT EXISTS (SELECT 1 FROM builds x WHERE x.image_id = b.image_id AND x.service_id <> ?1)
		AND NOT EXISTS (SELECT 1 FROM deploys x WHERE x.image_id = b.image_id AND x.service_id <> ?1 AND x.image_removed_at IS NULL)
		AND NOT EXISTS (SELECT 1 FROM deploys x WHERE x.image_id = b.image_id AND x.service_id = ?1 AND x.image_removed_at IS NOT NULL)`, service, all)
	if err != nil {
		return err
	}
	var images []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		images = append(images, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var failed error
	for _, id := range images {
		if err := p.RemoveImage(ctx, id); err != nil {
			failed = err
			continue
		}
		if err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE deploys SET image_removed_at = ? WHERE service_id = ? AND image_id = ?`, p.now().Unix(), service, id)
			return err
		}); err != nil {
			failed = err
		}
	}
	return failed
}

// oldImages is dropImages where nothing takes the error: the next deploy or daily run
// tries again.
func (p *Previews) oldImages(ctx context.Context, service int64) {
	if err := p.dropImages(ctx, service, false); err != nil {
		p.log().Warn("an old image of a preview could not be removed", "service", service, "err", agent.CleanText(err.Error(), 200))
	}
}
