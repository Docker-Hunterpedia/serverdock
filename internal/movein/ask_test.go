package movein

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestAsk(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	status, location := 200, ""
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Host+" "+r.TLS.ServerName+" "+r.Header.Get("Cookie")+r.Header.Get("Authorization"))
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	ask := func(s int, loc string) Answer {
		mu.Lock()
		status, location = s, loc
		mu.Unlock()
		return Ask(context.Background(), addr, host)
	}
	if a := ask(401, ""); a != (Answer{Answered: true, Status: 401}) {
		t.Errorf("%+v", a)
	}
	// The redirect is not followed; only another host's name is kept.
	for loc, want := range map[string]string{
		"https://login.example.com/x?token=invented": "login.example.com",
		"/signin":                         "",
		"https://" + host + "/signin":     "",
		"https://bad%20host.example.com/": "?",
	} {
		if a := ask(302, loc); a.RedirectHost != want || a.Status != 302 {
			t.Errorf("%q: %+v", loc, a)
		}
	}
	mu.Lock()
	for _, s := range seen {
		if s != "GET / "+host+" "+host+" " {
			t.Errorf("request %q", s)
		}
	}
	n := len(seen)
	mu.Unlock()
	if n != 5 {
		t.Errorf("%d requests", n)
	}
	// A name that is no host is never asked, and nothing listening is no answer.
	for _, h := range []string{"", "a/b", "a b", "a\r\nX: y", "..", "*.example.com", "user@example.com"} {
		if a := Ask(context.Background(), addr, h); a.Answered {
			t.Errorf("%q was asked", h)
		}
	}
	srv.Close()
	if a := Ask(context.Background(), addr, host); a.Answered {
		t.Errorf("%+v", a)
	}
}
