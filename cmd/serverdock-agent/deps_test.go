package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSlimAgentDeps: the worker agent links no Caddy, no certmagic, no proxy, no SQLite, no
// web panel and none of the control plane (plan 0032 D1, ADR 0031 decision 1). A
// dependency that sneaks in costs memory on every worker, so this fails the build.
func TestSlimAgentDeps(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	prefixes := []string{
		"github.com/caddyserver/", "github.com/mholt/", "modernc.org/sqlite",
		mod + "internal/agent/proxy", mod + "internal/store", mod + "internal/deploy", mod + "internal/actions",
		mod + "internal/api", mod + "internal/servers", mod + "internal/jobs", mod + "internal/auth",
		mod + "web",
		// Plan 0062 D1: the panel's side of the server buttons is not linked.
		mod + "internal/hostpanel", mod + "internal/hostssh",
		// Plan 0040: the guard is for the edge proxy.
		mod + "internal/guardops", mod + "internal/guard", mod + "internal/reqlog", mod + "internal/netdata",
		mod + "internal/cfanalytics",
		// Plan 0042: the database helpers and the other target kinds are the server's own.
		mod + "internal/localops", mod + "internal/siteops", mod + "internal/backup/targets", "github.com/pkg/sftp", "golang.org/x/crypto/ssh",
		// Plan 0043: no ports are forwarded on an enrolled server.
		mod + "internal/agent/forward",
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, p := range prefixes {
			if dep == p || strings.HasPrefix(dep, p+"/") || (strings.HasSuffix(p, "/") && strings.HasPrefix(dep, p)) {
				t.Errorf("the slim agent links %s", dep)
			}
		}
		// internal/backup itself (the control plane's backup code) is out; its stream
		// subpackage, which the agent-side backup ops use, is the one allowed part.
		if dep == mod+"internal/backup" || (strings.HasPrefix(dep, mod+"internal/backup/") && dep != mod+"internal/backup/stream") {
			t.Errorf("the slim agent links %s", dep)
		}
	}
}
