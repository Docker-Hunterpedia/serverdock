//go:build integration

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// TestIntegrationRevokeStopsTheNextOp (plan 0036 D9, with the revoke fix of D3): a revoke during a health gate
// fails the deploy server_revoked at once, nothing more is sent, and the app keeps serving from that server;
// the agent keeps running and is not let back in.
func TestIntegrationRevokeStopsTheNextOp(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server, ref, host = "rv1", "rv/web", "web.rv.example.com"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)
	_, c1 := r.deployWithDomain(ref, server, host, nil)
	started1 := r.inspectField(c1, "{{.State.StartedAt}}")

	// A health check that always fails (the peer does not exist: 502), with a 120 s gate.
	r.admin.must("services.update", map[string]any{"service": ref, "health": map[string]any{"kind": "http", "path": "/cgi-bin/peer?name=nosuch", "timeout_s": 120, "passes": 1}})

	// 1. Deploy 2 is in its health gate with a running candidate.
	// A redeploy keeps the live version's health check; a deploy uses the one just saved.
	r.admin.must("services.deploy", map[string]any{"service": ref})
	d2 := r.waitDeploy(ref, 2, 120*time.Second, "its health gate", func(d dstate) bool { return d.Stage == "health" })
	var c2 string
	r.waitFor("the candidate to run", 60*time.Second, func() bool {
		c2 = r.containerOfDeploy(a.instance, d2.ID)
		return c2 != "" && r.inspectField(c2, "{{.State.Running}}") == "true"
	})

	// 2. Load, a note of the hub's log, the saved routes; then the revoke.
	stop := r.startLoader(host, 4)
	pos := len(r.hub.Logs())
	statePath := filepath.Join(a.data, agentops.ProxyStateFile)
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	r.admin.reauth()
	revokedAt := time.Now()
	rev := r.admin.must("servers.revoke", map[string]any{"name": server})
	if d, _ := rev["disconnected"].(bool); !d {
		t.Errorf("servers.revoke answered disconnected=%v, want true", rev["disconnected"])
	}

	// 3. The deploy ends server_revoked well within 20 s (without the fix it waited out the 120 s gate).
	end := r.waitDeploy(ref, 2, 20*time.Second, "ending", func(d dstate) bool { return terminalDeploy(d.Status) && d.JobState != "running" })
	fmt.Printf("M10B REVOKE row=revoke ms=%d\n", time.Since(revokedAt).Milliseconds())
	if end.Status != "failed" || end.Code != "server_revoked" || end.AppSafe != "yes" || end.JobState != "failed" {
		t.Errorf("deploy 2 ended %q %q app_safe %q, job %q; want failed, server_revoked, yes, failed", end.Status, end.Code, end.AppSafe, end.JobState)
	}

	// 4. Nothing more was sent: the candidate is still there (the agent was not asked to remove it), deploy 1
	// runs on, and the routes the agent saved did not change.
	if r.containerOfDeploy(a.instance, d2.ID) != c2 {
		t.Error("the candidate container was removed after the revoke: something was still sent")
	}
	if got := r.inspectField(c1, "{{.State.StartedAt}}"); got != started1 || r.inspectField(c1, "{{.State.Running}}") != "true" {
		t.Errorf("deploy 1's container changed (StartedAt %s then %s)", started1, got)
	}
	if b, _ := os.ReadFile(statePath); string(b) != string(stateBefore) {
		t.Error("the agent's saved routes changed after the revoke")
	}

	// 5. Still serving for 30 s, and no way back in.
	time.Sleep(time.Until(revokedAt.Add(30 * time.Second)))
	res := stop()
	if reqs, bad, errs := res.totals(); reqs < 50 || bad != 0 || errs != 0 {
		t.Errorf("serving after the revoke: %d requests, %d non-2xx, %d errors", reqs, bad, errs)
	}
	if _, err := res.neverBack(func(b string) bool { return b == appOf(c1) }, func(b string) bool { return b != appOf(c1) }); err != nil {
		t.Error(err)
	}
	if _, err := a.proc.Wait(10 * time.Millisecond); err == nil {
		t.Errorf("the agent exited after the revoke:\n%s", r.redact(a.proc.Logs()))
	}
	if n := strings.Count(a.proc.Logs(), "refused this server's certificate"); n > 2 {
		t.Errorf("the agent logged the certificate refusal %d times in 30 s: a tight reconnect loop", n)
	}
	connected := 0
	for _, l := range strings.Split(r.hub.Logs()[pos:], "\n") {
		if strings.Contains(l, "agent connected") && strings.Contains(l, "agent="+server) {
			connected++
		}
	}
	if connected != 0 {
		t.Errorf("the hub logged %d \"agent connected\" lines for %s after the revoke", connected, server)
	}

	// 6. Honest state.
	found := false
	if list, ok := r.admin.must("servers.list", map[string]any{})["servers"].([]any); ok {
		for _, s := range list {
			if m, _ := s.(map[string]any); m != nil && m["name"] == server {
				found = true
				if m["state"] != "revoked" && m["status"] != "revoked" {
					t.Errorf("servers.list shows %v / %v, want revoked", m["state"], m["status"])
				}
			}
		}
	}
	if !found {
		t.Error("servers.list does not show the server")
	}
	// A revoke drops what the hub remembers of the server (servers.Deps.Forget), the last known state included.
	if sv := r.admin.must("services.get", map[string]any{"service": ref}); sv["state"] != "unknown" {
		t.Errorf("services.get shows state %v, want unknown", sv["state"])
	}
	code, out := r.admin.action("services.deploy", map[string]any{"service": ref})
	if code != 409 || !strings.Contains(strings.ToLower(fmt.Sprint(out["error_message"])), "revoked") {
		t.Errorf("services.deploy on a revoked server answered %d %q, want 409 with the revoked reason", code, out["error_message"])
	}
}
