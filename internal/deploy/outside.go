package deploy

// After a restore of ServerDock (plan 0054 D6). The restored database is older than the server:
// it does not know the apps added since the backup, and it calls another version live than the
// one that runs for the apps deployed since. Their containers are "outside". They are not
// orphans: nothing removes them until a person decides, and no second version of the app is
// started beside one. "Deploy again" stops them before the new version starts, and they come
// back when that deploy fails.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// outsideMessage is why an app is not restarted or moved while it has an outside container.
const outsideMessage = "a newer version of this app runs outside ServerDock since the restore: deploy it again first"

// outsideStopGrace is the stop grace of an app nothing is known of.
const outsideStopGrace = 10

// stoppedOutsideKey is the meta row that names the outside containers a deploy stopped, so that
// a kill in the middle of it is repaired by the next resync.
func stoppedOutsideKey(service int64) string {
	return "restore_stopped:" + strconv.FormatInt(service, 10)
}

// outsideRule says whether a container of deploy is outside. mark is the restore's raised deploy
// counter (0: never restored), active the service's live deploy (0: none, or no such service on
// this server), activeRunning whether a container of the active deploy runs.
//
// Outside are: a container from before the restore whose deploy has no row, and one whose row
// never committed while the live version does not run (a deploy that was under way when the
// backup was made committed afterwards, and its container is the only one of the app). Once the
// app was deployed again, everything older is an ordinary orphan. When the row cannot be read
// the container counts as outside: nothing is removed on a guess.
func outsideRule(ctx context.Context, q rowQuerier, mark, active, deploy int64, activeRunning bool) bool {
	if mark == 0 || deploy > mark || active > mark || deploy == active {
		return false
	}
	var committed bool
	err := q.QueryRowContext(ctx, `SELECT committed_at IS NOT NULL FROM deploys WHERE id = ?`, deploy).Scan(&committed)
	if err != nil {
		return true
	}
	return !committed && !activeRunning
}

func upState(state string) bool {
	return state == StateRunning || state == StateRestarting || state == "paused"
}

// serviceContainer is one container of a service as Docker has it now.
type serviceContainer struct {
	id      string
	deploy  int64
	up      bool
	outside bool
}

