package deploy

import (
	"context"
	"errors"
	"io"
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
		return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: err.Error()}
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
	return res, err
}

// builderMargin is what a builder has on top of the build's time limit, for the fetch and for
// starting BuildKit.
const builderMargin = 5 * time.Minute

var errBuilderLate = errors.New("the builder server did not finish within the build's time limit")
