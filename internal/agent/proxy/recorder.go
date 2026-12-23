package proxy

import "net/http"

// The request ID and the request log (plan 0040, track 40-B).

// record starts the record of a request; nil: nothing to see to the end.
func (p *appPolicy) record(http.ResponseWriter, *http.Request, Visit) appResponse { return nil }
