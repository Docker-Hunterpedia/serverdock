package deploy

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

type holdOps struct {
	RunnerOps
	list    []agentops.ListedContainer
	healthy bool
}

func (o *holdOps) ContainerList(context.Context) (agentops.ListResult, error) {
	return agentops.ListResult{Containers: o.list}, nil
}

func (o *holdOps) ContainerInspect(context.Context, string) (agentops.ContainerState, error) {
	return agentops.ContainerState{Owned: true, Running: true, ConfiguredIP: "10.250.0.2"}, nil
}

func (o *holdOps) HealthCheck(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
	return agentops.HealthResult{OK: o.healthy && a.Target == "10.250.0.2:80"}, nil
}

// Plan 0042: an app is held for a copy with Stop.
func TestHoldApp(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	svc := addService(t, st, "web")
	raw, err := Snapshot{ImageRef: "nginx:1", ContainerPort: 80, Health: SnapHealth{Kind: "tcp", TimeoutS: 5, Passes: 2}, Strategy: "stop_first", DrainS: 10, StopGraceS: 7}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, 'deploy', ?, 'succeeded', 'user', '1', 'x')`, svc, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := res.LastInsertId()
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	ops := &holdOps{healthy: true}
	held := 0
	routes := NewRoutes(st, &fakeProxy{}, nil)
	r := &Runner{cfg: RunnerConfig{DB: st, Ops: ops, Routes: routes, HealthInterval: time.Millisecond,
		Log:       slog.New(slog.DiscardHandler),
		HoldTasks: func(context.Context, int64) func() { held++; return func() { held-- } }}}

	// Nothing runs: nothing to stop.
	h, err := r.HoldApp(ctx, svc)
	if err != nil || h.Container != "" || h.Release(ctx) != nil || held != 0 {
		t.Fatal(h, err, held)
	}

	id := strings.Repeat("c", 64)
	ops.list = []agentops.ListedContainer{{ID: id, Labels: agentops.ListedLabels{Service: strconv.FormatInt(svc, 10), Deploy: strconv.FormatInt(dep, 10)}}}
	h, err = r.HoldApp(ctx, svc)
	if err != nil || h.Container != id || h.Grace != 7 || held != 1 {
		t.Fatalf("%+v %v %d", h, err, held)
	}
	if o, ok := routes.overrideOf(svc); !ok || o.Kind != OverrideMaintenance {
		t.Fatal("no maintenance page")
	}
	if err := h.Release(ctx); err != nil || held != 0 {
		t.Fatal(err, held)
	}
	if _, ok := routes.overrideOf(svc); ok {
		t.Fatal("the page stayed up")
	}

	// An app that does not answer again: the page and the commands are given back all the same.
	ops.healthy = false
	h, err = r.HoldApp(ctx, svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx); err == nil || held != 0 {
		t.Fatal(err, held)
	}

	// What a list asks before it says that the app is still down.
	if r.AppAnswers(ctx, svc) {
		t.Fatal("an app that does not pass its check answers")
	}
	ops.healthy = true
	if !r.AppAnswers(ctx, svc) || r.AppAnswers(ctx, svc+100) {
		t.Fatal("AppAnswers")
	}

	// A command that runs has the same volumes: refused.
	mustExec(t, st, `INSERT INTO task_runs(service_id, kind, state, command_json, started_at) VALUES (?, 'run', 'running', '["sh"]', 1)`, svc)
	var running *CommandRunningError
	if _, err := r.HoldApp(ctx, svc); !errors.As(err, &running) || held != 0 {
		t.Fatal(err)
	}
}
