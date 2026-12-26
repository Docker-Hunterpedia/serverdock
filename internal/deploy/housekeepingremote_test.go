package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	caller  agentops.Caller
	// gone are images Docker does not have; hang keeps a removal from ever answering.
	gone []string
	hang bool
	// noImages fails the image list; refuse is the conflict a removal answers with.
	noImages bool
	refuse   string
	// blind fails every image_inspect for another reason than "not there"; onInspect runs
	// before an image_inspect is answered, onDisk before the disk use is.
	blind     bool
	onInspect func()
	onDisk    func()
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
				Images:     images(f.noImages, list(farLive, 100), list(farOld, 30), list(farTheirs, 7)),
				Volumes:    dockerapi.InvList[dockerapi.InvVolume]{Items: []dockerapi.InvVolume{}},
				Networks:   dockerapi.InvList[dockerapi.InvNetwork]{Items: []dockerapi.InvNetwork{}}}, nil
		},
		agent.OpImageInspect: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.ImageInspectArgs
			_ = json.Unmarshal(raw, &a)
			if f.onInspect != nil {
				f.onInspect()
			}
			if f.blind {
				return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "Docker did not answer"}
			}
			if slices.Contains(f.gone, a.ImageID) {
				return nil, &agent.OpError{Code: agent.CodeNotFound, Msg: "not found"}
			}
			return agentops.ImageInfo{ID: a.ImageID, RepoDigests: []string{}, ExposedPorts: []string{}, Volumes: []string{}, ReservedLabelKeys: []string{}, Arch: "amd64"}, nil
		},
		agent.OpImageRemove: func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			if f.hang {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			var a agentops.ImageRemoveArgs
			_ = json.Unmarshal(raw, &a)
			if f.refuse != "" {
				return nil, &agent.OpError{Code: agent.CodeConflict, Msg: f.refuse}
			}
			f.removed = append(f.removed, a.ImageID)
			return agentops.Empty{}, nil
		},
		agent.OpDiskUsage: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			if f.onDisk != nil {
				f.onDisk()
			}
			return agentops.DiskUsageResult{LayersSize: 500}, nil
		},
	})
	f.lease, f.caller = &Lease{Ops: agentops.NewClient(s)}, s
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

func images(failed bool, all ...dockerapi.InvImage) dockerapi.InvList[dockerapi.InvImage] {
	if failed {
		return dockerapi.InvList[dockerapi.InvImage]{Items: []dockerapi.InvImage{}, Failed: true}
	}
	return dockerapi.InvList[dockerapi.InvImage]{Items: all, Total: len(all)}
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

// An image that the server no longer has is marked, whoever removed it; one that its list
// merely does not show (the mode own) is not.
func TestCleanupRepairsAnEnrolledServersRecords(t *testing.T) {
	f := newFarHK(t)
	hand, hidden := "sha256:"+strings.Repeat("4", 64), "sha256:"+strings.Repeat("5", 64)
	for i, image := range []string{hand, hidden} {
		mustExec(t, f.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
			VALUES (?, 9, ?, 'deploy', '{}', 'failed', 'user', '1', '2026-12-10T12:00:00.000Z', ?, 'box')`, 910+i, 100+i, image)
	}
	f.gone = []string{hand}
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || !strings.Contains(out.Summary, "1 image no longer on box recorded") {
		t.Fatalf("%+v %v", out, err)
	}
	var marked []int
	rows, err := f.st.R.Query(`SELECT id FROM deploys WHERE image_removed_at IS NOT NULL AND id >= 910 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		marked = append(marked, id)
	}
	if !slices.Equal(marked, []int{910}) {
		t.Fatalf("marked %v", marked)
	}
}

// A server that does not answer a removal ends at the bound, and says what is left.
func TestCleanupOfASlowServerEndsAtItsBound(t *testing.T) {
	f := newFarHK(t)
	f.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := f.hk.run(ctx, "box")
	if err != nil || !strings.Contains(out.Skipped, "time limit: 0 removed") || out.Images[0].Outcome != "" {
		t.Fatalf("%+v %v", out, err)
	}
}

// What is typed names the server, and one server's disk read waits for no other's.
func TestAnEnrolledServersTargetAndGate(t *testing.T) {
	f := newFarHK(t)
	res, err := f.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{"server":"box"}`), actions.Options{Confirm: "images"})
	if err == nil {
		t.Fatalf("confirmed without the server's name: %+v", res.Out)
	}
	if _, err := f.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{"server":"box"}`), actions.Options{Confirm: "images on box"}); err != nil {
		t.Fatal(err)
	}
	g := &DFGate{}
	if g.For("") != g || g.For("box") != g.For("BOX") || g.For("box") == g || g.For("box") == g.For("web") {
		t.Error("a server has no slot of its own")
	}
	if (*DFGate)(nil).For("box") != nil {
		t.Error("a nil gate gates")
	}
}

