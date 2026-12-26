package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// services.set_command (plan 0008 D8a): the argv a service runs instead of its
// image's command. It is saved on the service and frozen into the snapshot at
// enqueue, like the limits; it applies at the next deploy. $(NAME) references are
// checked for shape here and against the service's variables at the check stage.

// SetCommandIn is the input of services.set_command.
type SetCommandIn struct {
	Service string   `json:"service" doc:"<project>/<service>"`
	Command []string `json:"command" doc:"the argv, one string per argument, never run through a shell (at most 64 arguments). $(NAME) is replaced at container create with the value of the service's variable NAME; $$( writes a literal $(. An empty list goes back to the image's own command"`
}

// Validate implements actions.Validator.
func (in SetCommandIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return policy.ValidateCommand(in.Command)
}

func (d *svcDeps) setCommand(ctx context.Context, c actions.Call, in SetCommandIn) (ServiceChangeOut, error) {
	var val sql.NullString
	if len(in.Command) > 0 {
		b, err := json.Marshal(in.Command)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		val = sql.NullString{String: string(b), Valid: true}
	}
	var id int64
	var before savedSettings
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		var now sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT command_json FROM services WHERE id = ?`, cur.id).Scan(&now); err != nil {
			return err
		}
		if now != val { // Compose sends every command again, changed or not
			// Plan 0042: the command of a database holds how it asks for its password.
			if engine, err := databaseEngine(ctx, tx, cur.id); err != nil {
				return err
			} else if engine != "" && (engine != "redis" || !slices.Equal(in.Command, RedisCommand)) {
				return actions.Conflict("the command of a managed database cannot be changed")
			}
			if err := d.bindGate(ctx, tx, c, cur.id); err != nil { // a command can read the host's files too
				return err
			}
			if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
				return err
			}
			if err := refuseStatic(ctx, tx, cur.id); err != nil {
				return err
			}
		}
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		_, err = tx.ExecContext(ctx, `UPDATE services SET command_json = ?, updated_at = ? WHERE id = ?`, val, d.stamp(), cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, err := d.out(ctx, row)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: d.savedNotice(ctx, id, before, "Saved. Deploy to apply.")}, nil
}

func registerSetCommand(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetCommandIn, ServiceChangeOut]{
		Name: "services.set_command", Summary: "Set the command a service runs instead of its image's own (an argv list, never a shell). $(NAME) references one of the service's variables and is filled in at container create. Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in SetCommandIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetCommandIn) (ServiceChangeOut, error) {
			return d.setCommand(ctx, c, in)
		},
	})
}
