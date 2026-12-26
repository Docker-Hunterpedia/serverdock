package deploy

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// fakeSites is the agent's DATA/sites: the folders there are, and hooks.
type fakeSites struct {
	smu     sync.Mutex
	folders map[[2]int64]bool
	puts    []agentops.SitePutArgs
	// putFn, if set, runs before a put; an error is the op's answer and no folder is made.
	putFn     func(ctx context.Context, a agentops.SitePutArgs) (agentops.SitePutResult, error)
	noIndex   bool
	links     int64
	rmErr     error
	listErr   error
	listFails int // the first lists that fail
	truncated bool
}

func (f *fakeOps) SitePut(ctx context.Context, a agentops.SitePutArgs) (agentops.SitePutResult, error) {
	f.rec(ctx, "site_put", strconv.FormatInt(a.Deploy, 10))
	if err := dead(ctx); err != nil {
		return agentops.SitePutResult{}, err
	}
	f.smu.Lock()
	fn := f.putFn
	f.smu.Unlock()
	if fn != nil {
		if res, err := fn(ctx, a); err != nil {
			return res, err
		}
	}
	f.smu.Lock()
	defer f.smu.Unlock()
	f.puts = append(f.puts, a)
	if f.folders == nil {
		f.folders = map[[2]int64]bool{}
	}
	key := [2]int64{a.Service, a.Deploy}
	res := agentops.SitePutResult{Files: 2, Bytes: 10, Links: f.links, Index: !f.noIndex, Existed: f.folders[key]}
	f.folders[key] = true
	return res, nil
}

func (f *fakeOps) SiteRemove(ctx context.Context, service, deploy int64) error {
	f.rec(ctx, "site_remove", strconv.FormatInt(service, 10)+"/"+strconv.FormatInt(deploy, 10))
	if err := dead(ctx); err != nil {
		return err
	}
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.rmErr != nil {
		return f.rmErr
	}
	for k := range f.folders {
		if k[0] == service && (deploy == 0 || k[1] == deploy) {
			delete(f.folders, k)
		}
	}
	return nil
}

func (f *fakeOps) SiteList(ctx context.Context) (agentops.SiteListResult, error) {
	f.rec(ctx, "site_list", "")
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.listFails > 0 {
		f.listFails--
		return agentops.SiteListResult{}, opErr(agent.CodeDocker, "no")
	}
	if f.fakeSites.listErr != nil {
		return agentops.SiteListResult{}, f.fakeSites.listErr
	}
	by := map[int64][]int64{}
	for k := range f.folders {
		by[k[0]] = append(by[k[0]], k[1])
	}
	out := agentops.SiteListResult{Truncated: f.truncated}
	for s, d := range by {
		slices.Sort(d)
		out.Sites = append(out.Sites, agentops.SiteFolders{Service: s, Deploys: d})
	}
	return out, nil
}

// has are the deploys of a service that have a folder.
func (f *fakeOps) has(service int64) []int64 {
	f.smu.Lock()
	defer f.smu.Unlock()
	var out []int64
	for k := range f.folders {
		if k[0] == service {
			out = append(out, k[1])
		}
	}
	slices.Sort(out)
	return out
}

func (f *fakeOps) folder(service, deploy int64, there bool) {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.folders == nil {
		f.folders = map[[2]int64]bool{}
	}
	if there {
		f.folders[[2]int64{service, deploy}] = true
	} else {
		delete(f.folders, [2]int64{service, deploy})
	}
}

// ---- the rig ----

// site is a static site with a public port, made as services.set_static's state says.
func (g *rrig) site(name string) int64 {
	g.t.Helper()
	id := addService(g.t, g.st, name)
	mustExec(g.t, g.st, `UPDATE services SET static_json = '{"dir":"/public","spa":true}', health_kind = 'running', public_port = ? WHERE id = ?`, 20000+id, id)
	g.svcs[name] = id
	return id
}

func staticSnap(s *Snapshot) {
	s.ContainerPort, s.Health = 0, SnapHealth{Kind: "running", TimeoutS: 5, Passes: 1}
	s.Static = &StaticSpec{Dir: "/public", SPA: true}
}

