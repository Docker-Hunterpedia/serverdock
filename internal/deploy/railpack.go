package deploy

// Railpack (plan 0045, 45-D): what switching a service's build method changes besides the
// build itself.

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// addPort gives a service that now builds with Railpack the plain variable PORT with its
// container port, unless it has a PORT: Railpack's images listen where it says. It returns
// the port it added, 0 when nothing was written.
func addPort(ctx context.Context, tx *sql.Tx, box *secretbox.Box, service int64, actor actions.Actor, stamp string) (int, error) {
	var port, current sql.NullInt64
	var lost bool
	if err := tx.QueryRowContext(ctx, `SELECT container_port, env_version_id, env_lost FROM services WHERE id = ?`, service).Scan(&port, &current, &lost); err != nil {
		return 0, err
	}
	// Variables lost with the key are entered again by a person: nothing is written over them.
	if port.Int64 == 0 || lost {
		return 0, nil
	}
	var vars []envDocVar
	if current.Valid {
		_, doc, err := openEnvVersion(ctx, tx, box, service, current.Int64)
		if errors.Is(err, errEnvGone) {
			return 0, nil
		}
		if err != nil {
			return 0, errEnvUnreadable()
		}
		vars = doc.Vars
	}
	if len(vars) >= policy.MaxEnvVars || slices.ContainsFunc(vars, func(v envDocVar) bool { return v.Name == "PORT" }) {
		return 0, nil
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM service_env_versions WHERE service_id = ?`, service).Scan(&version); err != nil {
		return 0, err
	}
	vars = append(vars, envDocVar{Name: "PORT", Value: strconv.FormatInt(port.Int64, 10)})
	id, err := insertEnvVersion(ctx, tx, box, service, version, vars, actor, stamp)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = ?, updated_at = ? WHERE id = ?`, id, stamp, service); err != nil {
		return 0, err
	}
	return int(port.Int64), pruneEnvVersions(ctx, tx, service, id)
}
