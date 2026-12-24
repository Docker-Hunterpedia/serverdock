package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// shown is what services.get says of p/<name>: the state and the attention reason.
func (g *rrig) shown(name string) (string, string) {
	g.t.Helper()
	out, err := g.invoke(rigRead, "services.get", map[string]any{"service": "p/" + name})
	if err != nil {
		g.t.Fatal(err)
	}
	so := out.(ServiceOut)
	return so.State, so.NeedsAttention
}

// lost is a recRig with one live static site whose folder is not there.
func lostSite(t *testing.T) (*recRig, int64, int64) {
	t.Helper()
	r := newRecRig(t, nil)
	r.start(false)
	r.services()
	svc := r.site("site")
	return r, svc, r.staticLive(svc, 1)
}

func (r *recRig) back(svc, d int64) {
	r.t.Helper()
	r.until("the folder is back and the site says published", func() bool {
		state, _ := r.shown("site")
		return slices.Equal(r.ops.has(svc), []int64{d}) && state == ServicePublished
	})
}

func (r *recRig) gone() {
	r.t.Helper()
	r.until("the site says missing", func() bool { state, _ := r.shown("site"); return state == ServiceMissing })
}

// Missing files are a fact of their own: another reason does not hide them and stays.
func TestStaticFilesGoneStandsApartFromOtherReasons(t *testing.T) {
	for _, reason := range []string{AttentionDeleteConfirmAgain, AttentionRestoreInterrupted} {
		t.Run(reason, func(t *testing.T) {
			r, svc, _ := lostSite(t)
			mustExec(t, r.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, reason, svc)
			r.ops.putFn = putError(agent.CodeNotFound, "no such image")
			r.run()
			r.gone()
			if _, got := r.shown("site"); got != reason {
				t.Fatalf("attention %q", got)
			}
		})
	}
}

