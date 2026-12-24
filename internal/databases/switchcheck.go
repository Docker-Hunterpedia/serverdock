package databases

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Querier is the single-row read of *sql.DB and *sql.Tx.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// CheckVersion keeps a managed database from being queued with an image of another major
// version than its data (plan 0042, D): MySQL would convert the files for good, the others would
// not start. It goes by the image's tag, and allows what the tag does not say: CheckStartImage judges
// the image itself before anything is stopped. The data is that of the present volume, or, for a
// deploy that switches, of the volume it goes to. A service that is no database passes.
func CheckVersion(ctx context.Context, q Querier, service int64, snap deploy.Snapshot) error {
	engine, data, err := dataVersion(ctx, q, service, snap)
	if err != nil || data == "" {
		return err
	}
	if image, known := ImageVersion(engine, snap.ImageRef); known && image != data {
		return otherVersion(data, image)
	}
	return nil
}

// CheckStartImage is CheckVersion at run time, with the pulled image: what its own configuration
// says it runs holds, whatever it was called. An image that does not say is refused over data of
// a known version, unless it is the very image the database runs now.
func CheckStartImage(ctx context.Context, q Querier, service int64, snap deploy.Snapshot, img deploy.RunImage) error {
	if err := CheckVersion(ctx, q, service, snap); err != nil {
		return err
	}
	engine, data, err := dataVersion(ctx, q, service, snap)
	if err != nil || data == "" {
		return err
	}
	image, known := ConfigVersion(engine, img.Engines)
	if known {
		if image != data {
			return otherVersion(data, image)
		}
		return nil
	}
	var live sql.NullString
	err = q.QueryRowContext(ctx, `SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&live)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if live.String != "" && live.String == img.ID {
		return nil
	}
	return actions.Conflict("the image does not say which version of the database it runs, and the data is of version %s: use an official image of that version", data)
}

func otherVersion(data, image string) error {
	return actions.Conflict("the data of this database is of version %s and the image is of version %s: only an upgrade or its undo changes the version, which move the data too", data, image)
}

// dataVersion is the engine of a database and the version of the data the deploy would start on.
// Both are empty for a service that is no database, and the version where none is recorded.
func dataVersion(ctx context.Context, q Querier, service int64, snap deploy.Snapshot) (engine, data string, err error) {
	var recorded sql.NullString
	err = q.QueryRowContext(ctx, `SELECT engine, engine_version FROM databases WHERE service_id = ?`, service).Scan(&engine, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	data = recorded.String
	if sw := snap.Switch; sw != nil {
		if sw.FromVersion != "" && data != "" && sw.FromVersion != data {
			return "", "", actions.Conflict("the database changed since this was queued: start it again")
		}
		if sw.ToVersion != "" {
			data = sw.ToVersion
		} else {
			var spare sql.NullString
			err := q.QueryRowContext(ctx, `SELECT engine_version FROM spare_volumes WHERE service_id = ? AND volume = ? AND part = ?`, service, sw.Volume, sw.ToPart).Scan(&spare)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", "", err
			}
			if spare.String != "" {
				data = spare.String
			}
		}
	}
	return engine, data, nil
}
