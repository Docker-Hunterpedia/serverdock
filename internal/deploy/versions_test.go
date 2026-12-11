package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0019 step 2: services.versions and services.remove_versions.

// himg is a valid image id for any n up to 15 (img's letters are not all hex).
func himg(n int) string { return "sha256:" + strings.Repeat(string("0123456789abcdef"[n]), 64) }

func (g *hkRig) versions(ref string) (VersionsOut, error) {
	g.t.Helper()
	return callAs[VersionsOut](g.svcRig, readTok, "services.versions", m{"service": ref})
}

func (g *hkRig) removeVersions(a actions.Actor, in m, confirm string) (RemoveVersionsOut, error) {
	g.t.Helper()
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), a, "services.remove_versions", raw, actions.Options{Confirm: confirm})
	var out RemoveVersionsOut
	if res.Out != nil {
		out = res.Out.(RemoveVersionsOut)
	}
	return out, err
}

func stateOf(t *testing.T, v VersionsOut, image string) VersionOut {
	t.Helper()
	for _, x := range v.Versions {
		if x.ImageID == image {
			return x
		}
	}
	t.Fatalf("no version %s in %+v", image[:14], v.Versions)
	return VersionOut{}
}

// A fixture with every state: live, in use (another service's queued rollback), kept,
// kept_elsewhere (kept by another service's window), over_limit, and one image that is
// not on this server.
func versionsFixture(t *testing.T) *hkRig {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	g.addService(2, "web", 2)
	// api: 1 (shared with web), 2, 3 (live), 4 (also queued by web: in use)
	for i := 1; i <= 4; i++ {
		g.deployFor(1, i, i, himg(i), true, "succeeded")
	}
	g.deployFor(1, 5, 5, himg(5), true, "succeeded") // newest: live
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 5 WHERE id = 1`)
	// web keeps 2: images 1 and 9 besides live 8.
	g.deployFor(2, 10, 1, himg(1), true, "succeeded")
	g.deployFor(2, 11, 2, himg(9), true, "succeeded")
	g.deployFor(2, 12, 3, himg(8), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 12 WHERE id = 2`)
	g.listImages(himg(1), himg(2), himg(3), himg(4), himg(5), himg(8), himg(9))
	return g
}

func TestVersionsStatesAndDeletable(t *testing.T) {
	g := versionsFixture(t)
	v, err := g.versions("shop/api")
	if err != nil {
		t.Fatal(err)
	}
	if v.KeepVersions != 1 || v.LiveImageID != himg(5) || !strings.Contains(v.Note, "at most") {
		t.Fatalf("%+v", v)
	}
	want := map[string]string{himg(5): VersionLive, himg(4): VersionKept, himg(3): VersionOverLimit, himg(2): VersionOverLimit, himg(1): VersionKeptElsewhere}
	for id, st := range want {
		if got := stateOf(t, v, id); got.State != st {
			t.Errorf("%s: state %s, want %s", id[:14], got.State, st)
		}
	}
	sh := stateOf(t, v, himg(1))
	if len(sh.SharedWith) != 1 || sh.SharedWith[0] != "shop/web" || sh.Deletable || !strings.Contains(sh.WhyNot, "shop/web") {
		t.Fatalf("shared: %+v", sh)
	}
	if live := stateOf(t, v, himg(5)); live.Deletable || live.Rollback != RollbackReady || !strings.Contains(live.WhyNot, "never deleted") {
		t.Fatalf("live: %+v", live)
	}
	if o := stateOf(t, v, himg(3)); !o.Deletable || o.Size == nil || *o.Size != 1<<20 {
		t.Fatalf("over limit: %+v", o)
	}
	if v.TotalBytes != 5<<20 {
		t.Fatalf("total %d", v.TotalBytes)
	}
	// An image Docker does not list is not shown (but a deploy's live one always is); a
	// listed one with no size reported is absent, never 0 (the fake always lists a size).
	g.listImages(himg(1), himg(2), himg(4), himg(5)) // image 3 is gone from the server
	v, _ = g.versions("shop/api")
	for _, x := range v.Versions {
		if x.ImageID == himg(3) {
			t.Fatal("an image that is not on the server is listed")
		}
	}
	// The live image gone from disk: still listed, state missing, no size.
	g.listImages(himg(1), himg(2), himg(4))
	v, _ = g.versions("shop/api")
	if l := stateOf(t, v, himg(5)); l.State != VersionMissing || l.Size != nil || l.Deletable {
		t.Fatalf("missing live: %+v", l)
	}
	// A read token is allowed; an unknown service is a 404.
	if _, err := callAs[VersionsOut](g.svcRig, readTok, "services.versions", m{"service": "shop/nope"}); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// A truncated list is said, and sizes are not invented.
	g.ops.truncated = true
	v, _ = g.versions("shop/api")
	if !strings.Contains(v.Note, "more than 2,000") {
		t.Fatalf("note %q", v.Note)
	}
}

