package deploy

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// What the agent's inspect says of an extra process reaches the collector's targets, so that a
// worker's memory is never the app's peak (plan 0067 D6). The inspect itself is tested in agentops.
func TestRunningTargetsMarkExtraProcesses(t *testing.T) {
	routes := &Routes{}
	for i, process := range []string{"", "worker"} {
		c, ok := ContainerFromInspect(agentops.ContainerState{ID: cid(i + 1), State: "running", Running: true, Owned: true, Process: process,
			Labels: map[string]string{agentops.LabelService: "7", agentops.LabelDeploy: "1"}})
		if !ok {
			t.Fatal("not ours")
		}
		routes.state.set(c)
	}
	got := map[string]bool{}
	for _, tg := range routes.RunningTargets() {
		got[tg.ID] = tg.Process
	}
	if len(got) != 2 || got[cid(1)] || !got[cid(2)] {
		t.Errorf("targets: %v", got)
	}
}
