package dockerview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// farServers answers like the agents of enrolled servers: each op from answers, by server.
type farServers struct {
	mode  map[string]string // the server's --docker-page; a name that is not there is away
	asked []string          // "server op"
}

func (f *farServers) For(_ context.Context, srv deploy.Server, caps ...string) (*deploy.Lease, error) {
	if !slices.Equal(caps, []string{agent.CapServerOps}) {
		return nil, errors.New("asked for another capability")
	}
	if _, ok := f.mode[srv.Name]; !ok {
		return nil, &deploy.ServerError{Server: srv.Name, Err: deploy.ErrServerOffline}
	}
	return &deploy.Lease{Ops: agentops.NewClient(farAgent{f, srv.Name})}, nil
}

type farAgent struct {
	f      *farServers
	server string
}

func (a farAgent) Call(_ context.Context, op string, _ any, _ func(agent.Line)) (json.RawMessage, error) {
	a.f.asked = append(a.f.asked, a.server+" "+op)
	id := func(c string) string { return strings.Repeat(c, 64) }
	var v any
	switch op {
	case agent.OpDockerInventory:
		list := func(img string) dockerapi.InvImage {
			return dockerapi.InvImage{ID: "sha256:" + id(img), Tags: []string{a.server + "/" + img + ":1"}, TagsSHA: id("f"), Size: 5}
		}
		v = agentops.InventoryResult{Mode: a.f.mode[a.server], OwnImages: []string{"sha256:" + id("1")},
			Containers: dockerapi.InvList[dockerapi.InvContainer]{Items: []dockerapi.InvContainer{}},
			Images:     dockerapi.InvList[dockerapi.InvImage]{Items: []dockerapi.InvImage{list("1"), list("2"), list("3")}, Total: 3},
			Volumes:    dockerapi.InvList[dockerapi.InvVolume]{Items: []dockerapi.InvVolume{}},
			Networks:   dockerapi.InvList[dockerapi.InvNetwork]{Items: []dockerapi.InvNetwork{}}}
	case agent.OpDiskUsage:
		v = agentops.DiskUsageResult{LayersSize: 500}
	case agent.OpDockerRemove:
		v = agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}
	default:
		return nil, errors.New("not expected: " + op)
	}
	return json.Marshal(v)
}

const otherInstall = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

// farRig is a panel with two enrolled servers; image 2 is one a deploy on "web1" ran.
func farRig(t *testing.T) (*rig, *farServers) {
	g := newRig(t)
	f := &farServers{mode: map[string]string{"web1": agentops.DockerPageClean, "web2": agentops.DockerPageView}}
	g.v.Servers = f
	g.onServer("shop", "web", "web1")
	// Every enrolled agent has an install id of its own.
	g.exec(`INSERT OR IGNORE INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	g.exec(`UPDATE servers SET instance_id = ?`, otherInstall)
	g.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
		VALUES ((SELECT id FROM services WHERE name = 'web'), 1, 'deploy', '{}', 'succeeded', 'user', 'u', '2026-01-01T00:00:00.000Z', ?, 'web1')`, "sha256:"+strings.Repeat("2", 64))
	return g, f
}

func (g *rig) onServer(project, name, server string) {
	g.t.Helper()
	g.exec(`INSERT OR IGNORE INTO servers(name, state, created_at, updated_at) VALUES (?, 'pending', 'x', 'x')`, server)
	g.exec(`INSERT OR IGNORE INTO projects(id, name, server_name, created_at) VALUES (1, ?, ?, 'x')`, project, server)
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, ?, 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, name)
}

func TestAnEnrolledServersDockerPage(t *testing.T) {
	g, f := farRig(t)
	ctx := context.Background()
	read := func(server string) (InventoryOut, error) {
		on, err := g.v.On(ctx, server)
		if err != nil {
			return InventoryOut{}, err
		}
		return on.Read(ctx, false)
	}
	classes := func(o InventoryOut) (out []string) {
		for _, i := range o.Images {
			out = append(out, i.Managed.Class)
		}
		return out
	}
	// What the agent brought and what a deploy there ran are ServerDock's.
	o, err := read("web1")
	if err != nil || o.Server != "web1" || o.Mode != "clean" || !slices.Equal(classes(o), []string{ClassServerDock, ClassServerDock, ClassForeign}) {
		t.Fatalf("%+v %v", o, err)
	}
	if o.Images[1].Managed.Links[0].Service != "web" {
		t.Fatalf("links %+v", o.Images[1].Managed)
	}
	// web2's facts are its own: web1's deploy does not colour them.
	if o, err = read("web2"); err != nil || !slices.Equal(classes(o), []string{ClassServerDock, ClassForeign, ClassForeign}) || !strings.HasPrefix(o.Images[0].Tags[0], "web2/") {
		t.Fatalf("%+v %v", o, err)
	}
	// One view of an enrolled server is kept, with one timer.
	if g.v.other == nil || g.v.other.server != "web2" || g.tm.count() != 1 {
		t.Fatalf("kept %v, timers %d", g.v.other, g.tm.count())
	}
	// A server that goes away shows no old list.
	delete(f.mode, "web2")
	if _, err = read("web2"); err == nil || !strings.Contains(err.Error(), "web2 is not connected") {
		t.Fatalf("away: %v", err)
	}
	if g.v.other != nil || g.tm.count() != 0 {
		t.Fatalf("kept %v, timers %d", g.v.other, g.tm.count())
	}
	if err := (InventoryIn{Server: "../etc"}).Validate(); err == nil {
		t.Error("an odd name was accepted")
	}
}

