package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The one rule of the state file's version (plan 0040).
func TestStateVersion(t *testing.T) {
	login := []proxyspec.SiteRules{{Logins: []proxyspec.Login{{User: "u", Hash: "h"}}}}
	for name, c := range map[string]struct {
		a    ApplyArgs
		want int
	}{
		"plain":         {ApplyArgs{}, 1},
		"guarded, open": {ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Guard: 1}}}, 1},
		"login":         {ApplyArgs{Rules: login}, 2},
		"closed domain": {ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Guard: 1, Closed: true}}, Rules: login}, 3},
		"closed port":   {ApplyArgs{Routes: []Route{{Port: 9000, Guard: 1, Closed: true}}}, 3},
		"tunnel":        {ApplyArgs{Tunnel: true}, 3},
		"block row":     {ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Block: true}}}, 3},
		"wildcard":      {ApplyArgs{Domains: []DomainSpec{{Host: "*.example.com"}}}, 3},
		"dns-01":        {ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Challenge: proxyspec.ChallengeDNS}}}, 3},
	} {
		if got := stateVersion(c.a); got != c.want {
			t.Errorf("%s: version %d, want %d", name, got, c.want)
		}
	}
}

// A saved closed app comes back closed, with its guard, on an agent that can protect it. One
// that cannot applies nothing of the file.
func TestAClosedAppIsRestoredClosed(t *testing.T) {
	dir := t.TempDir()
	store := NewProxyStateStore(dir)
	if saved, why := store.Save(ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning, Guard: 7, Closed: true}}}); !saved {
		t.Fatal(why)
	}
	b, _ := os.ReadFile(store.path)
	var env proxyStateFile
	if err := json.Unmarshal(b, &env); err != nil || env.V != 3 {
		t.Fatalf("%d %v", env.V, err)
	}
	put := func(context.Context, json.RawMessage, *agent.Out) (any, error) { return Empty{}, nil }
	for _, guard := range []Guard{fakeGuard{own: map[string]agent.Handler{agent.OpGuardPut: put}}, nil} {
		r := newStateRig(t, dir)
		h := &handlers{Deps: Deps{Remote: true, Proxy: r.ap, ProxyStore: r.store, Guard: guard, Log: slog.New(slog.DiscardHandler)}}
		applied := RestoreProxyState(context.Background(), r.store, h.proxyApply, h.Log)
		if applied != (guard != nil) {
			t.Fatalf("guard %v: applied %v", guard != nil, applied)
		}
		if guard != nil {
			if d := r.ap.want[0].TLS.Domains[0]; d.Guard != 7 || !d.Closed {
				t.Errorf("%+v", d)
			}
		}
	}
}