// A site that is busy during the resync is still looked at, and the tries that find it busy
// use up none.
func TestStaticResyncOfABusySite(t *testing.T) {
	for _, how := range []string{"locked", "a running job"} {
		t.Run(how, func(t *testing.T) {
			r, svc, d := lostSite(t)
			var free func()
			if how == "locked" {
				unlock, ok := r.runner.cfg.Locks.TryLock(svc)
				if !ok {
					t.Fatal("locked already")
				}
				free = unlock
			} else {
				mustExec(t, r.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
					VALUES ('restart', 'service:' || ?, 'running', 'user', '1', 'b', 'x', '{}', 'x', 60, 'x')`, svc)
				free = func() { mustExec(t, r.st, `DELETE FROM jobs`) }
			}
			r.run()
			r.gone()
			r.until("many looks while busy", func() bool { return r.ops.count("site_list") > 2*len(siteRetries) })
			if n := r.ops.count("site_put"); n != 0 {
				t.Fatalf("published beside its job: %d", n)
			}
			free()
			r.back(svc, d)
		})
	}
}

// A job that ends looks at its site's folder: a failed deploy does not leave a lost folder
// unseen until the next full resync.
func TestStaticServiceResyncFindsAMissingFolder(t *testing.T) {
	r, svc, d := lostSite(t)
	r.ops.folder(svc, d, true)
	r.run()
	r.waitUp()
	r.ops.folder(svc, d, false)
	if err := r.rec.serviceResync(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	r.back(svc, d)
}

// The last wait repeats while something is missing.
func TestStaticPublishKeepsTrying(t *testing.T) {
	r, svc, d := lostSite(t)
	var n atomic.Int32
	r.ops.putFn = func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
		if n.Add(1) <= 5 {
			return agentops.SitePutResult{}, opErr(agent.CodeDiskFull, "no space left on device")
		}
		return agentops.SitePutResult{}, nil
	}
	r.run()
	r.back(svc, d)
}

// A publisher whose connection ended does not lose what a newer one asked for.
func TestStaticPublisherOutlivesItsSession(t *testing.T) {
	r := newRecRig(t, nil)
	r.start(false)
	r.services()
	a, b := r.site("site"), r.site("other")
	r.staticLive(a, 1)
	d := r.staticLive(b, 1)
	if err := r.routes.ApplyRoutes(context.Background(), func() error { r.routes.State().replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	old, cancel := context.WithCancel(context.Background())
	inPut, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	r.ops.putFn = func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
		if first.CompareAndSwap(false, true) {
			close(inPut)
			<-release
		}
		return agentops.SitePutResult{}, nil
	}
	r.rec.queueSites(old, false, a)
	<-inPut
	cancel()
	r.rec.queueSites(context.Background(), false, b)
	close(release)
	r.until("the other site's folder", func() bool { return slices.Equal(r.ops.has(b), []int64{d}) })
}

// A delete that was interrupted is not published again, and a republished folder without a
// page is not published. A folder under the id of an app is removed.
func TestStaticResyncLeavesAlone(t *testing.T) {
	t.Run("an interrupted delete", func(t *testing.T) {
		r, svc, _ := lostSite(t)
		mustExec(t, r.st, `UPDATE services SET needs_attention = ? WHERE id = ?`, AttentionDeleteInterrupted, svc)
		r.ops.folder(r.svc, 77, true) // r.svc is an app
		r.run()
		r.gone()
		r.until("the app's folder goes", func() bool { return len(r.ops.has(r.svc)) == 0 })
		r.until("the publisher ends", r.publisherIdle)
		if n := r.ops.count("site_put"); n != 0 {
			t.Fatalf("%d puts", n)
		}
	})
	t.Run("no index", func(t *testing.T) {
		r, _, _ := lostSite(t)
		r.ops.noIndex = true
		r.run()
		r.until("it tried", func() bool { return r.ops.count("site_put") > 0 })
		r.until("the publisher ends", r.publisherIdle)
		if state, _ := r.shown("site"); state != ServiceMissing {
			t.Fatalf("state %s", state)
		}
	})
}

func (r *recRig) publisherIdle() bool {
	r.rec.sites.mu.Lock()
	defer r.rec.sites.mu.Unlock()
	return !r.rec.sites.running
}

// ---- the deploy ----

func (g *rrig) published() (int64, int64) {
	g.t.Helper()
	svc := g.site("site")
	g.start(false)
	g.services()
	return svc, g.publishOK(svc)
}

func TestStaticDeleteFailuresAndTheState(t *testing.T) {
	g := newRRig(t)
	svc, d := g.published()
	// Nothing was removed: the site is served and says so.
	g.ops.rmErr = opErr(agent.CodeDocker, "no")
	g.deleteOK("p/site")
	if state, why := g.shown("site"); state != ServicePublished || why != AttentionDeleteInterrupted {
		t.Fatalf("%s %s", state, why)
	}
	g.serves(svc, d)
	// The files went and a later step failed: missing, until a deploy succeeds.
	g.ops.rmErr = nil
	if err := g.runner.removeSite(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	if state, _ := g.shown("site"); state != ServiceMissing {
		t.Fatalf("state %s", state)
	}
	g.publishOK(svc)
	if state, _ := g.shown("site"); state != ServicePublished {
		t.Fatalf("state %s after a deploy", state)
	}
}

// An earlier attempt's folder under this deploy's id is never published as new.
func TestStaticPutThatFindsAFolderRemovesItFirst(t *testing.T) {
	g := newRRig(t)
	svc, _ := g.published()
	var once atomic.Bool
	g.ops.putFn = func(_ context.Context, a agentops.SitePutArgs) (agentops.SitePutResult, error) {
		if once.CompareAndSwap(false, true) {
			g.ops.folder(a.Service, a.Deploy, true)
		}
		return agentops.SitePutResult{}, nil
	}
	before := len(g.ops.names())
	d := g.publishOK(svc)
	var seen []string
	for _, n := range g.ops.names()[before:] {
		if op, _, _ := strings.Cut(n, ":"); op == "site_put" || op == "site_remove" {
			seen = append(seen, op)
		}
	}
	if want := []string{"site_put", "site_remove", "site_put"}; len(seen) < 3 || !slices.Equal(seen[:3], want) {
		t.Fatalf("calls %v", seen)
	}
	g.serves(svc, d)
}

// Old folders go only when the proxy confirmed the routes.
func TestStaticCommitNotConfirmedKeepsTheOldFolder(t *testing.T) {
	g := newRRig(t)
	svc, old := g.published()
	// The commit's list differs from the switch's only by what else changed meanwhile: here
	// another site's port, and the proxy refuses it.
	other := g.site("other")
	g.publishOK(other)
	g.runner.trace = func(ev string) {
		if ev == "commit:begin" {
			mustExec(g.t, g.st, `UPDATE services SET public_port = 30001 WHERE id = ?`, other)
		}
	}
	g.px.failIf = func(routes []agentops.Route) error {
		for _, r := range routes {
			if r.Port == 30001 {
				return errors.New("refused")
			}
		}
		return nil
	}
	d := g.publishOK(svc)
	if !slices.Equal(g.ops.has(svc), []int64{old, d}) {
		t.Fatalf("folders %v", g.ops.has(svc))
	}
	if detail := g.stageText(d, StageStopOld); !strings.Contains(detail, "did not confirm") {
		t.Fatalf("detail %q", detail)
	}
	// The look that follows leaves the folder the proxy may still serve.
	rc := NewReconciler(ReconcilerConfig{DB: g.st, Ops: &recOps{fakeOps: g.ops}, Routes: g.routes, Locks: g.runner.cfg.Locks, Act: g.runner.cfg.Inv})
	g.runner.trace = nil
	if !g.routes.Stale() {
		t.Fatal("the routes are not stale")
	}
	if rc.tendSite(context.Background(), g.ops, svc) != siteDone || !slices.Equal(g.ops.has(svc), []int64{old, d}) {
		t.Fatalf("folders %v while the routes are stale", g.ops.has(svc))
	}
	// Once the proxy has the list, the older folder goes.
	g.px.failIf = nil
	if err := g.routes.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rc.tendSite(context.Background(), g.ops, svc) != siteDone || !slices.Equal(g.ops.has(svc), []int64{d}) {
		t.Fatalf("folders %v after the routes were confirmed", g.ops.has(svc))
	}
}

func (g *rrig) stageText(deploy int64, stage string) string {
	g.t.Helper()
	var s sql.NullString
	if err := g.st.R.QueryRow(`SELECT detail FROM deploy_stages WHERE deploy_id = ? AND stage = ?`, deploy, stage).Scan(&s); err != nil {
		g.t.Fatal(err)
	}
	return s.String
}

// A redeploy cannot read another folder of a repository out of the live image.
func TestStaticRedeployAfterAFolderChange(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"dist","spa":true}' WHERE id = ?`, svc)
	g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "dist" })
	mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"public","spa":true}' WHERE id = ?`, svc)
	_, err := g.invoke(adminTok, "services.redeploy", map[string]any{"service": "p/site"})
	if err == nil || !strings.Contains(err.Error(), "start a build") {
		t.Fatalf("redeploy: %v", err)
	}
}

// A rollback publishes the folder of the version it goes back to, with today's spa.
func TestStaticRollbackUsesItsOwnFolder(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.start(false)
	g.services()
	g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "/a" })
	g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "/b" })
	mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"/b","spa":false}' WHERE id = ?`, svc)
	out, err := g.invoke(adminTok, "services.rollback", map[string]any{"service": "p/site", "to": 1})
	if err != nil {
		t.Fatal(err)
	}
	res := out.(DeployOut)
	if res.StaticDir != "/a" {
		t.Fatalf("answer %+v", res)
	}
	g.wait(res.Job)
	if p := g.ops.puts[len(g.ops.puts)-1]; p.Dir != "/a" {
		t.Fatalf("put %+v", p)
	}
	if r := g.routeOf(svc); r.Site == nil || r.Site.SPA {
		t.Fatalf("route %+v", r)
	}
	got, err := g.invoke(rigRead, "services.get", map[string]any{"service": "p/site"})
	if err != nil || !slices.Contains(got.(ServiceOut).PendingChanges, "static") {
		t.Fatalf("pending %v %v", got.(ServiceOut).PendingChanges, err)
	}
}

