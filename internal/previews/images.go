package previews

// Each preview keeps one version of what was built for it (plan 0045, "Images and disk"):
// after a deploy, good or not, the other built images of the service go, and before a
// service is deleted all of them do. Images go by the names this service's builds gave them,
// never by id: the same content built twice is one image with two names, which Docker does
// not remove by id, and an image another service also uses keeps that service's name. A
// preview on an enrolled server has none yet: it builds nothing there.

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Images is what removing a preview's images needs of this server's Docker.
type Images interface {
	ImageIDOfTag(ctx context.Context, tag string) (string, error)
	ImageUntag(ctx context.Context, tag string) error
	ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error)
}

// dropImages removes built images of a preview's service: all, or those that neither run nor
// are about to.
func (p *Previews) dropImages(ctx context.Context, service int64, all bool) error {
	if p.Images == nil {
		return nil
	}
	o, err := p.previewOf(ctx, service)
	if err != nil || o == nil || o.server != "" {
		return err
	}
	rows, err := p.DB.R.QueryContext(ctx, `SELECT b.image_tag, b.image_id FROM builds b
		WHERE b.service_id = ?1 AND b.image_tag IS NOT NULL AND b.image_id IS NOT NULL AND b.status NOT IN ('queued', 'running')
		AND (?2 OR b.image_id NOT IN (
			SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?1 AND d.image_id IS NOT NULL
			UNION SELECT image_id FROM deploys WHERE service_id = ?1 AND status IN ('queued', 'running') AND image_id IS NOT NULL))
		AND NOT EXISTS (SELECT 1 FROM deploys x WHERE x.image_id = b.image_id AND x.service_id = ?1 AND x.image_removed_at IS NOT NULL)
		ORDER BY b.id`, service, all)
	if err != nil {
		return err
	}
	var images [][2]string
	for rows.Next() {
		var one [2]string
		if err := rows.Scan(&one[0], &one[1]); err != nil {
			rows.Close()
			return err
		}
		images = append(images, one)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var failed error
	for _, one := range images {
		if err := p.dropImage(ctx, service, one[0], one[1], all); err != nil {
			failed = err
		}
	}
	return failed
}

// dropImage removes one name, and records the image as removed only once it is gone.
func (p *Previews) dropImage(ctx context.Context, service int64, tag, id string, deleting bool) error {
	now, err := p.Images.ImageIDOfTag(ctx, tag)
	if err == nil && now == id { // a name that moved to another image is not this build's
		err = p.Images.ImageUntag(ctx, tag)
	}
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
	case errors.Is(err, dockerapi.ErrConflict) && deleting:
		// A container still uses it: the delete goes on, and the clean-up takes the image.
		return nil
	case err != nil:
		return err
	}
	if _, err := p.Images.ImageInspect(ctx, id); !errors.Is(err, dockerapi.ErrNotFound) {
		return err // still there under another name, or not known
	}
	return p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploys SET image_removed_at = ? WHERE service_id = ? AND image_id = ?`, p.now().Unix(), service, id)
		return err
	})
}

// oldImages is dropImages where nothing takes the error: the next deploy or daily run
// tries again.
func (p *Previews) oldImages(ctx context.Context, service int64) {
	if err := p.dropImages(ctx, service, false); err != nil {
		p.log().Warn("an old image of a preview could not be removed", "service", service, "err", agent.CleanText(err.Error(), 200))
	}
}
