package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// databases.load, its job, and what a stop of ServerDock in the middle leaves (plan 0057).

// LoadIn is the input of databases.load.
type LoadIn struct {
	Service string `json:"service" doc:"<project>/<service> of the database"`
	Upload  string `json:"upload" doc:"the id of a file that was uploaded and checked (loads.begin)"`
	// Source is which database of a MongoDB archive to take.
	Source string `json:"source,omitempty" doc:"MongoDB: the database of the archive to load"`
	// Stop are the apps that use the database (MySQL, MongoDB, Redis).
	Stop        []string `json:"stop,omitempty" doc:"MySQL, MongoDB and Redis: the apps of the project that use the database, stopped while it is loaded"`
	NoOtherApps bool     `json:"no_other_apps,omitempty" doc:"confirms that no app uses the database"`
}

// Validate implements actions.Validator.
func (in LoadIn) Validate() error {
	if in.Upload == "" || len(in.Upload) > 32 || len(in.Source) > 63 || len(in.Stop) > 50 {
		return errors.New("upload is an upload's id")
	}
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

type loadPayload struct {
	Service int64   `json:"service"`
	Load    string  `json:"load"`
	Stop    []int64 `json:"stop,omitempty"`
	Source  string  `json:"source,omitempty"`
}

func ownerOf(a actions.Actor) loads.Owner { return loads.Owner{User: a.ID(), Session: a.SessionID()} }

func (r *Runner) loadOps() (LoadOps, error) {
	ops, ok := r.d.Ops.(LoadOps)
	if !ok || r.d.Loads == nil {
		return nil, actions.Unavailable("loading is not available on this server")
	}
	return ops, nil
}

func (r *Runner) queueLoad(ctx context.Context, c actions.Call, in LoadIn) (QueuedOut, error) {
	d := r.d
	ops, err := r.loadOps()
	if err != nil {
		return QueuedOut{}, err
	}
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	l, err := d.Loads.Owned(ctx, ownerOf(c.Actor), in.Upload)
	if errors.Is(err, loads.ErrNotFound) || err == nil && (l.Service != info.ServiceID || l.Kind != loads.Database) {
		return QueuedOut{}, actions.NotFound("no such upload for %s", in.Service)
	}
	if err != nil {
		return QueuedOut{}, err
	}
	if l.State != loads.Ready {
		return QueuedOut{}, actions.Conflict("the file is not ready to be loaded")
	}
	if err := deploy.RestoreRefusal(ctx, d.DB.R, info.ServiceID, c.Actor); err != nil {
		return QueuedOut{}, err
	}
	var f loadfile.Findings
	if err := json.Unmarshal(l.Findings, &f); err != nil {
		return QueuedOut{}, err
	}
	p := loadPayload{Service: info.ServiceID, Load: l.ID}
	if info.Engine == databases.MongoDB {
		p.Source = in.Source
		if p.Source == "" && len(f.Databases) == 1 {
			p.Source = f.Databases[0]
		}
		if !loadfile.MongoSource(p.Source) || !slices.Contains(f.Databases, p.Source) {
			return QueuedOut{}, actions.InvalidInput("choose which database of the archive to load: %s", strings.Join(f.Databases, ", "))
		}
	}
	if info.Engine != databases.Postgres {
		if p.Stop, err = d.appsToStop(ctx, info, in.Stop); err != nil {
			return QueuedOut{}, err
		}
		if len(p.Stop) == 0 && !in.NoOtherApps {
			return QueuedOut{}, actions.InvalidInput("say which apps use the database, or confirm that no other app does")
		}
	}
	_, args, _, err := r.loadArgs(ctx, info.ServiceID, l.ID)
	if err != nil {
		return QueuedOut{}, actions.Conflict("%s", err.Error())
	}
	args.Step = agentops.LoadInspect
	held, err := ops.DatabaseLoad(ctx, args)
	if err != nil {
		return QueuedOut{}, actions.Conflict("the database could not be asked what it holds: %s", loadErrText(err))
	}
	if held.Blocked != "" {
		return QueuedOut{}, actions.Conflict("%s", held.Blocked)
	}
	if !held.Empty {
		// The code is asked here and not at the action, which an empty database needs none
		// for (D3 step 6 looks again).
		if !c.Actor.CodeUntil().After(d.Now()) {
			return QueuedOut{}, &actions.DeniedError{Reason: "fresh two-factor confirmation required", Code: "mfa_required"}
		}
		if err := d.needTarget(ctx, info.ServiceID); err != nil {
			return QueuedOut{}, actions.Conflict("set up a backup place first, or make a new database and load into that")
		}
	}
	if err := d.Loads.Claim(ctx, ownerOf(c.Actor), l.ID, held.Empty, !held.Empty); err != nil {
		return QueuedOut{}, actions.Conflict("%s", err.Error())
	}
	payload, _ := json.Marshal(p)
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindDatabaseLoad, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Confirm: in.Service, Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		d.Loads.Unclaim(ctx, l.ID)
		if errors.Is(err, jobs.ErrDataSwitching) {
			return QueuedOut{}, actions.Conflict("%s", err.Error())
		}
		return QueuedOut{}, err
	}
	if _, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE loads SET job_id = ? WHERE id = ?`, id, l.ID); err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued"}, nil
}

// appsToStop reads the refs of apps of the database's project.
func (d *Deps) appsToStop(ctx context.Context, info databases.Info, refs []string) ([]int64, error) {
	project, _, _ := strings.Cut(info.Ref, "/")
	var out []int64
	for _, ref := range refs {
		p, name, ok := strings.Cut(ref, "/")
		if !ok || p != project || ref == info.Ref {
			return nil, actions.InvalidInput("only apps of the database's project are stopped")
		}
		var id int64
		err := d.DB.R.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, p, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, actions.NotFound("no service %s", ref)
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// runLoad runs one queued load.
func (r *Runner) runLoad(ctx context.Context, job int64, actor actions.Actor) (runOut, error) {
	d := r.d
	ops, err := r.loadOps()
	if err != nil {
		return runOut{}, err
	}
	var raw, enqueued string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT payload_json, enqueued_at FROM jobs WHERE id = ?`, job).Scan(&raw, &enqueued); err != nil {
		return runOut{}, errors.New("the job cannot be read")
	}
	var p loadPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Service < 1 {
		return runOut{}, errors.New("the job has no database")
	}
	unlock, err := r.lock(ctx, p.Service)
	if err != nil {
		return runOut{}, err
	}
	defer unlock()
	l, err := d.Loads.Get(ctx, p.Load)
	if err != nil || l.State != loads.Running || l.Service != p.Service {
		return runOut{}, actions.Conflict("the uploaded file is gone: upload it again")
	}
	if l.Job != job {
		if _, err := d.DB.W.ExecContext(ctx, `UPDATE loads SET job_id = ? WHERE id = ? AND job_id IS NULL`, job, l.ID); err != nil {
			return runOut{}, err
		}
	}
	end := func(o outcome) (runOut, error) {
		if o.state == "" { // the row stays, for the next start to settle
			return runOut{}, errors.New("the end of the load could not be written: it is settled at the next start")
		}
		if err := d.Loads.Finish(context.WithoutCancel(ctx), l.ID, o.state, o.message, o.report); err != nil {
			d.Log.Error("the end of a load could not be written", "service", p.Service, "err", err.Error())
		}
		if d.Restored != nil {
			d.Restored(p.Service)
		}
		if o.state != loads.Done {
			return runOut{State: o.state}, actions.Conflict("%s", o.message)
		}
		return runOut{State: o.state}, nil
	}
	info, args, _, err := r.loadArgs(ctx, p.Service, l.ID)
	if err != nil {
		return end(outcome{state: loads.Failed, message: upper(err.Error()) + ". Nothing was changed."})
	}
	var f loadfile.Findings
	path, err := d.Loads.Path(l.ID)
	if err == nil {
		err = json.Unmarshal(l.Findings, &f)
	}
	if err != nil {
		return end(outcome{state: loads.Failed, message: "The upload cannot be read. Nothing was changed."})
	}
	at, err := jobs.ParseTime(enqueued)
	if err != nil {
		return runOut{}, err
	}
	x := &loadRun{r: r, ops: ops, l: l, info: info, args: args, job: job, actor: actor}
	return end(r.LoadInto(ctx, x, fileSource(l, path, f, p.Source), p.Stop, at))
}

