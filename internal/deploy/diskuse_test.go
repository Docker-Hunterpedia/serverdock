package deploy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// Plan 0019 step 3: the disk-use breakdown, its walks, the Other rules, the cache and the
// single flight.

// ---- walks ----

type fakeTree struct {
	entries  map[string]walkEntry
	children map[string][]string
	errs     map[string]error // lstat or readdir error by path
	lstats   int
	entered  map[string]bool // directories that were listed
}

func (f *fakeTree) walker(clock func() time.Time) walker {
	return walker{
		lstat: func(p string) (walkEntry, error) {
			f.lstats++
			if err := f.errs["lstat:"+p]; err != nil {
				return walkEntry{}, err
			}
			e, ok := f.entries[p]
			if !ok {
				return walkEntry{}, fs.ErrNotExist
			}
			return e, nil
		},
		readDir: func(p string, limit int) ([]string, error) {
			if f.entered == nil {
				f.entered = map[string]bool{}
			}
			f.entered[p] = true
			if err := f.errs["readdir:"+p]; err != nil {
				return nil, err
			}
			c := f.children[p]
			if len(c) > limit {
				c = c[:limit]
			}
			return c, nil
		},
		now: clock,
	}
}

var (
	dirMode  = fs.ModeDir | 0o755
	fileMode = fs.FileMode(0o644)
)

func sampleTree() *fakeTree {
	return &fakeTree{
		entries: map[string]walkEntry{
			"/d":           {dirMode, 1, 8},
			"/d/a":         {fileMode, 1, 16},
			"/d/backups":   {dirMode, 1, 8},
			"/d/backups/x": {fileMode, 1, 32},
			"/d/mnt":       {dirMode, 2, 8}, // another file system: skipped, never entered
			"/d/mnt/big":   {fileMode, 2, 999},
			"/d/link":      {fs.ModeSymlink | 0o777, 1, 0},
		},
		children: map[string][]string{"/d": {"a", "backups", "mnt", "link"}, "/d/backups": {"x"}, "/d/mnt": {"big"}},
		errs:     map[string]error{},
	}
}

func TestWalkSumsBlocksStaysOnTheRootsFileSystemAndNeverFollowsLinks(t *testing.T) {
	tr := sampleTree()
	w := tr.walker(time.Now)
	res, err := w.walk("/d", 100, time.Now().Add(time.Hour), "backups")
	if err != nil {
		t.Fatal(err)
	}
	// root 8 + a 16 + backups 8 + x 32 + link 0 = 64 blocks of 512 bytes.
	if res.Bytes != 64*512 || res.Sub != 40*512 || res.SkippedDev != 1 || res.Capped {
		t.Fatalf("%+v", res)
	}
	if tr.entered["/d/mnt"] {
		t.Fatal("walked into another file system")
	}
}

func TestWalkCapsAndTimeAreAtLeastNotAnError(t *testing.T) {
	tr := sampleTree()
	w := tr.walker(time.Now)
	res, err := w.walk("/d", 2, time.Now().Add(time.Hour), "")
	if err != nil || !res.Capped || res.TimedOut {
		t.Fatalf("entry cap: %+v %v", res, err)
	}
	// The time cap: a clock that is past the deadline at the check.
	many := &fakeTree{entries: map[string]walkEntry{"/d": {dirMode, 1, 1}}, children: map[string][]string{"/d": {}}, errs: map[string]error{}}
	for i := 0; i < walkCheckEvery+5; i++ {
		n := "f" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		many.children["/d"] = append(many.children["/d"], n)
		many.entries["/d/"+n] = walkEntry{fileMode, 1, 1}
	}
	past := time.Now().Add(-time.Second)
	res, err = many.walker(time.Now).walk("/d", 1000, past, "")
	if err != nil || !res.Capped || !res.TimedOut {
		t.Fatalf("time cap: %+v %v", res, err)
	}
}

