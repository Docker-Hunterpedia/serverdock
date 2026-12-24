package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0011 (M8): the live log WebSocket route.

type liveIn struct {
	Service string `json:"service"`
}

func (liveIn) Validate() error { return nil }

type liveOut struct {
	Service string `json:"service"`
	Ready   bool   `json:"ready"`
	Note    string `json:"note,omitempty"`
}

type fakeOpener struct{ opened chan struct{} }

func (f fakeOpener) Open(ctx context.Context, ref, _ string, tail int) (io.ReadCloser, func(string) string, error) {
	if ref != "shop/api" {
		return nil, nil, errors.New("wrong service")
	}
	pr, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, "line one\nthe password is SECRET-XYZ\n")
		close(f.opened)
		<-ctx.Done()
		pw.Close()
	}()
	return pr, func(s string) string { return strings.ReplaceAll(s, "SECRET-XYZ", "[hidden]") }, nil
}

func liveFixture(t *testing.T, ready bool) (*fixture, *httptest.Server, fakeOpener, *int) {
	t.Helper()
	f := newFixture(t, true)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	gates := 0
	actions.Register(reg, actions.Def[liveIn, liveOut]{Name: "logs.live", Summary: "gate", Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in liveIn) string { return in.Service },
		Execute: func(_ context.Context, _ actions.Call, in liveIn) (liveOut, error) {
			gates++
			if !ready {
				return liveOut{Service: in.Service, Note: "the service has no live container"}, nil
			}
			return liveOut{Service: in.Service, Ready: true}, nil
		}})
	op := fakeOpener{opened: make(chan struct{})}
	f.srv = New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Sessions: f.as, Actions: reg, LiveLogs: op, Tokens: NewTokenVerifier(f.as)})
	f.h = f.srv.Handler()
	ts := httptest.NewServer(f.h)
	t.Cleanup(ts.Close)
	return f, ts, op, &gates
}

func TestLiveLogsStreamsCleanedLinesToASession(t *testing.T) {
	f, ts, op, gates := liveFixture(t, true)
	host := strings.TrimPrefix(ts.URL, "http://")
	hdr := http.Header{}
	hdr.Set("Origin", "https://"+host)
	hdr.Set("Cookie", SessionCookie+"="+f.session)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+host+"/api/v1/services/shop/api/logs/live?tail=50", &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	<-op.opened
	var got strings.Builder
	for !strings.Contains(got.String(), "password") {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v (so far %q)", err, got.String())
		}
		got.Write(b)
	}
	if strings.Contains(got.String(), "SECRET-XYZ") || !strings.Contains(got.String(), "line one\n") || !strings.Contains(got.String(), "[hidden]") {
		t.Fatalf("got %q", got.String())
	}
	if *gates != 1 {
		t.Fatalf("the logs.live gate ran %d times", *gates)
	}
}

// An open stream checks its session on a timer: once the session is revoked the
// stream closes (L3).
func TestLiveLogsCloseWhenTheSessionEnds(t *testing.T) {
	old := liveSessionCheck
	liveSessionCheck = 50 * time.Millisecond
	t.Cleanup(func() { liveSessionCheck = old })
	f, ts, op, _ := liveFixture(t, true)
	host := strings.TrimPrefix(ts.URL, "http://")
	hdr := http.Header{}
	hdr.Set("Origin", "https://"+host)
	hdr.Set("Cookie", SessionCookie+"="+f.session)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+host+"/api/v1/services/shop/api/logs/live", &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	<-op.opened
	if _, _, err := c.Read(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.as.RevokeSession(context.Background(), f.session); err != nil {
		t.Fatal(err)
	}
	for {
		_, _, err := c.Read(ctx)
		if err == nil {
			continue
		}
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("the stream ended with %v, want the session-ended close", err)
		}
		return
	}
}

func TestLiveLogsRefusals(t *testing.T) {
	f, ts, _, gates := liveFixture(t, true)
	host := strings.TrimPrefix(ts.URL, "http://")
	try := func(name string, mod func(h http.Header), wantStatus int) {
		t.Helper()
		hdr := http.Header{}
		hdr.Set("Origin", "https://"+host)
		hdr.Set("Cookie", SessionCookie+"="+f.session)
		mod(hdr)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, resp, err := websocket.Dial(ctx, "ws://"+host+"/api/v1/services/shop/api/logs/live", &websocket.DialOptions{HTTPHeader: hdr})
		if err == nil {
			c.CloseNow()
			t.Errorf("%s: the upgrade was accepted", name)
			return
		}
		if resp == nil || resp.StatusCode != wantStatus {
			code := 0
			if resp != nil {
				code = resp.StatusCode
			}
			t.Errorf("%s: status %d, want %d", name, code, wantStatus)
		}
	}
	try("no session", func(h http.Header) { h.Del("Cookie") }, http.StatusUnauthorized)
	try("cross-site origin", func(h http.Header) { h.Set("Origin", "https://evil.example") }, http.StatusForbidden)
	try("no origin", func(h http.Header) { h.Del("Origin") }, http.StatusForbidden)
	try("app origin on the panel address", func(h http.Header) { h.Set("Origin", "http://"+host) }, http.StatusForbidden)
	try("a bearer token", func(h http.Header) { h.Del("Cookie"); h.Set("Authorization", "Bearer sd_x") }, http.StatusBadRequest)
	if *gates != 0 {
		t.Fatalf("the gate ran for a refused request (%d)", *gates)
	}
}

func TestLiveLogsNoContainerIsAConflictBeforeTheUpgrade(t *testing.T) {
	f, ts, _, _ := liveFixture(t, false)
	host := strings.TrimPrefix(ts.URL, "http://")
	hdr := http.Header{}
	hdr.Set("Origin", "https://"+host)
	hdr.Set("Cookie", SessionCookie+"="+f.session)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws://"+host+"/api/v1/services/shop/api/logs/live", &websocket.DialOptions{HTTPHeader: hdr})
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("%v %v", err, resp)
	}
}
