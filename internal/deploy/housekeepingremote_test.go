package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// farHK is a panel whose "box" answers with these images: live, unused and another's.
type farHK struct {
	*hkRig
	mode    string
	removed []string
	away    bool
	lease   *Lease
}

var (
	farLive, farOld, farTheirs = "sha256:" + strings.Repeat("1", 64), "sha256:" + strings.Repeat("2", 64), "sha256:" + strings.Repeat("3", 64)
)

func (f *farHK) For(ctx context.Context, srv Server, caps ...string) (*Lease, error) {
	if f.away || srv.Name != "box" || !slices.Equal(caps, []string{agent.CapServerOps}) {
		return nil, &ServerError{Server: srv.Name, Err: ErrServerOffline}
	}
	return f.lease, nil
}

func newFarHK(t *testing.T) *farHK {
	t.Helper()
	g := newHKRig(t)
	g.seed()
	f := &farHK{hkRig: g, mode: agentops.DockerPageClean}
	list := func(id string, size int64) dockerapi.InvImage {
		return dockerapi.InvImage{ID: id, Tags: []string{"app:" + id[7:9]}, TagsSHA: strings.Repeat("f", 64), Size: size, SharedSize: -1}
	}
	s, _ := pipeAgent(t, map[string]agent.Handler{
		agent.OpDockerInventory: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return agentops.InventoryResult{Mode: f.mode, OwnImages: []string{farLive, farOld},
				Containers: dockerapi.InvList[dockerapi.InvContainer]{Items: []dockerapi.InvContainer{}},
				Images:     dockerapi.InvList[dockerapi.InvImage]{Items: []dockerapi.InvImage{list(farLive, 100), list(farOld, 30), list(farTheirs, 7)}, Total: 3},
				Volumes:    dockerapi.InvList[dockerapi.InvVolume]{Items: []dockerapi.InvVolume{}},
				Networks:   dockerapi.InvList[dockerapi.InvNetwork]{Items: []dockerapi.InvNetwork{}}}, nil
		},
		agent.OpImageRemove: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.ImageRemoveArgs
			_ = json.Unmarshal(raw, &a)
			f.removed = append(f.removed, a.ImageID)
			return agentops.Empty{}, nil
		},
		agent.OpDiskUsage: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return agentops.DiskUsageResult{LayersSize: 500}, nil
		},
	})
	f.lease = &Lease{Ops: agentops.NewClient(s)}
	g.hk.Servers = f
	// shop/api is on this server, box/web on the other; both ran the unused image once.
	mustExec(t, g.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('box', 'pending', 'x', 'x')`)
	mustExec(t, g.st, `UPDATE servers SET state = 'enrolled', cert_serial = '1', cert_sha256 = printf('%064d', 0) WHERE name = 'box'`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'box', 'x')`)
	mustExec(t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (9, 9, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	for i, d := range []struct {
		svc    int
		image  string
		server any
	}{{9, farLive, "box"}, {1, farOld, nil}, {9, farOld, "box"}} {
		mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
			VALUES (?, ?, ?, 'deploy', '{}', 'failed', 'user', '1', '2026-12-10T12:00:00.000Z', ?, ?)`, 900+i, d.svc, 90+i, d.image, d.server)
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 900 WHERE id = 9`)
	return f
}

// marked is which of the deploys above say their image is gone.
func (f *farHK) marked() (out []string) {
	for i := range 3 {
		var at *int64
		if err := f.st.R.QueryRow(`SELECT image_removed_at FROM deploys WHERE id = ?`, 900+i).Scan(&at); err != nil {
			f.t.Fatal(err)
		}
		if at != nil {
			out = append(out, strconv.Itoa(900+i))
		}
	}
	return out
}

func TestCleanupOfAnEnrolledServer(t *testing.T) {
	f := newFarHK(t)
	pv, err := callAs[CleanupOut](f.svcRig, adminActor(), "cleanup.preview", m{"server": "box"})
	// Only what ServerDock brought there and nothing there keeps.
	if err != nil || len(pv.Images) != 1 || pv.Images[0].ID != farOld || pv.Kept != 1 {
		t.Fatalf("%+v %v", pv, err)
	}
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || !slices.Equal(f.removed, []string{farOld}) || out.Images[0].Outcome != "removed" {
		t.Fatalf("%+v %v %v", out, err, f.removed)
	}
	// Marked on that server only.
	if got := f.marked(); !slices.Equal(got, []string{"902"}) {
		t.Fatalf("marked %v", got)
	}
	f.away = true
	if _, err := f.hk.run(context.Background(), "box"); err == nil || !strings.Contains(err.Error(), "box is not connected") {
		t.Fatalf("away: %v", err)
	}
	if _, err := callAs[CleanupOut](f.svcRig, adminActor(), "cleanup.preview", m{"server": "../x"}); err == nil {
		t.Error("an odd name was accepted")
	}
}

// The daily run cleans the connected enrolled servers after this one.
func TestTheDailyCleanupGoesToEnrolledServers(t *testing.T) {
	f := newFarHK(t)
	var asked []string
	f.hk.Run = invokeFunc(func(ctx context.Context, name string, raw json.RawMessage) (actions.Result, error) {
		var in CleanupIn
		_ = json.Unmarshal(raw, &in)
		asked = append(asked, name+" "+in.Server)
		if in.Server == "" {
			return actions.Result{Out: CleanupOut{Summary: "Nothing to remove."}}, nil
		}
		if d, ok := ctx.Deadline(); !ok || d.IsZero() {
			t.Error("a server's clean-up has no bound of its own")
		}
		o, err := f.hk.run(ctx, in.Server)
		return actions.Result{Out: o}, err
	})
	if _, err := f.hk.CleanupTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, _ := callAs[HousekeepingOut](f.svcRig, readTok, "housekeeping.status", m{})
	if !slices.Equal(asked, []string{"cleanup.run ", "cleanup.run box"}) || !strings.Contains(st.LastRun, "box: 1 image removed") {
		t.Fatalf("%v %q", asked, st.LastRun)
	}
	// One that is away is left for another day, and is no failure.
	asked, f.away = nil, true
	if _, err := f.hk.CleanupTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"cleanup.run "}) {
		t.Fatalf("%v", asked)
	}
}

type invokeFunc func(context.Context, string, json.RawMessage) (actions.Result, error)

func (f invokeFunc) Invoke(ctx context.Context, name string, raw json.RawMessage, _ actions.Options) (actions.Result, error) {
	return f(ctx, name, raw)
}

func TestDiskUseOfAnEnrolledServer(t *testing.T) {
	f := newFarHK(t)
	rows := func(o DiskUseOut) map[string]DiskRowOut {
		got := map[string]DiskRowOut{}
		for _, r := range o.Rows {
			got[r.Key] = r
		}
		return got
	}
	f.mode = agentops.DockerPageOwn
	o, err := f.hk.serverDisk(context.Background(), "box")
	if err != nil || o.Disk != nil {
		t.Fatalf("%+v %v", o, err)
	}
	r := rows(o)
	// The agent names no image of others: they are the rest of the layers, and whether they
	// are unused is not told.
	if *r[RowAppKept].Bytes != 100 || *r[RowAppNotKept].Bytes != 30 || *r[RowOtherImages].Bytes != 500-137 || r[RowOtherUnused].Bytes != nil || r[RowBuildCache].Reclaimable != nil {
		t.Fatalf("%+v", r)
	}
}
