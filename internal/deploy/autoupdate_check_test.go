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
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/registry"
)

// auHK answers ImageDistribution per reference and counts the asks.
type auHK struct {
	*fakeHK
	mu      sync.Mutex
	digests map[string]string
	asked   []string
}

func (a *auHK) ImageDistribution(_ context.Context, ref, _ string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, ref)
	d, ok := a.digests[ref]
	if !ok {
		return "", errors.New("no such tag")
	}
	return d, nil
}

type fakeTags struct {
	mu    sync.Mutex
	tags  []string
	err   error
	calls []string
	last  []string
	nap   time.Duration
}

func (f *fakeTags) ListTags(_ context.Context, ref string, o registry.ListOpts) (registry.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ref)
	f.last = append(f.last, o.Last)
	time.Sleep(f.nap)
	if f.err != nil {
		return registry.Result{}, f.err
	}
	var out []string
	for _, t := range f.tags {
		if o.Past != nil && o.Past(t) {
			continue
		}
		out = append(out, t)
	}
	return registry.Result{Tags: out, Pages: 1}, nil
}

func dg(c string) string { return "sha256:" + strings.Repeat(c, 64) }

type auCheck struct {
	*hkRig
	ops  *auHK
	tags *fakeTags
}

// newAUCheck is a service shop/api running acme/api:<tag>, live deploy 1 with digest "c".
func newAUCheck(t *testing.T, tag, level string, prep ...func(*hkRig)) *auCheck {
	t.Helper()
	g := newHKRig(t)
	g.seed()
	mustExec(t, g.st, `UPDATE services SET image_ref = ? WHERE id = 1`, "acme/api:"+tag)
	for _, p := range prep {
		p(g)
	}
	ts := "2026-12-10T12:00:00.000Z"
	// The live deploy's snapshot is what the service's saved settings make today, so the
	// "saved settings differ from the live deploy" rule has nothing to say.
	sd := &svcDeps{ServiceDeps: ServiceDeps{DB: g.st}}
	row, err := sd.load(context.Background(), g.st.R, "shop/api")
	if err != nil {
		t.Fatal(err)
	}
	fz, err := loadFrozen(context.Background(), g.st.R, row.id)
	if err != nil {
		t.Fatal(err)
	}
	liveSnap, err := sd.snapshotOf(row, "acme/api:"+tag, fz).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (1, 1, 1, 'deploy', ?, 'succeeded', ?, 'user', '1', ?, ?)`,
		string(liveSnap), ts, ts, "acme/api@"+dg("c"))
	mustExec(t, g.st, `UPDATE deploys SET image_id = ? WHERE id = 1`, img(1))
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = 1`)
	mustExec(t, g.st, `INSERT INTO auto_update_policies(service_id, enabled, level, approved_repo, set_by_kind, set_by_id, set_at) VALUES (1, 1, ?, 'docker.io/acme/api', 'user', '1', 1000)`, level)
	a := &auCheck{hkRig: g, ops: &auHK{fakeHK: g.ops, digests: map[string]string{"acme/api:" + tag: dg("c")}}, tags: &fakeTags{}}
	g.hk.Ops, g.hk.Tags = a.ops, a.tags
	return a
}

func (a *auCheck) check() UpdatesOut {
	a.t.Helper()
	a.clk.Add(2 * time.Minute)
	out, err := callAs[UpdatesOut](a.svcRig, adminActor(), "updates.check", m{})
	if err != nil {
		a.t.Fatal(err)
	}
	return out
}

func (a *auCheck) policy() *autoupdate.Policy {
	a.t.Helper()
	p, err := autoupdate.Load(context.Background(), a.st.R, 1)
	if err != nil || p == nil {
		a.t.Fatalf("policy: %v %v", p, err)
	}
	return p
}

