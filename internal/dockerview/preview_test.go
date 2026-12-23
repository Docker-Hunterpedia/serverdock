package dockerview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// fullOps is the agent with the prune ops. Each call is counted; block makes it wait.
type fullOps struct {
	fakeOps
	stopped    dockerapi.InvList[dockerapi.InvContainer]
	sizes      agentops.VolumeSizesResult
	cache      agentops.BuildCacheSummary
	users      map[string]int // ref -> count (the filtered reads)
	userCalls  atomic.Int32
	userRefs   [][]string
	stoppedN   atomic.Int32
	sizesN     atomic.Int32
	cacheN     atomic.Int32
	sizesBlock chan struct{}
	removeFn   func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error)
	removed    []agentops.RemoveForeignArgs
	inGate     atomic.Int32
	maxInGate  atomic.Int32
}

func (f *fullOps) VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error) {
	f.sizesN.Add(1)
	n := f.inGate.Add(1)
	for {
		m := f.maxInGate.Load()
		if n <= m || f.maxInGate.CompareAndSwap(m, n) {
			break
		}
	}
	defer f.inGate.Add(-1)
	if f.sizesBlock != nil {
		select {
		case <-f.sizesBlock:
		case <-ctx.Done():
			return agentops.VolumeSizesResult{}, ctx.Err()
		}
	}
	return f.sizes, nil
}

func (f *fullOps) PreviewStopped(ctx context.Context) (dockerapi.InvList[dockerapi.InvContainer], error) {
	f.stoppedN.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
		}
	}
	return f.stopped, nil
}

func (f *fullOps) PreviewBuildCache(ctx context.Context, cutoff time.Time) (agentops.BuildCacheSummary, error) {
	f.cacheN.Add(1)
	return f.cache, nil
}

func (f *fullOps) PreviewUsers(ctx context.Context, kind string, refs []string) ([]agentops.RefUsers, error) {
	f.userCalls.Add(1)
	f.mu.Lock()
	f.userRefs = append(f.userRefs, refs)
	f.mu.Unlock()
	var out []agentops.RefUsers
	for _, r := range refs {
		out = append(out, agentops.RefUsers{Ref: r, Count: f.users[r], Names: []string{}})
	}
	return out, nil
}

func newFullRig(t *testing.T) (*rig, *fullOps) {
	g := newRig(t)
	fo := &fullOps{}
	g.ops = &fo.fakeOps
	g.hk = &deploy.Housekeeping{DB: g.st}
	g.v = New(Deps{DB: g.st, Full: fo, HK: g.hk, Audit: g.alog, Install: install, Now: g.clk.Now, AfterFunc: g.tm.AfterFunc, Gate: &deploy.DFGate{},
		Managed: func(ctx context.Context) (map[string]string, error) { return deployManaged(ctx, g.st) }})
	return g, fo
}

const created = "2026-01-02T03:04:05Z"

func img(c string, tags []string, size, shared int64, digests int) dockerapi.InvImage {
	im := dockerapi.InvImage{ID: imgid(c), Tags: tags, TagsSHA: dockerapi.TagsHash(tags), Size: size, SharedSize: shared, Digests: digests}
	if im.Tags == nil {
		im.Tags = []string{}
	}
	return im
}

func vol(name, driver, createdAt string, sdf dockerapi.SDFacts) dockerapi.InvVolume {
	return dockerapi.InvVolume{Name: name, Driver: driver, CreatedAt: createdAt, SD: sdf}
}

