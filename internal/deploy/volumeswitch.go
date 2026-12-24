package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// SwitchSnapshot is the snapshot of the data deploy that puts another part of a volume in use
// (plan 0042): the live version's image with the service's present settings, stop-first.
// deploy is the live deploy it was made from.
func SwitchSnapshot(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, service int64, sw DataSwitch) (raw []byte, deploy int64, err error) {
	var strategy, snapshot string
	var imageID, digest sql.NullString
	err = q.QueryRowContext(ctx, `SELECT s.strategy, d.id, d.snapshot_json, d.image_id, d.repo_digest FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).
		Scan(&strategy, &deploy, &snapshot, &imageID, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, actions.Conflict("the app has no live version: deploy it first")
	}
	if err != nil {
		return nil, 0, err
	}
	snap, err := pinned(snapshot, imageID, digest)
	if err != nil {
		return nil, 0, err
	}
	f, err := loadFrozen(ctx, q, service)
	if err != nil {
		return nil, 0, err
	}
	if err := f.refuseLost(); err != nil {
		return nil, 0, err
	}
	f.apply(&snap, strategy, false)
	snap.Strategy = jobs.StrategyStopFirst
	found := false
	for i := range snap.Mounts {
		if m := &snap.Mounts[i]; m.Kind == policy.MountVolume && m.Source == sw.Volume {
			m.Part, found = sw.ToPart, true
		}
	}
	if !found {
		return nil, 0, actions.Conflict("the app no longer mounts that volume")
	}
	snap.Switch = &sw
	if err := snap.Validate(); err != nil {
		return nil, 0, actions.InvalidInput("%v", err)
	}
	raw, err = snap.Marshal()
	return raw, deploy, err
}