func TestVersionsInUseAndBusyRule(t *testing.T) {
	g := versionsFixture(t)
	// web's queued rollback to image 2 (api's version): in use for everyone.
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (20, 2, 4, 'rollback', ?, 'queued', 'user', '1', 'x')`,
		`{"image_ref":"shop/api:v1","image_id":"`+himg(2)+`"}`)
	v, _ := g.versions("shop/api")
	if s := stateOf(t, v, himg(2)); s.State != VersionInUse || s.Deletable {
		t.Fatalf("%+v", s)
	}
	// Any service job queued or running makes every non-live version undeletable (R4).
	mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:2', 'queued', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
	v, _ = g.versions("shop/api")
	for _, x := range v.Versions {
		if x.Deletable {
			t.Fatalf("%s is deletable while a job is queued", x.ImageID[:14])
		}
		if x.State != VersionLive && !strings.Contains(x.WhyNot, "queued or running on this server") {
			t.Fatalf("%s: why_not %q", x.ImageID[:14], x.WhyNot)
		}
	}
	// And a remove is refused with 409 before any Docker call.
	_, err := g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3)}}, "shop/api")
	if !errors.Is(err, actions.ErrConflict) || g.ops.removeCalls != 0 {
		t.Fatalf("%v, remove calls %d", err, g.ops.removeCalls)
	}
}

// The motivating case: another service's FIRST deploy is queued with image_id still NULL;
// it could be about to use any image, so nothing is removed.
func TestRemoveVersionsRefusedWhileAnotherServicesFirstDeployIsQueued(t *testing.T) {
	g := versionsFixture(t)
	g.addService(3, "fresh", 10)
	g.deployFor(3, 30, 1, "", false, "queued")
	mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:3', 'queued', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
	_, err := g.removeVersions(adminActor(), m{"service": "shop/api", "all_but_live": true}, "shop/api")
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "queued or running on this server") || g.ops.removeCalls != 0 {
		t.Fatalf("%v, remove calls %d", err, g.ops.removeCalls)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded'`)
	mustExec(t, g.st, `UPDATE deploys SET status = 'cancelled' WHERE id = 30`)
	if _, err := g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3)}}, "shop/api"); err != nil {
		t.Fatalf("with no job: %v", err)
	}
}

func TestRemoveVersionsPolicy(t *testing.T) {
	g := versionsFixture(t)
	in := m{"service": "shop/api", "image_ids": []string{himg(3)}}
	// Every token (admin included), MCP and a webhook are denied.
	for name, a := range map[string]actions.Actor{"admin token": adminTok, "write token": writeTok, "read token": readTok, "mcp": actions.MCPActor("1")} {
		if _, err := g.removeVersions(a, in, "shop/api"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A session without a fresh 2FA code.
	stale := actions.UserActor("1", actions.ScopeAdmin, time.Now().Add(-time.Minute))
	var de *actions.DeniedError
	if _, err := g.removeVersions(stale, in, "shop/api"); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Fatalf("stale: %v", err)
	}
	// The wrong Confirm.
	for _, wrong := range []string{"", "api", "shop/web"} {
		if _, err := g.removeVersions(adminActor(), in, wrong); !errors.As(err, &de) || de.Code != "confirm" {
			t.Fatalf("confirm %q: %v", wrong, err)
		}
	}
	if g.ops.removeCalls != 0 {
		t.Fatal("a refused request reached Docker")
	}
	if _, err := g.removeVersions(adminActor(), in, "shop/api"); err != nil {
		t.Fatal(err)
	}
	// Audit: an intent and an outcome row.
	var intents, outcomes int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'services.remove_versions' AND phase = 'intent' AND target = 'shop/api'`).Scan(&intents)
	_ = g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'services.remove_versions' AND phase = 'outcome' AND result = 'ok'`).Scan(&outcomes)
	if intents != 1 || outcomes != 1 {
		t.Fatalf("audit: %d intent, %d outcome rows", intents, outcomes)
	}
	// It has no System reason: the daily run can never call it.
	if _, err := g.reg.SystemInvoker().Invoke(context.Background(), "services.remove_versions", json.RawMessage(`{"service":"shop/api","all_but_live":true}`), actions.Options{}); err == nil {
		t.Fatal("the system ran services.remove_versions")
	}
}

