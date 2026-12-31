package deploy

// Static sites (plan 0043, C): a service whose deploy ends in files that ServerDock's own
// proxy serves, with no container. Its stages are pull, check, (before_deploy), extract,
// health, switch, commit and stop_old. site_put reads the folder out of the image into
// DATA/sites/s<service>/d<deploy> and the switch is the same table swap as an app's.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// SiteOps are the agent's ops of a static site: this server's agent only.
type SiteOps interface {
	SitePut(ctx context.Context, a agentops.SitePutArgs) (agentops.SitePutResult, error)
	SiteRemove(ctx context.Context, service, deploy int64) error
	SiteList(ctx context.Context) (agentops.SiteListResult, error)
}

var _ SiteOps = (*agentops.Client)(nil)

// The reason codes of a static site's deploy that only a static site has.
const (
	CodeSiteFiles = "site_files" // the folder of the image could not be published
	CodeSiteIndex = "no_index"   // the folder has no index.html
)

// AttentionSiteMissing: what needs_attention shows, when it holds no other reason, while
// the live version's folder is gone (StateMap.FilesGone). Nothing stores it.
const AttentionSiteMissing = "site_files_missing"

// ServicePublished is the state of a static site whose live folder is there.
const ServicePublished = "published"

// The refusals of a static site.
const (
	staticRemoteMessage  = "a static site runs on this server only"
	staticShapeMessage   = "a static site has no container, so no health check or deploy strategy"
	staticCommandMessage = "a folder of ready files has no program to run: remove the command before and after the deploy"
	// staticNoDockerfileMessage is why a folder of ready files takes no build settings.
	staticNoDockerfileMessage = "a folder of ready files needs no dockerfile and no context_dir: static.dir names the folder"
	staticSourceMessage       = "set static.dir to a folder of the image first (services.set_static): it names a folder of the repository"
)

// How long a delete or a clean-up waits for one removal.
const siteRemoveBound = 2 * time.Minute

// siteImageDir is the folder of the image that site_put reads: a folder of a repository is
// copied into the image by ServerDock's own Dockerfile.
func siteImageDir(s StaticSpec) string {
	if folderSite(s) {
		return build.StaticImageDir
	}
	return s.Dir
}

func folderSite(s StaticSpec) bool { return !strings.HasPrefix(s.Dir, "/") }

// ---- the actions ----

// StaticCreate is the part of services.create that makes a static site.
type StaticCreate struct {
	Static *StaticSpec `json:"static,omitempty" doc:"makes a static site: the deploy publishes files that ServerDock's own proxy serves, with no container. dir is a folder of the image (absolute), or, for a git source without a Dockerfile, a folder of the repository (relative). Chosen at creation; a service cannot become or stop being one"`
}

func (s StaticCreate) staticSpec() *StaticSpec { return s.Static }

// checkStaticCreate is what services.create asks before it saves a static site.
func (d *svcDeps) checkStaticCreate(_ context.Context, in ServiceCreateIn) error {
	spec := *in.staticSpec()
	if in.Health != nil || in.Strategy != "" {
		return actions.InvalidInput("%s", staticShapeMessage)
	}
	if !folderSite(spec) {
		return nil
	}
	if in.Git == nil {
		return actions.InvalidInput("%v", spec.Validate())
	}
	if in.Git.Dockerfile != "" || in.Git.ContextDir != "" {
		return actions.InvalidInput("%s", staticNoDockerfileMessage)
	}
	return nil
}

// SetStaticIn is the input of services.set_static.
type SetStaticIn struct {
	Service string  `json:"service" doc:"<project>/<service>"`
	Dir     *string `json:"dir,omitempty" doc:"the folder of the image (absolute), or of the repository (relative, a git source without a Dockerfile); omit to keep"`
	SPA     *bool   `json:"spa,omitempty" doc:"true answers an unknown path without an extension with index.html; omit to keep"`
}

// Validate implements actions.Validator.
func (in SetStaticIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Dir == nil && in.SPA == nil {
		return errors.New("send dir, spa or both")
	}
	if in.Dir != nil {
		s := StaticSpec{Dir: *in.Dir}
		return s.valid()
	}
	return nil
}