func TestWalkUnreadableIsAnErrorNeverZero(t *testing.T) {
	tr := sampleTree()
	tr.errs["readdir:/d/backups"] = fs.ErrPermission
	if _, err := tr.walker(time.Now).walk("/d", 100, time.Now().Add(time.Hour), ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("a subdirectory: %v", err)
	}
	tr = sampleTree()
	tr.errs["lstat:/d"] = fs.ErrPermission
	if _, err := tr.walker(time.Now).walk("/d", 100, time.Now().Add(time.Hour), ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("the root: %v", err)
	}
	if _, err := tr.walker(time.Now).walk("/missing", 100, time.Now().Add(time.Hour), ""); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing root: %v", err)
	}
	// An entry that vanishes during the walk is skipped.
	tr = sampleTree()
	delete(tr.entries, "/d/a")
	if _, err := tr.walker(time.Now).walk("/d", 100, time.Now().Add(time.Hour), ""); err != nil {
		t.Fatalf("a vanished entry: %v", err)
	}
}

// The real file system: allocated blocks, a link not followed, a mode 000 directory is an error.
func TestOSWalkOnARealDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "f"), make([]byte, 20000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := OSDiskProbe{}.Walk(root, 1000, time.Now().Add(time.Minute), "")
	if err != nil || res.Bytes < 20000 || res.Bytes > 200000 || res.Capped {
		t.Fatalf("%+v %v", res, err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(filepath.Join(root, "sub"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "sub"), 0o700) })
		if _, err := (OSDiskProbe{}).Walk(root, 1000, time.Now().Add(time.Minute), ""); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("a mode 000 subdirectory: %v", err)
		}
	}
	if _, err := (OSDiskProbe{}).Walk(filepath.Join(root, "nope"), 10, time.Now().Add(time.Minute), ""); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing root: %v", err)
	}
	if fi, err := (OSDiskProbe{}).Statfs(root); err != nil || fi.Frsize == 0 || fi.Blocks == 0 {
		t.Fatalf("statfs %+v %v", fi, err)
	}
}

// ---- the breakdown ----

type fakeProbe struct {
	mu       sync.Mutex
	fs       map[string]FsInfo
	fsErr    map[string]error
	walks    map[string]WalkResult
	walkErr  map[string]error
	statfsAt []string
	walkAt   []string
}

func (p *fakeProbe) Statfs(path string) (FsInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statfsAt = append(p.statfsAt, path)
	if err := p.fsErr[path]; err != nil {
		return FsInfo{}, err
	}
	fi, ok := p.fs[path]
	if !ok {
		return FsInfo{}, fs.ErrNotExist
	}
	return fi, nil
}

func (p *fakeProbe) Walk(root string, _ int, _ time.Time, _ string) (WalkResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.walkAt = append(p.walkAt, root)
	if err := p.walkErr[root]; err != nil {
		return WalkResult{}, err
	}
	return p.walks[root], nil
}

const (
	tData    = "/var/lib/serverdock"
	tJournal = "/var/log/journal"
	tDocker  = "/var/lib/docker"
)

var mainFs = FsInfo{Frsize: 4096, Blocks: 1000, Bfree: 200, Bavail: 150, Fsid: [2]int32{1, 1}}

func newProbe() *fakeProbe {
	return &fakeProbe{
		fs:      map[string]FsInfo{tData: mainFs, tJournal: mainFs, tDocker: mainFs},
		fsErr:   map[string]error{},
		walks:   map[string]WalkResult{tData: {Bytes: 100 * 4096, Sub: 10 * 4096}, tJournal: {Bytes: 50 * 4096}},
		walkErr: map[string]error{},
	}
}

func dockerUsage() agentops.DiskUsageResult {
	// Docker: layers 300 + container files 20 + cache volume 30 + app volumes 40 + other volumes 10 + build cache 5 blocks.
	return agentops.DiskUsageResult{
		LayersSize:       300 * 4096,
		Images:           []dockerapi.DFImage{{ID: img(1), Size: 100 * 4096, SharedSize: 0, Containers: 1}, {ID: img(2), Size: 90 * 4096}, {ID: img(7), Size: 200 * 4096, SharedSize: 20 * 4096, Containers: 0}},
		OurContainers:    dockerapi.ContainerAgg{Count: 1, SizeRw: 20 * 4096},
		BuildCacheVolume: dockerapi.VolumeAgg{Count: 1, Size: 30 * 4096, Unused: 30 * 4096},
		OurVolumes:       dockerapi.VolumeAgg{Count: 1, Size: 40 * 4096},
		OtherVolumes:     dockerapi.VolumeAgg{Count: 1, Size: 10 * 4096, Unused: 10 * 4096},
		BuildCache:       dockerapi.BuildCacheAgg{Entries: 1, Total: 5 * 4096, Reclaimable: 5 * 4096},
	}
}

