package proxy

import (
	"net/http"
	"strconv"
)

// The security headers (plan 0040, track 40-C).

// setHeaders adds the app's headers to a response that is about to be written, never over one
// the app set itself. The recorder's writer calls it.
func (p *appPolicy) setHeaders(h http.Header, r *http.Request) {
	if p.own == nil || p.own.Headers == nil {
		return
	}
	x := p.own.Headers
	set := func(name, value string) {
		if value != "" && h.Get(name) == "" {
			h.Set(name, value)
		}
	}
	if x.NoSniff {
		set("X-Content-Type-Options", "nosniff")
	}
	set("Referrer-Policy", x.Referrer)
	switch x.Frame {
	case "deny":
		set("X-Frame-Options", "DENY")
	case "sameorigin":
		set("X-Frame-Options", "SAMEORIGIN")
	}
	set("Permissions-Policy", x.Permissions)
	if x.HSTSDays > 0 && r.TLS != nil { // only on HTTPS
		set("Strict-Transport-Security", "max-age="+strconv.Itoa(x.HSTSDays*86400))
	}
}