// registerStaticActions registers services.set_static.
func registerStaticActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetStaticIn, ServiceChangeOut]{
		Name: "services.set_static", Summary: "Change the folder a static site publishes, or whether unknown paths get index.html (spa). Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in SetStaticIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetStaticIn) (ServiceChangeOut, error) {
			return d.setStatic(ctx, c, in)
		},
	})
}

func (d *svcDeps) setStatic(ctx context.Context, c actions.Call, in SetStaticIn) (ServiceChangeOut, error) {
	var id int64
	folder, built := false, false
	var before savedSettings
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
			return err
		}
		if !cur.static.Valid {
			return actions.Conflict("only a static site has these settings; a service becomes one when it is created")
		}
		var spec StaticSpec
		if err := json.Unmarshal([]byte(cur.static.String), &spec); err != nil {
			return errors.New("the stored static setting cannot be read")
		}
		was := folderSite(spec)
		if in.Dir != nil {
			spec.Dir = *in.Dir
		}
		if in.SPA != nil {
			spec.SPA = *in.SPA
		}
		git, err := hasGit(ctx, tx, cur.id)
		if err != nil {
			return err
		}
		// A repository's files reach the image only by a build: its folder, or a change
		// between a folder of the repository and one of the image.
		folder = folderSite(spec)
		built = git && (folder || was != folder)
		if folder {
			if !git {
				return actions.InvalidInput("%v", spec.Validate())
			}
		}
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		b, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET static_json = ?, updated_at = ? WHERE id = ?`, string(b), d.stamp(), cur.id); err != nil {
			return err
		}
		return markStaticFolder(ctx, tx, cur.id)
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, err := d.out(ctx, row)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	notice := "Saved. Redeploy to use it."
	if built {
		notice = "Saved. Start a build to use it."
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: d.savedNotice(ctx, id, before, notice)}, nil
}

// markStaticFolder keeps git_sources.static_folder in step with the form of static.dir: a
// relative folder is built without a Dockerfile.
func markStaticFolder(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE git_sources SET static_folder = COALESCE((SELECT substr(json_extract(static_json, '$.dir'), 1, 1) <> '/'
		FROM services WHERE id = ?1), 0) WHERE service_id = ?1`, service)
	if err != nil {
		return err
	}
	var both bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT static_folder AND method = 'railpack' FROM git_sources WHERE service_id = ?), 0)`, service).Scan(&both); err != nil {
		return err
	}
	if both {
		return actions.InvalidInput("a folder of ready files of the repository is served as it is and Railpack builds an app: choose one (static.dir, or the build method of the source)")
	}
	return nil
}

// ---- the deploy ----

// static is the whole path of a static site's deploy, from after the pull: check,
// before_deploy, extract, health, switch, commit and stop_old. A deploy that fails leaves
// the live folder and its routes as they were.
func (rn *run) static(pctx context.Context) *failure {
	extracted := false
	f := rn.publish(pctx, &extracted)
	if f != nil && !rn.committed && !f.keep && extracted {
		// No route names this folder: the switch was never made, or the proxy confirmed
		// the way back.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), rn.cleanupBound())
		defer cancel()
		if err := rn.r.cfg.Ops.SiteRemove(ctx, rn.svc.id, rn.deploy); err != nil {
			rn.r.cfg.Log.Warn("the folder of a failed deploy could not be removed; the next resync removes it", "deploy", rn.deploy, "err", err.Error())
		}
	}
	return f
}

func (rn *run) publish(pctx context.Context, extracted *bool) *failure {
	sctx, cancel := context.WithTimeoutCause(pctx, rn.r.cfg.PreSwitchBound, errPreSwitch)
	defer cancel()
	pausePoint("check:before")
	if f := rn.staticCheck(sctx); f != nil {
		return f
	}
	pausePoint("check:after")
	if rn.snap.Before != nil {
		pausePoint("before_deploy:before")
		if f := rn.before(pctx); f != nil {
			return f
		}
		pausePoint("before_deploy:after")
		// The command has its own time limit; the bound of the files starts after it.
		var again context.CancelFunc
		sctx, again = context.WithTimeoutCause(pctx, rn.r.cfg.PreSwitchBound, errPreSwitch)
		defer again()
	}

	if f := rn.enter(sctx, StageExtract); f != nil {
		return f
	}
	// What an earlier attempt left under this deploy's id is never taken for the image's
	// content: a second attempt removes first, and so does a first one that finds a folder.
	var err error
	if rn.attempt > 1 {
		err = rn.r.cfg.Ops.SiteRemove(sctx, rn.svc.id, rn.deploy)
	}
	var res agentops.SitePutResult
	if err == nil {
		*extracted = true
		pausePoint("extract:before")
		put := agentops.SitePutArgs{Service: rn.svc.id, Deploy: rn.deploy, ImageID: rn.imageID, Dir: siteImageDir(*rn.snap.Static)}
		if res, err = rn.r.cfg.Ops.SitePut(sctx, put); err == nil && res.Existed {
			if err = rn.r.cfg.Ops.SiteRemove(sctx, rn.svc.id, rn.deploy); err == nil {
				res, err = rn.r.cfg.Ops.SitePut(sctx, put)
			}
		}
	}
	if err != nil {
		if sctx.Err() != nil {
			return rn.ctxFailure(sctx)
		}
		f := &failure{code: CodeSiteFiles, msg: "the site's files could not be published: " + rn.opText(err, "the agent did not answer")}
		if isDockerTrouble(err) {
			f.retry = rn.canRetry()
		}
		return f
	}
	pausePoint("extract:after")
	detail := fmt.Sprintf("%d files, %d bytes", res.Files, res.Bytes)
	if res.Links > 0 || res.Special > 0 {
		left := fmt.Sprintf("%d links and %d special files of the folder were left out", res.Links, res.Special)
		rn.warn(left)
		detail += "; " + left
	}
	if f := rn.leave(sctx, StageExtract, detail); f != nil {
		return f
	}

	if f := rn.enter(sctx, StageHealth); f != nil {
		return f
	}
	if !res.Index {
		return &failure{code: CodeSiteIndex, msg: "the folder has no index.html, so nothing was published"}
	}
	if f := rn.leave(sctx, StageHealth, "index.html is there"); f != nil {
		return f
	}
	if sctx.Err() != nil {
		return rn.ctxFailure(sctx)
	}
	return rn.publishLive(context.WithoutCancel(rn.jobCtx))
}

// publishLive switches, commits and removes the folders that are no longer kept. ctx is cut
// off from the job's cancellation, as after an app's health check.
func (rn *run) publishLive(ctx context.Context) *failure {
	pausePoint("switch:before")
	if f := rn.enterSwitch(ctx); f != nil {
		return f
	}
	wctx, cancel := context.WithTimeout(ctx, rn.r.cfg.SwitchBound)
	defer cancel()
	rn.switched = true
	// Only a list the proxy has taken counts: a site is not published by a promise.
	err := rn.r.cfg.Routes.SetOverride(wctx, rn.svc.id, Override{Kind: OverrideUpstream, Deploy: rn.deploy})
	if err != nil {
		rn.r.cfg.Log.Warn("the switch failed", "deploy", rn.deploy, "err", err.Error())
		return rn.revert(&failure{code: CodeSwitchFailed, msg: "the proxy could not switch to the new files: " + routeErrText(err)})
	}
	rn.switchDetail = "the proxy serves the new files"
	pausePoint("switch:after")
	pausePoint("commit:before")
	if f := rn.commit(ctx); f != nil {
		return f
	}
	pausePoint("commit:after")

	rn.r.cfg.Tracker.State().SetFilesGone(rn.svc.id, false)
	if rn.svc.hasActive {
		pausePoint("stop_old:before")
		detail := "the older folders are kept: the proxy did not confirm the final routes"
		if !rn.unconfirmed {
			detail = rn.dropOldFolders(ctx)
		}
		rn.softStage(StageStopOld, StageOK, detail)
	}
	rn.after(ctx)
	return nil
}

// dropOldFolders removes every folder but the live one. A rollback publishes its version
// again from the image, so no older folder is kept; a download that is open keeps its file.
func (rn *run) dropOldFolders(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, siteRemoveBound)
	defer cancel()
	list, err := rn.r.cfg.Ops.SiteList(ctx)
	if err == nil {
		err = removeFolders(ctx, rn.r.cfg.Ops, list, rn.svc.id, []int64{rn.deploy})
	}
	if err != nil {
		rn.r.cfg.Log.Warn("the older folders of a site could not be removed", "deploy", rn.deploy, "err", err.Error())
		return "an older folder could not be removed; the next resync removes it"
	}
	return "the older versions' files are removed"
}

func removeFolders(ctx context.Context, ops SiteOps, list agentops.SiteListResult, service int64, keep []int64) error {
	for _, s := range list.Sites {
		if s.Service != service {
			continue
		}
		for _, d := range s.Deploys {
			if d > 0 && !slices.Contains(keep, d) {
				if err := ops.SiteRemove(ctx, service, d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// staticCheck judges the image and, for a site with a command around its deploys, prepares
// what the command's container gets. A site without one touches no network.
func (rn *run) staticCheck(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageCheck); f != nil {
		return f
	}
	if !rn.r.server.Local && rn.r.bundled {
		return &failure{code: CodePolicy, msg: staticRemoteMessage}
	}
	commands := rn.snap.Before != nil || rn.snap.After != nil
	if commands && folderSite(*rn.snap.Static) {
		return &failure{code: CodePolicy, msg: staticCommandMessage}
	}
	if _, err := policy.ValidateImageRef(rn.snap.ImageRef, rn.r.cfg.Policy); err != nil {
		return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
	}
	if _, _, f := rn.judgeImage(ctx); f != nil {
		return f
	}
	if !commands {
		return rn.leave(ctx, StageCheck, "no container is started for a static site")
	}
	if f := rn.checkHostLimits(ctx); f != nil {
		return f
	}
	if f := rn.networkReady(ctx); f != nil {
		return f
	}
	if f := rn.ensureProjectNetwork(ctx); f != nil {
		return f
	}
	subnet, err := rn.r.cfg.AppNet.Subnet(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "the app subnet is not known yet: Docker did not answer", retry: rn.canRetry()}
	}
	rn.subnet = subnet.String()
	env, f := rn.loadEnv(ctx)
	if f != nil {
		return f
	}
	files, f := rn.loadFiles(ctx)
	if f != nil {
		return f
	}
	environment, f := rn.environment(ctx)
	if f != nil {
		return f
	}
	rn.input = CreateInput{
		ProjectName: rn.svc.project, ServiceName: rn.svc.name, ProjectID: rn.svc.projectID, ServiceID: rn.svc.id,
		DeployID: rn.deploy, Attempt: rn.attempt, ImageID: rn.imageID, Network: agentops.NetworkName(rn.r.cfg.Instance), Subnet: rn.subnet,
		Instance: rn.r.cfg.Instance, Env: env, FQDN: rn.fqdn(ctx), Commit: rn.snap.Commit, ProjectNetwork: rn.r.cfg.Projects != nil,
		MemoryMB: rn.snap.MemoryMB, CPUsMilli: rn.snap.CPUsMilli, NoNewPrivileges: rn.snap.NoNewPrivileges,
		NoRaw: rn.r.dropsNetRaw(), Files: files, Environment: environment,
	}
	return rn.leave(ctx, StageCheck, "no container is started for a static site")
}

// sitePresent reports whether the folder of the deploy is there; false when it cannot be seen.
func (r *Runner) sitePresent(ctx context.Context, service, deploy int64) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ApplyBound)
	defer cancel()
	list, err := r.cfg.Ops.SiteList(ctx)
	return err == nil && hasFolder(list, service, deploy)
}

func hasFolder(list agentops.SiteListResult, service, deploy int64) bool {
	return slices.ContainsFunc(list.Sites, func(s agentops.SiteFolders) bool { return s.Service == service && slices.Contains(s.Deploys, deploy) })
}

// ---- routes ----

// staticRef is what a route or a domain of the service serves when it is a static site: the
// committed live deploy, or the candidate of an override. It is nil for an app with
// containers, while an override shows a page instead, and before the first deploy. A
// database error is an error, never "no site".
func (r *Routes) staticRef(ctx context.Context, service int64) (*proxyspec.SiteRef, error) {
	o, over := r.overrideOf(service)
	if r.server != "" || over && o.Kind != OverrideUpstream {
		return nil, nil
	}
	var active sql.NullInt64
	var static bool
	var remote sql.NullString
	err := r.db.R.QueryRowContext(ctx, `SELECT s.static_json IS NOT NULL, s.active_deploy_id, p.server_name
		FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&static, &active, &remote)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading a static site: %w", err)
	case !static || remote.Valid:
		return nil, nil
	}
	deploy := active.Int64
	if over && o.Deploy > 0 {
		deploy = o.Deploy
	}
	if deploy == 0 {
		return nil, nil
	}
	var raw string
	err = r.db.R.QueryRowContext(ctx, `SELECT snapshot_json FROM deploys WHERE id = ? AND service_id = ?`, deploy, service).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading a static site: %w", err)
	}
	snap, err := ParseSnapshot(raw)
	if err != nil || snap.Static == nil {
		return nil, nil // one version that cannot be read must not stop the routes of the others
	}
	return &proxyspec.SiteRef{Service: service, Deploy: deploy, SPA: snap.Static.SPA}, nil
}

