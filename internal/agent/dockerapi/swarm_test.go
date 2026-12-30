package dockerapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// swarmDaemon answers GET /services and /services/<id> with one status and body.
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
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/services"):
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

func TestServiceInspect(t *testing.T) {
	const id = "abcdefghij0123456789klmno"
	body := `{"ID":"` + id + `","CreatedAt":"2026-12-01T08:00:00.500Z","Version":{"Index":42},"Spec":{"TaskTemplate":{"ContainerSpec":{"Image":"web:1","Env":["A=invented"]}}}}`
	got, err := swarmDaemon(t, 200, body).ServiceInspect(context.Background(), id)
	if err != nil || got != (ServiceRef{ID: id, Created: "2026-12-01T08:00:00.5Z", Image: "web:1", Version: 42}) {
		t.Fatalf("%+v %v", got, err)
	}
	for state, want := range map[string]bool{"updating": true, "paused": true, "rollback_started": true, "completed": false, "rollback_completed": false} {
		busy := strings.Replace(body, `"Spec"`, `"UpdateStatus":{"State":"`+state+`"},"Spec"`, 1)
		if got, err := swarmDaemon(t, 200, busy).ServiceInspect(context.Background(), id); err != nil || got.Updating != want {
			t.Errorf("%s: %+v %v", state, got, err)
		}
	}
	if _, err := swarmDaemon(t, 404, `{"message":"no"}`).ServiceInspect(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}
	// Another service's answer, or an id that is no id, is refused.
	if _, err := swarmDaemon(t, 200, body).ServiceInspect(context.Background(), "zzzzzzzzzz0123456789klmno"); err == nil {
		t.Error("another service's answer was taken")
	}
	for _, bad := range []string{"", "../containers/x", id + "?x=1"} {
		if _, err := New("/nonexistent").ServiceInspect(context.Background(), bad); err == nil {
			t.Errorf("%q", bad)
		}
	}
}
