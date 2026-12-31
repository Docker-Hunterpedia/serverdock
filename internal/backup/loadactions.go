package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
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
	// A dump reaches every database of its server, not only the one it goes into.
	destructive := !held.Empty || otherDatabases(info, held)
	if destructive {
		// The code is asked here and not at the action, which an empty database needs none
		// for (D3 step 6 looks again).
		if !c.Actor.CodeUntil().After(d.Now()) {
			return QueuedOut{}, &actions.DeniedError{Reason: "fresh two-factor confirmation required", Code: "mfa_required"}
		}
	}
	if !held.Empty {
		if err := d.needTarget(ctx, info.ServiceID); err != nil {
			return QueuedOut{}, actions.Conflict("set up a backup place first, or make a new database and load into that")
		}
	}
	if err := d.Loads.Claim(ctx, ownerOf(c.Actor), l.ID, held.Empty, destructive); err != nil {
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
	if err := d.Loads.Queued(ctx, l.ID, id); err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued"}, nil
}

// otherDatabases reports whether the server holds a database that is neither the one loaded
// into nor one of the engine's own.
func otherDatabases(info databases.Info, held agentops.LoadInfo) bool {
	system := map[string][]string{
		databases.Postgres: {"postgres", "template0", "template1"},
		databases.MySQL:    {"information_schema", "mysql", "performance_schema", "sys"},
		databases.MongoDB:  {"admin", "config", "local"},
	}[info.Engine]
	return held.Truncated || slices.ContainsFunc(held.Databases, func(db string) bool { return db != info.DBName && !slices.Contains(system, db) })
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
	x := &loadRun{r: r, ops: ops, l: l, job: job, actor: actor}
	end := func(o outcome) (runOut, error) {
		// The row stays, for the next start to settle.
		if o.state == "" || !x.finish(o) {
			return runOut{}, errors.New("the end of the load could not be written: it is settled at the next start")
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
	x.info, x.args = info, args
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
	format, f, err := loadfile.Database(ctx, path, loadfile.Target{Engine: info.Engine, Version: version, User: info.User})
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
	if held.OwnRights {
		f.Warnings = append(f.Warnings, "Access rights of the database (GRANT or REVOKE on the database) are not carried over: every role of this server can connect again. Set them again after the load.")
	}
	if len(held.Settings) > 0 {
		f.Warnings = append(f.Warnings, fmt.Sprintf("Settings made with ALTER DATABASE are not carried over: %s.", strings.Join(held.Settings, ", ")))
	}
	if held.Unconfined {
		f.Warnings = append(f.Warnings, "This database's container is less confined than one ServerDock made (a folder of the server, or it may gain privileges): a harmful dump can reach further.")
	}
	return format, f, nil
}
