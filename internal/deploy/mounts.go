package deploy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// This file is the mounts half of the check stage (plan 0005 step 8): the snapshot's
// mounts become the create body's mounts. Nothing is read from the service's
// current list: the snapshot froze it at enqueue.

// buildMounts judges and prepares the snapshot's mounts and returns them as the
// create body will carry them: a volume by its Docker name, a bind by its real path.
// Bind sources are resolved and checked first (the bind rules, then the overlap
// rule against every source recorded elsewhere), so a refusal leaves no volume
// behind; then each named volume is ensured. The caller holds the service lock.
func (rn *run) buildMounts(ctx context.Context) ([]policy.MountExpect, *failure) {
	if len(rn.snap.Mounts) == 0 {
		return nil, nil
	}
	var binds []string
	for _, m := range rn.snap.Mounts {
		if m.Kind == policy.MountBind {
			binds = append(binds, m.Source)
		}
	}
	var real []string
	if len(binds) > 0 {
		var f *failure
		if real, f = rn.resolveBinds(ctx, binds); f != nil {
			return nil, f
		}
	}
	out := make([]policy.MountExpect, 0, len(rn.snap.Mounts))
	next := 0
	for _, m := range rn.snap.Mounts {
		switch m.Kind {
		case policy.MountBind:
			out = append(out, policy.MountExpect{Type: policy.MountBind, Source: real[next], Target: m.Target, ReadOnly: m.ReadOnly})
			next++
		case policy.MountVolume:
			name := volumeName(rn.r.cfg.Instance, rn.svc.id, m.Source, m.Part)
			// An upgrade's new volume does not exist yet: the convert stage makes it. What must
			// be there now, before the old version stops, is the volume it reads.
			part := m.Part
			if sw := rn.snap.Switch; sw != nil && sw.Reason == SwitchUpgrade && m.Source == sw.Volume {
				part = sw.FromPart
			}
			if f := rn.ensureVolume(ctx, m.Source, part, volumeName(rn.r.cfg.Instance, rn.svc.id, m.Source, part)); f != nil {
				return nil, f
			}
			out = append(out, policy.MountExpect{Type: policy.MountVolume, Source: name, Target: m.Target, ReadOnly: m.ReadOnly})
		default:
			return nil, &failure{code: CodeBadSnapshot, msg: "the deploy records a mount of a kind ServerDock does not run"}
		}
	}
	return out, nil
}

// resolveBinds is the control plane's check of the snapshot's bind sources: the bind
// rules (real paths under a root, the denied set, owner and mode), then the overlap
// rule against everything recorded elsewhere. It is re-run at every check stage,
// a rollback's included; the agent resolves and judges the path once more right
// before the create.
func (rn *run) resolveBinds(ctx context.Context, binds []string) ([]string, *failure) {
	b := rn.r.cfg.Binds
	if b == nil || !b.On() {
		return nil, &failure{code: CodePolicy, msg: BindsOffMessage}
	}
	real, err := b.ResolveMany(binds)
	if err != nil {
		return nil, &failure{code: CodePolicy, msg: "a bind mount is not allowed: " + agent.CleanText(err.Error(), 200)}
	}
	for i := range binds {
		if real[i] != binds[i] {
			return nil, &failure{code: CodePolicy, msg: "the bind path " + agent.CleanText(binds[i], 64) + " is no longer a real path (it resolves to " + agent.CleanText(real[i], 64) + "); save the real path again"}
		}
	}
	list, err := rn.r.cfg.Ops.ContainerList(ctx)
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		return nil, &failure{code: CodeDocker, msg: "Docker could not list the containers, so ServerDock cannot rule out an overlap between bind mounts: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
	}
	seen, err := bindSources(ctx, rn.r.cfg.DB.R, b, rn.svc.id, rn.deploy, containerDeployIDs(list), rn.r.cfg.Now())
	if err != nil {
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		rn.r.cfg.Log.Error("the bind sources recorded elsewhere could not be read", "deploy", rn.deploy, "err", err.Error())
		return nil, &failure{code: CodePolicy, msg: "ServerDock could not rule out an overlap between bind mounts, so the deploy was refused: " + agent.CleanText(err.Error(), 160)}
	}
	if err := checkBindOverlap(real, seen); err != nil {
		return nil, &failure{code: CodePolicy, msg: "bind mounts must not overlap: " + agent.CleanText(err.Error(), 200)}
	}
	return real, nil
}

// unlabelledVolumeHelp is the recovery text for a volume of the right name that is
// not ServerDock's (no labels, another driver, options, or another service's).
func unlabelledVolumeHelp(short, docker string) string {
	return fmt.Sprintf("a Docker volume named %s already exists and is not this service's ServerDock volume (it has no ServerDock labels, another driver, driver options or another owner). "+
		"ServerDock never adopts a volume it did not make. If it is unneeded, remove it by hand (docker volume rm %s) and deploy again; if it holds data you want, copy the data out first or give the volume %q another name",
		docker, docker, short)
}

