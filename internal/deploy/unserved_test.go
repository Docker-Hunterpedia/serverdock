package deploy

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A queued snapshot with a shape nothing serves yet fails before the pull: nothing is
// created, stopped or removed, and the old version stays.
func TestAShapeNothingServesFailsBeforeAnyChange(t *testing.T) {
	for name, c := range map[string]struct {
		mod  snapMod
		want string
	}{
		"static": {func(s *Snapshot) { s.Static, s.Health.Kind = &StaticSpec{Dir: "/site"}, HealthRunning }, staticUnavailable},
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
