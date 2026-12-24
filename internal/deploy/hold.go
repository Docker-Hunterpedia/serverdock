package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A volume copy with "Stop the app" (plan 0042). The control plane keeps the app's commands
// and its page; the agent stops and starts the container itself, inside volume_out, so that the
// app comes back even when ServerDock is gone.

// AppHold is an app that is ready to be stopped for a copy.
type AppHold struct {
	Container string // the running live container; "" when the app does not run
	Grace     int
	release   func(ctx context.Context) error
}

// Release checks that the app answers again, takes the maintenance page down and lets the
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
	ids, ip, err := r.liveContainers(ctx, service, active.Int64)
	if err != nil {
		commands()
		return nil, err
	}
	switch len(ids) {
	case 0: // nothing runs, so there is nothing to stop and no page to put up
		return h, nil
	case 1:
	default:
		commands()
		return nil, errors.New("more than one container of the app is running, so it cannot be stopped for a copy")
	}
	h.Container, h.Grace = ids[0], snap.StopGraceS
	if err := r.cfg.Routes.SetOverride(ctx, service, Override{Kind: OverrideMaintenance}); err != nil && !errors.Is(err, ErrRoutesNotReady) {
		r.cfg.Log.Warn("the maintenance page could not be put up for a volume copy", "service", service, "err", err.Error())
	}
	h.release = func(ctx context.Context) error {
		defer commands()
		err := r.awaitHealthy(ctx, ids[0], ip, snap)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
		defer cancel()
		if cerr := r.cfg.Routes.ClearOverride(cctx, service); cerr != nil && !errors.Is(cerr, ErrRoutesNotReady) {
			r.cfg.Log.Warn("the maintenance page could not be taken down", "service", service, "err", cerr.Error())
		}
		return err
	}
	return h, nil
}

// liveContainers are the running containers of the deploy, and the first one's address.
func (r *Runner) liveContainers(ctx context.Context, service, deploy int64) (ids []string, ip string, err error) {
	lctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	list, err := r.cfg.Ops.ContainerList(lctx)
	if err != nil {
		return nil, "", fmt.Errorf("Docker could not look for the running version: %w", err)
	}
	svc, dep := strconv.FormatInt(service, 10), strconv.FormatInt(deploy, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != dep {
			continue
		}
		st, err := r.cfg.Ops.ContainerInspect(lctx, c.ID)
		if err != nil {
			return nil, "", fmt.Errorf("Docker could not inspect the running version: %w", err)
		}
		if st.Owned && (st.Running || st.Restarting) {
			ids, ip = append(ids, c.ID), st.ConfiguredIP
		}
	}
	return ids, ip, nil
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
	ids, ip, err := r.liveContainers(ctx, service, active)
	return err == nil && len(ids) == 1 && r.answers(ctx, ids[0], net.JoinHostPort(ip, strconv.Itoa(snap.ContainerPort)), snap)
}

// appAnswersBound is how long a list waits for that look.
const appAnswersBound = 3 * time.Second

// awaitHealthy waits until the started app answers its health check.
func (r *Runner) awaitHealthy(ctx context.Context, id, ip string, snap Snapshot) error {
	h := snap.Health
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(h.TimeoutS)*time.Second)
	defer cancel()
	target := net.JoinHostPort(ip, strconv.Itoa(snap.ContainerPort))
	for passes := 0; ; {
		if r.answers(hctx, id, target, snap) {
			if passes++; passes >= max(h.Passes, 1) {
				return nil
			}
		} else {
			passes = 0
		}
		select {
		case <-hctx.Done():
			return errors.New("the app did not answer after it was started again")
		case <-time.After(r.cfg.HealthInterval):
		}
	}
}
