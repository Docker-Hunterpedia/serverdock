package deploy

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// A Docker that hangs holds the whole read for one bound, not for one per batch of rows; the
// rows that were not read are named.
func TestRuntimeReadOfAHungDockerIsBounded(t *testing.T) {
	g := newRtRig(t, false)
	g.deploys(1, 1)
	for i, sl := range slotsOf(10, []Process{{Name: "worker", Command: []string{"w"}, Replicas: 10}}) {
		ip := "10.250.1." + strconv.Itoa(2+i)
		mustExec(t, g.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (1, ?, ?, ?, ?, 0)`, sl.k, sl.process, sl.replica, ip)
		g.routes.state.set(Container{ID: cid(1 + i), Service: g.ids["web"], Deploy: 1, State: StateRunning, IP: ip})
	}
	reg := actions.New(nopSink{}, slog.New(slog.DiscardHandler))
	RegisterRuntimeActions(reg, RuntimeDeps{DB: g.st, Routes: g.routes, Inspect: func(ctx context.Context, _ string) (agentops.ContainerState, error) {
		<-ctx.Done()
		return agentops.ContainerState{}, ctx.Err()
	}})
	start := time.Now()
	res, err := reg.Invoke(context.Background(), readTok, "services.runtime", []byte(`{"service":"p/web"}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 7*time.Second {
		t.Errorf("took %s", took)
	}
	o := res.Out.(RuntimeOut)
	if len(o.Containers) != 20 || !strings.Contains(o.Note, "Not read:") || !strings.Contains(o.Note, "web.1, ") || !strings.Contains(o.Note, "worker.10") {
		t.Fatalf("%d rows, %q", len(o.Containers), o.Note)
	}
}
