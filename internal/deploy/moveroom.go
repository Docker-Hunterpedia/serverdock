package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// Plan 0046 A: the size of an app's volumes and the room for them on the target, asked before
// anything is stopped: by moves.plan and moves.move, and once more by the job. What cannot be
// read is said and blocks the move; nothing is guessed.

// MoveRoom is what the two servers said. A size from an enrolled server is that server's word;
// the agent that fills a volume watches its own disk whatever it said.
type MoveRoom struct {
	Sizes       map[string]int64 // by the app's volume name; absent: not read
	Free, Total int64            // of the target's Docker disk; Free -1: not read
	Why         string           // why something was not read, when the server said
}

// roomOps is what the question needs of a server: *agentops.Client.
type roomOps interface {
	VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error)
	ServerInfo(ctx context.Context) (agent.ServerInfoResult, json.RawMessage, error)
}

// moveRoom is DataHooks.MoveRoom.
func (r *Runner) moveRoom(ctx context.Context, service int64, from, to string) MoveRoom {
	src, done := r.pick(ctx, OfProject(from, from != ""))
	defer done()
	dst, doneDst := r.pick(ctx, OfProject(to, to != ""))
	defer doneDst()
	return r.readRoom(ctx, service, src, dst)
}

// moveEngines is DataHooks.MoveEngines. It only words a warning: what cannot be asked
// names nothing.
func (r *Runner) moveEngines(ctx context.Context, deploy int64, from string) []string {
	var image string
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT COALESCE(image_id, '') FROM deploys WHERE id = ?`, deploy).Scan(&image); err != nil || image == "" {
		return nil
	}
	src, done := r.pick(ctx, OfProject(from, from != ""))
	defer done()
	if src.pickErr != nil {
		return nil
	}
	info, err := src.cfg.Ops.ImageInspect(src.leaseCtx(ctx), image, true)
	if err != nil {
		return nil
	}
	return slices.Sorted(maps.Keys(info.Engines))
}

// readRoom asks src for the volumes' sizes and dst for its free space.
func (r *Runner) readRoom(ctx context.Context, service int64, src, dst *Runner) MoveRoom {
	room := MoveRoom{Sizes: map[string]int64{}, Free: -1}
	why := func(err error) { room.Why = agent.CleanText(err.Error(), 200) }
	vols, err := r.moveVolumes(ctx, service)
	if err != nil {
		why(err)
		return room
	}
	ops := func(on *Runner) (roomOps, bool) {
		if on.pickErr != nil {
			why(on.pickErr)
			return nil, false
		}
		o, ok := on.cfg.Ops.(roomOps)
		if !ok {
			why(errors.New("this server cannot be asked"))
		}
		return o, ok
	}
	if o, ok := ops(src); ok {
		res, err := o.VolumeSizes(src.leaseCtx(ctx))
		if err != nil {
			why(err)
		}
		known := map[string]int64{}
		for _, v := range res.Volumes {
			if v.SizeKnown && v.Size >= 0 {
				known[v.Name] = v.Size
			}
		}
		for _, v := range vols {
			if n, ok := known[volumeName(src.cfg.Instance, service, v.name, v.part)]; ok && err == nil {
				room.Sizes[v.name] = n
			}
		}
	}
	if o, ok := ops(dst); ok {
		info, _, err := o.ServerInfo(dst.leaseCtx(ctx))
		if err != nil {
			why(err)
		} else if info.DockerRootFreeBytes >= 0 {
			room.Free, room.Total = info.DockerRootFreeBytes, info.DockerRootTotalBytes
		}
	}
	return room
}

// roomBlocks is what stands against copying volumes into room on the server to. The target
// keeps the margin of 5 % of its disk (at least 1 GB, at most 5 GB) free; a disk of unknown
// size keeps the largest.
func roomBlocks(volumes []string, room MoveRoom, from, to string) []string {
	var out []string
	said := ""
	if room.Why != "" {
		said = " (" + room.Why + ")"
	}
	margin := int64(build.RoomMargin(uint64(max(room.Total, 0))))
	left := room.Free - margin
	short, unread := false, false
	var sum float64
	for _, v := range volumes {
		n, ok := room.Sizes[v]
		if !ok {
			unread = true
			out = append(out, fmt.Sprintf("the size of volume %s on %s could not be read, so the room for it cannot be checked%s", v, from, said))
			continue
		}
		sum += float64(n)
		if n > left {
			short = true
		} else {
			left -= n
		}
	}
	switch {
	case room.Free < 0:
		out = append(out, fmt.Sprintf("the free space on %s could not be read%s", to, said))
	case short:
		out = append(out, fmt.Sprintf("%s has %.1f GB free and keeps %.1f GB of it: the volumes (%.1f GB%s) do not fit", to,
			float64(room.Free)/(1<<30), float64(margin)/(1<<30), sum/(1<<30), map[bool]string{true: " that could be read"}[unread]))
	}
	return out
}

// roomForMove is the job's own look, before the transfer stage stops anything. It answers the
// sizes it read, which the transfer compares what arrives with.
func (r *Runner) roomForMove(ctx context.Context, d DataDeploy) (map[string]int64, error) {
	m, err := r.moveOfDeploy(ctx, r.cfg.DB.R, d, "preparing")
	if err != nil {
		return nil, nil // a way back copies nothing, and the transfer says what else is wrong
	}
	if err := samePins(ctx, r.cfg.DB.R, m); err != nil {
		return nil, err
	}
	if m.from != 0 {
		if err := r.sameVolumes(ctx, m); err != nil {
			return nil, err
		}
	}
	vols, err := r.moveVolumes(ctx, m.from)
	if err != nil || len(vols) == 0 {
		return nil, err
	}
	names := make([]string, len(vols))
	for i, v := range vols {
		names[i] = v.name
	}
	src, done := r.pick(ctx, OfProject(m.fromServer, m.fromServer != ""))
	defer done()
	room := r.readRoom(ctx, m.from, src, d.on)
	if blocks := roomBlocks(names, room, serverShown(m.fromServer), serverShown(m.toServer)); len(blocks) > 0 {
		return nil, actions.Conflict("%s", blocks[0])
	}
	return room.Sizes, nil
}
