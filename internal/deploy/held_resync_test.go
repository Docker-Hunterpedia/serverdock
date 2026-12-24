package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// holdService makes an adoption by hand, in state, that holds the service.
func holdService(t *testing.T, st *store.Store, service int64, state string) {
	t.Helper()
	res, err := st.W.Exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('p', 'shop', 'd', '{}', ?, 'x')`, state)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	mustExec(t, st, `INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, service_id, image_id, image_digest, was_running, restart_name)
		VALUES (?, ?, 'old', 'x', 'x', 0, ?, 'i', 'd', 1, 'always')`, id, strings.Repeat("e", 64), service)
}

// The resync neither starts nor removes anything of a held service (plan 0044).
func TestResyncLeavesAHeldServiceAlone(t *testing.T) {
	g := newRecRig(t, nil)
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	holdService(t, g.st, g.svc, "returning")
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("the held service's container was touched: %+v", c)
	}
	mustExec(t, g.st, `UPDATE adoptions SET state = 'adopted'`)
	g.resync(true)
	if c := g.ops.find(id); c == nil || !c.running {
		t.Fatal("after the adoption it is started again")
	}
}

// Every change of a held service is refused at one place; reading it is not, and after the
// adoption it is an ordinary service.
func TestChangesOfAHeldServiceAreRefused(t *testing.T) {
	c := newCfgRig(t)
	holdService(t, c.st, c.svc, "starting")
	for action, in := range map[string]m{
		"services.set_command":     {"service": "p/web", "command": []string{"x"}},
		"services.set_run_options": {"service": "p/web", "run": m{"user": "1"}},
		"services.set_resources":   {"service": "p/web", "memory_mb": 64, "no_new_privileges": false},
		"services.env_set":         {"service": "p/web", "vars": []m{{"name": "A", "value": "1"}}},
		"services.set_processes":   {"service": "p/web", "replicas": 2},
		"services.update":          {"service": "p/web", "health": m{"kind": "running"}},
		"services.deploy":          {"service": "p/web"},
		"services.redeploy":        {"service": "p/web"},
		"cron.create":              {"service": "p/web", "name": "n", "schedule": "0 1 * * *", "command": []string{"x"}},
		"services.run_command":     {"service": "p/web", "command": []string{"x"}},
		"services.set_maintenance": {"service": "p/web", "on": true},
		"domains.add":              {"service": "p/web", "name": "a.example.com"},
		"services.set_public_port": {"service": "p/web", "public_port": 8081},
	} {
		_, err := c.invoke(adminActor(), action, in)
		if err == nil || !strings.Contains(err.Error(), "adoption of shop") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if _, err := c.invoke(adminActor(), "services.get", m{"service": "p/web"}); err != nil {
		t.Error(err)
	}
	mustExec(t, c.st, `UPDATE adoptions SET state = 'adopted'`)
	if _, err := c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": []string{"x"}}); err != nil {
		t.Error(err)
	}
}

// A scheduled job of a held service does not run.
func TestAScheduledJobOfAHeldService(t *testing.T) {
	r := newCronRig(t)
	holdService(t, r.st, r.svc, "returned")
	if _, _, skip, err := r.c.spec(context.Background(), cronJob{service: r.svc}); err != nil || !strings.Contains(skip, "given back") {
		t.Fatalf("%q %v", skip, err)
	}
}
