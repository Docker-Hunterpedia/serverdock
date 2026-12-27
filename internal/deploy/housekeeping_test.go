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
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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
	// truncated makes ImageList report a cut list; duringList runs inside ImageList
	// (after the caller read managed_images); failOn makes the removal of that image
	// answer a Docker error; afterRemove runs after each successful removal.
	truncated   bool
	duringList  func()
	failOn      string
	afterRemove func(id string)
	failGone    string // ImageRemove answers not found for it
	listCalls   int
	removeCalls int
}

func (f *fakeHK) ImageList(context.Context) (agentops.ImageListResult, error) {
	f.mu.Lock()
	f.listCalls++
	hook := f.duringList
	imgs := append([]agentops.ImageEntry(nil), f.images...)
	trunc := f.truncated
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return agentops.ImageListResult{Images: imgs, Truncated: trunc}, nil
}
func (f *fakeHK) ImageRemove(_ context.Context, id string) error {
	f.mu.Lock()
	f.removeCalls++
	if f.inUse[id] {
		f.mu.Unlock()
		return &agent.OpError{Code: agent.CodeConflict, Msg: "in use"}
	}
	if id == f.failGone {
		f.mu.Unlock()
		return &agent.OpError{Code: agent.CodeNotFound, Msg: "no such image"}
	}
	if id == f.failOn {
		f.mu.Unlock()
		return &agent.OpError{Code: agent.CodeDocker, Msg: "docker broke"}
	}
	f.removed = append(f.removed, id)
	after := f.afterRemove
	f.mu.Unlock()
	if after != nil {
		after(id)
	}
	return nil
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

func newHKRig(t *testing.T, mods ...func(*Housekeeping)) *hkRig {
	t.Helper()
	g := newSvcRig(t)
	f := &fakeHK{inUse: map[string]bool{}}
	// After the fixture deploys (2026-12-10): the repair's "no deploy since the list" guard
	// compares created_at with the clock.
	g.clk.t = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	h := &Housekeeping{DB: g.st, Ops: f, Now: g.clk.Now}
	for _, m := range mods {
		m(h)
	}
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
	// Deploys 1..13, all once live; deploy 13 is live. Cleanup keeps the live image and
	// the newest 10 others (3..12), so the images of deploys 1 and 2 go.
	for i := 1; i <= 13; i++ {
		g.deployRow(i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 13 WHERE id = 1`)
	foreign := "sha256:" + strings.Repeat("9", 64)
	for i := 1; i <= 13; i++ {
		g.ops.images = append(g.ops.images, agentops.ImageEntry{ID: img(i), RepoTags: []string{}, Size: 10 << 20})
	}
	g.ops.images = append(g.ops.images, agentops.ImageEntry{ID: foreign, RepoTags: []string{"postgres:16"}, Size: 100 << 20})
	g.ops.inUse[img(2)] = true // a container still uses it: Docker refuses, cleanup keeps it

	pv, err := callAs[CleanupOut](g.svcRig, adminActor(), "cleanup.preview", m{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Images) != 2 || pv.Kept != 11 || pv.ImagesBytes != 20<<20 {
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
	if len(g.ops.removed) != 1 || g.ops.removed[0] != img(1) {
		t.Fatalf("removed %v", g.ops.removed)
	}
	if strings.Contains(strings.ToLower(out.Summary+pv.Summary), "build cache") {
		t.Fatalf("the cleanup still talks about a build cache: %q / %q", pv.Summary, out.Summary)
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

// With a schedule the next backup is always queued. Until it runs it must not hold up the
// clean-up, or images would never be removed on an installation that has backups.
func TestCleanupIsNotHeldUpByTheNextScheduledBackup(t *testing.T) {
	for _, tc := range []struct {
		kind, state string
		removed     int
	}{
		{jobs.KindBackupScheduled, "queued", 1},
		{jobs.KindVolumeBackupScheduled, "queued", 1},
		{jobs.KindBackupScheduled, "running", 0},
		{jobs.KindVolumeBackupScheduled, "running", 0},
		{jobs.KindBackup, "queued", 0}, // asked for by a person: it runs next
	} {
		t.Run(tc.kind+" "+tc.state, func(t *testing.T) {
			g := newHKRig(t)
			g.seed()
			g.deployRow(1, 1, img(1), false, "failed")
			g.ops.images = []agentops.ImageEntry{{ID: img(1), RepoTags: []string{}, Size: 1}}
			mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
				VALUES (?, 'service:1', ?, 'system', 'system', 'x', 'now', '{}', '2026-12-12T03:00:00.000Z', 60, 'now')`, tc.kind, tc.state)
			res, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{}`), actions.Options{Confirm: "images"})
			if err != nil {
				t.Fatal(err)
			}
			if out := res.Out.(CleanupOut); len(g.ops.removed) != tc.removed || (out.Skipped == "") != (tc.removed == 1) {
				t.Fatalf("removed %v, summary %q; want %d removed", g.ops.removed, out.Summary, tc.removed)
			}
		})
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
	l := &LiveLogs{DB: g.st, Routes: g.r, Src: fakeLiveSrc{text: "CRET-VALUE the end of a line\nGET / 200\nconnecting with password " + secret + "\nERROR db down\n\x1b[31mERROR red\x1b[0m\n"},
		Secrets: func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(secret), nil }}
	RegisterLogActions(g.reg, l)
	out, err := callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "error"})
	if err != nil || len(out.Matches) != 2 || out.Services[0].Searched != 4 {
		t.Fatalf("%+v %v", out, err)
	}
	if strings.Contains(out.Matches[1].Line, "\x1b") {
		t.Fatalf("not cleaned: %q", out.Matches[1].Line)
	}
	if half, _ := callAs[SearchOut](g.svcRig, adminActor(), "logs.search", m{"query": "CRET-VALUE", "literal": true}); len(half.Matches) != 0 || half.Services[0].Note == "" {
		t.Fatalf("the first line was searched: %+v", half)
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
	rc, clean, err := l.Open(context.Background(), "shop/api", "", 10)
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
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "security-unattended.md"))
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

// ---- plan 0019: versions kept per service, the durable removed mark, honest rollback ----

// addService adds service n (project shop) with keep_versions keep.
func (g *hkRig) addService(id int, name string, keep int) {
	ts := "2026-12-10T12:00:00.000Z"
	mustExec(g.t, g.st, `INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (1, 'shop', ?)`, ts)
	mustExec(g.t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, keep_versions, created_at, updated_at)
		VALUES (?, 1, ?, 'shop/api:v1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?, ?)`, id, name, keep, ts, ts)
}

// deployFor adds a deploy of service svc with an image; the managed_images trigger records it.
func (g *hkRig) deployFor(svc, id, number int, image string, committed bool, status string) {
	ts := "2026-12-10T12:00:00.000Z"
	var c any
	if committed {
		c = ts
	}
	mustExec(g.t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at) VALUES (?, ?, ?, 'deploy', '{"image_ref":"shop/api:v1"}', ?, ?, 'user', '1', ?)`,
		id, svc, number, status, c, ts)
	if image != "" {
		mustExec(g.t, g.st, `UPDATE deploys SET image_id = ? WHERE id = ?`, image, id)
	}
}

func (g *hkRig) listImages(ids ...string) {
	g.ops.images = nil
	for _, id := range ids {
		g.ops.images = append(g.ops.images, agentops.ImageEntry{ID: id, RepoTags: []string{}, Size: 1 << 20})
	}
}

func previewIDs(t *testing.T, g *hkRig) map[string]bool {
	t.Helper()
	pv, err := callAs[CleanupOut](g.svcRig, adminActor(), "cleanup.preview", m{})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, i := range pv.Images {
		ids[i.ID] = true
	}
	return ids
}

func TestCleanupKeepsPerServiceVersions(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 2)
	// Six distinct images, each once live; #6 is live. Keep 2: the live one and the
	// newest two others (#5, #4); #3, #2, #1 go.
	for i := 1; i <= 6; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 6 WHERE id = 1`)
	// Redeploys of the live image take no slot: #7 and #8 run image 6 again.
	g.deployFor(1, 7, 7, img(6), true, "succeeded")
	g.deployFor(1, 8, 8, img(6), true, "succeeded")
	g.listImages(img(1), img(2), img(3), img(4), img(5), img(6))
	got := previewIDs(t, g)
	if len(got) != 3 || !got[img(1)] || !got[img(2)] || !got[img(3)] {
		t.Fatalf("preview %v", got)
	}

	// An image of #1 that a redeploy of image 4 brought back counts once: image 4 stays one slot.
	g.deployFor(1, 9, 9, img(4), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 9 WHERE id = 1`)
	// Live is now image 4; the others by newest committed deploy: 6 (#8), 5 (#5), 3, 2, 1.
	got = previewIDs(t, g)
	if len(got) != 3 || !got[img(1)] || !got[img(2)] || !got[img(3)] {
		t.Fatalf("preview after a redeploy %v", got)
	}

	// An image already marked removed takes no slot.
	mustExec(t, g.st, `UPDATE deploys SET image_removed_at = 1 WHERE image_id = ?`, img(6))
	g.listImages(img(1), img(2), img(3), img(4), img(5))
	got = previewIDs(t, g)
	// Live is image 4; image 6 no longer counts, so the newest two others are 5 and 3.
	if len(got) != 2 || !got[img(1)] || !got[img(2)] {
		t.Fatalf("a removed image holds a slot: %v", got)
	}
}

func TestCleanupKeepIsAUnionAcrossServicesAndHoldsInUseImages(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	g.addService(2, "web", 1)
	// Service api: images 1..3, live 3. Keeps 3 and 2.
	for i := 1; i <= 3; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 1`)
	// Service web shares image 1 as its newest older version (keeps it), live is image 4.
	g.deployFor(2, 4, 1, img(1), true, "succeeded")
	g.deployFor(2, 5, 2, img(4), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 5 WHERE id = 2`)
	// A queued rollback of web whose image_id is still NULL names image 5 in its snapshot.
	ts := "2026-12-10T12:00:00.000Z"
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (6, 2, 3, 'rollback', ?, 'queued', 'user', '1', ?)`,
		`{"image_ref":"shop/api:v1","image_id":"`+img(5)+`"}`, ts)
	mustExec(t, g.st, `INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'x', 1)`, img(5))
	g.listImages(img(1), img(2), img(3), img(4), img(5))
	got := previewIDs(t, g)
	// Not removed: 3 (live api), 2 (api window), 1 (web window), 4 (live web), 5 (queued).
	if len(got) != 0 {
		t.Fatalf("preview %v", got)
	}
	ks, err := keepSet(context.Background(), g.st.R)
	if err != nil {
		t.Fatal(err)
	}
	if w := ks[img(1)]; w == nil || w.Live || w.InUse || len(w.Window) != 1 || w.Window[0] != 2 {
		t.Fatalf("image 1 is %+v, want held by service 2's window only", w)
	}
	if w := ks[img(5)]; w == nil || !w.InUse {
		t.Fatalf("a queued rollback's snapshot image is not in use: %+v", w)
	}
}

