package proxy

import "net/http"

// One app's state in the proxy (plan 0040). A host entry holds a pointer to it; nil is off
// and costs that one check. The pointer is set when the tables are built.

type appPolicy struct {
	refuse bool // the app is closed and nothing here can tell who may visit
}

// guardRef is the protection of one entry of the host and port tables. app is nil for an app
// without one: the request path pays that one check.
type guardRef struct {
	guard  int64 // the protected service, 0: none
	closed bool  // without its policy nobody is let in
	app    *appPolicy
}

func newGuardRef(guard int64, closed bool) guardRef {
	g := guardRef{guard: guard, closed: closed}
	if closed { // until the policies arrive (step A1) a closed app stays closed
		g.app = &appPolicy{refuse: true}
	}
	return g
}

const bodyClosed = "This app is closed until its protection rules reach this server (ServerDock)\n"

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
	if p.refuse {
		writePage(w, http.StatusServiceUnavailable, []byte(bodyClosed), "30")
		return w2, true
	}
	return w2, p.guard(w, r, visit)
}
