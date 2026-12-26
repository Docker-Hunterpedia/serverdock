package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// A switch of a database's data brings back that volume's own access rules: with
// "host all all all trust" in them the password is set and tried inside a helper, which has its
// own rules, and the real server then lets anyone in (plan 0042, D).

// checkOpen signs in to the database with a wrong password, after the commit of a deploy that
// switched its data, of any deploy of a recorded database that was never answered, or of any
// deploy while services.database_open is set. It sets or clears that column and fails nothing:
// the data is already in place.
func (rn *run) checkOpen(ctx context.Context) {
	engine := rn.gate.engine // set for a database of this server only
	env := wrongPassword(engine, rn.input.Env)
	if env == nil {
		return
	}
	var flagged, unchecked bool
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.database_open, EXISTS(SELECT 1 FROM databases x WHERE x.service_id = s.id AND x.open_unchecked)
		FROM services s WHERE s.id = ?`, rn.svc.id).Scan(&flagged, &unchecked); err != nil {
		return
	}
	if rn.snap.Switch == nil && !flagged && !unchecked {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := rn.r.cfg.Ops.DBCheck(cctx, agentops.DBCheckArgs{Container: rn.cid, Service: rn.svc.id, Engine: engine, Env: agentops.Hide(env)})
	switch {
	case err != nil:
		rn.warn("whether the database refuses a wrong password could not be checked")
		// Other data was put in place and nobody knows: it is tried again until answered.
		rn.soft("that the database still has to be checked", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE databases SET open_unchecked = 1 WHERE service_id = ?`, rn.svc.id)
			return err
		})
	default:
		if res.OK {
			rn.r.cfg.Log.Warn("a database accepts a wrong password over the network", "service", rn.svc.id)
		}
		rn.soft("the service's database_open flag", func(ctx context.Context, tx *sql.Tx) error {
			return answered(ctx, tx, rn.svc.id, res.OK)
		})
		// Such a database is never reachable from outside (plan 0043).
		if routes, ok := rn.r.cfg.Routes.(interface{ DatabasesChanged(context.Context) }); ok && res.OK {
			routes.DatabasesChanged(cctx)
		}
	}
}

// wrongPassword is the environment of a sign-in that must fail: the database's own, with the
// password changed. nil: not an engine this check knows, or no password.
func wrongPassword(engine string, vars []policy.EnvVar) []string {
	password := map[string]string{"postgres": "POSTGRES_PASSWORD", "mysql": "MYSQL_PASSWORD", "redis": "REDIS_PASSWORD"}[engine]
	var env []string
	found := false
	for _, v := range vars {
		switch v.Name {
		case password:
			env, found = append(env, v.Name+"=not-"+v.Value), true
		case "POSTGRES_USER", "POSTGRES_DB", "MYSQL_USER", "MYSQL_DATABASE", "MYSQL_ROOT_PASSWORD":
			env = append(env, v.Name+"="+v.Value)
		}
	}
	if !found {
		return nil
	}
	return env
}

// answered records what a wrong password got.
func answered(ctx context.Context, tx *sql.Tx, service int64, open bool) error {
	if _, err := tx.ExecContext(ctx, `UPDATE databases SET open_unchecked = 0 WHERE service_id = ?`, service); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE services SET database_open = ? WHERE id = ?`, open, service)
	return err
}

// ErrNoPasswordToTry: the settings have no password, so no wrong one can be made.
var ErrNoPasswordToTry = errors.New("this database has no password to try")

// ErrDatabaseNotRunning: there is no live container to sign in to.
var ErrDatabaseNotRunning = errors.New("the database is not running")

// DatabaseOpen signs in to a running database with a wrong password, records the answer and
// returns it (plan 0044: a database that is recorded while it runs is looked at then).
func (r *Runner) DatabaseOpen(ctx context.Context, service int64) (bool, error) {
	var deploy, env int64
	var engine string
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT d.id, ifnull(json_extract(d.snapshot_json, '$.env_version_id'), 0), x.engine
		FROM services s JOIN deploys d ON d.id = s.active_deploy_id JOIN databases x ON x.service_id = s.id WHERE s.id = ?`, service).Scan(&deploy, &env, &engine)
	if errors.Is(err, sql.ErrNoRows) || err == nil && env == 0 {
		return false, ErrDatabaseNotRunning
	}
	if err != nil {
		return false, err
	}
	_, doc, err := openEnvVersion(ctx, r.cfg.DB.R, r.cfg.Box, service, env)
	if err != nil {
		return false, err
	}
	vars := make([]policy.EnvVar, len(doc.Vars))
	for i, v := range doc.Vars {
		vars[i] = policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
	}
	wrong := wrongPassword(engine, vars)
	if wrong == nil {
		return false, ErrNoPasswordToTry
	}
	containers, err := r.liveVersion(ctx, service, deploy)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(containers, func(c liveContainer) bool { return c.Process == "" && c.Running })
	if i < 0 {
		return false, ErrDatabaseNotRunning
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := r.cfg.Ops.DBCheck(cctx, agentops.DBCheckArgs{Container: containers[i].ID, Service: service, Engine: engine, Env: agentops.Hide(wrong)})
	if err != nil {
		return false, err
	}
	return res.OK, r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		return answered(ctx, tx, service, res.OK)
	})
}
