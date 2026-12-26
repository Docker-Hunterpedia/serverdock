package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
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
	if req.Sink == nil && b.cfg.Unpack == nil {
		return Result{}, &Failure{Code: CodeBuilder, Msg: "this builder only sends images: it loads none"}
	}
	set, err := b.settings(ctx)
	if err != nil {
		return Result{}, err
	}
	if req.TimeoutS != 0 {
		set.TimeoutS = req.TimeoutS
	}
	if req.Preview != nil {
		set.CacheMB = min(set.CacheMB, PreviewCacheMB)
	}
	timeout := time.Duration(set.TimeoutS) * time.Second
	bctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	clock := time.AfterFunc(timeout, func() { cancel(errBuildTimeout) })
	defer clock.Stop()

	onStage(StageBuilder)
	// Registered before the builder is taken, so that it runs after the builder is given
	// back, and also when taking it failed half way.
	if req.Preview != nil && req.Preview.Fork {
		defer b.endFork(ctx, log)
	}
	if req.Preview != nil || req.Method == MethodRailpack {
		unwatch, err := b.watchDisk(bctx, cancel, log, req.Preview != nil)
		if err != nil {
			return Result{}, err
		}
		defer func() {
			if unwatch() && req.Preview != nil && !req.Preview.Fork {
				b.dropFilledCache(context.WithoutCancel(ctx), req.Preview.Project, log)
			}
		}()
		if req.Preview != nil && req.Preview.Fork {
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
	// A failure of Railpack's two runs names the run: they share one time limit.
	var railpackRun string
	defer func() {
		var f *Failure
		if railpackRun != "" && errors.As(err, &f) && (f.Code == CodeBuild || f.Code == CodeTimeout || f.Code == CodeOOM) {
			err = &Failure{Code: f.Code, Msg: "Railpack's " + railpackRun + " run: " + f.Msg, Left: f.Left}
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
	if req.Preview != nil || req.Method == MethodRailpack {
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
		if req.Method == MethodRailpack {
			railpackRun = "plan"
			if err := b.railpackPlan(bctx, id, req, log, set); err != nil {
				return Result{}, b.ctxFailure(bctx, err)
			}
			railpackRun = "build"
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
	// buildctl writes the image tar to stdout: it is piped straight into Load, which
	// refuses any image name but this build's tag before the archive ends (no file, no
	// buffering beyond the pipe), or into the request's Sink. The load has its own deadline.
	bound := timeout + LoadMargin
	if req.Sink != nil {
		bound = timeout + LoadMaxTime + LoadMargin
	}
	lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer lcancel()
	stop := context.AfterFunc(ctx, lcancel) // a cancel of the job still ends the load
	defer stop()
	rawR, rawW := io.Pipe()
	type loadRes struct {
		id  string
		err error
	}
	loaded := make(chan loadRes, 1)
	sink := req.Sink
	if sink == nil {
		sink = b.LoadSink(req.Tag, log)
	}
	go func() {
		// A sink that waits for more is woken by the end of the load's context.
		unhook := context.AfterFunc(lctx, func() {
			rawR.CloseWithError(context.Cause(lctx))
			if req.Sink != nil {
				cancel(context.Cause(lctx)) // the build's own clock has stopped
			}
		})
		defer unhook()
		id, err := sink(lctx, rawR)
		if err != nil {
			rawR.CloseWithError(err)
			if req.Sink != nil {
				cancel(err) // a build that writes nothing more does not see the closed pipe
			}
		} else {
			_, _ = io.Copy(io.Discard, rawR)
		}
		loaded <- loadRes{id, err}
	}()
	var out io.Writer = rawW
	if req.Sink != nil {
		// The sending has limits of its own: the build's clock ends at the archive's first byte.
		out = &firstWrite{w: rawW, f: func() { clock.Stop() }}
	}
	code, err := b.start(bctx, eid, out, log)
	log.Flush()
	if err != nil || code != 0 {
		rawW.CloseWithError(errors.New("build failed"))
		// A Docker that does not answer the broken load is given up after a moment.
		grace := time.AfterFunc(failedLoadGrace, lcancel)
		lr := <-loaded
		grace.Stop()
		// A build that was stopped is not a failed delivery, whatever the sink said of it.
		if ctx.Err() != nil {
			return Result{}, b.ctxFailure(ctx, ctx.Err())
		}
		// What the load itself refused is the reason, not buildctl's broken pipe.
		if f := loadFailure(lr.err, log); f != nil && (!errors.Is(lr.err, ErrLoadDocker) || req.Sink != nil && ctx.Err() == nil) {
			return Result{}, f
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
			// An upload cannot use Railpack.
			if req.Source != nil {
				f.Msg = strings.TrimSuffix(f.Msg, railpackHint)
			}
		}
		// A failed build leaves cache behind too: trim it while the builder still runs (not
		// after an out-of-memory stop or a cancel, which returned above or are not CodeBuild;
		// nor after a broken stream, where the builder is ended).
		if (f.Code == CodeBuild || f.Code == CodeDiskFull) && err == nil {
			b.prune(context.WithoutCancel(ctx), id, set, log)
		}
		return Result{}, f
	}
	rawW.Close()
	onStage(StageLoad)
	if req.Sink == nil {
		log.Line("== loading the image into Docker")
	}
	lr := <-loaded
	if lr.err != nil {
		if ctx.Err() != nil {
			return Result{}, b.ctxFailure(ctx, ctx.Err())
		}
		if f := loadFailure(lr.err, log); f != nil {
			return Result{}, f
		}
		return Result{}, &Failure{Code: CodeLoad, Msg: "the image could not be loaded into Docker: " + log.Redact(agent.CleanText(lr.err.Error(), 200))}
	}
	b.prune(context.WithoutCancel(ctx), id, set, log)
	log.Line("== built " + req.Tag)
	commit := req.Commit
	if commit == "" {
		commit = log.Commit()
	}
	return Result{Tag: req.Tag, ImageID: lr.id, Commit: commit}, nil
}

// LoadSink loads the archive of one build into this builder's Docker, checking all of it
// (Load). It is for the panel's server: it needs Config.Unpack.
func (b *Builder) LoadSink(tag string, log *LogBuffer) Sink {
	return func(ctx context.Context, archive io.Reader) (string, error) {
		o := LoadOptions{Ref: tag, Arch: runtime.GOARCH, Unpack: b.cfg.Unpack, Free: b.cfg.Free, Unwatched: b.unwatched(log)}
		if p, ok := archive.(*io.PipeReader); ok {
			o.Interrupt = func(cause error) { p.CloseWithError(cause) }
		}
		if o.Unpack == nil {
			return "", &Failure{Code: CodeBuilder, Msg: "this builder only sends images: it loads none"}
		}
		id, err := Load(ctx, b.cfg.Docker, archive, o)
		if NameMayAppear(err) {
			log.Line("== note: Docker may still finish loading; if " + tag + " appears, ServerDock removes it within a day")
		}
		if NameLeft(err) {
			b.cfg.Log.Warn("the image of a failed load could not be removed", "image", tag)
			log.Line("== note: what the failed load left could not be removed; remove it with docker image rm " + tag)
		}
		return id, err
	}
}

// settings are the limits of this builder now. Settings that cannot be read are the
// defaults, unless the failure says why nothing may be built.
func (b *Builder) settings(ctx context.Context) (Settings, error) {
	if b.cfg.Settings == nil {
		return Defaults(), nil
	}
	s, err := b.cfg.Settings(ctx)
	var f *Failure
	switch {
	case errors.As(err, &f):
		return Settings{}, f
	case err != nil:
		return Defaults(), nil
	}
	return s, nil
}

// failedLoadGrace is how long Docker has to answer the load of a build that failed.
const failedLoadGrace = 10 * time.Second

// loadFailure words what Load refused or stopped; nil when err is only the broken stream
// of a build that failed.
func loadFailure(err error, log *LogBuffer) *Failure {
	var sent *Failure // what a sink worded
	switch {
	case errors.As(err, &sent):
		return sent
	case errors.Is(err, errLabel), errors.Is(err, ErrLoadLabel):
		return &Failure{Code: CodeBuild, Msg: "the built image carries a serverdock.* label, which ServerDock reserves; remove it from the Dockerfile"}
	case errors.Is(err, errPlatform), errors.Is(err, ErrLoadPlatform):
		return &Failure{Code: CodeBuild, Msg: "the built image is not for this server's processor; remove --platform from the Dockerfile's FROM lines"}
	case Refused(err):
		return &Failure{Code: CodeLoad, Msg: "the build's image archive was refused: " + agent.CleanText(err.Error(), 200)}
	case errors.Is(err, ErrLoadTooBig), errors.Is(err, ErrLoadTooLong), errors.Is(err, ErrLoadStalled), errors.Is(err, ErrLoadDiskFull),
		errors.Is(err, ErrLoadNoDisk), errors.Is(err, ErrLoadNotExact), errors.Is(err, ErrLoadNotThere), errors.Is(err, ErrLoadOtherID):
		return &Failure{Code: CodeLoad, Msg: err.Error()}
	case errors.Is(err, ErrLoadDocker):
		return &Failure{Code: CodeLoad, Msg: "the image could not be loaded into Docker: " + log.Redact(agent.CleanText(err.Error(), 200))}
	}
	return nil
}

// LocalLoadFailure words why this server could not load the image a builder sent: it is this
// server's fault, never the builder's.
func LocalLoadFailure(err error, log *LogBuffer) *Failure {
	f := Failure{Code: CodeLoad, Msg: "the image could not be loaded into Docker: " + log.Redact(agent.CleanText(err.Error(), 200))}
	if worded := loadFailure(err, log); worded != nil {
		f = *worded
	}
	if errors.Is(err, ErrLoadDiskFull) {
		f.Code = CodeDiskFull
	}
	f.Msg = "on this server: " + f.Msg
	return &f
}

// unwatched lets a ServerDock that runs in a container load an image: it cannot see the
// host's directories. Anywhere else an unreadable disk refuses the load.
func (b *Builder) unwatched(log *LogBuffer) func() {
	if !b.cfg.InContainer {
		return nil
	}
	return func() {
		log.Line("== note: ServerDock runs in a container and cannot read the free space of Docker's disk, so it is not watched during this load")
	}
}

// firstWrite calls f once, before the first write goes on to w.
type firstWrite struct {
	w io.Writer
	f func()
}

func (w *firstWrite) Write(p []byte) (int, error) {
	if w.f != nil && len(p) > 0 {
		w.f()
		w.f = nil
	}
	return w.w.Write(p)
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

// railpackHint ends the message about a missing Dockerfile of a build from Git.
const railpackHint = "; a service built from Git can also use Railpack, which needs none (the build method of its source)"

// classify explains a failed buildctl from its output: out of memory (a RUN step
// killed by the cgroup, exit 137) or an ordinary failure with the last lines.
func (b *Builder) classify(log *LogBuffer, code int, set Settings) *Failure {
	if log.Contains("no space left on device") {
		// The words can come from the app's own output, so the last lines are kept.
		return &Failure{Code: CodeDiskFull, Msg: agent.CleanText("the disk filled up during the build, most likely (no space left on device): "+strings.Join(log.Tail(3), " / "), 480)}
	}
	if code == 137 || log.Contains("exit code: 137") || log.Contains("signal: killed") || log.Contains("cannot allocate memory") {
		return oomFailure("the build ran out of memory, most likely: at its limit of %d MB (Settings › Builds), or because the server had none left.", set)
	}
	if log.Contains("source denied by policy") {
		return &Failure{Code: CodeBuild, Msg: "the Dockerfile adds files from a Git repository (ADD with a Git address), which a build of an uploaded folder may not do: put the files in the folder, or build the app from Git"}
	}
	if log.Contains("failed to read dockerfile") && log.Contains("no such file or directory") {
		return &Failure{Code: CodeBuild, Msg: "there is no Dockerfile at the path the service names. Add one or correct the path" + railpackHint}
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
