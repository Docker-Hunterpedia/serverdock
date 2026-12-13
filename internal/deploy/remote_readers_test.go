package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// addRemoteService adds a project on server "edge1" with one service that has a public port,
// an app domain and a live deploy with an address.
func addRemoteService(t *testing.T, g *topRig) int64 {
	t.Helper()
	st := g.st
	mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('edge1', 'pending', 'x', 'x')`)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at, server_name) VALUES (2, 'rp', 'x', 'edge1')`)
	res, err := st.W.Exec(`INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at, public_port, container_port)
		VALUES (2, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x', 8099, 80)`)
	if err != nil {
		t.Fatal(err)
	}
	svc, _ := res.LastInsertId()
	dep := addDeploy(t, st, svc, 1, "succeeded", "10.9.9.9")
	mustExec(t, st, `UPDATE deploys SET image_id = 'sha256:remote', server_name = 'edge1' WHERE id = ?`, dep)
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	mustExec(t, st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('remote.example.com', 'app', ?, 'x')`, svc)
	return svc
}

func TestRemoteRowsNeverReachLocalReaders(t *testing.T) {
	g := newTopRig(t, false)
	g.svc("local", "1", "1")
	rsvc := addRemoteService(t, g)
	ctx := context.Background()

	r := NewRoutes(g.st, nil, nil)
	rows, err := r.rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range rows {
		if x.ip == "10.9.9.9" {
			t.Fatalf("remote route row reached the local route list: %+v", x)
		}
	}
	drows, err := r.domainRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(drows) != 0 {
		t.Fatalf("remote domain reached the local route list: %+v", drows)
	}

	rc := &Reconciler{cfg: ReconcilerConfig{DB: g.st}}
	svcs, err := rc.loadServices(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svcs[rsvc]; ok {
		t.Fatal("remote service reached the reconciler")
	}
	if one, err := rc.loadServices(ctx, rsvc); err != nil || len(one) != 0 {
		t.Fatalf("only=remote: %v %v", one, err)
	}

	ks, err := keepSet(ctx, g.st.R)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ks["sha256:remote"]; ok {
		t.Fatal("remote image reached the local keep set")
	}

	rw := &RestartWatch{d: RestartWatchDeps{DB: g.st}}
	live, err := rw.liveServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range live {
		if s.id == rsvc {
			t.Fatal("remote service reached the restart watch")
		}
	}
}

func TestRemoteMetricsNotAvailableNeverZero(t *testing.T) {
	g := newTopRig(t, false)
	addRemoteService(t, g)
	_, err := g.reg.Invoke(context.Background(), readTok, "metrics.service", json.RawMessage(`{"service":"rp/web"}`), actions.Options{})
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Kind != actions.ErrConflict {
		t.Fatalf("want a conflict, got %v", err)
	}
	g.svc("local", "1", "1")
	if _, r := g.top(readTok); r == "" {
		t.Fatal("empty top")
	} else if want := "rp/web"; contains(r, want) {
		t.Fatalf("metrics.top lists a remote service: %s", r)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
