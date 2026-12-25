package deploy

// Railpack (plan 0045, 45-D): what switching a service's build method changes besides the
// build itself.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// portDrift says that the plain variable PORT of a Railpack app differs from port, the port
// its deploy asks (0: the service's own), or "". The app listens where PORT says. Only a
// number is repeated; anything else, and whatever cannot be read, says nothing.
func portDrift(ctx context.Context, q queryer, box *secretbox.Box, service int64, port int) string {
	var saved, version sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT s.container_port, s.env_version_id FROM services s
		JOIN git_sources g ON g.service_id = s.id WHERE s.id = ? AND g.method = 'railpack'`, service).Scan(&saved, &version); err != nil || !version.Valid {
		return ""
	}
	if port == 0 {
		port = int(saved.Int64)
	}
	_, doc, err := openEnvVersion(ctx, q, box, service, version.Int64)
	if err != nil || port == 0 {
		return ""
	}
	for _, v := range doc.Vars {
		if n, err := strconv.Atoi(v.Value); v.Name == "PORT" && !v.Secret && err == nil && n != port {
			return fmt.Sprintf("PORT is %d, but the app's port is %d", n, port)
		}
	}
	return ""
}