// publishOK queues a deploy of the site and waits for it to succeed.
func (g *rrig) publishOK(svc int64, mods ...snapMod) int64 {
	g.t.Helper()
	d, job := g.deploy(svc, append([]snapMod{staticSnap}, mods...)...)
	if s := g.wait(job); s != jobs.StateSucceeded {
		g.t.Fatalf("job %s: %+v", s, g.row(d))
	}
	return d
}

// routeOf is the service's public port route of the last list the proxy took.
func (g *rrig) routeOf(svc int64) agentops.Route {
	g.t.Helper()
	for _, r := range g.px.last() {
		if r.Port == int(20000+svc) {
			return r
		}
	}
	g.t.Fatalf("no route of service %d in %+v", svc, g.px.last())
	return agentops.Route{}
}

func (g *rrig) active(svc int64) int64 {
	g.t.Helper()
	var d int64
	if err := g.st.R.QueryRow(`SELECT COALESCE(active_deploy_id, 0) FROM services WHERE id = ?`, svc).Scan(&d); err != nil {
		g.t.Fatal(err)
	}
	return d
}

func (g *rrig) attention(svc int64) string {
	g.t.Helper()
	var a string
	if err := g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, svc).Scan(&a); err != nil {
		g.t.Fatal(err)
	}
	return a
}

func (g *rrig) serves(svc, deploy int64) {
	g.t.Helper()
	r := g.routeOf(svc)
	if r.Site == nil || *r.Site != (proxyspec.SiteRef{Service: svc, Deploy: deploy, SPA: true}) || r.Upstream != "" || r.Page != "" {
		g.t.Fatalf("the route does not serve deploy %d: %+v (site %+v)", deploy, r, r.Site)
	}
}

// ---- the tests ----

func TestStaticDeployPublishesWithoutAContainer(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	d := g.publishOK(svc)
	g.serves(svc, d)
	if !g.noContainers() || g.ops.count("create") != 0 || g.ops.count("network_inspect") != 0 {
		t.Fatalf("a static site made containers or networks: %v", g.ops.names())
	}
	if len(g.ops.puts) != 1 || g.ops.puts[0] != (agentops.SitePutArgs{Service: svc, Deploy: d, ImageID: testImageID, Dir: "/public"}) {
		t.Fatalf("put %+v", g.ops.puts)
	}
	st := g.stages(d)
	for _, s := range []string{StagePull, StageCheck, StageExtract, StageHealth, StageSwitch, StageCommit} {
		if st[s] != StageOK {
			t.Errorf("stage %s is %q", s, st[s])
		}
	}
	if len(st) != 7 || g.active(svc) != d || g.row(d).ip != "" || g.row(d).imageID != testImageID {
		t.Fatalf("stages %v, active %d, %+v", st, g.active(svc), g.row(d))
	}
	// The image of the live version is kept by clean-up (condition 11).
	ks, err := keepSet(context.Background(), g.st.R)
	if err != nil || !ks.Kept(testImageID) {
		t.Fatalf("keep set %v %v", ks, err)
	}
}

// A folder of a repository is read from /site, where ServerDock's Dockerfile copied it.
func TestStaticFolderOfARepositoryIsReadFromSite(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "dist" })
	if g.ops.puts[0].Dir != "/site" {
		t.Fatalf("put %+v", g.ops.puts)
	}
}

