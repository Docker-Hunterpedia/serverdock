package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// PoolerAuthFile is where a connection pooler keeps the SCRAM secret it copied from its
// database (plan 0042). A clone never takes it: it belongs to the original's password.
const PoolerAuthFile = "/etc/pgbouncer/userlist.txt"

// Current reads the variables and the config files a service's next deploy would use (not the
// live ones: see Live), by name and by path. Both hold secrets: nothing of them is logged or
// returned to a caller.
func Current(ctx context.Context, db *store.Store, box *secretbox.Box, service int64) (env, files map[string]string, err error) {
	var envID, fileID sql.NullInt64
	if err := db.R.QueryRowContext(ctx, `SELECT env_version_id, file_version_id FROM services WHERE id = ?`, service).Scan(&envID, &fileID); err != nil {
		return nil, nil, err
	}
	env, files = map[string]string{}, map[string]string{}
	if envID.Valid {
		_, doc, err := openEnvVersion(ctx, db.R, box, service, envID.Int64)
		if err != nil {
			return nil, nil, err
		}
		for _, v := range doc.Vars {
			env[v.Name] = v.Value
		}
	}
	if fileID.Valid {
		_, doc, err := openFileVersion(ctx, db.R, box, service, fileID.Int64)
		if err != nil {
			return nil, nil, err
		}
		for _, f := range doc {
			files[f.Path] = f.Content
		}
	}
	return env, files, nil
}

// LiveFiles reads the config files the live deploy of a service runs with, by path; none when
// no version is live. They hold secrets, as Current's.
func LiveFiles(ctx context.Context, db *store.Store, box *secretbox.Box, service int64) (map[string]string, error) {
	var version int64
	err := db.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(d.snapshot_json, '$.file_version_id'), 0) FROM services s
		JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && version == 0) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	_, doc, err := openFileVersion(ctx, db.R, box, service, version)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, f := range doc {
		files[f.Path] = f.Content
	}
	return files, nil
}

// EnvOfDeploy is the variables one deploy of a service froze.
func EnvOfDeploy(ctx context.Context, db *store.Store, box *secretbox.Box, service, deploy int64) (map[string]string, error) {
	var version int64
	err := db.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(snapshot_json, '$.env_version_id'), 0) FROM deploys WHERE id = ? AND service_id = ?`, deploy, service).Scan(&version)
	env := map[string]string{}
	if err != nil || version == 0 {
		return env, err
	}
	_, doc, err := openEnvVersion(ctx, db.R, box, service, version)
	if err != nil {
		return nil, err
	}
	for _, v := range doc.Vars {
		env[v.Name] = v.Value
	}
	return env, nil
}
