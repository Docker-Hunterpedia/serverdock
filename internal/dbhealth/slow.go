package dbhealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Turning slow queries on and off, PostgreSQL (plan 0064 A6). The module is loaded at the
// start, so the database's live version is deployed again with the library appended to what
// it already loads; databases.slow_queries holds the list. What does not come up is taken
// back.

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
	didNotStart  = "The database did not start with it. The setting was taken back and the database was started as before."
	stillDown    = "The setting was taken back, but the database did not start again: see its last deploy."
	restartLimit = 25 * time.Minute // of the whole change, two deploys and the wait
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
	release, err := h.take(d.service)
	if err != nil {
		return out, err
	}
	defer release()
	// A browser that goes away does not stop it half way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartLimit)
	defer cancel()
	if !on {
		if d.slow == "" {
			return out, actions.Conflict("ServerDock did not turn this on: the database's own configuration loads the module")
		}
		out.Note = setOffNote
		return out, h.restart(ctx, c, d, "", d.slow, nil)
	}
	state, a, err := h.ask(ctx, d, agentops.SlowState)
	if err != nil {
		return out, err
	}
	names, ok := libraries(state.Libraries)
	switch {
	case ok && slices.Contains(names, module):
		// Loaded already: only the extension is needed, and nothing restarts.
		if _, err := h.c.Agent.DBSlowQueries(ctx, h.slowArgs(d, a, agentops.SlowSetup)); err != nil {
			return out, said(err)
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
	return out, h.restart(ctx, c, d, list, d.slow, func(ctx context.Context) error { return h.verify(ctx, d, names) })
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
// makes the extension.
func (h *Health) verify(ctx context.Context, d database, before []string) error {
	deadline := time.Now().Add(h.answerWait)
	for {
		res, _, err := h.ask(ctx, d, agentops.SlowSetup)
		if err == nil {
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
			return ctx.Err()
		case <-time.After(h.poll):
		}
	}
}

func (h *Health) setList(ctx context.Context, service int64, list string) error {
	return h.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE databases SET slow_queries = ? WHERE service_id = ?`, list, service)
		return err
	})
}

// restart stores list and deploys the database again. A deploy that fails has started the
// previous container again by itself; a database that runs and does not pass check is
// deployed once more with the list of before. In both cases the list of before is stored.
func (h *Health) restart(ctx context.Context, c actions.Call, d database, list, before string, check func(context.Context) error) error {
	var active int
	err := h.c.DB.R.QueryRowContext(ctx, `SELECT y.number FROM services s JOIN deploys y ON y.id = s.active_deploy_id WHERE s.id = ?`, d.service).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("this database is not deployed")
	} else if err != nil {
		return err
	}
	var waiting bool
	if err := h.c.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys WHERE service_id = ? AND status IN ('queued', 'running'))`, d.service).Scan(&waiting); err != nil {
		return err
	}
	if waiting {
		return actions.Conflict("a deploy of this database is under way: try again when it has ended")
	}
	if err := h.setList(ctx, d.service, list); err != nil {
		return err
	}
	number, ok, err := h.redeploy(ctx, c, d, active)
	if err != nil || !ok {
		if werr := h.setList(ctx, d.service, before); werr != nil {
			return werr
		}
		if err != nil {
			return err
		}
		return actions.Conflict("%s Deploy #%d has the log lines.", didNotStart, number)
	}
	if check == nil {
		return nil
	}
	failed := check(ctx)
	if failed == nil {
		return nil
	}
	if err := h.setList(ctx, d.service, before); err != nil {
		return err
	}
	if _, ok, err := h.redeploy(ctx, c, d, number); err != nil || !ok {
		return actions.Conflict("%s", stillDown)
	}
	return actions.Conflict("%s Deploy #%d has the log lines.", didNotStart, number)
}

// redeploy runs the live version again and waits for its end.
func (h *Health) redeploy(ctx context.Context, c actions.Call, d database, live int) (number int, succeeded bool, err error) {
	raw, err := json.Marshal(map[string]any{"service": d.ref, "deploy": live})
	if err != nil {
		return 0, false, err
	}
	res, err := h.c.Registry.Invoke(ctx, c.Actor, "services.redeploy", raw, actions.Options{RequestID: c.RequestID})
	if err != nil {
		return 0, false, err
	}
	queued, err := json.Marshal(res.Out)
	if err != nil {
		return 0, false, err
	}
	var q struct {
		Deploy int `json:"deploy"`
	}
	if err := json.Unmarshal(queued, &q); err != nil {
		return 0, false, err
	}
	for {
		var status string
		if err := h.c.DB.R.QueryRowContext(ctx, `SELECT status FROM deploys WHERE service_id = ? AND number = ?`, d.service, q.Deploy).Scan(&status); err != nil {
			return q.Deploy, false, err
		}
		if status != "queued" && status != "running" {
			return q.Deploy, status == "succeeded", nil
		}
		select {
		case <-ctx.Done():
			return q.Deploy, false, actions.Conflict("the deploy did not end in time: see the database's deploys")
		case <-time.After(h.poll):
		}
	}
}
