package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Stage names a build reports (builds.stage).
const (
	StagePrecheck = "precheck"
	StageBuilder  = "builder"
	StageConfig   = "config" // serverdock.toml is read and checked (plan 0044)
	StageBuild    = "build"
	StageLoad     = "load"
	StageDeploy   = "deploy"
)

// Result is a successful build.
type Result struct {
	Tag     string
	ImageID string
	Commit  string // the commit built: the request's, or the one BuildKit resolved the branch to ("" when unknown)
}

// LoadMargin is how long the image load may go on after buildctl ends: the load has
// its own deadline (plan 0002 M5), past the build's.
const LoadMargin = 10 * time.Minute

// Run builds req on the BuildKit container. Output goes to log (redacted there);
// onStage is told each stage as it starts. The build's own deadline is the
// settings' timeout; ctx can end it sooner (cancel, supersede, shutdown).
func (b *Builder) Run(ctx context.Context, req Request, log *LogBuffer, onStage func(string)) (res Result, err error) {
	if onStage == nil {
		onStage = func(string) {}
	}
	argv, err := req.Argv()
	if err != nil {
		return Result{}, &Failure{Code: CodeBuild, Msg: "the build settings are not valid: " + agent.CleanText(err.Error(), 200)}
	}
	set := Defaults()
	if b.cfg.Settings != nil {
		if s, err := b.cfg.Settings(ctx); err == nil {
			set = s
		}
	}
	if req.Preview != nil {
		set.CacheMB = min(set.CacheMB, PreviewCacheMB)
	}
	bctx, cancel := context.WithTimeoutCause(ctx, time.Duration(set.TimeoutS)*time.Second, errBuildTimeout)
	defer cancel()
	// Ends the build like a cancel, with its own reason (a preview that fills the disk).
	bctx, stopBuild := context.WithCancelCause(bctx)
	defer stopBuild(nil)

	onStage(StageBuilder)
	// Registered before the builder is taken, so that it runs after the builder is given
	// back, and also when taking it failed half way.
	if req.Preview != nil && req.Preview.Fork {
		defer b.endFork(ctx, log)
	}
	if req.Preview != nil {
		unwatch, err := b.watchDisk(bctx, stopBuild, log)
		if err != nil {
			return Result{}, err
		}
		defer func() {
			if unwatch() && !req.Preview.Fork {
				b.dropFilledCache(context.WithoutCancel(ctx), req.Preview.Project, log)
			}
		}()
		if req.Preview.Fork {
			log.Line("== Submodules are not fetched for a pull request from a fork.")
		}
	}
	id, release, err := b.acquireCache(bctx, set, b.cacheFor(req.Preview), log, req.Source != nil)
	if err != nil {
		return Result{}, b.ctxFailure(bctx, err)
	}
	// Registered first, so it runs last: nothing else is done in the builder after it. A
	// build that was cancelled or ran out of time ends what it started before it returns,
	// and so before anyone is told that it ended.
	defer func() {
		stopped := err != nil && bctx.Err() != nil
		if stopped {
			log.Line("== stopping the builder, so that nothing of this build runs on")
		}
		if release(stopped) {
			err = stillRunning(err, b.name())
			log.Line("== the builder could not be stopped")
		}
	}()

	if req.Source == nil {
		onStage(StagePrecheck)
		log.Line("== checking the repository host's addresses")
		if err := b.precheck(bctx, id, req.Repo); err != nil {
			return Result{}, b.ctxFailure(bctx, err)
		}
		if req.Commit == "" {
			log.WatchBranch(req.Ref)
		}
	}
	if req.Config != nil {
		onStage(StageConfig)
		if err := b.config(bctx, id, &req, log, set); err != nil {
			if f := b.builderStopped(ctx, id, set); f != nil && bctx.Err() == nil {
				return Result{}, f
			}
			return Result{}, b.ctxFailure(bctx, err)
		}
		// The secrets the file names are known from here on.
		log.AddSecrets(req.buildSecretValues())
		// The file may have changed what is built.
		if argv, err = req.Argv(); err != nil {
			return Result{}, &Failure{Code: CodeConfig, Msg: "the settings in serverdock.toml cannot be built: " + agent.CleanText(err.Error(), 200)}
		}
	}

	onStage(StageBuild)
	if req.Preview != nil {
		// BuildKit's copies of earlier folders have the same names for every service.
		if err := b.forgetSources(bctx, id); err != nil {
			return Result{}, b.ctxFailure(bctx, err)
		}
		log.Line("== fetching " + req.Repo.URL + " (" + refText(req) + ") in a run of its own")
		// Not after a stop: release removes the container and its /tmp with it, and until it
		// has ended every buildctl, a full disk would go on being written to.
		defer func() {
			if bctx.Err() == nil {
				b.removeExport(context.WithoutCancel(ctx), id)
			}
		}()
		if err := b.export(bctx, id, req, log, set); err != nil {
			return Result{}, b.ctxFailure(bctx, err)
		}
		req.exported = true
		if argv, err = req.Argv(); err != nil {
			return Result{}, &Failure{Code: CodeBuild, Msg: "the build settings are not valid: " + agent.CleanText(err.Error(), 200)}
		}
		log.Line("== building the fetched folder")
	} else if req.Source != nil {
		if err := refuseLinks(bctx, req.Source, req.ContextDir, path.Join(req.ContextDir, req.Dockerfile)); err != nil {
			return Result{}, b.ctxFailure(bctx, &Failure{Code: CodeBuild, Msg: err.Error()})
		}
		noteSyntax(bctx, req.Source, path.Join(req.ContextDir, req.Dockerfile), log)
		if err := b.forgetSources(bctx, id); err != nil {
			return Result{}, b.ctxFailure(bctx, err)
		}
		defer b.removeUpload(context.WithoutCancel(ctx), id)
		log.Line("== unpacking the uploaded folder")
		if err := b.unpack(bctx, id, req.Source, log); err != nil {
			return Result{}, b.ctxFailure(bctx, err)
		}
		log.Line("== building the uploaded folder")
	} else {
		log.Line("== building " + req.Repo.URL + " (" + refText(req) + ")")
	}
	if req.Folder != "" {
		if code, err := b.exec(bctx, id, staticPrepareArgv(), nil, io.Discard, io.Discard); err != nil || code != 0 {
			return Result{}, b.ctxFailure(bctx, &Failure{Code: CodeBuild, Msg: "the builder could not be prepared for a folder of files"})
		}
	}
	eid, err := b.cfg.Docker.ExecCreate(bctx, id, argv, req.Env())
	if err != nil {
		return Result{}, b.ctxFailure(bctx, &Failure{Code: CodeBuild, Msg: "the build could not be started: " + log.Redact(agent.CleanText(err.Error(), 200))})
	}
	// A load that fails can leave a broken image under this build's name. It is removed again,
	// if the name was not there before (and only then: an inspect that failed says nothing).
	_, ierr := b.cfg.Docker.ImageInspect(bctx, req.Tag)
	absent := errors.Is(ierr, dockerapi.ErrNotFound)
	// buildctl writes the image tar to stdout: it is piped straight into Docker's image
	// load (no file, no buffering beyond the pipe). The load has its own deadline.
	pr, pw := io.Pipe()
	lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(set.TimeoutS)*time.Second+LoadMargin)
	defer lcancel()
	stop := context.AfterFunc(ctx, lcancel) // a cancel of the job still ends the load
	defer stop()
	type loadRes struct {
		names []string
		err   error
	}
	loaded := make(chan loadRes, 1)
	defer func() {
		if err != nil && absent {
			b.untagFailed(context.WithoutCancel(ctx), req.Tag, log)
		}
	}()
	go func() {
		li, err := b.cfg.Docker.ImageLoad(lctx, pr)
		pr.CloseWithError(errors.New("load ended"))
		loaded <- loadRes{li.Names, err}
	}()
	// buildctl's stdout goes through relayImage, which refuses any image name but this
	// build's tag before the archive ends (and so before Docker tags anything).
	rawR, rawW := io.Pipe()
	relayed := make(chan error, 1)
	go func() {
		err := relayImage(lctx, pw, rawR, req.Tag)
		if err != nil {
			pw.CloseWithError(err)
			rawR.CloseWithError(err)
		} else {
			pw.Close()
			_, _ = io.Copy(io.Discard, rawR) // trailing bytes after the archive
		}
		relayed <- err
	}()
	code, err := b.start(bctx, eid, rawW, log)
	log.Flush()
	if err != nil || code != 0 {
		rawW.CloseWithError(errors.New("build failed"))
		pw.CloseWithError(errors.New("build failed"))
		lcancel()
		rerr := <-relayed
		<-loaded
		if rerr != nil && (errors.Is(rerr, errForeignName) || strings.Contains(rerr.Error(), "image archive")) {
			return Result{}, &Failure{Code: CodeLoad, Msg: "the build's image archive was refused: " + agent.CleanText(rerr.Error(), 200)}
		}
		if bctx.Err() != nil {
			return Result{}, b.ctxFailure(bctx, bctx.Err())
		}
		// buildctl only sees its connection to buildkitd drop ("rpc error: code =
		// Unavailable ... EOF") when the kernel killed the BuildKit container itself:
		// the container's state says why.
		if f := b.builderStopped(ctx, id, set); f != nil {
			return Result{}, f
		}
		var f *Failure
		if err != nil {
			f = &Failure{Code: CodeBuild, Msg: "the build stream broke: " + log.Redact(agent.CleanText(err.Error(), 200))}
		} else {
			f = b.classify(log, code, set)
		}
		// A failed build leaves cache behind too: trim it while the builder still runs (not
		// after an out-of-memory stop or a cancel, which returned above or are not CodeBuild;
		// nor after a broken stream, where the builder is ended).
		if f.Code == CodeBuild && err == nil {
			b.prune(context.WithoutCancel(ctx), id, set, log)
		}
		return Result{}, f
	}
	rawW.Close()
	onStage(StageLoad)
	log.Line("== loading the image into Docker")
	rerr := <-relayed
	lr := <-loaded
	if rerr != nil {
		return Result{}, &Failure{Code: CodeLoad, Msg: "the build's image archive was refused: " + agent.CleanText(rerr.Error(), 200)}
	}
	if lr.err == nil && !loadedOK(lr.names, req.Tag) {
		return Result{}, &Failure{Code: CodeLoad, Msg: "Docker did not load exactly this build's image"}
	}
	if lr.err != nil {
		if ctx.Err() != nil {
			return Result{}, b.ctxFailure(ctx, ctx.Err())
		}
		return Result{}, &Failure{Code: CodeLoad, Msg: "the image could not be loaded into Docker: " + log.Redact(agent.CleanText(lr.err.Error(), 200))}
	}
	info, err := b.cfg.Docker.ImageInspect(lctx, req.Tag)
	if err != nil {
		return Result{}, &Failure{Code: CodeLoad, Msg: "the built image is not in Docker after the load"}
	}
	if info.HasReservedLabel {
		// The image is Docker's now and ServerDock will never record it: remove it by the
		// id Docker just reported, never forced (best effort).
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if err := b.cfg.Docker.ImageRemove(rctx, info.ID); err != nil {
			log.Line("== note: the refused image could not be removed now; clean-up will not touch it, remove it with docker image rm")
		}
		rcancel()
		return Result{}, &Failure{Code: CodeBuild, Msg: "the built image carries a serverdock.* label, which ServerDock reserves; remove it from the Dockerfile"}
	}
	b.prune(context.WithoutCancel(ctx), id, set, log)
	log.Line("== built " + req.Tag)
	commit := req.Commit
	if commit == "" {
		commit = log.Commit()
	}
	return Result{Tag: req.Tag, ImageID: info.ID, Commit: commit}, nil
}

