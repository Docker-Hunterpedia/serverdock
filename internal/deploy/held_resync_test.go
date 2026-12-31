package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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

// What names a project or a domain is held too.
func TestChangesThatNameAHeldAppAnotherWay(t *testing.T) {
	c := newCfgRig(t)
	mustExec(t, c.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('a.example.com', 'app', ?, 'x')`, c.svc)
	holdService(t, c.st, c.svc, "starting")
	for action, in := range map[string]m{
		"projects.clone":            {"from": "p", "to": "p2", "secrets": "copy"},
		"services.create":           {"project": "p", "name": "more", "image_ref": "nginx:1"},
		"environments.create":       {"project": "p", "name": "staging", "secrets": "names"},
		"domains.remove":            {"name": "A.Example.com"},
		"domains.retry":             {"name": "a.example.com"},
		"domains.set_test_certs":    {"name": "a.example.com", "on": true},
		"domains.use_automatic":     {"name": "a.example.com"},
		"certificates.site_request": {"name": "a.example.com"},
		"certificates.site_install": {"name": "a.example.com", "chain_pem": "x"},
		"services.set_maintenance":  {"service": "p/web", "on": true},
	} {
		_, err := c.invoke(adminActor(), action, in)
		if err == nil || !strings.Contains(err.Error(), "adoption of shop") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if n := c.rows(`SELECT count(*) FROM services`); n != 1 {
		t.Error("a refused call made a service:", n)
	}
}

// A returned app can be deleted, and the job of the delete runs to its end.
func TestAReturnedAppCanBeDeleted(t *testing.T) {
	for _, way := range []string{"services.delete", "environments.delete", "projects.delete"} {
		t.Run(way, func(t *testing.T) {
			g := newRRig(t)
			g.liveViaStore()
			g.start(false)
			g.services()
			service, ref := g.svc, "p/web"
			if way == "environments.delete" {
				mustExec(t, g.st, `INSERT INTO projects(name, environment, environment_of, created_at) VALUES ('p-staging', 'staging', 'p', 'x')`)
				var pid int64
				g.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'p-staging'`).Scan(&pid)
				service, ref = addServiceTo(t, g.st, pid, "web"), "p-staging/web"
			}
			holdService(t, g.st, service, "returned")
			a := g.adminSession("sess-del", time.Now().Add(time.Minute))
			var job int64
			if way == "projects.delete" {
				res, err := g.reg.Invoke(context.Background(), a, way, []byte(`{"project":"p","services":["web"]}`), actions.Options{Confirm: "p"})
				if err != nil {
					t.Fatal(err)
				}
				job = res.Out.(ProjectDeleteOut).Queued[0].Job
			} else if way == "services.delete" {
				out, err := g.deleteAs(a, ref, ref)
				if err != nil {
					t.Fatal(err)
				}
				job = out.Job
			} else {
				res, err := g.reg.Invoke(context.Background(), a, way, []byte(`{"project":"p-staging","services":["web"]}`), actions.Options{Confirm: "p-staging"})
				if err != nil {
					t.Fatal(err)
				}
				job = res.Out.(EnvironmentDeleteOut).Queued[0].Job
			}
			if s := g.wait(job); s != jobs.StateSucceeded {
				t.Fatal(s, g.jobError(job))
			}
			if n := g.rows(`SELECT count(*) FROM services WHERE id = ?`, service); n != 0 {
				t.Error("the service is still there")
			}
		})
	}
}

// heldQueue answers as the job queue does when an adoption took the app between a request's
// checks and its enqueue.
type heldQueue struct{ DeployQueue }

var takenMeanwhile = &jobs.HeldError{Adoption: 1, State: jobs.AdoptionStarting, Source: "shop"}

func (heldQueue) EnqueueDeploy(context.Context, jobs.NewDeploy) (jobs.Enqueued, error) {
	return jobs.Enqueued{}, takenMeanwhile
}

func (heldQueue) EnqueueAutoUpdateDeploy(context.Context, jobs.NewAutoUpdateDeploy) (jobs.Enqueued, error) {
	return jobs.Enqueued{}, takenMeanwhile
}

func TestAHeldAppAtTheEnqueueIsAPlainRefusal(t *testing.T) {
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Box, d.Jobs = testBox(t, 7), heldQueue{d.Jobs} })
	open(t, g.r)
	g.create("shop", "web", nil)
	_, err := g.reg.Invoke(context.Background(), adminActor(), "services.deploy", []byte(`{"service":"shop/web"}`), actions.Options{})
	refusedWith(t, "deploy", err, "adoption of shop")

	r := newAURun(t)
	r.hk.Queue = heldQueue{}
	out := r.run()
	if len(out.Services) != 1 || out.Services[0].Outcome != "skipped" || !strings.Contains(out.Services[0].Detail, "adoption") {
		t.Fatalf("%+v", out.Services)
	}
}

// Plan 0051: deleting the project deletes every app in it, so an adoption that is not finished
// refuses it before anything is queued, also with volumes ticked.
func TestAnAdoptedAppKeepsItsProject(t *testing.T) {
	for _, state := range []string{"starting", "returning"} {
		t.Run(state, func(t *testing.T) {
			g := newRRig(t)
			g.liveViaStore()
			g.start(false)
			g.services()
			holdService(t, g.st, g.svc, state)
			jobsBefore := g.rows(`SELECT count(*) FROM jobs`)
			a := g.adminSession("sess-keep", time.Now().Add(time.Minute))
			_, err := g.reg.Invoke(context.Background(), a, "projects.delete", []byte(`{"project":"p","services":["web"],"delete_volumes":true,"volumes":["web/data"]}`), actions.Options{Confirm: "p"})
			refusedWith(t, "projects.delete", err, "adoption of shop")
			if n := g.rows(`SELECT count(*) FROM jobs`); n != jobsBefore {
				t.Error("something was queued")
			}
		})
	}
}
