package proxy

import "net/http"

// Rules, limits, probe pack and bans (plan 0040, track 40-C).

// guard applies them in the plan's order and reports whether it wrote the response. The
// browser check is one step of that order.
func (p *appPolicy) guard(w http.ResponseWriter, r *http.Request, visit Visit) bool {
	return p.check(w, r, visit)
}