// One fixture, one keep rule: the images cleanup.preview would remove are exactly the
// images nobody keeps (R5). services.versions joins this check in step 2.
func TestKeepSetAgreesWithThePreview(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "a", 1)
	g.addService(2, "b", 1)
	g.deployFor(1, 1, 1, img(1), true, "succeeded") // shared, a's window
	g.deployFor(1, 2, 2, img(2), true, "succeeded") // live a
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	g.deployFor(2, 3, 1, img(1), true, "succeeded") // shared, outside b's window once b has two newer
	g.deployFor(2, 4, 2, img(3), true, "succeeded")
	g.deployFor(2, 5, 3, img(4), true, "succeeded") // live b
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 5 WHERE id = 2`)
	g.listImages(img(1), img(2), img(3), img(4))
	ks, err := keepSet(context.Background(), g.st.R)
	if err != nil {
		t.Fatal(err)
	}
	got := previewIDs(t, g)
	for _, id := range []string{img(1), img(2), img(3), img(4)} {
		if ks.Kept(id) == got[id] {
			t.Fatalf("%s: kept %v but in the preview %v", id[:14], ks.Kept(id), got[id])
		}
	}
	// image 1 is outside b's window (b keeps img 3) but a keeps it: never removed for b's setting.
	if got[img(1)] || got[img(2)] || got[img(4)] || got[img(3)] {
		t.Fatalf("preview %v", got)
	}
	if w := ks[img(1)]; w == nil || len(w.Window) != 1 || w.Window[0] != 1 {
		t.Fatalf("shared image: %+v", w)
	}
}

func TestCleanupMarksRemovedPerImageAndNeverDropsAFailedMark(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 6; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 6 WHERE id = 1`)
	g.listImages(img(1), img(2), img(3), img(4), img(5), img(6))
	// Keep 1: live 6 and 5; 1..4 go. The third removal (image 3) fails: the first two are marked already.
	g.ops.failOn = img(3)
	_, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{}`), actions.Options{Confirm: "images"})
	if err == nil {
		t.Fatal("a failed removal was reported as success")
	}
	marked := func(id string) bool {
		var n int
		_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, id).Scan(&n)
		return n > 0
	}
	if !marked(img(1)) || !marked(img(2)) || marked(img(3)) || marked(img(4)) || marked(img(5)) {
		t.Fatalf("marks: 1 %v 2 %v 3 %v 4 %v 5 %v", marked(img(1)), marked(img(2)), marked(img(3)), marked(img(4)), marked(img(5)))
	}
	var left int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM managed_images WHERE image_id IN (?, ?)`, img(1), img(2)).Scan(&left)
	if left != 0 {
		t.Fatal("a removed image stayed in managed_images")
	}
}

