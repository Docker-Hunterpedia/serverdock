package agentops

import (
	"context"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Static sites (plan 0043, C) are track 43-C's: everything here is its stub. The folders
// are under Deps.Data/sites.

// notBuilt answers ops whose track has not built them yet.
func notBuilt(msg string, ops ...string) map[string]agent.Handler {
	out := map[string]agent.Handler{}
	for _, op := range ops {
		out[op] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return nil, opErr(agent.CodeInvalid, "%s", msg)
		}
	}
	return out
}

// siteOps are site_put, site_remove and site_list.
func (h *handlers) siteOps() map[string]agent.Handler {
	return notBuilt("static sites are not available on this server", agent.OpSitePut, agent.OpSiteRemove, agent.OpSiteList)
}

// checkSite refuses a route or a domain that serves a site this agent cannot: only the
// server's own agent has the folders (an enrolled server is never sent one).
func (h *handlers) checkSite(s *proxyspec.SiteRef) error {
	switch {
	case s == nil:
		return nil
	case h.Remote || h.Data == "":
		return opErr(agent.CodeInvalid, "static sites are not available on this server")
	case s.Service <= 0 || s.Deploy <= 0:
		return opErr(agent.CodeInvalid, "a site needs its service and deploy")
	}
	return nil
}