func TestRemoveVersionsRules(t *testing.T) {
	g := versionsFixture(t)
	call := func(in m) (RemoveVersionsOut, error) { return g.removeVersions(adminActor(), in, "shop/api") }
	// Live, shared and foreign ids are refused and Docker is never asked.
	for name, id := range map[string]string{"live": himg(5), "shared": himg(1), "foreign": himg(8), "unknown": himg(7)} {
		_, err := call(m{"service": "shop/api", "image_ids": []string{id}})
		want := actions.ErrConflict
		if name == "foreign" || name == "unknown" {
			want = actions.ErrNotFound
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if g.ops.removeCalls != 0 {
		t.Fatalf("Docker was asked %d times for refused ids", g.ops.removeCalls)
	}
	// all_but_live removes exactly the deletable set: images 2, 3 and 4 (4 is kept by the
	// window, but all_but_live includes kept ones); 1 is shared, 5 is live.
	out, err := call(m{"service": "shop/api", "all_but_live": true})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sortedStrings(g.ops.removed), ","); got != strings.Join(sortedStrings([]string{himg(2), himg(3), himg(4)}), ",") {
		t.Fatalf("removed %v", g.ops.removed)
	}
	if out.FreedBytes != 3<<20 || !strings.Contains(out.Summary, "3 versions removed (up to 3 MiB)") {
		t.Fatalf("%+v", out)
	}
	// Marked, so Deploys shows them as deleted and the next listing drops them.
	var n int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_removed_at IS NOT NULL AND image_id IN (?, ?, ?)`, himg(2), himg(3), himg(4)).Scan(&n)
	if n != 3 {
		t.Fatalf("%d marked", n)
	}
	// The dry run lists what would be removed and what is kept.
	g2 := versionsFixture(t)
	raw, _ := json.Marshal(m{"service": "shop/api", "all_but_live": true})
	res, err := g2.reg.Invoke(context.Background(), adminActor(), "services.remove_versions", raw, actions.Options{DryRun: true, Confirm: "shop/api"})
	if err != nil {
		t.Fatal(err)
	}
	pl := res.Plan
	var steps string
	for _, s := range pl.Steps {
		steps += s + "\n"
	}
	if !strings.Contains(steps, "remove image") || !strings.Contains(steps, "kept: #1") || g2.ops.removeCalls != 0 {
		t.Fatalf("dry run: %q (remove calls %d)", steps, g2.ops.removeCalls)
	}
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestRemoveVersionsDockerOutcomes(t *testing.T) {
	g := versionsFixture(t)
	g.ops.inUse[himg(3)] = true // a container uses it: Docker refuses
	out, err := g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3), himg(2)}}, "shop/api")
	if err != nil {
		t.Fatal(err)
	}
	if out.Versions[0].Outcome != "refused" || out.Versions[1].Outcome != "removed" || !strings.Contains(out.Summary, "1 kept: Docker refused it") {
		t.Fatalf("%+v", out)
	}
	var n3, n2 int
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, himg(3)).Scan(&n3)
	_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, himg(2)).Scan(&n2)
	if n3 != 0 || n2 != 1 {
		t.Fatalf("refused marked %d, removed marked %d", n3, n2)
	}
	// Another error stops the loop: "N removed before it".
	g = versionsFixture(t)
	g.ops.failOn = himg(3)
	_, err = g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(4), himg(3), himg(2)}}, "shop/api")
	if err == nil || !strings.Contains(err.Error(), "1 removed before it") {
		t.Fatalf("%v", err)
	}
	if len(g.ops.removed) != 1 {
		t.Fatalf("removed %v", g.ops.removed)
	}
}

func TestRemoveVersionsValidate(t *testing.T) {
	bad := []RemoveVersionsIn{
		{Service: "shop/api"},
		{Service: "shop/api", ImageIDs: []string{himg(1)}, AllButLive: true},
		{Service: "shop/api", ImageIDs: []string{"sha256:short"}},
		{Service: "shop/api", ImageIDs: []string{"nginx:latest"}},
		{Service: "nope", AllButLive: true},
	}
	var many []string
	for i := 0; i < 11; i++ {
		many = append(many, himg(i))
	}
	bad = append(bad, RemoveVersionsIn{Service: "shop/api", ImageIDs: many})
	for i, in := range bad {
		if in.Validate() == nil {
			t.Errorf("case %d accepted: %+v", i, in)
		}
	}
	if err := (RemoveVersionsIn{Service: "shop/api", ImageIDs: many[:10]}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (RemoveVersionsIn{Service: "shop/api", ImageIDs: []string{himg(1), himg(1)}}).Validate(); err != nil {
		t.Fatalf("a repeated id: %v", err)
	}
}

// cleanup.run and remove_versions never interleave (-race).
func TestRemoveVersionsAndCleanupSerialize(t *testing.T) {
	g := versionsFixture(t)
	var mu sync.Mutex
	inside, overlap := 0, false
	enter := func() {
		mu.Lock()
		inside++
		if inside > 1 {
			overlap = true
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inside--
		mu.Unlock()
	}
	g.ops.afterRemove = func(string) { enter() }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = g.hk.run(context.Background())
	}()
	go func() {
		defer wg.Done()
		_, _ = g.removeVersions(adminActor(), m{"service": "shop/web", "all_but_live": true}, "shop/web")
	}()
	wg.Wait()
	if overlap {
		t.Fatal("two removals ran at the same time")
	}
}

// One fixture, one keep rule: cleanup.preview, services.versions and keepSet agree (R5).
func TestKeepSetAgreesEverywhere(t *testing.T) {
	g := versionsFixture(t)
	// web's queued rollback to image 2: in use, so api's image 2 is not over the limit.
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (20, 2, 4, 'rollback', ?, 'queued', 'user', '1', 'x')`,
		`{"image_ref":"shop/api:v1","image_id":"`+himg(2)+`"}`)
	preview := previewIDs(t, g)
	overLimit := map[string]bool{}
	for _, svc := range []string{"shop/api", "shop/web"} {
		v, err := g.versions(svc)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range v.Versions {
			if x.State == VersionOverLimit {
				overLimit[x.ImageID] = true
			}
			// Never over_limit while another service keeps it.
			if x.State == VersionKeptElsewhere && preview[x.ImageID] {
				t.Fatalf("%s is kept_elsewhere on %s but in the preview", x.ImageID[:14], svc)
			}
		}
	}
	for id := range preview {
		if !overLimit[id] {
			t.Errorf("%s is in the preview but not over_limit anywhere", id[:14])
		}
	}
	for id := range overLimit {
		if !preview[id] {
			t.Errorf("%s is over_limit but not in the preview", id[:14])
		}
	}
	if len(preview) == 0 {
		t.Fatal("the fixture removes nothing: the check proves nothing")
	}
	// The shared image 1 (api's older version, web's window): kept_elsewhere on api, kept on web, not in the preview.
	va, _ := g.versions("shop/api")
	vw, _ := g.versions("shop/web")
	if stateOf(t, va, himg(1)).State != VersionKeptElsewhere || stateOf(t, vw, himg(1)).State != VersionKept || preview[himg(1)] {
		t.Fatal("the shared image is not kept_elsewhere/kept")
	}
}