func TestStoppedContainersPreview(t *testing.T) {
	g, fo := newFullRig(t)
	st := func(n int, name, state string, size int64, sdf dockerapi.SDFacts) dockerapi.InvContainer {
		c := ctr(n, name, state, imgid("a"), sdf, nil, nil)
		c.SizeRw, c.Created, c.Status = size, 1700000000, "Exited (0) 3 months ago"
		return c
	}
	fo.stopped = list(
		st(1, "old", "exited", 2048, dockerapi.SDFacts{}),
		st(2, "mine", "exited", 10, sd("serverdock.instance", install)),
		st(3, "made", "created", -1, dockerapi.SDFacts{}),
		st(4, "running", "running", 5, dockerapi.SDFacts{}),
	)
	out, err := g.v.Preview(t.Context(), "containers")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Items[0].Ref != hid(1) || out.Items[1].Ref != hid(3) {
		t.Fatalf("%+v", out.Items)
	}
	if !out.Items[0].Preselect || !out.Items[1].Preselect || out.Items[0].Fingerprint != dockerapi.UnixTime(1700000000) {
		t.Fatalf("%+v", out.Items[0])
	}
	// One size is unknown: the total says "up to", never a quiet sum.
	if out.BytesEstimate == nil || *out.BytesEstimate != 2048 || out.BytesWording != "up to" {
		t.Fatalf("estimate %v %q", out.BytesEstimate, out.BytesWording)
	}
}

