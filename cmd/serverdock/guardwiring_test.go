package main

import (
	"log/slog"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
)

// Plan 0040 step 40-S: the full binary's agent has no guard yet, so it lists no guard/1 (the
// capability follows this field).
func TestTheAgentHasNoGuardYet(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	applier := proxy.NewApplier(proxy.Config{DataDir: t.TempDir(), Edge: &proxy.Edge{}})
	d := agentcmd.RemoteDeps(docker, "0123456789abcdef0123456789abcdef", "", "9.9.9", slog.New(slog.DiscardHandler),
		&agentcmd.Edge{Applier: applier, Guard: guardops.New(t.TempDir(), applier, nil)})
	if d.Guard != nil {
		t.Errorf("a guard: %T", d.Guard)
	}
}
