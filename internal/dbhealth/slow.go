package dbhealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Turning slow queries on and off, PostgreSQL (plan 0064 A6). The module is loaded at the
// start, so the database's live version is deployed again with the library appended to what
// it already loads. The list being tried reaches that deploy alone (deploy.WithPreload).
// databases.slow_queries is only ever what the live version was started with: it is settled
// from the live deploy when a try has ended, and at the next start when one was cut.

const module = "pg_stat_statements"

var libraryRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_$./-]{1,64}$`) })

// libraries are the names in a value of shared_preload_libraries; false: one is of a shape
// that ServerDock does not put on a command line.
func libraries(value string) ([]string, bool) {
	out := []string{}
	for _, l := range strings.Split(value, ",") {
		l = strings.Trim(l, ` "`)
		switch {
		case l == "":
		case !libraryRe().MatchString(l):
			return nil, false
		case !slices.Contains(out, l):
			out = append(out, l)
		}
	}
	return out, true
}

const (
	setOnNote    = "Slow queries are recorded from now on."
	setOffNote   = "Recording of slow queries is off."
	notSetUp     = "Slow queries cannot be turned on: pg_stat_statements is not set up in a way that ServerDock reads. Nothing was restarted."
	restartLimit = 25 * time.Minute // of the whole change, two deploys and the wait
	writeLimit   = 10 * time.Second // of what is written after the change's own time ran out
)

// SlowSetOut is what databases.slow_queries_set answers, once the database runs again.
type SlowSetOut struct {
	Service string `json:"service"`
	On      bool   `json:"on"`
	Note    string `json:"note"`
}

func (h *Health) slowSet(ctx context.Context, c actions.Call, ref string, on bool) (SlowSetOut, error) {
	out := SlowSetOut{Service: ref, On: on}
	d, err := h.find(ctx, ref)
	if err != nil {
		return out, err
	}
	if d.engine != "postgres" {
		return out, actions.Conflict("slow queries are turned on in PostgreSQL only")
	}
	release, err := h.startChange(d.service)
	if err != nil {
		return out, err
	}
	defer release()
	// A browser that goes away does not stop it half way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.limit)
	defer cancel()
	if d.trying {
		settled, err := h.settleEnded(ctx, d.service)
		if err != nil {
			return out, err
		}
		if !settled {
			return out, actions.Conflict("a change of this is still under way: see the database's deploys")
		}
		if d, err = h.find(ctx, ref); err != nil {
			return out, err
		}
	}
	live, err := deploy.LivePreload(ctx, h.c.DB.R, d.service)
	if err != nil {
		return out, err
	}
	if !on {
		if d.slow == "" {
			return out, actions.Conflict("ServerDock did not turn this on: the database's own configuration loads the module")
		}
		out.Note = setOffNote
		if live == "" {
			// The database does not run with it: there is nothing to restart, and nothing to ask it.
			if err := h.idle(ctx, d.service); err != nil {
				return out, err
			}
			out.Note += " Nothing was restarted."
			return out, h.settle(ctx, d.service)
		}
		return out, h.restart(ctx, c, d, "", live, nil)
	}
	state, a, err := h.ask(ctx, d, agentops.SlowState)
	if err != nil {
		return out, err
	}
	names, ok := libraries(state.Libraries)
	switch {
	case state.Blocked:
		return out, actions.Conflict("%s", notSetUp)
	case ok && slices.Contains(names, module):
		// Loaded already: only the extension is needed, and nothing restarts.
		res, err := h.c.Agent.DBSlowQueries(ctx, h.slowArgs(d, a, agentops.SlowSetup))
		if err != nil {
			return out, said(err)
		}
		if res.Blocked {
			return out, actions.Conflict("%s", notSetUp)
		}
		out.Note = setOnNote + " Nothing was restarted."
		return out, nil
	case !state.Has:
		return out, actions.Conflict("this database's image has no %s", module)
	case !ok:
		return out, actions.Conflict("this database loads libraries whose names ServerDock does not put on a command line: add %s to shared_preload_libraries yourself", module)
	case setsLibraries(d.command):
		return out, actions.Conflict("the start command of this database sets shared_preload_libraries itself: add %s there", module)
	}
	list := strings.Join(append(names, module), ",")
	out.Note = setOnNote
	return out, h.restart(ctx, c, d, list, live, func(ctx context.Context) error { return h.verify(ctx, d, names) })
}

func setsLibraries(commandJSON string) bool {
	var argv []string
	_ = json.Unmarshal([]byte(commandJSON), &argv)
	return slices.ContainsFunc(argv, func(a string) bool {
		return strings.Contains(strings.ReplaceAll(a, "-", "_"), "shared_preload_libraries")
	})
}

func (h *Health) slowArgs(d database, a access, what string) agentops.DBSlowArgs {
	return agentops.DBSlowArgs{Container: a.container, Service: d.service, Engine: d.engine, Admin: a.admin, Password: agentops.Hide(a.password), What: what}
}

