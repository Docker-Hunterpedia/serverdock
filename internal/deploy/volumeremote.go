package deploy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// Volumes of apps on enrolled servers (plan 0042 B7): the control plane's side that needs a
// server's session.

// VolumeServer is what a volume copy, restore or removal needs of the server a service runs on.
type VolumeServer struct {
	Ops *agentops.Client
	// Several: the agent knows apps of several containers (instances/1, plan 0043).
	Several bool
	Release func()
}

// VolumeServer returns the server of the service when that is an enrolled one, and nil when it
// is this server. The lease is taken before any lock, as for a job.
func (r *Runner) VolumeServer(ctx context.Context, service int64) (*VolumeServer, error) {
	srv, err := r.serverOfService(ctx, service)
	if err != nil || srv.Local {
		return nil, err
	}
	rr, release := r.pick(ctx, srv)
	if rr.pickErr != nil {
		release()
		return nil, rr.pickErr
	}
	if rr.lease == nil || !rr.lease.HasCap(agent.CapVolumeStream) {
		release()
		return nil, actions.Conflict("update the agent of %s first: it cannot copy or restore volumes", srv.Name)
	}
	return &VolumeServer{Ops: rr.lease.Ops, Several: rr.lease.HasCap(agent.CapInstances), Release: release}, nil
}

// onItsServer runs a look at an app's containers with the runner of the service's server; local
// is false for a service of this server, which the caller then handles itself.
func (r *Runner) onItsServer(ctx context.Context, service int64) (rr *Runner, release func(), local bool, err error) {
	if r.bundled {
		return r, func() {}, true, nil
	}
	srv, err := r.serverOfService(ctx, service)
	if err != nil || srv.Local {
		return r, func() {}, true, err
	}
	rr, release = r.pick(ctx, srv)
	if rr.pickErr != nil {
		release()
		return nil, func() {}, false, rr.pickErr
	}
	return rr, release, false, nil
}

// CallData and CallInput run the two volume ops over the lease's session.
func (b *boundCaller) CallData(ctx context.Context, op string, args any, read func(*bufio.Reader, func() (json.RawMessage, error)) error) error {
	if b.gone() {
		return b.goneErr(ctx, ErrNotSent)
	}
	if err := b.s.CallData(ctx, op, args, hub.DataFunc(read)); err != nil {
		return b.mapErr(ctx, err)
	}
	return nil
}

func (b *boundCaller) CallInput(ctx context.Context, op string, args any, write func(io.Writer) error) (json.RawMessage, error) {
	if b.gone() {
		return nil, b.goneErr(ctx, ErrNotSent)
	}
	raw, err := b.s.CallInput(ctx, op, args, write)
	if err != nil {
		return nil, b.mapErr(ctx, err)
	}
	return raw, nil
}

// WantsVolumes: an agent that copies volumes also says which ones a container mounts, when
// asked. An older one refuses a request with a field it does not know, so it is not asked.
func (b *boundCaller) WantsVolumes() bool { return b.s.Facts().HasCap(agent.CapVolumeStream) }

// cutStopSlack is added to the longest grace before a server is looked at again, and
// cutStopRecent is how long after its end a cut-off copy still counts.
const (
	cutStopSlack  = 5 * time.Second
	cutStopRecent = 10 * time.Minute
)

// cutStop is how long after a sync this server must be looked at once more: a copy with Stop
// that was cut off (the hub or the agent ended during the stop) may still have Docker stopping
// the app, which the sync then saw running. Zero: no such copy.
func (ss *ServerSync) cutStop(ctx context.Context, server string) (time.Duration, error) {
	var grace int
	err := ss.cfg.DB.R.QueryRowContext(ctx, `SELECT COALESCE(max(max(s.stop_grace_s, COALESCE(json_extract(d.snapshot_json, '$.stop_grace_s'), 0))), -1)
		FROM volume_backups b JOIN services s ON s.id = b.service_id JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE p.server_name = ? AND b.mode = 'stop' AND b.state IN ('running', 'failed') AND (b.state = 'running' OR b.finished_at > ?)`,
		server, ss.cfg.Now().Add(-cutStopRecent).UTC().Format(timeLayout)).Scan(&grace)
	if err != nil || grace < 0 {
		return 0, err
	}
	return time.Duration(grace)*time.Second + cutStopSlack, nil
}

// syncAfterCutStop syncs the server once more when a cut-off stop may still have been under way.
// It runs on the session's hello goroutine after a good sync, holding no slot while it waits.
func (ss *ServerSync) syncAfterCutStop(ctx context.Context, s *hub.Session) {
	wait, err := ss.cutStop(ctx, s.ID)
	if err != nil || wait == 0 {
		if err != nil && ctx.Err() == nil {
			ss.cfg.Log.Warn("a server's cut-off copies could not be read", "server", s.ID, "err", agent.CleanText(err.Error(), 120))
		}
		return
	}
	if ss.cfg.CutStopWait > 0 {
		wait = ss.cfg.CutStopWait
	}
	slot := hub.SlotOf(ctx)
	slot.Release()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
		return
	}
	if slot.Acquire(ctx) != nil {
		return
	}
	if err := ss.Run(ctx, s); err != nil && !errors.Is(err, ErrSyncRunning) && ctx.Err() == nil {
		ss.cfg.Log.Warn("a server could not be looked at again after a cut-off copy", "server", s.ID, "err", agent.CleanText(err.Error(), 200))
		ss.Unsettled(s.ID)
	}
}
