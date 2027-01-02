package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// The build job (plan 0007): jobs.run_build, invoked by the job runner as the actor
// that queued it. It builds the image, stores the redacted log, and on success
// queues a deploy pinned to the built image id.

// RunBuildIn is the input of jobs.run_build. Service is the target (so a webhook
// actor's binding is checked at run time too); the runner fills it from the build.
type RunBuildIn struct {
	Job     int64  `json:"job"`
	Service string `json:"service"`
	// preview is set by the preview path only: the deploy that follows is queued on it.
	preview *jobs.PreviewStep
}

// Validate implements actions.Validator.
func (in RunBuildIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be 1 or more")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// RunBuildOut is the output of jobs.run_build.
type RunBuildOut struct {
	Build  int    `json:"build"`
	Status string `json:"status"`
	Deploy int    `json:"deploy,omitempty"`
}

// Run is the jobs.RunFunc for build jobs.
func (e *BuildEngine) Run(ctx context.Context, j jobs.Job) error {
	const action = "jobs.run_build"
	if e.Inv == nil || e.Refresh == nil {
		return errors.New("builds are not wired on this server")
	}
	var p struct {
		Build int64 `json:"build"`
		// What follows the build; runBuild reads it at the end. A preview's job never comes
		// here (Runner.runSystemPreview).
		Next *jobs.BuildNext `json:"next,omitempty"`
	}
	if err := agent.DecodeArgs(j.Payload, &p); err != nil || p.Build < 1 {
		return errors.New("the build job has no build")
	}
	var project, name string
	err := e.DB.R.QueryRowContext(ctx, `SELECT pr.name, s.name FROM builds b JOIN services s ON s.id = b.service_id JOIN projects pr ON pr.id = s.project_id
		WHERE b.id = ? AND b.job_id = ?`, p.Build, j.ID).Scan(&project, &name)
	if err != nil {
		return errors.New("the build no longer exists")
	}
	in, _ := json.Marshal(RunBuildIn{Job: j.ID, Service: project + "/" + name})
	reqID := jobs.RequestID(j.ID, j.Attempt)
	rebuilt, err := j.RebuildActor(e.Inv)
	if err != nil {
		e.Log.Warn("a build job's actor could not be rebuilt; the job does not run", "job", j.ID, "actor_kind", j.Actor.Kind)
		if aerr := e.Inv.RecordDenied(ctx, actions.Actor{}, action, in, "the job's stored actor is not valid", reqID); aerr != nil {
			e.Log.Error("the refusal could not be audited", "job", j.ID, "err", aerr.Error())
		}
		return fmt.Errorf("%w: the job's stored actor is not valid", actions.ErrDenied)
	}
	actor, err := e.Refresh.RefreshJobActor(ctx, rebuilt, j.EnqueuedAt)
	if err != nil {
		if errors.Is(err, actions.ErrDenied) {
			e.Log.Warn("a queued build was refused at run time: its actor may no longer run it", "job", j.ID, "actor_kind", j.Actor.Kind)
			if aerr := e.Inv.RecordDenied(ctx, rebuilt, action, in, agent.CleanText(err.Error(), 240), reqID); aerr != nil {
				e.Log.Error("the refusal could not be audited", "job", j.ID, "err", aerr.Error())
			}
		}
		return err
	}
	_, err = e.Inv.InvokeAs(ctx, actor, action, in, actions.Options{RequestID: reqID})
	return err
}

// buildRow is what the run reads of its build.
type buildRow struct {
	id, service              int64
	number                   int
	status, ref, commit      string
	statusRepo               string
	statusInst               int64
	statusProvider           string
	project, name, imageHint string
	source                   string // git | upload
	uploadID, uploadSum      string
	uploadSize               int64
	// What serverdock.toml gave the build: the row it is kept in, 0 for none.
	configID int64
	// The folder of the repository a static site's build publishes: the source's, or the file's.
	folder string
	// Where the app runs, and so where its image goes.
	server Server
	// The build runs on a builder server: what it says of a failure stays in the panel.
	remoteBuilder bool
	// ServerDock started it after a restart (plan 0066).
	caughtUp bool
}

func (e *BuildEngine) runBuild(ctx context.Context, c actions.Call, in RunBuildIn) (RunBuildOut, error) {
	if e.Builder == nil || e.svc == nil {
		return RunBuildOut{}, errors.New("builds are not wired on this server")
	}
	var b buildRow
	var commit, repo, provider sql.NullString
	var inst sql.NullInt64
	var server sql.NullString
	err := e.DB.R.QueryRowContext(ctx, `SELECT b.id, b.service_id, b.number, b.status, b.ref, b.commit_sha, b.status_repo, b.status_installation, b.status_provider, pr.name, s.name,
		b.source, ifnull(b.upload_id, ''), ifnull(b.upload_sha256, ''), ifnull(b.upload_bytes, 0), pr.server_name, b.caught_up
		FROM builds b JOIN services s ON s.id = b.service_id JOIN projects pr ON pr.id = s.project_id WHERE b.job_id = ?`, in.Job).
		Scan(&b.id, &b.service, &b.number, &b.status, &b.ref, &commit, &repo, &inst, &provider, &b.project, &b.name, &b.source, &b.uploadID, &b.uploadSum, &b.uploadSize, &server, &b.caughtUp)
	if err != nil {
		return RunBuildOut{}, errors.New("the build could not be read")
	}
	if b.project+"/"+b.name != in.Service {
		return RunBuildOut{}, fmt.Errorf("%w: the build is not of the service named", actions.ErrDenied)
	}
	b.commit, b.statusRepo, b.statusInst = commit.String, repo.String, inst.Int64
	b.statusProvider = provider.String
	b.server = OfProject(server.String, server.Valid)
	// Whether the queued build already named its commit (and so already sent a status).
	known := b.commit != ""
	if b.status != "queued" && b.status != "running" {
		return RunBuildOut{Build: b.number, Status: b.status}, nil
	}
	log := build.NewLogBuffer(nil)
	left := "" // what the builder says may still run after a stopped build
	fail := func(code, msg string) (RunBuildOut, error) {
		// Nobody cancelled a build that the job's own limit stopped.
		if code == build.CodeCancelled && errors.Is(context.Cause(ctx), jobs.ErrJobTimeout) {
			code, msg = build.CodeTimeout, "the build was stopped: it ran past its job's time limit"+left
		}
		status := "failed"
		if code == build.CodeCancelled {
			status = "cancelled"
			if cc := (jobs.CancelCause{}); errors.As(context.Cause(ctx), &cc) && cc.Reason == jobs.ReasonSuperseded {
				status, msg = "superseded", "superseded by a newer build"+left
			}
		}
		if code == build.CodePrecheck {
			msg = sentence(msg)
		}
		msg = agent.CleanText(log.Redact(msg), 480)
		e.finish(b, status, code, msg, log)
		if b.statusRepo != "" {
			state := "failure"
			if status != "failed" {
				state = "error"
			}
			text := publicStatus(code, msg)
			if b.remoteBuilder {
				text = builderStatus(code)
			}
			e.report(b, state, text)
		}
		if code == build.CodeCancelled {
			return RunBuildOut{Build: b.number, Status: status}, ctx.Err()
		}
		return RunBuildOut{Build: b.number, Status: status}, errors.New(msg)
	}
	failWith := func(err error) (RunBuildOut, error) {
		var f *build.Failure
		if errors.As(err, &f) {
			return fail(f.Code, f.Msg)
		}
		return fail(build.CodeBuild, err.Error())
	}
	// Before the source is read: without the hook, a preview's build would run with the
	// ordinary git token, cache and secrets.
	if in.preview != nil && (e.Preview == nil || e.Preview.BeforeBuild == nil) {
		return fail(build.CodeBuild, "previews are not wired on this server")
	}
	var g gitRow
	var ok bool
	var gitErr error
	if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// The source is read and recorded in one transaction: the record is what gets built,
		// whatever is saved while the build runs.
		g, ok, gitErr = loadGit(ctx, tx, b.service)
		var repo, dockerfile, dir any
		method := build.MethodDockerfile
		if ok && gitErr == nil && b.source != "upload" && g.method == build.MethodRailpack {
			method = build.MethodRailpack
		}
		// An upload records no repository: it is never shown to be the same program as another.
		if ok && gitErr == nil && b.source != "upload" {
			repo, dockerfile, dir = g.repoURL, g.dockerfile, g.contextDir
			if g.folder != "" { // ServerDock's own Dockerfile
				dockerfile, dir = nil, g.folder
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE builds SET status = 'running', started_at = COALESCE(started_at, ?), stage = ?, source_repo = ?, source_dockerfile = ?, source_dir = ?, method = ? WHERE id = ? AND status IN ('queued', 'running')`,
			e.stamp(), build.StageBuilder, repo, dockerfile, dir, string(method), b.id)
		return err
	}); err != nil {
		return RunBuildOut{}, errors.New("the build could not be recorded")
	}
	if gitErr != nil {
		return fail(build.CodeBuild, "the git source could not be read")
	}
	upload := b.source == "upload"
	var req build.Request
	if upload {
		// An upload keeps the Git source's Dockerfile and folder, where there is one.
		if e.Uploads == nil {
			return fail(build.CodeSourceGone, "uploads are not available on this server")
		}
		src, err := e.Uploads.Source(ctx, b.service, b.uploadID, b.uploadSum, b.uploadSize)
		if err != nil {
			return fail(build.CodeSourceGone, "the uploaded files are gone; run serverdock up again")
		}
		req = build.Request{Source: src, Dockerfile: cmp.Or(g.dockerfile, "Dockerfile"), ContextDir: g.contextDir, Tag: build.ImageTag(b.service, b.number)}
	} else {
		if !ok {
			return fail(build.CodeSourceGone, "the service no longer builds from git")
		}
		repoURL, err := build.ParseRepoURL(g.repoURL)
		if err != nil {
			return fail(build.CodeBuild, "the saved repository URL is not valid any more")
		}
		req = build.Request{Repo: repoURL, Ref: g.branch, Commit: b.commit, Dockerfile: g.dockerfile, ContextDir: g.contextDir, Folder: g.folder, Tag: build.ImageTag(b.service, b.number)}
		if g.method == build.MethodRailpack {
			req.Method, req.SecretsMAC = g.method, e.secretsMAC
		}
		b.folder = g.folder
		var noToken bool
		if p := e.Preview; p != nil && p.NoGitCredential != nil {
			if noToken, err = p.NoGitCredential(ctx, b.service); err != nil {
				return fail(build.CodeBuild, "the preview of this build could not be read")
			}
		}
		switch {
		case noToken:
		case g.kind == "github":
			if e.GitHub == nil {
				return fail(build.CodeBuild, "the GitHub App is not available on this server")
			}
			tok, err := e.GitHub.Token(ctx, g.installation.Int64, g.githubRepo.String)
			if err != nil {
				return fail(build.CodeBuild, "a GitHub installation token could not be obtained (is the app still installed on the repository?)")
			}
			req.Username, req.Token = "x-access-token", tok
		case g.credentialID.Valid:
			user, tok, err := e.gitToken(ctx, g.credentialID.Int64)
			if err != nil {
				var ue *actions.UserError
				if errors.As(err, &ue) {
					return fail(build.CodeTokenLost, ue.Msg)
				}
				return fail(build.CodeTokenLost, "the git token could not be read")
			}
			req.Username, req.Token = user, tok
		}
	}
	// serverdock.toml is read when the service's switch is on. Without a Git source an upload
	// always reads it.
	if g.configPath.Valid || upload && !ok {
		req.Config = &build.ConfigStep{
			Path: cmp.Or(g.configPath.String, path.Join(g.contextDir, appconfig.FileName)),
			Use: func(data []byte, found bool, q *build.Request) error {
				if !found {
					e.notePort(ctx, b, 0)
					return e.ownPort(ctx, b.service)
				}
				return e.useConfig(ctx, &b, data, q)
			},
		}
	}
	if req.Config == nil {
		if err := e.ownPort(ctx, b.service); err != nil {
			return fail(build.CodeConfig, err.Error())
		}
	}
	if p := e.Preview; p != nil && p.BeforeBuild != nil {
		if err := p.BeforeBuild(ctx, b.service, &req); err != nil {
			return fail(build.CodeBuild, err.Error())
		}
	}
	log = build.NewLogBuffer(req.Secrets())
	e.live.Store(b.id, log)
	defer e.live.Delete(b.id)
	if b.caughtUp {
		log.Line("== " + CaughtUpLabel)
	}
	if req.Config == nil {
		e.notePort(ctx, b, 0)
	}
	var ask func(context.Context) error // nil: an ordinary build
	if next, err := e.buildNext(ctx, in.Job); err != nil {
		return fail(build.CodePrecheck, "what follows this build could not be read")
	} else if next != nil && e.BeforeBuild[next.Kind] != nil {
		ask = func(ctx context.Context) error { return e.BeforeBuild[next.Kind](ctx, *next) }
		if err := ask(ctx); err != nil {
			return fail(build.CodePrecheck, err.Error())
		}
	}
	// Nothing is built whose image could not be sent, or for which there is no place.
	arch := runtime.GOARCH
	if !b.server.Local {
		var err error
		if arch, err = e.checkTarget(ctx, b.server); err != nil {
			return failWith(err)
		}
		if upload {
			log.Line("== A folder you send is built on this server.")
		}
		req.Sink = e.sendSink(b.server, req.Tag, log, ask)
	}
	builder, err := e.place(ctx, b.server, arch, upload, req.Preview)
	if err != nil {
		return failWith(err)
	}
	if b.statusRepo != "" {
		e.report(b, commitstatus.Running, "Building on ServerDock")
	}
	run := e.Builder.Run
	if !builder.Local {
		log.Line("== building on the builder server " + builder.Name)
		// An upload is built here whatever was chosen.
		if req.Source == nil {
			b.remoteBuilder = true
			// The lasting record of which server made this image, should it turn out bad.
			if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE builds SET builder_name = ? WHERE id = ?`, builder.Name, b.id)
				return err
			}); err != nil {
				return fail(build.CodeBuilder, "where the build runs could not be recorded")
			}
		}
		run = func(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
			return e.runOn(ctx, builder, req, log, onStage)
		}
	}
	res, err := run(ctx, req, log, func(stage string) {
		_ = e.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE builds SET stage = ? WHERE id = ? AND status = 'running'`, stage, b.id)
			return err
		})
	})
	req.Token = ""
	if b.commit == "" {
		// A manual build names a branch: keep the commit BuildKit resolved it to (also
		// when the build then failed), so the builds table shows what was built.
		sha := res.Commit
		if sha == "" {
			sha = log.Commit()
		}
		if build.ValidCommit(sha) == nil {
			b.commit = sha
			wctx := context.WithoutCancel(ctx)
			_ = e.DB.WriteTx(wctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(wctx, `UPDATE builds SET commit_sha = ? WHERE id = ? AND commit_sha IS NULL`, sha, b.id)
				return err
			})
		}
	}
	if err != nil {
		var bf *build.Failure
		if errors.As(err, &bf) {
			left = bf.Left
			msg := bf.Msg
			// A recorded commit may have left the repository since: the failure names it.
			if next, nerr := e.buildNext(context.WithoutCancel(ctx), in.Job); nerr == nil && next != nil && bf.Code == build.CodeBuild && len(b.commit) >= 12 {
				msg = "the recorded commit " + b.commit[:12] + " was not built (is it still in the repository?): " + msg
			}
			return fail(bf.Code, msg)
		}
		if ctx.Err() != nil {
			return fail(build.CodeCancelled, "the build was stopped")
		}
		return fail(build.CodeBuild, agent.CleanText(err.Error(), 300))
	}
	if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE builds SET image_tag = ?, image_id = ?, stage = ? WHERE id = ?`, res.Tag, res.ImageID, build.StageDeploy, b.id); err != nil {
			return err
		}
		// ServerDock built this image: record it as its own now, not only when a deploy
		// takes it, so one whose deploy is superseded, cancelled or never queued is still
		// cleaned up. Until that deploy runs, the busy rule (the build and deploy jobs
		// hold service:<id>) keeps cleanup away from it (plan 0026 D).
		// An image on another server is in that agent's own list, not in this one.
		if b.server.Local && strings.HasPrefix(res.ImageID, "sha256:") {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO managed_images(image_id, ref, first_seen) VALUES (?, ?, ?)`, res.ImageID, res.Tag, e.now().Unix())
			return err
		}
		return nil
	}); err != nil {
		return fail(build.CodeBuild, "the built image could not be recorded")
	}
	// Whatever else was to follow the build must never turn into an ordinary deploy.
	if next, err := e.buildNext(ctx, in.Job); err != nil {
		return fail(build.CodeDeployNotQueued, "the image was built, but what follows it could not be read")
	} else if next != nil && next.Kind != NextDeploy {
		if err := e.followUp(b, *next, res, log); errors.Is(err, errStopped) {
			return fail(build.CodeCancelled, "the build was stopped")
		} else if err != nil {
			e.Log.Warn("what follows a build could not be queued", "build", b.id, "err", agent.CleanText(err.Error(), 200))
			// A refusal says why (a server that is not the confirmed one, say).
			return fail(build.CodeDeployNotQueued, shownConfig(err, errors.New("the image was built, but what follows this build could not be queued")).Error())
		}
		return RunBuildOut{Build: b.number, Status: "succeeded"}, nil
	}
	log.Line("== queuing the deploy of " + res.Tag)
	from := builtFrom{config: b.configID, upload: b.source == "upload", folder: b.folder, preview: in.preview, job: in.Job}
	if b.caughtUp {
		from.caughtUp = b.ref
	}
	dep, depID, err := e.svc.queueBuilt(ctx, c, b.service, res.Tag, res.ImageID, b.commit, from)
	if err != nil {
		msg := "the image was built but its deploy could not be queued"
		var ue *actions.UserError
		var de *actions.DeniedError
		switch {
		case errors.Is(err, errChosenAnother):
			msg = chosenAnother
		case errors.As(err, &ue):
			msg += ": " + ue.Msg
		case errors.As(err, &de):
			msg += ": " + de.Reason
		}
		if le := (*jobs.LockedError)(nil); errors.As(err, &le) && c.Actor.Kind() == actions.KindWebhook {
			e.noteLockedBuild(ctx, b, in.Service)
		}
		return fail(build.CodeDeployNotQueued, msg)
	}
	e.finishOK(b, depID, log)
	// GitLab refuses to set a status to the state it already has.
	if b.statusRepo != "" && (!known || b.statusProvider != webhook.ProviderGitLab) {
		e.report(b, commitstatus.Running, fmt.Sprintf("Built; deploying (#%d)", dep.Deploy))
	}
	return RunBuildOut{Build: b.number, Status: "succeeded", Deploy: dep.Deploy}, nil
}

// noteLockedBuild notes the commit of a push whose build ran when the service was locked, so
// that the page names it and not an older one. A push that came after it keeps its note.
func (e *BuildEngine) noteLockedBuild(ctx context.Context, b buildRow, service string) {
	var newer bool
	err := e.DB.R.QueryRowContext(ctx, `SELECT COALESCE(s.refused_push_at >= b.created_at, 0) FROM builds b JOIN services s ON s.id = b.service_id WHERE b.id = ?`, b.id).Scan(&newer)
	if err == nil && !newer {
		err = NoteRefusedPush(ctx, e.DB, service, b.commit, e.now())
	}
	if err != nil {
		e.Log.Warn("the push that a lock refused could not be noted", "build", b.id, "err", agent.CleanText(err.Error(), 200))
	}
}

// sweepUploads removes the files of uploads that no queued or running build names.
func (e *BuildEngine) sweepUploads() {
	s, ok := e.Uploads.(interface{ Sweep(context.Context) error })
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.Sweep(ctx); err != nil {
		e.Log.Warn("the old uploads could not be swept", "err", err.Error())
	}
}

// publicStatus is the text of a failed build's commit status, which anyone may read on a
// public repository. What a delivery or a builder says names servers and their disks, so only
// a fixed text of it leaves the panel.
func publicStatus(code, msg string) string {
	switch code {
	case build.CodeLoad, build.CodeTransfer:
		return "The image could not be delivered"
	case build.CodeDiskFull: // while the build ran, or while its image was delivered
		return "The disk is full"
	case build.CodeBuilder, build.CodeBuilderOffline:
		return "The builder could not run the build"
	}
	return statusText(msg)
}

// builderStatus is publicStatus for a build on a builder server, whose own words never leave
// the panel: a fixed text for each code.
func builderStatus(code string) string {
	switch code {
	case build.CodeLoad, build.CodeTransfer, build.CodeDiskFull, build.CodeBuilder, build.CodeBuilderOffline:
		return publicStatus(code, "")
	case build.CodePrecheck:
		return "The repository could not be checked"
	case build.CodeConfig:
		return "serverdock.toml was not accepted"
	case build.CodeOOM:
		return "The build ran out of memory"
	case build.CodeTimeout:
		return "The build took too long"
	case build.CodeCancelled:
		return "The build was stopped"
	}
	return "The build failed"
}

func statusText(msg string) string {
	if len(msg) > 120 {
		msg = msg[:117] + "..."
	}
	return msg
}

// finish ends a build that has no image, stores its log and prunes old ones. It
// runs on a context cut off from the job's, so a cancelled build is still recorded.
func (e *BuildEngine) finish(b buildRow, status, code, msg string, log *build.LogBuffer) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE builds SET status = ?, reason_code = ?, reason = ?, finished_at = ? WHERE id = ? AND status IN ('queued', 'running')`,
			status, code, msg, e.stamp(), b.id); err != nil {
			return err
		}
		return e.storeLogTx(ctx, tx, b, log)
	})
	if err != nil {
		e.Log.Error("a build's end could not be recorded (the job's end settles it)", "build", b.id, "err", err.Error())
	}
}

