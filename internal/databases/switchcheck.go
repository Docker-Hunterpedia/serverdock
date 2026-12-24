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

// CheckVersion keeps a managed database from starting with an image of another major version
// than its data (plan 0042, D): MySQL would convert the files for good, the others would not
// start. It runs when a deploy is queued and again when it runs. The data is that of the
// present volume, or, for a deploy that switches, of the volume it goes to. Where a version is
// not known the deploy is allowed. A service that is no database passes.
func CheckVersion(ctx context.Context, q Querier, service int64, snap deploy.Snapshot) error {
	var engine string
	var recorded sql.NullString
	err := q.QueryRowContext(ctx, `SELECT engine, engine_version FROM databases WHERE service_id = ?`, service).Scan(&engine, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	data := recorded.String
	if sw := snap.Switch; sw != nil {
		if sw.FromVersion != "" && data != "" && sw.FromVersion != data {
			return actions.Conflict("the database changed since this was queued: start it again")
		}
		if sw.ToVersion != "" {
			data = sw.ToVersion
		} else {
			var spare sql.NullString
			err := q.QueryRowContext(ctx, `SELECT engine_version FROM spare_volumes WHERE service_id = ? AND volume = ? AND part = ?`, service, sw.Volume, sw.ToPart).Scan(&spare)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if spare.String != "" {
				data = spare.String
			}
		}
	}
	image, known := ImageVersion(engine, snap.ImageRef)
	if !known || data == "" || image == data {
		return nil
	}
	return actions.Conflict("the data of this database is of version %s and the image is of version %s: only an upgrade or its undo changes the version, which move the data too", data, image)
}
