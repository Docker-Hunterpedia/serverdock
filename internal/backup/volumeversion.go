package backup

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// versionOps is what VolumeVersion asks the local agent.
type versionOps interface {
	VolumeVersion(ctx context.Context, a agentops.VolumeVersionArgs) (agentops.VolumeVersionResult, error)
	ImageInspect(ctx context.Context, refOrID string, byID bool) (agentops.ImageInfo, error)
}

// VolumeVersion is the major version of the data in a volume of a database (Docker's name of
// it), as databases.engine_version holds it, and "" when it cannot be told or the service is no
// database (plan 0042, D). The files in the volume say it. containerImage is the image of a
// container that uses the volume, "" when none does: where the files say nothing, that image
// does.
func (d *Deps) VolumeVersion(ctx context.Context, service int64, volume, containerImage string) (string, error) {
	var engine string
	var recorded, liveImage sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT x.engine, x.engine_version, (SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = x.service_id)
		FROM databases x WHERE x.service_id = ?`, service).Scan(&engine, &recorded, &liveImage)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	versions := databases.Versions(engine)
	if len(versions) < 2 { // nothing to mistake it for
		if len(versions) == 1 {
			return versions[0].Version, nil
		}
		return "", nil
	}
	ops, ok := d.Ops.(versionOps)
	if !ok {
		return "", errors.New("the local agent is not available")
	}
	mount := recorded.String
	if mount == "" {
		mount = versions[0].Version
	}
	image := containerImage
	if image == "" {
		image = liveImage.String
	}
	res, err := ops.VolumeVersion(ctx, agentops.VolumeVersionArgs{Service: service, Volume: volume, Image: image, Engine: engine, Version: mount})
	if err != nil {
		return "", err
	}
	if v, ok := databases.ConfigVersion(engine, map[string]string{engine: res.Version}); ok {
		return v, nil
	}
	if containerImage == "" {
		return "", nil
	}
	info, err := ops.ImageInspect(ctx, containerImage, true)
	if err != nil {
		return "", err
	}
	v, _ := databases.ConfigVersion(engine, info.Engines)
	return v, nil
}