func (e *BuildEngine) finishOK(b buildRow, deployID int64, log *build.LogBuffer) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE builds SET status = 'succeeded', reason_code = NULL, reason = NULL, finished_at = ?, deploy_id = ? WHERE id = ?`,
			e.stamp(), deployID, b.id); err != nil {
			return err
		}
		return e.storeLogTx(ctx, tx, b, log)
	})
	if err != nil {
		e.Log.Error("a build's end could not be recorded", "build", b.id, "err", err.Error())
	}
}

func (e *BuildEngine) storeLogTx(ctx context.Context, tx *sql.Tx, b buildRow, log *build.LogBuffer) error {
	log.Flush()
	text, tr := log.Text()
	if _, err := tx.ExecContext(ctx, `INSERT INTO build_logs(build_id, log, truncated) VALUES (?, ?, ?) ON CONFLICT(build_id) DO UPDATE SET log = excluded.log, truncated = excluded.truncated`,
		b.id, text, tr); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM build_logs WHERE build_id IN (SELECT id FROM builds WHERE service_id = ? ORDER BY id DESC LIMIT -1 OFFSET ?)`, b.service, KeepBuildLogs); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM builds WHERE service_id = ? AND status NOT IN ('queued', 'running') AND id IN (SELECT id FROM builds WHERE service_id = ? ORDER BY id DESC LIMIT -1 OFFSET ?)`,
		b.service, b.service, KeepBuilds); err != nil {
		return err
	}
	return pruneConfigFiles(ctx, tx, b.service)
}

// queueStatus sends one status of a build in the background, after the ones queued
// before it: a build's statuses arrive in the order they were made. One that says the
// work goes on is dropped when the build or its deploy has ended by then. Each send is
// bounded; nothing runs while no status is queued.
func (e *BuildEngine) queueStatus(buildID int64, state string, send func(context.Context)) {
	done := make(chan struct{})
	e.statusMu.Lock()
	if e.statusTail == nil {
		e.statusTail = map[int64]chan struct{}{}
	}
	before := e.statusTail[buildID]
	e.statusTail[buildID] = done
	e.statusMu.Unlock()
	go func() {
		defer func() {
			e.statusMu.Lock()
			if e.statusTail[buildID] == done {
				delete(e.statusTail, buildID)
			}
			e.statusMu.Unlock()
			close(done)
		}()
		if before != nil {
			<-before
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if (state == commitstatus.Pending || state == commitstatus.Running) && e.ended(ctx, buildID) {
			return
		}
		send(ctx)
	}()
}

// ended reports whether a build failed or was stopped, or its deploy is over.
func (e *BuildEngine) ended(ctx context.Context, buildID int64) bool {
	var over bool
	err := e.DB.R.QueryRowContext(ctx, `SELECT b.status IN ('failed', 'cancelled', 'superseded') OR COALESCE(d.status IN ('succeeded', 'failed', 'cancelled', 'superseded'), 0)
		FROM builds b LEFT JOIN deploys d ON d.id = b.deploy_id WHERE b.id = ?`, buildID).Scan(&over)
	return errors.Is(err, sql.ErrNoRows) || over
}

// sendStatus posts a GitHub commit status in the background (bounded), so a slow
// GitHub never holds a build, a request or the scheduler's done hook. It runs only
// for GitHub-triggered builds; nothing runs while no build does.
func (e *BuildEngine) sendStatus(buildID, inst int64, repo, sha, state, desc string) {
	if e.GitHub == nil || repo == "" || sha == "" {
		return
	}
	e.queueStatus(buildID, state, func(ctx context.Context) {
		if err := e.GitHub.SetStatus(ctx, inst, repo, sha, state, desc, ""); err != nil {
			e.Log.Warn("a GitHub commit status could not be sent", "build", buildID, "state", state, "err", agent.CleanText(err.Error(), 200))
			return
		}
		_ = e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE builds SET status_sent = ? WHERE id = ?`, state, buildID)
			return err
		})
	})
}

