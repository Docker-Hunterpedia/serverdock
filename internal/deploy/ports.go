package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Public ports (plan 0043, D) are track 43-D's: everything here is its stub.

// registerPortActions registers ports.list, ports.set, ports.close, ports.confirm and
// ports.activity.
func registerPortActions(_ *actions.Registry, _ *svcDeps) {}

// portsBefore runs before a proxy_apply, under the route lock: forwards that are gone or
// lost their target are closed first. portsAfter sends the full list after it.
func (r *Routes) portsBefore(_ context.Context) error { return nil }
func (r *Routes) portsAfter(_ context.Context) error  { return nil }

// portsConfirm returns nil only when the agent's forwards no longer name a container of
// the service that is about to be stopped or removed. A service without a forward always
// confirms.
func (r *Runner) portsConfirm(_ context.Context, _ int64) error { return nil }
