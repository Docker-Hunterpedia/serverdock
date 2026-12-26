package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// fakeHooks accepts a delivery whose X-Test-Sig is "ok".
type fakeHooks struct{ bodies []int }

func (f *fakeHooks) verify(h http.Header, body []byte, target string) ([]webhook.Call, error) {
	f.bodies = append(f.bodies, len(body))
	if h.Get("X-Test-Sig") != "ok" {
		return nil, webhook.ErrUnauthorized
	}
	return []webhook.Call{{ActorID: "hook:x", Target: target, Action: "builds.start", Input: json.RawMessage(`{"service":"` + target + `"}`)}}, nil
}
func (f *fakeHooks) Generic(_ context.Context, id string, h http.Header, body []byte) ([]webhook.Call, error) {
	return f.verify(h, body, "p/"+id)
}
func (f *fakeHooks) GitHub(_ context.Context, h http.Header, body []byte) ([]webhook.Call, error) {
	return f.verify(h, body, "p/gh")
}

// recordingActions records each Invoke's actor and answers like builds.start.
type recordingActions struct {
	mu     sync.Mutex
	actors []actions.Actor
	names  []string
}

func (r *recordingActions) Invoke(_ context.Context, a actions.Actor, name string, raw json.RawMessage, _ actions.Options) (actions.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actors = append(r.actors, a)
	r.names = append(r.names, name)
	return actions.Result{Out: map[string]any{"status": "queued"}}, nil
}
func (r *recordingActions) Lookup(string) (actions.Info, bool) { return actions.Info{}, false }
func (r *recordingActions) List() []actions.Info               { return nil }

// A call that failed is forgotten, so the sender can repeat the delivery; one that ran is not.
func TestHookForgetsOnlyWhatFailed(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{{nil, 0}, {actions.Conflict("the queue is full"), 1}, {fmt.Errorf("x: %w", audit.ErrAuditOutcome), 0}} {
		forgot := 0
		srv := New(Config{Hooks: &forgetHooks{f: func(context.Context) error { forgot++; return nil }}, Actions: &failingActions{err: tc.err}})
		r := httptest.NewRequest("POST", "/api/v1/hooks/abc", strings.NewReader("{}"))
		r.Host = "127.0.0.1:8443"
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		if rec.Code != 202 || forgot != tc.want || strings.Contains(rec.Body.String(), `"accepted":1`) != (tc.want == 0) {
			t.Errorf("%v: %d %s, forgotten %d times", tc.err, rec.Code, rec.Body, forgot)
		}
	}
}

// Plan 0045: a pull request's event that was not recorded is answered with an error, so that
// the Git host's list shows it; the delivery is forgotten, so sending it again is accepted.
func TestHookPreviewEventThatFailed(t *testing.T) {
	forgot := 0
	fail := &failingActions{err: errors.New("database is locked")}
	srv := New(Config{Hooks: &forgetHooks{action: webhook.PullAction, f: func(context.Context) error { forgot++; return nil }}, Actions: fail})
	send := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/hooks/abc", strings.NewReader("{}"))
		r.Host = "127.0.0.1:8443"
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec
	}
	if rec := send(); rec.Code != 503 || forgot != 1 {
		t.Fatalf("%d %s, forgotten %d times", rec.Code, rec.Body, forgot)
	}
	// A refusal (the quota, a time in the future) does not get better by sending it again at
	// once: it is answered as before.
	for _, err := range []error{actions.RateLimited("too many pull request events; try again later"), actions.InvalidInput("the pull request's time is in the future")} {
		fail.err = err
		if rec := send(); rec.Code != 202 {
			t.Errorf("%v: %d", err, rec.Code)
		}
	}
	// ServerDock itself refusing changes, during its own update, is not such a refusal.
	fail.err = actions.Unavailable(actions.ErrWritesClosed)
	if rec := send(); rec.Code != 503 {
		t.Errorf("while updating: %d", rec.Code)
	}
	forgot = 1
	fail.err = nil
	if rec := send(); rec.Code != 202 || !strings.Contains(rec.Body.String(), `"accepted":1`) || forgot != 1 {
		t.Errorf("sent again: %d %s, forgotten %d times", rec.Code, rec.Body, forgot)
	}
}

type forgetHooks struct {
	action string

	fakeHooks
	f func(context.Context) error
}

func (h *forgetHooks) Generic(context.Context, string, http.Header, []byte) ([]webhook.Call, error) {
	return []webhook.Call{{ActorID: "abc", Target: "p/abc", Action: cmp.Or(h.action, "builds.start"), Forget: h.f}}, nil
}

type failingActions struct {
	recordingActions
	err error
}

func (a *failingActions) Invoke(context.Context, actions.Actor, string, json.RawMessage, actions.Options) (actions.Result, error) {
	return actions.Result{}, a.err
}

func TestHookRoutes(t *testing.T) {
	h := &fakeHooks{}
	ra := &recordingActions{}
	srv := New(Config{Hooks: h, Actions: ra})
	send := func(path, sig, body string, extra map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Host = "127.0.0.1:8443"
		r.Header.Set("Content-Type", "application/json")
		if sig != "" {
			r.Header.Set("X-Test-Sig", sig)
		}
		for k, v := range extra {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec
	}
	// A verified generic delivery runs builds.start as the webhook actor bound to one service.
	rec := send("/api/v1/hooks/abc", "ok", `{}`, nil)
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"accepted":1`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if a := ra.actors[0]; a.Kind() != actions.KindWebhook || a.BoundTarget() != "p/abc" || ra.names[0] != "builds.start" {
		t.Fatalf("%+v %s", a, ra.names[0])
	}
	rec = send("/api/v1/hooks/github", "ok", `{}`, nil)
	if rec.Code != 202 || ra.actors[1].BoundTarget() != "p/gh" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// A cookie or a bearer token changes nothing: the signature is the only credential.
	rec = send("/api/v1/hooks/abc", "", `{}`, map[string]string{"Authorization": "Bearer sd_whatever", "Cookie": SessionCookie + "=x"})
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), "could not be verified") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// Over 1 MiB is refused before verification.
	n := len(h.bodies)
	rec = send("/api/v1/hooks/abc", "ok", `{"x":"`+strings.Repeat("a", webhook.MaxBody)+`"}`, nil)
	if rec.Code != 413 || len(h.bodies) != n {
		t.Fatalf("%d (verified %d times)", rec.Code, len(h.bodies)-n)
	}
	// A foreign Origin is refused like on every unsafe route.
	rec = send("/api/v1/hooks/abc", "ok", `{}`, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != 403 {
		t.Fatalf("origin: %d", rec.Code)
	}
	// Repeated failures from one address are stopped before verification.
	limited := false
	for i := 0; i < 40; i++ {
		if send("/api/v1/hooks/abc", "bad", `{}`, nil).Code == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("failed deliveries are not rate limited")
	}
	// Without a verifier the routes answer 404.
	off := New(Config{Actions: ra})
	r := httptest.NewRequest("POST", "/api/v1/hooks/abc", strings.NewReader(`{}`))
	r.Host = "127.0.0.1:8443"
	r.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	off.Handler().ServeHTTP(rr, r)
	if rr.Code != 404 {
		t.Fatalf("no verifier: %d", rr.Code)
	}
}
