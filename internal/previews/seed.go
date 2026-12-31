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
	if p.CopyData == nil || p.NewestBackup == nil {
		return errors.New("copying data is not wired on this server")
	}
	var step jobs.PreviewStep
	if err := json.Unmarshal(j.Payload, &step); err != nil {
		return errors.New("the job names no preview")
	}
	var base, project int64
	var fork, remote bool
	var seeded, names, from string
	err := p.DB.R.QueryRowContext(ctx, `SELECT b.id, v.project_id, v.fork, ifnull(pr.server_name, '') <> '', ifnull(v.seeded_at, ''), s.seed_json, ifnull(v.seed_from, '{}')
		FROM previews v JOIN projects pr ON pr.id = v.project_id JOIN projects b ON b.name = v.base_project
		JOIN preview_settings s ON s.project_id = b.id WHERE v.id = ? AND v.state NOT IN ('closed', 'removing') AND s.enabled = 1`, step.Preview).
		Scan(&base, &project, &fork, &remote, &seeded, &names, &from)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the preview is not there any more")
	}
	var list []string
	began := map[string]int64{}
	if err != nil || json.Unmarshal([]byte(names), &list) != nil || json.Unmarshal([]byte(from), &began) != nil {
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
		// Plan 0052: nothing is seeded from a stopped database.
		if err := jobs.RefuseStopped(ctx, p.DB.R, source); err != nil {
			return fmt.Errorf("the database %s is stopped, so its data was not copied", agent.CleanText(name, 64))
		}
		// A run after a cut one loads the same backup. Which one, and that data may be there,
		// is recorded right before the first byte: what fails earlier can take another.
		id, ok := began[name]
		if !ok {
			if id, err = p.NewestBackup(ctx, source); err != nil {
				return fmt.Errorf("%s: %w", agent.CleanText(name, 64), err)
			}
		}
		begin := func() error {
			began[name] = id
			raw, _ := json.Marshal(began)
			return p.beginCopy(ctx, step.Preview, project, string(raw))
		}
		if err := p.CopyData(ctx, source, target, id, begin); err != nil {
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

// beginCopy records, before anything is loaded, which backups are loaded and that data may
// be in the preview from now on. The same transaction asks again what the person allowed:
// what guards the preview's login reads this record.
func (p *Previews) beginCopy(ctx context.Context, preview, project int64, from string) error {
	refused := ""
	// Durable: the data is in the volume whatever the database remembers after a power cut.
	err := p.DB.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		var open, ran bool
		if err := tx.QueryRowContext(ctx, `SELECT
			EXISTS (SELECT 1 FROM services sv WHERE sv.project_id = ?1 AND EXISTS (SELECT 1 FROM domains d WHERE d.service_id = sv.id)
				AND NOT EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = sv.id)),
			EXISTS (SELECT 1 FROM services sv WHERE sv.project_id = ?1 AND sv.id NOT IN (SELECT service_id FROM databases)
				AND (sv.active_deploy_id IS NOT NULL OR EXISTS (SELECT 1 FROM deploys r WHERE r.service_id = sv.id AND r.status = 'succeeded')))`, project).
			Scan(&open, &ran); err != nil {
			return err
		}
		switch {
		case open:
			refused = seedNeedsLogin
		case ran:
			refused = seedTooLate
		}
		if refused != "" {
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE previews SET seed_from = ?, seed_started_at = ifnull(seed_started_at, ?)
			WHERE id = ? AND project_id = ? AND state NOT IN ('closed', 'removing')`, from, p.now().UTC().Format(timeLayout), preview, project)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			refused = "the preview is not there any more"
		}
		return nil
	})
	switch {
	case err != nil:
		return errors.New("the copy could not be recorded")
	case refused != "":
		return errors.New(refused)
	}
	return nil
}