// report sends a build's commit status where it was frozen to go. GitHub has no
// "running" state: it is told "pending".
func (e *BuildEngine) report(b buildRow, state, desc string) {
	if b.statusProvider != "" {
		e.sendProviderStatus(b.id, state, desc)
		return
	}
	if state == commitstatus.Running {
		state = commitstatus.Pending
	}
	e.sendStatus(b.id, b.statusInst, b.statusRepo, b.commit, state, desc)
}

// sendProviderStatus posts a status to GitLab, Gitea or Bitbucket in the background, from
// what the build froze. The token is the source's status token of now, and only one for
// the frozen host: it is read here, used once, and reaches no build, log or error.
func (e *BuildEngine) sendProviderStatus(buildID int64, state, desc string) {
	if e.Statuses == nil {
		return
	}
	e.queueStatus(buildID, state, func(ctx context.Context) {
		st := commitstatus.Status{State: state, Description: desc}
		var sha, project, name string
		var cred int64
		var credHost string
		err := e.DB.R.QueryRowContext(ctx, `SELECT b.status_provider, b.status_host, b.status_repo, b.commit_sha, b.ref, pr.name, s.name, c.id, c.host
			FROM builds b JOIN services s ON s.id = b.service_id JOIN projects pr ON pr.id = s.project_id
			JOIN git_sources g ON g.service_id = b.service_id JOIN git_credentials c ON c.id = g.status_credential_id
			WHERE b.id = ? AND b.status_provider IS NOT NULL AND b.commit_sha IS NOT NULL`, buildID).
			Scan(&st.Provider, &st.Host, &st.Repo, &sha, &st.Ref, &project, &name, &cred, &credHost)
		if err != nil || credHost != st.Host {
			return // no commit yet, the status token was removed, or it is for another host now
		}
		st.SHA = sha
		if e.PanelDomain != nil {
			if d := e.PanelDomain(); d != "" {
				st.URL = "https://" + d + "/services/" + url.PathEscape(project) + "/" + url.PathEscape(name) + "/builds"
			}
		}
		if st.Provider == webhook.ProviderBitbucket && st.URL == "" {
			return // Bitbucket takes no status without a link
		}
		if _, st.Token, err = e.gitToken(ctx, cred); err != nil {
			e.Log.Warn("a commit status could not be sent: the status token could not be read", "build", buildID, "state", state)
			return
		}
		if err := e.Statuses.Send(ctx, st); err != nil {
			e.Log.Warn("a commit status could not be sent", "build", buildID, "provider", st.Provider, "state", state, "err", agent.CleanText(err.Error(), 200))
			return
		}
		_ = e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE builds SET status_sent = ? WHERE id = ?`, state, buildID)
			return err
		})
	})
}

// SendPreviewStatus posts one preview's commit status (plan 0045, B6): through the GitHub
// App of installation, otherwise with the stored token credential, which is read here, used
// once and sent only to the host it is stored for.
func (e *BuildEngine) SendPreviewStatus(ctx context.Context, credential, installation int64, st commitstatus.Status) error {
	if st.Provider == "github" {
		if e.GitHub == nil || installation == 0 {
			return errors.New("no GitHub App to send statuses with")
		}
		return e.GitHub.SetNamedStatus(ctx, installation, st.Repo, st.SHA, st.Context, st.State, st.Description, st.URL)
	}
	if e.Statuses == nil {
		return errors.New("statuses are not wired on this server")
	}
	var host string
	if err := e.DB.R.QueryRowContext(ctx, `SELECT host FROM git_credentials WHERE id = ?`, credential).Scan(&host); err != nil || host != st.Host {
		return errors.New("no stored status token for this host")
	}
	var err error
	if _, st.Token, err = e.gitToken(ctx, credential); err != nil {
		return errors.New("the status token could not be read")
	}
	return e.Statuses.Send(ctx, st)
}

// DeployDone is called (from the scheduler's done hook) when a deploy job ends: if
// the deploy came from a build that reports statuses, the final one is sent. It does
// one indexed read and never blocks.
func (e *BuildEngine) DeployDone(j jobs.Job) {
	// Every job that ran ends here, however it ended: an upload whose build is over goes now.
	e.sweepUploads()
	if j.Kind != jobs.KindDeploy && j.Kind != jobs.KindDataDeploy {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var id int64
	var inst sql.NullInt64 // NULL for the other hosts
	var provider sql.NullString
	var repo, sha, status string
	var number int
	err := e.DB.R.QueryRowContext(ctx, `SELECT b.id, b.status_installation, b.status_repo, b.commit_sha, b.status_provider, d.status, d.number FROM builds b JOIN deploys d ON d.id = b.deploy_id
		WHERE d.job_id = ? AND b.status_repo IS NOT NULL AND b.commit_sha IS NOT NULL`, j.ID).Scan(&id, &inst, &repo, &sha, &provider, &status, &number)
	if err != nil {
		return
	}
	b := buildRow{id: id, statusInst: inst.Int64, statusRepo: repo, commit: sha, statusProvider: provider.String}
	switch status {
	case "succeeded":
		e.report(b, "success", fmt.Sprintf("Deployed (#%d)", number))
	case "failed":
		e.report(b, "failure", fmt.Sprintf("Deploy #%d failed; the previous version keeps serving", number))
	case "cancelled", "superseded":
		e.report(b, "error", fmt.Sprintf("Deploy #%d was %s", number, status))
	}
}

// stillAdmin refuses what an administrator started and somebody who is no longer one would
// finish: a build runs long, and a role change lets it run.
func stillAdmin(ctx context.Context, tx *sql.Tx, a actions.Actor) error {
	if a.Role() != actions.RoleAdmin {
		return nil
	}
	var demoted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE scope <> 'admin' AND id = CASE ?1
		WHEN 'user' THEN CAST(?2 AS INTEGER) WHEN 'token' THEN (SELECT user_id FROM api_tokens WHERE id = CAST(?2 AS INTEGER)) END)`,
		string(a.Kind()), a.ID()).Scan(&demoted); err != nil {
		return err
	}
	if demoted {
		return &actions.DeniedError{Reason: "the role of who started this build changed while it ran: build again"}
	}
	return nil
}

// ownPort is portNeeded for a build that no serverdock.toml speaks for.
func (e *BuildEngine) ownPort(ctx context.Context, service int64) error {
	failed := errors.New("the app's settings could not be read; try again")
	r, err := e.svc.loadID(ctx, service)
	if err != nil {
		return failed
	}
	f, err := loadFrozen(ctx, e.DB.R, service)
	if err != nil {
		return failed
	}
	if err := portNeeded(ctx, e.DB.R, service, e.svc.snapshotOf(r, "", f)); err != nil {
		return shownConfig(err, failed)
	}
	return nil
}

// notePort writes into the log of a running build that PORT is not the deploy's port.
func (e *BuildEngine) notePort(ctx context.Context, b buildRow, port int) {
	if b.source == "upload" {
		return
	}
	if log, ok := e.live.Load(b.id); ok {
		if drift := portDrift(ctx, e.DB.R, e.Box, b.service, port); drift != "" {
			log.(*build.LogBuffer).Line("== note: " + drift)
		}
	}
}

// useConfig checks the file against the service before anything is built, so that a wrong
// one ends the build and leaves what runs alone, keeps it, and takes what it says about the
// build. Its error is shown: it holds no value of the file.
func (e *BuildEngine) useConfig(ctx context.Context, b *buildRow, data []byte, req *build.Request) error {
	failed := errors.New(appconfig.FileName + " could not be checked; try again")
	d := e.svc
	r, err := d.loadID(ctx, b.service)
	if err != nil {
		return failed
	}
	f, err := loadFrozen(ctx, e.DB.R, b.service)
	if err != nil {
		return failed
	}
	vars, err := panelVars(ctx, e.DB.R, e.Box, b.service, f.envID)
	if err != nil {
		return shownConfig(err, failed)
	}
	// A build gets the shared variables as they are when it starts (plan 0051 D8).
	_, preview, err := currentSharedIDs(ctx, e.DB.R, b.service)
	if err != nil {
		return failed
	}
	// The log hides the parts of a filled-in value too: a tool may print a password alone.
	pieces, _, err := Composed(ctx, e.DB.R, e.Box, b.service)
	if err != nil {
		return failed
	}
	req.Hide = pieces
	if vars, err = resolveShared(ctx, e.DB.R, e.Box, vars, preview, f.shared); err != nil {
		return shownConfig(err, failed)
	}
	var secrets []string
	for _, v := range vars {
		if v.Secret {
			secrets = append(secrets, v.Name)
		}
	}
	opts := appconfig.Options{SecretNames: secrets, CheckSecrets: true}
	if r.healthKind == HealthContainer && f.run != nil && f.run.Healthcheck != nil {
		opts.MinHealthTimeoutS = f.run.Healthcheck.GateS()
	}
	file, err := appconfig.Read(data, opts)
	if err != nil {
		return err
	}
	// The deploy as it would be queued now (it is made again, and checked again, then).
	snap := d.snapshotOf(r, req.Tag, f)
	if err := overlayFile(&snap, file, false, f.staticFolder); err != nil {
		return shownConfig(err, failed)
	}
	if err := requireEnv(file, vars); err != nil {
		return shownConfig(err, failed)
	}
	if err := checkRefs(file, snap, vars); err != nil {
		return shownConfig(err, failed)
	}
	if err := snap.Validate(); err != nil {
		return fmt.Errorf("%s: %v", appconfig.FileName, err)
	}
	if err := portNeeded(ctx, e.DB.R, b.service, snap); err != nil {
		return shownConfig(err, failed)
	}
	// The web port rules of an exposed app, asked here so that a clash ends the build before
	// it builds. The enqueue asks again (checkFileRow).
	if file.App.Port != nil {
		var exposed bool
		if err := e.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services WHERE id = ?1 AND public_port IS NOT NULL) OR EXISTS(SELECT 1 FROM domains WHERE service_id = ?1)`, b.service).Scan(&exposed); err != nil {
			return failed
		}
		if exposed {
			if err := checkWebPort(ctx, e.DB.R, b.service, snap.ContainerPort); err != nil {
				return shownConfig(err, failed)
			}
		}
	}
	if req.Method == build.MethodRailpack && file.Build.Dockerfile != nil {
		return fmt.Errorf("%s: build.dockerfile: a Railpack build uses no Dockerfile: leave it out", appconfig.FileName)
	}
	e.notePort(ctx, *b, snap.ContainerPort)
	// The file's folder of the repository takes the source's place, in the build and in its record.
	folder := b.folder
	if folder != "" && file.Static != nil {
		folder = snap.Static.Dir
	}
	err = e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		id, err := storeConfig(ctx, tx, e.Box, b.service, data, e.stamp())
		if err != nil {
			return err
		}
		b.configID = id
		_, err = tx.ExecContext(ctx, `UPDATE builds SET config_file_id = ?, source_dir = COALESCE(NULLIF(?, ''), source_dir), shared_project_id = ?, shared_environment_id = ? WHERE id = ?`,
			id, folder, f.shared.project, f.shared.environment, b.id)
		return err
	})
	if err != nil {
		return failed
	}
	b.folder, req.Folder = folder, folder
	req.BuildArgs = file.Build.Args
	for _, name := range file.Build.Secrets {
		i := slices.IndexFunc(vars, func(v envDocVar) bool { return v.Name == name })
		if v := vars[i].Value; len(v) > build.MaxBuildArgBytes || strings.ContainsRune(v, 0) {
			return fmt.Errorf("%s: build.secrets: the value of %s is longer than %d bytes, or holds a NUL byte", appconfig.FileName, name, build.MaxBuildArgBytes)
		}
		req.BuildSecrets = append(req.BuildSecrets, build.BuildSecret{Name: name, Value: vars[i].Value, Unsearched: vars[i].Ref && len(vars[i].Value) < policy.MinSecretLen})
	}
	if file.Build.Dockerfile != nil {
		req.Dockerfile = *file.Build.Dockerfile
	}
	if req.Method == build.MethodRailpack {
		// Said here, in words about the file: a builder server would only refuse the request.
		if _, err := req.Argv(); err != nil {
			return fmt.Errorf("%s: %s", appconfig.FileName, strings.TrimPrefix(err.Error(), "build: "))
		}
	}
	return nil
}

// secretsMAC makes Railpack's secrets-hash: an HMAC under the install's key.
func (e *BuildEngine) secretsMAC(data []byte) string {
	if e.Box == nil {
		return ""
	}
	return hex.EncodeToString(e.Box.MAC("build secrets-hash", data))
}

// buildNext is what the build job's payload says follows the build, nil for the deploy.
func (e *BuildEngine) buildNext(ctx context.Context, job int64) (*jobs.BuildNext, error) {
	var raw string
	if err := e.DB.R.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE id = ?`, job).Scan(&raw); err != nil {
		return nil, err
	}
	var p struct {
		Next *jobs.BuildNext `json:"next"`
	}
	err := json.Unmarshal([]byte(raw), &p)
	return p.Next, err
}

