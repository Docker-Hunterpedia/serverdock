package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// services.confirm_restored (plan 0046): a person says that the apps a state restore held may
// run here after all.

// maxConfirmRestored bounds one request.
const maxConfirmRestored = 200

// ConfirmRestoredIn names the apps.
type ConfirmRestoredIn struct {
	Services []string `json:"services" doc:"the apps to confirm, each <project>/<service>, at most 200"`
}

// Validate checks the names.
func (in ConfirmRestoredIn) Validate() error {
	if len(in.Services) == 0 || len(in.Services) > maxConfirmRestored {
		return errors.New("name between 1 and 200 apps")
	}
	for _, ref := range in.Services {
		if _, _, err := splitRef(ref); err != nil {
			return err
		}
	}
	return nil
}

// ConfirmRestoredOut is what was confirmed: the named apps that were held.
type ConfirmRestoredOut struct {
	Confirmed []string `json:"confirmed"`
}

func (d *svcDeps) confirmRestored(ctx context.Context, in ConfirmRestoredIn) (ConfirmRestoredOut, error) {
	out := ConfirmRestoredOut{Confirmed: []string{}}
	held := map[string]svcRow{}
	refs := slices.Compact(slices.Sorted(slices.Values(in.Services)))
	for _, ref := range refs {
		r, err := d.load(ctx, d.DB.R, ref)
		if err != nil {
			return out, err
		}
		if r.restoreHeld {
			held[ref] = r
		}
	}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range held {
			// Plan 0052: "these apps may run again" also takes back a Stop that came with the
			// restored state. In this transaction: without the hold it would read as an ordinary
			// Stop, and the resync would stop the app.
			if _, err := tx.ExecContext(ctx, `UPDATE services AS s SET stopped_at = NULL, stop_job_id = NULL, stopped_by_kind = NULL,
				stopped_by_id = NULL, stopped_by_admin = 0 WHERE s.id = ? AND s.stopped_at IS NOT NULL AND `+restoredStop, r.id); err != nil {
				return err
			}
			if err := endRestoreHold(ctx, tx, r.id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	for _, ref := range refs {
		if r, ok := held[ref]; ok {
			out.Confirmed = append(out.Confirmed, ref)
			// The hold was what kept a stopped app from starting.
			if d.ResyncApp != nil {
				d.ResyncApp(r.server.String, r.id)
			}
		}
	}
	return out, nil
}

func registerConfirmRestored(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ConfirmRestoredIn, ConfirmRestoredOut]{
		Name: "services.confirm_restored", Summary: "After a state restore: say that these apps, which were not running then, may run again. A stopped one is started. Make sure first that none of them was moved to another server meanwhile. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in ConfirmRestoredIn) string { return strings.Join(in.Services, ",") },
		Execute: func(ctx context.Context, _ actions.Call, in ConfirmRestoredIn) (ConfirmRestoredOut, error) {
			return d.confirmRestored(ctx, in)
		},
	})
}
