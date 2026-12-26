package dockerapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A request that ends after Close (a clean-up that outlives its caller, say) keeps no idle
// connection: nothing would ever close it. Before Close one is kept.
func TestNoConnectionStaysOpenAfterClose(t *testing.T) {
	dir, err := os.MkdirTemp("", "sd") // a socket's path must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var open atomic.Int32
	entered, let := make(chan struct{}), make(chan struct{})
	srv := &http.Server{ConnState: func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			entered <- struct{}{}
			<-let
		}
		_, _ = io.WriteString(w, "{}")
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	c := New(sock)
	ctx := context.Background()
	get := func(path string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
		resp, err := c.hc.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	want := func(when string, n int32) {
		t.Helper()
		for i := 0; open.Load() != n && i < 300; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if got := open.Load(); got != n {
			t.Errorf("%s: %d connections open, want %d", when, got, n)
		}
	}
	get("/a")
	want("before Close", 1)
	done := make(chan struct{})
	go func() { defer close(done); get("/slow") }()
	<-entered
	c.Close()
	get("/b") // the client stays usable
	want("a request after Close, one still running", 1)
	close(let)
	<-done
	want("all requests ended after Close", 0)

	// Close falls between the request's start and its look for a connection.
	c = New(sock)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) { c.Close() }})
	get("/c")
	want("closed just as a request starts", 0)
}
