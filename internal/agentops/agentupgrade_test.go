package agentops

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

type upRefusal struct{ msg string }

func (r upRefusal) Error() string { return r.msg }
func (upRefusal) IsRefusal()      {}

type fakeUpgrader struct {
	got      atomic.Value
	err      error
	noop     bool
	restarts atomic.Int32
	last     *agent.LastUpgrade
}

func (f *fakeUpgrader) Upgrade(_ context.Context, v string) (agent.UpgradeResult, bool, error) {
	f.got.Store(v)
	if f.err != nil {
		return agent.UpgradeResult{}, false, f.err
	}
	return agent.UpgradeResult{Accepted: true, From: "0.1.0", To: v}, !f.noop, nil
}
func (f *fakeUpgrader) Restart()                 { f.restarts.Add(1) }
func (f *fakeUpgrader) Last() *agent.LastUpgrade { return f.last }

func TestAgentUpgradeOnlyOnARemoteAgentWithAnUpgrader(t *testing.T) {
	// The local agent (no Remote) does not serve the op even when an upgrader is passed.
	r := newRig(t, func(d *Deps) { d.Upgrade = &fakeUpgrader{} })
	if _, err := r.rawCall(agent.OpAgentUpgrade, agent.UpgradeArgs{Version: "0.2.0"}); err == nil {
		t.Error("the local agent served agent_upgrade")
	}
	// A remote agent with no upgrader does not either, and lists no upgrade/1.
	r = newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote = true })
	infoDocker(r.fd)
	if _, err := r.rawCall(agent.OpAgentUpgrade, agent.UpgradeArgs{Version: "0.2.0"}); err == nil {
		t.Error("served without an upgrader")
	}
	raw, err := r.rawCall(agent.OpServerInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := agent.DecodeServerInfo(raw); info.HasCap(agent.CapUpgrade) {
		t.Error("upgrade/1 listed without an upgrader")
	}
}

func TestAgentUpgradeOp(t *testing.T) {
	f := &fakeUpgrader{last: &agent.LastUpgrade{From: "0.0.9", To: "0.1.0", Phase: "rolled_back", Reason: "failed to start", At: "2026-12-13T10:00:00Z"}}
	r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote = true; d.Upgrade = f })
	infoDocker(r.fd)
	res, err := r.cl.AgentUpgrade(context.Background(), "0.2.0")
	if err != nil || !res.Accepted || res.To != "0.2.0" || f.got.Load() != "0.2.0" {
		t.Fatalf("%+v %v", res, err)
	}
	// Restart runs after the result line was written (the client already holds the result).
	waitFor(t, func() bool { return f.restarts.Load() == 1 })
	// A noop answer (a trial already running) does not restart.
	f.noop = true
	if _, err := r.cl.AgentUpgrade(context.Background(), "0.2.0"); err != nil || f.restarts.Load() != 1 {
		t.Errorf("noop: %v restarts %d", err, f.restarts.Load())
	}
	// A upRefusal is a conflict with its text; any other error is generic and says the old program is unchanged.
	f.err = upRefusal{"0.1.0 is older than this agent"}
	if _, err := r.cl.AgentUpgrade(context.Background(), "0.1.0"); !IsCode(err, agent.CodeConflict) || !strings.Contains(err.Error(), "older than this agent") {
		t.Errorf("upRefusal: %v", err)
	}
	f.err = errors.New("open /var/lib/serverdock-agent/bin/x: permission denied")
	if _, err := r.cl.AgentUpgrade(context.Background(), "0.3.0"); err == nil || strings.Contains(err.Error(), "/var/lib") || !strings.Contains(err.Error(), "unchanged") {
		t.Errorf("internal error: %v", err)
	}
	// The request takes a version and nothing else, and it must be given.
	if _, err := r.rawCall(agent.OpAgentUpgrade, map[string]any{"version": "0.2.0", "url": "https://evil.example/"}); err == nil {
		t.Error("an address was accepted")
	}
	if _, err := r.rawCall(agent.OpAgentUpgrade, map[string]any{}); err == nil {
		t.Error("an empty version was accepted")
	}
	// server_info lists the capability and the last upgrade.
	raw, err := r.rawCall(agent.OpServerInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, err := agent.DecodeServerInfo(raw)
	if err != nil || !info.HasCap(agent.CapUpgrade) || info.LastUpgrade == nil || info.LastUpgrade.Phase != "rolled_back" {
		t.Fatalf("%+v %v", info, err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the condition never held")
}
