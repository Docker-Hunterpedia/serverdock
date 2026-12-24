package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const unservedCopies = "one container per service"

// A queued snapshot with a shape nothing serves yet fails before the pull: nothing is
// created, stopped or removed, and the old version stays.
func TestAShapeNothingServesFailsBeforeAnyChange(t *testing.T) {
	for name, c := range map[string]struct {
		mod  snapMod
		want string
	}{
		"replicas":  {func(s *Snapshot) { s.Replicas = 3 }, unservedCopies},
		"a process": {func(s *Snapshot) { s.Processes = []Process{proc("worker")} }, unservedCopies},
		"static":    {func(s *Snapshot) { s.Static, s.Health.Kind = &StaticSpec{Dir: "/site"}, HealthRunning }, staticUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			old := g.live(g.svc, 1, "10.250.0.2")
			oldID := g.containerOf(old).id
			g.start(false)
			d, job := g.deploy(g.svc, c.mod)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			if r := g.row(d); r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, c.want) {
				t.Errorf("%+v", r)
			}
			for _, op := range []string{"pull", "create", "start", "stop", "remove"} {
				if n := g.ops.count(op); n != 0 {
					t.Errorf("%s ran %d times", op, n)
				}
			}
			if f := g.ops.find(oldID); f == nil || !f.running {
				t.Error("the old version does not run")
			}
		})
	}
}

// The same is refused when the deploy is asked for: nothing is queued.
func TestAShapeNothingServesIsNotQueued(t *testing.T) {
	for name, c := range map[string]struct{ set, want string }{
		"replicas":  {`replicas = 3`, unservedCopies},
		"a process": {`processes_json = ?`, unservedCopies},
	} {
		t.Run(name, func(t *testing.T) {
			g := newCfgRig(t)
			g.fixture(1, snapWith(nil), true)
			var args []any
			if strings.Contains(c.set, "?") {
				raw, err := json.Marshal([]Process{proc("worker")})
				if err != nil {
					t.Fatal(err)
				}
				args = append(args, string(raw))
			}
			if _, err := g.st.W.Exec(`UPDATE services SET `+c.set, args...); err != nil {
				t.Fatal(err)
			}
			for _, a := range []string{"services.deploy", "services.redeploy"} {
				if _, err := g.invoke(rigWrite, a, m{"service": "p/web"}); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s: %v", a, err)
				}
			}
			var n int
			if err := g.st.R.QueryRowContext(context.Background(), `SELECT count(*) FROM jobs`).Scan(&n); err != nil || n != 0 {
				t.Errorf("%d jobs queued, %v", n, err)
			}
		})
	}
}

// A held forward is never one to open, and an unreadable table is an error, not "none".
func TestForwardsToOpenFailsClosed(t *testing.T) {
	st := openStore(t)
	app := addService(t, st, "web")
	mustExec(t, st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, held, created_at, updated_at)
		VALUES (?, 'tcp', 5000, 4000, 'plain', '["192.0.2.0/24"]', 0, 1, 1), (?, 'tcp', 5001, 4001, 'plain', '["192.0.2.0/24"]', 1, 1, 1)`, app, app)
	list, err := forwardsToOpen(t.Context(), st.R)
	if err != nil || len(list) != 1 || list[0].database {
		t.Fatalf("%+v %v", list, err)
	}
	st.Close()
	if _, err := DatabaseAccessOpen(t.Context(), st.R); err == nil {
		t.Error("an unreadable database was read as closed")
	}
}