func TestCandidatePatchPicksTheHighestPatchOfTheSameMinor(t *testing.T) {
	a := newAUCheck(t, "1.2.3-alpine", "patch")
	a.tags.tags = []string{"1.2.3-alpine", "1.2.4-alpine", "1.2.10-alpine", "1.3.0-alpine", "2.0.0-alpine", "latest"}
	a.ops.digests["acme/api:1.2.10-alpine"] = dg("e")
	out := a.check()
	p := a.policy()
	if p.CandidateRef != "acme/api:1.2.10-alpine" || p.CandidateDigest != dg("e") {
		t.Fatalf("candidate %q %q", p.CandidateRef, p.CandidateDigest)
	}
	if p.CandidateBaseDeploy != 1 || p.CandidateBaseDigest != dg("c") || p.CandidateSeenAt == 0 || p.CandidateCheckedAt == 0 {
		t.Fatalf("base %d %q seen %d checked %d", p.CandidateBaseDeploy, p.CandidateBaseDigest, p.CandidateSeenAt, p.CandidateCheckedAt)
	}
	if len(a.tags.last) != 1 || a.tags.last[0] != "1." {
		t.Fatalf("the listing started at %v, want last=1.", a.tags.last)
	}
	u := out.Services[0]
	if u.Policy == nil || u.Policy.Level != "patch" || u.Candidate == nil || u.Candidate.Ref != "acme/api:1.2.10-alpine" || u.Candidate.DueAt == "" {
		t.Fatalf("updates row: %+v policy %+v candidate %+v", u, u.Policy, u.Candidate)
	}

	// candidate_seen_at is kept when the tag, digest and base are unchanged...
	first := p.CandidateSeenAt
	a.clk.Add(3 * time.Hour)
	a.check()
	if p2 := a.policy(); p2.CandidateSeenAt != first || p2.CandidateCheckedAt <= p.CandidateCheckedAt {
		t.Fatalf("seen %d (was %d) checked %d (was %d)", p2.CandidateSeenAt, first, p2.CandidateCheckedAt, p.CandidateCheckedAt)
	}
	// ...and reset when the digest moves (the tag was re-pointed) or the base changes.
	a.ops.digests["acme/api:1.2.10-alpine"] = dg("f")
	a.clk.Add(time.Hour)
	a.check()
	p3 := a.policy()
	if p3.CandidateDigest != dg("f") || p3.CandidateSeenAt <= first {
		t.Fatalf("a moved tag kept its old seen time: %+v", p3)
	}
	mustExec(t, a.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (2, 1, 2, 'deploy', '{"image_ref":"acme/api:1.2.3-alpine"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/api@"+dg("c"))
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = 2 WHERE id = 1`)
	a.clk.Add(time.Hour)
	a.check()
	p4 := a.policy()
	if p4.CandidateBaseDeploy != 2 || p4.CandidateSeenAt <= p3.CandidateSeenAt {
		t.Fatalf("a changed base kept its old seen time: %+v", p4)
	}
}

func TestCandidateLevelBounds(t *testing.T) {
	a := newAUCheck(t, "1.2.3", "minor")
	a.tags.tags = []string{"1.2.4", "1.3.0", "1.9.9", "2.0.0"}
	a.ops.digests["acme/api:1.9.9"] = dg("e")
	a.ops.digests["acme/api:2.0.0"] = dg("9")
	a.check()
	if p := a.policy(); p.CandidateRef != "acme/api:1.9.9" {
		t.Fatalf("minor picked %q (a major must never be picked)", p.CandidateRef)
	}
	for _, r := range a.ops.asked {
		if strings.HasSuffix(r, ":2.0.0") {
			t.Fatalf("the digest of a major version was asked: %v", a.ops.asked)
		}
	}
}

func TestCandidateTwoPartTagPatchIsRebuildOnly(t *testing.T) {
	a := newAUCheck(t, "17.2", "patch")
	a.tags.tags = []string{"17.3"}
	a.check()
	if len(a.tags.calls) != 0 {
		t.Fatalf("tags were listed for a 2-part tag under patch: %v", a.tags.calls)
	}
	if p := a.policy(); p.HasCandidate() {
		t.Fatalf("a candidate without a rebuild: %q", p.CandidateRef)
	}
	// The tag now points at a new image: a rebuild is a candidate at every level.
	a.ops.digests["acme/api:17.2"] = dg("d")
	a.check()
	if p := a.policy(); p.CandidateRef != "acme/api:17.2" || p.CandidateDigest != dg("d") {
		t.Fatalf("rebuild candidate %q %q", p.CandidateRef, p.CandidateDigest)
	}
	// Minor on 17.2 follows 17.3; the newer tag beats the rebuild.
	mustExec(t, a.st, `UPDATE auto_update_policies SET level = 'minor'`)
	a.ops.digests["acme/api:17.3"] = dg("a")
	a.check()
	if p := a.policy(); p.CandidateRef != "acme/api:17.3" {
		t.Fatalf("a newer tag must win over a rebuild: %q", p.CandidateRef)
	}
}

func TestCandidateOneAndZeroMajor(t *testing.T) {
	a := newAUCheck(t, "17", "minor")
	a.tags.tags = []string{"18", "17.4"}
	a.check()
	if len(a.tags.calls) != 0 || a.policy().HasCandidate() {
		t.Fatalf("a 1-part tag lists tags or has a candidate without a rebuild: %v", a.tags.calls)
	}
	b := newAUCheck(t, "0.4.1", "minor")
	b.tags.tags = []string{"0.4.2", "0.5.0", "0.4.9"}
	b.ops.digests["acme/api:0.4.9"] = dg("e")
	b.check()
	if p := b.policy(); p.CandidateRef != "acme/api:0.4.9" {
		t.Fatalf("0.x minor acts as patch: %q", p.CandidateRef)
	}
}

func TestCandidateSkipDigestAndErrors(t *testing.T) {
	a := newAUCheck(t, "1.2.3", "patch")
	a.tags.tags = []string{"1.2.4"}
	a.ops.digests["acme/api:1.2.4"] = dg("e")
	mustExec(t, a.st, `UPDATE auto_update_policies SET skip_digest = ?`, dg("e"))
	a.check()
	if p := a.policy(); p.HasCandidate() || !strings.Contains(p.CandidateDetail, "skipped") {
		t.Fatalf("a skipped digest was a candidate: %+v", p)
	}
	// A registry error keeps the stored candidate and says why.
	mustExec(t, a.st, `UPDATE auto_update_policies SET skip_digest = NULL`)
	a.check()
	good := a.policy()
	if good.CandidateRef != "acme/api:1.2.4" {
		t.Fatalf("setup: %q", good.CandidateRef)
	}
	a.tags.err = &registry.Error{Msg: "the registry did not answer"}
	a.check()
	p := a.policy()
	if p.CandidateRef != good.CandidateRef || p.CandidateCheckedAt != good.CandidateCheckedAt || !strings.Contains(p.CandidateDetail, "tags could not be listed") {
		t.Fatalf("after a listing error: %+v", p)
	}
	// A floating tag on a policy row says so and has no candidate.
	mustExec(t, a.st, `UPDATE services SET image_ref = 'acme/api:latest' WHERE id = 1`)
	mustExec(t, a.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (9, 1, 9, 'deploy', '{"image_ref":"acme/api:latest"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/api@"+dg("c"))
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = 9 WHERE id = 1`)
	a.tags.err = nil
	a.ops.digests["acme/api:latest"] = dg("c")
	a.check()
	if p := a.policy(); p.HasCandidate() || !strings.Contains(p.CandidateDetail, "version tag") {
		t.Fatalf("floating tag: %+v", p)
	}
}

func TestTagListingBudgetLeavesTheRestForNextTime(t *testing.T) {
	old := tagListingBudget
	tagListingBudget = time.Millisecond
	defer func() { tagListingBudget = old }()
	a := newAUCheck(t, "1.2.3", "patch")
	// A second policy service.
	mustExec(t, a.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 1, 'web', 'acme/web:2.0.1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	mustExec(t, a.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (3, 2, 1, 'deploy', '{"image_ref":"acme/web:2.0.1"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/web@"+dg("c"))
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 2`)
	mustExec(t, a.st, `INSERT INTO auto_update_policies(service_id, enabled, level, approved_repo, set_by_kind, set_by_id, set_at) VALUES (2, 1, 'patch', 'docker.io/acme/web', 'user', '1', 1)`)
	a.ops.digests["acme/web:2.0.1"] = dg("c")
	a.tags.tags = []string{"1.2.4", "2.0.2"}
	a.tags.nap = 5 * time.Millisecond
	a.ops.digests["acme/api:1.2.4"], a.ops.digests["acme/web:2.0.2"] = dg("e"), dg("f")
	a.check()
	if len(a.tags.calls) != 1 {
		t.Fatalf("%d listings in a run whose budget was spent: %v", len(a.tags.calls), a.tags.calls)
	}
	var left int
	for _, id := range []int64{1, 2} {
		p, _ := autoupdate.Load(context.Background(), a.st.R, id)
		if strings.Contains(p.CandidateDetail, "Not checked this time (the daily tag-listing time ran out)") {
			left++
		}
	}
	if left != 1 {
		t.Fatalf("%d services say they were not checked, want 1", left)
	}
	// Next run: the one that was not checked goes first.
	a.tags.calls = nil
	a.check()
	if len(a.tags.calls) != 1 || !strings.HasPrefix(a.tags.calls[0], "acme/") {
		t.Fatalf("second run: %v", a.tags.calls)
	}
}

func TestUpdateCheckOffAsksNoRegistry(t *testing.T) {
	a := newAUCheck(t, "1.2.3", "patch")
	inv := &fakeInvoker{}
	a.hk.Run = inv
	if _, err := callAs[HousekeepingOut](a.svcRig, adminActor(), "housekeeping.set", m{"auto_cleanup": true, "update_check": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.hk.UpdatesTask(context.Background()); !errors.Is(err, housekeeping.ErrSkipped) {
		t.Fatalf("%v", err)
	}
	if len(inv.names) != 0 || len(a.tags.calls) != 0 || len(a.ops.asked) != 0 {
		t.Fatalf("a registry was asked with the check off: %v %v %v", inv.names, a.tags.calls, a.ops.asked)
	}
	// The panel says so, and the policy stays on.
	o := a.get("shop/api").AutoUpdate
	if o == nil || !o.Enabled || !strings.Contains(o.Waiting, "daily update check is off") {
		t.Fatalf("service state: %+v", o)
	}
	st, _ := callAs[HousekeepingOut](a.svcRig, readTok, "housekeeping.status", m{})
	if st.AutoUpdate.Policies != 1 {
		t.Fatalf("status %+v", st.AutoUpdate)
	}
}

func TestUpdateCheckWordingAndNotice(t *testing.T) {
	const want = "daily housekeeping: ask registries whether a service's image tag points at a newer image, and list the tags of services with an auto-update policy (nothing is pulled or deployed)"
	if UpdateCheckReason != want {
		t.Fatalf("UpdateCheckReason is %q", UpdateCheckReason)
	}
	a := newAUCheck(t, "1.2.3", "patch")
	a.tags.tags = []string{"1.2.4"}
	a.ops.digests["acme/api:1.2.4"] = dg("e")
	// A second service without a policy whose tag moved.
	mustExec(t, a.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 1, 'old', 'acme/old:1.0', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	mustExec(t, a.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (3, 2, 1, 'deploy', '{"image_ref":"acme/old:1.0"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/old@"+dg("c"))
	mustExec(t, a.st, `UPDATE services SET active_deploy_id = 3 WHERE id = 2`)
	a.ops.digests["acme/old:1.0"] = dg("d")
	var kind, title, detail string
	a.hk.Notice = func(k, _, ti, de string) { kind, title, detail = k, ti, de }
	a.hk.Run = realRunner{a}
	a.clk.Add(2 * time.Minute)
	if _, err := a.hk.UpdatesTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	if kind != "update_available" || !strings.Contains(detail, "shop/old") || strings.Contains(detail, "shop/api,") || strings.Contains(detail, "never updates") ||
		!strings.Contains(detail, "1 will update automatically in their windows") || !strings.Contains(title, "(2)") {
		t.Fatalf("notice %q %q %q", kind, title, detail)
	}
	if strings.Contains(detail, "published for: shop/api") {
		t.Fatalf("a policy service is listed in the notice: %q", detail)
	}
}

// realRunner invokes the registered updates.check as the system would.
type realRunner struct{ a *auCheck }

func (r realRunner) Invoke(ctx context.Context, name string, _ json.RawMessage, _ actions.Options) (actions.Result, error) {
	out, err := r.a.hk.checkUpdates(ctx, UpdatesIn{})
	return actions.Result{Out: out}, err
}
