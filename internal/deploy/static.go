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

// AttentionSiteMissing: the live version's folder is gone and could not be published
// again yet. The service is not shown as published while it is set.
const AttentionSiteMissing = "site_files_missing"

// ServicePublished is the state of a static site whose live folder is there.
const ServicePublished = "published"

// The refusals of a static site.
const (
	staticRemoteMessage  = "a static site runs on this server only"
	staticShapeMessage   = "a static site has no container, so no health check or deploy strategy"
	staticCommandMessage = "a folder of ready files has no program to run: remove the command before and after the deploy"
	staticSourceMessage  = "set static.dir to a folder of the image first (services.set_static): it names a folder of the repository"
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
		return actions.InvalidInput("a folder of ready files needs no dockerfile and no context_dir: static.dir names the folder")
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
	folder := false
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
		if in.Dir != nil {
			spec.Dir = *in.Dir
		}
		if in.SPA != nil {
			spec.SPA = *in.SPA
		}
		if folder = folderSite(spec); folder {
			git, err := hasGit(ctx, tx, cur.id)
			if err != nil {
				return err
			}
			if !git {
				return actions.InvalidInput("%v", spec.Validate())
			}
		}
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
	if folder {
		notice = "Saved. Start a build to use it."
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: notice}, nil
}

// markStaticFolder keeps git_sources.static_folder in step with the form of static.dir: a
// relative folder is built without a Dockerfile.
func markStaticFolder(ctx context.Context, tx *sql.Tx, service int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE git_sources SET static_folder = COALESCE((SELECT substr(json_extract(static_json, '$.dir'), 1, 1) <> '/'
		FROM services WHERE id = ?1), 0) WHERE service_id = ?1`, service)
	return err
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
	// A second attempt must not take what an earlier one left for the image's content.
	err := rn.r.cfg.Ops.SiteRemove(sctx, rn.svc.id, rn.deploy)
	var res agentops.SitePutResult
	if err == nil {
		*extracted = true
		pausePoint("extract:before")
		res, err = rn.r.cfg.Ops.SitePut(sctx, agentops.SitePutArgs{Service: rn.svc.id, Deploy: rn.deploy, ImageID: rn.imageID, Dir: siteImageDir(*rn.snap.Static)})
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
	warned := len(rn.warnings)
	if f := rn.commit(ctx); f != nil {
		return f
	}
	confirmed := len(rn.warnings) == warned // the commit warns when the proxy did not confirm
	pausePoint("commit:after")

	rn.soft("the attention flag", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, rn.svc.id, AttentionSiteMissing)
		return err
	})
	if rn.svc.hasActive {
		pausePoint("stop_old:before")
		rn.soft("the stop_old stage", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'running', started_at = ? WHERE deploy_id = ? AND stage = ?`, rn.now(), rn.deploy, StageStopOld)
			return err
		})
		detail := "the older folders are kept: the proxy did not confirm the final routes"
		if confirmed {
			detail = rn.dropOldFolders(ctx)
		}
		rn.softStage(StageStopOld, StageOK, detail)
	}
	rn.after(ctx)
	return nil
}