// A queued or running job of a service stops the clean-up of a server too.
func TestAJobStopsAServersCleanup(t *testing.T) {
	f := newFarHK(t)
	mustExec(t, f.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:9', 'queued', 'user', '1', 'b', 'x', '{}', 'x', 60, 'x')`)
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || out.Skipped == "" || len(f.removed) != 0 || len(out.Images) != 0 {
		t.Fatalf("%+v %v %v", out, err, f.removed)
	}
}

// What one server lacks says nothing about this one's records.
func TestAServersCleanupLeavesThisServersRecords(t *testing.T) {
	f := newFarHK(t)
	here := "sha256:" + strings.Repeat("6", 64)
	mustExec(t, f.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id)
		VALUES (950, 1, 150, 'deploy', '{}', 'failed', 'user', '1', '2026-12-10T12:00:00.000Z', ?)`, here)
	f.gone = []string{here}
	if _, err := f.hk.run(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	var at *int64
	if err := f.st.R.QueryRow(`SELECT image_removed_at FROM deploys WHERE id = 950`).Scan(&at); err != nil || at != nil {
		t.Fatalf("%v %v", at, err)
	}
}

// The lease is given back, however the run ends.
func TestAServersLeaseIsReleased(t *testing.T) {
	f := newFarHK(t)
	released := 0
	counted := func() { // a lease releases once: each use gets its own
		f.lease = &Lease{Ops: f.lease.Ops, release: func() { released++ }}
	}
	counted()
	if _, err := f.hk.run(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	counted()
	if _, err := f.hk.serverDisk(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	if released != 2 {
		t.Fatalf("released %d times", released)
	}
}

// The daily run says what became of each server: a failure, one left out, one in the way of
// another removal; and it starts after the last one it reached.
func TestTheDailyRunSaysWhatBecameOfEachServer(t *testing.T) {
	f := newFarHK(t)
	mustExec(t, f.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	mustExec(t, f.st, `UPDATE servers SET state = 'enrolled', cert_serial = '2', cert_sha256 = printf('%064d', 1) WHERE name = 'web2'`)
	var asked []string
	fail := errors.New("boom")
	f.hk.Run = invokeFunc(func(_ context.Context, _ string, raw json.RawMessage) (actions.Result, error) {
		var in CleanupIn
		_ = json.Unmarshal(raw, &in)
		if in.Server == "" {
			return actions.Result{Out: CleanupOut{}}, nil
		}
		asked = append(asked, in.Server)
		return actions.Result{}, fail
	})
	last := func() (string, bool) {
		if _, err := f.hk.CleanupTask(context.Background()); err != nil && !strings.Contains(err.Error(), "failed") {
			t.Fatal(err)
		}
		f.hk.mu.Lock()
		defer f.hk.mu.Unlock()
		return strings.Join(f.hk.parts, " "), f.hk.ok
	}
	f.hk.mu.Lock()
	f.hk.ok = true
	f.hk.mu.Unlock()
	said, ok := last()
	if ok || !strings.Contains(said, "cleanup on box failed: boom") || !strings.Contains(said, "web2: left out (web2 is not connected") {
		t.Fatalf("%v %q", ok, said)
	}
	f.hk.mu.Lock()
	f.hk.parts, f.hk.ok, f.hk.lastServer = nil, true, "box"
	f.hk.mu.Unlock()
	fail = actions.Conflict("%s", RemovalBusy)
	said, ok = last()
	if !ok || !strings.Contains(said, "box: skipped, another removal is running") || strings.Index(said, "web2") > strings.Index(said, "box:") {
		t.Fatalf("%v %q", ok, said)
	}
}

// Reads of one server's disk within 45 seconds cost it one; a removal drops the answer.
func TestAServersDiskUseIsKeptForAWhile(t *testing.T) {
	f := newFarHK(t)
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	f.hk.Now = func() time.Time { return now }
	read := func() time.Time {
		o, err := f.hk.serverDisk(context.Background(), "box")
		if err != nil || !o.Complete {
			t.Fatalf("%+v %v", o, err)
		}
		return o.SampledAt
	}
	first := read()
	now = now.Add(44 * time.Second)
	if !read().Equal(first) {
		t.Error("asked again within 45 s")
	}
	now = now.Add(2 * time.Second)
	second := read()
	if second.Equal(first) {
		t.Error("kept past 45 s")
	}
	now = now.Add(time.Second)
	f.hk.removed()
	if read().Equal(second) {
		t.Error("kept past a removal")
	}
	f.away = true
	if _, err := f.hk.serverDisk(context.Background(), "box"); err == nil {
		t.Error("an old answer for a server that is away")
	}
}

// Without the image list nothing is known of the images there: never 0.
func TestAServersDiskUseWithoutItsImageList(t *testing.T) {
	f := newFarHK(t)
	f.mode, f.noImages = agentops.DockerPageOwn, true
	o, err := f.hk.serverDisk(context.Background(), "box")
	if err != nil || o.Complete {
		t.Fatalf("%+v %v", o, err)
	}
	for _, r := range o.Rows {
		if (r.Key == RowAppKept || r.Key == RowAppNotKept || r.Key == RowOtherImages) && r.Bytes != nil {
			t.Errorf("%s is told: %d", r.Key, *r.Bytes)
		}
	}
}

// An agent that keeps an image for another reason than a container using it is quoted.
func TestCleanupQuotesWhyAServerKeptAnImage(t *testing.T) {
	f := newFarHK(t)
	f.refuse = "ServerDock did not bring this image to this server"
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || out.Images[0].Outcome != "" || !strings.Contains(out.Summary, "1 kept: "+f.refuse) || strings.Contains(out.Summary, "container uses") {
		t.Fatalf("%+v %v", out, err)
	}
	f.refuse = "image is being used by stopped container"
	if out, err = f.hk.run(context.Background(), "box"); err != nil || out.Images[0].Outcome != "in_use" {
		t.Fatalf("%+v %v", out, err)
	}
}

// The image a switched move keeps for the way back stays on the server it came from.
func TestASwitchedMovesImageStaysOnItsServer(t *testing.T) {
	f := newFarHK(t)
	mustExec(t, f.st, `UPDATE services SET active_deploy_id = NULL WHERE id = 9`)
	mustExec(t, f.st, `INSERT INTO app_moves(mode, from_service_id, from_ref, from_server, from_instance, from_cert_serial, from_deploy_id, to_ref, state, choices_json, actor_kind, actor_id, created_at)
		VALUES ('move', 9, 'far/web', 'box', 'i', '1', 900, 'shop/web', 'switched', '{}', 'user', '1', 'x')`)
	pv, err := callAs[CleanupOut](f.svcRig, adminActor(), "cleanup.preview", m{"server": "box"})
	if err != nil || slices.ContainsFunc(pv.Images, func(i CleanupImage) bool { return i.ID == farLive }) {
		t.Fatalf("%+v %v", pv, err)
	}
}

// Only "not found" says an image is gone.
func TestAnInspectThatFailsMarksNothing(t *testing.T) {
	f := newFarHK(t)
	hidden := "sha256:" + strings.Repeat("7", 64)
	mustExec(t, f.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
		VALUES (960, 9, 160, 'deploy', '{}', 'failed', 'user', '1', '2026-12-10T12:00:00.000Z', ?, 'box')`, hidden)
	f.blind = true
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || strings.Contains(out.Summary, "no longer on box") {
		t.Fatalf("%+v %v", out, err)
	}
}