// ensureVolume makes sure the named volume exists and is this service's. A volume
// that is not ours is a policy failure with the recovery text; Docker not answering
// is a transient failure.
func (rn *run) ensureVolume(ctx context.Context, short, part, docker string) *failure {
	var err error
	back := false
	if rn.snap.Move != 0 {
		if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE id = ? AND from_service_id = ? AND state = 'returning')`,
			rn.snap.Move, rn.svc.id).Scan(&back); err != nil {
			return rn.dbFailure(ctx, err)
		}
	}
	if back {
		// The way back (plan 0046): a volume that is gone is an error, never a new empty one.
		err = rn.r.cfg.Ops.VolumeMustExist(ctx, docker, rn.svc.id)
	} else if rn.snap.Move != 0 {
		// A move's new app: what is there under its volume's name already is not ours to fill.
		// What this move makes is recorded, and only that is ever deleted if it fails.
		var made bool
		if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND volume = ? AND reason = 'move' AND state = 'ready')`,
			rn.svc.id, short).Scan(&made); err != nil {
			return rn.dbFailure(ctx, err)
		}
		if made {
			err = rn.r.cfg.Ops.VolumeMustExist(ctx, docker, rn.svc.id)
		} else if err = rn.r.cfg.Ops.VolumeCreateNew(ctx, docker, rn.svc.id); err == nil {
			pausePoint("move_volume:made") // there, and not yet recorded as the move's own
			if _, err := rn.r.cfg.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE spare_volumes SET state = 'ready', since = ? WHERE service_id = ? AND volume = ? AND reason = 'move' AND state = 'filling'`,
				jobs.FormatTime(time.Now()), rn.svc.id, short); err != nil {
				return rn.dbFailure(ctx, err)
			}
		} else if oe := (*agent.OpError)(nil); errors.As(err, &oe) && oe.Code == agent.CodeConflict {
			return &failure{code: CodePolicy, msg: "a volume named " + docker + " is already on that server. It holds data of an app that this ServerDock does not know, for example one made after the backup it was restored from. It was not touched. Copy what you need out of it and remove it by hand (docker volume rm " + docker + "), then move again"}
		}
	} else if part == "" && rn.snap.Switch == nil {
		_, err = rn.r.cfg.Ops.VolumeEnsure(ctx, docker, rn.svc.id)
	} else {
		// A volume with a part holds the data a restore or an upgrade put there, and a switch
		// (an undo included, back to a first volume) goes to data that exists: an empty volume
		// made in its place would look like everything was lost.
		err = rn.r.cfg.Ops.VolumeMustExist(ctx, docker, rn.svc.id)
	}
	rn.op(ctx, err)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return rn.ctxFailure(ctx)
	}
	var oe *agent.OpError
	if errors.As(err, &oe) {
		switch oe.Code {
		case agent.CodeNotFound:
			return &failure{code: CodePolicy, msg: "the volume " + short + " that holds this service's data is gone (" + docker + ")"}
		case agent.CodeRefusedUnowned:
			return &failure{code: CodePolicy, msg: unlabelledVolumeHelp(short, docker)}
		case agent.CodePolicy, agent.CodeInvalid:
			return &failure{code: CodePolicy, msg: "the volume " + short + " was refused: " + rn.opText(err, "refused")}
		case agent.CodeDiskFull:
			return &failure{code: CodeDiskFull, msg: "the server's disk is full"}
		}
	}
	return &failure{code: CodeDocker, msg: "Docker could not prepare the volume " + short + ": " + rn.opText(err, "no answer"), retry: rn.canRetry()}
}

// ensureProjectNetwork gives the project its /25 (first use) and makes sure its
// network exists (plan 0005 step 9). A refusal that concerns this project's network
// fails only this project's deploys; Docker not answering is retried. The caller
// holds the shared project lock.
func (rn *run) ensureProjectNetwork(ctx context.Context) *failure {
	pn := rn.r.cfg.Projects
	if pn == nil {
		return nil
	}
	_, err := pn.Ensure(ctx, rn.svc.projectID)
	rn.op(ctx, err)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return rn.ctxFailure(ctx)
	}
	return rn.projectNetFailure(err)
}

func (rn *run) projectNetFailure(err error) *failure {
	var de *Error
	if errors.As(err, &de) {
		switch de.Code {
		case CodeDocker:
			return &failure{code: CodeDocker, msg: agent.CleanText(de.Msg, 400), retry: rn.canRetry()}
		case CodeProjectNet:
			return &failure{code: CodeNetwork, msg: agent.CleanText(de.Msg, 400)}
		}
	}
	var oe *agent.OpError
	if errors.As(err, &oe) {
		switch oe.Code {
		case agent.CodeConflict, agent.CodeRefusedUnowned, agent.CodePolicy, agent.CodeInvalid:
			return &failure{code: CodeNetwork, msg: "the project's network can't be used: " + rn.opText(err, "refused") +
				". Deploys of this project are refused until it is fixed; running apps are not affected"}
		}
	}
	if isDockerTrouble(err) {
		return &failure{code: CodeDocker, msg: "the project's network could not be prepared: " + rn.opText(err, "Docker did not answer"), retry: rn.canRetry()}
	}
	var ae *agent.OpError
	if !errors.As(err, &ae) {
		return rn.dbFailure(context.Background(), err)
	}
	return &failure{code: CodeDocker, msg: "the project's network could not be prepared: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
}