// serviceContainers lists a service's containers of this install on one server and says which of
// them are outside. It fails when any of them cannot be looked at.
func serviceContainers(ctx context.Context, ops interface {
	ContainerList(context.Context) (agentops.ListResult, error)
	ContainerInspect(context.Context, string) (agentops.ContainerState, error)
}, q rowQuerier, service int64) ([]serviceContainer, error) {
	marks, err := statebackup.ReadMarks(ctx, q)
	if err != nil {
		return nil, err
	}
	var active int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(active_deploy_id, 0) FROM services WHERE id = ?`, service).Scan(&active); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	list, err := ops.ContainerList(ctx)
	if err != nil {
		return nil, err
	}
	var out []serviceContainer
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != strconv.FormatInt(service, 10) {
			continue
		}
		dep, err := strconv.ParseInt(c.Labels.Deploy, 10, 64)
		if err != nil || dep < 1 {
			continue
		}
		st, err := ops.ContainerInspect(ctx, c.ID)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Owned {
			continue
		}
		out = append(out, serviceContainer{id: c.ID, deploy: dep, up: st.Running || st.Restarting})
	}
	activeUp := slices.ContainsFunc(out, func(c serviceContainer) bool { return c.deploy == active && c.up })
	for i := range out {
		out[i].outside = outsideRule(ctx, q, marks.Deploy, active, out[i].deploy, activeUp)
	}
	return out, nil
}

// outsideOnly says that the restore explains every second version there is: the service has
// outside containers, and nothing else of another version than the live one runs.
func outsideOnly(cs []serviceContainer) bool {
	found := false
	for _, c := range cs {
		if c.outside {
			found = true
		} else if c.up {
			return false
		}
	}
	return found
}

// restoredNotDeployed: there was a restore, and the service was not deployed since. Database
// only, for the check that is made when a deploy is queued.
func restoredNotDeployed(ctx context.Context, q rowQuerier, active int64) (bool, error) {
	marks, err := statebackup.ReadMarks(ctx, q)
	return err == nil && marks.Deploy > 0 && active <= marks.Deploy, err
}

// ---- the resync's part ----

// restartOutside starts again the outside containers that a deploy of this app stopped and
// that are still recorded: the deploy did not commit, and it ended without starting them (a
// kill). Not while anything else of the app runs.
func (p *pass) restartOutside(sv *rsvc, mine []*rcItem) {
	rc := p.rc
	ids, err := stoppedOutside(p.ctx, rc.cfg.DB.R, sv.id)
	if err != nil {
		rc.cfg.Log.Warn("what a deploy had stopped could not be read; nothing is started", "service", sv.id, "err", err.Error())
		return
	}
	if len(ids) == 0 {
		return
	}
	for _, it := range mine {
		if !it.gone && upState(it.c.State) && !slices.Contains(ids, it.listed.ID) {
			return
		}
	}
	raw, _ := json.Marshal(StartOutsideIn{Service: sv.id})
	if _, err := rc.cfg.Act.Invoke(p.ctx, ActionStartOutside, raw, actions.Options{}); err != nil {
		p.noteErr(sv.id, err)
		rc.leftOpen("starting an app that runs outside ServerDock")
		rc.retryLater(sv.id)
		rc.cfg.Log.Warn("the containers a failed deploy had stopped could not be started; it is tried again", "service", sv.id, "err", agent.CleanText(err.Error(), 200))
	}
}

func stoppedOutside(ctx context.Context, q rowQuerier, service int64) ([]string, error) {
	var raw string
	switch err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, stoppedOutsideKey(service)).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// startStoppedOutside starts the recorded containers of a service and forgets the record. It
// refuses while another container of the service runs: two versions must never run.
func startStoppedOutside(ctx context.Context, ops interface {
	ContainerList(context.Context) (agentops.ListResult, error)
	ContainerInspect(context.Context, string) (agentops.ContainerState, error)
	ContainerStart(context.Context, string) error
}, db interface {
	rowQuerier
	execer
}, service int64) (int, error) {
	ids, err := stoppedOutside(ctx, db, service)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	// What a person stopped since stays stopped (plan 0052).
	if down, err := keptDown(ctx, db, service); err != nil || down {
		return 0, err
	}
	cs, err := serviceContainers(ctx, ops, db, service)
	if err != nil {
		return 0, err
	}
	for _, c := range cs {
		if c.up && !slices.Contains(ids, c.id) {
			return 0, errors.New("another version of the service is running")
		}
	}
	started := 0
	var failed error
	for _, c := range cs {
		if c.up || !slices.Contains(ids, c.id) {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, RemoveBound)
		err := ops.ContainerStart(sctx, c.id)
		cancel()
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		started++
	}
	if failed != nil {
		return started, failed
	}
	_, err = db.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, stoppedOutsideKey(service))
	return started, err
}

// ---- "Deploy again" (the runner) ----

// stopOutside stops this app's outside containers before anything of the new version starts,
// when both would write to the same data: an app with a volume or a stop-first one. They are
// stopped, not removed: nothing else describes them, so they could not be made again.
func (rn *run) stopOutside(ctx context.Context) *failure {
	if !rn.stopFirst && len(rn.snap.Mounts) == 0 && rn.snap.Switch == nil {
		return nil
	}
	db := rn.r.cfg.DB
	marks, err := statebackup.ReadMarks(ctx, db.R)
	if err != nil {
		return rn.dbFailure(ctx, err)
	}
	if marks.Deploy == 0 {
		return nil
	}
	cs, err := serviceContainers(ctx, rn.r.cfg.Ops, db.R, rn.svc.id)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "Docker could not look for the version that runs outside ServerDock: " + rn.opText(err, "no answer")}
	}
	var ids []string
	for _, c := range cs {
		if c.outside && c.up {
			ids = append(ids, c.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// Written before the first stop.
	all, err := stoppedOutside(ctx, db.R, rn.svc.id)
	if err != nil {
		return rn.dbFailure(ctx, err)
	}
	all = append(all, ids...)
	slices.Sort(all)
	raw, _ := json.Marshal(slices.Compact(all))
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, stoppedOutsideKey(rn.svc.id), string(raw))
		return err
	}); err != nil {
		return rn.dbFailure(ctx, err)
	}
	rn.stoppedOutside = true
	grace := rn.snap.StopGraceS
	var failed error
	for _, id := range ids {
		// Not cancellable, as the stop of a previous version: see stopOldFirst.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(grace)*time.Second+StopExtra)
		err := rn.r.cfg.Ops.ContainerStop(sctx, id, grace)
		cancel()
		if err != nil && !agentops.IsCode(err, agent.CodeNotFound) && failed == nil {
			failed = err
		}
	}
	if failed != nil {
		return &failure{code: CodeStopFailed, msg: "the version that runs outside ServerDock could not be stopped, so the new one is not started: " + rn.opText(failed, "Docker did not answer")}
	}
	if ctx.Err() != nil {
		return rn.ctxFailure(ctx)
	}
	rn.trace("outside_stopped")
	return nil
}

// startOutsideAgain ends a failed "Deploy again": what stopOutside stopped is started, now that
// the candidate is gone. When it cannot be, the record stays and the resync tries again.
func (rn *run) startOutsideAgain(f *failure) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), max(rn.cleanupBound(), RemoveBound))
	defer cancel()
	n, err := startStoppedOutside(ctx, rn.r.cfg.Ops, splitDB{rn.r.cfg.DB.R, rn.r.cfg.DB.W}, rn.svc.id)
	switch {
	case err != nil:
		f.appSafe = AppSafeNo
		f.msg += "; the container that ran before this deploy could not be started again: it is tried again after the next check"
		rn.r.cfg.Log.Warn("the containers stopped for a deploy could not be started again", "deploy", rn.deploy, "err", agent.CleanText(err.Error(), 200))
	case n > 0:
		f.msg += "; the container that ran before this deploy was started again"
	}
}

// forgetOutside drops the record after the commit: the old containers are ordinary orphans now.
func (rn *run) forgetOutside() {
	rn.soft("the record of the containers stopped for this deploy", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, stoppedOutsideKey(rn.svc.id))
		return err
	})
}

// keptByRestore: the service is flagged versions_kept only because of what the restore left
// (the boot pass flags a stop-first deploy that was under way when the backup was made), so a
// deploy by hand may go on.
func (rn *run) keptByRestore(ctx context.Context) (bool, error) {
	cs, err := serviceContainers(ctx, rn.r.cfg.Ops, rn.r.cfg.DB.R, rn.svc.id)
	if err != nil {
		return false, err
	}
	return outsideOnly(cs), nil
}

// execer and splitDB let the same code write through the store's writer.
type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type splitDB struct {
	rowQuerier
	execer
}

// ---- apps that run outside ServerDock ----

// OutsideApp is an app with containers that ServerDock does not manage since a restore.
type OutsideApp struct {
	Service int64  `json:"service" doc:"the id its containers carry"`
	Name    string `json:"name" doc:"project/service, or the containers' name when ServerDock does not know the app"`
	Server  string `json:"server,omitempty"`
	// Known: the app is in ServerDock ("deploy it again"); else it was added after the backup
	// and can only be removed.
	Known   bool `json:"known"`
	Running bool `json:"running"`
}

// outsideApps lists them on one server.
func (r *Runner) outsideApps(ctx context.Context, server string) ([]OutsideApp, error) {
	list, err := r.cfg.Ops.ContainerList(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[int64]string{}
	for _, c := range list.Containers {
		id, err := strconv.ParseInt(c.Labels.Service, 10, 64)
		if err != nil || id < 1 || c.Unowned {
			continue
		}
		seen[id] = c.Name
	}
	var out []OutsideApp
	for id, container := range seen {
		cs, err := serviceContainers(ctx, r.cfg.Ops, r.cfg.DB.R, id)
		if err != nil {
			return nil, err
		}
		app := OutsideApp{Service: id, Server: server}
		found := false
		for _, c := range cs {
			if c.outside {
				found, app.Running = true, app.Running || c.up
			}
		}
		if !found {
			continue
		}
		var project, name string
		switch err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name, s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id).Scan(&project, &name); {
		case errors.Is(err, sql.ErrNoRows):
			app.Name = outsideName(container)
		case err != nil:
			return nil, err
		default:
			app.Known, app.Name = true, project+"/"+name
		}
		out = append(out, app)
	}
	slices.SortFunc(out, func(a, b OutsideApp) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// outsideName is sd-<project>-<service>-d<deploy>-a<attempt> without what changes per deploy.
func outsideName(container string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(container, "/"), "sd-")
	if i := strings.LastIndex(name, "-d"); i > 0 {
		name = name[:i]
	}
	return agent.CleanText(name, 128)
}

// OutsideApps lists what runs outside ServerDock here and on the enrolled servers. unchecked
// names the servers that could not be asked.
func (r *Runner) OutsideApps(ctx context.Context) (apps []OutsideApp, unchecked []string, err error) {
	marks, err := statebackup.ReadMarks(ctx, r.cfg.DB.R)
	if err != nil || marks.Deploy == 0 {
		return nil, nil, err
	}
	if apps, err = r.outsideApps(ctx, ""); err != nil {
		return nil, nil, err
	}
	names, err := r.enrolled(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		rr, release := r.pick(ctx, Server{Name: n})
		var more []OutsideApp
		err := rr.pickErr
		if err == nil {
			more, err = rr.outsideApps(rr.leaseCtx(ctx), n)
		}
		release()
		if err != nil {
			unchecked = append(unchecked, n)
			continue
		}
		apps = append(apps, more...)
	}
	return apps, unchecked, nil
}

func (r *Runner) enrolled(ctx context.Context) ([]string, error) {
	if r.cfg.Servers == nil {
		return nil, nil
	}
	rows, err := r.cfg.DB.R.QueryContext(ctx, `SELECT name FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// removeOutside takes away the containers of one app ServerDock does not know. Each one is
// checked here: of this installation, from before the restore, and without a row. Volumes stay.
func (r *Runner) removeOutside(ctx context.Context, service int64, confirm string) (int, []string, error) {
	var known bool
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ?)`, service).Scan(&known); err != nil {
		return 0, nil, err
	}
	if known {
		return 0, nil, errOutsideKnown
	}
	servers := []string{""}
	more, err := r.enrolled(ctx)
	if err != nil {
		return 0, nil, err
	}
	servers = append(servers, more...)
	// Twice: every name is checked before the first container is stopped.
	var unchecked []string
	removed, matched := 0, false
	for _, remove := range []bool{false, true} {
		unchecked, matched = nil, false
		for _, server := range servers {
			rr, release := r, func() {}
			if server != "" {
				rr, release = r.pick(ctx, Server{Name: server})
			}
			if rr.pickErr != nil {
				unchecked = append(unchecked, server)
				release()
				continue
			}
			n, found, err := rr.removeOutsideHere(rr.leaseCtx(ctx), service, confirm, remove)
			release()
			removed, matched = removed+n, matched || found
			if err != nil {
				return removed, unchecked, err
			}
		}
		if !matched {
			if len(unchecked) > 0 {
				return 0, unchecked, fmt.Errorf("%w; these servers could not be asked: %s", errOutsideName, strings.Join(unchecked, ", "))
			}
			return 0, nil, errOutsideName
		}
	}
	if r.cfg.Nets != nil {
		for _, server := range servers {
			r.cfg.Nets.repairIfRestored(ctx, server)
		}
	}
	return removed, unchecked, nil
}

var (
	errOutsideKnown = errors.New("ServerDock knows this app: deploy it again instead")
	errOutsideName  = errors.New("no app that runs outside ServerDock has this id and name")
)

func (r *Runner) removeOutsideHere(ctx context.Context, service int64, confirm string, remove bool) (removed int, found bool, err error) {
	cs, err := serviceContainers(ctx, r.cfg.Ops, r.cfg.DB.R, service)
	if err != nil {
		return 0, false, err
	}
	for _, c := range cs {
		if !c.outside {
			continue
		}
		st, err := r.cfg.Ops.ContainerInspect(ctx, c.id)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return removed, found, err
		}
		if outsideName(st.Name) != confirm {
			return removed, found, errOutsideName
		}
		found = true
		if !remove {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, outsideStopGrace*time.Second+StopExtra)
		err = r.cfg.Ops.ContainerStop(sctx, c.id, outsideStopGrace)
		cancel()
		if err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			return removed, found, fmt.Errorf("a container could not be stopped: %w", err)
		}
		rctx, rcancel := context.WithTimeout(ctx, RemoveBound)
		err = r.cfg.Ops.ContainerRemove(rctx, c.id)
		rcancel()
		if err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			return removed, found, fmt.Errorf("a container could not be removed: %w", err)
		}
		r.cfg.Tracker.Untrack(c.id)
		removed++
	}
	return removed, found, nil
}

// ActionOutsideRemove removes the containers of an app that ServerDock does not know.
const ActionOutsideRemove = "state.outside_remove"

// OutsideRemoveIn is its input. The name is typed by the person.
type OutsideRemoveIn struct {
	ID   int64  `json:"id" doc:"the id of the app, as the restore page lists it"`
	Name string `json:"name" doc:"the app's name, typed to confirm"`
}

// Validate implements actions.Validator.
func (in OutsideRemoveIn) Validate() error {
	if in.ID < 1 {
		return errors.New("id must be an id")
	}
	if in.Name == "" || len(in.Name) > 128 {
		return errors.New("type the app's name")
	}
	return nil
}

// OutsideRemoveOut is its output.
type OutsideRemoveOut struct {
	Removed int `json:"removed" doc:"how many containers were removed; volumes stay"`
	// Unchecked are the servers that did not answer: the app may still run there.
	Unchecked []string `json:"unchecked,omitempty" doc:"servers that could not be asked"`
}

// RegisterOutsideActions registers state.outside_remove.
func RegisterOutsideActions(reg *actions.Registry, r *Runner) {
	actions.Register(reg, actions.Def[OutsideRemoveIn, OutsideRemoveOut]{
		Name: ActionOutsideRemove, Summary: "Remove the containers of an app that runs outside ServerDock since a restore, because the restored state does not know it. Its volumes stay. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in OutsideRemoveIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in OutsideRemoveIn) (OutsideRemoveOut, error) {
			n, unchecked, err := r.removeOutside(ctx, in.ID, in.Name)
			switch {
			case errors.Is(err, errOutsideKnown), errors.Is(err, errOutsideName):
				return OutsideRemoveOut{Removed: n, Unchecked: unchecked}, actions.Conflict("%s", err.Error())
			case err != nil:
				return OutsideRemoveOut{Removed: n, Unchecked: unchecked}, errors.New(agent.CleanText(err.Error(), 240))
			}
			return OutsideRemoveOut{Removed: n, Unchecked: unchecked}, nil
		},
	})
}
