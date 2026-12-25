package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Plan 0046 C: clean-up and disk use of an enrolled server. The rules are this server's
// (ADR 0025): only images ServerDock brought there, never one a version there is kept by.
// What ServerDock brought is the agent's own list, and the agent refuses any other image.

// serverCleanupBound is what one enrolled server gets of the daily run.
const serverCleanupBound = time.Minute

func validServerInput(name string) error {
	if name != "" && !pki.ValidAgentName(name) {
		return errors.New("server is the name of an enrolled server")
	}
	return nil
}

// leaseServer is the ops of an enrolled server, with the reason in words when it cannot be
// asked.
func (h *Housekeeping) leaseServer(ctx context.Context, server string) (*Lease, error) {
	if h.Servers == nil {
		return nil, actions.Unavailable("other servers are not wired on this server")
	}
	l, err := h.Servers.For(ctx, RemoteServer(server), agent.CapServerOps)
	switch {
	case errors.Is(err, ErrAgentTooOld):
		return nil, actions.Unavailable("%s has an agent that is too old for this: upgrade it", server)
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
	lease, err := h.leaseServer(ctx, server)
	if err != nil {
		return out, ps, err
	}
	ps.release = lease.Release
	keep, err := h.serverKeepSet(ctx, server)
	if err != nil {
		return out, ps, err
	}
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
	ps.mark = func(ctx context.Context, id string) error { return h.markRemovedOn(ctx, server, id) }
	return out, ps, nil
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
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, serverCleanupBound)
		h.cleanupServer(cctx, name)
		cancel()
	}
}

func (h *Housekeeping) cleanupServer(ctx context.Context, name string) {
	// One that is not connected, or whose agent is older, is left for another day.
	lease, err := h.leaseServer(ctx, name)
	if err != nil {
		return
	}
	lease.Release()
	args, _ := json.Marshal(CleanupIn{Server: name})
	res, err := h.Run.Invoke(ctx, "cleanup.run", args, actions.Options{})
	if err != nil {
		msg := "cleanup on " + name + " failed: " + agent.CleanText(err.Error(), 200)
		h.note(context.WithoutCancel(ctx), msg, false)
		return
	}
	if o, ok := res.Out.(CleanupOut); ok && (o.Unrecorded > 0 || slicesAnyRemoved(o)) {
		h.note(context.WithoutCancel(ctx), name+": "+o.Summary, o.Unrecorded == 0)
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

func enrolledServers(ctx context.Context, q keepQuerier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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

// serverDisk is housekeeping.disk of an enrolled server: what its Docker says. The disk
// itself, ServerDock's files and the journal are read only on this server.
func (h *Housekeeping) serverDisk(ctx context.Context, server string) (DiskUseOut, error) {
	lease, err := h.leaseServer(ctx, server)
	if err != nil {
		return DiskUseOut{}, err
	}
	defer lease.Release()
	inv, err := lease.Ops.InventoryWithMode(ctx)
	if err != nil {
		return DiskUseOut{}, actions.Unavailable("Status unknown: could not read Docker on %s", server)
	}
	du, err := Gated(ctx, h.Gate, lease.Ops.DiskUsage)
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
	if ok && totalsOnly {
		for _, im := range inv.Images.Items {
			du.Images = append(du.Images, dockerapi.DFImage{ID: im.ID, Size: im.Size, SharedSize: im.SharedSize, Containers: -1})
			ownBytes += im.Size
		}
	}
	out := DiskUseOut{SampledAt: h.now().UTC(), Rows: []DiskRowOut{}, Complete: ok,
		Other: DiskOtherOut{UnknownReason: "Not worked out on another server"}}
	new(DiskUse).dockerRows(&out, du, ok, false, func() (map[string]bool, KeepSet, error) { return own, keep, nil })
	for i := range out.Rows {
		r := &out.Rows[i]
		switch {
		case r.Key == RowBuildCache:
			r.Reclaimable = nil // emptied on that server, not from here
		case totalsOnly && ok && r.Key == RowOtherImages && du.LayersSize >= 0:
			r.Bytes = i64(max(du.LayersSize-ownBytes, 0))
		case totalsOnly && ok && (r.Key == RowOtherImages || r.Key == RowOtherUnused):
			r.Bytes, r.About, r.UnknownReason = nil, false, "not told by this server"
		}
	}
	return out, nil
}
