package previews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// What previews add to the code that runs jobs (deploy.PreviewHooks), and the two times
// every preview is looked at: a start of ServerDock and the daily run.

// closedKeep is how long a closed row is kept.
const closedKeep = 30 * 24 * time.Hour

// Hooks fills h.
func (p *Previews) Hooks(h *deploy.PreviewHooks) {
	h.BeforeBuild, h.NoCredential, h.JobDone = p.beforeBuild, p.noCredential, p.jobDone
	h.NoGitCredential = func(ctx context.Context, service int64) (bool, error) {
		o, err := p.previewOf(ctx, service)
		return o != nil && o.fork, err
	}
	h.BeforeRemove = func(ctx context.Context, service int64) error { return p.dropImages(ctx, service, true) }
	h.Deployed = func(service int64, _ string) {
		p.async(func() { p.oldImages(context.Background(), service) })
	}
	h.Read = p.read
	h.Seed = p.seed
}

// ofService is what the hooks need of the preview a service belongs to.
type ofService struct {
	id, base     int64
	fork         bool
	name, server string
}

// previewOf is the preview of the service's project; nil for any other service.
func (p *Previews) previewOf(ctx context.Context, service int64) (*ofService, error) {
	var o ofService
	err := p.DB.R.QueryRowContext(ctx, `SELECT v.id, ifnull((SELECT id FROM projects WHERE name = v.base_project), 0), v.fork, sv.name, ifnull(pr.server_name, '')
		FROM services sv JOIN projects pr ON pr.id = sv.project_id JOIN previews v ON v.project_id = pr.id WHERE sv.id = ?`, service).
		Scan(&o.id, &o.base, &o.fork, &o.name, &o.server)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &o, err
}

// beforeBuild makes a build of a preview's service a preview's: one commit, fetched from its
// ref (git_sources.pinned_ref), with a cache of the previews' own. A fork's build gets no
// credential and no secret. Any other build is left alone. A branch name alone is never
// built: without the ref and the commit the build is refused.
func (p *Previews) beforeBuild(ctx context.Context, service int64, req *build.Request) error {
	o, err := p.previewOf(ctx, service)
	if err != nil {
		return errors.New("the preview of this build could not be read")
	}
	if o == nil {
		return nil
	}
	if o.fork {
		req.Username, req.Token = "", ""
	}
	var ref, want string
	err = p.DB.R.QueryRowContext(ctx, `SELECT ifnull(g.pinned_ref, ''), ifnull(CASE WHEN v.fork THEN v.approved_sha ELSE v.head_sha END, '')
		FROM git_sources g, previews v WHERE g.service_id = ? AND v.id = ?`, service, o.id).Scan(&ref, &want)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return errors.New("the preview of this build could not be read")
	}
	if ref == "" || build.ValidCommit(want) != nil {
		return errors.New("a preview is built from one commit of its ref, and this one has none")
	}
	if req.Commit != want {
		return errors.New("the preview wants another commit now")
	}
	req.Preview = &build.Preview{Project: o.base, Fork: o.fork, Ref: ref}
	listed, err := (Deps{Box: p.Box}).openEnv(ctx, p.DB.R, o.base)
	if err != nil {
		return errors.New("the preview variables could not be read")
	}
	if req.Config != nil {
		step := *req.Config
		use := step.Use
		step.Use = func(data []byte, found bool, q *build.Request) error {
			if err := use(data, found, q); err != nil {
				return err
			}
			if o.fork && len(q.BuildSecrets) > 0 {
				return errors.New("serverdock.toml asks for a secret in the build, which a fork's preview never gets")
			}
			for _, secret := range q.BuildSecrets {
				if !slices.ContainsFunc(listed[o.name], func(v envVar) bool { return v.Name == secret.Name && v.Build }) {
					return fmt.Errorf("serverdock.toml asks for %s in the build, which is not ticked for builds in the preview variables", agent.CleanText(secret.Name, 64))
				}
			}
			return nil
		}
		req.Config = &step
	}
	return nil
}

// noCredential: a preview pulls with a stored registry credential only an image of a
// repository that the project already runs; a fork, and every preview on a server for
// forks, with none.
func (p *Previews) noCredential(ctx context.Context, service int64, ref string) (bool, error) {
	o, err := p.previewOf(ctx, service)
	if err != nil || o == nil {
		return false, err
	}
	if o.fork {
		return true, nil
	}
	if o.server != "" {
		if yes, err := deploy.ForkServer(ctx, p.DB.R, o.server); err != nil || yes {
			return true, err
		}
	}
	rows, err := p.DB.R.QueryContext(ctx, `SELECT image_ref FROM services WHERE project_id = ?`, o.base)
	if err != nil {
		return true, err
	}
	defer rows.Close()
	for rows.Next() {
		var image string
		if err := rows.Scan(&image); err != nil {
			return true, err
		}
		if policy.SameRepository(image, ref) {
			return false, nil
		}
	}
	return true, rows.Err()
}

// async runs f without holding the caller.
func (p *Previews) async(f func()) {
	if p.run != nil {
		p.run(f)
		return
	}
	go f()
}

// jobDone moves a preview on after a job: its own, or a person's on one of its services,
// whose payload names no preview. It does not block.
func (p *Previews) jobDone(j jobs.Job) {
	p.async(func() {
		ctx := context.Background()
		var step jobs.PreviewStep
		_ = json.Unmarshal(j.Payload, &step)
		id := step.Preview
		if id == 0 {
			service := deploy.ServiceOfJob(j)
			if service == 0 {
				return
			}
			o, err := p.previewOf(ctx, service)
			if err != nil || o == nil {
				return
			}
			id = o.id
		}
		p.try(ctx, id, false, p.panelOnce(ctx))
	})
}

