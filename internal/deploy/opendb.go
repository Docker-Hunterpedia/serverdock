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

// AttentionDatabaseOpen is services.needs_attention of a database that was seen to accept a
// wrong password over the network.
const AttentionDatabaseOpen = "database_open"

// checkOpen signs in to the database with a wrong password, after the commit of a deploy that
// switched its data, or of any deploy while it is flagged. It flags or unflags the service and
// fails nothing: the data is already in place.
func (rn *run) checkOpen(ctx context.Context) {
	engine := rn.gate.engine // set for a database of this server only
	password := map[string]string{"postgres": "POSTGRES_PASSWORD", "mysql": "MYSQL_PASSWORD", "redis": "REDIS_PASSWORD"}[engine]
	if password == "" {
		return
	}
	var attention string
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, rn.svc.id).Scan(&attention); err != nil {
		return
	}
	if rn.snap.Switch == nil && attention != AttentionDatabaseOpen {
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
	case res.OK:
		rn.r.cfg.Log.Warn("a database accepts a wrong password over the network", "service", rn.svc.id)
		rn.soft("the service's attention flag", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = ? AND needs_attention IS NULL`, AttentionDatabaseOpen, rn.svc.id)
			return err
		})
	default:
		rn.soft("the service's attention flag", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, rn.svc.id, AttentionDatabaseOpen)
			return err
		})
	}
}