// Whatever goes wrong before the switch, the old files keep serving.
func TestFailedStaticDeployKeepsTheOldSite(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(g *rrig)
		code   string
	}{
		"no index":      {func(g *rrig) { g.ops.noIndex = true }, CodeSiteIndex},
		"put fails":     {func(g *rrig) { g.ops.putFn = putError(agent.CodeInvalid, "the image has no folder /public") }, CodeSiteFiles},
		"disk full":     {func(g *rrig) { g.ops.putFn = putError(agent.CodeDiskFull, "no space left on device") }, CodeSiteFiles},
		"proxy refuses": {func(g *rrig) { g.px.failIf = refuseDeployAbove(1) }, CodeSwitchFailed},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			svc := g.site("site")
			g.start(false)
			old := g.publishOK(svc)
			c.break_(g)
			d, job := g.deploy(svc, staticSnap)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			r := g.row(d)
			if r.code != c.code || r.appSafe != AppSafeYes {
				t.Fatalf("%+v", r)
			}
			g.serves(svc, old)
			if g.active(svc) != old || !slices.Equal(g.ops.has(svc), []int64{old}) {
				t.Fatalf("active %d, folders %v", g.active(svc), g.ops.has(svc))
			}
		})
	}
}

func putError(code, msg string) func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
	return func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
		return agentops.SitePutResult{}, opErr(code, msg)
	}
}

// refuseDeployAbove fails every apply that names a newer site than the first n deploys.
func refuseDeployAbove(n int64) func([]agentops.Route) error {
	return func(routes []agentops.Route) error {
		for _, r := range routes {
			if r.Site != nil && r.Site.Deploy > n {
				return errors.New("refused")
			}
		}
		return nil
	}
}

func TestStaticDeployKeepsOnlyTheLiveFolder(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	a := g.publishOK(svc)
	b := g.publishOK(svc)
	c := g.publishOK(svc)
	if !slices.Equal(g.ops.has(svc), []int64{c}) {
		t.Fatalf("folders %v, deploys %d %d %d", g.ops.has(svc), a, b, c)
	}
}

