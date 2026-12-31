package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/github"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The server's side of builds (plan 0007): the BuildKit builder, the GitHub App, the
// webhook verifier and the build engine the service actions use. Nothing here starts
// a goroutine or a timer at start, except one bounded inspect that stops a BuildKit
// container an earlier process left running.

type buildWiring struct {
	engine  *deploy.BuildEngine
	builder *build.Builder
	github  *github.App
	hooks   serverHooks
}

// serverHooks is api.Hooks: generic deliveries and GitHub's.
type serverHooks struct {
	generic *webhook.Resolver
	gh      *github.App
}

func (h serverHooks) Generic(ctx context.Context, id string, hdr http.Header, body []byte) ([]webhook.Call, error) {
	return h.generic.Generic(ctx, id, hdr, body)
}

func (h serverHooks) GitHub(ctx context.Context, hdr http.Header, body []byte) ([]webhook.Call, error) {
	return h.gh.Push(ctx, hdr, body)
}

// outboundPolicy is rule 10's policy, read just before each use: this host's
// addresses and every local network (the same view domains.check uses).
func outboundPolicy(st *store.Store, docker *dockerapi.Client) func(ctx context.Context) (netpolicy.Policy, bool, error) {
	env := checkEnv(st, docker)
	return func(ctx context.Context) (netpolicy.Policy, bool, error) {
		e, err := env(ctx)
		return e.Policy, e.Complete, err
	}
}

func newBuildWiring(st *store.Store, box *secretbox.Box, docker *dockerapi.Client, instance string, log *slog.Logger) *buildWiring {
	pol := outboundPolicy(st, docker)
	cache := webhook.DBReplay{DB: st} // per-source quotas, survives restarts
	b := build.New(build.Config{Docker: docker, Instance: instance, Policy: pol, Log: log, Unpack: build.UnpackLayer,
		InContainer: policy.RunningInContainer(policy.OSBindFS()),
		Settings:    func(ctx context.Context) (build.Settings, error) { return build.LoadSettings(ctx, st.R) }})
	gh := &github.App{DB: st, Box: box, Cache: cache, Policy: pol, Log: log}
	w := &buildWiring{
		builder: b, github: gh,
		engine: &deploy.BuildEngine{DB: st, Box: box, Builder: b, GitHub: gh, Log: log, Policy: pol, Statuses: &commitstatus.Client{Policy: pol}},
		hooks: serverHooks{generic: &webhook.Resolver{DB: st, Box: box, Cache: cache, ImageHook: webhook.ImageHook(st, box, cache, nil),
			Pulls: webhook.PreviewHooks{DB: st, Box: box}.Lookup}, gh: gh},
	}
	return w
}

// sweep stops a BuildKit container left running by an earlier process (its idle
// timer died with it). Bounded; it does not hold the start, and it ends with ctx
// (the scheduler's context, cancelled at shutdown).
func (w *buildWiring) sweep(ctx context.Context, wg *sync.WaitGroup) {
	wg.Go(func() { w.builder.Sweep(ctx) }) // it bounds its own parts
}

// dailyWithBuildSweep tries once more, with the daily job, what Sweep at start removes: the
// cache of a fork's build that could not be removed when the build ended.
func dailyWithBuildSweep(next func(context.Context), sweeps ...func(context.Context)) func(context.Context) {
	return func(ctx context.Context) {
		next(ctx)
		for _, sweep := range sweeps {
			sweep(ctx)
		}
	}
}