// ---- the source of a folder site ----

func TestStaticFolderSiteTakesNoDockerfile(t *testing.T) {
	g := newBuildRig(t)
	git := m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "f", "git": git, "static": m{"dir": "dist"}})
	sess := seedSession(t, g.svcRig, "sess-d")
	for name, extra := range map[string]m{"dockerfile": {"dockerfile": "docker/Dockerfile"}, "context": {"context_dir": "web"}} {
		in := m{"repo_url": git["repo_url"], "branch": "main"}
		for k, v := range extra {
			in[k] = v
		}
		if _, err := callAs[ServiceChangeOut](g.svcRig, sess, "services.set_git_source", m{"service": "p/f", "git": in}); err == nil || !strings.Contains(err.Error(), "needs no dockerfile") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What a folder site shows can be sent back.
	must2 := m{"repo_url": git["repo_url"], "branch": "dev", "dockerfile": "Dockerfile"}
	if _, err := callAs[ServiceChangeOut](g.svcRig, sess, "services.set_git_source", m{"service": "p/f", "git": must2}); err != nil {
		t.Errorf("the default: %v", err)
	}
}

// The build of a folder site builds the folder, and its record says so.
func TestStaticFolderBuildUsesTheFolder(t *testing.T) {
	g := newBuildRig(t)
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "f", "deploy": true,
		"git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}, "static": m{"dir": "web/dist"}})
	var job int64
	if err := g.st.R.QueryRow(`SELECT job_id FROM builds`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(job); err != nil {
		t.Fatal(err)
	}
	if len(g.fb.reqs) != 1 || g.fb.reqs[0].Folder != "web/dist" {
		t.Fatalf("requests %+v", g.fb.reqs)
	}
	var source string
	var dockerfile sql.NullString
	if err := g.st.R.QueryRow(`SELECT COALESCE(source_dir, ''), source_dockerfile FROM builds`).Scan(&source, &dockerfile); err != nil {
		t.Fatal(err)
	}
	if source != "web/dist" || dockerfile.Valid {
		t.Fatalf("record %q %v", source, dockerfile)
	}
}

// The resync's own list fails: the sites are looked at all the same, and nothing is removed
// on the word of a list that did not come.
func TestStaticResyncSurvivesAFailedList(t *testing.T) {
	r, svc, d := lostSite(t)
	r.ops.listFails = 1
	r.run()
	r.back(svc, d)
}

// While the folders cannot be listed a site is unknown, never published; once they can, a
// missing one is published again without a restart.
func TestStaticSiteIsUnknownWhileTheFoldersCannotBeListed(t *testing.T) {
	r, svc, d := lostSite(t)
	r.ops.fakeSites.listErr = opErr(agent.CodeDocker, "no")
	r.run()
	r.until("the site says unknown", func() bool { state, _ := r.shown("site"); return state == ServiceUnknown })
	for i := 0; i < 20; i++ {
		if state, _ := r.shown("site"); state == ServicePublished {
			t.Fatal("published although the folders could not be listed")
		}
		time.Sleep(time.Millisecond)
	}
	r.ops.smu.Lock()
	r.ops.fakeSites.listErr = nil
	r.ops.smu.Unlock()
	r.back(svc, d)
}

// A write token rolls a static site back only to the folder it publishes now: another one is
// a folder an admin may have retired. A site has no container port, exposed or not.
func TestStaticRollbackByAWriteToken(t *testing.T) {
	for _, exposed := range []bool{false, true} {
		t.Run("exposed="+strconv.FormatBool(exposed), func(t *testing.T) {
			g := newRRig(t)
			svc := g.site("site")
			g.start(false)
			g.services()
			if !exposed {
				mustExec(t, g.st, `UPDATE services SET public_port = NULL WHERE id = ?`, svc)
			}
			g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "/a" })
			g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "/b" })
			g.publishOK(svc, func(s *Snapshot) { s.Static.Dir = "/b" })
			mustExec(t, g.st, `UPDATE services SET static_json = '{"dir":"/b","spa":true}' WHERE id = ?`, svc)
			var denied *actions.DeniedError
			if _, err := g.invoke(rigWrite, "services.rollback", m{"service": "p/site", "to": 1}); !errors.As(err, &denied) || !strings.Contains(denied.Reason, "folder") {
				t.Fatalf("another folder: %v", err)
			}
			out := g.deployOut(g.invoke(rigWrite, "services.rollback", m{"service": "p/site", "to": 2}))
			if s := g.wait(out.Job); s != jobs.StateSucceeded {
				t.Fatalf("job %s", s)
			}
		})
	}
}