// untagFailed removes what a failed load left under this build's name. What goes wrong
// here is noted and does not replace the build's own error.
func (b *Builder) untagFailed(ctx context.Context, tag string, log *LogBuffer) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := b.cfg.Docker.ImageUntag(ctx, tag)
	if err == nil || errors.Is(err, dockerapi.ErrNotFound) {
		return
	}
	b.cfg.Log.Warn("the image of a failed load could not be removed", "image", tag, "err", err)
	log.Line("== note: what the failed load left could not be removed; remove it with docker image rm " + tag)
}

var errBuildTimeout = errors.New("build: the build ran past its time budget")

func refText(r Request) string {
	ref := r.Ref
	if r.Preview != nil {
		ref = r.Preview.Ref
	}
	if r.Commit != "" {
		return ref + " at " + r.Commit[:12]
	}
	return ref
}

// ctxFailure turns an error after the context ended into the right failure.
func (b *Builder) ctxFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		var why *Failure // what the build itself was stopped for
		if errors.As(context.Cause(ctx), &why) {
			f := *why
			return &f
		}
		if errors.Is(context.Cause(ctx), errBuildTimeout) {
			return &Failure{Code: CodeTimeout, Msg: "the build ran past its time budget (Settings › Builds)"}
		}
		return &Failure{Code: CodeCancelled, Msg: "the build was stopped"}
	}
	var f *Failure
	if errors.As(err, &f) {
		return f
	}
	return &Failure{Code: CodeBuild, Msg: agent.CleanText(err.Error(), 200)}
}

