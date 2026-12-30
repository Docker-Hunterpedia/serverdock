package agentops

import (
	"context"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Static sites (plan 0043, C): the types and the client of site_put, site_remove and
// site_list. The ops themselves are internal/siteops, which only the server links.

// SitePutArgs is the site_put request.
type SitePutArgs struct {
	Service int64  `json:"service"`
	Deploy  int64  `json:"deploy"`
	ImageID string `json:"image_id"`
	Dir     string `json:"dir"` // the folder of the image
}

// SitePutResult says what was published.
type SitePutResult struct {
	Files   int64 `json:"files"`
	Bytes   int64 `json:"bytes"`
	Links   int64 `json:"links"`   // symbolic and hard links that were left out
	Special int64 `json:"special"` // devices and pipes that were left out
	Index   bool  `json:"index"`   // index.html is there
	Existed bool  `json:"existed"` // the deploy's folder was there already; nothing was read
}

// SiteRemoveArgs is the site_remove request: one deploy's folder, or with Deploy 0 the site.
type SiteRemoveArgs struct {
	Service int64 `json:"service"`
	Deploy  int64 `json:"deploy"`
}

// SiteFolders are the published folders of one site.
type SiteFolders struct {
	Service int64   `json:"service"`
	Deploys []int64 `json:"deploys"`
}

// SiteListResult is the site_list result.
type SiteListResult struct {
	Sites     []SiteFolders `json:"sites"`
	Truncated bool          `json:"truncated"`
}

// notBuilt answers ops whose track has not built them yet (ports.go still does).
func notBuilt(msg string, ops ...string) map[string]agent.Handler {
	out := map[string]agent.Handler{}
	for _, op := range ops {
		out[op] = func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return nil, opErr(agent.CodeInvalid, "%s", msg)
		}
	}
	return out
}

// ---- the client side ----

// SitePut publishes the folder of an image as a deploy of a site.
func (c *Client) SitePut(ctx context.Context, a SitePutArgs) (SitePutResult, error) {
	var r SitePutResult
	if err := c.call(ctx, agent.OpSitePut, a, &r, nil); err != nil {
		return SitePutResult{}, err
	}
	if r.Files < 0 || r.Bytes < 0 || r.Links < 0 || r.Special < 0 {
		return SitePutResult{}, bad(agent.OpSitePut, "count")
	}
	return r, nil
}

// SiteRemove removes one deploy's folder of a site, or with deploy 0 the whole site.
func (c *Client) SiteRemove(ctx context.Context, service, deploy int64) error {
	return c.call(ctx, agent.OpSiteRemove, SiteRemoveArgs{Service: service, Deploy: deploy}, &Empty{}, nil)
}

// SiteList lists the published folders.
func (c *Client) SiteList(ctx context.Context) (SiteListResult, error) {
	var r SiteListResult
	err := c.call(ctx, agent.OpSiteList, Empty{}, &r, nil)
	return r, err
}

// checkSite refuses a route or a domain that serves a site this agent cannot: only the
// server's own agent has the folders (an enrolled server is never sent one).
func (h *handlers) checkSite(s *proxyspec.SiteRef) error {
	switch {
	case s == nil:
		return nil
	case h.Remote || h.Data == "":
		return opErr(agent.CodeInvalid, "static sites are not available on this server")
	case s.Page != 0:
		if s.Page < 0 || s.Service != 0 || s.Deploy != 0 || s.SPA {
			return opErr(agent.CodeInvalid, "a status page is only its page")
		}
	case s.Service <= 0 || s.Deploy <= 0:
		return opErr(agent.CodeInvalid, "a site needs its service and deploy")
	}
	return nil
}