type oldServers struct{}

func (oldServers) For(_ context.Context, srv Server, _ ...string) (*Lease, error) {
	return nil, &ServerError{Server: srv.Name, Err: ErrAgentTooOld}
}

// An older agent is server_agent_old, so that a page can offer the upgrade.
func TestAnOlderAgentIsToldByCode(t *testing.T) {
	_, err := LeaseDockerServer(context.Background(), oldServers{}, "box")
	var u *actions.UserError
	if !errors.As(err, &u) || u.Code != "server_agent_old" {
		t.Fatalf("%#v", err)
	}
}

// gone is a server that goes away when it is asked to remove.
type goesAway struct {
	agentops.Caller
}

func (g goesAway) Call(ctx context.Context, op string, args any, on func(agent.Line)) (json.RawMessage, error) {
	if op == agent.OpImageRemove {
		return nil, errors.New("hub: the session ended")
	}
	return g.Caller.Call(ctx, op, args, on)
}

// A server that goes away in the middle: that image's outcome is not known, and it is said so.
func TestAServerThatGoesAwayInTheMiddleOfACleanup(t *testing.T) {
	f := newFarHK(t)
	f.lease = &Lease{Ops: agentops.NewClient(goesAway{f.caller})}
	_, err := f.hk.run(context.Background(), "box")
	for _, want := range []string{"no answer from box", "not known whether", "the rest were not tried"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q missing: %v", want, err)
		}
	}
	if agentAnswered(&agent.OpError{Code: agent.CodeTimeout}) || !agentAnswered(&agent.OpError{Code: agent.CodeDocker}) {
		t.Error("an op that ran out of time is not an answer; Docker's failure is")
	}
}