// ---- delete ----

// removeSite removes every folder of a site whose service is being deleted. The caller
// holds the service's lock, which every publish holds too, so none writes it again.
func (r *Runner) removeSite(ctx context.Context, service int64) error {
	var static bool
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT static_json IS NOT NULL FROM services WHERE id = ?`, service).Scan(&static)
	switch {
	case errors.Is(err, sql.ErrNoRows): // a delete run again: removing nothing is fine
	case err != nil:
		return err
	case !static:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, siteRemoveBound)
	defer cancel()
	if err := r.cfg.Ops.SiteRemove(ctx, service, 0); err != nil {
		return err
	}
	// The files are gone while the service still is there: it must not say it is published,
	// also when a later step of the delete fails.
	r.cfg.Tracker.State().SetFilesGone(service, true)
	return nil
}

// ---- resync ----

// siteRetries are the waits between tries to publish a missing folder: the first try is
// at once, and the last wait repeats while something is missing.
var siteRetries = []time.Duration{0, 30 * time.Second, 5 * time.Minute}

// sitePublisher looks after the folders of the static sites, one site at a time. Its one
// goroutine, and its timer, exist only while there is something to look at.
type sitePublisher struct {
	mu      sync.Mutex
	ctx     context.Context // of the latest connection that asked
	sweep   bool            // a full resync asked: the folders of no site, and every site
	pending map[int64]int   // the sites to look at, and how often each was asked for
	running bool
	wake    chan struct{}
}

// resyncSites looks at the folders after a full resync, beside it: it never waits for a
// publish or a removal.
func (rc *Reconciler) resyncSites(ctx context.Context) { rc.queueSites(ctx, true) }

// queueSites asks for the folders of the sites to be looked at.
func (rc *Reconciler) queueSites(ctx context.Context, sweep bool, ids ...int64) {
	ops, ok := rc.cfg.Ops.(SiteOps)
	if !ok {
		return
	}
	p := &rc.sites
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending == nil {
		p.pending, p.wake = map[int64]int{}, make(chan struct{}, 1)
	}
	p.ctx, p.sweep = ctx, p.sweep || sweep
	for _, id := range ids {
		p.pending[id]++
	}
	if !p.running {
		p.running = true
		go rc.tendSites(ops)
		return
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

type siteResult int

const (
	siteDone   siteResult = iota // nothing more to do
	siteBusy                     // a job works on it: uses up no try
	siteFailed                   // try again later
)

// tendSites is the publisher's goroutine. It ends when nothing is left, or when the latest
// connection that asked has ended; both are decided under one hold of the lock, so that
// nothing queued meanwhile is lost.
func (rc *Reconciler) tendSites(ops SiteOps) {
	p := &rc.sites
	fails := 0
	for {
		p.mu.Lock()
		ctx := p.ctx
		if ctx.Err() != nil || !p.sweep && len(p.pending) == 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		sweep := p.sweep
		p.sweep = false
		select {
		case <-p.wake: // what it told of is taken now
		default:
		}
		p.mu.Unlock()

		if sweep {
			rc.sweepSites(ctx, ops)
		}
		p.mu.Lock()
		asked := maps.Clone(p.pending)
		p.mu.Unlock()
		failed := false
		for _, id := range slices.Sorted(maps.Keys(asked)) {
			if ctx.Err() != nil {
				break
			}
			switch rc.tendSite(ctx, ops, id) {
			case siteDone:
				p.mu.Lock()
				if p.pending[id] == asked[id] { // not asked for again since
					delete(p.pending, id)
				}
				p.mu.Unlock()
			case siteFailed:
				failed = true
			}
		}

		p.mu.Lock()
		left := len(p.pending) > 0 || p.sweep
		p.mu.Unlock()
		if !left || ctx.Err() != nil {
			continue // the top of the loop decides
		}
		if failed {
			fails++
		}
		wait := siteRetries[min(max(fails, 1), len(siteRetries)-1)]
		c, stop := rc.cfg.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-c:
		}
		stop()
	}
}

// sweepSites queues every site of this server, and then removes the folders that belong to
// no static site. Nothing is removed on a read that is not complete.
func (rc *Reconciler) sweepSites(ctx context.Context, ops SiteOps) {
	sites, err := rc.staticSites(ctx)
	if err != nil {
		rc.cfg.Log.Warn("the static sites could not be read; the next resync looks again", "err", err.Error())
		return
	}
	p := &rc.sites
	p.mu.Lock()
	for id, local := range sites {
		if local {
			p.pending[id]++ // each is looked at on its own, and tried again
		}
	}
	p.mu.Unlock()
	list, err := ops.SiteList(ctx)
	if err != nil {
		rc.cfg.Log.Warn("the folders of the static sites could not be listed; folders of no site stay until the next resync", "err", agent.CleanText(err.Error(), 200))
		for id, local := range sites {
			if local {
				rc.cfg.Routes.State().SetFilesUnseen(id)
			}
		}
		return
	}
	// The rows again, after the list: what has a folder by now has its row.
	if sites, err = rc.staticSites(ctx); err != nil {
		rc.cfg.Log.Warn("the static sites could not be read; the next resync looks again", "err", err.Error())
		return
	}
	// Plan 0054: the folder of a site added after the restored backup stays.
	marks, err := statebackup.ReadMarks(ctx, rc.cfg.DB.R)
	if err != nil {
		rc.cfg.Log.Warn("the marks of a restore could not be read; no site folder is removed", "err", err.Error())
		return
	}
	for _, s := range list.Sites {
		if _, static := sites[s.Service]; !static && !list.Truncated && s.Service > 0 {
			if s.Service <= marks.Service {
				var known bool
				if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ?)`, s.Service).Scan(&known); err != nil || !known {
					continue
				}
			}
			if err := ops.SiteRemove(ctx, s.Service, 0); err != nil {
				rc.cfg.Log.Warn("the folders of no static site could not be removed", "service", s.Service, "err", agent.CleanText(err.Error(), 200))
			}
		}
	}
}