// dropOldFolders keeps the live folder and the one it replaced, and removes the others.
func (rn *run) dropOldFolders(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, siteRemoveBound)
	defer cancel()
	list, err := rn.r.cfg.Ops.SiteList(ctx)
	if err == nil {
		err = removeFolders(ctx, rn.r.cfg.Ops, list, rn.svc.id, []int64{rn.deploy, rn.svc.activeDeploy})
	}
	if err != nil {
		rn.r.cfg.Log.Warn("the older folders of a site could not be removed", "deploy", rn.deploy, "err", err.Error())
		return "an older folder could not be removed; the next resync removes it"
	}
	return "the previous version's files are kept, older ones are removed"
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
	info, err := rn.r.cfg.Ops.ImageInspect(ctx, rn.imageID, true)
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "Docker could not inspect the image: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
	}
	if _, err := policy.CheckImage(policy.ImageFacts{LabelKeys: info.ReservedLabelKeys, Volumes: info.Volumes, ExposedPorts: info.ExposedPorts}); err != nil {
		return &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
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
	return r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = ? AND static_json IS NOT NULL AND needs_attention IS NULL`,
			AttentionSiteMissing, service)
		return err
	})
}

// ---- resync ----

// siteRetries are the waits before each try to publish a missing folder again.
var siteRetries = []time.Duration{0, 30 * time.Second, 5 * time.Minute}

// sitePublisher is the one publisher of missing folders: it exists only while there are some.
type sitePublisher struct {
	mu      sync.Mutex
	pending map[int64]bool
	running bool
}

type siteRow struct {
	static, local bool
	active        int64
}

// resyncSites looks at the folders after a resync: those of no service and those of
// versions that are no longer kept are removed, and a live folder that is missing is
// queued to be published again. Nothing is removed on a read that is not complete.
func (rc *Reconciler) resyncSites(ctx context.Context) {
	ops, ok := rc.cfg.Ops.(SiteOps)
	if !ok {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, siteRemoveBound)
	defer cancel()
	list, err := ops.SiteList(lctx)
	if err != nil {
		rc.cfg.Log.Warn("the folders of the static sites could not be listed; the next resync looks again", "err", agent.CleanText(err.Error(), 200))
		return
	}
	rows, err := rc.siteRows(lctx)
	if err != nil {
		rc.cfg.Log.Warn("the static sites could not be read; the next resync looks again", "err", err.Error())
		return
	}
	for _, s := range list.Sites {
		if _, there := rows[s.Service]; !there && !list.Truncated && s.Service > 0 {
			if err := ops.SiteRemove(lctx, s.Service, 0); err != nil {
				rc.cfg.Log.Warn("the folders of a deleted site could not be removed", "service", s.Service, "err", agent.CleanText(err.Error(), 200))
			}
		}
	}
	var missing []int64
	for id, row := range rows {
		if row.static && row.local && rc.checkSite(lctx, ops, list, id, row.active) {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return
	}
	p := &rc.sites
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending == nil {
		p.pending = map[int64]bool{}
	}
	for _, id := range missing {
		p.pending[id] = true
	}
	if !p.running {
		p.running = true
		go rc.publishMissing(ctx, ops)
	}
}

func (rc *Reconciler) siteRows(ctx context.Context) (map[int64]siteRow, error) {
	rs, err := rc.cfg.DB.R.QueryContext(ctx, `SELECT s.id, s.static_json IS NOT NULL, p.server_name IS NULL, COALESCE(s.active_deploy_id, 0)
		FROM services s JOIN projects p ON p.id = s.project_id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[int64]siteRow{}
	for rs.Next() {
		var id int64
		var row siteRow
		if err := rs.Scan(&id, &row.static, &row.local, &row.active); err != nil {
			return nil, err
		}
		out[id] = row
	}
	return out, rs.Err()
}

// checkSite cleans one site's folders under its lock and reports whether the live one has
// to be published again. A site that a job works on is left to that job.
func (rc *Reconciler) checkSite(ctx context.Context, ops SiteOps, list agentops.SiteListResult, service, active int64) bool {
	unlock, ok := rc.cfg.Locks.TryLock(service)
	if !ok {
		return false
	}
	defer unlock()
	p := &pass{rc: rc, ctx: ctx}
	if busy, err := p.runningJob(service); err != nil || busy.running {
		return false
	}
	keep, err := rc.keptFolders(ctx, service)
	if err == nil {
		err = removeFolders(ctx, ops, list, service, keep)
	}
	if err != nil {
		rc.cfg.Log.Warn("the older folders of a site could not be removed", "service", service, "err", agent.CleanText(err.Error(), 200))
	}
	switch {
	case active < 1 || rc.cfg.Routes.State().DeleteFailed(service):
		return false
	case hasFolder(list, service, active):
		rc.siteFlag(ctx, service, false)
		p.raiseUnknownSafe(service, active)
		return false
	case !list.Truncated:
		rc.siteFlag(ctx, service, true)
	}
	return true
}

