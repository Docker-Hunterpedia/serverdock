package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

type holdOps struct {
	RunnerOps
	list    []agentops.ListedContainer
	healthy bool
	// For several containers: the address of each, the stopped ones and the addresses that
	// do not answer.
	ips     map[string]string
	stopped map[string]bool
	sick    map[string]bool
}

func (o *holdOps) ContainerList(context.Context) (agentops.ListResult, error) {
	return agentops.ListResult{Containers: o.list}, nil
}

func (o *holdOps) ContainerInspect(_ context.Context, id string) (agentops.ContainerState, error) {
	for _, c := range o.list {
		if c.ID == id {
			ip := cmp.Or(o.ips[id], "10.250.0.2")
			return agentops.ContainerState{ID: id, Owned: true, Running: !o.stopped[id], ConfiguredIP: ip,
				Labels: map[string]string{agentops.LabelService: c.Labels.Service, agentops.LabelDeploy: c.Labels.Deploy}}, nil
		}
	}
	return agentops.ContainerState{}, &agent.OpError{Code: agent.CodeNotFound, Msg: "not found"}
}

func (o *holdOps) HealthCheck(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
	host, port, err := net.SplitHostPort(a.Target)
	return agentops.HealthResult{OK: o.healthy && err == nil && port == "80" && !o.sick[host]}, nil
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
	r := &Runner{cfg: RunnerConfig{DB: st, Ops: ops, Routes: routes, Tracker: routes, HealthInterval: time.Millisecond,
		Log:       slog.New(slog.DiscardHandler),
		HoldTasks: func(context.Context, int64) func() { held++; return func() { held-- } }}}

	// Nothing runs: nothing to stop.
	h, err := r.HoldApp(ctx, svc)
	if err != nil || len(h.Containers) != 0 || h.Release(ctx) != nil || held != 0 {
		t.Fatal(h, err, held)
	}

	id := strings.Repeat("c", 64)
	ops.list = []agentops.ListedContainer{{ID: id, Labels: agentops.ListedLabels{Service: strconv.FormatInt(svc, 10), Deploy: strconv.FormatInt(dep, 10)}}}
	h, err = r.HoldApp(ctx, svc)
	if err != nil || !slices.Equal(h.Containers, []string{id}) || h.Grace != 7 || held != 1 {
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

// With web copies and a worker on the volume, every running container is stopped, each web copy
// is asked, the worker only has to run, and one that somebody stopped is left alone.
func TestHoldAppWithSeveralContainers(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	svc := addService(t, st, "web")
	raw, err := Snapshot{ImageRef: "nginx:1", ContainerPort: 80, Health: SnapHealth{Kind: "tcp", TimeoutS: 5, Passes: 1}, Strategy: "stop_first", DrainS: 10, StopGraceS: 7,
		Replicas: 2, Processes: []Process{proc("worker"), proc("other")}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, 'deploy', ?, 'succeeded', 'user', '1', 'x')`, svc, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := res.LastInsertId()
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	ops := &holdOps{healthy: true, ips: map[string]string{}, stopped: map[string]bool{}, sick: map[string]bool{}}
	var ids []string
	for i, sl := range slotsOf(2, []Process{proc("worker"), proc("other")}) {
		id := strings.Repeat(string(rune('a'+i)), 64)
		ip := "10.250.0." + strconv.Itoa(2+i)
		mustExec(t, st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, ?, ?, ?, 0)`, dep, sl.k, sl.process, sl.replica, ip)
		ops.list = append(ops.list, agentops.ListedContainer{ID: id, Labels: agentops.ListedLabels{Service: strconv.FormatInt(svc, 10), Deploy: strconv.FormatInt(dep, 10)}})
		ops.ips[id] = ip
		ids = append(ids, id)
	}
	ops.stopped[ids[3]] = true // "other" was stopped by a person
	routes := NewRoutes(st, &fakeProxy{}, nil)
	r := &Runner{cfg: RunnerConfig{DB: st, Ops: ops, Routes: routes, Tracker: routes, HealthInterval: time.Millisecond, Log: slog.New(slog.DiscardHandler)}}
	h, err := r.HoldApp(ctx, svc)
	if err != nil || !slices.Equal(h.Containers, ids[:3]) {
		t.Fatalf("%+v %v", h, err)
	}
	ops.sick["10.250.0.4"] = true // the worker is never asked
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.AppAnswers(ctx, svc) {
		t.Error("the web copies answer: a stopped worker does not say that the app is down")
	}
	ops.stopped[ids[0]], ops.stopped[ids[1]] = true, true
	if r.AppAnswers(ctx, svc) {
		t.Error("answers with only a worker running")
	}
	ops.stopped[ids[0]], ops.stopped[ids[1]], ops.stopped[ids[3]] = false, false, false
	ops.sick["10.250.0.3"] = true
	if r.AppAnswers(ctx, svc) {
		t.Error("answers with a sick web copy")
	}
	if h, err = r.HoldApp(ctx, svc); err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx); err == nil || !strings.Contains(err.Error(), "web.2") || strings.Contains(err.Error(), "web.1") {
		t.Error("the copy that did not answer is named:", err)
	}
}

// One of the copies that does not run after the copy does not keep the page up: the others
// answer. The error names it.
func TestHoldAppTakesThePageDownWhenTheOtherCopiesAnswer(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	svc := addService(t, st, "web")
	raw, err := Snapshot{ImageRef: "nginx:1", ContainerPort: 80, Health: SnapHealth{Kind: "tcp", TimeoutS: 600, Passes: 1}, Strategy: "stop_first", DrainS: 10, Replicas: 2}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, 'deploy', ?, 'succeeded', 'user', '1', 'x')`, svc, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := res.LastInsertId()
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	ops := &holdOps{healthy: true, ips: map[string]string{}, stopped: map[string]bool{}, sick: map[string]bool{}}
	var ids []string
	for i := range 2 {
		id := strings.Repeat(string(rune('a'+i)), 64)
		ip := "10.250.0." + strconv.Itoa(2+i)
		mustExec(t, st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, '', ?, ?, 0)`, dep, i+1, i+1, ip)
		ops.list = append(ops.list, agentops.ListedContainer{ID: id, Labels: agentops.ListedLabels{Service: strconv.FormatInt(svc, 10), Deploy: strconv.FormatInt(dep, 10)}})
		ops.ips[id] = ip
		ids = append(ids, id)
	}
	routes := NewRoutes(st, &fakeProxy{}, nil)
	r := &Runner{cfg: RunnerConfig{DB: st, Ops: ops, Routes: routes, Tracker: routes, HealthInterval: time.Millisecond, Log: slog.New(slog.DiscardHandler)}}
	h, err := r.HoldApp(ctx, svc)
	if err != nil {
		t.Fatal(err)
	}
	ops.stopped[ids[1]] = true // it did not start again
	start := time.Now()
	err = h.Release(ctx)
	if err == nil || !strings.Contains(err.Error(), "not every container came back") || !strings.Contains(err.Error(), "web.2: it exited") || time.Since(start) > 30*time.Second {
		t.Fatal(time.Since(start), err)
	}
	if _, ok := routes.overrideOf(svc); ok {
		t.Error("the page stayed up")
	}
}