func (h *Health) ask(ctx context.Context, d database, what string) (agentops.DBSlowResult, access, error) {
	a, err := h.access(ctx, d)
	if err != nil {
		return agentops.DBSlowResult{}, a, err
	}
	res, err := h.c.Agent.DBSlowQueries(ctx, h.slowArgs(d, a, what))
	return res, a, said(err)
}

// verify waits until the database answers with every library of before and the module, and
// makes the extension. Its error says why it did not.
func (h *Health) verify(ctx context.Context, d database, before []string) error {
	deadline := time.Now().Add(h.answerWait)
	for {
		res, _, err := h.ask(ctx, d, agentops.SlowSetup)
		if err == nil {
			if res.Blocked {
				return actions.Conflict("pg_stat_statements is not set up in a way that ServerDock reads.")
			}
			now, ok := libraries(res.Libraries)
			for _, name := range append(before, module) {
				if !ok || !slices.Contains(now, name) {
					return actions.Conflict("The database runs without %s.", name)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(h.poll):
		}
	}
}

// idle refuses while any work of the service is queued or running: a deploy would wait
// behind a backup, a restore or an upgrade of it.
func (h *Health) idle(ctx context.Context, service int64) error {
	var waiting bool
	if err := h.c.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys WHERE service_id = ? AND status IN ('queued', 'running'))`, service).Scan(&waiting); err != nil {
		return err
	}
	if waiting {
		return actions.Conflict("a deploy of this database is under way: try again when it has ended")
	}
	var kind string
	err := h.c.DB.R.QueryRowContext(ctx, `SELECT kind FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running') LIMIT 1`, jobs.LockKey(service)).Scan(&kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return actions.Conflict("other work of this database is queued or running (%s): try again when it has ended", strings.ReplaceAll(kind, "_", " "))
}

// try is one redeploy with a list, as far as it is known.
type try struct {
	number                  int
	ended                   bool
	status, reason, appSafe string
}

// restart deploys the database again with list; before is what its live version loads. A
// deploy that fails has started the previous container again by itself; a database that
// runs and does not pass check is deployed once more with before.
func (h *Health) restart(ctx context.Context, c actions.Call, d database, list, before string, check func(context.Context) error) error {
	var active int
	err := h.c.DB.R.QueryRowContext(ctx, `SELECT y.number FROM services s JOIN deploys y ON y.id = s.active_deploy_id WHERE s.id = ?`, d.service).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("this database is not deployed")
	} else if err != nil {
		return err
	}
	if err := h.idle(ctx, d.service); err != nil {
		return err
	}
	// A redeploy applies what is saved: then "as before" would not be true.
	unapplied, err := deploy.Unapplied(ctx, h.c.DB, d.service)
	if err != nil {
		return err
	}
	if len(unapplied) > 0 {
		return actions.Conflict("This database has saved changes that are not deployed (%s). Deploy them first, on the service page of %s.", strings.Join(unapplied, ", "), d.ref)
	}
	first, err := h.redeploy(ctx, c, d, active, list)
	if err != nil {
		return err
	}
	if !first.ended {
		if h.stopWaiting(ctx, c, d, first) {
			return actions.Conflict("Deploy #%d did not start: it waited behind other work of this database, such as a backup. It was cancelled, and nothing was changed.", first.number)
		}
		return actions.Conflict("Still working: see deploy #%d.", first.number)
	}
	if err := h.settle(ctx, d.service); err != nil {
		return err
	}
	if first.status != "succeeded" {
		return failed(first, list != "")
	}
	if check == nil {
		return nil
	}
	why := check(ctx)
	if why == nil {
		return nil
	}
	// The change's time may be used up: taking it back has its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.limit)
	defer cancel()
	started := fmt.Sprintf("The database started with it, but: %s", why.Error())
	back, err := h.redeploy(ctx, c, d, first.number, before)
	switch {
	case err != nil:
		// The error may be the program's or the database's own: only a sentence for a person goes out.
		reason := ""
		var said *actions.UserError
		if errors.As(err, &said) {
			reason = " (" + said.Msg + ")"
		} else {
			h.c.Log.Warn("database health: taking the slow query setting back could not be queued", "service", d.ref, "err", err.Error())
		}
		return actions.Conflict("%s Taking it back could not be queued%s, so it still runs with it: turn it off here.", started, reason)
	case !back.ended:
		if h.stopWaiting(ctx, c, d, back) {
			return actions.Conflict("%s Taking it back waited behind other work and was cancelled, so it still runs with it: turn it off here.", started)
		}
		return actions.Conflict("%s Still working on taking it back: see deploy #%d.", started, back.number)
	}
	if err := h.settle(ctx, d.service); err != nil {
		return err
	}
	if back.status != "succeeded" {
		return actions.Conflict("%s Deploying it again without it did not succeed (deploy #%d, %s). Look at the database.", started, back.number, back.status)
	}
	return actions.Conflict("%s The setting was taken back and the database was deployed again as before. Deploy #%d has the log lines.", started, first.number)
}

