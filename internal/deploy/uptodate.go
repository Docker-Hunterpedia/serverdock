package deploy

import (
	"bytes"
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// UpToDate reports whether a deploy of the service now would run what its live version already
// runs: the newest deploy succeeded and is the live one, and no setting a deploy takes has
// changed since. It does not look at the containers, and it does not ask a registry whether the
// tag now names another image.
func UpToDate(ctx context.Context, db *store.Store, ref string) (bool, error) {
	d := &svcDeps{}
	r, err := d.load(ctx, db.R, ref)
	if err != nil {
		return false, err
	}
	if !r.activeDeploy.Valid || r.last.status.String != "succeeded" || r.last.number != r.activeNumber || r.attention.String != "" {
		return false, nil
	}
	live, err := ParseSnapshot(r.activeSnap.String)
	if err != nil {
		return false, nil // cannot be compared: deploy
	}
	f, err := loadFrozen(ctx, db.R, r.id)
	if err != nil {
		return false, err
	}
	if f.refuseLost() != nil {
		return false, nil // the deploy says why
	}
	// What a deploy finds out or is told, and not a setting of the service.
	live.ImageID, live.RepoDigest, live.Commit, live.PinDigest, live.FromRef = "", "", "", "", ""
	live.Switch, live.MajorOK = nil, false
	want, err := d.snapshotOf(r, r.imageRef, f).Marshal()
	if err != nil {
		return false, nil
	}
	had, err := live.Marshal()
	if err != nil {
		return false, nil
	}
	return bytes.Equal(want, had), nil
}