// startStopped starts the apps that a load left stopped beside an incomplete database, once a
// backup was put back.
func (r *Runner) startStopped(ctx context.Context, service int64, job int64, actor actions.Actor) {
	d := r.d
	if d.Loads == nil {
		return
	}
	var id, raw string
	err := d.DB.R.QueryRowContext(ctx, `SELECT id, stopped_json FROM loads WHERE service_id = ? AND state = 'incomplete' AND stopped_json IS NOT NULL ORDER BY created_at DESC LIMIT 1`, service).Scan(&id, &raw)
	if err != nil {
		return
	}
	var stopped []StoppedApp
	if json.Unmarshal([]byte(raw), &stopped) != nil {
		return
	}
	x := &loadRun{r: r, l: loads.Load{ID: id}, job: job, actor: actor}
	x.startApps(context.WithoutCancel(ctx), stopped)
	_ = x.set(ctx, "stopped_json", nil)
}

// ---- after a stop of ServerDock ----

// SettleLoads takes, before the scheduler runs, the locks of the databases whose load was cut
// off after it began to change something, so that no job runs on them first. The function it
// returns settles each (D6) and lets its database go.
func (r *Runner) SettleLoads(ctx context.Context) (func(context.Context), error) {
	d := r.d
	if d.Loads == nil {
		return func(context.Context) {}, nil
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT l.id FROM loads l WHERE l.state = 'running' AND l.stage <> '' AND l.kind = 'database'
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = l.job_id AND j.state IN ('queued', 'running'))`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var all []func(context.Context)
	for _, id := range ids {
		l, err := d.Loads.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		unlock, err := r.lock(ctx, l.Service)
		if err != nil {
			return nil, err
		}
		all = append(all, func(ctx context.Context) {
			defer unlock()
			r.settleLoad(ctx, l)
		})
	}
	return func(ctx context.Context) {
		for _, f := range all {
			f(ctx)
		}
	}, nil
}

// settleLoad tries until it works or the server stops; the row stays running meanwhile, so
// the next start tries again.
func (r *Runner) settleLoad(ctx context.Context, l loads.Load) {
	for wait := time.Second; ; wait = min(2*wait, 5*time.Minute) {
		err := r.settleOnce(ctx, l)
		if err == nil || ctx.Err() != nil {
			return
		}
		r.d.Log.Warn("a load that was cut off could not be settled yet", "service", l.Service, "err", agent.CleanText(err.Error(), 200))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// jobActor is the person who queued a job, as they are now.
func (r *Runner) jobActor(ctx context.Context, job int64) (actions.Actor, error) {
	d := r.d
	var j jobs.Job
	var at string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT actor_kind, actor_id, COALESCE(actor_session, ''), actor_blob, enqueued_at FROM jobs WHERE id = ?`, job).
		Scan(&j.Actor.Kind, &j.Actor.ID, &j.Actor.Session, &j.Actor.Blob, &at); err != nil {
		return actions.Actor{}, err
	}
	a, err := j.RebuildActor(d.inv)
	if err != nil {
		return actions.Actor{}, err
	}
	enqueued, err := jobs.ParseTime(at)
	if err != nil || d.Refresh == nil {
		return actions.Actor{}, errors.New("the person cannot be checked")
	}
	return d.Refresh.RefreshJobActor(ctx, a, enqueued)
}

