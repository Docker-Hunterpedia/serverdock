package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A volume copy with "Stop the app" (plan 0042). The control plane keeps the app's commands
// and its page; the agent stops and starts the containers itself, inside volume_out, so that the
// app comes back even when ServerDock is gone.

// AppHold is an app that is ready to be stopped for a copy.
type AppHold struct {
	// Containers are the live version's running containers, the web copies first; none when
	// the app does not run.
	Containers []string
	Grace      int
	release    func(ctx context.Context) error
}

// Release checks that the app answers again (every web copy, and the other containers that
// were stopped run), takes the maintenance page down and lets the
// commands run. It does all three whatever happens; the error says the app did not answer.
func (h *AppHold) Release(ctx context.Context) error {
	if h.release == nil {
		return nil
	}
	f := h.release
	h.release = nil
	return f(ctx)
}

// CommandRunningError refuses a copy with Stop (or a switch) while a command of the app runs:
// it has a container of its own on the same volumes.
type CommandRunningError struct{ Name string }

func (e *CommandRunningError) Error() string {
	return e.Name + " is running: wait for its end, or stop it"
}

// RunningCommand names a command of the service that runs now, "" when none does.
func (r *Runner) RunningCommand(ctx context.Context, service int64) (string, error) {
	return RunningCommand(ctx, r.cfg.DB, service)
}

// RunningCommand is Runner.RunningCommand for a caller without the runner.
func RunningCommand(ctx context.Context, db *store.Store, service int64) (string, error) {
	var name string
	err := db.R.QueryRowContext(ctx, `SELECT CASE t.kind WHEN 'cron' THEN 'the scheduled job ' || COALESCE(c.name, '') WHEN 'run' THEN 'a one-off command' ELSE 'a deploy command' END
		FROM task_runs t LEFT JOIN cron_jobs c ON c.id = t.cron_id WHERE t.service_id = ? AND t.state = 'running' LIMIT 1`, service).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// HoldApp readies the app of this server's service for a copy with Stop: refused while a
// command runs, the scheduled jobs held, the maintenance page up. The caller holds the
// service's lock and calls Release.
func (r *Runner) HoldApp(ctx context.Context, service int64) (*AppHold, error) {
	rr, done, local, err := r.onItsServer(ctx, service)
	if err != nil {
		return nil, err
	}
	if !local { // the same, with that server's containers and routes; its lease lasts until the release
		if rr.lease != nil && rr.lease.caller != nil {
			rr.lost = rr.lease.caller.s.Closed()
		}
		h, err := rr.HoldApp(rr.leaseCtx(ctx), service)
		if err != nil {
			done()
			return nil, err
		}
		release := h.release
		h.release = func(ctx context.Context) error {
			defer done()
			return release(rr.leaseCtx(ctx))
		}
		return h, nil
	}
	if name, err := r.RunningCommand(ctx, service); err != nil {
		return nil, err
	} else if name != "" {
		return nil, &CommandRunningError{Name: name}
	}
	var active sql.NullInt64
	var raw string
	var grace int
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.active_deploy_id, COALESCE(d.snapshot_json, ''), s.stop_grace_s FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).
		Scan(&active, &raw, &grace); err != nil {
		return nil, err
	}
	commands := func() {}
	if r.cfg.HoldTasks != nil {
		commands = r.cfg.HoldTasks(ctx, service)
	}
	h := &AppHold{Grace: grace, release: func(context.Context) error { commands(); return nil }}
	if !active.Valid {
		return h, nil
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		commands()
		return nil, err
	}
	live, err := r.liveVersion(ctx, service, active.Int64)
	if err != nil {
		commands()
		return nil, err
	}
	// What runs now is stopped for the copy and comes back. One that somebody had stopped is left
	// alone by the copy; the resync after the job starts it, as it does for any live version
	// (this server's and, for a volume job, an enrolled one's).
	held := slices.DeleteFunc(live, func(c liveContainer) bool { return !c.Running })
	if len(held) == 0 { // nothing runs, so there is nothing to stop and no page to put up
		return h, nil
	}
	// Before the page goes up: an agent without instances/1 stops one container only.
	if len(held) > 1 && r.lease != nil && !r.lease.HasCap(agent.CapInstances) {
		commands()
		return nil, actions.Conflict("update the agent of %s first: it cannot stop an app of several containers for a copy", r.server.Name)
	}
	for _, c := range held {
		h.Containers = append(h.Containers, c.ID)
	}
	h.Grace = snap.StopGraceS
	if err := r.cfg.Routes.SetOverride(ctx, service, Override{Kind: OverrideMaintenance}); err != nil && !errors.Is(err, ErrRoutesNotReady) {
		r.cfg.Log.Warn("the maintenance page could not be put up for a volume copy", "service", service, "err", err.Error())
	}
	h.release = func(ctx context.Context) error {
		defer commands()
		err := r.awaitHealthy(ctx, service, active.Int64, held, snap)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
		defer cancel()
		if cerr := r.cfg.Routes.ClearOverride(cctx, service); cerr != nil && !errors.Is(cerr, ErrRoutesNotReady) {
			r.cfg.Log.Warn("the maintenance page could not be taken down", "service", service, "err", cerr.Error())
		}
		return err
	}
	return h, nil
}

