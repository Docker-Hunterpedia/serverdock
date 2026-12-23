package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// MemberBindMessage is what a member is told where a bind mount stops them.
const MemberBindMessage = "This app uses a folder of the server: a new image needs an administrator. You can redeploy the version that is running."

// memberBind: beside a bind mount a member runs only the image the live version runs, and only
// once an administrator's deploy has put that image beside every one of the mounts.
func (d *svcDeps) memberBind(ctx context.Context, q queryer, c actions.Call, service int64, image, imageID string) error {
	if c.Actor.Role() != actions.RoleMember {
		return nil
	}
	var swap bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM service_volumes v JOIN services s ON s.id = v.service_id LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE v.service_id = ?1 AND v.kind = 'bind' AND v.detached_at IS NULL AND (d.id IS NULL OR json_extract(d.snapshot_json, '$.image_ref') <> ?2 OR (?3 <> '' AND d.image_id IS NOT ?3)
			OR NOT EXISTS (SELECT 1 FROM json_each(d.snapshot_json, '$.mounts') m WHERE json_extract(m.value, '$.kind') = 'bind'
				AND json_extract(m.value, '$.source') = v.host_path AND json_extract(m.value, '$.target') = v.target)))`, service, image, imageID).Scan(&swap); err != nil {
		return err
	}
	if swap {
		return d.bindPerson(c)
	}
	return nil
}