// An older version's folder is gone: a rollback publishes it again from its image; with
// the image gone too it fails and the live site keeps serving.
func TestStaticRollbackUnpacksAgainAndAnImageThatIsGoneFails(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.publishOK(svc)
	g.publishOK(svc)
	again := g.publishOK(svc, func(s *Snapshot) { s.ImageID = testImageID })
	g.serves(svc, again)
	if got := g.ops.puts[len(g.ops.puts)-1]; got.Deploy != again || got.ImageID != testImageID {
		t.Fatalf("put %+v", got)
	}
	g.ops.imagesGone.Store(true)
	d, job := g.deploy(svc, staticSnap, func(s *Snapshot) { s.ImageID = testImageID })
	if s := g.wait(job); s != jobs.StateFailed || g.row(d).code != "image_gone" {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	g.serves(svc, again)
	if !slices.Equal(g.ops.has(svc), []int64{again}) {
		t.Fatalf("folders %v", g.ops.has(svc))
	}
}

// A cancel while the files are copied leaves the old site, and a delete after it removes
// every folder.
func TestCancelledStaticPublishThenDelete(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	old := g.publishOK(svc)
	started := make(chan struct{})
	g.ops.putFn = func(ctx context.Context, _ agentops.SitePutArgs) (agentops.SitePutResult, error) {
		close(started)
		<-ctx.Done()
		return agentops.SitePutResult{}, context.Cause(ctx)
	}
	d, job := g.deploy(svc, staticSnap)
	<-started
	if err := g.sched.Cancel(context.Background(), job, "cancelled by a person"); err != nil {
		t.Fatal(err)
	}
	if s := g.wait(job); s != jobs.StateCancelled {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	g.serves(svc, old)
	if !slices.Equal(g.ops.has(svc), []int64{old}) {
		t.Fatalf("folders %v", g.ops.has(svc))
	}
	g.ops.putFn = nil
	g.deleteOK("p/site")
	if len(g.ops.has(svc)) != 0 {
		t.Fatalf("folders after the delete %v", g.ops.has(svc))
	}
}

func (g *rrig) deleteOK(ref string) {
	g.t.Helper()
	res, err := g.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		"services.delete", []byte(`{"service":"`+ref+`"}`), actions.Options{Confirm: ref})
	if err != nil {
		g.t.Fatal(err)
	}
	out := res.Out.(DeleteOut)
	g.wait(out.Job)
}

// The route goes before the files, and a delete whose files cannot be removed stops.
func TestStaticDeleteTakesTheRouteThenTheFiles(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	d := g.publishOK(svc)
	g.ops.rmErr = opErr(agent.CodeDocker, "no")
	g.deleteOK("p/site")
	if g.active(svc) != d || !slices.Equal(g.ops.has(svc), []int64{d}) {
		t.Fatalf("a failed removal did not stop the delete: %v", g.ops.has(svc))
	}
	g.ops.rmErr = nil
	var atRemove agentops.Route
	g.ops.mu.Lock()
	g.ops.onCall = func(op, what string) {
		if op == "site_remove" {
			atRemove = g.routeOf(svc)
		}
	}
	g.ops.mu.Unlock()
	g.deleteOK("p/site")
	if atRemove.Page != agentops.PageNotRunning || atRemove.Site != nil {
		t.Fatalf("the route when the files were removed: %+v", atRemove)
	}
	if len(g.ops.has(svc)) != 0 {
		t.Fatalf("folders %v", g.ops.has(svc))
	}
}

// A delete that fails after the files went does not leave a site that says it is
// published, and the resync does not write the folder of a service being deleted again.
func TestStaticDeleteThatFailsAfterTheFiles(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	d := g.publishOK(svc)
	if err := g.runner.removeSite(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	g.routes.State().MarkDeleteFailed(svc)
	out, err := g.invoke(rigRead, "services.get", map[string]any{"service": "p/site"})
	if err != nil {
		t.Fatal(err)
	}
	if so := out.(ServiceOut); so.State != ServiceMissing || so.NeedsAttention != AttentionSiteMissing {
		t.Fatalf("state %q, attention %q", so.State, so.NeedsAttention)
	}
	rc := NewReconciler(ReconcilerConfig{DB: g.st, Ops: &recOps{fakeOps: g.ops}, Routes: g.routes, Locks: g.runner.cfg.Locks, Act: g.runner.cfg.Inv})
	if rc.tendSite(context.Background(), g.ops, svc) != siteDone || g.ops.count("site_put") != 1 || d == 0 {
		t.Fatalf("the folder of a service being deleted was published again: %v", g.ops.names())
	}
}

// Maintenance and "not running" win over the site, a protected site is always sent with its
// guard, and a domain is served like the port.
func TestStaticRoutesFollowOverridesAndProtection(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	d := g.publishOK(svc)
	ctx := context.Background()
	for _, kind := range []OverrideKind{OverrideMaintenance, OverrideNotRunning} {
		if err := g.routes.SetOverride(ctx, svc, Override{Kind: kind}); err != nil {
			t.Fatal(err)
		}
		if r := g.routeOf(svc); r.Site != nil || r.Page == "" {
			t.Fatalf("override %v: %+v", kind, r)
		}
	}
	if err := g.routes.ClearOverride(ctx, svc); err != nil {
		t.Fatal(err)
	}
	g.serves(svc, d)
	// A database error is an error, not "no site": the list the proxy has stays.
	mustExec(t, g.st, `ALTER TABLE deploys RENAME COLUMN snapshot_json TO gone`)
	if _, err := g.routes.staticRef(ctx, svc); err == nil {
		t.Fatal("a read that failed said there is no site")
	}
	mustExec(t, g.st, `ALTER TABLE deploys RENAME COLUMN gone TO snapshot_json`)
}

// A crash after the copy and before the commit: the next start fails the deploy, removes
// its folder and keeps serving the old one; the old site's folder is the one kept.
func TestStaticResyncAfterACrash(t *testing.T) {
	r := newRecRig(t, nil)
	svc := r.site("site")
	d1 := r.staticLive(svc, 1)
	d2 := addDeploy(t, r.st, svc, 2, "failed", nil)
	mustExec(t, r.st, `UPDATE deploys SET reason_code = 'interrupted', app_safe = 'unknown', finished_at = ? WHERE id = ?`, jobs.FormatTime(time.Now()), d2)
	r.ops.folder(svc, d1, true)
	r.ops.folder(svc, d2, true)
	r.ops.folder(99, 7, true) // of a service that is gone
	r.run()
	r.until("the folders are cleaned up", func() bool { return len(r.ops.has(99)) == 0 && slices.Equal(r.ops.has(svc), []int64{d1}) })
	r.until("app_safe is raised", func() bool { return r.row(d2).appSafe == AppSafeYes })
	r.serves(svc, d1)
}

// staticLive makes deploy number the live version of a site.
func (r *recRig) staticLive(svc int64, number int) int64 {
	r.t.Helper()
	s := baseSnap()
	staticSnap(&s)
	raw, err := s.Marshal()
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, actor_kind, actor_id, created_at, committed_at)
		VALUES (?, ?, 'deploy', ?, ?, 'succeeded', 'user', '1', 'x', 'x')`, svc, number, string(raw), testImageID)
	if err != nil {
		r.t.Fatal(err)
	}
	d, _ := res.LastInsertId()
	mustExec(r.t, r.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	return d
}

// After a restore of the state the live folder is not there: it is published again from the
// image. A list that is cut removes no unknown site.
func TestStaticResyncPublishesAMissingFolderAgain(t *testing.T) {
	r := newRecRig(t, nil)
	svc := r.site("site")
	d := r.staticLive(svc, 1)
	r.ops.folder(99, 7, true)
	r.ops.truncated = true
	r.run()
	r.until("the folder is back", func() bool { return slices.Equal(r.ops.has(svc), []int64{d}) })
	r.until("the flag is gone", func() bool { return r.attention(svc) == "" })
	if got := r.ops.puts[0]; got != (agentops.SitePutArgs{Service: svc, Deploy: d, ImageID: testImageID, Dir: "/public"}) {
		t.Fatalf("put %+v", got)
	}
	if len(r.ops.has(99)) != 1 {
		t.Fatal("a site was removed on a list that was cut")
	}
}

// With the image gone too the service needs attention and is never shown as published, and
// nothing more is tried; a failure that may pass is tried again.
func TestStaticResyncWithTheImageGoneNeedsAttention(t *testing.T) {
	for name, code := range map[string]string{"image gone": agent.CodeNotFound, "docker fails": agent.CodeDocker} {
		t.Run(name, func(t *testing.T) {
			r := newRecRig(t, nil)
			r.start(false)
			r.services()
			svc := r.site("site")
			r.staticLive(svc, 1)
			r.ops.putFn = putError(code, "no")
			r.run()
			r.until("the flag", func() bool {
				state, why := r.shown("site")
				return state == ServiceMissing && why == AttentionSiteMissing
			})
			if code == agent.CodeDocker {
				r.until("more tries than the waits", func() bool { return r.ops.count("site_put") > len(siteRetries) })
				return
			}
			r.until("the publisher ends", r.publisherIdle)
			if n := r.ops.count("site_put"); n != 1 {
				t.Fatalf("%d tries", n)
			}
		})
	}
}

// A publish again and a deploy of the same service never run at once.
func TestStaticResyncHoldsTheServiceLock(t *testing.T) {
	r := newRecRig(t, nil)
	svc := r.site("site")
	r.staticLive(svc, 1)
	inPut := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r.ops.putFn = func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
		once.Do(func() { close(inPut); <-release })
		return agentops.SitePutResult{}, nil
	}
	r.run()
	<-inPut
	unlock, ok := r.runner.cfg.Locks.TryLock(svc)
	if ok {
		unlock()
	}
	close(release)
	if ok {
		t.Fatal("the lock was free while the folder was published")
	}
}

// Only a static site's folders are asked for by a delete, and the restart check leaves
// static sites out.
func TestStaticSiteIsNotAContainer(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	g.publishOK(svc)
	rw := &RestartWatch{}
	rw.d.DB = g.st
	list, err := rw.liveServices(context.Background())
	if err != nil || len(list) != 0 {
		t.Fatalf("restart check: %+v %v", list, err)
	}
	out, err := g.invoke(rigRead, "services.get", map[string]any{"service": "p/site"})
	if err != nil {
		t.Fatal(err)
	}
	so := out.(ServiceOut)
	if so.State != ServicePublished || so.Static == nil || so.Static.Dir != "/public" || so.Instances != nil {
		t.Fatalf("%+v", so)
	}
	g.routes.State().SetFilesGone(svc, true)
	out, _ = g.invoke(rigRead, "services.get", map[string]any{"service": "p/site"})
	if so := out.(ServiceOut); so.State != ServiceMissing {
		t.Fatalf("state %q with the files gone", so.State)
	}
	for name, in := range map[string]map[string]any{
		"services.restart": {"service": "p/site"},
		"services.update":  {"service": "p/site", "container_port": 80},
	} {
		if _, err := g.invoke(rigAdmin, name, in); err == nil || !strings.Contains(err.Error(), StaticMessage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

var rigAdmin = actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)

// An image without a program cannot run a command around its deploy.
func TestStaticCommandsAroundADeploy(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	cmd := func(s *Snapshot) {
		s.Static.Dir = "dist"
		s.Before = &DeployCommand{Command: []string{"true"}, TimeoutS: 30}
	}
	d, job := g.deploy(svc, staticSnap, cmd)
	if s := g.wait(job); s != jobs.StateFailed || g.row(d).reason != staticCommandMessage {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	if g.ops.count("task_start") != 0 || g.ops.count("site_put") != 0 {
		t.Fatalf("calls %v", g.ops.names())
	}
}

// A protected site stays protected: the rules travel with the files on every domain and on
// the public port, and maintenance names no files at all.
func TestStaticSiteKeepsItsProtection(t *testing.T) {
	g := newSiteRig(t)
	mustExec(t, g.st, `UPDATE services SET container_port = NULL, static_json = '{"dir":"/public","spa":true}' WHERE id = ?`, g.svc)
	res, err := g.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		VALUES (?, 2, 'deploy', '{"v":2,"image_ref":"nginx:1","health":{"kind":"running","timeout_s":5,"passes":1},"strategy":"blue_green","drain_s":10,"stop_grace_s":10,"static":{"dir":"/public","spa":true}}', 'succeeded', 'user', '1', 'x')`, g.svc)
	if err != nil {
		t.Fatal(err)
	}
	live, _ := res.LastInsertId()
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, live, g.svc)
	g.must(adminTok, "services.set_login", m{"service": "p/web", "username": "ana", "password": "correct-horse-9"})
	site := proxyspec.SiteRef{Service: g.svc, SPA: true}
	if err := g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, g.svc).Scan(&site.Deploy); err != nil {
		t.Fatal(err)
	}
	check := func(when string, files, maintenance bool) {
		t.Helper()
		r, d := g.rulesOf("app.example.org")
		if len(r.Logins) != 1 || r.Maintenance != maintenance || (d.Site != nil) != files || d.Site != nil && *d.Site != site || d.Upstream != "" {
			t.Fatalf("%s: rules %+v, domain %+v (site %+v)", when, r, d, d.Site)
		}
		a := g.lastArgs()
		for _, p := range a.Routes {
			if p.Port == 18080 && (p.Rules == 0 || (p.Site != nil) != files) {
				t.Fatalf("%s: the public port %+v", when, p)
			}
		}
	}
	check("signed in only", true, false)
	g.must(writeTok, "services.set_maintenance", m{"service": "p/web", "on": true})
	check("in maintenance", true, true)
}

