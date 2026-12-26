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
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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
	if live := stateOf(t, v, himg(5)); live.Deletable || live.Rollback != "" || !strings.Contains(live.WhyNot, "never deleted") {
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
	for name, a := range map[string]actions.Actor{"admin token": adminTok, "write token": writeTok, "read token": readTok, "mcp": actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := g.removeVersions(a, in, "shop/api"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A session without a fresh 2FA code.
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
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
	// all_but_live with the ids a page showed: another set now removes nothing.
	for _, seen := range [][]string{{himg(2), himg(3)}, {himg(1), himg(2), himg(3), himg(4)}} {
		_, err := call(m{"service": "shop/api", "all_but_live": true, "image_ids": seen})
		var ue *actions.UserError
		if !errors.As(err, &ue) || ue.Code != CodeVersionsChanged || g.ops.removeCalls != 0 {
			t.Fatalf("%v, remove calls %d", err, g.ops.removeCalls)
		}
	}
	// A page may have shown more than one request of chosen ids takes.
	many := make([]string, MaxRemoveVersions+1)
	for i := range many {
		many[i] = himg(i + 1)
	}
	if err := (RemoveVersionsIn{Service: "shop/api", AllButLive: true, ImageIDs: many}).Validate(); err != nil {
		t.Fatal(err)
	}
	// all_but_live removes exactly the deletable set: images 2, 3 and 4 (4 is kept by the
	// window, but all_but_live includes kept ones); 1 is shared, 5 is live.
	out, err := call(m{"service": "shop/api", "all_but_live": true, "image_ids": []string{himg(4), himg(2), himg(3)}})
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
		_, _ = g.hk.run(context.Background(), "")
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

// ---- review round 3 ----

const busyJobSQL = `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:9', 'queued', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`

// S1: rollback means what it means on deploys.list; if_deleted is decided per deploy.
func TestVersionsRollbackContractAndIfDeletedPerDeploy(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 10)
	digest := "shop/api@sha256:" + strings.Repeat("d", 64)
	add := func(id, number int, image, repoDigest string) {
		raw, err := Snapshot{ImageRef: "shop/api:v1", Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: "blue_green", DrainS: 10, StopGraceS: 10}.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		var rd any
		if repoDigest != "" {
			rd = repoDigest
		}
		mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (?, 1, ?, 'deploy', ?, 'succeeded', '2026-12-10T12:00:00.000Z', 'user', '1', '2026-12-10T12:00:00.000Z', ?)`,
			id, number, string(raw), rd)
		mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = ?`, image, id)
	}
	add(1, 1, himg(1), digest) // image 1: its only deploy has a digest
	add(2, 2, himg(2), digest) // image 2: two deploys, one without a digest
	add(3, 3, himg(2), "")
	add(4, 4, himg(3), "") // image 3: no digest
	add(5, 5, himg(4), digest)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 5 WHERE id = 1`)
	g.listImages(himg(1), himg(2), himg(3), himg(4))
	v, err := g.versions("shop/api")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{himg(1): RollbackPullAgain, himg(2): RollbackUnavailable, himg(3): RollbackUnavailable, himg(4): RollbackPullAgain}
	for id, w := range want {
		x := stateOf(t, v, id)
		if x.IfDeleted != w {
			t.Errorf("%s: if_deleted %q, want %q", id[:14], x.IfDeleted, w)
		}
		wantRollback := RollbackReady
		if id == himg(4) {
			wantRollback = "" // live: not a rollback target
		}
		if x.Rollback != wantRollback {
			t.Errorf("%s: rollback %q, want %q", id[:14], x.Rollback, wantRollback)
		}
	}
	// The JSON leaves rollback out for the live version and always has if_deleted.
	raw, _ := json.Marshal(stateOf(t, v, himg(4)))
	if strings.Contains(string(raw), `"rollback"`) || !strings.Contains(string(raw), `"if_deleted":"pull_again"`) {
		t.Fatalf("%s", raw)
	}
}

// Security 2: an id that ServerDock never recorded is refused, whatever the service says.
func TestRemoveVersionsRefusesAnImageNotRecordedFromADeploy(t *testing.T) {
	g := versionsFixture(t)
	mustExec(t, g.st, `DELETE FROM managed_images WHERE image_id = ?`, himg(3))
	_, err := g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3)}}, "shop/api")
	if !errors.Is(err, actions.ErrConflict) || g.ops.removeCalls != 0 {
		t.Fatalf("%v, remove calls %d", err, g.ops.removeCalls)
	}
	v, _ := g.versions("shop/api")
	if x := stateOf(t, v, himg(3)); x.Deletable || !strings.Contains(x.WhyNot, "no record") {
		t.Fatalf("%+v", x)
	}
}

// S3: the busy rule runs before EACH removal, in both paths.
func TestAJobAppearingMidwayStopsRemoveVersions(t *testing.T) {
	g := versionsFixture(t)
	g.ops.afterRemove = func(string) { mustExec(t, g.st, busyJobSQL) }
	out, err := g.removeVersions(adminActor(), m{"service": "shop/api", "all_but_live": true}, "shop/api")
	if err != nil {
		t.Fatal(err)
	}
	if g.ops.removeCalls != 1 || !strings.Contains(out.Summary, "a deploy started: 1 removed, the rest is left for the next run") {
		t.Fatalf("remove calls %d: %s", g.ops.removeCalls, out.Summary)
	}
}

func TestAJobAppearingMidwayStopsCleanupRun(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 4; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 4 WHERE id = 1`)
	g.listImages(img(1), img(2), img(3), img(4))
	g.ops.afterRemove = func(string) { mustExec(t, g.st, busyJobSQL) }
	out, err := g.hk.run(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if g.ops.removeCalls != 1 || !strings.Contains(out.Summary, "a deploy started: 1 removed, the rest is left for the next run") {
		t.Fatalf("remove calls %d: %s", g.ops.removeCalls, out.Summary)
	}
}

// S2(a): a live image missing from the list means the list is not to be trusted.
func TestRepairSkippedWhenALiveImageIsMissingFromTheList(t *testing.T) {
	for name, imgs := range map[string][]string{"empty list": {}, "list without the live image": {img(1)}} {
		g := newHKRig(t)
		g.addService(1, "api", 5)
		g.deployFor(1, 1, 1, img(1), true, "succeeded")
		g.deployFor(1, 2, 2, img(2), true, "succeeded")
		mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
		g.listImages(imgs...)
		out, err := g.hk.run(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		if r, m := imageMarkRows(t, g); r != 0 || m != 2 || !strings.Contains(out.Summary, "repair skipped: Docker's image list looks incomplete") {
			t.Fatalf("%s: marked %d, managed %d, %q", name, r, m, out.Summary)
		}
		// The same through remove_versions.
		g.hk.Ops = g.ops
		rv, err := g.removeVersions(adminActor(), m{"service": "shop/api", "all_but_live": true}, "shop/api")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rv.Summary, "repair skipped") {
			t.Fatalf("%s: remove_versions %q", name, rv.Summary)
		}
		if _, listed := map[string]bool{img(1): true}[img(2)]; listed {
			t.Fatal("fixture")
		}
		var n int
		_ = g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, img(2)).Scan(&n)
		if n != 0 {
			t.Fatalf("%s: the live image was marked removed", name)
		}
	}
}

