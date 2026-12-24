//go:build integration

package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// TestEnvironmentsInRealDocker (plan 0039, B): production and staging of one app with a database.
// They are on other networks with other passwords; SD_ENV is right in the container, and in a job
// before and after a redeploy; a write token promotes a built image; staging is deleted while
// production serves.
func TestEnvironmentsInRealDocker(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, itProjectNets(t, g, itPool(t)))
	box := testBox(t, 7)
	x.r.cfg.Box = box
	x.r.cfg.Secrets = (&Secrets{DB: x.st, Box: box}).For
	sched, err := jobs.NewScheduler(jobs.Config{Store: x.js, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	RegisterServiceActions(x.reg, ServiceDeps{DB: x.st, Routes: x.rt, Jobs: sched, Box: box, Log: log})
	RegisterEnvActions(x.reg, EnvDeps{DB: x.st, Box: box, Log: log})

	act := func(a actions.Actor, name string, in any, confirm string) any {
		t.Helper()
		raw, _ := json.Marshal(in)
		res, err := x.reg.Invoke(g.ctx, a, name, raw, actions.Options{Confirm: confirm})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Out
	}
	runDeploy := func() {
		t.Helper()
		j, ok, err := x.js.Pick(g.ctx, "it-boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		if _, err := x.r.runDeploy(g.ctx, actions.Call{}, j.ID); err != nil {
			t.Fatalf("deploy: %v", err)
		}
		if err := x.js.Finish(g.ctx, j.ID, jobs.StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}
	id := func(q string, args ...any) (n int64) {
		t.Helper()
		if err := x.st.R.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	serviceOf := func(project, name string) int64 {
		return id(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name)
	}
	// inside is the environment variable of the live container of a service.
	inside := func(svc int64, variable string) string {
		t.Helper()
		c := x.containerOf(t, id(`SELECT active_deploy_id FROM services WHERE id = ?`, svc))
		for _, line := range strings.Split(itDocker(t, "inspect", "-f", `{{range .Config.Env}}{{println .}}{{end}}`, c), "\n") {
			if v, ok := strings.CutPrefix(line, variable+"="); ok {
				return v
			}
		}
		return ""
	}
	networks := func(svc int64) string {
		t.Helper()
		return itDocker(t, "inspect", "-f", `{{range $n, $v := .NetworkSettings.Networks}}{{$n}} {{end}}`, x.containerOf(t, id(`SELECT active_deploy_id FROM services WHERE id = ?`, svc)))
	}
	cron := NewCron(CronConfig{Runner: x.r, Log: log})
	mustExec(t, x.st, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at) VALUES (1, ?, 'env', '0 3 * * *', 'UTC', '["x"]', 60, 0, NULL, 1, 1)`, x.svc)
	jobSays := func() string {
		t.Helper()
		var job cronJob
		if err := x.st.R.QueryRow(`SELECT id, service_id FROM cron_jobs WHERE name = 'env' AND service_id = ?`, serviceOf("p-staging", "web")).Scan(&job.id, &job.service); err != nil {
			t.Fatal(err)
		}
		job.command, job.timeout = []string{"/bin/sh", "-c", "echo env=$SD_ENV"}, time.Minute
		cron.run(g.ctx, job, true)
		var state, out string
		if err := x.st.R.QueryRow(`SELECT state, ifnull(output, '') FROM task_runs WHERE cron_id = ? ORDER BY id DESC LIMIT 1`, job.id).Scan(&state, &out); err != nil || state != TaskSucceeded {
			t.Fatalf("job: %s %q %v", state, out, err)
		}
		return strings.TrimSpace(out)
	}

	db := addServiceTo(t, x.st, 1, "db")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080, image_ref = ?`, ref)
	mustExec(t, x.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'redis', '', '', 'x')`, db)
	// The image is the test app, so the command stands in for a Redis (plan 0042): its redis-cli
	// answers the health gate, and it carries the argument without which a Redis is not deployed.
	mustExec(t, x.st, `UPDATE services SET command_json = ? WHERE id = ?`, `["sh","-c","printf '#!/bin/sh\\necho PONG\\n' >/bin/redis-cli; chmod 755 /bin/redis-cli; exec httpd -f -p 8080 -h /www","sh","--requirepass","$(REDIS_PASSWORD)"]`, db)
	act(adminActor(), "services.env_set", m{"service": "p/db", "base_version": 0, "vars": []m{{"name": "REDIS_PASSWORD", "value": "production-password-1", "secret": true}}}, "")
	act(adminActor(), "environments.create", m{"project": "p", "name": "staging", "secrets": "copy"}, "")
	for _, svc := range []string{"p/db", "p/web", "p-staging/db", "p-staging/web"} {
		act(rigWrite, "services.deploy", m{"service": svc}, "")
		runDeploy()
	}
	stagingWeb, stagingDB := serviceOf("p-staging", "web"), serviceOf("p-staging", "db")
	if a, b := inside(x.svc, "SD_ENV"), inside(stagingWeb, "SD_ENV"); a != "production" || b != "staging" {
		t.Errorf("SD_ENV: %q and %q", a, b)
	}
	if a, b := inside(db, "REDIS_PASSWORD"), inside(stagingDB, "REDIS_PASSWORD"); a != "production-password-1" || b == a || b == "" {
		t.Error("staging's database does not have a password of its own")
	}
	staging := policy.ProjectNetworkName(g.inst, id(`SELECT id FROM projects WHERE name = 'p-staging'`))
	if prod := policy.ProjectNetworkName(g.inst, 1); !strings.Contains(networks(db), prod) || strings.Contains(networks(db), staging) ||
		!strings.Contains(networks(stagingDB), staging) || strings.Contains(networks(stagingDB), prod) {
		t.Errorf("networks: %s and %s", networks(db), networks(stagingDB))
	}
	if got := jobSays(); got != "env=staging" {
		t.Errorf("before the redeploy: %q", got)
	}
	// Alone again: a job sees it at its next run, the app at its next deploy.
	act(adminActor(), "environments.set", m{"project": "p-staging", "of": "", "name": ""}, "")
	if got := jobSays(); got != "env=production" || inside(stagingWeb, "SD_ENV") != "staging" {
		t.Errorf("after detaching: %q, %q", got, inside(stagingWeb, "SD_ENV"))
	}
	act(adminActor(), "environments.set", m{"project": "p-staging", "of": "p", "name": "staging"}, "")
	act(rigWrite, "services.redeploy", m{"service": "p-staging/web"}, "")
	runDeploy()
	if got := jobSays(); got != "env=staging" || inside(stagingWeb, "SD_ENV") != "staging" {
		t.Errorf("after the redeploy: %q, %q", got, inside(stagingWeb, "SD_ENV"))
	}

	// An image "built" by staging's web: the test image under the name a build gives it.
	tag := build.ImageTag(stagingWeb, 1)
	itDocker(t, "tag", ref, tag)
	t.Cleanup(func() { itDocker(t, "rmi", tag) })
	image, err := x.cl.ImageInspect(g.ctx, tag, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range []int64{x.svc, stagingWeb} {
		mustExec(t, x.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) VALUES (?, 'git', 'https://example.com/a/b', 'main', 'x', '2026-01-01T10:00:00.000Z')`, svc)
	}
	mustExec(t, x.st, `INSERT INTO builds(service_id, number, status, trigger, ref, image_tag, image_id, actor_kind, actor_id, created_at, started_at, source_repo, source_dockerfile, source_dir) VALUES (?, 1, 'succeeded', 'user', 'main', ?, ?, 'user', '1', 'x', '2026-01-01T11:00:00.000Z', 'https://example.com/a/b', 'Dockerfile', '')`, stagingWeb, tag, image.ID)
	snap := itPeerSnapshot(tag, "/cgi-bin/id", 30)
	snap.ImageID = image.ID
	if _, err := x.deployService(t, stagingWeb, snap); err != nil {
		t.Fatal(err)
	}
	act(rigWrite, "services.promote", m{"from": "p-staging/web", "to": "p/web"}, "")
	runDeploy()
	live := id(`SELECT active_deploy_id FROM services WHERE id = ?`, x.svc)
	if got := itDocker(t, "inspect", "-f", "{{.Image}}", x.containerOf(t, live)); got != image.ID || inside(x.svc, "SD_ENV") != "production" {
		t.Errorf("production runs %s with SD_ENV %q", got, inside(x.svc, "SD_ENV"))
	}

	act(adminActor(), "environments.delete", m{"project": "p-staging", "services": []string{"web", "db"}}, "p-staging")
	for range 2 {
		j, ok, err := x.js.Pick(g.ctx, "it-boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		if _, err := x.r.runDelete(g.ctx, actions.Call{}, j.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if err := x.js.Finish(g.ctx, j.ID, jobs.StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}
	list, err := x.cl.ContainerList(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Containers {
		if s := c.Labels.Service; s == strconv.FormatInt(stagingWeb, 10) || s == strconv.FormatInt(stagingDB, 10) {
			t.Errorf("a container of staging is left: %s", c.ID)
		}
	}
	if n := id(`SELECT COUNT(*) FROM projects WHERE name = 'p-staging'`); n != 0 {
		t.Error("the staging project is left")
	}
	if code, _ := itHTTP(t, "GET", "http://"+x.ipOf(t, live)+":8080/cgi-bin/id", ""); code != 200 {
		t.Errorf("production does not serve: %d", code)
	}
}
