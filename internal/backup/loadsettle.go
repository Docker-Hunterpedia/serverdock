package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// How a load ends (plan 0057, D6b). One way settles a load that did not succeed, for a job
// that failed and for a start of ServerDock, by the stage on the disk. The lock of the
// database is kept until the end is written: only a stop of ServerDock ends the wait.

// The bounds of the steps (agentops.LoadArgs.Step) and of trying again.
const (
	loadStepBound = 5 * time.Minute
	// Counting waits until Redis has read its file.
	loadCheckBound = 30 * time.Minute
	loadSettleFor  = 15 * time.Minute
)

var errStopping = errors.New("ServerDock is stopping")

// stopping is done when ServerDock stops.
func (r *Runner) stopping() context.Context {
	if r.d.Stopping != nil {
		return r.d.Stopping
	}
	return context.Background()
}

// again runs f until it works, ServerDock stops, or, when bound is not 0, bound has passed.
func (x *loadRun) again(bound time.Duration, what string, f func(ctx context.Context) error) error {
	ctx := x.r.stopping()
	start := time.Now()
	wait := x.r.d.LoadRetry
	if wait <= 0 {
		wait = time.Second
	}
	for ; ; wait = min(2*wait, time.Minute) {
		err := f(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return errStopping
		}
		if bound > 0 && time.Since(start)+wait > bound {
			return err
		}
		x.r.d.Log.Warn(what+": it is tried again", "service", x.l.Service, "err", agent.CleanText(err.Error(), 200))
		select {
		case <-ctx.Done():
			return errStopping
		case <-time.After(wait):
		}
	}
}

func (x *loadRun) settleFor() time.Duration {
	if x.r.d.LoadSettleFor > 0 {
		return x.r.d.LoadSettleFor
	}
	return loadSettleFor
}

