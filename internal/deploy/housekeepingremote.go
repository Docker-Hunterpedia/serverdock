package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Plan 0046 C: clean-up and disk use of an enrolled server. The rules are this server's
// (ADR 0025): only images ServerDock brought there, never one a version there is kept by.
// What ServerDock brought is the agent's own list, and the agent refuses any other image.

// serverCleanupBound is what one enrolled server gets of the daily run, serverRemovalBound the
// whole of a cleanup.run there.
const (
	serverCleanupBound = time.Minute
	serverRemovalBound = 10 * time.Minute
	serverTimeUp       = "time limit: %d removed, the rest is left for the next run"
	// maxInspected bounds the images one run asks a server about.
	maxInspected = 200
)

// ValidServerName refuses what cannot be an enrolled server's name; "" is this server.
func ValidServerName(name string) error {
	if name != "" && !pki.ValidAgentName(name) {
		return errors.New("server is the name of an enrolled server")
	}
	return nil
}

// LeaseDockerServer is the ops of an enrolled server's Docker, with the reason in words when
// it cannot be asked; an older agent is server_agent_old, so a page can offer the upgrade.
func LeaseDockerServer(ctx context.Context, servers ServerLeases, server string) (*Lease, error) {
	if servers == nil {
		return nil, actions.Unavailable("other servers are not wired on this server")
	}
	l, err := servers.For(ctx, RemoteServer(server), agent.CapServerOps)
	switch {
	case errors.Is(err, ErrAgentTooOld):
		return nil, errServerAgentOld(server)
	case errors.Is(err, ErrServerOffline):
		return nil, actions.Unavailable("%s is not connected. Its Docker objects are not known now.", server)
	case err != nil:
		return nil, actions.Unavailable("%s cannot be asked now: %s", server, agent.CleanText(err.Error(), 200))
	}
	return l, nil
}

// serverServices selects the services of an enrolled server's projects, for keepSetOf: a
// parenthesised list of numbers from the database, which holds no input.
func serverServices(ctx context.Context, q keepQuerier, server string) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.server_name = ? COLLATE NOCASE`, server)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	ids := []string{"NULL"} // an empty list is not SQL
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return "(" + strings.Join(ids, ",") + ")", rows.Err()
}

func (h *Housekeeping) serverKeepSet(ctx context.Context, server string) (KeepSet, error) {
	sel, err := serverServices(ctx, h.DB.R, server)
	if err != nil {
		return nil, err
	}
	return keepSetOf(ctx, h.DB.R, sel)
}

// planServer is plan for an enrolled server. The caller releases ps when it has a lease.
func (h *Housekeeping) planServer(ctx context.Context, server string) (CleanupOut, planState, error) {
	out := CleanupOut{Images: []CleanupImage{}}
	ps := planState{release: func() {}}
	busy, err := busyJobs(ctx, h.DB.R)
	if err != nil {
		return out, ps, err
	}
	if busy > 0 {
		out.Skipped = "a deploy, restart or delete is queued or running: images are left alone until it ends"
		return out, ps, nil
	}
	lease, err := LeaseDockerServer(ctx, h.Servers, server)
	if err != nil {
		return out, ps, err
	}
	ps.release = lease.Release
	keep, err := h.serverKeepSet(ctx, server)
	if err != nil {
		return out, ps, err
	}
	ps.listedAt = jobs.FormatTime(h.now())
	inv, err := lease.Ops.InventoryWithMode(ctx)
	if err != nil || inv.Images.Failed {
		return out, ps, actions.Unavailable("the image list could not be read from %s", server)
	}
	own := map[string]bool{}
	for _, id := range inv.OwnImages {
		own[id] = true
	}
	for _, img := range inv.Images.Items {
		switch {
		case !own[img.ID]:
		case keep.Kept(img.ID):
			out.Kept++
		default:
			ci := CleanupImage{ID: img.ID, Refs: img.Tags, Size: img.Size}
			if ci.Refs == nil {
				ci.Refs = []string{}
			}
			if img.Created > 0 {
				ci.Created = time.Unix(img.Created, 0).UTC().Format(time.RFC3339)
			}
			out.Images = append(out.Images, ci)
			out.ImagesBytes += img.Size
		}
	}
	ps.remove = lease.Ops.ImageRemove
	ps.listed = map[string]bool{}
	for _, img := range inv.Images.Items {
		ps.listed[img.ID] = true
	}
	ps.there = func(ctx context.Context, id string) bool {
		_, err := lease.Ops.ImageInspect(ctx, id, true)
		return !agentops.IsCode(err, agent.CodeNotFound) // only "not there" says it is not
	}
	ps.mark = func(ctx context.Context, id string) error { return h.markRemovedOn(ctx, server, id) }
	return out, ps, nil
}

// repairServer marks what that server no longer has, whoever removed it, and a removal whose
// answer never came. Its list may show only a part (the mode own), so each image missing from
// it is asked about by itself.
func (h *Housekeeping) repairServer(ctx context.Context, ps planState, server string) repairResult {
	var r repairResult
	ids, err := recordedImages(ctx, h.DB.R, server, ps.listedAt)
	if err != nil {
		h.log().Warn("housekeeping: the recorded images could not be read", "err", agent.CleanText(err.Error(), 200))
		return r
	}
	asked := 0
	for _, id := range ids {
		if ps.listed[id] {
			continue
		}
		if asked++; asked > maxInspected || ctx.Err() != nil {
			break
		}
		if ps.there(ctx, id) || ctx.Err() != nil {
			continue
		}
		changed, err := h.markRepairOn(ctx, ps, server, id)
		if errors.Is(err, errRepairBusy) {
			r.stopped = true
			return r
		}
		if err != nil {
			h.log().Warn("housekeeping: an image missing from a server could not be recorded as removed", "image", shortImageID(id), "err", agent.CleanText(err.Error(), 200))
			r.failed++
			continue
		}
		if changed {
			r.marked++
		}
	}
	return r
}

// recordedImages is the images that deploys on a server name as still there, but none that a
// deploy made since the list was asked for, which may have put it back.
func recordedImages(ctx context.Context, q keepQuerier, server, since string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT image_id FROM deploys WHERE server_name = ? COLLATE NOCASE AND image_id LIKE 'sha256:%'
		GROUP BY image_id HAVING SUM(image_removed_at IS NULL) > 0 AND MAX(created_at) < ? ORDER BY image_id`, server, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// markRepairOn is markRepair for an enrolled server: the busy check and the mark are one
