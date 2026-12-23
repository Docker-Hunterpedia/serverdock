package main

import (
	"log/slog"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/tunnel"
)

// Plan 0041 step 41-S: the full binary's agent has neither a DNS-01 queue nor a tunnel runner
// yet, so it lists neither dns01/1 nor tunnel/1 (the capabilities follow these two).
func TestTheAgentHasNoDNS01QueueOrTunnelYet(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	d := agentcmd.RemoteDeps(docker, "0123456789abcdef0123456789abcdef", "", "9.9.9", slog.New(slog.DiscardHandler),
		&agentcmd.Edge{Applier: proxy.NewApplier(proxy.Config{DataDir: t.TempDir(), Edge: &proxy.Edge{}}), NewTunnel: tunnel.New})
	if d.Tunnel != nil {
		t.Errorf("a tunnel runner: %T", d.Tunnel)
	}
	if _, ok := d.Proxy.(agentops.DNS01Source); ok {
		t.Error("the proxy answers dns01_next")
	}
}