const restarted = "ServerDock was restarted during the load."

func (r *Runner) settleOnce(ctx context.Context, l loads.Load) error {
	d := r.d
	var stopped []StoppedApp
	if len(l.Stopped) > 0 {
		if err := json.Unmarshal(l.Stopped, &stopped); err != nil {
			return err
		}
	}
	x := &loadRun{r: r, l: l, job: l.Job}
	finish := func(state, message string, report LoadReport) error {
		if state != loads.Incomplete && len(stopped) > 0 {
			actor, err := r.jobActor(ctx, l.Job)
			if err != nil {
				for _, s := range stopped {
					report.NotStarted = append(report.NotStarted, s.Ref)
				}
			} else {
				x.actor = actor
				report.NotStarted = x.startApps(ctx, stopped)
			}
		}
		return d.Loads.Finish(ctx, l.ID, state, message, report)
	}
	if l.Stage == stageStopping || l.Stage == stageClosing {
		return finish(loads.Failed, restarted+" Nothing was changed.", LoadReport{})
	}
	// The load was over and written down: forward only. The apps may have written since.
	const unchecked = " The accounts could not be compared: check them before you open access from outside."
	loaded := func() error {
		return finish(loads.Done, restarted+" The data was loaded."+unchecked, LoadReport{ListsUnknown: true})
	}
	switch l.Stage {
	case stageLoaded:
		// Postgres: the old database may still be there.
		info, args, _, err := r.loadArgs(ctx, l.Service, l.ID)
		if err != nil {
			return err
		}
		if info.Engine == databases.Postgres {
			if x.ops, err = r.loadOps(); err != nil {
				return err
			}
			x.args = args
			if _, err := x.step(ctx, agentops.LoadDropOld); err != nil {
				return err
			}
		}
		return loaded()
	case stageCleared:
		return finish(loads.Failed, restarted+" The load had failed. Nothing of the file is in use."+unchecked, LoadReport{ListsUnknown: true})
	}
	ops, err := r.loadOps()
	if err != nil {
		return err
	}
	info, args, _, err := r.loadArgs(ctx, l.Service, l.ID)
	if err != nil {
		return err
	}
	x.ops, x.info, x.args = ops, info, args
	if _, err := x.step(ctx, agentops.LoadEnd); err != nil {
		return err
	}
	// The accounts of before are not kept, so they cannot be compared now.
	unknown := LoadReport{ListsUnknown: info.Engine != databases.Redis}
	check := unchecked
	if info.Engine == databases.Redis {
		check = ""
	}
	done := func() error {
		return finish(loads.Done, restarted+" The data was loaded."+check, unknown)
	}
	nothing := func() error {
		if l.WasEmpty {
			return finish(loads.Failed, restarted+" Nothing was loaded. The database is empty, as before."+check, unknown)
		}
		return finish(loads.Failed, restarted+" Nothing was changed. The data in "+info.Ref+" is as it was."+check, unknown)
	}
	switch info.Engine {
	case databases.Postgres:
		at, err := x.step(ctx, agentops.LoadState)
		if err != nil {
			return err
		}
		switch {
		case at.Has && at.HasOld: // the exchange was done
			if !x.written(ctx, stageLoaded) {
				return ctx.Err()
			}
			if _, err := x.step(ctx, agentops.LoadDropOld); err != nil {
				return err
			}
			return done()
		case !at.Has && at.HasOld:
			if _, err := x.step(ctx, agentops.LoadRestoreName); err != nil {
				return err
			}
		case !at.Has:
			return errors.New("the database is not there")
		}
		if _, err := x.step(ctx, agentops.LoadDiscard); err != nil {
			return err
		}
		return nothing()
	}
	if l.WasEmpty {
		step := agentops.LoadPrepare
		if info.Engine == databases.Redis {
			step = agentops.LoadDiscard
		}
		if _, err := x.step(ctx, step); err != nil {
			return err
		}
		// Before the apps start: a later start of ServerDock must not empty it again.
		if !x.written(ctx, stageCleared) {
			return ctx.Err()
		}
		return finish(loads.Failed, restarted+" Nothing was loaded. The database is empty, as before."+check, unknown)
	}
	r.attention(ctx, l.Service)
	msg := restarted + " The database is incomplete."
	if l.PreBackup > 0 {
		msg += " Put back the backup taken just before the load."
	}
	return finish(loads.Incomplete, msg, unknown)
}