// step runs one small step of the load on the database, within its time.
func (x *loadRun) step(ctx context.Context, step string) (agentops.LoadInfo, error) {
	a := x.args
	a.Step, a.Charset = step, x.l.Charset
	bound := loadStepBound
	if step == agentops.LoadCheck {
		bound = loadCheckBound
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return x.ops.DatabaseLoad(ctx, a)
}

// write stores columns of the load's row durably.
func (x *loadRun) write(ctx context.Context, set string, values ...any) error {
	return x.r.d.DB.WriteTxDurable(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE loads SET `+set+` WHERE id = ?`, append(values, x.l.ID)...)
		return err
	})
}

// stage writes, durably, the step that is about to change something.
func (x *loadRun) stage(ctx context.Context, s string) error {
	err := x.write(ctx, "stage = ?", s)
	if err == nil {
		x.l.Stage = s
	}
	return err
}

// written is stage for one after which no start of ServerDock empties the database. Until it
// is on the disk the apps stay stopped and the database stays locked, so it is tried until it
// works; false: ServerDock is stopping, and the next start settles the load.
func (x *loadRun) written(stage string) bool {
	return x.again(0, "the end of a load could not be written", func(ctx context.Context) error { return x.stage(ctx, stage) }) == nil
}

// connect finds the database's live container, when that is not done yet.
func (x *loadRun) connect(ctx context.Context) error {
	if x.ops != nil && x.args.Container != "" {
		return nil
	}
	ops, err := x.r.loadOps()
	if err != nil {
		return err
	}
	info, args, _, err := x.r.loadArgs(ctx, x.l.Service, x.l.ID)
	if err != nil {
		return err
	}
	x.ops, x.info, x.args = ops, info, args
	return nil
}

// dropOld removes the Postgres database of before, once `loaded` is written. One that stays
// is removed before the next load.
func (x *loadRun) dropOld() error {
	err := x.again(x.settleFor(), "the old database could not be removed", func(ctx context.Context) error {
		if err := x.connect(ctx); err != nil {
			return err
		}
		_, err := x.step(ctx, agentops.LoadDropOld)
		return err
	})
	if err != nil && !errors.Is(err, errStopping) {
		x.r.d.Log.Warn("the old database could not be removed", "service", x.l.Service, "err", loadErrText(err))
		return nil
	}
	return err
}

// wasEmpty reports whether there was nothing in the database, so that it may be emptied
// again. before is what the job saw; after a restart the row says it.
func (x *loadRun) wasEmpty(before *agentops.LoadInfo) bool {
	if before != nil {
		return before.Empty
	}
	return x.l.WasEmpty && x.l.PreBackup == 0
}

// settle brings a load that did not succeed to its end. why says what happened, before what
// the database held (nil after a restart), ended that the loading program is known to have
// ended. ok false: ServerDock is stopping, the row stays and the next start settles it. The
// outcome is done when it turns out that the data was loaded.
func (x *loadRun) settle(why string, before *agentops.LoadInfo, ended bool) (o outcome, ok bool) {
	nothing := outcome{state: loads.Failed, message: why + " Nothing was changed."}
	switch x.l.Stage {
	case "", stageStopping, stageClosing:
		return nothing, true
	case stageCleared:
		return outcome{state: loads.Failed, message: why + " The load had failed. Nothing of the file is in use."}, true
	case stageLoaded:
		if x.info.Engine == databases.Postgres && x.dropOld() != nil {
			return outcome{}, false
		}
		return outcome{state: loads.Done, message: why + " The data was loaded."}, true
	case stagePreparing:
		// Preparing touches nothing of Redis.
		if x.info.Engine == databases.Redis {
			return nothing, x.written(stageCleared)
		}
	}
	err := x.again(x.settleFor(), "a load that did not finish could not be cleaned up", func(ctx context.Context) (err error) {
		o, err = x.clean(ctx, why, before, &ended)
		return err
	})
	switch {
	case errors.Is(err, errStopping) || x.r.stopping().Err() != nil:
		return outcome{}, false
	case err != nil:
		return x.giveUp(why, before, err), true
	}
	if o.state == loads.Failed && before != nil && x.info.Engine != databases.Redis {
		// The sentence holds only if the server has the same accounts and databases as before.
		ctx, cancel := context.WithTimeout(x.r.stopping(), loadStepBound)
		defer cancel()
		if after, err := x.step(ctx, agentops.LoadInspect); err != nil {
			o.report.ListsUnknown = true
		} else {
			o.report = compare(*before, after, x.ownDatabases())
		}
		if left := o.report.left(); left != "" {
			o.message = strings.TrimSuffix(o.message, ".") + ", but these were left behind: " + left + "."
		}
	}
	return o, true
}

// clean is one try of bringing the database back to a state that can be named.
func (x *loadRun) clean(ctx context.Context, why string, before *agentops.LoadInfo, ended *bool) (outcome, error) {
	var none outcome
	if err := x.connect(ctx); err != nil {
		return none, err
	}
	postgres := x.info.Engine == databases.Postgres
	// What the program left running is ended first: for MySQL and MongoDB that is a new
	// start of the container, which is not asked for when the program itself ended.
	if x.info.Engine != databases.Redis && (postgres || !*ended) {
		if _, err := x.step(ctx, agentops.LoadEnd); err != nil {
			return none, err
		}
		*ended = true
	}
	empty := x.wasEmpty(before)
	asBefore := why + " Nothing was loaded. The database is empty, as before."
	cleared := func(message string) (outcome, error) {
		if err := x.stage(ctx, stageCleared); err != nil {
			return none, err
		}
		return outcome{state: loads.Failed, message: message}, nil
	}
	if postgres {
		at, err := x.step(ctx, agentops.LoadState)
		if err != nil {
			return none, err
		}
		switch {
		case x.l.Stage == stageExchanging && at.Has && at.HasOld && !at.HasNew: // the exchange was done
			if err := x.stage(ctx, stageLoaded); err != nil {
				return none, err
			}
			if err := x.dropOld(); err != nil {
				return none, err
			}
			return outcome{state: loads.Done, message: why + " The data was loaded."}, nil
		case !at.Has && at.HasOld:
			if _, err := x.step(ctx, agentops.LoadRestoreName); err != nil {
				return none, err
			}
		case !at.Has:
			return none, errors.New("the database is not there")
		}
		if _, err := x.step(ctx, agentops.LoadDiscard); err != nil {
			return none, err
		}
		if empty {
			return cleared(asBefore)
		}
		return cleared(why + " Nothing was changed. The data in " + x.info.Ref + " is as it was.")
	}
	var again string
	switch x.info.Engine {
	case databases.Redis:
		// Always: an empty file and a start. A Redis that is left stopped cannot be restored.
		again = agentops.LoadDiscard
	case databases.MySQL:
		if again = agentops.LoadEnsure; empty {
			again = agentops.LoadPrepare
		}
	default:
		if empty {
			again = agentops.LoadPrepare
		}
	}
	if again != "" {
		if _, err := x.step(ctx, again); err != nil {
			return none, err
		}
	}
	if empty {
		return cleared(asBefore)
	}
	return x.incomplete(ctx, why), nil
}

// incomplete marks a database that was left half, as a cut-off restore does.
func (x *loadRun) incomplete(ctx context.Context, why string) outcome {
	x.r.attention(ctx, x.l.Service)
	o := outcome{state: loads.Incomplete, message: why + " The database is incomplete."}
	if x.info.Engine == databases.Redis {
		o.message += " Redis was started empty."
	}
	if x.l.PreBackup > 0 {
		o.message += " Put back the backup taken just before the load."
	}
	return o
}

// giveUp ends a load whose clean-up did not work, so that the database is not locked for
// good. Such a row is never settled or emptied later.
func (x *loadRun) giveUp(why string, before *agentops.LoadInfo, cause error) outcome {
	ctx := x.r.stopping()
	why += " It could not be cleaned up: " + loadErrText(cause) + "."
	if x.info.Engine != databases.Postgres {
		return x.incomplete(ctx, why)
	}
	if x.l.Stage == stageExchanging {
		x.r.attention(ctx, x.l.Service)
		return outcome{state: loads.Incomplete, message: why + " It is not known whether the new data is in use: check the database before you use it."}
	}
	// Before the exchange the old data was never touched.
	kept := " Nothing was changed. The data in " + x.info.Ref + " is as it was."
	if x.wasEmpty(before) {
		kept = " Nothing was loaded. The database is empty, as before."
	}
	// The message stays on the database's page, so it says what takes the room.
	return outcome{state: loads.Failed, message: why + kept + " The database " + x.info.DBName + "_sdload, made for the load, may still be on this server and take as much room as the data. The next load removes it first."}
}

// end starts the apps the load stopped, unless the database is left incomplete. ok false:
// ServerDock is stopping; the row stays running at its stage, and the next start settles it,
// apps included. A load that is written as over is not looked at again, so one with apps still
// down is not finished while a start cannot be asked for.
func (x *loadRun) end(o outcome, stopped []StoppedApp) (outcome, bool) {
	if o.state == loads.Incomplete {
		return o, true
	}
	// Once the apps write, a later start of ServerDock must not empty the database again:
	// that the load is over is on the disk first.
	if slices.Contains([]string{stagePreparing, stageLoading, stageExchanging}, x.l.Stage) && !x.written(stageCleared) {
		return outcome{}, false
	}
	if len(stopped) > 0 {
		ctx := x.r.stopping()
		if ctx.Err() != nil {
			return outcome{}, false
		}
		o.report.NotStarted = x.startApps(ctx, stopped)
		if len(o.report.NotStarted) > 0 && ctx.Err() != nil {
			return outcome{}, false
		}
	}
	return o, true
}

// finish writes how the load ended, until that works.
func (x *loadRun) finish(o outcome) bool {
	return x.again(0, "the end of a load could not be written", func(ctx context.Context) error {
		return x.r.d.Loads.Finish(context.WithoutCancel(ctx), x.l.ID, o.state, o.message, o.report)
	}) == nil
}

// ---- after a stop of ServerDock ----

const restarted = "ServerDock was restarted during the load."

// SettleLoads takes, before the scheduler runs, the locks of the databases whose load was cut
// off after it began to change something, so that no job runs on them first. The function it
// returns settles each and lets its database go.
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
		all = append(all, func(context.Context) {
			defer unlock()
			r.settleCut(l)
		})
	}
	return func(ctx context.Context) {
		for _, f := range all {
			f(ctx)
		}
	}, nil
}

// settleCut settles one load that a stop of ServerDock cut off.
func (r *Runner) settleCut(l loads.Load) {
	x := &loadRun{r: r, l: l, job: l.Job}
	var stopped []StoppedApp
	if x.again(0, "a load that was cut off could not be read", func(ctx context.Context) (err error) {
		if x.info, err = databases.Lookup(ctx, r.d.DB.R, l.Service); err != nil {
			return err
		}
		if len(l.Stopped) > 0 {
			return json.Unmarshal(l.Stopped, &stopped)
		}
		return nil
	}) != nil {
		return
	}
	o, ok := x.settle(restarted, nil, false)
	if !ok {
		return
	}
	// The accounts of before are not kept, so they cannot be compared now.
	if x.info.Engine != databases.Redis && !slices.Contains([]string{stageStopping, stageClosing}, l.Stage) {
		o.message += " The accounts could not be compared: check them before you open access from outside."
		o.report.ListsUnknown = true
	}
	if o.state != loads.Incomplete && len(stopped) > 0 {
		actor, err := r.jobActor(r.stopping(), l.Job)
		if err != nil {
			if r.stopping().Err() != nil { // stopped again: the next start starts them
				return
			}
			for _, s := range stopped {
				o.report.NotStarted = append(o.report.NotStarted, s.Ref)
			}
			stopped = nil
		}
		x.actor = actor
	}
	notStarted := o.report.NotStarted
	if o, ok = x.end(o, stopped); !ok {
		return
	}
	o.report.NotStarted = append(notStarted, o.report.NotStarted...)
	x.finish(o)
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