// S2(b)+(d): the repair runs before the removals and sets only the mark.
func TestRepairRunsBeforeRemovalsAndKeepsTheManagedRow(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 1)
	for i := 1; i <= 3; i++ {
		g.deployFor(1, i, i, img(i), true, "succeeded")
	}
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 1`)
	g.listImages(img(2), img(3)) // image 1 is gone; image 2 is kept; nothing to remove
	g.ops.failOn = img(2)
	out, err := g.hk.run(context.Background(), "")
	if err != nil || !strings.Contains(out.Summary, "no longer on this server recorded") {
		t.Fatalf("%+v %v", out, err)
	}
	if r, m := imageMarkRows(t, g); r != 1 || m != 3 {
		t.Fatalf("marked %d, managed rows %d (the repair must not delete them)", r, m)
	}
	// A second run does not claim to have repaired it again.
	out, _ = g.hk.run(context.Background(), "")
	if strings.Contains(out.Summary, "recorded") {
		t.Fatalf("second run: %q", out.Summary)
	}
}

// S2(c): a deploy created after the list was read puts the image back: no mark.
func TestRepairRaceWithADeployCreatedAfterTheList(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 5)
	g.deployFor(1, 1, 1, img(1), true, "succeeded")
	g.deployFor(1, 2, 2, img(2), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	g.listImages(img(2)) // image 1 looks gone
	g.ops.duringList = func() {
		// A redeploy of image 1 is created (and finishes its job) while the list is read.
		g.clk.Add(time.Second)
		mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (3, 1, 3, 'rollback', '{"image_ref":"shop/api:v1"}', 'succeeded', 'user', '1', ?)`, jobs.FormatTime(g.clk.Now()))
		mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = 3`, img(1))
	}
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if r, _ := imageMarkRows(t, g); r != 0 {
		t.Fatalf("the repair marked %d rows although a deploy of the image appeared", r)
	}
}

// S2(c): a job that started between the plan and the repair write stops the repair.
func TestRepairStopsWhenAJobStartsBeforeItsWrite(t *testing.T) {
	g := newHKRig(t)
	g.addService(1, "api", 5)
	g.deployFor(1, 1, 1, img(1), true, "succeeded")
	g.deployFor(1, 2, 2, img(2), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	g.listImages(img(2))
	g.ops.duringList = func() { mustExec(t, g.st, busyJobSQL) }
	out, err := g.hk.run(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := imageMarkRows(t, g); r != 0 || !strings.Contains(out.Summary, "a deploy started") {
		t.Fatalf("marked %d: %q", r, out.Summary)
	}
}

// Item 6: repair failures and a gone version whose mark failed are counted and said.
func TestRemoveVersionsCountsRepairAndGoneWriteFailures(t *testing.T) {
	g := versionsFixture(t)
	mustExec(t, g.st, `CREATE TRIGGER refuse_mark BEFORE UPDATE OF image_removed_at ON deploys BEGIN SELECT RAISE(ABORT, 'no'); END`)
	g.ops.failGone = himg(3)
	out, err := g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3)}}, "shop/api")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Summary, "1 already gone, but not recorded") || out.Versions[0].Outcome != "removed_unrecorded" {
		t.Fatalf("%+v", out)
	}
}

// Item 9: a version that is live for ANOTHER service is never deletable here.
func TestAVersionLiveForAnotherServiceIsNeverDeletable(t *testing.T) {
	g := versionsFixture(t)
	// web's live image is himg(8); make api have a (non-live) deploy of it too.
	g.deployFor(1, 40, 6, himg(8), true, "succeeded")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 5 WHERE id = 1`)
	v, _ := g.versions("shop/api")
	x := stateOf(t, v, himg(8))
	if x.Deletable || !strings.Contains(x.WhyNot, "never deleted") {
		t.Fatalf("%+v", x)
	}
}

