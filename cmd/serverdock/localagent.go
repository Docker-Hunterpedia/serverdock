// The in-process local agent used by `serverdock server`: it owns the embedded Caddy
// proxy. It lives in the full binary only (plan 0032 D1), so the agent runtime package
// links no proxy.
package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
)

// localAgentOptions configures the in-process local agent.
type localAgentOptions struct {
	DataDir  string
	Listen   string // public listen address served by Caddy
	Upstream string // control plane: host:port, or proxy.UnixUpstream(socket)
	Proxy    bool   // start the embedded Caddy
	NoHTTP   bool   // Listen is not opened (a guest); only for the log line
	// ProxyLogLevel is passed to the proxy (empty: WARN); see proxy.Config.LogLevel.
	ProxyLogLevel string
	// Panel, if set, makes the proxy serve the HTTPS panel and redirect Listen to it.
	Panel *proxy.Panel
	// Applier, if set, is the proxy's route applier (the server builds it with the
	// same settings so the proxy_apply op reaches it). runLocalAgent starts it, which
	// loads the panel alone: app routes come later, through proxy_apply, only
	// after the control plane has seen the containers. When nil, runLocalAgent builds
	// its own.
	Applier *proxy.Applier
}

// runLocalAgent runs the local agent until ctx is cancelled. started (optional) is
// called once the proxy, if enabled, has been loaded.
func runLocalAgent(ctx context.Context, opts localAgentOptions, log *slog.Logger, started func()) error {
	if opts.Proxy {
		ap := opts.Applier
		if ap == nil {
			ap = proxy.NewApplier(proxy.Config{DataDir: opts.DataDir, Listen: opts.Listen, Upstream: opts.Upstream, Panel: opts.Panel, LogLevel: opts.ProxyLogLevel})
		}
		if err := ap.Start(); err != nil {
			return fmt.Errorf("local agent: start proxy: %w", err)
		}
		listen := opts.Listen
		if opts.NoHTTP {
			listen = ""
		}
		log.Info("proxy listening", "listen", listen, "upstream", opts.Upstream)
		defer func() {
			if err := ap.Stop(); err != nil {
				log.Error("proxy stop", "err", err)
			}
		}()
	}
	if started != nil {
		started()
	}
	<-ctx.Done()
	return nil
}
