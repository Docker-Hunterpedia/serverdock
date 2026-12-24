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

// Plan 0041: the full binary's agent queues the DNS-01 records of its proxy, so it lists
// dns01/1 (step 41-C4), and has no tunnel runner yet, so no tunnel/1.
func TestTheAgentAsksForDNS01AndRunsNoTunnelYet(t *testing.T) {
	docker := dockerapi.New("/nonexistent")
	defer docker.Close()
	d := agentcmd.RemoteDeps(docker, "0123456789abcdef0123456789abcdef", "", "9.9.9", slog.New(slog.DiscardHandler),
		&agentcmd.Edge{Applier: proxy.NewApplier(proxy.Config{DataDir: t.TempDir(), Edge: &proxy.Edge{}}), NewTunnel: tunnel.New})
	if d.Tunnel != nil {
		t.Errorf("a tunnel runner: %T", d.Tunnel)
	}
	if _, ok := d.Proxy.(agentops.DNS01Source); !ok {
		t.Error("the proxy does not answer dns01_next")
	}
}
