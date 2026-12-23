package proxy

import "net/http"

// The browser check and "Under attack" (plan 0040, track 40-D).

// check asks for a pass where one is needed and reports whether it wrote the response.
func (p *appPolicy) check(http.ResponseWriter, *http.Request, Visit) bool { return false }
