package proxy

import (
	"net/http"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// Rules, limits, probe pack and bans (plan 0040, track 40-C).

// guard applies them in the plan's order and reports whether it wrote the response. The
// browser check is one step of that order.
func (p *appPolicy) guard(w http.ResponseWriter, r *http.Request, visit Visit) bool {
	return p.check(w, r, visit)
}

// compileGuard makes what guard() needs of one policy, once, so that no request and no table
// entry does it: SetPolicy calls it when the policy of a service (0: all apps) is set, and
// with nil when it goes away, where tables of the service are released. It runs under
// tableMu. The result is appPolicy.ownState, or allState for service 0.
var compileGuard = func(int64 /*service*/, *edgepolicy.Policy) any { return nil }