// transaction, and a deploy made since the list was asked for may have put the image back.
func (h *Housekeeping) markRepairOn(ctx context.Context, ps planState, server, imageID string) (changed bool, err error) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = h.DB.WriteTx(wctx, func(tx *sql.Tx) error {
		n, err := busyJobs(wctx, tx)
		if err != nil {
			return err
		}
		if n > 0 {
			return errRepairBusy
		}
		res, err := tx.ExecContext(wctx, `UPDATE deploys SET image_removed_at = ? WHERE image_id = ? AND image_removed_at IS NULL AND server_name = ? COLLATE NOCASE
			AND NOT EXISTS (SELECT 1 FROM deploys d2 WHERE d2.image_id = ? AND d2.server_name = ? COLLATE NOCASE AND d2.created_at >= ?)`,
			h.now().Unix(), imageID, server, imageID, server, ps.listedAt)
		if err != nil {
			return err
		}
		c, _ := res.RowsAffected()
		changed = c > 0
		return nil
	})
	return changed, err
}

// markRemovedOn records that ServerDock removed an image on that server.
func (h *Housekeeping) markRemovedOn(ctx context.Context, server, imageID string) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return h.DB.WriteTx(wctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(wctx, `UPDATE deploys SET image_removed_at = ? WHERE image_id = ? AND image_removed_at IS NULL AND server_name = ? COLLATE NOCASE`,
			h.now().Unix(), imageID, server)
		return err
	})
}

// cleanupServers is the daily run's clean-up of the connected enrolled servers, after this
// server's, each bounded, all inside the job's own time.
func (h *Housekeeping) cleanupServers(ctx context.Context) {
	if h.Servers == nil {
		return
	}
	names, err := enrolledServers(ctx, h.DB.R)
	if err != nil {
		h.log().Warn("housekeeping: the servers could not be read", "err", err.Error())
		return
	}
	// Start after the last one reached, so that slow servers do not starve the rest every day.
	h.mu.Lock()
	if i := slices.Index(names, h.lastServer); i >= 0 {
		names = append(names[i+1:len(names):len(names)], names[:i+1]...)
	}
	h.mu.Unlock()
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, serverCleanupBound)
		h.cleanupServer(cctx, name)
		cancel()
		h.mu.Lock()
		h.lastServer = name
		h.mu.Unlock()
	}
}

func (h *Housekeeping) cleanupServer(ctx context.Context, name string) {
	// One that is not connected, or whose agent is older, is left for another day: said, and
	// no failure.
	lease, err := LeaseDockerServer(ctx, h.Servers, name)
	if err != nil {
		h.note(context.WithoutCancel(ctx), name+": left out ("+agent.CleanText(err.Error(), 200)+")", true)
		return
	}
	lease.Release()
	args, _ := json.Marshal(CleanupIn{Server: name})
	res, err := h.Run.Invoke(ctx, "cleanup.run", args, actions.Options{})
	if err != nil && strings.Contains(err.Error(), RemovalBusy) {
		h.note(context.WithoutCancel(ctx), name+": skipped, another removal is running", true)
		return
	}
	if err != nil {
		msg := "cleanup on " + name + " failed: " + agent.CleanText(err.Error(), 200)
		h.note(context.WithoutCancel(ctx), msg, false)
		return
	}
	if o, ok := res.Out.(CleanupOut); ok {
		// A removal that got no answer in time is a failure worth a line, like before the bound.
		unanswered := strings.HasPrefix(o.Skipped, "time limit:")
		if o.Unrecorded > 0 || unanswered || slicesAnyRemoved(o) {
			h.note(context.WithoutCancel(ctx), name+": "+o.Summary, o.Unrecorded == 0 && !unanswered)
		}
	}
}