// A Docker fault while the files are copied is tried again, and left-out links are said.
func TestStaticPublishRetriesAndSaysWhatItLeftOut(t *testing.T) {
	g := newRRig(t)
	svc, _ := g.published()
	g.ops.links = 2
	var once atomic.Bool
	g.ops.putFn = func(context.Context, agentops.SitePutArgs) (agentops.SitePutResult, error) {
		if once.CompareAndSwap(false, true) {
			return agentops.SitePutResult{}, opErr(agent.CodeDocker, "the Docker request failed")
		}
		return agentops.SitePutResult{}, nil
	}
	before := g.ops.count("site_put")
	d := g.publishOK(svc)
	if n := g.ops.count("site_put") - before; n != 2 {
		t.Fatalf("%d puts", n)
	}
	const left = "2 links and 0 special files of the folder were left out"
	if detail := g.stageText(d, StageExtract); !strings.Contains(detail, left) {
		t.Fatalf("detail %q", detail)
	}
	if why := g.row(d).reason; !strings.Contains(why, left) {
		t.Fatalf("warning %q", why)
	}
}

// A deploy queued for a project that is on another server is refused before anything is made.
func TestStaticDeployOnAnotherServerIsRefused(t *testing.T) {
	g := newRRig(t)
	svc := g.site("site")
	g.runner.bundled, g.runner.server, g.runner.lease = true, RemoteServer("web1"), &Lease{}
	g.start(false)
	d, job := g.deploy(svc, staticSnap)
	if s := g.wait(job); s != jobs.StateFailed || g.row(d).code != CodePolicy || g.row(d).reason != staticRemoteMessage {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	if n := g.ops.count("site_put"); n != 0 {
		t.Fatalf("%d puts", n)
	}
}
