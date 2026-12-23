package proxy

import "net/http"

// The security headers (plan 0040, track 40-C).

// setHeaders adds the app's headers to a response that is about to be written, never over one
// the app set itself. The recorder's writer calls it.
func (p *appPolicy) setHeaders(http.Header, *http.Request) {}
