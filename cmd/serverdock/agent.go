package main

import (
	"io"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
	"github.com/Docker-Hunterpedia/serverdock/internal/tunnel"
)

// fullAgent is `serverdock agent`: the shared agent command (internal/agentcmd) with the edge
// proxy registered. Only this binary links Caddy; the slim worker agent (cmd/serverdock-agent)
// has no StartEdge (plan 0032 D1).
func fullAgent() agentcmd.Agent {
	return agentcmd.Agent{Prog: "serverdock agent", Version: version, Floor: floor, StartEdge: startEdgeProxy}
}

// The proxy applier is the certificate admin the ops look for on the edge (plan 0032 D1).
var _ agentops.CertAdmin = (*proxy.Applier)(nil)

func agentMain(args []string, stderr io.Writer) int { return fullAgent().Main(args, stderr) }

// startEdgeProxy starts the embedded Caddy in edge mode for this server's own app domains
// and hands its applier to the agent's ops. The listening ports are those of the proxy only.
func startEdgeProxy(cfg agentcmd.Config, log *slog.Logger) (*agentcmd.Edge, func(), error) {
	proxy.SetDNS01(proxy.HubDNS()) // the zone's token is on the hub (plan 0041)
	applier := proxy.NewApplier(proxy.Config{DataDir: cfg.Data, Listen: cfg.HTTPListen, Edge: &proxy.Edge{HTTPSListen: cfg.HTTPSListen}})
	if err := applier.Start(); err != nil {
		return nil, nil, err
	}
	guard := guardops.New(cfg.Data, applier, log) // plan 0040
	stop := func() {
		if err := applier.Stop(); err != nil {
			log.Error("proxy stop", "err", err)
		}
		if guard != nil {
			guard.Close() // after the proxy: the requests that end while it stops are still logged
		}
	}
	return &agentcmd.Edge{Applier: applier, HTTP: cfg.HTTPListen, HTTPS: cfg.HTTPSListen, Store: agentops.NewProxyStateStore(cfg.Data), NewTunnel: tunnel.New, Guard: guard, SiteCerts: proxy.OpenSiteCerts(cfg.Data, log)}, stop, nil
}
