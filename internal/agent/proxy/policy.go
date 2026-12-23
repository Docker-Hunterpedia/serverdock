package proxy

import "net/http"

// One app's state in the proxy (plan 0040). A host entry holds a pointer to it; nil is off
// and costs that one check. This is the skeleton of step 40-S: nothing sets the pointer yet.

type appPolicy struct{}

// appResponse stands in for the response writer of one request that has to be seen to its
// end.
type appResponse interface {
	http.ResponseWriter
	Unwrap() http.ResponseWriter // WebSockets, streaming and Flush keep working
	// after runs deferred, with what the next handler returned; finished is false when it
	// panicked. It recovers nothing.
	after(err error, finished bool)
}

// before runs for each request of the app, ahead of the site rules. A w2 that is not nil
// replaces w, and the caller defers w2.after. done: the answer is written.
func (p *appPolicy) before(w http.ResponseWriter, r *http.Request, visit Visit) (w2 appResponse, done bool) {
	if w2 = p.record(w, r, visit); w2 != nil {
		w = w2
	}
	return w2, p.guard(w, r, visit)
}