func TestCleanupGoneIsMarkedAndInUseIsNot(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 4; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 4 WHERE id = 1`)
	g.listImages(img(1), img(2), img(3), img(4))
	g.ops.inUse[img(2)] = true
	if _, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{}`), actions.Options{Confirm: "images"}); err != nil {
		t.Fatal(err)
	}
	var n2, n1 int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, img(2)).Scan(&n2)
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, img(1)).Scan(&n1)
	if n2 != 0 || n1 != 1 {
		t.Fatalf("a refused image was marked (%d) or a removed one was not (%d)", n2, n1)
	}
}

// A request cancelled right after Docker removed the image still records the removal
// (the mark runs on a detached context).
func TestCleanupMarkSurvivesACancelledRequest(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 3; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 1`)
	g.listImages(img(1), img(2), img(3))
	ctx, cancel := context.WithCancel(context.Background())
	g.ops.afterRemove = func(string) { cancel() }
	_, _ = g.hk.run(ctx, "")
	var n int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, img(1)).Scan(&n)
	if n != 1 {
		t.Fatal("a removal whose request was cancelled was not recorded")
	}
}

func TestCleanupFailedMarkWriteIsReportedNotDropped(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 3; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 1`)
	g.listImages(img(1), img(2), img(3))
	// A trigger that refuses the mark makes the write fail after Docker removed the image.
	mustExec(t, g.st, `CREATE TRIGGER refuse_mark BEFORE UPDATE OF image_removed_at ON deploys BEGIN SELECT RAISE(ABORT, 'no'); END`)
	out, err := g.hk.run(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Unrecorded != 1 || out.Images[0].Outcome != "removed_unrecorded" || !strings.Contains(out.Summary, "removed, but not recorded") {
		t.Fatalf("%+v", out)
	}
	// The daily run's summary carries it and the run is not ok.
	g.hk.Run = &runnerFunc{out: out}
	if _, err := g.hk.CleanupTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, _ := callAs[HousekeepingOut](g.svcRig, readTok, "housekeeping.status", m{})
	if st.LastRunOK || !strings.Contains(st.LastRun, "not recorded") {
		t.Fatalf("status %+v", st)
	}
	// Once the write works again, the next cleanup repairs it: Docker no longer lists the image.
	mustExec(t, g.st, `DROP TRIGGER refuse_mark`)
	g.listImages(img(2), img(3))
	out, err = g.hk.run(context.Background(), "")
	if err != nil || !strings.Contains(out.Summary, "no longer on this server recorded") {
		t.Fatalf("%+v %v", out, err)
	}
	var n int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, img(1)).Scan(&n)
	if n != 1 {
		t.Fatal("the repair did not mark the image")
	}
}

