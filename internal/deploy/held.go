package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// heldGuard refuses every change of a service that an adoption holds (plan 0044, jobs.Held):
// its settings, cron jobs, one-off commands, addresses and ports, and whatever queues work
// for it. One place for all of them, so that a new action is held too: an action names its
// service in "service", in "to" (a promotion) or "from", and compose.deploy names a project.
// A service is held from the transaction that makes it, so nothing can slip in before.
// Deleting a returned app and stopping a command stay possible.
func (d *svcDeps) heldGuard(ctx context.Context, name string, in any) error {
	if name == "services.command_stop" {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Unavailable("the request could not be checked")
	}
	var refs map[string]any
	if json.Unmarshal(raw, &refs) != nil {
		return nil // not an object: it names nothing
	}
	var services []int64
	for _, key := range []string{"service", "to", "from"} {
		ref, _ := refs[key].(string)
		project, service, ok := strings.Cut(ref, "/")
		if !ok {
			continue
		}
		var id int64
		err := d.DB.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, service).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue // the action says so itself
		}
		if err != nil {
			return err
		}
		services = append(services, id)
	}
	if name == "compose.deploy" {
		project, _ := refs["project"].(string)
		rows, err := d.DB.R.QueryContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			services = append(services, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
	}
	for _, id := range services {
		err := jobs.Held(ctx, d.DB.R, id, 0)
		var h *jobs.HeldError
		switch {
		case errors.As(err, &h):
			if h.State == jobs.AdoptionReturned && name == "services.delete" {
				continue
			}
			return actions.Conflict("%s", h.Error())
		case err != nil:
			return err
		}
	}
	return nil
}
