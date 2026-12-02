package dockerapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Concurrent POSTs through the client's own transport never fail on its idle-connection
// limit. With MaxIdleConns: 1 (the earlier setting) this failed a few times per run with
// "putIdleConn: too many idle connections", and a deploy's container start failed on it in CI.
func TestIdleLimitDoesNotBreakConcurrentPosts(t *testing.T) {
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		// The handler MUST stay bodyless (204): Go puts the connection back in the idle pool
		// before it delivers a bodyless response, and that window is what this test exercises.
		// With a body the test passes without testing anything.
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	c := New(sock)
	t.Cleanup(c.Close)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Go(func() {
			for i := 0; i < 2000; i++ {
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://docker/containers/x/start", strings.NewReader("{}"))
				resp, err := c.hc.Do(req)
				if err != nil {
					errs <- err
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