func TestPruningOnAnEnrolledServer(t *testing.T) {
	g, f := farRig(t)
	ctx := context.Background()
	preview := func(server, kind string) PreviewOut {
		on, err := g.v.On(ctx, server)
		if err != nil {
			t.Fatal(err)
		}
		p, err := on.Preview(ctx, kind)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Only a server whose root said clean offers anything, and only what nobody of ServerDock's holds.
	for _, kind := range []string{"containers", "images", "volumes", "networks", "build_cache"} {
		if p := preview("web2", kind); len(p.Items) != 0 || p.Note != notCleanNote {
			t.Errorf("%s on a view server: %+v", kind, p)
		}
	}
	f.asked = nil
	p := preview("web1", "images")
	if n := len(slices.DeleteFunc(slices.Clone(f.asked), func(s string) bool { return s != "web1 "+agent.OpDockerInventory })); n != 1 {
		t.Errorf("one preview read the inventory %d times", n)
	}
	if len(p.Items) != 1 || p.Items[0].Ref != "sha256:"+strings.Repeat("3", 64) {
		t.Fatalf("%+v", p)
	}
	// An image that this server's history names too: a removal over there says nothing of it.
	g.exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id)
		VALUES (70, 1, 70, 'deploy', '{}', 'succeeded', 'user', 'u', '2026-01-01T00:00:00.000Z', ?)`, "sha256:"+strings.Repeat("3", 64))
	on, _ := g.v.On(ctx, "web1")
	on.HK = &deploy.Housekeeping{DB: g.st}
	out, err := on.prune(ctx, actions.Call{Actor: actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now())}, PruneIn{Kind: "images", Server: "web1", Items: []PruneItem{
		{Ref: p.Items[0].Ref, Fingerprint: p.Items[0].Fingerprint}, {Ref: "sha256:" + strings.Repeat("2", 64), Fingerprint: strings.Repeat("f", 64)}}})
	if err != nil || out.Removed != 1 || out.Kept != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	if n := len(slices.DeleteFunc(slices.Clone(f.asked), func(s string) bool { return s != "web1 "+agent.OpDockerRemove })); n != 1 {
		t.Fatalf("asked %v", f.asked)
	}
	var marked int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_removed_at IS NOT NULL`).Scan(&marked); err != nil || marked != 0 {
		t.Fatalf("marked %d %v", marked, err)
	}
}

// What a person types names the enrolled server.
func TestAPruneOnAnEnrolledServerNamesIt(t *testing.T) {
	for _, c := range []struct {
		in   PruneIn
		want string
	}{
		{PruneIn{Kind: "images", Items: []PruneItem{{Ref: "a"}, {Ref: "b"}}}, "prune 2 images"},
		{PruneIn{Kind: "images", Items: []PruneItem{{Ref: "a"}, {Ref: "b"}}, Server: "web1"}, "prune 2 images on web1"},
		{PruneIn{Kind: "volumes", Items: []PruneItem{{Ref: "data"}}, Server: "web1"}, "data on web1"},
		{PruneIn{Kind: "build_cache", Server: "web1"}, "prune build cache on web1"},
	} {
		if got := pruneTarget(c.in); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// A deploy on the server that ran the image after the loop began keeps it: the panel reads
// its own records again before each removal.
func TestAPruneKeepsAnImageADeployThereRanSinceTheList(t *testing.T) {
	g, f := farRig(t)
	ctx := context.Background()
	on, err := g.v.On(ctx, "web1")
	if err != nil {
		t.Fatal(err)
	}
	on.HK = &deploy.Housekeeping{DB: g.st}
	ref := "sha256:" + strings.Repeat("3", 64)
	g.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id, server_name)
		VALUES (1, 2, 'deploy', '{}', 'failed', 'user', 'u', '2026-01-01T00:00:00.000Z', ?, 'web1')`, ref)
	f.asked = nil
	var oc PruneOutcome
	var out PruneOut
	var stopped string
	on.removeOne(ctx, PruneIn{Kind: "images", Server: "web1"}, PruneItem{Ref: ref, Fingerprint: strings.Repeat("f", 64)}, &oc, &out, &stopped)
	if oc.Status != StatusKept || len(f.asked) != 0 {
		t.Fatalf("%+v %v", oc, f.asked)
	}
}

// A prune on an enrolled server drops the kept answer of its disk use.
func TestAPruneOnAnEnrolledServerDropsItsDiskUse(t *testing.T) {
	g, f := farRig(t)
	ctx := context.Background()
	hk := &deploy.Housekeeping{DB: g.st, Servers: f, Disk: &deploy.DiskUse{}}
	g.v.HK = hk
	reg := actions.New(g.alog, nil)
	deploy.RegisterHousekeepingActions(reg, hk)
	admin := actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now())
	reads := func() int {
		if _, err := reg.Invoke(ctx, admin, "housekeeping.disk", json.RawMessage(`{"server":"web1"}`), actions.Options{}); err != nil {
			t.Fatal(err)
		}
		return len(slices.DeleteFunc(slices.Clone(f.asked), func(s string) bool { return s != "web1 "+agent.OpDiskUsage }))
	}
	if first, again := reads(), reads(); first != 1 || again != 1 {
		t.Fatalf("the answer is not kept: %d %d (%v)", first, again, f.asked)
	}
	on, err := g.v.On(ctx, "web1")
	if err != nil {
		t.Fatal(err)
	}
	on.dropAfterPrune()
	if n := reads(); n != 2 {
		t.Fatalf("asked %d times: the answer from before the prune was kept", n)
	}
}
