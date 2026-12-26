package deploy

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

type recLogSrc struct{ asked []string }

func (f *recLogSrc) Logs(_ context.Context, c string, _ int) (io.ReadCloser, error) {
	f.asked = append(f.asked, c)
	return io.NopCloser(strings.NewReader("hello\n")), nil
}
func (f *recLogSrc) LogsOnce(ctx context.Context, c string, n int) (io.ReadCloser, error) {
	return f.Logs(ctx, c, n)
}

type fakeLogServers struct {
	routes   *Routes
	src      *recLogSrc
	err      error
	released int
}

func (f *fakeLogServers) LogView(context.Context, string) (*Routes, LiveLogSource, func(), error) {
	if f.err != nil {
		return f.routes, nil, nil, f.err
	}
	return f.routes, f.src, func() { f.released++ }, nil
}

// A remote service's output is read from ITS server's state map and session, never from this
// server's agent; a stream's lease ends with the stream; an offline server says so.
func TestRemoteLogsUseThatServersSessionAndState(t *testing.T) {
	st := openStore(t)
	svc := addService(t, st, "api")
	mustExec(t, st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	d := addDeploy(t, st, svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	remote := NewRoutes(st, &fakeProxy{}, nil)
	cid := strings.Repeat("c", 64)
	remote.Track(Container{ID: cid, Service: svc, Deploy: d, State: StateRunning, IP: "10.250.0.2"})
	local := &recLogSrc{}
	fs := &fakeLogServers{routes: remote, src: &recLogSrc{}}
	l := &LiveLogs{DB: st, Routes: NewRoutes(st, &fakeProxy{}, nil), Src: local, Servers: fs, Secrets: noSecrets}

	rc, _, err := l.Open(context.Background(), "p/api", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs.src.asked) != 1 || fs.src.asked[0] != cid || len(local.asked) != 0 {
		t.Fatalf("remote %v, local %v", fs.src.asked, local.asked)
	}
	if fs.released != 0 {
		t.Fatal("the lease ended before the stream")
	}
	rc.Close()
	if fs.released != 1 {
		t.Fatalf("lease released %d times", fs.released)
	}
	// Offline: a stated refusal, nothing asked of this server's agent.
	fs.err = serr("web1", ErrServerOffline)
	_, _, err = l.Open(context.Background(), "p/api", "", 10)
	var ue *actions.UserError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "web1") || len(local.asked) != 0 {
		t.Fatalf("%v", err)
	}
	// No Servers wired: refused, not read locally.
	l.Servers = nil
	if _, _, err := l.Open(context.Background(), "p/api", "", 10); err == nil || len(local.asked) != 0 {
		t.Fatalf("%v", err)
	}
}
