package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Plan 0011 steps 3 and 4 (M8): disk cleanup, the update check, the daily trigger and
// log search.

type fakeHK struct {
	mu       sync.Mutex
	images   []agentops.ImageEntry
	removed  []string
	inUse    map[string]bool
	digest   string
	repoDigs []string
	pruned   bool
}

func (f *fakeHK) ImageList(context.Context) (agentops.ImageListResult, error) {
	return agentops.ImageListResult{Images: f.images}, nil
}
func (f *fakeHK) ImageRemove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inUse[id] {
		return &agent.OpError{Code: agent.CodeConflict, Msg: "in use"}
	}
	f.removed = append(f.removed, id)
	return nil
}
func (f *fakeHK) BuildCache(_ context.Context, prune bool, _ int) (agentops.BuildCacheResult, error) {
	if prune {
		f.pruned = true
		return agentops.BuildCacheResult{Reclaimed: 5 << 20}, nil
	}
	return agentops.BuildCacheResult{Total: 9 << 20, Reclaimable: 5 << 20}, nil
}
func (f *fakeHK) ImageDistribution(context.Context, string, string) (string, error) {
	return f.digest, nil
}
func (f *fakeHK) ImageInspect(context.Context, string, bool) (agentops.ImageInfo, error) {
	return agentops.ImageInfo{RepoDigests: f.repoDigs}, nil
}

func img(n int) string { return "sha256:" + strings.Repeat(string(rune('a'+n)), 64) }

type hkRig struct {
	*svcRig
	ops *fakeHK
	hk  *Housekeeping
}

func newHKRig(t *testing.T) *hkRig {
	t.Helper()
	g := newSvcRig(t)
	f := &fakeHK{inUse: map[string]bool{}}
	h := &Housekeeping{DB: g.st, Ops: f, Now: g.clk.Now}
	RegisterHousekeepingActions(g.reg, h)
	return &hkRig{svcRig: g, ops: f, hk: h}
}

// deployRow adds a deploy of service 1 with an image, committed or not.
func (g *hkRig) deployRow(id, number int, image string, committed bool, status string) {
	ts := "2026-12-10T12:00:00.000Z"
	var c any
	if committed {
		c = ts
	}
	mustExec(g.t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at) VALUES (?, 1, ?, 'deploy', '{"image_ref":"shop/api:v1"}', ?, ?, 'user', '1', ?)`,
		id, number, status, c, ts)
	mustExec(g.t, g.st, `UPDATE deploys SET image_id = ? WHERE id = ?`, image, id) // the trigger records it as ServerDock's
}

func (g *hkRig) seed() {
	ts := "2026-12-10T12:00:00.000Z"
	mustExec(g.t, g.st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', ?)`, ts)
	mustExec(g.t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'api', 'shop/api:v1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, ts, ts)
}

func TestCleanupKeepsLiveRollbackAndForeignImages(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	// Deploys 1..12, all once live; deploy 12 is live. Rollback keeps the newest 10
	// committed (3..12), so the images of deploys 1 and 2 go.
	for i := 1; i <= 12; i++ {
		g.deployRow(i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 12 WHERE id = 1`)
	foreign := "sha256:" + strings.Repeat("9", 64)
	for i := 1; i <= 12; i++ {
		g.ops.images = append(g.ops.images, agentops.ImageEntry{ID: img(i), RepoTags: []string{}, Size: 10 << 20})
	}
	g.ops.images = append(g.ops.images, agentops.ImageEntry{ID: foreign, RepoTags: []string{"postgres:16"}, Size: 100 << 20})
	g.ops.inUse[img(2)] = true // a container still uses it: Docker refuses, cleanup keeps it

	pv, err := callAs[CleanupOut](g.svcRig, adminActor(), "cleanup.preview", m{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Images) != 2 || pv.Kept != 10 || pv.ImagesBytes != 20<<20 || !pv.BuildCacheKnown || pv.BuildCacheBytes != 5<<20 {
		t.Fatalf("preview %+v", pv)
	}
	for _, i := range pv.Images {
		if i.ID == foreign {
			t.Fatal("an image ServerDock did not pull is in the preview")
		}
		if len(i.Refs) != 1 || i.Refs[0] != "shop/api:v1" {
			t.Fatalf("refs %v", i.Refs)
		}
	}
	// cleanup.run is destructive: a user needs the exact confirmation.
	raw, _ := json.Marshal(m{})
	if _, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", raw, actions.Options{}); err == nil {
		t.Fatal("cleanup.run ran without confirmation")
	}
	res, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", raw, actions.Options{Confirm: "images"})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(CleanupOut)
	if len(g.ops.removed) != 1 || g.ops.removed[0] != img(1) || !g.ops.pruned {
		t.Fatalf("removed %v pruned %v", g.ops.removed, g.ops.pruned)
	}
	if !strings.Contains(out.Summary, "1 image removed") || !strings.Contains(out.Summary, "1 kept because a container uses them") {
		t.Fatalf("summary %q", out.Summary)
	}
	var left int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM managed_images WHERE image_id = ?`, img(1)).Scan(&left)
	if left != 0 {
		t.Fatal("a removed image stayed in managed_images")
	}
}

func TestCleanupLeavesImagesAloneDuringAJob(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	g.deployRow(1, 1, img(1), false, "failed")
	g.ops.images = []agentops.ImageEntry{{ID: img(1), RepoTags: []string{}, Size: 1}}
	mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:1', 'queued', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
	res, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{}`), actions.Options{Confirm: "images"})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.ops.removed) != 0 || res.Out.(CleanupOut).Skipped == "" {
		t.Fatalf("removed %v during a job", g.ops.removed)
	}
}

func TestUpdateCheckStates(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	g.deployRow(1, 1, img(1), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	cur := "sha256:" + strings.Repeat("c", 64)
	g.ops.repoDigs = []string{"shop/api@" + cur}
	g.ops.digest = cur
	out, err := callAs[UpdatesOut](g.svcRig, adminActor(), "updates.check", m{})
	if err != nil || len(out.Services) != 1 || out.Services[0].State != UpdateUpToDate {
		t.Fatalf("%+v %v", out, err)
	}
	// Within a minute the stored answer stands; after it, a newer digest is "available".
	g.ops.digest = "sha256:" + strings.Repeat("d", 64)
	g.clk.t = g.clk.t.Add(2 * time.Minute)
	out, err = callAs[UpdatesOut](g.svcRig, adminActor(), "updates.check", m{"service": "shop/api"})
	if err != nil || out.Services[0].State != UpdateAvailable {
		t.Fatalf("%+v %v", out, err)
	}
	// A digest-pinned reference is never "available".
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (2, 1, 2, 'deploy', '{"image_ref":"shop/api@`+cur+`"}', 'succeeded', 'user', '1', 'x')`)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	g.clk.t = g.clk.t.Add(2 * time.Minute)
	out, _ = callAs[UpdatesOut](g.svcRig, adminActor(), "updates.check", m{})
	if out.Services[0].State != UpdatePinned {
		t.Fatalf("%+v", out)
	}
	ls, err := callAs[UpdatesOut](g.svcRig, readTok, "updates.list", m{})
	if err != nil || len(ls.Services) != 1 {
		t.Fatalf("list %+v %v", ls, err)
	}
}

