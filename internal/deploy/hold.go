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

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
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
	var name string
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT CASE t.kind WHEN 'cron' THEN 'the scheduled job ' || COALESCE(c.name, '') WHEN 'run' THEN 'a one-off command' ELSE 'a deploy command' END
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
	// What runs now is stopped and comes back; what somebody stopped stays stopped.
	held := slices.DeleteFunc(live, func(c liveContainer) bool { return !c.Running })
	if len(held) == 0 { // nothing runs, so there is nothing to stop and no page to put up
		return h, nil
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
		err := r.awaitHealthy(ctx, active.Int64, held, snap)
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
	kind := agentops.KindTCP
	if h.Kind == "http" {
		kind = agentops.KindHTTP
	}
	res, err := r.cfg.Ops.HealthCheck(ctx, agentops.HealthArgs{Target: target, Kind: kind, Path: h.Path, TimeoutMS: agentops.MaxHealthMS})
	return err == nil && res.OK
}

// AppAnswers is one look at whether the service's live version runs and passes its health
// check: false for anything that cannot be seen.
func (r *Runner) AppAnswers(ctx context.Context, service int64) bool {
	ctx, cancel := context.WithTimeout(ctx, appAnswersBound)
	defer cancel()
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
	recorded, err := recordedContainers(ctx, r.cfg.DB.R, active)
	if err != nil {
		return false
	}
	running := map[string]bool{}
	for _, c := range live {
		if c.Running {
			running[c.IP] = true
		}
	}
	// Every container the version should have; one made before there were rows has one.
	if len(recorded) == 0 && len(running) != 1 || !allRun(recorded, running) {
		return false
	}
	for _, c := range live {
		if c.Running && !r.answersAs(ctx, c, snap) {
			return false
		}
	}
	return true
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

// awaitHealthy waits until every container that was stopped is back: the web copies answer
// their health check, the others run.
func (r *Runner) awaitHealthy(ctx context.Context, deploy int64, held []liveContainer, snap Snapshot) error {
	h := snap.Health
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(h.TimeoutS)*time.Second)
	defer cancel()
	ok := make([]bool, len(held))
	for passes := 0; ; {
		inParallel(len(held), func(i int) { ok[i] = r.answersAs(hctx, held[i], snap) })
		if !slices.Contains(ok, false) {
			if passes++; passes >= max(h.Passes, 1) {
				return nil
			}
		} else {
			passes = 0
		}
		select {
		case <-hctx.Done():
			return r.didNotAnswer(ctx, deploy, held, ok)
		case <-time.After(r.cfg.HealthInterval):
		}
	}
}

// didNotAnswer says that the app did not come back and, with several containers, which did not.
func (r *Runner) didNotAnswer(ctx context.Context, deploy int64, held []liveContainer, ok []bool) error {
	msg := "the app did not answer after it was started again"
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
	defer cancel()
	wanted, err := versionInstances(lctx, r.cfg.DB.R, deploy)
	if err != nil || len(wanted) < 2 {
		return errors.New(msg)
	}
	var down []string
	for _, w := range wanted {
		for i, c := range held {
			if c.IP == w.ip && !ok[i] {
				down = append(down, w.label())
			}
		}
	}
	if len(down) > 0 {
		msg += " (" + strings.Join(down, ", ") + ")"
	}
	return errors.New(msg)
}