func TestImagesPreviewRules(t *testing.T) {
	g, fo := newFullRig(t)
	g.exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'nginx:1', 1)`, imgid("1"))
	many := make([]string, 40)
	for i := range many {
		many[i] = fmt.Sprintf("registry.example.com/x:%d", i)
	}
	fo.res = agentops.InventoryResult{
		Containers: list(ctr(1, "uses", "exited", imgid("4"), dockerapi.SDFacts{}, nil, nil)),
		Images: list(
			img("1", []string{"nginx:1"}, 100, 0, 1),                     // managed: never
			img("2", nil, 400, 100, 0),                                   // dangling, unused: ticked
			img("3", []string{"redis:7"}, 300, -1, 1),                    // tagged, unused: listed, unticked, pull again
			img("4", []string{"used:1"}, 50, 0, 1),                       // a stopped container uses it
			img("5", []string{"serverdock.invalid/shop/api:3"}, 9, 0, 0), // ServerDock's build
			img("6", many[:4], 10, 0, 1),
		),
	}
	out, err := g.v.Preview(t.Context(), "images")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 3 {
		t.Fatalf("%+v", out.Items)
	}
	by := map[string]PreviewItem{}
	for _, it := range out.Items {
		by[it.Ref] = it
	}
	if d := by[imgid("2")]; !d.Preselect || d.Fingerprint != dockerapi.TagsHash(nil) || d.Bytes == nil || *d.Bytes != 300 {
		t.Errorf("dangling: %+v", d)
	}
	if d := by[imgid("3")]; d.Preselect || !d.PullAgain || d.Bytes == nil || *d.Bytes != 300 || !strings.Contains(d.Detail, "up to") {
		t.Errorf("tagged: %+v", d)
	}
	// One size has no shared figure: "up to".
	if out.BytesWording != "up to" {
		t.Errorf("wording %q", out.BytesWording)
	}
	// An image with 40 tags makes an item the size of one with 1 (the fingerprint is a hash).
	big := img("7", many, 1, 0, 1)
	big.Tags, big.TagsMore = many[:4], 36
	fo.res.Images = list(img("8", []string{"a:1"}, 1, 0, 1), big)
	g.clk.Add(time.Minute)
	out, err = g.v.Preview(t.Context(), "images")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items[0].Fingerprint) != 64 || len(out.Items[1].Fingerprint) != 64 || out.Items[1].Fingerprint != dockerapi.TagsHash(many) {
		t.Fatalf("fingerprints %q %q", out.Items[0].Fingerprint, out.Items[1].Fingerprint)
	}
}

func TestVolumesPreviewIsLocalOnlyNeverPreselectedAndSizesAreHonest(t *testing.T) {
	g, fo := newFullRig(t)
	g.service(7, "shop", "api")
	fo.res = agentops.InventoryResult{
		Containers: list(ctr(1, "uses", "exited", imgid("a"), dockerapi.SDFacts{}, []string{"mounted"}, nil)),
		Volumes: list(
			vol("free", "local", created, dockerapi.SDFacts{}),
			vol("mounted", "local", created, dockerapi.SDFacts{}),
			vol("plugin", "nfs", created, dockerapi.SDFacts{}),
			vol("nocreated", "local", "", dockerapi.SDFacts{}),
			vol("detached", "local", created, sd("serverdock.instance", install, "serverdock.service", "7")),
			vol("other", "local", created, sd("serverdock.instance", "ffffffffffffffffffffffffffffffff")),
			vol("unsized", "local", created, dockerapi.SDFacts{}),
		),
	}
	fo.sizes = agentops.VolumeSizesResult{Volumes: []dockerapi.VolumeSize{{Name: "free", Size: 4096, SizeKnown: true}, {Name: "unsized"}}}
	out, err := g.v.Preview(t.Context(), "volumes")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Items[0].Ref != "free" || out.Items[1].Ref != "unsized" {
		t.Fatalf("%+v", out.Items)
	}
	for _, it := range out.Items {
		if it.Preselect {
			t.Errorf("%s is preselected", it.Ref)
		}
	}
	if it := out.Items[1]; it.Bytes != nil {
		t.Errorf("an unsized volume has bytes %v", *it.Bytes)
	}
	if out.BytesWording != "at least" || *out.BytesEstimate != 4096 {
		t.Errorf("estimate %v %q", out.BytesEstimate, out.BytesWording)
	}
}

func TestNetworksPreview(t *testing.T) {
	g, fo := newFullRig(t)
	fo.res = agentops.InventoryResult{
		Containers: list(ctr(1, "uses", "exited", imgid("a"), dockerapi.SDFacts{}, nil, []string{hid(21)})),
		Networks: list(
			dockerapi.InvNetwork{ID: hid(20), Name: "bridge", Driver: "bridge", Created: created},
			dockerapi.InvNetwork{ID: hid(21), Name: "used", Driver: "bridge", Created: created},
			dockerapi.InvNetwork{ID: hid(22), Name: "free", Driver: "bridge", Created: created},
			dockerapi.InvNetwork{ID: hid(23), Name: "ours", Driver: "bridge", Created: created, SD: sd("serverdock.instance", install, "serverdock.project", "1")},
			dockerapi.InvNetwork{ID: hid(24), Name: "ov", Driver: "overlay", Scope: "swarm", Created: created},
		),
	}
	out, err := g.v.Preview(t.Context(), "networks")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].Ref != hid(22) || !out.Items[0].Preselect || out.BytesEstimate != nil || out.Note != "Networks use no disk space." {
		t.Fatalf("%+v", out)
	}
}

func TestBuildCachePreview(t *testing.T) {
	g, fo := newFullRig(t)
	fo.cache = agentops.BuildCacheSummary{Entries: 214, Bytes: 3_400_000_000, Oldest: "2026-01-01T00:00:00Z", Newest: "2026-02-01T00:00:00Z"}
	out, err := g.v.Preview(t.Context(), "build_cache")
	if err != nil {
		t.Fatal(err)
	}
	if out.BuildCache == nil || out.BuildCache.Entries != 214 || !out.BuildCache.Cutoff.Equal(g.clk.Now()) || len(out.Items) != 1 || out.Items[0].Ref != "build_cache" || !out.Items[0].Preselect {
		t.Fatalf("%+v", out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "RUN ") || strings.Contains(strings.ToLower(string(raw)), "description") {
		t.Fatal("a description reached the preview")
	}
	fo.cache = agentops.BuildCacheSummary{}
	g.clk.Add(time.Minute)
	if out, _ = g.v.Preview(t.Context(), "build_cache"); len(out.Items) != 0 {
		t.Fatal("an empty cache offers an item")
	}
}

func TestPreviewCapIs200WithTheTotal(t *testing.T) {
	g, fo := newFullRig(t)
	for i := 0; i < 250; i++ {
		fo.res.Networks.Items = append(fo.res.Networks.Items, dockerapi.InvNetwork{ID: hid(1000 + i), Name: fmt.Sprintf("n%d", i), Driver: "bridge", Created: created})
	}
	fo.res.Networks.Total = 250
	out, err := g.v.Preview(t.Context(), "networks")
	if err != nil || len(out.Items) != 200 || out.Total != 250 || !out.Truncated {
		t.Fatalf("%d items, total %d, truncated %v, %v", len(out.Items), out.Total, out.Truncated, err)
	}
}

func TestUsedByCutPreviewReadsEachCandidateAndDropsOnesWithUsers(t *testing.T) {
	g, fo := newFullRig(t)
	fo.res = agentops.InventoryResult{
		Containers: dockerapi.InvList[dockerapi.InvContainer]{Items: []dockerapi.InvContainer{ctr(1, "a", "running", imgid("9"), dockerapi.SDFacts{}, nil, nil)}, Total: 900, Truncated: true},
		Images:     list(img("a", nil, 10, 0, 0), img("b", nil, 20, 0, 0), img("c", nil, 30, 0, 0)),
	}
	// Image b's only user is outside the cut list.
	fo.users = map[string]int{imgid("b"): 1}
	out, err := g.v.Preview(t.Context(), "images")
	if err != nil {
		t.Fatal(err)
	}
	if !out.UsersChecked || len(out.Items) != 2 || out.Items[0].Ref != imgid("a") || out.Items[1].Ref != imgid("c") {
		t.Fatalf("%+v", out)
	}
	if fo.userCalls.Load() != 1 || len(fo.userRefs[0]) != 3 {
		t.Fatalf("filtered reads: %d calls, refs %v", fo.userCalls.Load(), fo.userRefs)
	}
}

func TestInventoryCountsEqualPreviewCountsOnTheSameFixture(t *testing.T) {
	g, fo := newFullRig(t)
	fo.res = agentops.InventoryResult{
		Containers: list(ctr(1, "uses", "exited", imgid("4"), dockerapi.SDFacts{}, []string{"mounted"}, []string{hid(21)})),
		Images:     list(img("2", nil, 1, 0, 0), img("3", []string{"r:1"}, 1, 0, 1), img("4", []string{"u:1"}, 1, 0, 1)),
		Volumes:    list(vol("free", "local", created, dockerapi.SDFacts{}), vol("mounted", "local", created, dockerapi.SDFacts{}), vol("nfs", "nfs", created, dockerapi.SDFacts{})),
		Networks: list(dockerapi.InvNetwork{ID: hid(21), Name: "used", Created: created}, dockerapi.InvNetwork{ID: hid(22), Name: "free", Created: created},
			dockerapi.InvNetwork{ID: hid(23), Name: "host", Created: created}),
	}
	fo.stopped = list(ctr(1, "uses", "exited", imgid("4"), dockerapi.SDFacts{}, nil, nil))
	inv, err := g.v.Read(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]*int{"containers": inv.Cleanup.Containers, "images": inv.Cleanup.Images, "volumes": inv.Cleanup.Volumes, "networks": inv.Cleanup.Networks} {
		p, err := g.v.Preview(t.Context(), kind)
		if err != nil {
			t.Fatal(err)
		}
		if want == nil || *want != len(p.Items) {
			t.Errorf("%s: the bar says %v, the preview lists %d", kind, want, len(p.Items))
		}
	}
}

func TestPreviewIsSingleFlightPerKindWithATenSecondFloor(t *testing.T) {
	g, fo := newFullRig(t)
	fo.block = make(chan struct{})
	fo.stopped = list(ctr(1, "a", "exited", imgid("a"), dockerapi.SDFacts{}, nil, nil))
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.v.Preview(context.Background(), "containers"); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	// Another kind is not blocked by the first.
	if _, err := g.v.Preview(t.Context(), "build_cache"); err != nil {
		t.Fatal(err)
	}
	close(fo.block)
	wg.Wait()
	if n := fo.stoppedN.Load(); n != 1 {
		t.Fatalf("%d reads for 6 concurrent previews", n)
	}
	g.clk.Add(5 * time.Second)
	g.v.Preview(t.Context(), "containers")
	if fo.stoppedN.Load() != 1 {
		t.Fatal("a preview under 10 s old read again")
	}
	g.clk.Add(6 * time.Second)
	g.v.Preview(t.Context(), "containers")
	if fo.stoppedN.Load() != 2 {
		t.Fatal("a preview over 10 s old did not read again")
	}
}

func TestVolumeSizesNeverZeroForUnknownAndAreKept60Seconds(t *testing.T) {
	g, fo := newFullRig(t)
	fo.sizes = agentops.VolumeSizesResult{Volumes: []dockerapi.VolumeSize{{Name: "a", Size: 10, SizeKnown: true}, {Name: "b"}}}
	out, err := g.v.volumeSizesOut(t.Context())
	if err != nil || len(out.Volumes) != 2 || out.Volumes[1].SizeKnown || out.Volumes[1].Size != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	raw, _ := json.Marshal(out)
	if !strings.Contains(string(raw), `"size_known":false`) {
		t.Fatal("size_known false is not in the answer")
	}
	g.clk.Add(30 * time.Second)
	g.v.volumeSizesOut(t.Context())
	if fo.sizesN.Load() != 1 {
		t.Fatal("a second read within 60 s")
	}
	g.clk.Add(31 * time.Second)
	g.v.volumeSizesOut(t.Context())
	if fo.sizesN.Load() != 2 {
		t.Fatal("no read after 60 s")
	}
}

// The df gate: two volume walks (volume_sizes and housekeeping.disk's usage) never overlap;
// the second waits, bounded by its own context.
func TestTheDFGateSerialisesVolumeWalks(t *testing.T) {
	g, fo := newFullRig(t)
	fo.sizesBlock = make(chan struct{})
	gate := g.v.Gate
	started := make(chan struct{})
	var usageRan atomic.Bool
	go g.v.VolumeSizes(context.Background())
	deadline := time.Now().Add(2 * time.Second)
	for fo.sizesN.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	go func() {
		close(started)
		deploy.Gated(context.Background(), gate, func(context.Context) (int, error) { usageRan.Store(true); return 0, nil })
	}()
	<-started
	time.Sleep(50 * time.Millisecond)
	if usageRan.Load() {
		t.Fatal("a second volume walk ran while the first held the gate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	ran := false
	_, err := deploy.Gated(ctx, gate, func(context.Context) (int, error) { ran = true; return 0, nil })
	if !errors.Is(err, context.DeadlineExceeded) || ran {
		t.Fatalf("the waiter did not give up with its context: %v ran=%v", err, ran)
	}
	close(fo.sizesBlock)
	deadline = time.Now().Add(2 * time.Second)
	for !usageRan.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !usageRan.Load() {
		t.Fatal("the waiter never got the slot")
	}
	if fo.maxInGate.Load() != 1 {
		t.Fatalf("%d walks overlapped", fo.maxInGate.Load())
	}
}

func TestPreviewPolicy(t *testing.T) {
	g, fo := newFullRig(t)
	fo.stopped = list(ctr(1, "a", "exited", imgid("a"), dockerapi.SDFacts{}, nil, nil))
	reg := actions.New(g.al, quiet())
	RegisterReads(reg, g.v)
	raw := json.RawMessage(`{"kind":"containers"}`)
	if _, err := reg.Invoke(t.Context(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "docker.prune_preview", raw, actions.Options{}); err != nil {
		t.Fatalf("admin: %v", err)
	}
	for name, a := range map[string]actions.Actor{
		"read token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "write token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite),
		"mcp": actions.MCPActor("t", actions.RoleAdmin), "webhook": actions.WebhookActor("h", "x"),
	} {
		for _, act := range []string{"docker.prune_preview", "docker.volume_sizes"} {
			in := raw
			if act == "docker.volume_sizes" {
				in = json.RawMessage(`{}`)
			}
			if _, err := reg.Invoke(t.Context(), a, act, in, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s %s: %v", name, act, err)
			}
		}
	}
	if _, err := reg.Invoke(t.Context(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}), "docker.prune_preview", json.RawMessage(`{"kind":"everything"}`), actions.Options{}); err == nil {
		t.Error("a bad kind was accepted")
	}
}
