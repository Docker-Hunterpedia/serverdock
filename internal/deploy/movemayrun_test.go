package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0046, "Which app may run": the server refuses a moved app, whatever a page hides. Each
// state of a move against each thing that starts an app or hands its version on, for the old
// app (p/web) and the new one (q/web). Compose queues its deploys as services.deploy does.
func TestMovedAppIsRefusedByTheServer(t *testing.T) {
	// What is refused: "all" of the actions, "changes" (all but restart and the scheduled
	// jobs, which the old app keeps while the move prepares) or nothing.
	for _, st := range []struct{ state, stopped, old, new string }{
		{"preparing", "", "changes", "all"},
		{"running", "x", "all", "all"},
		{"switched", "x", "all", ""},
		{"returning", "x", "all", "all"},
		{"returned", "x", "", "all"},
		{"failed", "x", "", "all"},
		{"done", "x", "", ""}, // one of the two was deleted
	} {
		t.Run(st.state, func(t *testing.T) { movedCase(t, st.state, st.stopped, st.old, st.new) })
	}
}

func movedCase(t *testing.T, state, stopped, old, new string) {
	g := newRRig(t)
	g.start(true) // queued jobs stay queued
	h := &DataHooks{}
	WireMoves(h)
	box, err := secretbox.New([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cron := NewCron(CronConfig{Runner: g.runner})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { cron.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	engine := &BuildEngine{DB: g.st, Box: box, Jobs: g.sched, Builder: &fakeBuilder{}, Refresh: &fakeRefresh{}, Log: quiet}
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.st, Routes: g.routes, Jobs: g.sched, Hooks: h, Box: box, Cron: cron, Builds: engine, Log: quiet})
	engine.Inv = g.runner.cfg.Inv

	mustExec(t, g.st, `INSERT INTO projects(id, name, created_at) VALUES (2, 'q', 'x')`)
	apps := map[string]int64{"p/web": g.svc, "q/web": addServiceTo(t, g.st, 2, "web"), "p/other": g.service("other")}
	digest := "nginx@sha256:" + strings.Repeat("a", 64)
	for _, id := range apps {
		raw, err := baseSnap().Marshal()
		if err != nil {
			t.Fatal(err)
		}
		res, err := g.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, committed_at, repo_digest, image_id, actor_kind, actor_id, created_at)
			VALUES (?, 1, 'deploy', ?, 'succeeded', 'x', ?, ?, 'user', '1', 'x')`, id, string(raw), digest, "sha256:"+strings.Repeat("c", 64))
		if err != nil {
			t.Fatal(err)
		}
		d, _ := res.LastInsertId()
		// A second version, live: the first is the one to roll back to.
		res, err = g.st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, committed_at, repo_digest, image_id, actor_kind, actor_id, created_at)
			VALUES (?, 2, 'deploy', ?, 'succeeded', 'x', ?, ?, 'user', '1', 'x')`, id, string(raw), digest, "sha256:"+strings.Repeat("c", 64))
		if err != nil {
			t.Fatal(err)
		}
		d, _ = res.LastInsertId()
		// The live version stays set everywhere, so that only the move's rule can refuse.
		mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, id)
		mustExec(t, g.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
			VALUES (?, 'nightly', '0 1 * * *', 'UTC', '["true"]', 60, 0, NULL, 1, 1)`, id)
	}
	var stoppedAt any
	if stopped != "" {
		stoppedAt = stopped
	}
	mustExec(t, g.st, `INSERT INTO app_moves(mode, from_service_id, from_ref, to_service_id, to_ref, to_server, to_instance, to_cert_serial, state, stopped_at, max_hold_min, actor_kind, actor_id, created_at, choices_json)
		VALUES ('move', ?, 'p/web', ?, 'q/web', 'web2', 'bbbb', '02', ?, ?, 30, 'user', '1', 'x', '{}')`, apps["p/web"], apps["q/web"], state, stoppedAt)

	try := func(name string, in any) error {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		_, err = g.reg.Invoke(context.Background(), adminActor(), name, raw, actions.Options{Confirm: "p/web"})
		return err
	}
	// Every refusal of the rule says "mov..." or "given back"; anything else is not one.
	refused := func(err error) bool {
		return err != nil && (strings.Contains(err.Error(), "mov") || strings.Contains(err.Error(), "given back"))
	}
	for app, rule := range map[string]string{"p/web": old, "q/web": new} {
		ref := m{"service": app}
		for name, in := range map[string]any{
			"services.deploy":            ref,
			"services.redeploy":          ref,
			"services.rollback":          m{"service": app, "to": 1},
			"services.restart":           ref,
			"builds.start":               ref,
			"services.promote as source": m{"from": app, "to": "p/other", "deploy": 2},
			"services.promote as target": m{"from": "p/other", "to": app, "deploy": 2},
			"cron.run":                   m{"service": app, "name": "nightly"},
			"services.run_command":       m{"service": app, "command": []string{"true"}},
		} {
			action, _, _ := strings.Cut(name, " ")
			want := rule == "all" || rule == "changes" && action != "services.restart" && action != "cron.run" && action != "services.run_command"
			// What a confirmation is typed for names the app.
			// A git source only here: with one, a plain deploy is refused before the rule is asked.
			if action == "builds.start" {
				mustExec(t, g.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) VALUES (?, 'git', 'https://github.com/acme/app.git', 'main', 'Dockerfile', '.', 'x', 'x')`, apps[app])
			}
			err := try(action, in)
			if action == "builds.start" {
				mustExec(t, g.st, `DELETE FROM git_sources WHERE service_id = ?`, apps[app])
			}
			if got := refused(err); got != want {
				t.Errorf("%s of %s: refused %t, want %t (%v)", name, app, got, want, err)
			}
		}
		// Compose asks the guard for the whole file before its first step (compose.Apply).
		project, _, _ := strings.Cut(app, "/")
		err := g.reg.Guarded(context.Background(), "compose.deploy", m{"project": project})
		if want := rule != ""; refused(err) != want {
			t.Errorf("compose.deploy of %s: refused %t, want %t (%v)", app, refused(err), want, err)
		}
		// The schedule asks too.
		err = mayRunUnattended(context.Background(), g.st.R, h, apps[app], 0)
		if want := rule == "all"; refused(err) != want {
			t.Errorf("the schedule of %s: %v, want refused %t", app, err, want)
		}
		// Without the rule nothing a move names may run.
		if err := mayRun(context.Background(), g.st.R, nil, apps[app], 0, nil); err == nil {
			t.Errorf("%s runs without the rule", app)
		}
	}
	if err := mayRun(context.Background(), g.st.R, nil, apps["p/other"], 0, nil); err != nil {
		t.Error("an app no move names:", err)
	}
}
