package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (g *syncRig) runner(t *testing.T) *Runner {
	t.Helper()
	return &Runner{cfg: RunnerConfig{DB: g.DB, Servers: g.ss}}
}

// An agent without volume_stream/1 is refused in plain words; with it, and only with instances/1
// besides, it is also known to take apps of several containers.
func TestVolumeServerByCapability(t *testing.T) {
	for _, c := range []struct {
		caps    []string
		several bool
		refused bool
	}{
		{[]string{agent.CapDeploy}, false, true},
		{[]string{agent.CapDeploy, agent.CapVolumeStream}, false, false},
		{[]string{agent.CapDeploy, agent.CapVolumeStream, agent.CapInstances}, true, false},
	} {
		g := newSyncRig(t)
		svc := g.service(t, "web1", "shop", "api")
		g.box.caps = c.caps
		g.start(t, "web1")
		v, err := g.runner(t).VolumeServer(context.Background(), svc)
		if c.refused {
			if err == nil || !strings.Contains(err.Error(), "update the agent of web1 first") {
				t.Errorf("caps %v: %v", c.caps, err)
			}
			continue
		}
		if err != nil || v == nil {
			t.Fatalf("caps %v: %v", c.caps, err)
		}
		if v.Several != c.several || v.Ops.ReportsVolumes() != true {
			t.Errorf("caps %v: several %v reports %v", c.caps, v.Several, v.Ops.ReportsVolumes())
		}
		v.Release()
	}
}

// A copy with Stop that was cut off may still have Docker stopping the app when the server
// connects again, so that it looks running: the server is looked at once more after the grace.
func TestSyncOnceMoreAfterACutOffStopCopy(t *testing.T) {
	for _, cut := range []bool{false, true} {
		g := newSyncRig(t)
		svc := g.service(t, "web1", "shop", "api")
		g.ss.cfg.CutStopWait = 50 * time.Millisecond
		if cut {
			mustExec(t, g.DB, `INSERT INTO volume_backups(service_id, service_ref, volume, part, kind, mode, state, object_key, started_at, finished_at)
				VALUES (?, 'shop/api', 'data', '', 'manual', 'stop', 'failed', 'k', 'x', ?)`, svc, jobs.FormatTime(time.Now()))
		}
		if d, err := g.ss.cutStop(context.Background(), "web1"); err != nil || (d != 0) != cut || cut && d != 15*time.Second {
			t.Fatalf("cut %v: wait %v %v", cut, d, err)
		}
		g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}}
		g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
		want := 1
		if cut {
			want = 2
		}
		g.WaitSession(t, "web1", 0)
		lists := func() (n int) {
			for _, op := range g.box.ops() {
				if op == "list" {
					n++
				}
			}
			return n
		}
		deadline := time.Now().Add(10 * time.Second)
		for lists() < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		if n := lists(); n != want {
			t.Errorf("cut %v: the server was read %d times, want %d: %v", cut, n, want, g.box.ops())
		}
	}
}

// A volume an enrolled server's container mounts and the records do not explain is found, as on
// this server. That server is not trusted: its rows end at a cap, and this server's Docker is
// never asked about them.
func TestFoundVolumesOfAnEnrolledServer(t *testing.T) {
	for _, caps := range [][]string{{agent.CapDeploy}, {agent.CapDeploy, agent.CapVolumeStream}} {
		g := newSyncRig(t)
		svc := g.service(t, "web1", "shop", "api")
		var vols []agentops.StateVolume
		for i := range maxFoundRemote + 8 {
			name, err := DockerVolumeName(hubtest.Instance, svc, "v"+strconv.Itoa(i), "")
			if err != nil {
				t.Fatal(err)
			}
			vols = append(vols, agentops.StateVolume{Name: name, Target: "/data" + strconv.Itoa(i)})
		}
		g.box.caps = caps
		g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running", vols: vols}}
		g.start(t, "web1")
		var found int
		if err := g.DB.R.QueryRow(`SELECT count(*) FROM spare_volumes WHERE state = 'found'`).Scan(&found); err != nil {
			t.Fatal(err)
		}
		want := 0
		if len(caps) > 1 {
			want = maxFoundRemote
		}
		if found != want {
			t.Errorf("caps %v: %d found volumes, want %d", caps, found, want)
		}
	}
}