// B7: after a deploy of another image the stored answer is about the replaced version:
// the list hides it and a check asks again at once (the one-minute gap does not apply);
// a version built from git is never asked of a registry.
func TestUpdateCheckFollowsTheLiveVersion(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	g.deployRow(1, 1, img(1), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	cur := "sha256:" + strings.Repeat("c", 64)
	g.ops.repoDigs = []string{"shop/api@" + cur}
	g.ops.digest = cur
	out, err := callAs[UpdatesOut](g.svcRig, adminActor(), "updates.check", m{"service": "shop/api"})
	if err != nil || len(out.Services) != 1 || out.Services[0].State != UpdateUpToDate {
		t.Fatalf("%+v %v", out, err)
	}
	old := out.Services[0].ImageRef
	built := build.ImageTag(1, 3)
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (2, 1, 2, 'deploy', '{"image_ref":"`+built+`"}', 'succeeded', 'user', '1', 'x')`)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	ls, err := callAs[UpdatesOut](g.svcRig, readTok, "updates.list", m{"service": "shop/api"})
	if err != nil || len(ls.Services) != 0 {
		t.Fatalf("the answer about %s is still listed: %+v %v", old, ls, err)
	}
	g.ops.digest = ""                                                                                // a registry call would now answer nothing useful
	out, err = callAs[UpdatesOut](g.svcRig, adminActor(), "updates.check", m{"service": "shop/api"}) // same minute
	if err != nil || len(out.Services) != 1 || out.Services[0].ImageRef != built || out.Services[0].State != UpdateUnknown || !strings.Contains(out.Services[0].Detail, "built from git") {
		t.Fatalf("%+v %v", out, err)
	}
}

type fakeInvoker struct {
	mu    sync.Mutex
	names []string
}

func (f *fakeInvoker) Invoke(_ context.Context, name string, _ json.RawMessage, _ actions.Options) (actions.Result, error) {
	f.mu.Lock()
	f.names = append(f.names, name)
	f.mu.Unlock()
	switch name {
	case "cleanup.run":
		return actions.Result{Out: CleanupOut{Summary: "0 image(s) removed"}}, nil
	}
	return actions.Result{Out: UpdatesOut{}}, nil
}

// The daily run is three tasks of M7b's housekeeping job (Phase 1 integration): the job
// itself is due once a day (one queued row, internal/housekeeping and cmd/serverdock
// tests). Each task honours its own switch and the run's summary is recorded.
func TestDailyTasksHonourTheSettings(t *testing.T) {
	g := newHKRig(t)
	inv := &fakeInvoker{}
	g.hk.Run = inv
	daily := 0
	g.hk.Daily = func(context.Context) { daily++ }
	ctx := context.Background()
	runAll := func() (cleanupErr, updatesErr error) {
		if _, err := g.hk.CertificatesTask(ctx); err != nil {
			t.Fatal(err)
		}
		_, cleanupErr = g.hk.CleanupTask(ctx)
		_, updatesErr = g.hk.UpdatesTask(ctx)
		return
	}
	if ce, ue := runAll(); ce != nil || ue != nil {
		t.Fatalf("cleanup %v, updates %v", ce, ue)
	}
	if daily != 1 || len(inv.names) != 2 || inv.names[0] != "cleanup.run" || inv.names[1] != "updates.check" {
		t.Fatalf("daily %d names %v", daily, inv.names)
	}
	if _, err := callAs[HousekeepingOut](g.svcRig, adminActor(), "housekeeping.set", m{"auto_cleanup": false, "update_check": false}); err != nil {
		t.Fatal(err)
	}
	ce, ue := runAll()
	if !errors.Is(ce, housekeeping.ErrSkipped) || !errors.Is(ue, housekeeping.ErrSkipped) {
		t.Fatalf("with both off: cleanup %v, updates %v", ce, ue)
	}
	if daily != 2 || len(inv.names) != 2 {
		t.Fatalf("with both off: daily %d names %v", daily, inv.names)
	}
	st, _ := callAs[HousekeepingOut](g.svcRig, readTok, "housekeeping.status", m{})
	if st.AutoCleanup || st.UpdateCheck || !strings.Contains(st.LastRun, "Automatic cleanup is off") || !strings.Contains(st.LastRun, "update check is off") || !st.LastRunOK {
		t.Fatalf("status %+v", st)
	}
}

// ---- log search ----

type fakeLiveSrc struct{ text string }

func (f fakeLiveSrc) Logs(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.text)), nil
}
func (f fakeLiveSrc) LogsOnce(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.text)), nil
}

func TestLogSearchRedactsBeforeMatchingAndIsBounded(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	g.deployRow(1, 1, img(1), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	g.r.State().set(Container{ID: strings.Repeat("a", 64), Service: 1, Deploy: 1, State: StateRunning})
	secret := "hunter2-SECRET-VALUE"
	l := &LiveLogs{DB: g.st, Routes: g.r, Src: fakeLiveSrc{text: "GET / 200\nconnecting with password " + secret + "\nERROR db down\n\x1b[31mERROR red\x1b[0m\n"},
		Secrets: func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(secret), nil }}
	RegisterLogActions(g.reg, l)
	out, err := callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "error"})
	if err != nil || len(out.Matches) != 2 || out.Services[0].Searched != 4 {
		t.Fatalf("%+v %v", out, err)
	}
	if strings.Contains(out.Matches[1].Line, "\x1b") {
		t.Fatalf("not cleaned: %q", out.Matches[1].Line)
	}
	out, _ = callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "hunter2", "literal": true})
	if len(out.Matches) != 0 {
		t.Fatalf("a secret was found by search: %+v", out.Matches)
	}
	out, _ = callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "password"})
	if len(out.Matches) != 1 || strings.Contains(out.Matches[0].Line, secret) {
		t.Fatalf("%+v", out.Matches)
	}
	if _, err := callAs[SearchOut](g.svcRig, readTok, "logs.search", m{"query": "x"}); err == nil {
		t.Fatal("a read token searched logs")
	}
	if _, err := callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "(unclosed"}); err == nil {
		t.Fatal("a bad pattern was accepted")
	}
	lv, err := callAs[LiveOut](g.svcRig, adminActor(), "logs.live", m{"service": "shop/api"})
	if err != nil || !lv.Ready {
		t.Fatalf("live %+v %v", lv, err)
	}
	rc, clean, err := l.Open(context.Background(), "shop/api", 10)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(clean(line), secret) {
			t.Fatal("a live line carries the secret")
		}
	}
}

func TestCleanupRunIsListedAsUnattended(t *testing.T) {
	g := newHKRig(t)
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "security.md"))
	if err != nil {
		t.Fatal(err)
	}
	if m := actions.UnlistedUnattendedDestructive(g.reg.List(), string(doc)); len(m) != 0 {
		t.Fatalf("not listed under Unattended destructive actions: %v", m)
	}
}

// The daily run's summary is one readable sentence: no ".;" between parts, a capital
// first letter and one full stop (a real-host run showed "0 bytes reclaimed.; 0 update(s)").
func TestDailySummaryIsOneSentence(t *testing.T) {
	cases := []struct {
		parts []string
		want  string
	}{
		{nil, ""},
		{[]string{"Nothing to remove.", "no image updates available"}, "Nothing to remove; no image updates available."},
		{[]string{"1 image removed (up to 5 MiB); build cache: 0 bytes reclaimed.", "1 image update available"}, "1 image removed (up to 5 MiB); build cache: 0 bytes reclaimed; 1 image update available."},
		{[]string{"automatic cleanup is off", "", "update check is off"}, "Automatic cleanup is off; update check is off."},
	}
	for _, c := range cases {
		if got := joinParts(c.parts); got != c.want {
			t.Errorf("joinParts(%q) = %q, want %q", c.parts, got, c.want)
		}
	}
	if plural(1, "image", "images") != "1 image" || plural(0, "image", "images") != "0 images" || plural(3, "image", "images") != "3 images" {
		t.Error("plural")
	}
}
