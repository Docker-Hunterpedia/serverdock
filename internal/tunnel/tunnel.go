// Package tunnel runs cloudflared on the server it belongs to (plan 0041, track 41-E).
package tunnel

import (
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// New returns what runs this server's tunnel. It is nil until step 41-E: a server without it
// serves no tunnel op and lists no tunnel/1.
func New(_ *dockerapi.Client, _ /*instance*/, _ /*data*/ string, _ *slog.Logger) agentops.TunnelRunner {
	return nil
}