type runnerFunc struct{ out CleanupOut }

func (r *runnerFunc) Invoke(context.Context, string, json.RawMessage, actions.Options) (actions.Result, error) {
	return actions.Result{Out: r.out}, nil
}

func imageMarkRows(t *testing.T, g *hkRig) (removed, managed int) {
	t.Helper()
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_removed_at IS NOT NULL`).Scan(&removed)
	_ = g.st.R.QueryRow(`SELECT count(*) FROM managed_images`).Scan(&managed)
	return
}

func TestRepairMarksOnlyInRunNeverInThePreviewAndSkipsATruncatedList(t *testing.T) {
	setup := func() *hkRig {
		g := newHKRig(t)
		g.addService(1, "api", 5)
		g.deployFor(1, 1, 1, img(1), true, "succeeded")
		g.deployFor(1, 2, 2, img(2), true, "succeeded")
		mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
		g.listImages(img(2)) // image 1 is not on this server any more
		return g
	}
	// The preview writes nothing.
	g := setup()
	r0, m0 := imageMarkRows(t, g)
	if _, err := callAs[CleanupOut](g.svcRig, adminActor(), "cleanup.preview", m{}); err != nil {
		t.Fatal(err)
	}
	if r, mm := imageMarkRows(t, g); r != r0 || mm != m0 {
		t.Fatalf("the preview wrote: removed %d->%d managed %d->%d", r0, r, m0, mm)
	}
	// The same fixture, cleanup.run marks it.
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := imageMarkRows(t, g); r != 1 {
		t.Fatalf("run marked %d", r)
	}
	// A truncated list: nothing is marked.
	g = setup()
	g.ops.truncated = true
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := imageMarkRows(t, g); r != 0 {
		t.Fatalf("a truncated list marked %d images", r)
	}
	// Read order: an image recorded while the list is being read is never marked.
	g = setup()
	g.ops.duringList = func() {
		g.deployFor(1, 3, 3, img(3), false, "queued") // the trigger records img(3) in managed_images now
	}
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM managed_images WHERE image_id = ?`, img(3)).Scan(&n)
	if n != 1 {
		t.Fatal("an image recorded during the list was dropped by the repair")
	}
}