// stillRunning is err with the word that the build may not have stopped.
func stillRunning(err error, container string) error {
	var f *Failure
	if !errors.As(err, &f) {
		return err
	}
	g := *f
	g.Left = "; the builder could not be stopped, so what this build started may still be running: remove the container " + container + " (docker rm -f " + container + ")"
	g.Msg += g.Left
	return &g
}

// builderStopped returns the failure when the BuildKit container is no longer running
// after a failed build (nil while it still runs): out of memory when Docker saw the
// kernel's OOM kill (or the exit code says SIGKILL), otherwise an unexpected stop.
func (b *Builder) builderStopped(ctx context.Context, id string, set Settings) *Failure {
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	info, err := b.cfg.Docker.ContainerInspect(ictx, id)
	if err != nil || info.State.Running {
		return nil
	}
	switch {
	case info.State.OOMKilled:
		return oomFailure("the build ran out of memory: the kernel stopped the BuildKit container, whose limit is %d MB (Settings › Builds).", set)
	case info.State.ExitCode == 137:
		return oomFailure("the BuildKit container was killed during the build (exit code 137), most likely out of memory: at its limit of %d MB (Settings › Builds), or because the server had none left.", set)
	}
	return &Failure{Code: CodeBuild, Msg: fmt.Sprintf("the build container stopped unexpectedly during the build (exit code %d); the next build starts it again", info.State.ExitCode)}
}

