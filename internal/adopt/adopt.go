// Package adopt moves an app that already runs on this server under ServerDock, and gives it
// back (plan 0044, D). The rules that hold its services while it does, and the one way back,
// are in package jobs (Held, ReturnTx). What is here so far is what the server wires up.
package adopt

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// ErrNotBuilt is why an adoption job fails on a server that cannot run it: it must not look
// done. A return that fails leaves the adoption in attention, its services held.
var ErrNotBuilt = errors.New("adoption is not available on this server")

// Apps is what an adoption asks of the deploys.
type Apps interface {
	// QueueStep queues the first deploy of service from the old image and returns its job.
	QueueStep(ctx context.Context, actor actions.Actor, adoption int64, service, imageID, digest string) (int64, error)
	// Clear stops and removes every container of the services and closes their ports. An
	// error means that one may still run.
	Clear(ctx context.Context, services []int64, done func(action, container string, err error), ran func() error) (left []string, err error)
	// Runs says whether the service has containers and all of them run.
	Runs(ctx context.Context, service int64) (bool, error)
	Resync(service int64)
}

// Deploys is Apps over the server's deploy runner.
type Deploys struct {
	Queue  deploy.AdoptDeploys
	Runner *deploy.Runner
	Kick   func(service int64)
}

// QueueStep implements Apps.
func (d Deploys) QueueStep(ctx context.Context, actor actions.Actor, adoption int64, service, imageID, digest string) (int64, error) {
	return deploy.QueueAdopted(ctx, d.Queue, deploy.AdoptStep{Adoption: adoption, Service: service, ImageID: imageID, RepoDigest: digest, Actor: actor})
}

// Clear implements Apps.
func (d Deploys) Clear(ctx context.Context, services []int64, done func(action, container string, err error), ran func() error) ([]string, error) {
	return d.Runner.ClearAdopted(ctx, services, done, ran)
}

// Runs implements Apps.
func (d Deploys) Runs(ctx context.Context, service int64) (bool, error) {
	return d.Runner.AdoptedRuns(ctx, service)
}

// Resync implements Apps.
func (d Deploys) Resync(service int64) { d.Kick(service) }
