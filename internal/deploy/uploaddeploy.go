package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// An app without a Git source whose image was built here from an uploaded folder (plan
// 0044, C) has nothing a plain deploy could pull: it runs the image of its newest
// successful upload build again, pinned to the image id.

// ImageLooker says whether this server still has an image (*agentops.Client).
type ImageLooker interface {
	ImageInspect(ctx context.Context, refOrID string, byID bool) (agentops.ImageInfo, error)
}

const uploadAgain = "run `serverdock up` again"

func (d *svcDeps) deployUpload(ctx context.Context, c actions.Call, r svcRow) (DeployOut, error) {
	var tag, image string
	var config, pending sql.NullInt64
	err := d.DB.R.QueryRowContext(ctx, `SELECT b.image_tag, b.image_id, b.config_file_id, p.number FROM builds b
		LEFT JOIN deploys p ON p.id = b.deploy_id AND p.status IN ('queued', 'running')
		WHERE b.service_id = ? AND b.source = 'upload' AND b.status = 'succeeded' AND b.image_tag IS NOT NULL AND b.image_id IS NOT NULL
		ORDER BY b.number DESC LIMIT 1`, r.id).Scan(&tag, &image, &config, &pending)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return DeployOut{}, actions.Conflict("no build of an upload has succeeded yet: %s", uploadAgain)
	case err != nil:
		return DeployOut{}, err
	case pending.Valid:
		// A second deploy would only replace the one that is on its way.
		return DeployOut{}, actions.Conflict("deploy #%d of that upload is already on its way", pending.Int64)
	}
	if d.Images != nil {
		if _, err := d.Images.ImageInspect(ctx, image, true); err != nil {
			var oe *agent.OpError
			if errors.As(err, &oe) && oe.Code == agent.CodeNotFound {
				return DeployOut{}, actions.Conflict("the image of the newest upload is no longer on this server: %s", uploadAgain)
			}
			return DeployOut{}, actions.Unavailable("Docker could not look for the image; try again")
		}
	}
	f, err := loadFrozen(ctx, d.DB.R, r.id)
	if err != nil {
		return DeployOut{}, err
	}
	if err := f.refuseLost(); err != nil {
		return DeployOut{}, err
	}
	snap := d.snapshotOf(r, tag, f)
	snap.ImageID = image
	if config.Valid && f.configOn(true) {
		if err := d.applyFile(ctx, r.id, config.Int64, &snap, f, false); err != nil {
			return DeployOut{}, err
		}
	}
	if err := snap.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	return d.queueFrom(ctx, c, r, "deploy", 0, snap, f, true, func(ctx context.Context, tx *sql.Tx, _ frozen) error {
		// The newest build may never have been live (its deploy failed): putting it beside a
		// folder of the server is then a new program there, not a redeploy (bindGate).
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ? AND d.image_id = ?)`,
			r.id, image).Scan(&live); err != nil {
			return err
		}
		if !live {
			if err := d.bindGate(ctx, tx, c, r.id); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ? AND image_ref = ?`, tag, d.stamp(), r.id, r.imageRef)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return actions.Conflict("the service's image was changed while this deploy was being queued; try again")
		}
		return nil
	})
}
