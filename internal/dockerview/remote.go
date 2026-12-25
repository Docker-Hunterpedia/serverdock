package dockerview

import (
	"context"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Plan 0046 C: the Docker page of an enrolled server. What the page may see and remove there
// is decided by that server's agent (agent --docker-page); the panel only words it. One
// view of an enrolled server is kept, so choosing another drops what was read of the last.

// notCleanNote says why nothing is offered on a server that keeps others' objects.
const notCleanNote = "This server does not let the panel remove what ServerDock does not manage. Its root decides that with serverdock agent --docker-page=clean."

var errBadServer = errors.New("server is the name of an enrolled server")

func validServer(name string) error {
	if name != "" && !pki.ValidAgentName(name) {
		return errBadServer
	}
	return nil
}

// enrolled is FullOps of an enrolled server: one lease per call, bound to its session.
type enrolled struct {
	servers deploy.ServerLeases
	server  string
}

func (e enrolled) lease(ctx context.Context) (*deploy.Lease, error) {
	l, err := e.servers.For(ctx, deploy.RemoteServer(e.server), agent.CapServerOps)
	switch {
	case errors.Is(err, deploy.ErrAgentTooOld):
		return nil, actions.Unavailable("%s has an agent that is too old for this page: upgrade it", e.server)
	case errors.Is(err, deploy.ErrServerOffline):
		return nil, actions.Unavailable("%s is not connected. Its Docker objects are not known now.", e.server)
	case err != nil:
		return nil, actions.Unavailable("%s cannot be asked now: %s", e.server, agent.CleanText(err.Error(), 200))
	}
	return l, nil
}

func leased[T any](ctx context.Context, e enrolled, f func(*agentops.Client) (T, error)) (T, error) {
	l, err := e.lease(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	defer l.Release()
	return f(l.Ops)
}

func (e enrolled) Inventory(ctx context.Context) (agentops.InventoryResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.InventoryResult, error) { return c.InventoryWithMode(ctx) })
}

func (e enrolled) VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.VolumeSizesResult, error) { return c.VolumeSizes(ctx) })
}

func (e enrolled) PreviewStopped(ctx context.Context) (dockerapi.InvList[dockerapi.InvContainer], error) {
	return leased(ctx, e, func(c *agentops.Client) (dockerapi.InvList[dockerapi.InvContainer], error) {
		return c.PreviewStopped(ctx)
	})
}

func (e enrolled) PreviewBuildCache(ctx context.Context, cutoff time.Time) (agentops.BuildCacheSummary, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.BuildCacheSummary, error) { return c.PreviewBuildCache(ctx, cutoff) })
}

func (e enrolled) RemoveForeign(ctx context.Context, a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.RemoveForeignResult, error) { return c.RemoveForeign(ctx, a) })
}

func (e enrolled) PreviewUsers(ctx context.Context, kind string, refs []string) ([]agentops.RefUsers, error) {
	return leased(ctx, e, func(c *agentops.Client) ([]agentops.RefUsers, error) { return c.PreviewUsers(ctx, kind, refs) })
}

// On is the view of this server ("") or of an enrolled one that is connected now: a server
// that is not connected shows no old list.
func (v *View) On(ctx context.Context, server string) (*View, error) {
	if server == "" {
		return v, nil
	}
	if v.Servers == nil {
		return nil, actions.Unavailable("the Docker page of other servers is not wired")
	}
	e := enrolled{v.Servers, server}
	l, err := e.lease(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.other != nil && (err != nil || v.other.server != server) {
		v.other.Invalidate()
		v.other = nil
	}
	if err != nil {
		return nil, err
	}
	l.Release()
	if v.other == nil {
		d := v.Deps
		d.Servers, d.Ops, d.Full = nil, e, e
		d.Managed = func(ctx context.Context) (map[string]string, error) { return deployedOn(ctx, v.DB, server) }
		v.other = New(d)
		v.other.server = server
	}
	return v.other, nil
}