// Analyze is the first reading of an uploaded dump, with what the database itself
// says that the person should know before the button.
func (r *Runner) Analyze(ctx context.Context, l loads.Load, path string) (string, loadfile.Findings, error) {
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, l.Service)
	if err != nil {
		return "", loadfile.Findings{}, loads.Refuse("the database no longer exists")
	}
	switch info.Engine {
	case databases.Postgres, databases.MySQL, databases.Redis, databases.MongoDB:
	default:
		return "", loadfile.Findings{}, loads.Refuse("dumps of %s cannot be loaded", info.Engine)
	}
	version, err := d.engineVersion(ctx, l.Service)
	if err != nil {
		return "", loadfile.Findings{}, err
	}
	format, f, err := loadfile.Database(path, loadfile.Target{Engine: info.Engine, Version: version, User: info.User})
	if err != nil {
		var refused *loadfile.Refused
		if errors.As(err, &refused) {
			err = loads.Refuse("%s", refused.Msg)
		}
		return "", f, err
	}
	// The rest only informs; the load itself looks again.
	ops, err := r.loadOps()
	if err != nil {
		return format, f, nil
	}
	_, args, _, err := r.loadArgs(ctx, l.Service, l.ID)
	if err != nil {
		return format, f, nil
	}
	args.Step = agentops.LoadInspect
	held, err := ops.DatabaseLoad(ctx, args)
	if err != nil {
		return format, f, nil
	}
	f.Empty = &held.Empty
	if held.Blocked != "" {
		return "", f, loads.Refuse("%s", held.Blocked)
	}
	if len(held.Settings) > 0 {
		f.Warnings = append(f.Warnings, fmt.Sprintf("Settings made with ALTER DATABASE are not carried over: %s.", strings.Join(held.Settings, ", ")))
	}
	if held.Unconfined {
		f.Warnings = append(f.Warnings, "This database's container is less confined than one ServerDock made (a folder of the server, or it may gain privileges): a harmful dump can reach further.")
	}
	return format, f, nil
}