// A name that is no connected server leaves nothing behind: each gate is kept until a
// restart, and a write token can ask for any name (security review of 46-C, A1).
func TestMadeUpServerNamesKeepNoGate(t *testing.T) {
	f := newFarHK(t)
	f.hk.Gate = &DFGate{}
	for i := range 200 {
		if _, err := f.hk.serverDisk(context.Background(), "made-up-"+strconv.Itoa(i)); err == nil {
			t.Fatal("a name that is no server was answered")
		}
	}
	if n := len(f.hk.Gate.servers); n != 0 {
		t.Errorf("%d gates kept", n)
	}
	if _, err := f.hk.serverDisk(context.Background(), "box"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.hk.Gate.servers); n != 1 {
		t.Errorf("%d gates for one server", n)
	}
}

// A deploy that is queued while the server is being asked stops the mark: the busy check and
// the mark are one transaction.
func TestAJobThatStartsBetweenTheInspectAndTheMarkStopsTheRepair(t *testing.T) {
	f := newFarHK(t)
	hand := "sha256:" + strings.Repeat("8", 64)
	mustExec(t, f.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
		VALUES (970, 9, 170, 'deploy', '{}', 'failed', 'user', '1', '2026-12-10T12:00:00.000Z', ?, 'box')`, hand)
	f.gone = []string{hand}
	f.onInspect = func() {
		if _, err := f.st.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES ('deploy', 'service:9', 'queued', 'user', '1', 'b', 'x', '{}', 'x', 60, 'x')`); err != nil {
			t.Error(err)
		}
	}
	out, err := f.hk.run(context.Background(), "box")
	if err != nil || !strings.Contains(out.Skipped, "a deploy started") || len(f.removed) != 0 {
		t.Fatalf("%+v %v %v", out, err, f.removed)
	}
	var at *int64
	if err := f.st.R.QueryRow(`SELECT image_removed_at FROM deploys WHERE id = 970`).Scan(&at); err != nil || at != nil {
		t.Fatalf("%v %v", at, err)
	}
}

// A read of a server's disk that began before something was removed there is not kept.
func TestADiskReadFromBeforeARemovalIsNotKept(t *testing.T) {
	f := newFarHK(t)
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	f.hk.Now = func() time.Time { return now }
	f.onDisk = func() { f.hk.DropServerDisk("BOX") }
	first, err := f.hk.serverDisk(context.Background(), "box")
	if err != nil {
		t.Fatal(err)
	}
	f.onDisk = nil
	now = now.Add(time.Second)
	second, err := f.hk.serverDisk(context.Background(), "box")
	if err != nil || second.SampledAt.Equal(first.SampledAt) {
		t.Fatalf("an answer from before the removal was kept: %v %v", second.SampledAt, err)
	}
}

// A run that was stopped remembers the server it reached, and the next one starts after it.
func TestTheDailyRunRemembersTheLastServerItReached(t *testing.T) {
	f := newFarHK(t)
	mustExec(t, f.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	mustExec(t, f.st, `UPDATE servers SET state = 'enrolled', cert_serial = '2', cert_sha256 = printf('%064d', 1) WHERE name = 'web2'`)
	ctx, stop := context.WithCancel(context.Background())
	f.hk.Run = invokeFunc(func(context.Context, string, json.RawMessage) (actions.Result, error) {
		stop() // the run's time ends while box is cleaned
		return actions.Result{Out: CleanupOut{}}, nil
	})
	f.hk.cleanupServers(ctx)
	f.hk.mu.Lock()
	f.hk.parts = nil
	f.hk.mu.Unlock()
	f.hk.Run = invokeFunc(func(context.Context, string, json.RawMessage) (actions.Result, error) {
		return actions.Result{}, errors.New("boom")
	})
	f.hk.cleanupServers(context.Background())
	f.hk.mu.Lock()
	said := strings.Join(f.hk.parts, " ")
	f.hk.mu.Unlock()
	if web2, box := strings.Index(said, "web2:"), strings.Index(said, "box "); web2 < 0 || box < 0 || web2 > box {
		t.Fatalf("%q", said)
	}
}