// oomFailure is a build that ran out of memory: what was seen, and the ways to build
// somewhere else. The build is the first the kernel takes (OOMScoreAdj), so it may also
// have ended below its own limit; what happened to the rest of the server is not measured.
func oomFailure(what string, set Settings) *Failure {
	return &Failure{Code: CodeOOM, Msg: fmt.Sprintf(what, set.MemoryMB) + " If the server has free memory, raise the limit there; a build too big for this server can run on a builder server or in GitHub Actions."}
}

// classify explains a failed buildctl from its output: out of memory (a RUN step
// killed by the cgroup, exit 137) or an ordinary failure with the last lines.
func (b *Builder) classify(log *LogBuffer, code int, set Settings) *Failure {
	if code == 137 || log.Contains("exit code: 137") || log.Contains("signal: killed") || log.Contains("cannot allocate memory") {
		return oomFailure("the build ran out of memory, most likely: at its limit of %d MB (Settings › Builds), or because the server had none left.", set)
	}
	if log.Contains("source denied by policy") {
		return &Failure{Code: CodeBuild, Msg: "the Dockerfile adds files from a Git repository (ADD with a Git address), which a build of an uploaded folder may not do: put the files in the folder, or build the app from Git"}
	}
	tail := log.Tail(3)
	msg := "the build failed"
	if len(tail) > 0 {
		msg += ": " + strings.Join(tail, " / ")
	}
	return &Failure{Code: CodeBuild, Msg: agent.CleanText(msg, 480)}
}

// prune keeps the cache under its cap after each build (BuildKit's GC also runs on
// its own; this makes the cap hold right after a large build). Best effort.
func (b *Builder) prune(ctx context.Context, id string, set Settings, log *LogBuffer) {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	code, err := b.exec(pctx, id, pruneArgv(set.CacheMB), nil, io.Discard, io.Discard)
	if err != nil || code != 0 {
		log.Line("== note: the build cache could not be trimmed now; BuildKit's own clean-up keeps it near its cap")
	}
}