// The same folder uploaded to two apps gives one image. It can be a version of one and only
// the newest upload of the other, whose deploy failed: deleting it from the first must not
// take it from the second.
func TestRemoveVersionsKeepsAnotherAppsNewestUpload(t *testing.T) {
	fixture := func(t *testing.T) *hkRig {
		g := versionsFixture(t)
		upload := func(svc int, image string) {
			mustExec(t, g.st, `INSERT INTO builds(service_id, number, status, trigger, ref, source, image_tag, image_id, actor_kind, actor_id, created_at)
				VALUES (?, 1, 'succeeded', 'user', '', 'upload', 'serverdock.invalid/s1:b1', ?, 'user', '1', 'x')`, svc, image)
		}
		upload(2, himg(3)) // web's: an over-limit version of api
		g.deployFor(2, 13, 4, himg(3), false, "failed")
		upload(1, himg(2)) // api's own
		return g
	}
	const why = "Also the newest upload of shop/web"

	g := fixture(t)
	v, err := g.versions("shop/api")
	if err != nil {
		t.Fatal(err)
	}
	if x := stateOf(t, v, himg(3)); x.Deletable || !strings.HasPrefix(x.WhyNot, why) || x.State != VersionKeptElsewhere {
		t.Fatalf("web's upload: %+v", x)
	}
	if x := stateOf(t, v, himg(2)); !x.Deletable {
		t.Fatalf("api's own upload: %+v", x)
	}
	_, err = g.removeVersions(adminActor(), m{"service": "shop/api", "image_ids": []string{himg(3)}}, "shop/api")
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), why) || g.ops.removeCalls != 0 {
		t.Fatalf("single delete: %v (remove calls %d)", err, g.ops.removeCalls)
	}
	if _, err = g.removeVersions(adminActor(), m{"service": "shop/api", "all_but_live": true}, "shop/api"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sortedStrings(g.ops.removed), ","); got != strings.Join(sortedStrings([]string{himg(2), himg(4)}), ",") {
		t.Fatalf("all_but_live removed %v", g.ops.removed)
	}

	// cleanup.run keeps both uploads, as before.
	g = fixture(t)
	if _, err := g.reg.Invoke(context.Background(), adminActor(), "cleanup.run", json.RawMessage(`{}`), actions.Options{Confirm: "images"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range g.ops.removed {
		if id == himg(2) || id == himg(3) {
			t.Fatalf("cleanup removed an app's newest upload: %v", g.ops.removed)
		}
	}
}