type duRig struct {
	*hkRig
	probe *fakeProbe
	du    *DiskUse
	usage agentops.DiskUsageResult
	uErr  error
	calls atomic.Int32
	root  string
	clock *svcClock
	block chan struct{}
}

func newDURig(t *testing.T) *duRig {
	t.Helper()
	r := &duRig{probe: newProbe(), usage: dockerUsage(), root: tDocker}
	r.clock = &svcClock{t: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}
	r.hkRig = newHKRig(t, func(h *Housekeeping) {
		h.Disk = NewDiskUse(DiskUseDeps{DB: h.DB, Data: tData, Journal: tJournal, Probe: r.probe, Now: r.clock.Now,
			DockerRoot: func(context.Context) (string, error) { return r.root, nil },
			Usage: func(ctx context.Context) (agentops.DiskUsageResult, error) {
				r.calls.Add(1)
				if r.block != nil {
					select {
					case <-r.block:
					case <-ctx.Done():
						return agentops.DiskUsageResult{}, ctx.Err()
					}
				}
				return r.usage, r.uErr
			}})
	})
	r.du = r.hk.Disk
	// img(1) is kept (live), img(2) is an app image no service keeps, img(7) is someone else's.
	r.addService(1, "api", 1)
	r.deployFor(1, 1, 1, img(1), true, "succeeded")
	mustExec(t, r.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	mustExec(t, r.st, `INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'x', 1)`, img(2))
	return r
}

func rowOf(t *testing.T, o DiskUseOut, key string) DiskRowOut {
	t.Helper()
	for _, r := range o.Rows {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no row %s", key)
	return DiskRowOut{}
}

func TestDiskUseTheWholeBreakdownAndOther(t *testing.T) {
	r := newDURig(t)
	o, err := r.du.Read(context.Background())
	if err != nil || !o.Complete {
		t.Fatalf("%+v %v", o, err)
	}
	// 1000 blocks of 4096: used 800, free (avail) 150, reserved 50.
	if d := o.Disk; d == nil || d.TotalBytes != 1000*4096 || d.UsedBytes != 800*4096 || d.FreeBytes != 150*4096 || d.ReservedBytes != 50*4096 {
		t.Fatalf("disk %+v", o.Disk)
	}
	if b := rowOf(t, o, RowData); b.Bytes == nil || *b.Bytes != 100*4096 || b.AtLeast {
		t.Fatalf("data %+v", b)
	}
	if b := rowOf(t, o, RowBackups); b.Bytes == nil || *b.Bytes != 10*4096 || b.Of != RowData {
		t.Fatalf("backups %+v", b)
	}
	if c := rowOf(t, o, RowBuildCache); c.Bytes == nil || *c.Bytes != 30*4096 || c.Reclaimable == nil {
		t.Fatalf("cache %+v", c)
	}
	// App images: img(1) kept, img(2) not kept (reclaimable); img(7) is someone else's.
	if k := rowOf(t, o, RowAppKept); k.Bytes == nil || *k.Bytes != 100*4096 || k.Reclaimable != nil {
		t.Fatalf("kept %+v", k)
	}
	if k := rowOf(t, o, RowAppNotKept); k.Bytes == nil || *k.Bytes != 90*4096 || k.Reclaimable == nil || *k.Reclaimable != 90*4096 {
		t.Fatalf("not kept %+v", k)
	}
	if k := rowOf(t, o, RowOtherImages); *k.Bytes != 200*4096 || k.Reclaimable != nil {
		t.Fatalf("other images %+v", k)
	}
	if k := rowOf(t, o, RowOtherUnused); *k.Bytes != 180*4096 || !k.About {
		t.Fatalf("other unused %+v", k)
	}
	// Foreign rows never offer a freeable figure.
	for _, key := range []string{RowOtherImages, RowOtherUnused, RowContainers, RowOtherVolumes, RowOtherVolUnused, RowDockerCache, RowDockerCacheRec, RowJournal, RowData} {
		if rowOf(t, o, key).Reclaimable != nil {
			t.Fatalf("%s offers to free something", key)
		}
	}
	// Other: used 800 - data 100 - docker (300+20+30+40+10+5 = 405) - journal 50 = 245 blocks.
	if o.Other.Bytes == nil || *o.Other.Bytes != 245*4096 || o.Other.AtMost || o.Other.UnknownReason != "" {
		t.Fatalf("other %+v", o.Other)
	}
}

func TestDiskUseOtherRules(t *testing.T) {
	cases := map[string]struct {
		mod       func(*duRig)
		wantBytes int64 // blocks, -1: not worked out
		atMost    bool
		reasonHas string
		noteHas   string
		otherDisk bool
	}{
		"another disk: docker rows are not subtracted": {
			mod: func(r *duRig) {
				r.probe.fs[tDocker] = FsInfo{Frsize: 4096, Blocks: 5000, Bfree: 100, Bavail: 100, Fsid: [2]int32{2, 2}}
			},
			wantBytes: 650, otherDisk: true,
		},
		"btrfs: another fsid with the same counts": {
			mod:       func(r *duRig) { f := mainFs; f.Fsid = [2]int32{9, 9}; r.probe.fs[tDocker] = f },
			wantBytes: -1, reasonHas: "btrfs",
		},
		"unknown docker root":   {mod: func(r *duRig) { r.root = "" }, wantBytes: -1, reasonHas: "could not tell whether Docker's data is on this disk"},
		"relative raw root":     {mod: func(r *duRig) { r.root = "var/lib/docker" }, wantBytes: -1, reasonHas: "could not tell"},
		"unclean raw root":      {mod: func(r *duRig) { r.root = "/var/lib/../lib/docker" }, wantBytes: -1, reasonHas: "could not tell"},
		"root statfs fails":     {mod: func(r *duRig) { r.probe.fsErr[tDocker] = fs.ErrPermission }, wantBytes: -1, reasonHas: "could not tell"},
		"an unknown summand":    {mod: func(r *duRig) { r.usage.OtherVolumes.Unknown = 1 }, wantBytes: -1, reasonHas: "some Docker sizes are unknown"},
		"docker did not answer": {mod: func(r *duRig) { r.uErr = errors.New("down") }, wantBytes: -1, reasonHas: "Docker's figures are unknown"},
		"a small negative remainder is zero": {
			mod: func(r *duRig) { r.usage.LayersSize += 250*4096 + 4096*2 }, wantBytes: 0,
		},
		"a large negative remainder is not worked out": {
			mod: func(r *duRig) { r.usage.LayersSize += 600 * 4096 }, wantBytes: -1, reasonHas: "do not add up",
		},
		"an unreadable journal says it may be inside Other": {
			mod: func(r *duRig) { r.probe.walkErr[tJournal] = fs.ErrPermission }, wantBytes: 295, noteHas: "includes the system journal",
		},
		"a missing journal directory": {
			mod: func(r *duRig) { r.probe.walkErr[tJournal] = fs.ErrNotExist }, wantBytes: 295, noteHas: "includes the system journal",
		},
		"a journal on another disk is not subtracted and not claimed": {
			mod: func(r *duRig) {
				r.probe.fs[tJournal] = FsInfo{Frsize: 4096, Blocks: 9, Bfree: 1, Bavail: 1, Fsid: [2]int32{5, 5}}
			},
			wantBytes: 295,
		},
		"a capped data walk makes Other an upper bound": {
			mod: func(r *duRig) { w := r.probe.walks[tData]; w.Capped = true; r.probe.walks[tData] = w }, wantBytes: 245, atMost: true, noteHas: "not fully counted",
		},
		"a capped data walk whose upper bound is negative": {
			mod: func(r *duRig) {
				w := r.probe.walks[tData]
				w.Capped = true
				w.Bytes = 700 * 4096
				r.probe.walks[tData] = w
			}, wantBytes: -1, reasonHas: "Not worked out",
		},
		"data not readable": {mod: func(r *duRig) { r.probe.walkErr[tData] = fs.ErrPermission }, wantBytes: -1, reasonHas: "data could not be read"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newDURig(t)
			c.mod(r)
			o, err := r.du.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if c.wantBytes < 0 {
				if o.Other.Bytes != nil || !strings.Contains(o.Other.UnknownReason, c.reasonHas) || !strings.HasPrefix(o.Other.UnknownReason, "Not worked out") {
					t.Fatalf("other %+v, want not worked out (%s)", o.Other, c.reasonHas)
				}
				return
			}
			if o.Other.Bytes == nil || *o.Other.Bytes != c.wantBytes*4096 || o.Other.AtMost != c.atMost || !strings.Contains(o.Other.Note, c.noteHas) {
				t.Fatalf("other %+v, want %d blocks atMost %v note %q", o.Other, c.wantBytes, c.atMost, c.noteHas)
			}
			if c.noteHas == "" && strings.Contains(o.Other.Note, "journal") {
				t.Fatalf("a note about the journal that is not in Other: %q", o.Other.Note)
			}
			if got := rowOf(t, o, RowDockerCache).OnOtherDisk; got != c.otherDisk {
				t.Fatalf("on_other_disk %v, want %v", got, c.otherDisk)
			}
			if c.otherDisk && (rowOf(t, o, RowAppKept).OnOtherDisk != true) {
				t.Fatal("app images are not marked as on another disk")
			}
		})
	}
}

// Nothing is ever 0 for what could not be read.
func TestDiskUseUnreadableRowsAreAbsentNotZero(t *testing.T) {
	r := newDURig(t)
	r.probe.walkErr[tJournal] = fs.ErrPermission
	r.probe.walkErr[tData] = fs.ErrPermission
	r.uErr = errors.New("down")
	o, _ := r.du.Read(context.Background())
	for _, key := range []string{RowJournal, RowData, RowBackups, RowBuildCache, RowAppKept, RowOtherImages, RowOtherVolumes, RowDockerCache, RowContainers} {
		row := rowOf(t, o, key)
		if row.Bytes != nil || row.UnknownReason == "" {
			t.Fatalf("%s: %+v", key, row)
		}
	}
	if rowOf(t, o, RowJournal).UnknownReason != "not readable by ServerDock" {
		t.Fatalf("journal %+v", rowOf(t, o, RowJournal))
	}
}

// statfs gets the raw root exactly as Docker sent it, and a relative or unclean one is unknown.
func TestDiskUseStatfsGetsTheRawRoot(t *testing.T) {
	r := newDURig(t)
	r.root = "/var/lib/docker"
	if _, err := r.du.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range r.probe.statfsAt {
		if p == "/var/lib/docker" {
			found = true
		}
		if strings.ContainsAny(p, "\x00\x07") {
			t.Fatalf("a dirty path reached statfs: %q", p)
		}
	}
	if !found {
		t.Fatalf("statfs saw %v", r.probe.statfsAt)
	}
	r = newDURig(t)
	r.root = "/var/lib/docker\x07evil"
	o, _ := r.du.Read(context.Background())
	// An absolute, clean path that does not exist as a statfs target: unknown, never shown.
	if o.Other.Bytes != nil {
		t.Fatalf("%+v", o.Other)
	}
	for _, p := range r.probe.statfsAt {
		if strings.Contains(p, "evil") && o.Other.UnknownReason == "" {
			t.Fatal("an unknown root must say so")
		}
	}
}

func TestDiskUseInAContainerIsNotWorkedOut(t *testing.T) {
	r := newDURig(t)
	r.du.InContainer = true
	o, _ := r.du.Read(context.Background())
	if o.Other.Bytes != nil || !strings.Contains(o.Other.UnknownReason, "Not worked out") {
		t.Fatalf("%+v", o.Other)
	}
	if rowOf(t, o, RowJournal).UnknownReason == "" {
		t.Fatal("the journal reads as known inside a container")
	}
	for _, p := range r.probe.walkAt {
		if p == tJournal {
			t.Fatal("the journal was walked inside a container")
		}
	}
}

// ---- the cache and the single flight ----

func TestDiskUseIsKeptSixtySecondsAndCountsCalls(t *testing.T) {
	r := newDURig(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := r.du.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if r.calls.Load() != 1 {
		t.Fatalf("%d df calls within the TTL", r.calls.Load())
	}
	walks := len(r.probe.walkAt)
	r.clock.Add(59 * time.Second)
	r.du.Read(ctx)
	if r.calls.Load() != 1 {
		t.Fatal("read again at 59 s")
	}
	r.clock.Add(2 * time.Second)
	r.du.Read(ctx)
	if r.calls.Load() != 2 || len(r.probe.walkAt) != walks*2 {
		t.Fatalf("%d df calls, %d walks after 61 s", r.calls.Load(), len(r.probe.walkAt))
	}
}

func TestDiskUseInvalidateAndIncompleteResultsAreNotKept(t *testing.T) {
	r := newDURig(t)
	ctx := context.Background()
	r.du.Read(ctx)
	r.du.Invalidate()
	r.du.Read(ctx)
	if r.calls.Load() != 2 {
		t.Fatalf("after Invalidate: %d calls", r.calls.Load())
	}
	// A df that hit its deadline: returned, not kept.
	r.uErr = context.DeadlineExceeded
	r.du.Invalidate()
	o, err := r.du.Read(ctx)
	if err != nil || o.Complete || rowOf(t, o, RowBuildCache).Bytes != nil {
		t.Fatalf("%+v %v", o, err)
	}
	// An incomplete answer is kept for 15 s only (a source that keeps failing cannot be
	// made to recompute on every call), never the full 60 s.
	r.du.Read(ctx)
	if r.calls.Load() != 3 {
		t.Fatalf("an incomplete answer was not kept briefly: %d calls", r.calls.Load())
	}
	if _, ok := r.du.CachedRow(RowBuildCache); ok {
		t.Fatal("a row of an incomplete answer is offered as a cached figure")
	}
	r.clock.Add(16 * time.Second)
	r.du.Read(ctx)
	if r.calls.Load() != 4 {
		t.Fatalf("an incomplete answer outlived 15 s: %d calls", r.calls.Load())
	}
	// A walk that ran out of time: incomplete, so also only briefly.
	r.uErr = nil
	w := r.probe.walks[tData]
	w.Capped, w.TimedOut = true, true
	r.probe.walks[tData] = w
	r.du.Invalidate()
	before := r.calls.Load()
	o, _ = r.du.Read(ctx)
	if o.Complete {
		t.Fatal("a timed-out walk is complete")
	}
	r.clock.Add(16 * time.Second)
	r.du.Read(ctx)
	if r.calls.Load() != before+2 {
		t.Fatal("a result with a timed-out walk was kept past 15 s")
	}
	// But a definitive "not readable" is kept.
	w.Capped, w.TimedOut = false, false
	r.probe.walks[tData] = w
	r.probe.walkErr[tJournal] = fs.ErrPermission
	r.du.Invalidate()
	before = r.calls.Load()
	r.du.Read(ctx)
	r.du.Read(ctx)
	if r.calls.Load() != before+1 {
		t.Fatal("a definitive 'not readable' was not cached")
	}
}

func TestDiskUseSingleFlightSurvivesTheFirstCallerLeaving(t *testing.T) {
	r := newDURig(t)
	r.block = make(chan struct{})
	ctx1, cancel1 := context.WithCancel(context.Background())
	errs := make(chan error, 2)
	outs := make(chan DiskUseOut, 2)
	go func() { o, err := r.du.Read(ctx1); outs <- o; errs <- err }()
	for r.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	var second DiskUseOut
	var secondErr error
	go func() { defer wg.Done(); second, secondErr = r.du.Read(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	cancel1() // the first caller leaves: the computation must go on for the second
	if err := <-errs; err == nil {
		t.Fatal("the cancelled caller got an answer")
	}
	close(r.block)
	wg.Wait()
	if secondErr != nil || !second.Complete || second.Disk == nil {
		t.Fatalf("%+v %v", second, secondErr)
	}
	if r.calls.Load() != 1 {
		t.Fatalf("%d df calls for two concurrent callers", r.calls.Load())
	}
}

func TestDiskUseGoroutinesReturnToBaseline(t *testing.T) {
	r := newDURig(t)
	time.Sleep(50 * time.Millisecond)
	base := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		r.du.Invalidate()
		if _, err := r.du.Read(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Fatalf("%d goroutines, baseline %d: one is left at idle", n, base)
	}
}

// ---- the actions ----

func TestHousekeepingDiskActionScopeAndInvalidation(t *testing.T) {
	r := newDURig(t)
	if _, err := callAs[DiskUseOut](r.svcRig, readTok, "housekeeping.disk", m{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a read token: %v", err)
	}
	if _, err := callAs[DiskUseOut](r.svcRig, actions.MCPActor("1", actions.RoleAdmin), "housekeeping.disk", m{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("mcp: %v", err)
	}
	if o, err := callAs[DiskUseOut](r.svcRig, writeTok, "housekeeping.disk", m{}); err != nil || o.Disk == nil {
		t.Fatalf("a write token: %v", err)
	}
	// cleanup.run, services.remove_versions and builds.clear_cache each drop the cache,
	// whatever their outcome: the next call reads again.
	n := r.calls.Load()
	callAs[DiskUseOut](r.svcRig, writeTok, "housekeeping.disk", m{})
	if r.calls.Load() != n {
		t.Fatal("not cached")
	}
	raw := []byte(`{}`)
	r.ops.images = []agentops.ImageEntry{{ID: img(2), Size: 1}}
	if _, err := r.reg.Invoke(context.Background(), adminActor(), "cleanup.run", raw, actions.Options{Confirm: "images"}); err != nil {
		t.Fatal(err)
	}
	callAs[DiskUseOut](r.svcRig, writeTok, "housekeeping.disk", m{})
	if r.calls.Load() != n+1 {
		t.Fatalf("cleanup.run did not drop the cache (%d calls)", r.calls.Load())
	}
	// remove_versions, even when it is refused.
	r.removeVersions(adminActor(), m{"service": "shop/api", "all_but_live": true}, "shop/api")
	callAs[DiskUseOut](r.svcRig, writeTok, "housekeeping.disk", m{})
	if r.calls.Load() != n+2 {
		t.Fatalf("services.remove_versions did not drop the cache (%d calls)", r.calls.Load())
	}
}

// ---- builds.clear_cache ----

func TestBuildsClearCacheScopeOutcomesAndTheDiskCache(t *testing.T) {
	g := newBuildRig(t)
	du := NewDiskUse(DiskUseDeps{DB: g.st, Data: tData, Journal: tJournal, Probe: newProbe(), Now: g.clk.Now,
		DockerRoot: func(context.Context) (string, error) { return tDocker, nil },
		Usage:      func(context.Context) (agentops.DiskUsageResult, error) { return dockerUsage(), nil }})
	g.e.Disk = du
	// A write token and a read token are denied.
	for _, a := range []actions.Actor{writeTok, readTok, actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := callAs[ClearCacheOut](g.svcRig, a, "builds.clear_cache", m{}); !errors.Is(err, actions.ErrDenied) {
			t.Fatalf("%v: %v", a, err)
		}
	}
	// A running build, a conflict, a Docker failure.
	g.fb.clearErr = build.ErrBuildActive
	if _, err := callAs[ClearCacheOut](g.svcRig, adminTok, "builds.clear_cache", m{}); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("a running build: %v", err)
	}
	g.fb.clearErr = &build.CacheError{Conflict: true, Msg: "Docker kept the build cache volume: a container still uses it. Nothing was removed."}
	if _, err := callAs[ClearCacheOut](g.svcRig, adminTok, "builds.clear_cache", m{}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "Nothing was removed") {
		t.Fatalf("a volume in use: %v", err)
	}
	g.fb.clearErr = &build.CacheError{Msg: "the BuildKit container could not be stopped or removed, so the cache was not touched: boom"}
	if _, err := callAs[ClearCacheOut](g.svcRig, adminTok, "builds.clear_cache", m{}); !errors.Is(err, actions.ErrUnavailable) {
		t.Fatalf("a Docker failure: %v", err)
	}
	// Success: an admin token may run it (a cache, not data: no step-up), the answer says
	// how big the cache was from the cached disk answer, and the cache is dropped.
	g.fb.clearErr, g.fb.cleared = nil, true
	if _, err := du.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	out, err := callAs[ClearCacheOut](g.svcRig, adminTok, "builds.clear_cache", m{})
	if err != nil || !out.Removed || out.WasBytes == nil || *out.WasBytes != 30*4096 || !strings.Contains(out.Summary, "emptied") {
		t.Fatalf("%+v %v", out, err)
	}
	if _, ok := du.CachedRow(RowBuildCache); ok {
		t.Fatal("the disk-use cache survived builds.clear_cache")
	}
	// Nothing to empty is an honest answer, not "emptied".
	g.fb.cleared = false
	out, _ = callAs[ClearCacheOut](g.svcRig, adminTok, "builds.clear_cache", m{})
	if out.Removed || !strings.Contains(out.Summary, "no build cache") {
		t.Fatalf("%+v", out)
	}
	// Audited.
	var n int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'builds.clear_cache' AND phase = 'outcome'`).Scan(&n)
	if n == 0 {
		t.Fatal("no audit row")
	}
}

// An Invalidate while a flight runs: the next caller starts a fresh flight, and the stale
// one is neither cached nor allowed to clear the new one.
func TestDiskUseInvalidateDuringAFlightStartsAFreshOne(t *testing.T) {
	r := newDURig(t)
	r.block = make(chan struct{})
	first := make(chan DiskUseOut, 1)
	go func() { o, _ := r.du.Read(context.Background()); first <- o }()
	for r.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	r.du.Invalidate()
	second := make(chan DiskUseOut, 1)
	go func() { o, _ := r.du.Read(context.Background()); second <- o }()
	for r.calls.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	close(r.block)
	<-first
	<-second
	// Neither the stale flight nor (since both ended after the Invalidate) a stale write
	// left a current flight behind.
	r.du.mu.Lock()
	cur := r.du.cur
	r.du.mu.Unlock()
	if cur != nil {
		t.Fatal("a flight is left registered")
	}
	n := r.calls.Load()
	r.du.Read(context.Background())
	if r.calls.Load() != n {
		t.Fatal("the fresh flight's answer was not kept")
	}
}

// A panic in a computation gives an incomplete answer, releases every waiter and clears
// the flight; a flight stuck past its deadline is given up on.
func TestDiskUsePanicAndHungFlight(t *testing.T) {
	r := newDURig(t)
	r.du.Usage = func(context.Context) (agentops.DiskUsageResult, error) { panic("boom") }
	o, err := r.du.Read(context.Background())
	if err != nil || o.Complete {
		t.Fatalf("%+v %v", o, err)
	}
	r.du.mu.Lock()
	cur := r.du.cur
	r.du.mu.Unlock()
	if cur != nil {
		t.Fatal("the flight survived a panic")
	}
	// A hung flight: it never ends; once older than the bound plus the grace, a new one starts.
	r = newDURig(t)
	hang := make(chan struct{})
	defer close(hang)
	var started atomic.Int32
	r.du.Usage = func(ctx context.Context) (agentops.DiskUsageResult, error) {
		if started.Add(1) == 1 {
			<-hang // ignores its context, as a walk on a hung mount does
		}
		return dockerUsage(), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := r.du.Read(ctx); err == nil {
		t.Fatal("a hung read returned")
	}
	r.clock.Add(diskComputeBound + diskHungGrace + time.Second)
	o, err = r.du.Read(context.Background())
	if err != nil || !o.Complete || started.Load() != 2 {
		t.Fatalf("%+v %v starts %d", o, err, started.Load())
	}
}