// staticSites are the static sites, each with whether it is this server's.
func (rc *Reconciler) staticSites(ctx context.Context) (map[int64]bool, error) {
	rs, err := rc.cfg.DB.R.QueryContext(ctx, `SELECT s.id, p.server_name IS NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE s.static_json IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	sites := map[int64]bool{}
	for rs.Next() {
		var id int64
		var local bool
		if err := rs.Scan(&id, &local); err != nil {
			return nil, err
		}
		sites[id] = local
	}
	return sites, rs.Err()
}

// liveSite is the live deploy of a static site of this server, 0 before the first; ok is
// false for what is no such site.
func (rc *Reconciler) liveSite(ctx context.Context, service int64) (deploy int64, attention string, ok bool, err error) {
	err = rc.cfg.DB.R.QueryRowContext(ctx, `SELECT COALESCE(s.active_deploy_id, 0), COALESCE(s.needs_attention, '')
		FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.id = ? AND s.static_json IS NOT NULL AND p.server_name IS NULL`, service).Scan(&deploy, &attention)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	return deploy, attention, err == nil, err
}

// tendSite looks at one site: whether its live folder is there, and, under the service's
// lock and with no job at work, removes the other folders and publishes a missing one again.
func (rc *Reconciler) tendSite(ctx context.Context, ops SiteOps, service int64) siteResult {
	state := rc.cfg.Routes.State()
	unlock, locked := rc.cfg.Locks.TryLock(service)
	if locked {
		defer unlock()
	}
	p := &pass{rc: rc, ctx: ctx}
	busy := !locked
	if locked {
		job, err := p.runningJob(service)
		busy = err != nil || job.running
	}
	// The row first, the folders after: what was committed by then has its folder.
	active, attention, ok, err := rc.liveSite(ctx, service)
	if err != nil {
		return siteFailed
	}
	if !ok {
		state.SetFilesGone(service, false)
		return siteDone
	}
	list, err := ops.SiteList(ctx)
	if err != nil {
		rc.cfg.Log.Warn("the folders of a site could not be listed", "service", service, "err", agent.CleanText(err.Error(), 200))
		state.SetFilesUnseen(service)
		return siteFailed
	}
	present := active > 0 && hasFolder(list, service, active)
	missing := active > 0 && !present
	if busy {
		if missing && !list.Truncated {
			state.SetFilesGone(service, true)
		}
		if missing {
			return siteBusy
		}
		state.SetFilesGone(service, false)
		return siteDone
	}
	// Only once the proxy has the latest list: until then it may name an older folder.
	if rc.cfg.Routes.Ready() && !rc.cfg.Routes.Stale() {
		if err := removeFolders(ctx, ops, list, service, []int64{active}); err != nil {
			rc.cfg.Log.Warn("the older folders of a site could not be removed", "service", service, "err", agent.CleanText(err.Error(), 200))
		}
	}
	if !missing {
		state.SetFilesGone(service, false)
		if present {
			p.raiseUnknownSafe(service, active)
		}
		return siteDone
	}
	if !list.Truncated {
		state.SetFilesGone(service, true)
	}
	if attention == AttentionDeleteInterrupted || state.DeleteFailed(service) {
		return siteDone // a delete was asked for: it is not written again
	}
	return rc.publishAgain(ctx, ops, service, active)
}

// publishAgain publishes the live folder of one site from its image. The caller holds the
// service's lock, so that no deploy or delete runs beside it.
func (rc *Reconciler) publishAgain(ctx context.Context, ops SiteOps, service, deploy int64) siteResult {
	state := rc.cfg.Routes.State()
	var image sql.NullString
	var raw string
	if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT image_id, snapshot_json FROM deploys WHERE id = ? AND service_id = ?`, deploy, service).Scan(&image, &raw); err != nil {
		return siteFailed
	}
	snap, err := ParseSnapshot(raw)
	if err != nil || snap.Static == nil || !image.Valid {
		state.SetFilesGone(service, true)
		return siteDone
	}
	res, err := ops.SitePut(ctx, agentops.SitePutArgs{Service: service, Deploy: deploy, ImageID: image.String, Dir: siteImageDir(*snap.Static)})
	switch {
	case agentops.IsCode(err, agent.CodeNotFound):
		rc.cfg.Log.Warn("a static site cannot be published again: its image is gone; redeploy it", "service", service)
		state.SetFilesGone(service, true)
		return siteDone
	case err != nil:
		rc.cfg.Log.Warn("a static site could not be published again", "service", service, "err", agent.CleanText(err.Error(), 200))
		state.SetFilesGone(service, true)
		return siteFailed
	case !res.Index:
		state.SetFilesGone(service, true)
		return siteDone
	}
	state.SetFilesGone(service, false)
	(&pass{rc: rc, ctx: ctx}).raiseUnknownSafe(service, deploy)
	return siteDone
}
