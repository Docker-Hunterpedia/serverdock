package dockerapi

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// swarmDaemon answers GET /services with one status and body.
func swarmDaemon(t *testing.T, status int, body string) *Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.45")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/services"):
			w.WriteHeader(status)
			io.WriteString(w, body)
		default:
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return New(sock)
}

func TestServiceNames(t *testing.T) {
	got, err := swarmDaemon(t, 200, `[{"Spec":{"Name":"dokploy-postgres"}},{"Spec":{"Name":"dokploy"}}]`).ServiceNames(context.Background())
	if err != nil || !slices.Equal(got, []string{"dokploy", "dokploy-postgres"}) {
		t.Fatalf("%v %v", got, err)
	}
	// Not a Swarm manager: nothing to list, and no error.
	got, err = swarmDaemon(t, 503, `{"message":"This node is not a swarm manager."}`).ServiceNames(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := swarmDaemon(t, 500, `{"message":"boom"}`).ServiceNames(context.Background()); err == nil {
		t.Fatal("a failure read as an empty list")
	}
}