// shownConfig is the text of a refusal, or other for an error that is not one.
func shownConfig(err, other error) error {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return errors.New(ue.Msg)
	}
	return other
}

// builtFrom is what a build's deploy takes from the build besides its image.
type builtFrom struct {
	config int64 // the row of serverdock.toml, 0 for none
	upload bool
	folder string // the folder of the repository the image holds, "" when it was not built from one
	// preview is the step of a preview's build.
	preview *jobs.PreviewStep
	// job is the build's job: one queued before a Stop queues no deploy (plan 0052).
	job int64
	// caughtUp is the branch of a build that ServerDock started after a restart, else "".
	caughtUp string
}

// previewQueue is the scheduler's preview deploy: *jobs.Scheduler.
type previewQueue interface {
	EnqueuePreviewDeploy(ctx context.Context, step jobs.PreviewStep, n jobs.NewDeploy) (jobs.Enqueued, error)
}

// queueBuilt queues a deploy of a built image: the service's settings now, pinned to
// the image id (the "image present, not pulled" path), as c.Actor. The service's
// image_ref becomes the tag in the same transaction.
func (d *svcDeps) queueBuilt(ctx context.Context, c actions.Call, service int64, tag, imageID, commit string, from builtFrom) (DeployOut, int64, error) {
	if d.Jobs == nil {
		return DeployOut{}, 0, actions.Unavailable("deploys are not available on this server")
	}
	r, err := d.loadID(ctx, service)
	if err != nil {
		return DeployOut{}, 0, err
	}
	f, err := loadFrozen(ctx, d.DB.R, r.id)
	if err != nil {
		return DeployOut{}, 0, err
	}
	if err := f.refuseLost(); err != nil {
		return DeployOut{}, 0, err
	}
	snap := d.snapshotOf(r, tag, f)
	snap.ImageID, snap.Commit = imageID, commit
	if from.config != 0 && f.configOn(from.upload) {
		if err := d.applyFile(ctx, r.id, from.config, &snap, f, false); err != nil {
			return DeployOut{}, 0, err
		}
	}
	// The image holds the folder it was built from, whatever is saved or switched since.
	if from.folder != "" && snap.Static != nil {
		snap.Static = &StaticSpec{Dir: from.folder, SPA: snap.Static.SPA}
	}
	if err := snap.Validate(); err != nil {
		return DeployOut{}, 0, actions.InvalidInput("%v", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return DeployOut{}, 0, err
	}
	inTx := func(ctx context.Context, tx *sql.Tx) error {
		if err := stillAdmin(ctx, tx, c.Actor); err != nil {
			return err
		}
		if err := bindBuild(ctx, tx, c, r.id); err != nil {
			return err
		}
		// A build queued before a Stop never leads to a deploy that starts the service. One
		// queued after it was allowed to start it then.
		if from.job != 0 {
			if err := stoppedCheck(ctx, tx, r.id, from.job, deploys); err != nil {
				return err
			}
			ctx = withStart(ctx, true)
		}
		if err := d.queueCheck(ctx, tx, r.id, snap, c.Actor); err != nil {
			return err
		}
		// Asked again here: hours may have passed since the look (plan 0066 E4).
		if from.caughtUp != "" {
			if usual, err := ordinary(ctx, tx, r.id, from.caughtUp); err != nil {
				return err
			} else if !usual {
				return errChosenAnother
			}
		}
		if _, err := checkFrozen(ctx, tx, r.id, f, true); err != nil {
			return err
		}
		if err := checkFileRow(ctx, tx, r.id, snap); err != nil {
			return err
		}
		if !from.upload {
			if ok, err := hasGit(ctx, tx, r.id); err != nil {
				return err
			} else if !ok {
				return actions.Conflict("the service no longer builds from git")
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ?`, tag, d.stamp(), r.id)
		return err
	}
	next := jobs.NewDeploy{ServiceID: r.id, Kind: "deploy", Snapshot: raw, Settings: snap.Settings(), Actor: jobs.ActorOf(c.Actor), InTx: inTx, Low: from.caughtUp != ""}
	var out jobs.Enqueued
	if from.preview == nil {
		out, err = d.Jobs.EnqueueDeploy(ctx, next)
	} else if q, ok := d.Jobs.(previewQueue); ok {
		out, err = q.EnqueuePreviewDeploy(ctx, *from.preview, next)
	} else {
		err = actions.Unavailable("previews are not available on this server")
	}
	switch {
	case errors.Is(err, jobs.ErrDataSwitching):
		return DeployOut{}, 0, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return DeployOut{}, 0, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrInvalid):
		return DeployOut{}, 0, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return DeployOut{}, 0, err
	}
	d.ensureRoutes(ctx)
	return DeployOut{Service: r.project + "/" + r.name, Deploy: out.Number, Job: out.JobID, Status: jobs.StateQueued, Superseded: len(out.Superseded)}, out.DeployID, nil
}
