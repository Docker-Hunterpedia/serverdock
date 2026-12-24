package deploy

import (
	"context"
	"database/sql"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// A switch of a database's data brings back that volume's own access rules: with
// "host all all all trust" in them the password is set and tried inside a helper, which has its
// own rules, and the real server then lets anyone in (plan 0042, D).

// checkOpen signs in to the database with a wrong password, after the commit of a deploy that
// switched its data, or of any deploy while services.database_open is set. It sets or clears
// that column and fails nothing: the data is already in place.
func (rn *run) checkOpen(ctx context.Context) {
	engine := rn.gate.engine // set for a database of this server only
	password := map[string]string{"postgres": "POSTGRES_PASSWORD", "mysql": "MYSQL_PASSWORD", "redis": "REDIS_PASSWORD"}[engine]
	if password == "" {
		return
	}
	var flagged bool
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT database_open FROM services WHERE id = ?`, rn.svc.id).Scan(&flagged); err != nil {
		return
	}
	if rn.snap.Switch == nil && !flagged {
		return
	}
	var env []string
	for _, v := range rn.input.Env {
		switch v.Name {
		case password:
			env = append(env, v.Name+"=not-"+v.Value)
		case "POSTGRES_USER", "POSTGRES_DB", "MYSQL_USER", "MYSQL_DATABASE", "MYSQL_ROOT_PASSWORD":
			env = append(env, v.Name+"="+v.Value)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := rn.r.cfg.Ops.DBCheck(cctx, agentops.DBCheckArgs{Container: rn.cid, Service: rn.svc.id, Engine: engine, Env: agentops.Hide(env)})
	switch {
	case err != nil:
		rn.warn("whether the database refuses a wrong password could not be checked")
	default:
		if res.OK {
			rn.r.cfg.Log.Warn("a database accepts a wrong password over the network", "service", rn.svc.id)
		}
		rn.soft("the service's database_open flag", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE services SET database_open = ? WHERE id = ?`, res.OK, rn.svc.id)
			return err
		})
		// Such a database is never reachable from outside (plan 0043).
		if routes, ok := rn.r.cfg.Routes.(interface{ DatabasesChanged(context.Context) }); ok && res.OK {
			routes.DatabasesChanged(cctx)
		}
	}
}
