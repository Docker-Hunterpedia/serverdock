package agentops

import (
	"os/exec"
	"strings"
	"testing"
)

// TestAgentSideImportsNoControlPlane keeps the agent-side packages free of the control
// plane (plan 0031 D3, D14): the slim agent of plan 0032 links them, and a remote agent
// that carried the store or the deploy engine would carry their attack surface too.
func TestAgentSideImportsNoControlPlane(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	agentSide := []string{"./internal/agent/...", "./internal/agentops", "./internal/policy", "./internal/netpolicy", "./internal/redact"}
	forbidden := []string{mod + "internal/store", mod + "internal/deploy", mod + "internal/actions", mod + "internal/servers", mod + "internal/jobs", "modernc.org/sqlite"}
	for _, pat := range agentSide {
		cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", pat)
		cmd.Dir = "../.." // the module root
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pat, err)
		}
		deps := map[string]bool{}
		for _, l := range strings.Fields(string(out)) {
			deps[l] = true
		}
		for _, f := range forbidden {
			if deps[f] {
				t.Errorf("%s imports %s (directly or not): the agent side must not link the control plane", pat, f)
			}
		}
	}
}

// TestAgentRuntimeLinksNoProxy: the packages the slim worker agent shares with the full binary
// reach the proxy only through proxyspec and interfaces (plan 0032 D1). Only the full binary's
// main links internal/agent/proxy and Caddy.
func TestAgentRuntimeLinksNoProxy(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	const mod = "github.com/Docker-Hunterpedia/serverdock/"
	for _, pat := range []string{"./internal/agent", "./internal/agent/dockerapi", "./internal/agentops", "./internal/agentcmd", "./internal/policy", "./internal/proxyspec"} {
		cmd := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", pat)
		cmd.Dir = "../.."
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pat, err)
		}
		for _, dep := range strings.Fields(string(out)) {
			if dep == mod+"internal/agent/proxy" || strings.HasPrefix(dep, "github.com/caddyserver/") || strings.HasPrefix(dep, "github.com/mholt/") {
				t.Errorf("%s links %s", pat, dep)
			}
		}
	}
}
