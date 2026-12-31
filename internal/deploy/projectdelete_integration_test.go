//go:build integration

package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// TestProjectDeleteInRealDocker (plan 0051 D13): one request deletes two running apps of a
// project that share a variable, and then the project with its variables.
func TestProjectDeleteInRealDocker(t *testing.T) {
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
	admin := seedSession(t, &svcRig{t: t, st: x.st, reg: x.reg}, "realdelete")

	act := func(a actions.Actor, name string, in any, confirm string) any {
		t.Helper()
		raw, _ := json.Marshal(in)
		res, err := x.reg.Invoke(g.ctx, a, name, raw, actions.Options{Confirm: confirm})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res.Out
	}
	run := func(f func(int64) error) {
		t.Helper()
		j, ok, err := x.js.Pick(g.ctx, "it-boot")
		if err != nil || !ok {
			t.Fatalf("pick: %v %v", ok, err)
		}
		if err := f(j.ID); err != nil {
			t.Fatal(err)
		}
		if err := x.js.Finish(g.ctx, j.ID, jobs.StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
	}

	api := addServiceTo(t, x.st, 1, "api")
	mustExec(t, x.st, `UPDATE services SET container_port = 8080, image_ref = ?`, ref)
	act(admin, "projects.variables_set", m{"project": "p", "scope": "project", "base_version": 0, "set": []m{{"name": "PW", "value": "real-shared-value"}}}, "")
	act(admin, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []m{{"name": "PW", "value": "${{project.PW}}", "secret": true}}}, "")
	for _, svc := range []string{"p/api", "p/web"} {
		act(rigWrite, "services.deploy", m{"service": svc}, "")
		run(func(job int64) error { _, err := x.r.runDeploy(g.ctx, actions.Call{}, job); return err })
	}

	out := act(admin, "projects.delete", m{"project": "p", "services": []string{"web", "api"}}, "p").(ProjectDeleteOut)
	if len(out.Queued) != 2 {
		t.Fatalf("%+v", out)
	}
	for range 2 {
		run(func(job int64) error { _, err := x.r.runDelete(g.ctx, actions.Call{}, job); return err })
	}
	list, err := x.cl.ContainerList(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Containers {
		if s := c.Labels.Service; s == strconv.FormatInt(x.svc, 10) || s == strconv.FormatInt(api, 10) {
			t.Errorf("a container is left: %s", c.ID)
		}
	}
	var rows int
	if err := x.st.R.QueryRow(`SELECT (SELECT COUNT(*) FROM projects WHERE name = 'p') + (SELECT COUNT(*) FROM shared_env_versions)`).Scan(&rows); err != nil || rows != 0 {
		t.Error("the project or its variables are left", rows, err)
	}
}
