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

// TestIntegrationRemoteServesWithoutHub (plan 0036 D7, and the "hub down" row of plan 0031 D10): an agent that
// restarts while the hub is down serves its saved routes with its stored certificate and no new issuance;
// when the hub comes back, the sync changes nothing.
func TestIntegrationRemoteServesWithoutHub(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server, ref, host = "nh1", "nh/web", "web.nh.example.com"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)
	d1, c1 := r.deployWithDomain(ref, server, host, nil)

	// 1. What must not change.
	_, leaf := r.waitAnswer(host, 30*time.Second, appAnswer)
	serial := leaf.SerialNumber.String()
	issued := r.pebble.Issued()
	started := r.inspectField(c1, "{{.State.StartedAt}}")
	objects := r.objectsOf(a.instance)
	state := filepath.Join(a.data, agentops.ProxyStateFile)
	st, err := os.Stat(state)
	if err != nil {
		t.Fatalf("the agent saved no route list: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("%s has mode %v, want 0600", agentops.ProxyStateFile, st.Mode().Perm())
	}
	// No site here asks for a login, so the file has the plain version, which an older binary reads too.
	if b, _ := os.ReadFile(state); !strings.Contains(string(b), `"v":1`) {
		t.Errorf("%s has no \"v\":1", agentops.ProxyStateFile)
	}
	decks := r.countDeploys(ref)

	// 2. The hub goes down; 3. the agent is killed and started again.
	r.hub.Stop()
	killedAt := time.Now()
	r.killAgent(a)
	r.startAgent(a)
	body, leaf2 := r.waitAnswer(host, 15*time.Second, appAnswer)
	outage := time.Since(killedAt)
	fmt.Printf("M10B OUTAGE row=nohub ms=%d\n", outage.Milliseconds())
	if body != appOf(c1) {
		t.Errorf("after the restart %s answers %q, want the same container %q", host, body, appOf(c1))
	}
	if leaf2.SerialNumber.String() != serial {
		t.Errorf("the certificate changed across the agent's restart: %s then %s", serial, leaf2.SerialNumber)
	}
	if n := r.pebble.Issued(); n != issued {
		t.Errorf("Pebble issued %d certificates since the restart, want none", n-issued)
	}
	time.Sleep(20 * time.Second)
	if _, err := a.proc.Wait(10 * time.Millisecond); err == nil {
		t.Fatalf("the agent exited while the hub was down:\n%s", r.redact(a.proc.Logs()))
	}

	// 4. The hub comes back under load; 5. nothing changes.
	stop := r.startLoader(host, 4)
	r.startHub()
	r.waitSynced(server, 120*time.Second)
	time.Sleep(3 * time.Second)
	res := stop()
	if reqs, bad, errs := res.totals(); reqs == 0 || bad != 0 || errs != 0 {
		t.Errorf("the hub's return under load: %d requests, %d non-2xx, %d errors", reqs, bad, errs)
	}
	if _, err := res.neverBack(func(b string) bool { return b == appOf(c1) }, func(b string) bool { return b != appOf(c1) }); err != nil {
		t.Error(err)
	}
	if got := r.inspectField(c1, "{{.State.StartedAt}}"); got != started {
		t.Errorf("the serving container was restarted: StartedAt %s then %s", started, got)
	}
	if after := r.objectsOf(a.instance); after != objects {
		t.Errorf("the agent's Docker objects changed across the hub's return:\nbefore:\n%safter:\n%s", objects, after)
	}
	if n := r.countDeploys(ref); n != decks || r.deployState(ref, 1).ID != d1.ID {
		t.Errorf("deploys of %s: %d, was %d", ref, n, decks)
	}
	if sv := r.admin.must("services.get", map[string]any{"service": ref}); sv["needs_attention"] != nil && sv["needs_attention"] != "" {
		t.Errorf("the service needs attention: %v", sv["needs_attention"])
	}
	if sv := r.serverGet(server); sv["attention"] != nil && sv["attention"] != "" {
		t.Errorf("the server shows attention: %v", sv["attention"])
	}
}

func (r *remoteRig) countDeploys(ref string) int {
	project, service := splitRef(ref)
	var n int
	if !r.scan(`SELECT count(*) FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`,
		[]any{project, service}, &n) {
		r.t.Fatalf("the deploys of %s could not be counted", ref)
	}
	return n
}