func slicesAnyRemoved(o CleanupOut) bool {
	for _, i := range o.Images {
		if i.Outcome == "removed" || i.Outcome == "removed_unrecorded" {
			return true
		}
	}
	return false
}

func enrolledServers(ctx context.Context, q queryer) ([]string, error) {
	return stringsOf(ctx, q, `SELECT name FROM servers WHERE state = 'enrolled' ORDER BY name`)
}

// DropServerDisk drops the kept disk use of an enrolled server, after something was removed
// there. A read that is under way is not kept either.
func (h *Housekeeping) DropServerDisk(server string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.disks, strings.ToLower(server))
	h.diskGen++
}

// serverDisk is housekeeping.disk of an enrolled server: what its Docker says. The disk
// itself, ServerDock's files and the journal are read only on this server.
func (h *Housekeeping) serverDisk(ctx context.Context, server string) (DiskUseOut, error) {
	// A gate is kept until a restart, so only a connected server's name gets one.
	probe, err := LeaseDockerServer(ctx, h.Servers, server)
	if err != nil {
		return DiskUseOut{}, err
	}
	probe.Release()
	// One read at a time of each server, so that reads side by side cost it one.
	return Gated(ctx, h.Gate.For(server), func(ctx context.Context) (DiskUseOut, error) {
		// The lease comes before the kept answer: a server that is away shows no old one.
		lease, err := LeaseDockerServer(ctx, h.Servers, server)
		if err != nil {
			return DiskUseOut{}, err
		}
		defer lease.Release()
		key := strings.ToLower(server)
		h.mu.Lock()
		c, gen := h.disks[key], h.diskGen
		h.mu.Unlock()
		if h.now().Before(c.until) {
			return c.out, nil
		}
		out, err := h.readServerDisk(ctx, server, lease)
		if err == nil && out.Complete {
			h.mu.Lock()
			if gen == h.diskGen { // no removal ended meanwhile
				if h.disks == nil {
					h.disks = map[string]serverDiskAnswer{}
				}
				h.disks[key] = serverDiskAnswer{out, h.now().Add(serverDiskFor)}
			}
			h.mu.Unlock()
		}
		return out, err
	})
}

// serverDiskFor is how long a server's disk use is answered again without asking it.
const serverDiskFor = 45 * time.Second

type serverDiskAnswer struct {
	out   DiskUseOut
	until time.Time
}

func (h *Housekeeping) readServerDisk(ctx context.Context, server string, lease *Lease) (DiskUseOut, error) {
	inv, err := lease.Ops.InventoryWithMode(ctx)
	if err != nil {
		return DiskUseOut{}, actions.Unavailable("Status unknown: could not read Docker on %s", server)
	}
	du, err := lease.Ops.DiskUsage(ctx)
	ok := err == nil
	keep, err := h.serverKeepSet(ctx, server)
	if err != nil {
		return DiskUseOut{}, err
	}
	own := map[string]bool{}
	for _, id := range inv.OwnImages {
		own[id] = true
	}
	// A server in the mode own names no image in its disk use: ServerDock's come from its
	// list, and what others take is the rest of the layers.
	totalsOnly := inv.Mode == agentops.DockerPageOwn
	var ownBytes int64
	// The mode own has only the inventory's image list: without it nothing is known of the
	// images, and a cut one makes their sizes a lower bound. Never 0 for not known.
	listed, cut := !totalsOnly || !inv.Images.Failed, totalsOnly && inv.Images.Truncated
	if ok && totalsOnly {
		du.ImagesTruncated = cut
		for _, im := range inv.Images.Items {
			du.Images = append(du.Images, dockerapi.DFImage{ID: im.ID, Size: im.Size, SharedSize: im.SharedSize, Containers: -1})
			ownBytes += im.Size
		}
	}
	out := DiskUseOut{SampledAt: h.now().UTC(), Rows: []DiskRowOut{}, Complete: ok,
		Other: DiskOtherOut{UnknownReason: "Not worked out on another server"}}
	new(DiskUse).dockerRows(&out, du, ok, false, func() (map[string]bool, KeepSet, error) {
		if !listed {
			return nil, nil, errors.New("the image list could not be read")
		}
		return own, keep, nil
	})
	for i := range out.Rows {
		r := &out.Rows[i]
		switch {
		case r.Key == RowBuildCache:
			r.Reclaimable = nil // emptied on that server, not from here
		case totalsOnly && ok && !cut && r.Key == RowOtherImages && du.LayersSize >= 0:
			r.Bytes = i64(max(du.LayersSize-ownBytes, 0))
		case totalsOnly && ok && (r.Key == RowOtherImages || r.Key == RowOtherUnused):
			r.Bytes, r.About, r.UnknownReason = nil, false, "not told by this server"
		}
	}
	return out, nil
}
