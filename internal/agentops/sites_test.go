package agentops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Only the server's own agent serves a site, and only one that is named whole.
func TestCheckSite(t *testing.T) {
	ok := &proxyspec.SiteRef{Service: 1, Deploy: 2}
	own := &handlers{Deps: Deps{Data: "/data"}}
	for name, c := range map[string]struct {
		h    *handlers
		site *proxyspec.SiteRef
		ok   bool
	}{
		"none":              {own, nil, true},
		"own":               {own, ok, true},
		"enrolled":          {&handlers{Deps: Deps{Remote: true}}, ok, false},
		"enrolled, data":    {&handlers{Deps: Deps{Remote: true, Data: "/data"}}, ok, false},
		"no data folder":    {&handlers{}, ok, false},
		"no service":        {own, &proxyspec.SiteRef{Deploy: 2}, false},
		"a negative part":   {own, &proxyspec.SiteRef{Service: 1, Deploy: -2}, false},
		"a status page":     {own, &proxyspec.SiteRef{Page: 3}, true},
		"a page, enrolled":  {&handlers{Deps: Deps{Remote: true, Data: "/data"}}, &proxyspec.SiteRef{Page: 3}, false},
		"a page and a site": {own, &proxyspec.SiteRef{Page: 3, Service: 1, Deploy: 2}, false},
		"a negative page":   {own, &proxyspec.SiteRef{Page: -3}, false},
	} {
		if err := c.h.checkSite(c.site); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