// The public ports keep guard and closed, whatever they answer with.
func TestAPortKeepsItsGuard(t *testing.T) {
	put := func(context.Context, json.RawMessage, *agent.Out) (any, error) { return Empty{}, nil }
	h := &handlers{Deps: Deps{Guard: fakeGuard{own: map[string]agent.Handler{agent.OpGuardPut: put}}}}
	got, err := h.appRoutes(ApplyArgs{Routes: []Route{
		{Port: 9000, Upstream: "10.250.7.2:80", Guard: 1, Closed: true},
		{Port: 9001, Page: PageNotRunning, Guard: 2},
		{Port: 9002, Page: PageMaintenance, Guard: 3, Closed: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range got {
		if r.Guard != int64(i+1) || r.Closed != (i != 1) {
			t.Errorf("%+v", r)
		}
	}
}

// A binary refuses a state of a later version whole, as an older one refuses version 3.
func TestALaterStateVersionIsRefused(t *testing.T) {
	store := NewProxyStateStore(t.TempDir())
	if err := os.WriteFile(store.path, []byte(`{"v":4,"args":{"routes":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.load(); !found || err == nil {
		t.Errorf("%v %v", found, err)
	}
}

// A protected state that cannot be saved never leaves an older file that a restart would
// serve.
func TestAnUnsavedProtectedStateRemovesTheOlderFile(t *testing.T) {
	open := ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com"}}}
	closed := ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Guard: 1, Closed: true}}}
	tooLarge := func(a ApplyArgs) ApplyArgs {
		a.Uploaded = []string{strings.Repeat("x", maxProxyStateBytes)}
		return a
	}
	busy := func(string) error { return errors.New("busy") }
	older := func() *ProxyStateStore {
		s := NewProxyStateStore(t.TempDir())
		if ok, why := s.Save(open); !ok {
			t.Fatal(why)
		}
		return s
	}
	// An unprotected state keeps the older file.
	s := older()
	if ok, _ := s.Save(tooLarge(open)); ok {
		t.Fatal("saved")
	}
	if _, found, err := s.load(); !found || err != nil {
		t.Error(found, err)
	}
	for name, fail := range map[string]func(*ProxyStateStore) (bool, string){
		"write":  func(s *ProxyStateStore) (bool, string) { return s.Save(tooLarge(closed)) },
		"config": func(s *ProxyStateStore) (bool, string) { return s.MarkStale(closed) },
	} {
		s := older()
		ok, why := fail(s)
		if _, found, _ := s.load(); ok || found || !strings.Contains(why, "wait for the hub") {
			t.Error(name, ok, found, why)
		}
		// Not removable: emptied, which is never applied.
		s = older()
		s.remove = busy
		fail(s)
		if b, err := os.ReadFile(s.path); err != nil || len(b) != 0 {
			t.Error(name, len(b), err)
		}
	}
	// A wildcard or a block row alone keeps the older file (block keeps it safe, plan 0041);
	// with a protected app beside them it goes, so nothing is served after a restart.
	names := []DomainSpec{{Host: "*.example.com", Challenge: "dns-01"}, {Host: "b.example.com", Block: true}}
	s = older()
	s.MarkStale(ApplyArgs{Domains: names})
	if _, found, err := s.load(); !found || err != nil {
		t.Error("names alone:", found, err)
	}
	for app, keeps := range map[DomainSpec]bool{
		{Host: "c.example.com", Guard: 1}:               true, // closes nothing
		{Host: "c.example.com", Guard: 1, Closed: true}: false,
		{Host: "c.example.com", Via: "tunnel"}:          false,
	} {
		s = older()
		s.MarkStale(ApplyArgs{Domains: append(slices.Clone(names), app)})
		if _, found, _ := s.load(); found != keeps {
			t.Error("mixed:", app, found)
		}
	}
	// Neither removable nor emptiable: said so. A directory in the file's place.
	s = older()
	s.remove = busy
	if err := errors.Join(os.Remove(s.path), os.Mkdir(s.path, 0o700)); err != nil {
		t.Fatal(err)
	}
	if ok, why := s.Save(closed); ok || !strings.Contains(why, "could not be removed") {
		t.Error(ok, why)
	}
}

// An apply that timed out or was cancelled may have landed: the older file must not open the
// app after a restart.
func TestAnUnfinishedProtectedApplyRemovesTheOlderFile(t *testing.T) {
	for _, failed := range []error{context.DeadlineExceeded, context.Canceled} {
		for _, closed := range []bool{false, true} {
			dir := t.TempDir()
			r := newStateRig(t, dir)
			guard := fakeGuard{own: map[string]agent.Handler{agent.OpGuardPut: func(context.Context, json.RawMessage, *agent.Out) (any, error) { return Empty{}, nil }}}
			h := &handlers{Deps: Deps{Remote: true, Proxy: r.ap, ProxyStore: r.store, Guard: guard, Log: slog.New(slog.DiscardHandler)}}
			if ok, why := r.store.Save(ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning}}}); !ok {
				t.Fatal(why)
			}
			r.ap.err = failed
			raw, _ := json.Marshal(ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning, Guard: 7, Closed: closed}}})
			if _, err := h.proxyApply(context.Background(), raw, nil); err == nil {
				t.Fatal("applied")
			}
			if _, found, _ := r.store.load(); found == closed {
				t.Errorf("%v, closed %v: the older file is there: %v", failed, closed, found)
			}
		}
	}
}
