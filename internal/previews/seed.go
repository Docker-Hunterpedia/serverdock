package previews

// The copy of data a preview starts with (plan 0045, B7): the preview_seed job. Only the
// databases the settings name are copied, only for a preview of an own branch on this server,
// and only behind a login. settle queues it once; what the person allowed is looked at again
// here, right before the data moves.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (p *Previews) seed(ctx context.Context, _ actions.Call, j jobs.Job) error {
	if p.CopyData == nil {
		return errors.New("copying data is not wired on this server")
	}
	var step jobs.PreviewStep
	if err := json.Unmarshal(j.Payload, &step); err != nil {
		return errors.New("the job names no preview")
	}
	var base, project int64
	var fork, remote bool
	var seeded, names string
	err := p.DB.R.QueryRowContext(ctx, `SELECT b.id, v.project_id, v.fork, ifnull(pr.server_name, '') <> '', ifnull(v.seeded_at, ''), s.seed_json
		FROM previews v JOIN projects pr ON pr.id = v.project_id JOIN projects b ON b.name = v.base_project
		JOIN preview_settings s ON s.project_id = b.id WHERE v.id = ? AND v.state NOT IN ('closed', 'removing') AND s.enabled = 1`, step.Preview).
		Scan(&base, &project, &fork, &remote, &seeded, &names)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the preview is not there any more")
	}
	var list []string
	if err != nil || json.Unmarshal([]byte(names), &list) != nil {
		return errors.New("the preview could not be read")
	}
	switch {
	case seeded != "" || len(list) == 0:
		return nil
	case fork:
		return errors.New("a fork's preview never gets a copy of data")
	case remote:
		return errors.New("a copy of data stays on this server")
	}
	var open bool
	if err := p.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services sv WHERE sv.project_id = ?
		AND EXISTS (SELECT 1 FROM domains d WHERE d.service_id = sv.id) AND NOT EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = sv.id))`, project).
		Scan(&open); err != nil {
		return errors.New("the preview could not be read")
	}
	if open {
		return errors.New(seedNeedsLogin)
	}
	for _, name := range list {
		of := func(project int64) (id int64, err error) {
			err = p.DB.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN databases d ON d.service_id = s.id WHERE s.project_id = ? AND s.name = ?`, project, name).Scan(&id)
			return id, err
		}
		source, err := of(base)
		var target int64
		if err == nil {
			target, err = of(project)
		}
		if err != nil {
			return fmt.Errorf("the database %s is not in both projects", agent.CleanText(name, 64))
		}
		if err := p.CopyData(ctx, source, target); err != nil {
			return fmt.Errorf("%s: %w", agent.CleanText(name, 64), err)
		}
	}
	// Only while the project is still the one that was filled.
	// A copy that succeeds says so itself: settle does not take the job's word for it.
	var written int64
	if err := p.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE previews SET seeded_at = ? WHERE id = ? AND project_id = ? AND state NOT IN ('closed', 'removing')`,
			p.now().UTC().Format(timeLayout), step.Preview, project)
		if err == nil {
			written, err = res.RowsAffected()
		}
		return err
	}); err != nil || written != 1 {
		return errors.New("the copy could not be recorded")
	}
	return nil
}