// keptFolders are the deploys whose folders stay: the live one, the one live before it, and
// any that is queued or running. It reads the live one itself, under the service's lock.
func (rc *Reconciler) keptFolders(ctx context.Context, service int64) ([]int64, error) {
	rs, err := rc.cfg.DB.R.QueryContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?1 AND active_deploy_id IS NOT NULL
		UNION SELECT id FROM (SELECT d.id FROM deploys d JOIN services s ON s.id = d.service_id
			WHERE d.service_id = ?1 AND d.committed_at IS NOT NULL AND d.id IS NOT s.active_deploy_id ORDER BY d.committed_at DESC, d.id DESC LIMIT 1)
		UNION SELECT id FROM deploys WHERE service_id = ?1 AND status IN ('queued', 'running')`, service)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []int64
	for rs.Next() {
		var id int64
		if err := rs.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rs.Err()
}

// siteFlag sets or clears AttentionSiteMissing, never over another reason.
func (rc *Reconciler) siteFlag(ctx context.Context, service int64, missing bool) {
	q := `UPDATE services SET needs_attention = NULL WHERE id = ?1 AND needs_attention = ?2`
	if missing {
		q = `UPDATE services SET needs_attention = ?2 WHERE id = ?1 AND needs_attention IS NULL`
	}
	var one int
	look := `SELECT 1 FROM services WHERE id = ?1 AND needs_attention = ?2`
	if missing {
		look = `SELECT 1 FROM services WHERE id = ?1 AND needs_attention IS NULL AND ?2 <> ''`
	}
	if err := rc.cfg.DB.R.QueryRowContext(ctx, look, service, AttentionSiteMissing).Scan(&one); err != nil {
		return // nothing to change, so nothing is written
	}
	if err := rc.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, q, service, AttentionSiteMissing)
		return err
	}); err != nil {
		rc.cfg.Log.Warn("a site's attention flag could not be written", "service", service, "err", err.Error())
	}
}

// publishMissing publishes the queued sites one at a time, with a few tries further apart,
// and ends. What is still missing then keeps its flag: the next resync, or a redeploy,
// tries again.
func (rc *Reconciler) publishMissing(ctx context.Context, ops SiteOps) {
	p := &rc.sites
	defer func() {
		p.mu.Lock()
		p.running, p.pending = false, nil
		p.mu.Unlock()
	}()
	for _, wait := range siteRetries {
		if wait > 0 {
			c, stop := rc.cfg.NewTimer(wait)
			select {
			case <-ctx.Done():
				stop()
				return
			case <-c:
			}
		}
		p.mu.Lock()
		ids := make([]int64, 0, len(p.pending))
		for id := range p.pending {
			ids = append(ids, id)
		}
		p.mu.Unlock()
		slices.Sort(ids)
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			if rc.publishAgain(ctx, ops, id) {
				p.mu.Lock()
				delete(p.pending, id)
				p.mu.Unlock()
			}
		}
		p.mu.Lock()
		left := len(p.pending)
		p.mu.Unlock()
		if left == 0 {
			return
		}
	}
}

// publishAgain publishes the live folder of one site from its image, under the service's
// lock, so that no deploy or delete runs beside it. It reports that there is nothing more
// to try.
func (rc *Reconciler) publishAgain(ctx context.Context, ops SiteOps, service int64) bool {
	unlock, ok := rc.cfg.Locks.TryLock(service)
	if !ok {
		return false
	}
	defer unlock()
	if rc.cfg.Routes.State().DeleteFailed(service) {
		return true // its delete is finishing
	}
	p := &pass{rc: rc, ctx: ctx}
	if busy, err := p.runningJob(service); err != nil || busy.running {
		return false
	}
	var deploy int64
	var image sql.NullString
	var raw string
	err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT d.id, d.image_id, d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id
		WHERE s.id = ? AND s.static_json IS NOT NULL AND ifnull(s.needs_attention, '') <> ?`, service, AttentionDeleteInterrupted).Scan(&deploy, &image, &raw)
	if err != nil {
		return errors.Is(err, sql.ErrNoRows) // deleted meanwhile
	}
	snap, err := ParseSnapshot(raw)
	if err != nil || snap.Static == nil || !image.Valid {
		rc.siteFlag(ctx, service, true)
		return true
	}
	res, err := ops.SitePut(ctx, agentops.SitePutArgs{Service: service, Deploy: deploy, ImageID: image.String, Dir: siteImageDir(*snap.Static)})
	switch {
	case agentops.IsCode(err, agent.CodeNotFound):
		rc.cfg.Log.Warn("a static site cannot be published again: its image is gone; redeploy it", "service", service)
		rc.siteFlag(ctx, service, true)
		return true
	case err != nil:
		rc.cfg.Log.Warn("a static site could not be published again", "service", service, "err", agent.CleanText(err.Error(), 200))
		rc.siteFlag(ctx, service, true)
		return false
	case !res.Index:
		rc.siteFlag(ctx, service, true)
		return true
	}
	rc.siteFlag(ctx, service, false)
	p.raiseUnknownSafe(service, deploy)
	return true
}