// With a job queued the busy rule leaves everything alone, repair included.
func TestRepairWaitsForTheBusyRule(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 5)
	g.deployFor(1, 1, 1, img(1), true, "succeeded")
	g.deployFor(1, 2, 2, img(2), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	g.listImages(img(2))
	mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:1', 'running', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := imageMarkRows(t, g); r != 0 {
		t.Fatal("the repair ran while a job was running")
	}
}

func TestOldCleanupHasNoBuildCachePath(t *testing.T) {
	var _ HousekeepingOps = (*fakeHK)(nil)
	g := newHKRig(t)
	pv, err := callAs[CleanupOut](g.svcRig, adminActor(), "cleanup.preview", m{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pv)
	if strings.Contains(string(b), "build_cache") || strings.Contains(strings.ToLower(CleanupReason), "build cache") {
		t.Fatalf("build cache is still in cleanup: %s", b)
	}
}

// ---- keep_versions: the setting and who may lower it ----

func TestKeepVersionsSettingScopeAndRange(t *testing.T) {
	g := newSvcRig(t)
	g.create("p", "web", nil)
	out := must[ServiceOut](g, "services.get", m{"service": "p/web"})
	if out.KeepVersions != KeepRollbacks {
		t.Fatalf("default %d", out.KeepVersions)
	}
	set := func(a actions.Actor, v int) error {
		_, err := callAs[ServiceChangeOut](g, a, "services.update", m{"service": "p/web", "keep_versions": v})
		return err
	}
	// 10 -> 5 needs a signed-in admin session: no token, an admin token
	// included, may lower; every token may raise.
	for name, a := range map[string]actions.Actor{"write token": writeTok, "admin token": adminTok} {
		if err := set(a, 5); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "lowering versions kept removes rollback images at the next cleanup") {
			t.Fatalf("%s lowering: %v", name, err)
		}
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	if err := set(stale, 5); !errors.Is(err, actions.ErrDenied) || !strings.Contains(err.Error(), "a signed-in session is required") {
		t.Fatalf("a session without a two-factor sign-in lowering: %v", err)
	}
	if err := set(actions.UserActor("1", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Hour)), 5); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a write-scope session lowering: %v", err)
	}
	if err := set(adminActor(), 5); err != nil {
		t.Fatalf("fresh admin session lowering: %v", err)
	}
	if err := set(adminTok, 7); err != nil {
		t.Fatalf("admin token raising: %v", err)
	}
	if err := set(writeTok, 8); err != nil {
		t.Fatalf("write token raising: %v", err)
	}
	if err := set(writeTok, 8); err != nil { // same value: no change, allowed
		t.Fatalf("write token, unchanged: %v", err)
	}
	if err := set(adminActor(), 3); err != nil {
		t.Fatalf("session lowering: %v", err)
	}
	for _, bad := range []int{0, 11, -1} {
		if err := set(adminActor(), bad); !errors.Is(err, actions.ErrInvalidInput) {
			t.Fatalf("keep_versions %d: %v", bad, err)
		}
	}
	got := must[ServiceOut](g, "services.get", m{"service": "p/web"})
	if got.KeepVersions != 3 {
		t.Fatalf("saved %d", got.KeepVersions)
	}
	list := must[ServicesOut](g, "services.list", m{})
	if list.Services[0].KeepVersions != 3 {
		t.Fatalf("list %d", list.Services[0].KeepVersions)
	}
	c := g.create("p", "kept", m{"keep_versions": 2})
	if c.Service.KeepVersions != 2 {
		t.Fatalf("create %d", c.Service.KeepVersions)
	}
	if _, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "p", "name": "bad", "image_ref": "nginx:1.27", "keep_versions": 11}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("create with 11: %v", err)
	}
}