// failed says how a deploy that did not succeed ended, and no more than is known.
func failed(t try, on bool) error {
	word := "without"
	if on {
		word = "with"
	}
	switch {
	case t.status == "superseded":
		return actions.Conflict("Deploy #%d was replaced by a newer one. This change was not made: see the database's deploys.", t.number)
	case t.status == "cancelled":
		return actions.Conflict("Deploy #%d was cancelled. This change was not made.", t.number)
	case t.status == "failed" && t.appSafe == "yes":
		return actions.Conflict("The deploy %s it failed, and the database was started as before. Deploy #%d has the log lines.", word, t.number)
	}
	how := t.status
	if t.reason != "" {
		how += ", " + t.reason
	}
	return actions.Conflict("Deploy #%d did not succeed (%s). This change was not made. Look at the database: ServerDock does not know that it runs.", t.number, how)
}

// redeploy runs the live version again with list and waits for its end. An error: nothing
// was queued. A try that has not ended is one whose end is not known.
func (h *Health) redeploy(ctx context.Context, c actions.Call, d database, live int, list string) (try, error) {
	var t try
	raw, err := json.Marshal(map[string]any{"service": d.ref, "deploy": live})
	if err != nil {
		return t, err
	}
	if err := h.mark(ctx, d.service); err != nil {
		return t, err
	}
	res, err := h.c.Registry.Invoke(deploy.WithPreload(ctx, d.service, list), c.Actor, "services.redeploy", raw, actions.Options{RequestID: c.RequestID})
	if err != nil {
		if serr := h.settle(ctx, d.service); serr != nil {
			return t, serr
		}
		return t, err
	}
	queued, err := json.Marshal(res.Out)
	if err != nil {
		return t, err
	}
	var q struct {
		Deploy int `json:"deploy"`
	}
	if err := json.Unmarshal(queued, &q); err != nil {
		return t, err
	}
	t.number = q.Deploy
	for {
		// A status that cannot be read once is read again: it says nothing about the deploy.
		if err := h.status(ctx, d.service, &t); err == nil && t.status != "queued" && t.status != "running" {
			t.ended = true
			return t, nil
		}
		select {
		case <-ctx.Done():
			return t, nil
		case <-time.After(h.poll):
		}
	}
}

func (h *Health) status(ctx context.Context, service int64, t *try) error {
	return h.c.DB.R.QueryRowContext(ctx, `SELECT status, ifnull(reason_code, ''), ifnull(app_safe, '') FROM deploys WHERE service_id = ? AND number = ?`, service, t.number).
		Scan(&t.status, &t.reason, &t.appSafe)
}

// stopWaiting cancels a deploy that has not started, and settles; false: it may still run.
func (h *Health) stopWaiting(ctx context.Context, c actions.Call, d database, t try) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
	defer cancel()
	if err := h.status(ctx, d.service, &t); err != nil || t.status != "queued" {
		return false
	}
	raw, err := json.Marshal(map[string]any{"service": d.ref, "number": t.number})
	if err != nil {
		return false
	}
	res, err := h.c.Registry.Invoke(ctx, c.Actor, "deploys.cancel", raw, actions.Options{RequestID: c.RequestID})
	if err != nil {
		return false
	}
	out, err := json.Marshal(res.Out)
	var got struct {
		Status string `json:"status"`
	}
	if err != nil || json.Unmarshal(out, &got) != nil || got.Status != "cancelled" {
		return false
	}
	if err := h.settle(ctx, d.service); err != nil {
		h.c.Log.Warn("database health: the slow query setting could not be settled", "service", d.ref, "err", err.Error())
	}
	return true
}

// mark says that a list is being tried.
func (h *Health) mark(ctx context.Context, service int64) error {
	return h.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE databases SET slow_queries_trying = 1 WHERE service_id = ?`, service)
		return err
	})
}

// settle makes the stored list what the live version was started with.
func (h *Health) settle(ctx context.Context, service int64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeLimit)
	defer cancel()
	list, err := deploy.LivePreload(ctx, h.c.DB.R, service)
	if err != nil {
		return err
	}
	return h.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE databases SET slow_queries = ?, slow_queries_trying = 0 WHERE service_id = ?`, list, service)
		return err
	})
}

// settleEnded settles unless a deploy of the service may still change what is live.
func (h *Health) settleEnded(ctx context.Context, service int64) (bool, error) {
	var waiting bool
	if err := h.c.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys WHERE service_id = ? AND status IN ('queued', 'running'))`, service).Scan(&waiting); err != nil || waiting {
		return false, err
	}
	return true, h.settle(ctx, service)
}

// Settle looks after the tries that a stop of ServerDock cut off. It is called once at
// start, when the deploys that were running have been ended; one that is still queued is
// looked at again when the database's health is read.
func (h *Health) Settle(ctx context.Context) {
	rows, err := h.c.DB.R.QueryContext(ctx, `SELECT service_id FROM databases WHERE slow_queries_trying = 1`)
	if err != nil {
		h.c.Log.Warn("database health: the slow query settings could not be read", "err", err.Error())
		return
	}
	var services []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			services = append(services, id)
		}
	}
	rows.Close()
	for _, id := range services {
		if _, err := h.settleEnded(ctx, id); err != nil {
			h.c.Log.Warn("database health: the slow query setting could not be settled", "service_id", id, "err", err.Error())
		}
	}
}