// The second delete path (what goes with another service) removes the folders too, and stops
// when it cannot.
func TestStaticRemoveFirst(t *testing.T) {
	g := newRRig(t)
	svc, other := g.site("site"), g.site("other")
	g.start(false)
	g.services()
	g.publishOK(svc)
	g.ops.smu.Lock()
	g.ops.rmErr = errors.New("no")
	g.ops.smu.Unlock()
	if err := g.runner.removeFirst(context.Background(), other, svc); err == nil || !strings.Contains(err.Error(), "its files could not be removed") {
		t.Fatalf("%v", err)
	}
	g.ops.smu.Lock()
	g.ops.rmErr = nil
	g.ops.smu.Unlock()
	if err := g.runner.removeFirst(context.Background(), other, svc); err != nil {
		t.Fatal(err)
	}
	g.ops.smu.Lock()
	defer g.ops.smu.Unlock()
	if len(g.ops.folders) != 0 {
		t.Fatalf("folders left: %v", g.ops.folders)
	}
}

// Automatic updates of an image-based static site: the queued update is a static deploy
// pinned to the digest that was checked, and running it publishes the new image's folder.
func TestStaticSiteAutoUpdate(t *testing.T) {
	r := newAURun(t, func(g *hkRig) {
		mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"/public","spa":true}', container_port = NULL, public_port = NULL, health_kind = 'running' WHERE id = 1`)
	})
	out := r.run()
	if len(out.Services) != 1 || out.Services[0].Outcome != "running" {
		t.Fatalf("%+v", out.Services)
	}
	var raw string
	if err := r.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE kind = 'auto_update'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	queued, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if queued.Static == nil || queued.Static.Dir != "/public" || queued.ContainerPort != 0 || queued.ImageRef != "acme/api:1.2.4" || queued.PinDigest != dg("e") {
		t.Fatalf("%+v", queued)
	}

	// That snapshot, run by the runner over a live version of the site.
	g := newRRig(t)
	svc := g.site("site")
	mustExec(t, g.st, `UPDATE services SET image_ref = 'acme/api:1.2.3' WHERE id = ?`, svc)
	g.start(false)
	first := g.publishOK(svc, func(s *Snapshot) { s.ImageRef = "acme/api:1.2.3" })
	newImage := "sha256:" + strings.Repeat("c", 64)
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{ImageID: newImage, RepoDigest: "acme/api@" + queued.PinDigest}, nil
	}
	d := g.publishOK(svc, func(s *Snapshot) {
		s.ImageRef, s.PinDigest, s.FromRef = queued.ImageRef, queued.PinDigest, queued.FromRef
	})
	g.serves(svc, d)
	if d == first || g.ops.puts[len(g.ops.puts)-1].ImageID != newImage || !g.noContainers() {
		t.Fatalf("the new image was not published: %+v", g.ops.puts)
	}
	// The image's own label says a new major version, whatever the tag says.
	major := "sha256:" + strings.Repeat("d", 64)
	g.ops.imageVersions = map[string]string{major: "2.0.0"}
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{ImageID: major, RepoDigest: "acme/api@" + queued.PinDigest}, nil
	}
	dm, jm := g.deploy(svc, staticSnap, func(s *Snapshot) {
		s.ImageRef, s.PinDigest, s.FromRef = queued.ImageRef, queued.PinDigest, queued.FromRef
	})
	if s := g.wait(jm); s != jobs.StateFailed || g.row(dm).code != CodeMajorVersion || g.row(dm).appSafe != AppSafeYes {
		t.Fatalf("major: job %s: %+v", s, g.row(dm))
	}
	g.serves(svc, d)
	g.ops.imageVersions = nil
	// A new version whose folder has no page is the health gate failing: the old one serves.
	g.ops.noIndex = true
	d2, job := g.deploy(svc, staticSnap, func(s *Snapshot) {
		s.ImageRef, s.PinDigest, s.FromRef = queued.ImageRef, queued.PinDigest, queued.FromRef
	})
	if s := g.wait(job); s != jobs.StateFailed || g.row(d2).code != CodeSiteIndex || g.row(d2).appSafe != AppSafeYes {
		t.Fatalf("job %s: %+v", s, g.row(d2))
	}
	g.serves(svc, d)
	// Which the policy records as a failure that pauses it.
	rn := &run{deploy: r.last().LastDeploy, svc: svcInfo{id: 1, project: "shop", name: "api", deployNumber: 2, hasActive: true}, snap: queued}
	newAURunner(r).recordAutoUpdate(context.Background(), rn, StatusFailed, CodeSiteIndex, AppSafeYes, true)
	if p := r.last(); !p.Paused() || p.LastOutcome != "failed" {
		t.Fatalf("%+v", p)
	}
}
