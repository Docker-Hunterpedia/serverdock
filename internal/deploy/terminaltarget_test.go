package deploy

import (
	"context"
	"strings"
	"testing"
)

// A terminal opens in a running container of the app, on this server (plan 0047).
func TestTerminalTarget(t *testing.T) {
	st := openStore(t)
	svc := addService(t, st, "api")
	d := addDeploy(t, st, svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	routes := NewRoutes(st, &fakeProxy{}, nil)
	cid := strings.Repeat("c", 64)
	c := Container{ID: cid, Service: svc, Deploy: d, State: StateRunning, IP: "10.250.0.2"}
	routes.Track(c)
	l := &LiveLogs{DB: st, Routes: routes}
	ctx := context.Background()
	target := func(want string) {
		t.Helper()
		service, container, err := l.TerminalTarget(ctx, "p/api", "")
		switch {
		case want == "":
			if err != nil || service != svc || container != cid {
				t.Error(service, container, err)
			}
		case err == nil || !strings.Contains(err.Error(), want) || container != "":
			t.Errorf("%q, %v; want %q", container, err, want)
		}
	}
	target("")
	c.State = "exited"
	routes.Track(c)
	target("not running")
	c.State = StateRunning
	routes.Track(c)
	mustExec(t, st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	target("this server only")
}