// answers is one look at whether the container runs and passes its health check.
func (r *Runner) answers(ctx context.Context, id, target string, snap Snapshot) bool {
	h := snap.Health
	st, err := r.cfg.Ops.ContainerInspect(ctx, id)
	if err != nil || !st.Running || st.Restarting {
		return false
	}
	if h.Kind == "running" {
		return true
	}
	args := agentops.HealthArgs{Target: target, Kind: agentops.KindTCP, Path: h.Path, TimeoutMS: agentops.MaxHealthMS}
	switch h.Kind {
	case "http":
		args.Kind = agentops.KindHTTP
	case HealthContainer:
		args = agentops.HealthArgs{Target: id, Kind: agentops.KindContainer}
	}
	res, err := r.cfg.Ops.HealthCheck(ctx, args)
	return err == nil && res.OK
}

// AppAnswers is one look at whether the app is back: a web copy of the live version runs, and
// each that runs passes its health check. False for anything that cannot be seen. The other
// processes are not asked: a stopped worker does not mean that the app is down.
func (r *Runner) AppAnswers(ctx context.Context, service int64) bool {
	ctx, cancel := context.WithTimeout(ctx, appAnswersBound)
	defer cancel()
	rr, done, local, err := r.onItsServer(ctx, service)
	if err != nil {
		return false
	}
	if !local {
		defer done()
		return rr.AppAnswers(rr.leaseCtx(ctx), service)
	}
	var active int64
	var raw string
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT d.id, d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&active, &raw); err != nil {
		return false
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		return false
	}
	live, err := r.liveVersion(ctx, service, active)
	if err != nil {
		return false
	}
	web := 0
	for _, c := range live {
		if c.Process != "" || !c.Running {
			continue
		}
		if web++; !r.answersAs(ctx, c, snap) {
			return false
		}
	}
	return web > 0
}

// answersAs is answers for one container of the version: a web copy is asked at its address,
// an extra process only has to run.
func (r *Runner) answersAs(ctx context.Context, c liveContainer, snap Snapshot) bool {
	if c.Process != "" {
		snap.Health.Kind = "running"
	}
	return r.answers(ctx, c.ID, net.JoinHostPort(c.IP, strconv.Itoa(snap.ContainerPort)), snap)
}

// appAnswersBound is how long a list waits for that look.
const appAnswersBound = 3 * time.Second

// awaitHealthy waits until the containers that were stopped are back, with the rule of the
// previous version's gate: every web copy that runs answers, the other processes run, and one
// that does not run counts at once, so that it keeps the page up only when no web copy is
// left. The error names the ones that did not come back.
func (r *Runner) awaitHealthy(ctx context.Context, service, deploy int64, held []liveContainer, snap Snapshot) error {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	if r.lost != nil { // an enrolled server whose session ends can say no more: no point in waiting
		go func() {
			select {
			case <-r.lost:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	o := &oldVersion{port: snap.ContainerPort, health: snap.gated(), addr: map[string]string{}, extra: map[string]bool{}, down: map[string]string{}}
	for _, c := range held {
		o.ids = append(o.ids, c.ID)
		o.addr[c.ID], o.extra[c.ID] = c.IP, c.Process != ""
	}
	rn := &run{r: r, jobCtx: ctx, snap: snap, old: o, svc: svcInfo{id: service}}
	reason, unverified := rn.gateOld(ctx)
	select {
	case <-r.lost: // nil for this server
		return errors.New("the server disconnected; the app is looked at when it is back")
	default:
	}
	if reason == "" && !unverified && len(o.down) == 0 {
		return nil
	}
	msg := "the app did not answer after it was started again"
	lctx, lcancel := context.WithTimeout(ctx, recordBound)
	defer lcancel()
	wanted, err := versionInstances(lctx, r.cfg.DB.R, deploy)
	if err != nil || len(wanted) < 2 {
		return errors.New(msg)
	}
	var down []string
	for _, w := range wanted {
		for _, c := range held {
			if why, ok := o.down[c.ID]; ok && c.IP == w.ip {
				down = append(down, w.label()+": "+agent.CleanText(why, 160))
			}
		}
	}
	if len(down) == 0 {
		return errors.New(msg)
	}
	if reason == "" { // a web copy answers: the app is up, without these
		msg = "not every container came back after it was started again"
	}
	return errors.New(msg + " (" + strings.Join(down, "; ") + ")")
}