// try is Settle where nothing takes the error: the row stays and is looked at again.
func (p *Previews) try(ctx context.Context, id int64, boot bool, panel func() string) {
	if err := p.settle(ctx, id, boot, panel); err != nil {
		p.log().Warn("a preview could not be moved on", "preview", id, "err", agent.CleanText(err.Error(), 200))
	}
}

// Boot looks at every preview that is not closed, after the boot pass: steps a restart cut
// are queued again, and failed deletes tried again.
func (p *Previews) Boot(ctx context.Context) {
	p.retryDeletes(ctx)
	p.all(ctx, true)
}

// ServerBack looks again, as a start does, at the previews on a server that has just been
// synced: after a restart its agent connects later than Boot looks, and what failed for that
// is tried again. It does not block.
func (p *Previews) ServerBack(server string) {
	p.sending.Add(1)
	go func() {
		defer p.sending.Done()
		p.serverBack(p.serverContext(), server)
	}()
}

func (p *Previews) serverBack(ctx context.Context, server string) {
	const there = ` IN (SELECT v.id FROM previews v JOIN projects pr ON pr.id = v.project_id
		WHERE pr.server_name = ? COLLATE NOCASE AND v.state IN ('removing', 'failed', 'creating'))`
	err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET updated_at = ? WHERE state = 'removing' AND id`+there, p.now().UTC().Format(timeLayout), server)
		return err
	})
	if err != nil {
		p.log().Warn("failed removals of previews could not be tried again", "err", agent.CleanText(err.Error(), 200))
	}
	ids, err := p.ids(ctx, `SELECT id FROM previews WHERE id`+there, server)
	if err != nil {
		return
	}
	panel := p.panelOnce(ctx)
	for _, id := range ids {
		p.try(ctx, id, true, panel)
	}
}

// Daily is the previews' part of the daily run: old previews end, failed deletes are tried
// again, old rows and unused build caches go.
func (p *Previews) Daily(ctx context.Context) {
	// A Docker that hangs costs time for each image: the rest of the daily run does not wait
	// for all of them.
	ctx, cancel := context.WithTimeout(ctx, dailyBound)
	defer cancel()
	now := p.now().UTC()
	err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, state, ifnull(reason_code, ''), ifnull(approved_sha, ''), project_id IS NOT NULL, read_sha IS NOT NULL
			FROM previews WHERE state NOT IN ('closed', 'removing') AND expires_at < ?`, now.Format(timeLayout))
		if err != nil {
			return err
		}
		var old []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.state, &r.reason, &r.approved, &r.hasProject, &r.hasRead); err != nil {
				rows.Close()
				return err
			}
			old = append(old, r)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, r := range old {
			if err := endRow(ctx, tx, r, reasonAge, now.Format(timeLayout)); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM previews WHERE state = 'closed' AND project_id IS NULL AND closed_at < ?`, now.Add(-closedKeep).Format(timeLayout))
		return err
	})
	if err != nil {
		p.log().Warn("old previews could not be ended", "err", agent.CleanText(err.Error(), 200))
	}
	p.retryDeletes(ctx)
	p.all(ctx, false)
	services, err := p.ids(ctx, `SELECT s.id FROM services s JOIN previews v ON v.project_id = s.project_id`)
	if err != nil {
		p.log().Warn("old images of previews could not be looked for", "err", agent.CleanText(err.Error(), 200))
	}
	for _, service := range services {
		p.oldImages(ctx, service)
	}
	p.removeCaches(ctx)
}

// retryDeletes makes the deletes that failed count again.
func (p *Previews) retryDeletes(ctx context.Context) {
	err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE previews SET updated_at = ? WHERE state = 'removing'`, p.now().UTC().Format(timeLayout))
		return err
	})
	if err != nil {
		p.log().Warn("failed removals of previews could not be tried again", "err", agent.CleanText(err.Error(), 200))
	}
}

func (p *Previews) ids(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := p.DB.R.QueryContext(ctx, query, args...)
	if err != nil {
		p.log().Warn("the previews could not be listed", "err", agent.CleanText(err.Error(), 200))
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (p *Previews) all(ctx context.Context, boot bool) {
	ids, err := p.ids(ctx, `SELECT id FROM previews WHERE state <> 'closed' ORDER BY id`)
	if err != nil {
		return
	}
	panel := p.panelOnce(ctx) // once for the whole run
	for _, id := range ids {
		p.try(ctx, id, boot, panel)
	}
}

// removeCaches removes the build caches of projects with no open preview, also of a project
// that was deleted. It is never called inside a transaction or from a job's end: it waits for
// the builder.
func (p *Previews) removeCaches(ctx context.Context) {
	if p.Caches == nil {
		return
	}
	keep, err := p.ids(ctx, `SELECT DISTINCT b.id FROM previews v JOIN projects b ON b.name = v.base_project WHERE v.state <> 'closed'`)
	if err != nil {
		return // with no list of what to keep, nothing is removed
	}
	if err := p.Caches.RemoveUnused(ctx, keep); err != nil {
		p.log().Warn("unused build caches of previews were not removed; it is tried again tomorrow", "err", agent.CleanText(err.Error(), 200))
	}
}
