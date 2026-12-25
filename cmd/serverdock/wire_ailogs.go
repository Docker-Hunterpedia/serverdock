package main

import (
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
)

// aiLogs is what the MCP server's log tools ask: the token's permission and the logs.
type aiLogs struct {
	*auth.Store
	*deploy.LiveLogs
}

// wireAILogs is plan 0047's track D: it sets t.MCP to give the MCP server its log tools.
func wireAILogs(t *tracks, d trackDeps) {
	t.MCP = func(c *mcp.Config) {
		logs := d.LiveLogs()
		logs.ProjectSecrets = (&deploy.Secrets{DB: d.DB, Box: d.Box}).ForProject
		c.Logs = aiLogs{d.Auth, logs}
	}
}
