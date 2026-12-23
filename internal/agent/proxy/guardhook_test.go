package proxy

import (
	"net/http/httptest"
	"testing"
)

// A closed app without its policy answers with the closed page, on a domain and on a port,
// ahead of a redirect (plan 0040); an app that is only named is served.
func TestClosedWithoutAPolicy(t *testing.T) {
	old := hosts.Load()
	t.Cleanup(func() { hosts.Store(old) })
	hosts.Store(newHostTable([]Domain{
		{Host: "closed.example.com", Guard: 3, Closed: true},
		{Host: "moved.example.com", Guard: 3, Closed: true, Redirect: &HostRedirect{Host: "closed.example.com"}},
		{Host: "open.example.com", Guard: 4},
	}, "", false))
	for _, c := range []struct {
		host, body string
	}{{"closed.example.com", bodyClosed}, {"moved.example.com", bodyClosed}, {"open.example.com", BodyNotRunning}} {
		w := httptest.NewRecorder()
		if err := serveHost(w, httptest.NewRequest("GET", "https://"+c.host+"/", nil), nil, false); err != nil {
			t.Fatal(err)
		}
		if w.Code != 503 || w.Body.String() != c.body {
			t.Errorf("%s: %d %q", c.host, w.Code, w.Body.String())
		}
	}
	port := *newTable([]AppRoute{{Port: 9000, Upstream: "100.64.0.2:80", Guard: 3, Closed: true}})
	w := httptest.NewRecorder()
	e := port[9000]
	if e.app == nil {
		t.Fatal("a closed port has no guard")
	}
	if err := serveGuardedPort(w, httptest.NewRequest("GET", "http://x:9000/", nil), nil, e, Visit{}); err != nil || w.Body.String() != bodyClosed {
		t.Errorf("port: %v %q", err, w.Body.String())
	}
}