// ---- rollback honesty ----

func TestDeployItemRollbackStates(t *testing.T) {
	g := newHKRig(t)
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	g.addService(1, "api", 10)
	ts := "2026-12-10T12:00:00.000Z"
	digest := "shop/api@sha256:" + strings.Repeat("d", 64)
	add := func(id, number int, ref, imageID, repoDigest string, committed, removed bool) {
		var c, rm, rd any
		if committed {
			c = ts
		}
		if removed {
			rm = 5
		}
		if repoDigest != "" {
			rd = repoDigest
		}
		raw, err := Snapshot{ImageRef: ref, Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: "blue_green", DrainS: 10, StopGraceS: 10}.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (?, 1, ?, 'deploy', ?, 'succeeded', ?, 'user', '1', ?, ?)`,
			id, number, string(raw), c, ts, rd)
		mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = ?`, imageID, id)
		mustExec(t, g.st, `UPDATE deploys SET image_removed_at = ? WHERE id = ?`, rm, id) // after: setting image_id clears the mark (deploys_image_back)`
	}
	built := build.ImageTag(1, 3)
	add(1, 1, "shop/api:v1", img(1), digest, true, false) // ready
	add(2, 2, "shop/api:v1", img(2), digest, true, true)  // removed, registry digest: pull again
	add(3, 3, built, img(3), "", true, true)              // removed, built here: unavailable
	add(4, 4, "shop/api:v1", img(4), "", true, true)      // removed, no digest: unavailable
	add(5, 5, "shop/api:v1", img(5), "", false, false)    // never live: no rollback field
	add(6, 6, "shop/api:v1", img(6), digest, true, false) // live
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 6 WHERE id = 1`)
	out, err := callAs[DeploysListOut](g.svcRig, readTok, "deploys.list", m{"service": "shop/api"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "ready", 2: "pull_again", 3: "unavailable", 4: "unavailable", 5: "", 6: ""}
	for _, d := range out.Deploys {
		if d.Rollback != want[d.Number] {
			t.Errorf("#%d rollback %q, want %q", d.Number, d.Rollback, want[d.Number])
		}
		if d.ImageRemoved != (d.Number == 2 || d.Number == 3 || d.Number == 4) {
			t.Errorf("#%d image_removed %v", d.Number, d.ImageRemoved)
		}
	}
	one, err := callAs[DeploysGetOut](g.svcRig, readTok, "deploys.get", m{"service": "shop/api", "number": 3})
	if err != nil || one.Deploy.Rollback != "unavailable" || !one.Deploy.ImageRemoved {
		t.Fatalf("%+v %v", one.Deploy, err)
	}
}

// A rollback to a version whose image ServerDock removed, with nothing to pull it by,
// is a 409 before any job row exists.
func TestRollbackToAnUnavailableVersionIs409(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	g.services()
	g.liveVia()
	g.liveVia()
	// Version #1 was removed by cleanup and has no digest.
	mustExecIgnore(g, `UPDATE deploys SET image_removed_at = 5, repo_digest = NULL WHERE number = 1`)
	var jobsBefore int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobsBefore)
	_, err := g.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "cannot be rolled back to") {
		t.Fatalf("%v", err)
	}
	var jobsAfter int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM jobs`).Scan(&jobsAfter)
	if jobsAfter != jobsBefore {
		t.Fatal("a job row was created")
	}
}

