package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// BuildRecorded builds the recorded commit of the service app again, for the server of the
// service newApp and under its name (plan 0045, used by plan 0046). next is what the
// transaction that ends a good build queues; it goes into the build job's payload
// (jobs.NewBuild.Next), so that a restart does not lose it. Track 45-C fills this in.
func (e *BuildEngine) BuildRecorded(ctx context.Context, app int64, commit string, newApp int64, next jobs.BuildNext) error {
	return errors.New("building for another server is not built yet")
}

// place picks where the build of an app on target, a server with the processor arch, runs
// (plan 0045). A builder that cannot be used fails the build: it does not fall back to this
// server, whose memory the person wanted to spare.
func (e *BuildEngine) place(ctx context.Context, target Server, arch string, upload bool, p *build.Preview) (Server, error) {
	no := func(format string, a ...any) (Server, error) {
		return Server{}, &build.Failure{Code: build.CodeBuilder, Msg: fmt.Sprintf(format, a...)}
	}
	if p != nil && p.Fork {
		// A fork's work runs on the server kept for forks and nowhere else, never here. That
		// server and the preview on it are made by plan 0045's 45-B.
		kept := false
		if !target.Local {
			var err error
			if kept, err = ForkServer(ctx, e.DB.R, target.Name); err != nil {
				return no("the servers kept for forks could not be read")
			}
		}
		if !kept {
			return no("a fork's pull request is built only on the server kept for the previews of forks")
		}
		return e.usableBuilder(ctx, target, arch)
	}
	if upload {
		if arch != runtime.GOARCH {
			return no("a folder you send is built on this server, which is %s; %s is %s: build it from Git on an %s builder, or in GitHub Actions", runtime.GOARCH, target.Name, arch, arch)
		}
		return LocalServer(), nil
	}
	name, err := build.DefaultBuilder(ctx, e.DB.R, arch)
	switch {
	case err != nil:
		return no("the build settings could not be read")
	case name != "":
		return e.usableBuilder(ctx, RemoteServer(name), arch)
	case arch == runtime.GOARCH:
		return LocalServer(), nil
	}
	return no("%s needs an %s build: choose an %s builder in Settings › Builds, or build in GitHub Actions", target.Name, arch, arch)
}

// usableBuilder asks a builder server, before anything starts, whether it can build for arch.
func (e *BuildEngine) usableBuilder(ctx context.Context, srv Server, arch string) (Server, error) {
	got, err := e.builderArch(ctx, srv)
	if err != nil {
		return Server{}, &build.Failure{Code: build.CodeBuilderOffline, Msg: fmt.Sprintf("the builder server %s cannot be used: %s", srv.Name, agent.CleanText(err.Error(), 300))}
	}
	if got != arch {
		return Server{}, &build.Failure{Code: build.CodeBuilder, Msg: fmt.Sprintf("the builder server %s is %s, and this build needs %s", srv.Name, agent.CleanText(got, 16), arch)}
	}
	return srv, nil
}

// builderArch is the processor of a server that is connected and a builder.
func (e *BuildEngine) builderArch(ctx context.Context, srv Server) (string, error) {
	if e.Servers == nil {
		return "", errors.New("builder servers are not wired on this server")
	}
	lease, err := e.Servers.For(ctx, srv, agent.CapBuild)
	if err != nil {
		return "", err
	}
	defer lease.Release()
	info, _, err := lease.Ops.ServerInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.Arch, nil
}

// runOn builds on a builder server and hands the image to req.Sink, or loads it into this
// server's Docker. The builder's lease is held for the whole build and transfer. An upload
// is built here whatever the builder is: a folder you send is built on this server.
func (e *BuildEngine) runOn(ctx context.Context, builder Server, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	if req.Source != nil {
		log.Line("== A folder you send is built on this server.")
		return e.Builder.Run(ctx, req, log, onStage)
	}
	if e.Servers == nil {
		return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "builder servers are not wired on this server"}
	}
	if req.Sink == nil {
		l, ok := e.Builder.(interface {
			LoadSink(tag string, log *build.LogBuffer) build.Sink
		})
		if !ok {
			return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "this server cannot load an image a builder sends"}
		}
		req.Sink = l.LoadSink(req.Tag, log)
	}
	// The time limit is the panel's; the other limits are the builder's own.
	if req.TimeoutS == 0 {
		set, err := build.LoadSettings(ctx, e.DB.R)
		if err != nil {
			return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "the build settings could not be read"}
		}
		req.TimeoutS = set.TimeoutS
	}
	lease, err := e.Servers.For(ctx, builder, agent.CapBuild)
	if err != nil {
		return build.Result{}, &build.Failure{Code: build.CodeBuilderOffline, Msg: "the builder server " + builder.Name + " cannot be used: " + err.Error()}
	}
	defer lease.Release()
	// The builder is told the limit and is not trusted to keep it: a builder that only shows
	// signs of life must not hold the build's slot. The limit ends with the first byte of the
	// image, from where the sending's own limits hold.
	limit := e.builderLimit
	if limit <= 0 {
		limit = time.Duration(req.TimeoutS)*time.Second + builderMargin
	}
	bctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(limit, func() { cancel(errBuilderLate) })
	defer timer.Stop()
	sink := req.Sink
	req.Sink = func(ctx context.Context, src io.Reader) (string, error) {
		timer.Stop()
		return sink(ctx, src)
	}
	res, err := lease.Ops.RunBuild(bctx, req, log, onStage)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(bctx), errBuilderLate) {
		return build.Result{}, &build.Failure{Code: build.CodeTimeout, Msg: errBuilderLate.Error()}
	}
	var f *build.Failure
	if errors.As(err, &f) && (f.Code == build.CodeBuilder || f.Code == build.CodeBuilderOffline) {
		return res, &build.Failure{Code: f.Code, Msg: builder.Name + ": " + f.Msg, Left: f.Left}
	}
	return res, err
}

// builderMargin is what a builder has on top of the build's time limit, for the fetch and for
// starting BuildKit.
const builderMargin = 5 * time.Minute

var errBuilderLate = errors.New("the builder server did not finish within the build's time limit")