// The volume a failed restore left on an enrolled server goes with the next sync; one a container
// mounts, and one of an agent that does not say what is mounted, stays.
func TestSyncCleansFailedVolumesOfAnEnrolledServer(t *testing.T) {
	for _, c := range []struct {
		capable, mounted, removed bool
	}{{true, false, true}, {true, true, false}, {false, false, false}} {
		g := newSyncRig(t)
		svc := g.service(t, "web1", "shop", "api")
		mustExec(t, g.DB, `INSERT INTO spare_volumes(service_id, volume, part, target, state, reason, since, created_at) VALUES (?, 'data', 'deadbeef', '/data', 'failed', 'restore', 'x', '2026-12-01T00:00:00.000Z')`, svc)
		name, err := DockerVolumeName(hubtest.Instance, svc, "data", "deadbeef")
		if err != nil {
			t.Fatal(err)
		}
		g.box.caps = []string{agent.CapDeploy}
		if c.capable {
			g.box.caps = append(g.box.caps, agent.CapVolumeStream)
		}
		ctr := fakeCtr{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}
		if c.mounted {
			ctr.vols = []agentops.StateVolume{{Name: name, Target: "/data"}}
		}
		g.box.list = []fakeCtr{ctr}
		var gone []string
		var mu sync.Mutex
		g.box.extra = map[string]agent.Handler{agent.OpVolumeRemove: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &a)
			mu.Lock()
			defer mu.Unlock()
			gone = append(gone, a.Name)
			return struct{}{}, nil
		}}
		g.start(t, "web1")
		mu.Lock()
		got := slices.Clone(gone)
		mu.Unlock()
		if (len(got) == 1 && got[0] == name) != c.removed || !c.removed && len(got) != 0 {
			t.Errorf("%+v: removed %v", c, got)
		}
	}
}

// A server's container labels can name any service. Its sync cleans up only its own: the failed
// volume of a service elsewhere keeps its row.
func TestSyncLeavesAnotherServersFailedVolumes(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	other := g.service(t, "web2", "shelf", "books")
	mustExec(t, g.DB, `INSERT INTO spare_volumes(service_id, volume, part, target, state, reason, since, created_at) VALUES (?, 'data', 'deadbeef', '/data', 'failed', 'restore', 'x', '2026-12-01T00:00:00.000Z')`, other)
	g.box.caps = []string{agent.CapDeploy, agent.CapVolumeStream}
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}, {id: ctrID(2), svc: other, dep: 1, att: 1, state: "running"}}
	var asked atomic.Int32
	g.box.extra = map[string]agent.Handler{agent.OpVolumeRemove: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		asked.Add(1)
		return struct{}{}, nil
	}}
	g.start(t, "web1")
	var rows int
	if err := g.DB.R.QueryRow(`SELECT count(*) FROM spare_volumes WHERE service_id = ?`, other).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || asked.Load() != 0 {
		t.Errorf("rows %d, web1 was asked %d times", rows, asked.Load())
	}
}

// Past the cap a volume cannot be recorded, so its service is left alone: the container that
// mounts it may be all that tells of the data, and is not removed.
func TestServiceAtTheFoundCapIsLeftAlone(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	orphan := g.deploy2(t, svc, "failed", false)
	var vols []agentops.StateVolume
	for i := range maxFoundRemote + 1 {
		name, err := DockerVolumeName(hubtest.Instance, svc, "v"+strconv.Itoa(i), "")
		if err != nil {
			t.Fatal(err)
		}
		vols = append(vols, agentops.StateVolume{Name: name, Target: "/data" + strconv.Itoa(i)})
	}
	g.box.caps = []string{agent.CapDeploy, agent.CapVolumeStream}
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}, {id: ctrID(2), svc: svc, dep: orphan, att: 1, state: "running", vols: vols}}
	g.start(t, "web1")
	if g.box.indexOf("remove:"+ctrID(2)[:4]) >= 0 {
		t.Errorf("a container of a service with unrecorded volumes was removed: %v", g.box.ops())
	}
}