// Plan 0026 B: a cleanup that works resolves cleanup_failed; an update check that finds
// none resolves update_available.
func TestDailyTasksResolveTheirAlerts(t *testing.T) {
	g := newHKRig(t)
	g.hk.Run = &fakeInvoker{}
	var resolved []string
	g.hk.Resolve = func(key string) { resolved = append(resolved, key) }
	ctx := context.Background()
	if _, err := g.hk.CleanupTask(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := g.hk.UpdatesTask(ctx); err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 2 || resolved[0] != "cleanup_failed" || resolved[1] != "update_available" {
		t.Fatalf("resolved %v", resolved)
	}
}

// A failed cleanup, a failed update check and a skipped cleanup resolve nothing.
func TestDailyTasksThatFailDoNotResolve(t *testing.T) {
	g := newHKRig(t)
	inv := &failInvoker{}
	g.hk.Run = inv
	var resolved []string
	g.hk.Resolve = func(key string) { resolved = append(resolved, key) }
	ctx := context.Background()
	inv.err = errors.New("boom")
	if _, err := g.hk.CleanupTask(ctx); err == nil {
		t.Fatal("cleanup should fail")
	}
	if _, err := g.hk.UpdatesTask(ctx); err == nil {
		t.Fatal("updates should fail")
	}
	inv.err, inv.skipped = nil, true
	if _, err := g.hk.CleanupTask(ctx); err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 0 {
		t.Fatalf("resolved %v", resolved)
	}
}

type failInvoker struct {
	err     error
	skipped bool
}

func (f *failInvoker) Invoke(_ context.Context, name string, _ json.RawMessage, _ actions.Options) (actions.Result, error) {
	if f.err != nil {
		return actions.Result{}, f.err
	}
	if f.skipped && name == "cleanup.run" {
		return actions.Result{Out: CleanupOut{Skipped: "a deploy is running"}}, nil
	}
	return actions.Result{Out: UpdatesOut{}}, nil
}

// An enrolled server has a Docker of its own. Cleanup here must not remove an image only
// because an app there uses it (the owner of this server may have pulled it), and must not
// record that app's images as gone because this server does not list them.
func TestCleanupLeavesTheImagesOfEnrolledServersAlone(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	ts := "2026-12-10T12:00:00.000Z"
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (2, 'edge', 'web1', ?)`, ts)
	mustExec(t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 2, 'web', 'postgres:16', 'running', 60, 3, 'stop_first', 10, 10, ?, ?)`, ts, ts)
	remote := func(id, number int, image string) {
		mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, server_name) VALUES (?, 2, ?, 'deploy', '{"image_ref":"postgres:16"}', 'succeeded', ?, 'user', '1', ?, 'web1')`,
			id, number, ts, ts)
		mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = ?`, image, id)
	}
	// Image 1 runs here and there and is gone from this server; 2 is only there; 3 is only
	// used there, and somebody pulled it here too; 4 is live here.
	g.deployRow(1, 1, img(1), true, "succeeded")
	g.deployRow(2, 2, img(4), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	remote(11, 1, img(1))
	remote(12, 2, img(2))
	remote(13, 3, img(3))
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 12 WHERE id = 2`)
	g.listImages(img(3), img(4))

	// Deleting versions of the app there must not delete this server's image of that id.
	vs, err := callAs[VersionsOut](g.svcRig, adminActor(), "services.versions", m{"service": "edge/web"})
	if err != nil || len(vs.Versions) != 0 || !strings.Contains(vs.Note, "web1") {
		t.Errorf("versions of an app on web1: %+v %v", vs, err)
	}
	for _, in := range []RemoveVersionsIn{{Service: "edge/web", AllButLive: true}, {Service: "edge/web", ImageIDs: []string{img(3)}}} {
		if _, err := g.hk.removeVersions(context.Background(), in); err == nil || !strings.Contains(err.Error(), "web1") {
			t.Errorf("remove_versions of an app on web1: %v", err)
		}
	}

	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if len(g.ops.removed) != 0 {
		t.Errorf("cleanup removed %v, an image it never pulled here", g.ops.removed)
	}
	marks := func() (out string) {
		if err := g.st.R.QueryRow(`SELECT ifnull(group_concat(id), '') FROM (SELECT id FROM deploys WHERE image_removed_at IS NOT NULL ORDER BY id)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := marks(); got != "1" {
		t.Errorf("marked as removed: deploys %q, want only 1 (this server's)", got)
	}
	// The image comes back there: this server's mark stays.
	remote(14, 4, img(1))
	if got := marks(); got != "1" {
		t.Errorf("after a pull on web1: marked %q, want 1", got)
	}
}

// An app on another server has its own copy of an image: it does not hold back a delete here.
func TestVersionsAreNotSharedAcrossServers(t *testing.T) {
	g := newHKRig(t)
	g.seed()
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (2, 'edge', 'web1', 'x')`)
	mustExec(t, g.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 2, 'web', 'shop/api:v1', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	g.deployRow(1, 1, img(1), true, "succeeded")
	g.deployRow(2, 2, img(2), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, server_name) VALUES (3, 2, 1, 'deploy', '{}', 'succeeded', 'x', 'user', '1', 'x', 'web1')`)
	mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = 3`, img(1))
	g.listImages(img(1), img(2))
	out, err := g.hk.removeVersions(context.Background(), RemoveVersionsIn{Service: "shop/api", ImageIDs: []string{img(1)}})
	if err != nil || len(g.ops.removed) != 1 || g.ops.removed[0] != img(1) {
		t.Fatalf("%+v %v, removed %v", out, err, g.ops.removed)
	}
}
